package pool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/gitx"
)

// Setting up turns a clone into a context: it plans first, changing nothing,
// and the plan says everything a front end shows before the user agrees.
// Then Setup carries the plan out as steps a front end can show progress
// for. Moving a clone is the one change that could misplace someone's work,
// so the plan refuses a move that could, and a failure after the move puts
// the clone back or says exactly where it is.

// SetupSource is the clone a set-up starts from: ExistingClone or NewClone.
type SetupSource interface{ setupSource() }

// ExistingClone is a clone already on disk. In a request, Path is anywhere
// inside any worktree of it, and a leading ~ expands; in a plan, it is the
// clone's main worktree.
type ExistingClone struct {
	Path string
}

// NewClone is a repository set-up clones from URL into the directory Into.
// In a plan, Into is absolute.
type NewClone struct {
	URL  string
	Into string
}

func (ExistingClone) setupSource() {}
func (NewClone) setupSource()      {}

// DefaultWorktrees is how many pooled worktrees set-up starts a context
// with unless asked for another number.
const DefaultWorktrees = 3

// SetupRequest is what a set-up is asked to do.
type SetupRequest struct {
	Source    SetupSource
	Template  string // the template's name
	PoolName  string // what replaces {pool} in the template
	Worktrees int    // how many pooled worktrees the context starts with
}

// SetupPlan is everything a set-up would do, worked out without changing
// anything. A plan with problems cannot run. Its paths are as far as its
// input allows: none while the clone or the template is missing or wrong,
// and, while the pool name is still empty, paths that keep the {pool}
// placeholder, so a screen can draw where everything goes before it is
// named.
type SetupPlan struct {
	Request SetupRequest
	Source  SetupSource // the request's source, resolved: the clone's main worktree, or an absolute Into
	// Template is the template applied: the one requested, or beside when
	// the clone is Recognized.
	Template config.Template
	// Recognized is true when the clone already keeps worktrees in a pool
	// beside it, as an older dv laid them out. Set-up then keeps that layout
	// and moves nothing, whatever template was asked for.
	Recognized bool

	Name    string // the context's name
	Repo    string // the clone's directory name, which replaces {repo}
	Base    string // the directory the template places the clone and the pool in
	Main    string // where the clone ends up
	Root    string // the pool directory
	Prefix  string // the pooled worktrees' directory prefix
	BaseRef string // what new worktrees are detached at; empty for a NewClone, whose refs are unknown until it is cloned

	// Directories are the directories the set-up leaves, from Base down,
	// each once, in the order a tree of them reads: the clone and the pool
	// directory with every directory on the way to them, then the pool's
	// worktrees by number.
	Directories []PlannedDirectory
	// Moves are the directories that move: the clone first, then each of its
	// worktrees inside it, which moves along. None unless the clone moves.
	Moves []Move
	// Reconnected are the clone's worktrees outside it, which stay where they
	// are; git worktree repair reconnects them to the moved clone.
	Reconnected []string
	// OpensFrom are the places dv will open the context from, as
	// config.Registration.OpensFrom gives them.
	OpensFrom []string
	// ChangeInto is where the shell changes into when set-up finishes: the
	// new clone, or the clone's new place when it moves out from under the
	// shell. It is empty when the shell stays where it is.
	ChangeInto string

	Problems []SetupProblem
	// Warnings are what the person should know before the plan runs,
	// which do not stop it, such as a clone landing inside another
	// repository's working tree.
	Warnings []string
}

// PathRole says what a directory in a plan is.
type PathRole int

const (
	RoleDirectory PathRole = iota // a directory on the way to the others
	RoleClone                     // where the clone ends up
	RolePool                      // the pool directory
	RoleWorktree                  // a pooled worktree
)

// PlannedDirectory is one directory a set-up leaves.
type PlannedDirectory struct {
	Path string
	Role PathRole
	// Exists is true when the directory is on disk before set-up runs. The
	// clone's new place never exists; the clone where it stays always does.
	Exists bool
}

// Move is a directory a set-up moves.
type Move struct {
	From, To string
}

// SetupField is the input a problem is about, so a screen can point at it.
type SetupField int

const (
	FieldNone SetupField = iota // the plan as a whole
	FieldSource
	FieldTemplate
	FieldPoolName
	FieldWorktrees
)

// ProblemKind says whether a problem is input still to give or a refusal.
type ProblemKind int

const (
	// ProblemIncomplete is input not given yet, such as an empty pool name: a
	// hint rather than an error.
	ProblemIncomplete ProblemKind = iota
	// ProblemRefused is a reason the plan cannot run as asked.
	ProblemRefused
)

// SetupProblem is one reason a plan cannot run.
type SetupProblem struct {
	Field   SetupField
	Kind    ProblemKind
	Message string
}

// Ready reports whether the plan can run.
func (p SetupPlan) Ready() bool { return len(p.Problems) == 0 }

// Moved reports whether the plan moves the clone.
func (p SetupPlan) Moved() bool { return len(p.Moves) > 0 }

// NewWorktrees are the pooled worktrees the plan adds, by number.
func (p SetupPlan) NewWorktrees() []string {
	var added []string
	for _, directory := range p.Directories {
		if directory.Role == RoleWorktree && !directory.Exists {
			added = append(added, directory.Path)
		}
	}
	return added
}

