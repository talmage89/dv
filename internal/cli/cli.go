// Package cli implements dv's command line: the TUI entry point, subcommands
// for scripting, and the handoff that lets the shell change directory.
package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/tui"
)

// exitLegacyPassthrough tells the pre-2.0 shell wrapper "not a cd target, run
// me normally". Already-open shells still have that wrapper loaded.
const exitLegacyPassthrough = 99

// removed maps retired subcommands to why they are gone.
var removed = map[string]string{
	"tidy":     "worktrees are an anonymous pool now, so there is nothing to repack",
	"add":      "use `dv scale <n>`",
	"user":     "use `dv config user [<name>|--unset]`",
	"repo":     repoRetired,
	"branches": "run `dv` for the interface, or `dv ls` for a plain list",
	"migrate":  "the old alias setup is long gone",
	"tutorial": "run `dv` and press ? for keys",
	"prune":    "use `dv sweep`, which now deletes branches deleted on origin too",
}

// session carries per-invocation state.
type session struct {
	ctx      context.Context
	version  string
	legacy   bool   // invoked through the old `__resolve_path` wrapper
	selector string // the context --ctx names, or empty
}

// Main runs dv with args and returns the exit code.
func Main(ctx context.Context, args []string, version string) int {
	s := &session{ctx: ctx, version: version}
	if len(args) > 0 && args[0] == "__resolve_path" {
		s.legacy = true
		return s.resolvePath(args[1:])
	}
	return s.dispatch(args)
}

func (s *session) dispatch(args []string) int {
	selector, args, err := takeSelector(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dv:", err)
		return 2
	}
	s.selector = selector
	if len(args) == 0 {
		return s.runTUI()
	}
	sub, rest := args[0], args[1:]
	if why, ok := removed[sub]; ok {
		fmt.Fprintf(os.Stderr, "dv %s was removed: %s.\n", sub, why)
		return 2
	}
	if worksAnywhere[sub] && selector != "" {
		fmt.Fprintf(os.Stderr, "dv: dv %s works anywhere, so it takes no --ctx\n", sub)
		return 2
	}
	switch sub {
	case "-h", "--help", "help":
		fmt.Print(usage)
		return 0
	case "-v", "--version", "version":
		fmt.Println("dv", s.version)
		return 0
	case "shell-init":
		fmt.Print(shellInit)
		return 0
	case "install":
		return install(rest)
	case "init":
		return s.initClone(rest)
	case "clone":
		return s.cloneRepository(rest)
	case "contexts":
		return s.contexts(rest)
	case "config":
		return s.config(rest)
	case "ls":
		if len(rest) > 0 {
			fmt.Fprintln(os.Stderr, "usage: dv ls")
			return 2
		}
		return s.withSnapshot(s.ls)
	case "new":
		return s.withRepo(func(r *pool.Repo) int { return s.newBranch(r, rest) })
	case "main":
		return s.withRepo(func(r *pool.Repo) int { return s.cd(r.Main) })
	case "exec", "run":
		return s.withRepo(func(r *pool.Repo) int { return s.exec(r, rest) })
	case "log":
		return s.withRepo(func(r *pool.Repo) int { return s.log(r, rest) })
	case "sync":
		return s.withRepo(func(r *pool.Repo) int { return s.sync(r, rest) })
	case "unsync":
		return s.withRepo(func(r *pool.Repo) int { return s.unsync(r, rest) })
	case "sweep":
		return s.withRepo(func(r *pool.Repo) int { return s.sweep(r, rest) })
	case "park", "unpark":
		return s.withRepo(func(r *pool.Repo) int { return s.park(r, sub, rest) })
	case "scale":
		return s.withRepo(func(r *pool.Repo) int { return s.scale(r, rest) })
	}
	if _, err := strconv.Atoi(sub); err == nil {
		fmt.Fprintln(os.Stderr, "dv <N> was removed: worktrees no longer have meaningful numbers. Use `dv <branch>` or the interface.")
		return 2
	}
	if strings.HasPrefix(sub, "-") {
		fmt.Fprintf(os.Stderr, "dv: unknown flag %s\n\n%s", sub, usage)
		return 2
	}
	return s.withRepo(func(r *pool.Repo) int { return s.checkout(r, sub) })
}

