package cli

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

const (
	initUsage  = "usage: dv init [<dir>] [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]"
	cloneUsage = "usage: dv clone <url> [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]"
)

// setupFlags are the flags dv init and dv clone share.
type setupFlags struct {
	template  string // empty when --template is not given
	pool      string // empty when --pool is not given
	worktrees int
	yes       bool
}

// parseSetupFlags reads the flags dv init and dv clone share, wherever they
// stand among the arguments, and returns the arguments that are not flags.
func parseSetupFlags(name string, args []string) (setupFlags, []string, error) {
	flags := setupFlags{}
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.StringVar(&flags.template, "template", "", "")
	set.StringVar(&flags.pool, "pool", "", "")
	set.IntVar(&flags.worktrees, "worktrees", pool.DefaultWorktrees, "")
	set.BoolVar(&flags.yes, "yes", false, "")
	if err := set.Parse(reorder(set, args)); err != nil {
		return setupFlags{}, nil, err
	}
	return flags, set.Args(), nil
}

// initClone sets up an existing clone as a context: dv init.
func (s *session) initClone(args []string) int {
	flags, positional, err := parseSetupFlags("init", args)
	if err != nil || len(positional) > 1 {
		fmt.Fprintln(os.Stderr, initUsage)
		return 2
	}
	// The clone is named by its whole path, so a refusal says where.
	dir, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	if len(positional) == 1 {
		dir = config.ExpandHome(positional[0])
	}

	notice, err := s.upgrade()
	if err != nil {
		printNotice(notice.take())
		return fail(err)
	}
	// A clone an older dv pooled becomes a context without asking, as
	// anywhere dv runs, carrying what [dev] said about it.
	registered, err := s.registerOlderPoolAt(notice, dir)
	printNotice(notice.take())
	if err != nil {
		return fail(err)
	}
	if registered != nil {
		_ = registered.Context.MarkOpened()
		return 0
	}
	return s.setUp(flags, pool.ExistingClone{Path: dir})
}

// registerOlderPoolAt registers the clone at dir as a context when an older
// dv pooled its worktrees, adding that to the notice. It returns nil when
// dir is in no clone, which planning set-up reports, or the clone has no
// older pool.
func (s *session) registerOlderPoolAt(notice *pendingNotice, dir string) (*config.RepositoryAsContext, error) {
	location, _, err := config.Locate(s.ctx, config.ExpandHome(dir))
	if clone, inClone := location.(config.InRepository); err == nil && inClone {
		return notice.registerOlderPool(s.ctx, clone.Main)
	}
	return nil, nil
}

// cloneRepository clones a repository into the working directory and sets
// it up as a context: dv clone.
func (s *session) cloneRepository(args []string) int {
	flags, positional, err := parseSetupFlags("clone", args)
	if err != nil || len(positional) != 1 {
		fmt.Fprintln(os.Stderr, cloneUsage)
		return 2
	}
	notice, err := s.upgrade()
	printNotice(notice.take())
	if err != nil {
		return fail(err)
	}
	working, err := os.Getwd()
	if err != nil {
		return fail(fmt.Errorf("find the directory to clone into: %w", err))
	}
	return s.setUp(flags, pool.NewClone{URL: positional[0], Into: working})
}