// pooledCount is how many pooled worktrees the context has once the plan
// has run.
func (p SetupPlan) pooledCount() int {
	count := 0
	for _, directory := range p.Directories {
		if directory.Role == RoleWorktree {
			count++
		}
	}
	return count
}

// registration is the context the plan registers.
func (p SetupPlan) registration() config.Registration {
	return config.Registration{Name: p.Name, Main: p.Main, Root: p.Root, Prefix: p.Prefix}
}

func (p *SetupPlan) refuse(field SetupField, format string, args ...any) {
	p.Problems = append(p.Problems, SetupProblem{Field: field, Kind: ProblemRefused, Message: fmt.Sprintf(format, args...)})
}

func (p *SetupPlan) incomplete(field SetupField, message string) {
	p.Problems = append(p.Problems, SetupProblem{Field: field, Kind: ProblemIncomplete, Message: message})
}

// PlanSetup works out what setting up the request would do, changing
// nothing on disk. Every reason it cannot run is among the plan's problems,
// including Register's refusals, checked through Registration.Check or
// CheckNew.
func PlanSetup(ctx context.Context, request SetupRequest) SetupPlan {
	plan := SetupPlan{Request: request}
	if request.Worktrees < 0 || request.Worktrees > MaxSlots {
		plan.refuse(FieldWorktrees, "A context starts with 0 to %d worktrees. Pick a number in that range.", MaxSlots)
	}
	var worktrees []gitx.Worktree
	found := false
	switch source := request.Source.(type) {
	case ExistingClone:
		worktrees, found = plan.findClone(ctx, source.Path)
	case NewClone:
		found = plan.findRepository(ctx, source)
	default:
		plan.refuse(FieldSource, "Choose a clone to set up.")
	}
	if !found {
		return plan
	}

	templateName, poolName := request.Template, request.PoolName
	if clone, existing := plan.Source.(ExistingClone); existing {
		if beside := config.Beside(clone.Path); beside.LaidOut(ctx) {
			plan.Recognized = true
			templateName, poolName = config.TemplateBeside, filepath.Base(beside.Root)
		}
	}
	template, err := config.LookupTemplate(templateName)
	if err != nil {
		plan.refuse(FieldTemplate, "%v", err)
		return plan
	}
	plan.Template = template
	if !plan.place(poolName) {
		return plan
	}

	switch source := plan.Source.(type) {
	case ExistingClone:
		plan.checkMove(ctx, source.Path, worktrees)
		plan.checkRoot()
		if err := plan.registration().Check(ctx, source.Path); err != nil {
			plan.refuseRegistration(err)
		}
		plan.BaseRef = detachTarget(ctx, source.Path, config.DefaultBase(ctx, source.Path))
	case NewClone:
		if exists(plan.Main) {
			plan.refuse(plan.placingField(), "%s already exists. Pick another pool name or template.", plan.Main)
		}
		plan.checkRoot()
		if err := plan.registration().CheckNew(ctx); err != nil {
			plan.refuseRegistration(err)
		}
		plan.ChangeInto = plan.Main
	}
	plan.listDirectories(worktrees)
	plan.OpensFrom = plan.registration().OpensFrom()
	return plan
}

// refuseRegistration refuses the plan for err, the reason Register would
// refuse its context, with the recovery set-up can offer.
func (p *SetupPlan) refuseRegistration(err error) {
	p.Problems = append(p.Problems, p.registrationRefusal(err))
}

// registrationRefusal is the problem err, a refusal of the plan's context
// by Register's rules, makes: the situation and a recovery the person can
// take, given that a context is named after its clone's directory.
func (p SetupPlan) registrationRefusal(err error) SetupProblem {
	var nameTaken *config.NameTakenError
	var rootTaken *config.RootTakenError
	_, cloning := p.Source.(NewClone)
	problem := SetupProblem{Field: FieldNone, Kind: ProblemRefused, Message: err.Error()}
	switch {
	case errors.As(err, &nameTaken) && cloning:
		problem.Message = fmt.Sprintf("A context named %s already exists, and dv names a context after its clone's directory. "+
			"Forget %s first, in the picker or with dv contexts forget %s, or clone the repository with git clone into a directory of another name and set that clone up.",
			nameTaken.Name, nameTaken.Name, nameTaken.Name)
	case errors.As(err, &nameTaken):
		problem.Message = fmt.Sprintf("A context named %s already exists, and dv names a context after its clone's directory. "+
			"Forget %s first, in the picker or with dv contexts forget %s, or rename this clone's directory and set it up again.",
			nameTaken.Name, nameTaken.Name, nameTaken.Name)
	case errors.As(err, &rootTaken):
		problem.Field = p.placingField()
		problem.Message = fmt.Sprintf("The context %s already uses %s as its pool directory. Pick another pool name or template, or forget %s first, in the picker or with dv contexts forget %s.",
			rootTaken.Context, rootTaken.Root, rootTaken.Context, rootTaken.Context)
	}
	return problem
}