const usage = `dv — a pool of git worktrees for each repository it manages

  dv                     open the interface
  dv <branch>            go to <branch>, checking it out into a free worktree if needed
  dv new [--base <ref>] <branch>
                         create <branch> from the base ref (or <ref>) in a free
                         worktree and go there
  dv main                go to the main worktree

  dv ls                  list checked-out and parked branches, most recent first
  dv park <branch>       free <branch>'s worktree but keep it listed
  dv unpark <branch>     take the park mark off <branch>
  dv sweep [--force] [--no-fetch]
                         remove branches deleted on origin; free worktrees holding
                         branches with no commit of yours (--force discards a
                         deleted branch's changes, --no-fetch uses the last fetch)
  dv scale [<n>]         show or change the number of pooled worktrees
  dv exec [-x <dir>]... <command>
                         run a command in every worktree, one after another (dv run
                         does the same)
  dv sync [env|claude] [--force]
                         sync .env and .claude into every worktree
  dv unsync claude       remove the .claude links
  dv log                 list what dv did in this context, newest first

  dv init [<dir>] [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]
                         set up the clone at <dir> (default: here) as a context; when
                         the template moves the clone, dv shows the plan and asks first
  dv clone <url> [--template <name>] [--pool <name>] [--worktrees <n>] [--yes]
                         clone <url> into this directory and set it up as a context
  dv contexts            list the contexts, most recently opened first
  dv contexts forget <name>
                         forget a context: delete its settings, env suffix, action log
                         and exec history, and keep its directories

  dv config [--local] [<key> [<value> | --unset]]
                         show the settings for this context and for all contexts, or
                         change one where it belongs; --local overrides a setting for
                         all contexts in this context only
  dv config env          edit this context's env suffix in $EDITOR, then sync .env
  dv install [--write]   set up the shell integration (needed for dv to change directory)
  dv shell-init          print the shell function (eval "$(dv shell-init)")
  dv version
  dv help

Each repository dv manages is a context, found from where you stand: any worktree
of its clone, or anywhere under its pool directory. --ctx <name|path> before or
after a command picks one instead, and DEV_REPO picks one for a shell. help,
version, install, shell-init, init, clone and contexts work anywhere.

Templates place a new context: nested (the default) puts the clone and its
worktrees in one pool directory, beside keeps the clone where it is with the pool
next to it, and main is nested with the clone named main. Your own go in
templates/<name> in the settings directory, as main, root and prefix lines using
{pool} and {repo}.
`

// worksAnywhere are the commands that need no context, so --ctx does not
// apply to them.
var worksAnywhere = map[string]bool{
	"-h": true, "--help": true, "help": true, "-v": true, "--version": true, "version": true,
	"install": true, "shell-init": true, "init": true, "clone": true, "contexts": true,
}

// takeSelector takes --ctx <name|path> (or --ctx=<name|path>) out of args,
// before the command or among its own arguments, and returns what it
// names, empty when it is not given. It stops at --, and at the command dv
// exec runs, whose arguments are never dv's.
func takeSelector(args []string) (string, []string, error) {
	const flagName = "--ctx"
	selector := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value, inline := strings.CutPrefix(arg, flagName+"=")
		switch {
		case arg == "--":
			return selector, append(rest, args[i:]...), nil
		case arg == flagName && i+1 < len(args):
			selector = args[i+1]
			i++
		case inline && value != "":
			selector = value
		case arg == flagName || inline:
			return "", nil, errors.New("--ctx needs a context's name or a path inside one")
		default:
			rest = append(rest, arg)
			if beginsCommand(rest) {
				return selector, append(rest, args[i+1:]...), nil
			}
		}
	}
	return selector, rest, nil
}

// beginsCommand reports whether the last of args begins the command dv exec
// runs: the first argument after exec that is neither one of its flags nor
// a flag's value.
func beginsCommand(args []string) bool {
	if len(args) < 2 || (args[0] != "exec" && args[0] != "run") {
		return false
	}
	last, previous := args[len(args)-1], args[len(args)-2]
	excludedDir := previous == "-x" || previous == "--exclude"
	return !strings.HasPrefix(last, "-") && !excludedDir
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "dv:", err)
	return 1
}