// setUp plans setting source up, shows the plan and its warnings, asks
// before moving a clone or going ahead despite a warning unless --yes,
// carries it out, and changes the shell into the clone's new place when it
// moved out from under it or was just cloned.
func (s *session) setUp(flags setupFlags, source pool.SetupSource) int {
	request := pool.SetupRequest{Source: source, Template: flags.template, PoolName: flags.pool, Worktrees: flags.worktrees}
	if request.Template == "" {
		shared, err := config.LoadShared(s.ctx)
		if err != nil {
			return fail(err)
		}
		request.Template = shared.String(config.KeyTemplate)
	}
	// Without --pool, the pool takes the beside layout's name, which the
	// first plan learns the repository's name for.
	plan := pool.PlanSetup(s.ctx, request)
	if request.PoolName == "" && plan.Repo != "" {
		request.PoolName = config.BesidePoolName(plan.Repo)
		plan = pool.PlanSetup(s.ctx, request)
	}
	home, _ := os.UserHomeDir()
	if !plan.Ready() {
		for _, problem := range plan.Problems {
			fmt.Fprintln(os.Stderr, "dv:", config.TildifyWithin(problem.Message, home))
		}
		return 1
	}

	fmt.Println(describePlan(plan))
	askedForAnother := flags.template != "" && flags.template != config.TemplateBeside
	if plan.Recognized && askedForAnother {
		fmt.Fprintf(os.Stderr, "note: dv keeps the layout the clone has rather than the %s template, so nothing moves\n", flags.template)
	}
	for _, warning := range plan.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", config.TildifyWithin(warning, home))
	}
	confirmed := true
	switch {
	case flags.yes:
	case plan.Moved():
		confirmed = confirmMove(plan)
	case len(plan.Warnings) > 0:
		confirmed = confirmDespiteWarnings()
	}
	if !confirmed {
		fmt.Fprintln(os.Stderr, "dv: nothing changed")
		return 1
	}

	setup, err := plan.Start()
	if err != nil {
		return fail(err)
	}
	// An interrupt stops git rather than dv, so a step that fails says where
	// everything is.
	ctx, stop := signal.NotifyContext(s.ctx, os.Interrupt)
	defer stop()
	err = setup.Run(ctx, func(step pool.SetupStep) {
		fmt.Println("  " + step.Label() + "…")
	})
	for _, warning := range setup.Warnings() {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	if err != nil {
		code := fail(err)
		// Once the context is registered the clone is where the plan put it,
		// so the shell follows it even though a later step failed.
		if _, registered := setup.Context(); registered && plan.ChangeInto != "" {
			s.cd(plan.ChangeInto)
		}
		return code
	}
	fmt.Println(setUpSummary(plan))
	if plan.ChangeInto != "" {
		return s.cd(plan.ChangeInto)
	}
	return 0
}

// confirmMove asks before set-up moves the clone, and reports whether the
// answer was yes. No answer is no.
func confirmMove(plan pool.SetupPlan) bool {
	clone := plan.Moves[0]
	fmt.Printf("Move %s to %s? Close editors and programs working in it first. [y/N] ", tildify(clone.From), tildify(clone.To))
	return answeredYes()
}

// answeredYes reads a line from stdin and reports whether it says yes.
func answeredYes() bool {
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}

// confirmDespiteWarnings asks whether to go ahead with a plan whose
// warnings were just printed, and reports whether the answer was yes. No
// answer is no.
func confirmDespiteWarnings() bool {
	fmt.Print("Go ahead anyway? [y/N] ")
	return answeredYes()
}

// describePlan is the plan as the command line shows it before anything
// changes: what is set up, the directories as they will be, and where dv
// opens the context from.
func describePlan(plan pool.SetupPlan) string {
	var text strings.Builder
	switch source := plan.Source.(type) {
	case pool.NewClone:
		fmt.Fprintf(&text, "Clone %s into %s and set it up as the context %s, with the %s template.\n", source.URL, tildify(source.Into), plan.Name, plan.Template.Name)
	case pool.ExistingClone:
		if plan.Recognized {
			fmt.Fprintf(&text, "Set up %s as the context %s. It keeps its worktrees in %s already, so dv keeps that layout and moves nothing.\n",
				tildify(source.Path), plan.Name, tildify(plan.Root))
		} else {
			fmt.Fprintf(&text, "Set up %s as the context %s, with the %s template.\n", tildify(source.Path), plan.Name, plan.Template.Name)
		}
	}
	text.WriteString("\n")
	for _, line := range planTree(plan) {
		text.WriteString("  " + line + "\n")
	}
	text.WriteString("\n")

	if opensFrom := plan.OpensFrom; len(opensFrom) == 1 {
		fmt.Fprintf(&text, "dv will open %s from anywhere under %s.\n", plan.Name, tildify(opensFrom[0]))
	} else {
		fmt.Fprintf(&text, "dv will open %s from %s, or from anywhere under %s.\n", plan.Name, tildify(opensFrom[0]), tildify(opensFrom[1]))
	}
	_, cloning := plan.Source.(pool.NewClone)
	switch {
	case cloning:
		fmt.Fprintf(&text, "When the clone finishes, dv changes into %s.\n", tildify(plan.Main))
	case !plan.Moved():
		text.WriteString("The clone stays where it is. dv adds the pool and its worktrees.\n")
	case plan.ChangeInto != "":
		fmt.Fprintf(&text, "The clone moves out from under your shell, so dv changes into %s when it finishes.\n", tildify(plan.ChangeInto))
	default:
		text.WriteString("dv moves the clone, then runs git worktree repair so any worktrees it already has follow it.\n")
	}
	if moving := len(plan.Moves) - 1; moving > 0 {
		fmt.Fprintf(&text, "%s inside the clone %s along with it.\n", counted(moving, "worktree", "worktrees"), forCount(moving, "moves", "move"))
	}
	if staying := len(plan.Reconnected); staying > 0 {
		fmt.Fprintf(&text, "%s elsewhere %s where %s, and git worktree repair reconnects %s.\n", counted(staying, "worktree", "worktrees"),
			forCount(staying, "stays", "stay"), forCount(staying, "it is", "they are"), forCount(staying, "it", "them"))
	}
	return text.String()
}