// findClone resolves the clone a request names by any path inside it, and
// lists its worktrees. It refuses a path in no clone, and a clone that is a
// context already.
func (p *SetupPlan) findClone(ctx context.Context, path string) ([]gitx.Worktree, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		p.incomplete(FieldSource, "Enter the path of the clone.")
		return nil, false
	}
	path = config.ExpandHome(path)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		p.refuse(FieldSource, "%s is not a directory. Name a directory inside the clone.", path)
		return nil, false
	}
	location, _, err := config.Locate(ctx, path)
	if err != nil {
		p.refuse(FieldSource, "%v", err)
		return nil, false
	}
	var main string
	switch place := location.(type) {
	case config.InContext:
		p.refuse(FieldSource, "%s is in the context %s already, so dv opens it as that context. To set it up again, forget %s first, in the picker or with dv contexts forget %s.",
			path, place.Context.Name(), place.Context.Name(), place.Context.Name())
		return nil, false
	case config.Elsewhere:
		p.refuse(FieldSource, "%s is not inside a git clone. Name a directory inside one, or clone a repository with dv clone <url>.", path)
		return nil, false
	case config.InRepository:
		main = place.Main
	}
	// Resolution names the git directory in place of the working tree when
	// it cannot tell where that is, as for a clone made with
	// --separate-git-dir seen from one of its linked worktrees. Set-up moves
	// and registers only a working tree, so it needs that one for certain.
	if !exists(filepath.Join(main, ".git")) {
		p.refuse(FieldSource, "From %s dv cannot tell where the clone's working tree is, because the clone keeps its git directory %s apart from it. Set up the clone from inside its working tree instead.",
			path, main)
		return nil, false
	}

	out, err := gitx.Run(ctx, main, "worktree", "list", "--porcelain")
	if err != nil {
		p.refuse(FieldSource, "read the worktrees of %s: %s", main, gitx.Message(err))
		return nil, false
	}
	p.Source = ExistingClone{Path: main}
	p.Repo = filepath.Base(main)
	p.Name = config.ContextName(main)
	p.Base = filepath.Dir(main)
	return gitx.ParseWorktrees(out), true
}

// findRepository works out the name of the repository a request clones, and
// where it goes. It refuses a directory inside a context's repository or
// pool directory, and warns of one inside any other git working tree, where
// the clone sits inside that repository, as git clone would put it.
func (p *SetupPlan) findRepository(ctx context.Context, source NewClone) bool {
	url := strings.TrimSpace(source.URL)
	if url == "" {
		p.incomplete(FieldSource, "Enter the URL to clone.")
		return false
	}
	repo := repositoryName(url)
	if config.ContextName(repo) == "" || repo == "." || repo == ".." {
		p.refuse(FieldSource, "dv cannot tell the repository's name from %s. Clone it with git clone into a directory you name, then set that clone up.", url)
		return false
	}
	into, err := filepath.Abs(config.ExpandHome(source.Into))
	if err == nil {
		into, err = filepath.EvalSymlinks(into)
	}
	if err != nil {
		p.refuse(FieldSource, "%s is not a directory to clone into. Clone from a directory that exists.", source.Into)
		return false
	}
	if inside, ok := contextHolding(ctx, into); ok {
		p.refuse(FieldSource, "%s is inside the %s of the context %s, so dv will not clone there. Clone from a directory outside it, such as %s.",
			into, inside.part, inside.registration.Name, filepath.Dir(inside.registration.Root))
		return false
	}
	if enclosing, err := gitx.Run(ctx, into, "rev-parse", "--show-toplevel"); err == nil && enclosing != "" {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%s is inside the git working tree %s, so the clone will sit inside that repository.", into, enclosing))
	}
	p.Source = NewClone{URL: url, Into: into}
	p.Repo = repo
	p.Name = config.ContextName(repo)
	p.Base = into
	return true
}

// heldPlace is the part of a context's territory a directory is in.
type heldPlace struct {
	registration config.Registration
	part         string // "repository" or "pool directory"
}

// contextHolding finds the context whose repository (its clone, any of its
// worktrees, or its git directory) or pool directory holds dir: where dv
// resolves dir to a context, and also inside a context's git directory,
// which no working tree holds, and under a pool directory where an
// unregistered clone inside it holds dir.
func contextHolding(ctx context.Context, dir string) (heldPlace, bool) {
	location, _, err := config.Locate(ctx, dir)
	if in, ok := location.(config.InContext); err == nil && ok {
		if registration, err := in.Context.Registration(ctx); err == nil {
			part := "repository"
			if underPool(dir, registration) {
				part = "pool directory"
			}
			return heldPlace{registration: registration, part: part}, true
		}
	}
	registered, _, err := config.Contexts(ctx)
	if err != nil {
		return heldPlace{}, false
	}
	gitDir, gitDirErr := commonGitDir(ctx, dir)
	for _, known := range registered {
		registration, err := known.Registration(ctx)
		if err != nil {
			continue
		}
		if contextGitDir, err := commonGitDir(ctx, registration.Main); gitDirErr == nil && err == nil && gitDir == contextGitDir {
			return heldPlace{registration: registration, part: "repository"}, true
		}
		if underPool(dir, registration) {
			return heldPlace{registration: registration, part: "pool directory"}, true
		}
	}
	return heldPlace{}, false
}