// withRepo runs fn on the repository of the context dv is in, and refuses
// outside a context.
func (s *session) withRepo(fn func(*pool.Repo) int) int {
	return s.inContext(func(dvContext config.Context) int {
		repo, err := s.open(dvContext)
		if err != nil {
			return fail(err)
		}
		return fn(repo)
	})
}

// withSnapshot runs fn on the snapshot of the pool taken as the repository
// of the context dv is in opened, and refuses outside a context.
func (s *session) withSnapshot(fn func(*pool.Snapshot) int) int {
	return s.inContext(func(dvContext config.Context) int {
		_, snap, err := s.openSnapshot(dvContext)
		if err != nil {
			return fail(err)
		}
		return fn(snap)
	})
}

// inContext runs fn on the context dv is in, and refuses outside one.
func (s *session) inContext(fn func(config.Context) int) int {
	notice, location, basis, err := s.locate()
	printNotice(notice.take())
	if err != nil {
		return fail(err)
	}
	in, ok := location.(config.InContext)
	if !ok {
		return fail(s.notInContext(location, basis))
	}
	return fn(in.Context)
}

// open opens a context's repository and records that it was opened.
func (s *session) open(dvContext config.Context) (*pool.Repo, error) {
	repo, err := pool.Open(s.ctx, dvContext)
	if err != nil {
		return nil, openFailure(dvContext, err)
	}
	// Recency only orders the contexts dv lists, so failing to record it is
	// not worth failing the command.
	_ = dvContext.MarkOpened()
	return repo, nil
}

// openSnapshot opens a context's repository as open does, with the snapshot
// of its pool taken as it opened.
func (s *session) openSnapshot(dvContext config.Context) (*pool.Repo, *pool.Snapshot, error) {
	repo, snap, err := pool.OpenSnapshot(s.ctx, dvContext)
	if repo == nil {
		return nil, nil, openFailure(dvContext, err)
	}
	_ = dvContext.MarkOpened()
	return repo, snap, err
}

// openFailure is why a context's repository did not open. A main clone that
// is gone is said plainly, with where dv expected it and how to recover.
func openFailure(dvContext config.Context, err error) error {
	var missing *pool.CloneMissingError
	if !errors.As(err, &missing) {
		return err
	}
	name := dvContext.Name()
	return fmt.Errorf("%s cannot open: its main clone is missing from %s. Put the clone back there, or forget the context with dv contexts forget %s, which leaves its directories as they are",
		name, tildify(missing.Main), name)
}

// notInContext explains why the command line refuses to run where dv stands,
// naming the contexts it could run in.
func (s *session) notInContext(location config.Location, basis config.Basis) error {
	// locate has warned about any context it left out.
	registered, _, err := config.Contexts(s.ctx)
	if err != nil {
		return err
	}
	chosenBy := map[config.Basis]string{
		config.FromEnvironment: "$" + config.SelectorEnvVar,
		config.FromSelector:    "--ctx " + s.selector,
	}[basis]

	situation, recovery := "not in a context", "Run dv inside one"
	switch place := location.(type) {
	case config.InRepository:
		clone := tildify(place.Main)
		if chosenBy == "" {
			situation += ": " + clone + " is a clone dv does not manage yet"
			recovery = "Run dv init to set it up"
		} else {
			situation += ": " + chosenBy + " points into " + clone + ", a clone dv does not manage yet"
			recovery = "Run dv init " + clone + " to set it up"
		}
	case config.Elsewhere:
		if chosenBy != "" {
			situation += ": " + chosenBy + " is not inside one"
		}
	}
	if len(registered) == 0 {
		if _, inClone := location.(config.InRepository); !inClone {
			recovery = "Run dv init inside a clone, or dv clone <url>, to set one up"
		}
		return fmt.Errorf("%s. %s", situation, recovery)
	}
	names := make([]string, len(registered))
	for i, known := range registered {
		names[i] = known.Name()
	}
	return fmt.Errorf("%s. %s, or pass --ctx with one of: %s", situation, recovery, strings.Join(names, ", "))
}

// cd hands a directory to the shell integration.
func (s *session) cd(path string) int {
	if f := os.Getenv("DV_CD_FILE"); f != "" {
		if err := os.WriteFile(f, []byte(path), 0o600); err != nil {
			return fail(err)
		}
		return 0
	}
	if s.legacy {
		fmt.Println(path)
		return 0
	}
	fmt.Fprintf(os.Stderr, "dv: shell integration not installed (see `dv install`), so run:\n  cd %s\n", path)
	return 0
}