// planTree draws the plan's directories as a tree under its base, each with
// what set-up does to it, notes aligned in a column. Of more than four new
// worktrees it shows three, so the line standing for the rest stands for
// two at least.
func planTree(plan pool.SetupPlan) []string {
	type node struct {
		name, note string
		children   []*node
	}
	const (
		newShownOfMany = 3
		noteGap        = 3 // between the widest directory and the notes
	)
	newCount := len(plan.NewWorktrees())
	collapsed := newCount > newShownOfMany+1

	top := &node{}
	byPath := map[string]*node{}
	newSeen := 0
	for _, directory := range plan.Directories {
		isNew := directory.Role == pool.RoleWorktree && !directory.Exists
		if isNew {
			newSeen++
			if collapsed && newSeen > newShownOfMany {
				continue
			}
		}
		parent, ok := byPath[filepath.Dir(directory.Path)]
		if !ok {
			parent = top
		}
		child := &node{name: filepath.Base(directory.Path) + "/", note: directoryNote(plan, directory, newSeen == 1)}
		parent.children = append(parent.children, child)
		byPath[directory.Path] = child
	}
	if pooled, ok := byPath[plan.Root]; ok && collapsed {
		last := filepath.Base(plan.NewWorktrees()[newCount-1])
		pooled.children = append(pooled.children, &node{name: "…", note: fmt.Sprintf("%d more, to %s", newCount-newShownOfMany, last)})
	}
	top.children = append(top.children, &node{name: "…", note: "everything else in " + tildify(plan.Base) + " stays as it is"})

	type row struct{ left, note string }
	var rows []row
	var walk func(parent *node, indent string)
	walk = func(parent *node, indent string) {
		for i, child := range parent.children {
			branch, below := "├─ ", "│  "
			if i == len(parent.children)-1 {
				branch, below = "└─ ", "   "
			}
			rows = append(rows, row{left: indent + branch + child.name, note: child.note})
			walk(child, indent+below)
		}
	}
	walk(top, "")

	widest := 0
	for _, row := range rows {
		widest = max(widest, len([]rune(row.left)))
	}
	lines := []string{tildify(plan.Base) + "/"}
	for _, row := range rows {
		padding := strings.Repeat(" ", widest-len([]rune(row.left))+noteGap)
		lines = append(lines, strings.TrimRight(row.left+padding+row.note, " "))
	}
	return lines
}

// directoryNote says what set-up does to one of the plan's directories.
// firstNew is true for the first new worktree, which names the ref the new
// worktrees are detached at.
func directoryNote(plan pool.SetupPlan, directory pool.PlannedDirectory, firstNew bool) string {
	switch directory.Role {
	case pool.RoleClone:
		switch source := plan.Source.(type) {
		case pool.NewClone:
			return "new · the clone of " + source.URL
		case pool.ExistingClone:
			if plan.Moved() {
				return "the clone, moved from " + tildify(source.Path)
			}
		}
		return "the clone, where it is now"
	case pool.RolePool:
		if directory.Exists {
			return "the pool directory, as it is"
		}
		return "new · the pool directory"
	case pool.RoleWorktree:
		switch {
		case directory.Exists:
			return "worktree, as it is"
		case firstNew && plan.BaseRef != "":
			return "new worktree, detached at " + plan.BaseRef
		}
		return "new worktree"
	}
	if directory.Exists {
		return ""
	}
	return "new"
}

// setUpSummary says what set-up did, once it finished.
func setUpSummary(plan pool.SetupPlan) string {
	var did string
	_, cloned := plan.Source.(pool.NewClone)
	switch {
	case cloned:
		did = fmt.Sprintf("Cloned %s into %s", plan.Name, tildify(plan.Main))
	case plan.Moved():
		did = fmt.Sprintf("Moved %s to %s", plan.Name, tildify(plan.Main))
	default:
		did = "Set up " + plan.Name
	}
	if added := len(plan.NewWorktrees()); added > 0 {
		return fmt.Sprintf("%s and added %s in %s.", did, counted(added, "worktree", "worktrees"), tildify(plan.Root))
	}
	return did + "."
}