// commonGitDir is the git directory shared by the repository dir is in, from
// its working tree or from inside a git directory itself.
func commonGitDir(ctx context.Context, dir string) (string, error) {
	common, err := gitx.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return realPath(common), nil
}

// underPool reports whether dir is the pool directory registration places, or
// lies under it.
func underPool(dir string, registration config.Registration) bool {
	_, under := inside(realPath(registration.Root), realPath(dir))
	return under
}

// repositoryName is the directory git clone would make for url: its last
// path segment without .git.
func repositoryName(url string) string {
	trimmed := strings.TrimRight(url, "/")
	if cut := strings.LastIndexAny(trimmed, "/:"); cut >= 0 {
		trimmed = trimmed[cut+1:]
	}
	return strings.TrimSuffix(trimmed, ".git")
}

// place fills the template in with the pool name and the clone's name, and
// sets where the clone, the pool directory and the worktrees go. An empty
// pool name is incomplete and leaves the {pool} placeholder in the paths.
// It reports false when the result cannot be a layout.
func (p *SetupPlan) place(poolName string) bool {
	poolName = strings.TrimSpace(poolName)
	if p.Template.UsesPool() {
		badName := strings.ContainsFunc(poolName, unicode.IsSpace) || strings.ContainsRune(poolName, filepath.Separator) ||
			poolName == "." || poolName == ".."
		switch {
		case poolName == "":
			p.incomplete(FieldPoolName, "Name the pool directory to see where everything goes.")
			poolName = config.PoolPlaceholder
		case badName:
			p.refuse(FieldPoolName, "The pool name is one directory name, with no slashes or spaces.")
			return false
		}
	}
	main, root, prefix := p.Template.Filled(poolName, p.Repo)
	if err := config.CheckLayout(main, root); err != nil {
		p.refuse(p.placingField(), "With this pool name, %v. Pick another name.", err)
		return false
	}
	if strings.ContainsRune(prefix, filepath.Separator) {
		p.refuse(FieldTemplate, "The template's prefix %q cannot contain %c. Fix the template's prefix line, or pick another template.", prefix, filepath.Separator)
		return false
	}
	p.Main = filepath.Join(p.Base, main)
	p.Root = filepath.Join(p.Base, root)
	p.Prefix = prefix
	return true
}

// placingField is the input that changes where things go: the pool name,
// unless the template does not use one.
func (p *SetupPlan) placingField() SetupField {
	if p.Template.UsesPool() {
		return FieldPoolName
	}
	return FieldTemplate
}

// checkMove plans the clone's move, when the template moves it, and
// refuses a move that could misplace work: onto anything already there,
// into the clone itself, out of a superproject, away from a session
// running in it, whose files would land in the old place, or away from a
// worktree git could not reconnect to it.
func (p *SetupPlan) checkMove(ctx context.Context, clone string, worktrees []gitx.Worktree) {
	if p.Main == clone {
		return
	}
	if _, intoItself := inside(clone, p.Main); intoItself {
		p.refuse(FieldTemplate, "The template would move %s into itself. Pick another template.", clone)
		return
	}
	if exists(p.Main) {
		p.refuse(p.placingField(), "%s already exists. Pick another pool name or template.", p.Main)
		return
	}
	if superproject, _ := gitx.Run(ctx, clone, "rev-parse", "--show-superproject-working-tree"); superproject != "" {
		p.refuse(FieldTemplate, "%s is a submodule of %s, and moving it would break %s. Pick the beside template, which leaves it where it is.",
			clone, superproject, superproject)
		return
	}

	if p.refuseAbsentWorktrees(clone, worktrees[1:]) {
		return
	}

	p.Moves = []Move{{From: clone, To: p.Main}}
	moving := []string{clone}
	for _, worktree := range worktrees[1:] {
		if worktree.Prunable {
			continue
		}
		if within, moves := inside(clone, worktree.Path); moves {
			p.Moves = append(p.Moves, Move{From: worktree.Path, To: filepath.Join(p.Main, within)})
			moving = append(moving, worktree.Path)
		} else {
			p.Reconnected = append(p.Reconnected, worktree.Path)
		}
	}
	if p.refuseOutsideSubmodules(ctx) {
		return
	}

	for worktree, sessions := range Sessions(ctx, moving) {
		if len(sessions) > 0 {
			p.refuse(FieldNone, "A %s session runs in %s. End it before set-up moves the clone, or pick the beside template, which leaves the clone where it is.",
				sessions[0].Runtime, worktree)
			return
		}
	}

	if working, err := os.Getwd(); err == nil {
		if physical, err := filepath.EvalSymlinks(working); err == nil {
			if within, underShell := inside(clone, physical); underShell {
				p.ChangeInto = filepath.Join(p.Main, within)
			}
		}
	}
}