func canCD(legacy bool) bool { return legacy || os.Getenv("DV_CD_FILE") != "" }

// runTUI runs the interface: the home screen inside a context, else the
// context picker, which offers to set up the clone dv stands in when it is
// not a context yet. Moving between the picker and a context's home screen
// happens inside the interface, until it quits or changes the shell's
// directory.
func (s *session) runTUI() int {
	var opts []tea.ProgramOption
	var out io.Writer = os.Stdout
	// Under the legacy wrapper stdout is captured, so draw on the terminal
	// directly and keep stdout for the cd target.
	if !term.IsTerminal(os.Stdout.Fd()) || !term.IsTerminal(os.Stdin.Fd()) {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return fail(errors.New("the interface needs a terminal"))
		}
		defer tty.Close()
		opts = append(opts, tea.WithInput(tty), tea.WithOutput(tty))
		out = tty
	}
	notice, location, _, err := s.locate()
	// The interface shows the notice once it opens, so it is taken only as
	// the interface starts. When it fails before showing it, or may have, the
	// terminal shows the notice with the error.
	failWithNotice := func(err error) int {
		printNotice(notice.take())
		return fail(err)
	}
	if err != nil {
		return failWithNotice(err)
	}
	options := tui.Options{Version: s.version, CanCD: canCD(s.legacy), Notice: notice.take()}
	var res tui.Result
	if in, inContext := location.(config.InContext); inContext {
		res, err = s.runHome(in.Context, options, opts)
	} else {
		res, err = tui.RunPicker(s.ctx, location, options, opts...)
	}
	// Zellij keeps one kitty keyboard flag per screen rather than a stack, so
	// the TUI's flag can survive onto the main screen and the shell then gets
	// Ctrl+L as ESC[108;5u. Reset both keyboard protocols back on the shell's screen.
	_, _ = io.WriteString(out, ansi.ResetModifyOtherKeys+ansi.PopKittyKeyboard(1))
	if err != nil {
		return failWithNotice(err)
	}
	if res.Note != "" {
		fmt.Fprintln(os.Stderr, res.Note)
	}
	if res.Exit == tui.ExitCD {
		return s.cd(res.CD)
	}
	return 0
}

// runHome opens a context's home screen.
func (s *session) runHome(dvContext config.Context, options tui.Options, opts []tea.ProgramOption) (tui.Result, error) {
	repo, snap, err := s.openSnapshot(dvContext)
	if err != nil {
		return tui.Result{}, err
	}
	return tui.Run(s.ctx, repo.Config, repo, snap, options, opts...)
}

// resolvePath implements the protocol of the pre-2.0 wrapper: print a
// directory and exit 0 to cd, or exit 99 to be re-run without capture.
func (s *session) resolvePath(args []string) int {
	if len(args) == 0 {
		return s.runTUI()
	}
	switch args[0] {
	case "main", "new":
		return s.dispatch(args)
	}
	if _, err := strconv.Atoi(args[0]); err == nil {
		return s.dispatch(args)
	}
	if isSubcommand(args[0]) {
		return exitLegacyPassthrough
	}
	return s.dispatch(args)
}

func isSubcommand(name string) bool {
	if _, ok := removed[name]; ok {
		return true
	}
	switch name {
	case "-h", "--help", "help", "-v", "--version", "version", "shell-init", "install", "config",
		"ls", "run", "exec", "log", "sync", "unsync", "sweep", "park", "unpark", "scale",
		"init", "clone", "contexts":
		return true
	}
	return strings.HasPrefix(name, "-")
}

// --- subcommands -------------------------------------------------------------------

func (s *session) checkout(r *pool.Repo, branch string) int {
	res, err := r.Checkout(s.ctx, branch, func() pool.Nearness { return r.NearnessTo(s.ctx, "refs/heads/"+branch) })
	if err != nil {
		return fail(err)
	}
	if res.Moved {
		fmt.Fprintf(os.Stderr, "Checked out %s\n", branch)
		record(r, res.Entry(branch))
	}
	return s.cd(res.Path)
}