// refuseAbsentWorktrees refuses the move when any of the clone's linked
// worktrees has no directory, as on a drive that is not connected: git
// cannot reconnect a worktree it cannot reach, and one it holds as
// prunable would be left behind silently. It reports whether it refused.
func (p *SetupPlan) refuseAbsentWorktrees(clone string, linked []gitx.Worktree) bool {
	refused := false
	for _, worktree := range linked {
		if exists(worktree.Path) {
			continue
		}
		forget := "forget it with git -C " + clone + " worktree prune"
		if worktree.Locked {
			forget = "forget it with git -C " + clone + " worktree unlock " + worktree.Path + ", then git -C " + clone + " worktree prune"
		}
		p.refuse(FieldNone, "%s, a worktree of this clone, is not there, so git could not reconnect it once the clone moves. Reconnect it first, such as by connecting the drive it is on, or %s. Or pick the beside template, which leaves the clone where it is.",
			worktree.Path, forget)
		refused = true
	}
	return refused
}

// refuseOutsideSubmodules refuses the move when a worktree outside the
// clone has initialized submodules. git keeps their repositories in that
// worktree's directory inside the clone's git directory and links them by
// relative paths, which the move breaks and git worktree repair does not
// mend. It reports whether it refused.
func (p *SetupPlan) refuseOutsideSubmodules(ctx context.Context) bool {
	refused := false
	for _, worktree := range p.Reconnected {
		administration, err := gitx.Run(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-dir")
		if err != nil {
			p.refuse(FieldNone, "read the git directory of %s, a worktree of this clone: %s", worktree, gitx.Message(err))
			refused = true
			continue
		}
		submodules := filepath.Join(administration, "modules")
		if !isDirectory(submodules) {
			continue
		}
		p.refuse(FieldNone, "%s, a worktree of this clone outside it, has submodules whose repositories git keeps inside the clone, in %s, and git cannot reconnect them once the clone moves. Pick the beside template, which leaves the clone where it is, or, once that worktree's work is saved, remove it first with git worktree remove --force %s.",
			worktree, submodules, worktree)
		refused = true
	}
	return refused
}

// inside reports whether path is dir or lies under it, and returns path
// relative to dir.
func inside(dir, path string) (string, bool) {
	relative, err := filepath.Rel(dir, path)
	outside := err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))
	return relative, !outside
}

// checkRoot refuses a pool directory that exists already, unless it is the
// one a recognized clone keeps its worktrees in.
func (p *SetupPlan) checkRoot() {
	if exists(p.Root) && !p.Recognized {
		p.refuse(p.placingField(), "%s already exists. Pick another pool name.", p.Root)
	}
}

// listDirectories lists the directories the set-up leaves, and picks the
// worktrees it adds: the lowest free numbers, until the pool holds as many
// as asked. A recognized pool's worktrees count toward them.
func (p *SetupPlan) listDirectories(worktrees []gitx.Worktree) {
	listed := map[string]int{}
	add := func(path string, role PathRole, exists bool) {
		if at, seen := listed[path]; seen {
			p.Directories[at].Role = role
			return
		}
		listed[path] = len(p.Directories)
		p.Directories = append(p.Directories, PlannedDirectory{Path: path, Role: role, Exists: exists})
	}
	addWithParents := func(path string, role PathRole, exists bool) {
		relative, _ := filepath.Rel(p.Base, path)
		segments := strings.Split(relative, string(filepath.Separator))
		for depth := 1; depth < len(segments); depth++ {
			between := filepath.Join(append([]string{p.Base}, segments[:depth]...)...)
			add(between, RoleDirectory, isDirectory(between))
		}
		add(path, role, exists)
	}
	clone, existing := p.Source.(ExistingClone)
	addWithParents(p.Main, RoleClone, existing && clone.Path == p.Main)
	addWithParents(p.Root, RolePool, isDirectory(p.Root))

	used := map[int]bool{}
	var pooled []int
	rootReal := realPath(p.Root)
	for _, worktree := range worktrees {
		if number := slotNumber(worktree.Path, p.Root, rootReal, p.Prefix); number >= 0 {
			used[number] = true
			if !worktree.Prunable {
				pooled = append(pooled, number)
			}
		}
	}
	slices.Sort(pooled)
	for _, number := range pooled {
		add(filepath.Join(p.Root, p.Prefix+fmt.Sprint(number)), RoleWorktree, true)
	}
	for number, count := 1, len(pooled); count < p.Request.Worktrees && number <= 2*MaxSlots; number++ {
		path := filepath.Join(p.Root, p.Prefix+fmt.Sprint(number))
		if used[number] || path == p.Main || exists(path) {
			continue
		}
		add(path, RoleWorktree, false)
		count++
	}
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Setup carries out a plan, one step after another. A step that fails says
// what it left behind, and no step after it may run.
type Setup struct {
	plan     SetupPlan
	moved    bool     // the clone is at plan.Main, away from where it was
	created  []string // directories made for the clone, outermost first
	context  config.Context
	repo     *Repo
	added    []string
	warnings []string
}

// SetupStep is one step of a set-up, for a front end to show as it runs.
type SetupStep struct {
	// Verb and Object say what the step does, with paths relative to the
	// plan's base: "moving" and "the clone to services/api".
	Verb, Object string
	Do           func(ctx context.Context) error
}

// Label is what the step does, as progress shows it: "moving the clone to
// services/api".
func (s SetupStep) Label() string { return s.Verb + " " + s.Object }

// Start readies the plan to be carried out. It refuses a plan with
// problems.
func (p SetupPlan) Start() (*Setup, error) {
	if !p.Ready() {
		return nil, errors.New(p.Problems[0].Message)
	}
	return &Setup{plan: p}, nil
}

// Steps are the set-up's steps, to run in order, each only once the one
// before it succeeded: clone or move the clone and repair its worktrees,
// register the context and mark it opened, create the pool directory, add
// each worktree, and sync .env and .claude into the new worktrees. The
// first step plans again before it changes anything, and refuses when the
// plan no longer holds.
//
// Until the context is registered, a failure puts back what the set-up
// changed: the clone moves back to where it was, and directories made for
// it go. Once it is registered, the context stays. A failure that leaves
// anything other than how it was is a Remains saying what it left, so a
// front end that names a cancelled step still says it.
//
// A cancel ends a set-up through its steps, never between them: a front end
// runs each step once the one before it succeeded, even after a cancel,
// handing it the cancelled context. A step that finds the set-up cancelled
// fails at once, after moving the clone back when the clone has moved and
// the context is not registered yet, so a moved clone is never left
// unregistered or with its worktrees unrepaired. A step failing once the
// set-up was cancelled says that it was, and what that left.
func (s *Setup) Steps() []SetupStep {
	var steps []SetupStep
	switch source := s.plan.Source.(type) {
	case NewClone:
		steps = append(steps, SetupStep{Verb: "cloning", Object: source.URL + " into " + s.relative(s.plan.Main), Do: s.cloneRepository})
	case ExistingClone:
		if s.plan.Moved() {
			steps = append(steps,
				SetupStep{Verb: "moving", Object: "the clone to " + s.relative(s.plan.Main), Do: s.moveClone},
				SetupStep{Verb: "repairing", Object: "the clone's worktrees", Do: s.repairWorktrees})
		}
	}
	steps = append(steps, SetupStep{Verb: "registering", Object: "the context " + s.plan.Name, Do: s.register})
	if !isDirectory(s.plan.Root) {
		steps = append(steps, SetupStep{Verb: "creating", Object: s.relative(s.plan.Root), Do: s.createPool})
	}
	added := s.plan.NewWorktrees()
	for _, path := range added {
		steps = append(steps, SetupStep{Verb: "adding", Object: filepath.Base(path), Do: func(ctx context.Context) error { return s.addWorktree(ctx, path) }})
	}
	if len(added) > 0 {
		steps = append(steps, SetupStep{Verb: "syncing", Object: ".env and .claude", Do: s.syncWorktrees})
	}

	first := steps[0].Do
	steps[0].Do = func(ctx context.Context) error {
		if err := s.recheck(ctx); err != nil {
			return err
		}
		return first(ctx)
	}
	for i := range steps {
		do, label := steps[i].Do, steps[i].Label()
		steps[i].Do = func(ctx context.Context) error {
			err := do(ctx)
			var saidSo setupCancelled
			if err == nil || ctx.Err() == nil || errors.As(err, &saidSo) {
				return err
			}
			return fmt.Errorf("%w while %s: %w", setupCancelled{ctx.Err()}, label, err)
		}
	}
	return steps
}

// relative is path as a label shows it: relative to the plan's base.
func (s *Setup) relative(path string) string {
	relative, err := filepath.Rel(s.plan.Base, path)
	if err != nil {
		return path
	}
	return relative
}

// Run runs every step in order, telling progress about each as it starts,
// and stops at the first that fails.
func (s *Setup) Run(ctx context.Context, progress func(SetupStep)) error {
	for _, step := range s.Steps() {
		progress(step)
		if err := step.Do(ctx); err != nil {
			return err
		}
	}
	return nil
}

// setupRefused is a step's refusal, saying it as set-up does, with the
// cause it came from.
type setupRefused struct {
	message string
	cause   error
}

func (refused setupRefused) Error() string { return refused.message }

func (refused setupRefused) Unwrap() error { return refused.cause }

// setupCancelled is the failure of a step that found its set-up cancelled
// before it began.
type setupCancelled struct{ cause error }

func (cancelled setupCancelled) Error() string { return "set-up was cancelled" }

func (cancelled setupCancelled) Unwrap() error { return cancelled.cause }

// Context is the context the set-up registered, and false until it has.
func (s *Setup) Context() (config.Context, bool) {
	return s.context, s.context.Name() != ""
}

// Warnings are what syncing the new worktrees could not do. None of them
// fails the set-up.
func (s *Setup) Warnings() []string { return s.warnings }

// recheck plans the request again and refuses when the plan no longer holds
// or would now do something else, such as when a directory appeared where
// the clone was to go, or a worktree was added that the move would need to
// reconnect.
func (s *Setup) recheck(ctx context.Context) error {
	fresh := PlanSetup(ctx, s.plan.Request)
	if !fresh.Ready() {
		return fmt.Errorf("%s Nothing changed on disk", fresh.Problems[0].Message)
	}
	samePlaces := fresh.Main == s.plan.Main && fresh.Root == s.plan.Root && fresh.Prefix == s.plan.Prefix && fresh.Name == s.plan.Name
	sameChanges := slices.Equal(fresh.Moves, s.plan.Moves) && slices.Equal(fresh.Reconnected, s.plan.Reconnected) &&
		slices.Equal(fresh.Directories, s.plan.Directories)
	if !samePlaces || !sameChanges {
		return errors.New("what set-up would do changed since it was planned, so look at the plan again. Nothing changed on disk")
	}
	return nil
}

func (s *Setup) cloneRepository(ctx context.Context) error {
	source := s.plan.Source.(NewClone)
	if err := s.makeDirectories(filepath.Dir(s.plan.Main)); err != nil {
		return err
	}
	// git removes what it cloned when it fails or is stopped.
	if _, err := gitx.Run(ctx, source.Into, "clone", "--quiet", "--", source.URL, s.plan.Main); err != nil {
		s.removeCreated()
		return fmt.Errorf("clone %s: %s. Nothing changed on disk", source.URL, gitx.Message(err))
	}
	return nil
}

func (s *Setup) moveClone(ctx context.Context) error {
	clone := s.plan.Source.(ExistingClone).Path
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w before the clone moved, so it stays at %s. Nothing changed on disk", setupCancelled{err}, clone)
	}
	if err := s.makeDirectories(filepath.Dir(s.plan.Main)); err != nil {
		return err
	}
	// A rename replaces an empty directory, so make sure none appeared since
	// the plan was checked.
	if exists(s.plan.Main) {
		s.removeCreated()
		return fmt.Errorf("%s appeared since set-up was planned, so the clone stays at %s. Nothing changed on disk", s.plan.Main, clone)
	}
	if err := os.Rename(clone, s.plan.Main); err != nil {
		s.removeCreated()
		return fmt.Errorf("move the clone to %s: %w. It is still at %s, and nothing changed on disk", s.plan.Main, err, clone)
	}
	s.moved = true
	return nil
}