// record appends entry to the action log, as the interface does for each
// action, so dv log and the log screen's undo see what the command line did
// too. A log dv cannot write warns and fails nothing: the action is done.
func record(r *pool.Repo, entry pool.Action) {
	if err := r.RecordAction(entry); err != nil {
		fmt.Fprintln(os.Stderr, "dv: could not record it in the action log:", err)
	}
}

func (s *session) newBranch(r *pool.Repo, args []string) int {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	base := fs.String("base", "", "ref to start from (default: the configured base)")
	if err := fs.Parse(reorder(fs, args)); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: dv new [--base <ref>] <branch>")
		return 2
	}
	path, err := r.NewBranch(s.ctx, fs.Arg(0), *base, r.NearnessTo(s.ctx, cmp.Or(*base, r.Base)))
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(os.Stderr, "Created %s\n", fs.Arg(0))
	record(r, pool.NewBranchEntry(fs.Arg(0), path))
	return s.cd(path)
}

// reorder moves flags before positional arguments, so the standard flag
// package reads `dv new foo --base x` as it reads `dv new --base x foo`. A
// flag takes the argument after it as its value unless set declares it
// boolean or it carries its value after =. Everything from -- on stays
// positional.
func reorder(set *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if takesValue(set, name) && !hasValue && i+1 < len(args) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return append(flags, positional...)
}

// takesValue reports whether the flag set defines name as a flag that is
// not boolean, so its value is the next argument.
func takesValue(set *flag.FlagSet, name string) bool {
	defined := set.Lookup(name)
	if defined == nil {
		return false
	}
	boolean, isBoolean := defined.Value.(interface{ IsBoolFlag() bool })
	return !isBoolean || !boolean.IsBoolFlag()
}