func (s *Setup) repairWorktrees(ctx context.Context) error {
	if err := reconnect(ctx, s.plan.Main, s.otherWorktrees(func(move Move) string { return move.To })); err != nil {
		return s.moveBack(ctx, err)
	}
	return nil
}

// otherWorktrees are the clone's worktrees other than its main one, the ones
// that moved along with it where now puts them, then the ones outside it.
func (s *Setup) otherWorktrees(now func(Move) string) []string {
	var worktrees []string
	for _, move := range s.plan.Moves[1:] {
		worktrees = append(worktrees, now(move))
	}
	return append(worktrees, s.plan.Reconnected...)
}

// reconnect runs git worktree repair in the main worktree at main, naming
// where each of the clone's other worktrees is, so git fixes the links both
// ways whether they hold absolute or relative paths. It then confirms that
// each is connected again.
func reconnect(ctx context.Context, main string, worktrees []string) error {
	args := append([]string{"worktree", "repair"}, worktrees...)
	if _, err := gitx.Run(ctx, main, args...); err != nil {
		return fmt.Errorf("git worktree repair in %s: %s", main, gitx.Message(err))
	}
	return confirmConnected(ctx, main, worktrees)
}

// confirmConnected checks that git lists each of worktrees as a worktree of
// the clone at main, none of them prunable, that from each git finds the
// clone's own git directory, and that the submodules of the clone and of
// each worktree that has them still work.
func confirmConnected(ctx context.Context, main string, worktrees []string) error {
	repository, err := gitx.Run(ctx, main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("read the git directory of %s: %s", main, gitx.Message(err))
	}
	out, err := gitx.Run(ctx, main, "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("read the worktrees of %s: %s", main, gitx.Message(err))
	}
	listed := map[string]bool{} // by real path: whether git can reach it
	for _, worktree := range gitx.ParseWorktrees(out) {
		listed[realPath(worktree.Path)] = !worktree.Prunable
	}

	var disconnected []string
	for _, worktree := range worktrees {
		theirs, err := gitx.Run(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
		reachable := listed[realPath(worktree)]
		findsClone := err == nil && realPath(theirs) == realPath(repository)
		if !reachable || !findsClone {
			disconnected = append(disconnected, worktree)
		}
	}
	if len(disconnected) > 0 {
		return fmt.Errorf("git worktree repair left %s disconnected from the clone at %s", strings.Join(disconnected, ", "), main)
	}

	for _, worktree := range append([]string{main}, worktrees...) {
		if !exists(filepath.Join(worktree, ".gitmodules")) {
			continue
		}
		if _, err := gitx.Run(ctx, worktree, "submodule", "status", "--recursive"); err != nil {
			return fmt.Errorf("the submodules of %s do not work with the clone at %s: %s", worktree, main, gitx.Message(err))
		}
	}
	return nil
}

// moveBack puts a moved clone back where it was after cause stopped the
// set-up, reconnects its worktrees there, and returns cause with where the
// clone is now. It finishes even when the set-up was cancelled.
func (s *Setup) moveBack(ctx context.Context, cause error) error {
	ctx = context.WithoutCancel(ctx)
	clone := s.plan.Source.(ExistingClone).Path
	if err := os.Rename(s.plan.Main, clone); err != nil {
		left := fmt.Sprintf("moving the clone back failed too (%v), so it is at %s, and the context is not registered", err, s.plan.Main)
		if worktrees := s.otherWorktrees(func(move Move) string { return move.To }); len(worktrees) > 0 {
			left += "; to reconnect every one of its worktrees there, run " + repairCommand(s.plan.Main, worktrees)
		}
		return &Remains{Failure: cause, Left: left}
	}
	s.moved = false
	s.removeCreated()
	worktrees := s.otherWorktrees(func(move Move) string { return move.From })
	if err := reconnect(ctx, clone, worktrees); err != nil {
		return &Remains{Failure: cause, Left: fmt.Sprintf("dv moved the clone back to %s, but then %v; to reconnect every one of its worktrees, run %s",
			clone, err, repairCommand(clone, worktrees))}
	}
	return fmt.Errorf("%w. dv moved the clone back to %s, and nothing else changed", cause, clone)
}

// repairCommand is the git command that reconnects the clone at main with
// each of worktrees, written as a shell reads it.
func repairCommand(main string, worktrees []string) string {
	words := []string{"git", "-C", shellWord(main), "worktree", "repair"}
	for _, worktree := range worktrees {
		words = append(words, shellWord(worktree))
	}
	return strings.Join(words, " ")
}

// shellWord is path as one shell word: a backslash before each character a
// shell reads specially, rather than quotes, so a front end that shortens
// the home directory to ~ leaves a word the shell still expands.
func shellWord(path string) string {
	var word strings.Builder
	for _, character := range path {
		plain := unicode.IsLetter(character) || unicode.IsDigit(character) || strings.ContainsRune("/._-+,:@%=~", character)
		if !plain {
			word.WriteByte('\\')
		}
		word.WriteRune(character)
	}
	return word.String()
}

func (s *Setup) register(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return s.unregistered(ctx, setupCancelled{err})
	}
	registered, err := config.Register(ctx, s.plan.registration())
	if err != nil {
		refusal := s.plan.registrationRefusal(err)
		return s.unregistered(ctx, fmt.Errorf("register %s: %w", s.plan.Name, setupRefused{refusal.Message, err}))
	}
	s.context = registered
	// Recency only orders the contexts dv lists, so failing to record it
	// fails nothing.
	_ = registered.MarkOpened()
	return nil
}

// unregistered is err, the reason the set-up did not register its context,
// with what that leaves: a moved clone goes back where it was, and a new
// clone stays where dv cloned it.
func (s *Setup) unregistered(ctx context.Context, err error) error {
	if s.moved {
		return s.moveBack(ctx, err)
	}
	if _, cloned := s.plan.Source.(NewClone); cloned {
		return &Remains{Failure: err, Left: fmt.Sprintf("the new clone is at %s, and nothing else changed; dv init there sets it up", s.plan.Main)}
	}
	return fmt.Errorf("%w. Nothing changed on disk", err)
}

func (s *Setup) createPool(context.Context) error {
	if err := os.MkdirAll(s.plan.Root, 0o755); err != nil {
		return &Remains{
			Failure: fmt.Errorf("create the pool directory: %w", err),
			Left:    fmt.Sprintf("%s is a context now, without worktrees; once that is fixed, dv scale %d adds them", s.plan.Name, s.plan.pooledCount()),
		}
	}
	return nil
}

func (s *Setup) addWorktree(ctx context.Context, path string) error {
	if s.repo == nil {
		repo, err := Open(ctx, s.context)
		if err != nil {
			return s.missingWorktrees(err)
		}
		s.repo = repo
	}
	if err := s.repo.AddSlot(ctx, path); err != nil {
		return s.missingWorktrees(err)
	}
	s.added = append(s.added, path)
	return nil
}

// missingWorktrees is cause with what adding worktrees left: a context with
// fewer than planned.
func (s *Setup) missingWorktrees(cause error) error {
	return &Remains{
		Failure: cause,
		Left: fmt.Sprintf("%s is a context now, with %d of its %d new worktrees; dv scale %d adds the rest",
			s.plan.Name, len(s.added), len(s.plan.NewWorktrees()), s.plan.pooledCount()),
	}
}

func (s *Setup) syncWorktrees(ctx context.Context) error {
	report := s.repo.Sync(ctx, s.added, SyncAuto)
	for _, issue := range report.Issues {
		s.warnings = append(s.warnings, issue.String())
	}
	return nil
}

// makeDirectories makes path and any directory above it that is missing,
// remembering each it made so a failure can remove them again.
func (s *Setup) makeDirectories(path string) error {
	var missing []string
	for dir := path; !exists(dir); dir = filepath.Dir(dir) {
		missing = append(missing, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	for _, dir := range slices.Backward(missing) {
		if err := os.Mkdir(dir, 0o755); err != nil {
			s.removeCreated()
			return fmt.Errorf("create %s: %w. Nothing changed on disk", dir, err)
		}
		s.created = append(s.created, dir)
	}
	return nil
}

// removeCreated removes the directories made for the clone, innermost
// first, as long as they are empty.
func (s *Setup) removeCreated() {
	for _, dir := range slices.Backward(s.created) {
		os.Remove(dir)
	}
	s.created = nil
}