func (s *session) ls(snap *pool.Snapshot) int {
	var paths []string
	for _, b := range snap.CheckedOut() {
		paths = append(paths, b.Worktree)
	}
	statuses := map[string]pool.Status{}
	var mu sync.Mutex
	pool.StatusAll(s.ctx, paths, func(p string, st pool.Status) {
		mu.Lock()
		statuses[p] = st
		mu.Unlock()
	})
	color := term.IsTerminal(os.Stdout.Fd())
	paint := func(code, text string) string {
		if !color || text == "" {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	printRow := func(b *pool.Branch, marker string) {
		fmt.Printf("%s %-4s %s\n", marker, ago(b.LastActive), b.Name)
	}
	for _, b := range snap.CheckedOut() {
		marker := " "
		if st := statuses[b.Worktree]; st.Dirty {
			marker = paint("31", "*")
		} else if st.Err != "" {
			marker = paint("33", "?")
		}
		printRow(b, marker)
	}
	if parked := snap.Parked(); len(parked) > 0 {
		fmt.Println(paint("2", "parked"))
		for _, b := range parked {
			printRow(b, " ")
		}
	}
	return 0
}

func (s *session) exec(r *pool.Repo, args []string) int {
	exclude := map[string]bool{}
	for len(args) >= 2 && (args[0] == "-x" || args[0] == "--exclude") {
		exclude[args[1]] = true
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: dv exec [-x <dir>]... <command> [args...]")
		return 2
	}
	snap, err := r.Snapshot(s.ctx)
	if err != nil {
		return fail(err)
	}
	failed := 0
	targets := append([]pool.Slot{snap.Main}, snap.Slots...)
	for _, sl := range targets {
		if exclude[sl.Name] || sl.Missing {
			continue
		}
		cmd := exec.CommandContext(s.ctx, args[0], args[1:]...)
		cmd.Dir = sl.Path
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = r.CommandEnv(sl.Path, sl.Branch)
		if err := cmd.Run(); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "dv: %s: %v\n", sl.Name, err)
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// log prints the context's action log, newest first: when, what (marking
// an action that failed yet left a stash, and one that undid another), the
// branch and the commit it pointed at, the worktree, and any stash dv made.
func (s *session) log(r *pool.Repo, args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: dv log")
		return 2
	}
	actions, err := r.Actions()
	if err != nil {
		return fail(err)
	}
	if len(actions) == 0 {
		fmt.Printf("dv has recorded no actions in %s yet.\n", r.Name())
		return 0
	}
	rows := make([][]string, len(actions))
	for i, action := range actions {
		what := string(action.Kind)
		if action.By != "" {
			what += " by " + string(action.By)
		}
		switch {
		case action.Failed:
			what += ", failed"
		case !action.Undoes.IsZero():
			what += ", an undo"
		}
		stash := ""
		if action.Stash != "" {
			stash = "stash " + shortCommit(action.Stash)
		}
		worktree := ""
		if action.Worktree != "" {
			worktree = filepath.Base(action.Worktree)
		}
		rows[i] = []string{action.Time.Local().Format("2006-01-02 15:04"), what, action.Branch, shortCommit(action.Commit), worktree, stash}
	}
	printTable(rows, 2)
	return 0
}

// shortCommit abbreviates a full commit hash as git log does by default.
func shortCommit(commit string) string {
	const shown = 7
	if len(commit) > shown {
		return commit[:shown]
	}
	return commit
}

func (s *session) syncTargets(r *pool.Repo) ([]string, error) {
	snap, err := r.Snapshot(s.ctx)
	if err != nil {
		return nil, err
	}
	paths := []string{snap.Main.Path}
	for _, sl := range snap.Slots {
		if !sl.Missing {
			paths = append(paths, sl.Path)
		}
	}
	return paths, nil
}

func (s *session) sync(r *pool.Repo, args []string) int {
	mode := pool.SyncAuto
	what := ""
	for _, a := range args {
		switch a {
		case "--force", "-f":
			mode = pool.SyncForce
		case "env", "claude":
			what = a
		default:
			fmt.Fprintln(os.Stderr, "usage: dv sync [env|claude] [--force]")
			return 2
		}
	}
	paths, err := s.syncTargets(r)
	if err != nil {
		return fail(err)
	}
	var rep pool.SyncReport
	switch what {
	case "env":
		rep = r.SyncEnv(paths, mode)
	case "claude":
		rep = r.SyncClaude(s.ctx, paths, mode)
	default:
		rep.Merge(r.SyncEnv(paths, mode))
		rep.Merge(r.SyncClaude(s.ctx, paths, mode))
	}
	return printSyncReport(rep)
}

// printSyncReport prints what a sync changed and what it could not do, and
// returns the exit code: 1 when it could not do something.
func printSyncReport(report pool.SyncReport) int {
	for _, change := range report.Changes {
		fmt.Println(change)
	}
	for _, issue := range report.Issues {
		fmt.Fprintln(os.Stderr, "warning:", issue)
	}
	if len(report.Changes) == 0 && len(report.Issues) == 0 {
		fmt.Println("Everything is in sync.")
	}
	if len(report.Issues) > 0 {
		return 1
	}
	return 0
}

func (s *session) unsync(r *pool.Repo, args []string) int {
	if len(args) != 1 || args[0] != "claude" {
		fmt.Fprintln(os.Stderr, "usage: dv unsync claude")
		return 2
	}
	paths, err := s.syncTargets(r)
	if err != nil {
		return fail(err)
	}
	for _, p := range paths[1:] {
		n, err := removeLinks(p + "/.claude")
		if err != nil {
			fmt.Fprintf(os.Stderr, "dv: %s: %v\n", p, err)
			continue
		}
		if n > 0 {
			fmt.Printf("%s: removed %d link(s)\n", p, n)
		}
	}
	return 0
}

func (s *session) sweep(r *pool.Repo, args []string) int {
	force, fetch := false, true
	for _, a := range args {
		switch a {
		case "--force", "-f":
			force = true
		case "--no-fetch":
			fetch = false
		default:
			fmt.Fprintln(os.Stderr, "usage: dv sweep [--force] [--no-fetch]")
			return 2
		}
	}
	if fetch {
		fmt.Println("Fetching origin…")
		if err := r.Fetch(s.ctx); err != nil {
			fmt.Fprintln(os.Stderr, "dv:", err, "(using the last fetch)")
		}
	}
	cands, err := r.SweepCandidates(s.ctx)
	if err != nil {
		return fail(err)
	}
	if len(cands) == 0 {
		fmt.Println("Nothing to sweep.")
		return 0
	}
	code := 0
	for _, c := range cands {
		switch {
		case c.InMain:
			fmt.Printf("skip     %s (checked out in the main worktree)\n", c.Branch)
			continue
		case c.Status.Err != "":
			fmt.Printf("skip     %s (status unreadable: %s)\n", c.Branch, c.Status.Err)
			continue
		case c.Parked:
			fmt.Printf("skip     %s (parked; unpark it or sweep from the interface)\n", c.Branch)
			continue
		case len(c.Sessions) > 0:
			fmt.Printf("skip     %s (Claude is running there; sweep it from the interface)\n", c.Branch)
			continue
		case c.Status.Dirty && !c.Gone:
			fmt.Printf("skip     %s (uncommitted changes)\n", c.Branch)
			continue
		case c.Status.Dirty && !force:
			fmt.Printf("skip     %s (uncommitted changes; --force discards them)\n", c.Branch)
			continue
		}
		changes := pool.RefuseChanges
		if force && c.Status.Dirty {
			changes = pool.DiscardChanges
		}
		freed, err := r.Sweep(s.ctx, c, changes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed   %s: %v\n", c.Branch, err)
			code = 1
			continue
		}
		record(r, freed.SweepEntry(c))
		if c.Gone {
			fmt.Printf("deleted  %s\n", c.Branch)
		} else {
			fmt.Printf("freed    %s (%s)\n", c.Branch, filepath.Base(c.Worktree))
		}
	}
	return code
}

func (s *session) park(r *pool.Repo, sub string, args []string) int {
	if len(args) != 1 {
		fmt.Fprintf(os.Stderr, "usage: dv %s <branch>\n", sub)
		return 2
	}
	branch := args[0]
	if sub == "park" {
		freed, err := r.Park(s.ctx, branch, pool.RefuseChanges)
		if err != nil {
			return fail(err)
		}
		record(r, freed.Entry(pool.ActionPark, branch))
	} else {
		snap, err := r.Snapshot(s.ctx)
		if err != nil {
			return fail(err)
		}
		if err := r.Unpark(s.ctx, branch); err != nil {
			return fail(err)
		}
		commit := ""
		if known := snap.Branches[branch]; known != nil {
			commit = known.Commit
		}
		record(r, pool.UnparkEntry(branch, commit))
	}
	fmt.Printf("%sed %s\n", sub, branch)
	return 0
}

func (s *session) scale(r *pool.Repo, args []string) int {
	snap, err := r.Snapshot(s.ctx)
	if err != nil {
		return fail(err)
	}
	if len(args) == 0 {
		fmt.Printf("%d pooled worktrees in %s\n", len(snap.Slots), r.Root)
		return 0
	}
	target, err := strconv.Atoi(args[0])
	if err != nil || target < 0 {
		fmt.Fprintln(os.Stderr, "usage: dv scale [<n>]")
		return 2
	}
	var paths []string
	for _, sl := range snap.Slots {
		paths = append(paths, sl.Path)
	}
	statuses := map[string]pool.Status{}
	var mu sync.Mutex
	pool.StatusAll(s.ctx, paths, func(p string, st pool.Status) {
		mu.Lock()
		statuses[p] = st
		mu.Unlock()
	})
	plan := r.PlanScale(snap, target, statuses, pool.Sessions(s.ctx, paths))
	if len(plan.Add) > 0 {
		if err := r.PrepareAdd(s.ctx); err != nil {
			return fail(err)
		}
	}
	code := 0
	var added []string
	for _, slot := range plan.Add {
		if err := r.AddSlot(s.ctx, slot.Path); err != nil {
			fmt.Fprintln(os.Stderr, "dv:", err)
			code = 1
			continue
		}
		added = append(added, slot.Path)
		record(r, pool.AddedByScale(slot.Path))
		fmt.Println("created", slot.Path)
	}
	for _, sl := range plan.Remove {
		removed, err := r.RemoveSlot(s.ctx, sl)
		if removed {
			record(r, pool.RemovedByScale(sl.Path))
			fmt.Println("removed", sl.Path)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "dv:", err)
			code = 1
		}
	}
	if plan.Shortfall > 0 {
		fmt.Fprintf(os.Stderr, "dv: kept %d worktrees that hold branches, have changes, or run Claude\n", plan.Shortfall)
		code = 1
	}
	if len(added) > 0 {
		rep := r.Sync(s.ctx, added, pool.SyncAuto)
		for _, i := range rep.Issues {
			fmt.Fprintln(os.Stderr, "warning:", i)
		}
	}
	return code
}
