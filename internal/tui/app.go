// Package tui is dv's full-screen interface.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// Options configure the TUI.
type Options struct {
	Version string
	// CanCD is false when dv runs without the shell integration, in which case
	// opening a worktree cannot change the shell's directory.
	CanCD bool
	// Notice is shown on its own page when the interface opens, until a key
	// closes it: what carrying over an older dv's settings wrote.
	Notice []string
}

// Result is what the TUI hands back to the caller when it exits.
type Result struct {
	Exit Exit   // how the interface ended
	CD   string // with ExitCD, the directory the shell should change into
	Note string // what happened, and failures no screen showed, for stderr after the screen clears
}

// Exit is how the interface ended, which tells the command line what to do
// next.
type Exit int

const (
	// ExitQuit ends dv where it started.
	ExitQuit Exit = iota
	// ExitCD ends dv in Result.CD.
	ExitCD
)

// Run starts the TUI and blocks until it exits. Asked to quit while actions
// work, the interface stays open until they end (see holdQuit), unless a
// further ctrl+c after cancelling them closes it at once; Run then says on
// stderr what it still waits for. Failures the user could not read on the
// screen, because they came while it waited to quit or after it closed, are
// in Result.Note, or in the error when the interface itself failed.
func Run(ctx context.Context, cfg *config.Config, repo *pool.Repo, opts Options, progOpts ...tea.ProgramOption) (Result, error) {
	app, err := newApp(ctx, cfg, repo, opts)
	if err != nil {
		return Result{}, err
	}
	return app.run(progOpts)
}

// run runs the interface until it exits, as Run describes.
func (a *App) run(progOpts []tea.ProgramOption) (Result, error) {
	defer a.cancel()
	p := tea.NewProgram(a, append([]tea.ProgramOption{tea.WithContext(a.ctx), tea.WithFilter(a.holdQuit)}, progOpts...)...)
	_, err := p.Run()
	return a.closed(err)
}

// closed is how the interface ended once its program has, err being why the
// program failed: it waits for actions' work still going, then takes what
// that work reported after the interface closed.
func (a *App) closed(err error) (Result, error) {
	if err != nil {
		// The interface ended without waiting for its actions, as on a signal.
		a.cancelActions()
	}
	if a.closedEarly {
		a.reportStillRunning()
	}
	a.unseenFailures = append(a.heldFailures, a.unseenFailures...)
	// An action's git work must end rather than die with the process. With
	// the terminal back to normal, ctrl+c ends dv without waiting.
	a.running.Wait()
	a.noteLateResults()
	if err != nil {
		return Result{}, errors.Join(append([]error{err}, a.unseenFailures...)...)
	}
	a.closeContext()
	return a.result(), nil
}

// result is how the interface ended. Quitting after a set-up moved the clone
// out from under the shell ends in the clone's new place.
func (a *App) result() Result {
	res := Result{Exit: a.exit, CD: a.cdTarget, Note: a.exitNoteLines()}
	if a.exit == ExitQuit && a.changeInto != "" {
		res.Exit, res.CD = ExitCD, a.changeInto
	}
	return res
}

// App is the root model. Screens hold a pointer to it and read shared state
// (snapshot, statuses, live sessions) from it; all mutation happens in Update.
type App struct {
	ctx    context.Context
	cancel context.CancelFunc
	opts   Options
	// cfg is the open context's settings, or outside every context the
	// settings for all contexts.
	cfg  *config.Config
	home string // $HOME, for abbreviating paths
	// now is the time a key arrives, by which a prompt or screen opened by
	// a key decides whether it listens yet.
	now func() time.Time

	// contextState is the open context's, all zero outside every context.
	contextState
	// contextsOpened numbers the contexts the interface has opened, and
	// moves on as each closes, so the report of background work for a
	// context since closed is dropped (see bound), even while no other is
	// open.
	contextsOpened int
	agents         bool // an agent runtime is installed, so the home list shows the sessions column

	w, h  int
	stack []screen
	modal *modal
	// typedOpen guards the screen on top while typing may have opened it.
	typedOpen *typedOpen
	toast     *toast
	spinner   spinner.Model

	actions        []*runningAction
	actionsStarted int
	running        sync.WaitGroup // action work in flight, which Run waits for

	exit     Exit
	cdTarget string
	exitNote string
	// changeInto is where a set-up the picker ran has the shell change into
	// once dv ends, from its steps' results.
	changeInto string
	// leaving is set once a request to quit, or to open another context, is
	// held for actions still working; opensNext is that context, nil for a
	// quit. cancelling is set once ctrl+c has cancelled the actions, and
	// closedEarly once a further ctrl+c has closed the interface without
	// waiting for them to end.
	leaving, cancelling, closedEarly bool
	opensNext                        *config.Context
	// unseenFailures came while the interface waited to quit or after it
	// closed, so dv prints them when it exits.
	unseenFailures []error
	// joinedMessages are messages of several lines, such as a failure with
	// git's output, which the message line showed joined into one; dv
	// prints them whole when it exits, as the line may have been too narrow
	// for them.
	joinedMessages []string
	// heldFailures came while opening another context waited for actions,
	// whose message line the leaving status covers, so the next context's
	// screen shows them; were the interface to close first, dv prints them
	// when it exits.
	heldFailures []error

	spinning  bool
	animating bool // the gradient animation loop is scheduled
	blurred   bool // the terminal reported losing focus
	// darkBackground is whether the terminal's background is dark, as it
	// reports when asked; dark until it answers.
	darkBackground bool
}

// contextState is everything the open context owns: its repository, what
// dv has read of its pool, and the background work that keeps that up to
// date. Closing the context zeroes it.
type contextState struct {
	repo *pool.Repo
	// background is what every background read of the open context's pool
	// runs under; closing the context ends it with stopBackground.
	background     context.Context
	stopBackground context.CancelFunc

	// observed is the pool as git last reported it. snap and statuses are
	// what screens show: observed with every running action's prediction
	// applied, so an action shows as landed while git works.
	observed struct {
		snap     *pool.Snapshot
		read     int // the snapshot read that produced snap
		statuses map[string]pool.Status
		passes   map[string]int // the status pass that produced each of statuses
	}
	snap          *pool.Snapshot
	statuses      map[string]pool.Status
	snapshotReads int             // snapshot reads requested so far, which numbers them
	statusPasses  int             // status passes requested so far, which numbers them
	fresh         map[string]bool // statuses computed during this session
	sessions      map[string][]pool.Session
	issues        []pool.SyncIssue

	// filesApart counts, for a free worktree's HEAD and a commit a checkout
	// might put there, the files that differ, as the background measures of
	// nearness found them; refCommits are the commits the base and the jump
	// places' refs pointed at when last resolved, which is still to do again
	// unless refsResolved. measuring is set while a measure runs.
	filesApart   map[pool.CommitPair]int
	refCommits   map[string]string
	refsResolved bool
	measuring    bool

	// sweep is the sweep under way, kept from its start until it ends, on
	// screen or not.
	sweep *sweepScreen
	// forgotten is set once the picker forgot this context, which closes as
	// soon as no action works in it.
	forgotten bool

	fetching       bool
	lastFetch      time.Time
	fetchErr       string
	statusPending  int
	lastStatusPass time.Time
	syncing        bool
}

// newApp is the interface open on repo's context, on its home screen.
func newApp(ctx context.Context, cfg *config.Config, repo *pool.Repo, opts Options) (*App, error) {
	snap, err := repo.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	a := newAppShowing(ctx, cfg, opts, newHome())
	a.takeContext(repo, snap)
	return a, nil
}

// takeContext makes repo the open context, snap being what git last
// reported of its pool, starting from the statuses and sessions its cache
// kept from the last time it was open.
func (a *App) takeContext(repo *pool.Repo, snap *pool.Snapshot) {
	cache := repo.LoadCache()
	a.contextsOpened++
	a.repo = repo
	a.background, a.stopBackground = context.WithCancel(a.ctx)
	a.fresh = map[string]bool{}
	a.filesApart = map[pool.CommitPair]int{}
	a.sessions = cache.Sessions
	a.observed.snap, a.observed.statuses, a.observed.passes = snap, cache.Statuses, map[string]int{}
	a.reshow()
	a.pruneCache()
}

// switchTo closes the open context, if any, and opens dvContext's home
// screen in its place, all in this one interface, so the screen changes
// without clearing. It reads the pool before the home screen shows it, as
// starting dv does. No message carries over to the new screen but the
// failures that came while the switch waited, named with their context. A
// context that cannot open leaves everything as it was and says why, after
// those failures.
func (a *App) switchTo(dvContext config.Context) tea.Cmd {
	held := a.heldFailureNote()
	repo, err := pool.Open(a.ctx, dvContext)
	var snap *pool.Snapshot
	if err == nil {
		snap, err = repo.Snapshot(a.ctx)
	}
	if err != nil {
		failure := err.Error()
		if held != "" {
			failure = held + "; " + failure
		}
		a.notify(levelError, failure)
		return nil
	}
	// Recency only orders the contexts dv lists, so failing to record it is
	// not worth failing the open.
	_ = dvContext.MarkOpened()
	a.closeContext()
	a.cfg = repo.Config
	a.stack, a.typedOpen, a.toast = []screen{newHome()}, nil, nil
	a.takeContext(repo, snap)
	if held != "" {
		a.notify(levelError, held)
	}
	return tea.Batch(a.watchPool(), a.startAnimation())
}

// heldFailureNote takes the failures that came while a switch to another
// context waited, naming the context they came from; empty when none did.
func (a *App) heldFailureNote() string {
	if len(a.heldFailures) == 0 {
		return ""
	}
	var texts []string
	for _, failure := range a.heldFailures {
		texts = append(texts, failure.Error())
	}
	a.heldFailures = nil
	if !a.inContext() {
		return strings.Join(texts, "; ")
	}
	return a.repo.Name() + ": " + strings.Join(texts, "; ")
}

// closeContext closes the open context once no action works in it: it keeps
// the statuses and sessions read for the next time the context opens, ends
// the background reads of its pool, and forgets the rest. What those reads
// report from then on is dropped.
func (a *App) closeContext() {
	if !a.inContext() {
		return
	}
	a.repo.SaveCache(pool.Cache{Statuses: a.observed.statuses, Sessions: a.sessions})
	a.stopBackground()
	if a.sweep != nil {
		a.sweep.cancel()
	}
	// Every action has ended; the ones still listed only wait for reads of
	// this pool to replace their predictions.
	a.actions = nil
	a.contextState = contextState{}
	a.contextsOpened++
}

// closeForgotten closes the open context, which the picker forgot, as soon
// as no action works in it, so setting it up again opens it fresh with the
// settings on disk. The picker stays, now outside every context; were it
// closed meanwhile, a new one opens in its place.
func (a *App) closeForgotten() {
	a.forgotten = true
	if a.working() > 0 {
		return // stepDone closes it once the last action ends
	}
	start := config.InContext{Context: a.repo.Context}
	a.closeContext()
	if shared, err := config.LoadShared(a.ctx); err == nil {
		a.cfg = shared
	}
	if at := a.pickerAt(); at >= 0 {
		a.stack = a.stack[at:]
		return
	}
	a.stack, a.typedOpen = []screen{newPicker(a.ctx, start)}, nil
}

// contextMsg is the report of background work for the opened-th context the
// interface opened.
type contextMsg struct {
	opened int
	msg    tea.Msg
}

// bound ties cmd to the open context: its report reaches the screens only
// while that context is still open.
func (a *App) bound(cmd tea.Cmd) tea.Cmd { return boundTo(a.contextsOpened, cmd) }

// boundTo ties cmd to the opened-th context, for work that reports more
// than once.
func boundTo(opened int, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg { return contextMsg{opened: opened, msg: cmd()} }
}

// newAppShowing is the interface with root as its only screen, open on no
// context until the caller gives it a repository.
func newAppShowing(ctx context.Context, cfg *config.Config, opts Options, root screen) *App {
	ctx, cancel := context.WithCancel(ctx)
	home, _ := os.UserHomeDir()
	a := &App{
		ctx:     ctx,
		cancel:  cancel,
		opts:    opts,
		cfg:     cfg,
		home:    home,
		now:     time.Now,
		stack:   []screen{root},
		spinner: spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(plain)),

		agents:         agentRuntimeInstalled(),
		darkBackground: true,
	}
	if len(opts.Notice) > 0 {
		a.stack = append(a.stack, &noticeScreen{lines: opts.Notice})
	}
	return a
}

// inContext reports whether the interface is open on a context, whose pool
// it reads, watches and syncs. Outside every context, where the picker
// runs, repo is nil and there is no pool.
func (a *App) inContext() bool { return a.repo != nil }

// agentRuntimeInstalled reports whether any registered agent runtime is
// installed on this machine.
func agentRuntimeInstalled() bool {
	for _, runtime := range pool.Runtimes() {
		if runtime.Installed() {
			return true
		}
	}
	return false
}

// pruneCache drops cached entries for worktrees that no longer exist.
func (a *App) pruneCache() {
	valid := map[string]bool{}
	for _, s := range a.snap.All() {
		valid[s.Path] = true
	}
	for p := range a.observed.statuses {
		if !valid[p] {
			delete(a.observed.statuses, p)
		}
	}
	for p := range a.sessions {
		if !valid[p] {
			delete(a.sessions, p)
		}
	}
}

func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.watchPool(), tick(1), a.startAnimation(), tea.RequestBackgroundColor}
	if root, ok := a.stack[0].(initializer); ok {
		cmds = append(cmds, root.init(a))
	}
	return tea.Batch(cmds...)
}

// watchPool starts the background work that brings an open context's pool
// up to date: its sessions, its statuses, a fetch when origin is stale, and
// syncing .env and .claude. Outside every context it does nothing.
func (a *App) watchPool() tea.Cmd {
	if !a.inContext() {
		return nil
	}
	return tea.Batch(a.loadSessions(), a.refreshStatuses(nil), a.maybeFetch(false), a.syncCmd(pool.SyncAuto), a.measureNearness())
}

// rereadPool reads an open context's worktrees and sessions again. Outside
// every context it does nothing.
func (a *App) rereadPool() tea.Cmd {
	if !a.inContext() {
		return nil
	}
	return tea.Batch(a.reloadSnapshot(), a.loadSessions())
}

// animFrame paces the selection gradient: smooth enough to read as motion,
// slow enough to stay cheap. It stops while the terminal is unfocused.
const animFrame = 80 * time.Millisecond

type animMsg struct{}

func animate() tea.Cmd {
	return tea.Tick(animFrame, func(time.Time) tea.Msg { return animMsg{} })
}

func (a *App) startAnimation() tea.Cmd {
	setPalette(a.cfg.String(config.KeyPalette), a.darkBackground)
	if gradientStill || a.animating {
		return nil
	}
	a.animating = true
	return animate()
}

func (a *App) top() screen { return a.stack[len(a.stack)-1] }

// push opens s on top. The message line's message belongs to the screen
// it came on, so opening another clears it.
func (a *App) push(s screen) tea.Cmd {
	a.stack, a.toast = append(a.stack, s), nil
	if i, ok := s.(initializer); ok {
		return i.init(a)
	}
	return nil
}

func (a *App) pop() {
	if len(a.stack) > 1 {
		a.stack = a.stack[:len(a.stack)-1]
	}
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m, cmd := a.update(msg)
	// The spinner only ticks while something is in flight, so an idle
	// screen does not redraw ten times a second.
	if !a.spinning && a.active() {
		a.spinning = true
		cmd = tea.Batch(cmd, a.spinner.Tick)
	}
	return m, cmd
}

// active reports whether anything shown with a spinner is in progress.
func (a *App) active() bool {
	if a.working() > 0 || a.fetching || a.checkingWorktrees() || a.syncing {
		return true
	}
	if an, ok := a.top().(interface{ animating() bool }); ok {
		return an.animating()
	}
	return false
}

func (a *App) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.w, a.h = msg.Width, msg.Height
	case spinner.TickMsg:
		if !a.active() {
			a.spinning = false
			return a, nil
		}
		var cmd tea.Cmd
		a.spinner, cmd = a.spinner.Update(msg)
		return a, cmd
	case tickMsg:
		if a.toast != nil && time.Now().After(a.toast.until) {
			a.toast = nil
		}
		cmds := []tea.Cmd{tick(msg.n + 1)}
		if msg.n%5 == 0 {
			cmds = append(cmds, a.rereadPool())
		}
		return a, tea.Batch(cmds...)
	case animMsg:
		if a.blurred || gradientStill {
			a.animating = false
			return a, nil
		}
		gradientShift = math.Mod(gradientShift+gradientSpeed*animFrame.Seconds(), gradientPeriod*1000)
		return a, animate()
	case tea.BackgroundColorMsg:
		a.darkBackground = msg.IsDark()
		setPalette(a.cfg.String(config.KeyPalette), a.darkBackground)
	case previewDueMsg, previewLoadedMsg:
		// The preview belongs to the home screen, which may be under another.
		return a, a.stack[0].update(a, msg)
	case tea.BlurMsg:
		a.blurred = true // the animation loop stops at its next frame
	case tea.FocusMsg:
		// Coming back to the terminal is the moment state is most likely
		// stale. Multiplexers report focus on every pane switch, so the
		// expensive status pass is throttled.
		a.blurred = false
		cmds := []tea.Cmd{a.rereadPool(), a.startAnimation()}
		if a.inContext() && time.Since(a.lastStatusPass) > 30*time.Second {
			cmds = append(cmds, a.refreshStatuses(nil))
		}
		return a, tea.Batch(cmds...)
	case snapshotMsg:
		if msg.err != nil {
			a.notify(levelError, "dv could not read the pool again: "+msg.err.Error())
			return a, nil
		}
		a.observeSnapshot(msg.snap, msg.read)
		return a, a.measureNearness()
	case nearnessMeasuredMsg:
		a.tookNearness(msg)
	case statusMsg:
		a.observeStatus(msg.path, msg.st, msg.pass)
		a.fresh[msg.path] = true
		if msg.next != nil {
			return a, tea.Batch(msg.next, a.forward(msg))
		}
	case statusDoneMsg:
		a.statusPending--
	case sessionsMsg:
		a.sessions = msg.sessions
	case fetchDoneMsg:
		a.fetching = false
		a.lastFetch = time.Now()
		if msg.err != nil {
			a.fetchErr = msg.err.Error()
			return a, a.routeSweep(msg)
		}
		a.fetchErr, a.refsResolved = "", false
		return a, tea.Batch(a.reloadSnapshot(), a.routeSweep(msg))
	case sweepFetchMsg, sweepListMsg, sweepCloseMsg, sweepHeldMsg:
		return a, a.routeSweep(msg)
	case syncDoneMsg:
		a.syncing = false
		a.issues = msg.report.Issues
		switch {
		case msg.suffixEdited:
			a.notify(envSuffixSynced(msg.report))
		case msg.force && len(msg.report.Issues) == 0:
			a.notify(levelInfo, fmt.Sprintf("Synced (%s)", plural(len(msg.report.Changes), "change", "changes")))
		}
	case stepDoneMsg:
		return a, a.stepDone(msg)
	case listeningMsg:
		return a, nil // the redraw is all it asks for
	case commitsCountedMsg:
		msg.prompt.counted(msg.count, msg.err)
		return a, nil
	case configSavedMsg:
		return a, a.takeSettings(msg)
	case contextsLoadedMsg:
		// Each belongs to the picker that asked, which takes it even under
		// the set-up screen or once closed.
		return a, msg.picker.update(a, msg)
	case contextsCountedMsg:
		return a, msg.picker.update(a, msg)
	case contextsFreeCountedMsg:
		return a, msg.picker.update(a, msg)
	case contextMsg:
		if msg.opened != a.contextsOpened {
			return a, nil // from a context since closed
		}
		return a.update(msg.msg)
	case quitHeldMsg:
		// A quit wins over opening another context.
		a.leaving, a.modal, a.opensNext = true, nil, nil
		return a, nil
	case tea.KeyPressMsg:
		if a.leaving {
			if msg.String() == "ctrl+c" {
				return a, a.interruptLeaving()
			}
			return a, nil
		}
		if a.modal != nil {
			return a, a.modal.update(a, msg)
		}
		if msg.String() != "ctrl+c" {
			if cmd, took := a.typedPast(msg); took {
				return a, cmd
			}
		}
		if msg.String() == "ctrl+c" {
			if q, ok := a.top().(interrupter); ok {
				return a, q.interrupt(a)
			}
			return a, tea.Quit
		}
	}
	return a, a.forward(msg)
}

// interruptLeaving answers ctrl+c while dv waits for actions' work to quit
// or to open another context. The first cancels the work. Work outside git,
// such as asking an agent runtime for its sessions, may not end when
// cancelled, so a further one closes the interface at once, and Run waits
// for the work with the terminal back to normal.
func (a *App) interruptLeaving() tea.Cmd {
	if !a.cancelling {
		a.cancelling = true
		a.cancelActions()
		return nil
	}
	a.closedEarly = true
	return tea.Quit
}

// forward passes msg to the active screen.
func (a *App) forward(msg tea.Msg) tea.Cmd {
	return a.top().update(a, msg)
}

func (a *App) View() tea.View {
	var v tea.View
	v.AltScreen = true
	v.ReportFocus = true
	v.WindowTitle = "dv"
	if a.inContext() {
		v.WindowTitle += " · " + a.repo.Name()
	}
	if a.w == 0 || a.h == 0 {
		return v
	}
	if a.w < 40 || a.h < 12 {
		v.SetContent(center(stMuted.Render("dv needs a bigger terminal"), a.w, a.h))
		return v
	}
	v.SetContent(a.frame())
	return v
}

// frameRows are the rows the frame keeps for itself: the header and a blank
// row at the top, the message and activity line and the key hints at the
// bottom.
const frameRows = 4

// frame lays the screen out in fixed rows, the screen's content between the
// frame's own. Nothing the content does moves the header or the bottom rows.
// A prompt dims everything above the message line.
func (a *App) frame() string {
	lines := strings.Split(a.top().view(a, a.w, a.h-frameRows), "\n")
	out := make([]string, 0, a.h)
	out = append(out, a.renderHeader(a.w), "")
	for i := range a.h - frameRows {
		out = append(out, at(lines, i))
	}
	out = append(out, a.renderStatus(a.w), renderHints(a.hints(), a.w))
	for i, line := range out {
		out[i] = pad(line, a.w)
	}
	if a.modal != nil {
		aboveMessageLine := out[:len(out)-2]
		a.modal.overlay(aboveMessageLine, a.w)
	}
	return strings.Join(out, "\n")
}

func (a *App) hints() []hint {
	switch {
	case a.cancelling:
		return []hint{{"ctrl+c", "quit now"}}
	case a.leaving:
		return []hint{{"ctrl+c", "cancel"}}
	case a.modal != nil:
		return a.modal.hints(a.now(), a.w-4)
	case a.typingWaits():
		return []hint{notListening}
	}
	return a.top().hints(a)
}

// renderHeader is a breadcrumb (dv, the context, the current screen) with
// the pool's counts on the right, shortened to fit.
func (a *App) renderHeader(w int) string {
	if !a.inContext() || a.pickerOpen() {
		return a.renderPickerHeader(w)
	}
	title := stBold.Render("dv") + "  " + a.repo.Name()
	if t, ok := a.top().(titled); ok && t.title() != "" {
		title += breadcrumbSeparator + t.title()
	}
	return headerLine(title, a.counts, w)
}

var breadcrumbSeparator = stMuted.Render("  ›  ")

// headerLine is the header of a w-wide frame: title on the left, and on the
// right what summary gives in the cells left beside it, or nothing.
func headerLine(title string, summary func(maxWidth int) string, w int) string {
	const gap = 4 // between the breadcrumb and the summary
	inner := w - 4
	line := spread(title, summary(inner-width(title)-gap), inner)
	return "  " + pad(line, inner) + "  "
}

// counts summarizes the pool in the longest of its forms that fits in
// maxWidth cells: every count in full, then the same in short words, then
// only the free worktrees. Nothing fits below that.
func (a *App) counts(maxWidth int) string {
	checkedOut := len(a.snap.CheckedOut())
	parked := len(a.snap.Parked())
	gone, _ := a.goneCounts()
	free, known := a.freeCount()
	freeWords := func(none, counting string) string {
		switch {
		case !known:
			return stMuted.Render(counting)
		case free == 0:
			return stWarn.Render(none)
		}
		return stMuted.Render(fmt.Sprintf("%d free", free))
	}
	separator := stMuted.Render(" · ")
	form := func(checkedOutWords, none, counting, goneWords string) string {
		parts := []string{stMuted.Render(fmt.Sprintf("%d %s", checkedOut, checkedOutWords)), freeWords(none, counting)}
		if parked > 0 {
			parts = append(parts, stMuted.Render(fmt.Sprintf("%d parked", parked)))
		}
		if gone > 0 {
			parts = append(parts, stWarn.Render(fmt.Sprintf("%d %s", gone, goneWords)))
		}
		return strings.Join(parts, separator)
	}
	forms := []string{
		form("checked out", "no free worktrees", "counting free…", "deleted on origin"),
		form("out", "none free", "counting…", "gone"),
		freeWords("none free", "counting…"),
	}
	for _, counts := range forms {
		if width(counts) <= maxWidth {
			return counts
		}
	}
	return ""
}

// renderStatus draws the line above the key hints: a toast if one is showing,
// otherwise the screen's own status, with background activity on the right.
func (a *App) renderStatus(w int) string {
	left := ""
	provider, hasStatus := a.top().(statusProvider)
	message, showing := a.message()
	switch {
	case a.leaving:
		left = a.leavingStatus()
	case showing:
		left = message.render()
	case hasStatus:
		left = provider.status(a)
	}
	var right []string
	switch {
	case a.leaving && a.working() > 0:
		right = append(right, a.spinner.View()) // the left side names the work
	case a.working() == 1:
		right = append(right, a.spinner.View()+" "+a.workingLabel())
	case a.working() > 1:
		right = append(right, a.spinner.View()+fmt.Sprintf(" %d actions running", a.working()))
	case a.fetching:
		right = append(right, a.spinner.View()+" fetching")
	case a.checkingWorktrees():
		right = append(right, a.spinner.View()+" checking worktrees")
	case a.syncing:
		right = append(right, a.spinner.View()+" syncing")
	}
	shows := ""
	if a.inContext() && !a.pickerOpen() { // the log screen, which lists them, opens from home
		shows = stMuted.Render(", " + keys.Key(keymap.HomeLog) + " shows")
	}
	switch {
	case len(a.issues) > 0:
		right = append(right, stWarn.Render(plural(len(a.issues), "sync issue", "sync issues"))+shows)
	case a.fetchErr != "" && !a.fetching:
		right = append(right, stWarn.Render("fetch failed")+shows)
	case len(keys.Warnings) > 0:
		right = append(right, stWarn.Render(plural(len(keys.Warnings), "keymap warning", "keymap warnings"))+shows)
	}
	// A message is up for a few seconds, so it wins the line over the
	// activity, which the row's spinner still marks; the screen's resting
	// status stays up, so it yields to the activity instead.
	place := spread
	if a.leaving || showing {
		place = spreadOrLeft
	}
	return "  " + place(left, strings.Join(right, "  "), w-4) + "  "
}

// leavingStatus says what quitting, or opening another context, waits for,
// and how to stop waiting.
func (a *App) leavingStatus() string {
	work, them, stops := a.workingLabel(), "it", "it stops"
	if count := a.working(); count > 1 {
		work, them, stops = plural(count, "action", "actions"), "them", "they stop"
	}
	leaving, after := "quitting", "Quitting after "
	if a.opensNext != nil {
		leaving, after = "opening "+a.opensNext.Name(), "Opening "+a.opensNext.Name()+" after "
	}
	if a.cancelling {
		return "Cancelled " + work + "; " + leaving + " once " + stops + "…" + stMuted.Render(" · ctrl+c quits now")
	}
	return after + work + stMuted.Render(" · ctrl+c cancels "+them)
}

// notify shows a transient message in the status line, on the screen on
// top now. The line is one row of the frame, so a message of several lines
// shows joined into one, and dv prints it whole when it exits.
func (a *App) notify(lvl level, text string) {
	line := joinLines(text)
	if line != text && !slices.Contains(a.joinedMessages, text) {
		a.joinedMessages = append(a.joinedMessages, text)
	}
	a.toast = &toast{text: line, level: lvl, until: time.Now().Add(5 * time.Second), on: a.top()}
}

// joinLines is text on one line: its lines that hold anything, joined with
// semicolons.
func joinLines(text string) string {
	if !strings.ContainsAny(text, "\r\n") {
		return text
	}
	var lines []string
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, "; ")
}

// message is the message the status line shows: the latest, while the
// screen it came on is on top.
func (a *App) message() (*toast, bool) {
	if a.toast == nil || a.toast.on != a.top() {
		return nil, false
	}
	return a.toast, true
}

// open quits the TUI, asking the shell to change into path.
func (a *App) open(path string) tea.Cmd {
	if a.refuseWithoutShellIntegration() {
		return nil
	}
	a.exit, a.cdTarget = ExitCD, path
	return tea.Quit
}

// refuseWithoutShellIntegration says so and reports true when dv runs
// without the shell integration, which it needs to change the shell's
// directory.
func (a *App) refuseWithoutShellIntegration() bool {
	if a.opts.CanCD {
		return false
	}
	a.notify(levelWarn, "Shell integration is not installed, so dv cannot change your directory. Run `dv install`.")
	return true
}

// openPicker opens the context picker over home. The open context stays
// open under it, actions and background reads included, until the picker
// opens another.
func (a *App) openPicker() tea.Cmd {
	return a.push(newPicker(a.ctx, config.InContext{Context: a.repo.Context}))
}

// quitHeldMsg is a request to quit that holdQuit held back.
type quitHeldMsg struct{}

// holdQuit is the program's message filter. A request to quit while actions
// work is held, from a key, a screen or a step opening a worktree alike, so
// the screen keeps saying what dv waits for instead of going blank; the
// interface quits once the work ends, ctrl+c cancels it meanwhile, and a
// further ctrl+c quits without waiting.
func (a *App) holdQuit(_ tea.Model, msg tea.Msg) tea.Msg {
	if _, quit := msg.(tea.QuitMsg); quit && a.working() > 0 && !a.closedEarly {
		return quitHeldMsg{}
	}
	return msg
}

// stderr is where Run says what it still waits for once the interface has
// closed without waiting. Tests replace it.
var stderr io.Writer = os.Stderr

// reportStillRunning says which actions' work dv still waits for after the
// interface closed without waiting, and how to stop waiting.
func (a *App) reportStillRunning() {
	var labels []string
	for _, running := range a.actions {
		if !running.ended {
			labels = append(labels, running.label)
		}
	}
	if len(labels) > 0 {
		fmt.Fprintf(stderr, "dv is waiting for %s to stop; ctrl+c quits without waiting\n", strings.Join(labels, ", "))
	}
}

// exitNoteLines is what dv prints on stderr once the screen clears: what the
// interface had to say on the way out, the failures nobody saw, then each
// message the message line showed joined into one line, whole.
func (a *App) exitNoteLines() string {
	var lines []string
	if a.exitNote != "" {
		lines = append(lines, a.exitNote)
	}
	for _, failure := range a.unseenFailures {
		lines = append(lines, failure.Error())
	}
	for _, message := range a.joinedMessages {
		if !slices.Contains(lines, message) {
			lines = append(lines, message)
		}
	}
	return strings.Join(lines, "\n")
}

// --- background work ---------------------------------------------------------

type tickMsg struct{ n int }

func tick(n int) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{n: n} })
}

type snapshotMsg struct {
	snap *pool.Snapshot
	read int // which snapshot read produced it
	err  error
}

// reloadSnapshot reads the pool again. Reads are numbered as they are
// requested, so one that arrives after a later one is ignored.
func (a *App) reloadSnapshot() tea.Cmd {
	a.snapshotReads++
	repo, ctx, read := a.repo, a.background, a.snapshotReads
	return a.bound(func() tea.Msg {
		snap, err := repo.Snapshot(ctx)
		return snapshotMsg{snap: snap, read: read, err: err}
	})
}

// observeSnapshot takes snap, from snapshot read number read, as what git
// last reported, unless a read requested later already arrived.
func (a *App) observeSnapshot(snap *pool.Snapshot, read int) {
	if read < a.observed.read {
		return
	}
	a.observed.snap, a.observed.read = snap, read
	for _, running := range a.actions {
		for i := range running.steps {
			if s := &running.steps[i]; s.finished && read >= s.snapshotAfter {
				s.edits = nil
			}
		}
	}
	a.settle()
}

// replaceSnapshot takes a snapshot read outside the numbered reloads, such
// as after the repository changed, as newer than any read in flight.
func (a *App) replaceSnapshot(snap *pool.Snapshot) {
	a.snapshotReads++
	a.observeSnapshot(snap, a.snapshotReads)
}

// observeStatus takes status, from status pass number pass, as what git last
// reported for the worktree at path, unless a pass requested later already
// reported it.
func (a *App) observeStatus(path string, status pool.Status, pass int) {
	if pass < a.observed.passes[path] {
		return
	}
	a.observed.statuses[path], a.observed.passes[path] = status, pass
	for _, running := range a.actions {
		for i := range running.steps {
			if s := &running.steps[i]; s.finished && pass >= s.statusesAfter {
				delete(s.statuses, path)
			}
		}
	}
	a.settle()
}

type sessionsMsg struct{ sessions map[string][]pool.Session }

func (a *App) loadSessions() tea.Cmd {
	var paths []string
	for _, s := range a.snap.All() {
		paths = append(paths, s.Path)
	}
	ctx := a.background
	return a.bound(func() tea.Msg { return sessionsMsg{sessions: pool.Sessions(ctx, paths)} })
}

type statusMsg struct {
	path string
	st   pool.Status
	pass int // which status pass computed it
	next tea.Cmd
}

type statusDoneMsg struct{}

// refreshStatuses recomputes `git status` for paths (all worktrees when nil),
// streaming results so dirty markers fill in as they arrive. Worktrees holding
// recently active branches go first.
func (a *App) refreshStatuses(paths []string) tea.Cmd {
	if paths == nil {
		paths = a.statusOrder()
		a.lastStatusPass = time.Now()
	}
	if len(paths) == 0 {
		return nil
	}
	a.statusPending++
	a.statusPasses++
	ch := make(chan statusMsg, len(paths))
	ctx, pass, opened := a.background, a.statusPasses, a.contextsOpened
	go func() {
		pool.StatusAll(ctx, paths, func(path string, status pool.Status) { ch <- statusMsg{path: path, st: status, pass: pass} })
		close(ch)
	}()
	var wait tea.Cmd
	wait = boundTo(opened, func() tea.Msg {
		m, ok := <-ch
		if !ok {
			return statusDoneMsg{}
		}
		m.next = wait
		return m
	})
	return wait
}

func (a *App) statusOrder() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, b := range a.snap.CheckedOut() {
		add(b.Worktree)
	}
	add(a.snap.Main.Path)
	for _, s := range a.snap.Slots {
		if !s.Missing {
			add(s.Path)
		}
	}
	return paths
}

type fetchDoneMsg struct{ err error }

// maybeFetch fetches origin in the background unless it was fetched in the
// last minute (by dv or anything else) and force is false.
func (a *App) maybeFetch(force bool) tea.Cmd {
	if a.fetching {
		return nil
	}
	if !force {
		if info, err := os.Stat(filepath.Join(a.repo.CommonDir, "FETCH_HEAD")); err == nil && time.Since(info.ModTime()) < time.Minute {
			a.lastFetch = info.ModTime()
			return nil
		}
	}
	a.fetching = true
	repo := a.repo
	ctx, cancel := context.WithTimeout(a.background, 60*time.Second)
	return a.bound(func() tea.Msg {
		defer cancel()
		return fetchDoneMsg{err: repo.Fetch(ctx)}
	})
}

type syncDoneMsg struct {
	report pool.SyncReport
	force  bool
	// suffixEdited is true for the sync after an env suffix edit, which says
	// how it went.
	suffixEdited bool
}

// syncCmd syncs .env and .claude across main and every pool slot.
func (a *App) syncCmd(mode pool.SyncMode) tea.Cmd {
	return a.syncPaths(a.syncTargets(), mode)
}

func (a *App) syncTargets() []string {
	paths := []string{a.snap.Main.Path}
	for _, s := range a.snap.Slots {
		if !s.Missing {
			paths = append(paths, s.Path)
		}
	}
	return paths
}

func (a *App) syncPaths(paths []string, mode pool.SyncMode) tea.Cmd {
	if a.syncing {
		return nil
	}
	a.syncing = true
	repo, ctx := a.repo, a.background
	return a.bound(func() tea.Msg {
		return syncDoneMsg{report: repo.Sync(ctx, paths, mode), force: mode == pool.SyncForce}
	})
}

// --- actions -------------------------------------------------------------------

// action is something the user asked for: one or more steps that git works
// through in the background, one after another. Every step's prediction shows
// the moment the action starts, and a step that fails takes its own
// prediction back and says why. Actions on different rows run together.
type action struct {
	// label names the work on the activity line, such as
	// "parking alex/feature" or "sweeping".
	label string
	steps []step
	// done runs once the work has ended, with the results of the steps that
	// ran, in order.
	done func(a *App, results []opResult) tea.Cmd
}

// step is one change an action makes to the pool.
type step struct {
	// row is the row the verb marks: a branch on the home screen, a context
	// in the picker, or the pool size in config; empty for a change no row
	// shows. Two actions never work on one row at once.
	row string
	// verb marks the row until the step's work finishes, such as "parking".
	// It is a bare verb, whose object is the row.
	verb string
	// object is the verb's object when it is not the row, as a set-up step
	// on a context's row is "moving" "the clone to services/api"; it marks
	// the row after the verb.
	object string
	// edits show the pool as the step will leave it.
	edits []pool.Edit
	// statuses show worktrees as the step will leave them.
	statuses map[string]pool.Status
	// independent lets the steps after this one run when it fails, as each
	// branch of a sweep stands alone. Any other failed step ends the action.
	independent bool
	// runsAfterCancel runs the step even once the action was cancelled, as
	// long as the steps before it succeeded, handing its work the cancelled
	// context: for work that must end itself, putting back or saying what
	// the steps before it began, rather than stop between steps. Its failure
	// is its own account of the cancel, and shows as it is.
	runsAfterCancel bool
	// work does the git work in the background. It must not touch the App.
	work func(ctx context.Context) opResult
	// after runs once the step's work has finished.
	after func(a *App, res opResult) tea.Cmd
}

// opResult is what a step's work reports back.
type opResult struct {
	toast string
	// warning is what the work could not do although it succeeded, such as
	// a hook git ran failing; the message line shows it after the toast.
	warning string
	err     error
	cd      string   // open this directory (quits the TUI)
	touched []string // worktrees whose status should be recomputed
	// changeInto is where the shell changes into once dv ends, failed or
	// not, as after a set-up registered a clone it moved; unlike cd, it
	// leaves the interface open, and holds even when the interface closed
	// before the step finished.
	changeInto string
}

// message is what the message line says about a step that succeeded.
func (res opResult) message() (level, string) {
	switch {
	case res.warning == "":
		return levelInfo, res.toast
	case res.toast == "":
		return levelWarn, res.warning
	}
	return levelWarn, res.toast + "; " + res.warning
}

// runningAction follows an action from its start until git's reads show what
// each of its steps did.
type runningAction struct {
	id      int
	label   string
	steps   []runningStep
	done    func(a *App, results []opResult) tea.Cmd
	results []opResult // of the steps that ran, in order
	ended   bool       // every step ran, or one that the rest depend on failed
	// cancel ends the context every git call of the action's work runs
	// under, interrupting the step at work; the steps after it do not run,
	// unless they run after a cancel.
	cancel context.CancelFunc
	// reported is every result the work has reported, including those that
	// came after the interface closed, which results never sees.
	reported *workReports
}

// workReports is the results an action's work has reported, in order, kept
// by the work itself so Run can read them once the interface has closed.
type workReports struct {
	mutex   sync.Mutex
	results []opResult
}

func (reports *workReports) add(res opResult) {
	reports.mutex.Lock()
	defer reports.mutex.Unlock()
	reports.results = append(reports.results, res)
}

// since returns the results reported after the first count.
func (reports *workReports) since(count int) []opResult {
	reports.mutex.Lock()
	defer reports.mutex.Unlock()
	return slices.Clone(reports.results[count:])
}

// runningStep follows one step. Its prediction stays until a read requested
// after its work finished replaces it, so the old state never flashes back;
// a failure drops it at once.
type runningStep struct {
	step
	finished bool
	// snapshotAfter and statusesAfter number the first snapshot read and
	// status pass requested after the step finished.
	snapshotAfter, statusesAfter int
}

type stepDoneMsg struct {
	actionID  int
	stepIndex int
	res       opResult
	last      bool    // the action's work has ended
	next      tea.Cmd // waits for the next step, unless last
}

// runOp starts the requested action. Its predictions show at once, and its
// work starts in the background straight away, under a context of its own
// that ctrl+c cancels while dv waits to quit; leaving otherwise waits for
// every step. An action with a step on a row that another action has yet to
// finish with is refused, and so is one without steps; runOp returns nil for
// either. The pool takes turns where actions share state.
func (a *App) runOp(requested action) tea.Cmd {
	if len(requested.steps) == 0 {
		return nil
	}
	for _, planned := range requested.steps {
		if planned.row == "" {
			continue
		}
		if other, _, busy := a.workOn(planned.row); busy {
			a.notify(levelWarn, "Still "+other.label+"…")
			return nil
		}
	}

	a.actionsStarted++
	ctx, cancel := context.WithCancel(a.ctx)
	started := &runningAction{id: a.actionsStarted, label: requested.label, done: requested.done, cancel: cancel, reported: &workReports{}}
	for _, planned := range requested.steps {
		planned.statuses = maps.Clone(planned.statuses)
		started.steps = append(started.steps, runningStep{step: planned})
	}
	a.actions = append(a.actions, started)
	a.reshow()

	finished := make(chan stepDoneMsg, len(requested.steps))
	id, reported, running := started.id, started.reported, &a.running
	running.Add(1)
	go func() {
		defer running.Done()
		defer cancel()
		for i, planned := range requested.steps {
			res := planned.work(ctx)
			if res.err != nil && errors.Is(ctx.Err(), context.Canceled) && !planned.runsAfterCancel {
				res.err = cancelled(requested.label, planned, res.err)
			}
			reported.add(res)
			finalStep := i == len(requested.steps)-1
			endsAction := res.err != nil && !planned.independent
			stopsForCancel := ctx.Err() != nil && (finalStep || !requested.steps[i+1].runsAfterCancel)
			last := finalStep || endsAction || stopsForCancel
			finished <- stepDoneMsg{actionID: id, stepIndex: i, res: res, last: last}
			if last {
				return
			}
		}
	}()
	return awaitStep(finished)
}

// cancelled is the failure of a step whose action was cancelled while it
// worked. It names the work as the screen did, the step's row and verb or
// else the action's label, rather than the git command that was stopped,
// followed by whatever the pool says the work left behind.
func cancelled(label string, cut step, failure error) error {
	work := label
	switch {
	case cut.verb != "" && cut.object != "":
		work = cut.verb + " " + cut.object
	case cut.verb != "" && cut.row != "":
		work = cut.verb + " " + cut.row
	}
	left := pool.LeftBehind(failure)
	if len(left) == 0 {
		return fmt.Errorf("cancelled %s", work)
	}
	return fmt.Errorf("cancelled %s: %s", work, strings.Join(left, "; "))
}

// awaitStep waits for the next step whose work finishes.
func awaitStep(finished <-chan stepDoneMsg) tea.Cmd {
	return func() tea.Msg {
		msg := <-finished
		if !msg.last {
			msg.next = awaitStep(finished)
		}
		return msg
	}
}

func (a *App) stepDone(msg stepDoneMsg) tea.Cmd {
	running := a.runningAction(msg.actionID)
	if running == nil {
		return msg.next
	}
	ran, res := &running.steps[msg.stepIndex], msg.res
	ran.finished = true
	running.results = append(running.results, res)
	if res.changeInto != "" {
		a.changeInto = res.changeInto
	}

	cmds := []tea.Cmd{a.rereadPool()}
	// The predicted and touched worktrees are read again after a failure as
	// well, so the next attempt does not decide from the status that let this
	// one start.
	recheck := append(slices.Collect(maps.Keys(ran.statuses)), res.touched...)
	if res.err != nil {
		ran.edits, ran.statuses = nil, nil
		a.notify(levelError, res.err.Error())
		switch {
		case a.leaving && a.opensNext == nil:
			a.unseenFailures = append(a.unseenFailures, res.err)
		case a.leaving:
			a.heldFailures = append(a.heldFailures, res.err)
		}
	} else {
		ran.snapshotAfter = a.snapshotReads
		if lvl, text := res.message(); text != "" {
			a.notify(lvl, text)
		}
	}
	if len(recheck) > 0 {
		cmds = append(cmds, a.refreshStatuses(recheck))
	}
	ran.statusesAfter = a.statusPasses
	if msg.last {
		running.end()
	}
	a.settle()

	if ran.after != nil {
		cmds = append(cmds, ran.after(a, res))
	}
	if msg.last && running.done != nil {
		cmds = append(cmds, running.done(a, running.results))
	}
	// Once dv is leaving, where it goes is already decided; with the picker
	// open, the person has moved on from the worktree the step opens.
	if res.err == nil && res.cd != "" && !a.leaving && !a.pickerOpen() {
		a.exitNote = res.toast
		cmds = append(cmds, a.open(res.cd))
	}
	if a.forgotten && a.working() == 0 {
		a.closeForgotten()
	}
	if a.leaving && a.working() == 0 {
		cmds = append(cmds, a.leave())
	}
	return tea.Batch(append(cmds, msg.next)...)
}

// leave does what dv waited for its actions' work to end to do: open
// another context, or quit.
func (a *App) leave() tea.Cmd {
	next := a.opensNext
	if next == nil {
		return tea.Quit
	}
	a.leaving, a.cancelling, a.opensNext = false, false, nil
	return a.switchTo(*next)
}

// checkingWorktrees reports whether a status pass of the open context, or a
// count of the contexts the picker asked for, is still out.
func (a *App) checkingWorktrees() bool {
	if a.statusPending > 0 {
		return true
	}
	at := a.pickerAt()
	return at >= 0 && a.stack[at].(*pickerScreen).checkingWorktrees()
}

// pickerOpen reports whether the context picker is open, on top or under a
// screen it opened.
func (a *App) pickerOpen() bool { return a.pickerAt() >= 0 }

// pickerAt is where the context picker is on the screen stack, or -1 while
// it is not open.
func (a *App) pickerAt() int {
	return slices.IndexFunc(a.stack, func(open screen) bool {
		_, picker := open.(*pickerScreen)
		return picker
	})
}

// cancelActions cancels the work of every action still working.
func (a *App) cancelActions() {
	for _, running := range a.actions {
		if !running.ended {
			running.cancel()
		}
	}
}

// noteLateResults takes what actions' work reported after the interface
// closed: the failures, which no screen showed, join those dv prints on
// exit, and where a step has the shell change into still holds. It runs
// once the work has ended.
func (a *App) noteLateResults() {
	for _, running := range a.actions {
		for _, res := range running.reported.since(len(running.results)) {
			if res.err != nil {
				a.unseenFailures = append(a.unseenFailures, res.err)
			}
			if res.changeInto != "" {
				a.changeInto = res.changeInto
			}
		}
	}
}

// end marks the action's work ended, taking back the predictions of steps
// that will not run.
func (act *runningAction) end() {
	act.ended = true
	for i := range act.steps {
		if s := &act.steps[i]; !s.finished {
			s.finished = true
			s.edits, s.statuses = nil, nil
		}
	}
}

// settled reports whether the action's work has ended and git's reads have
// replaced every prediction it made.
func (act *runningAction) settled() bool {
	if !act.ended {
		return false
	}
	for _, s := range act.steps {
		if len(s.edits) > 0 || len(s.statuses) > 0 {
			return false
		}
	}
	return true
}

func (a *App) runningAction(id int) *runningAction {
	for _, running := range a.actions {
		if running.id == id {
			return running
		}
	}
	return nil
}

// workOn returns the action and step whose work on row has yet to finish.
func (a *App) workOn(row string) (*runningAction, *runningStep, bool) {
	for _, running := range a.actions {
		for i := range running.steps {
			if s := &running.steps[i]; s.row == row && !s.finished {
				return running, s, true
			}
		}
	}
	return nil, nil, false
}

// settle drops ended actions whose every prediction git's reads have
// replaced, then shows what is left.
func (a *App) settle() {
	a.actions = slices.DeleteFunc(a.actions, (*runningAction).settled)
	a.reshow()
}

// reshow derives what screens show from what git last reported and the
// predictions of the actions still running. With none, they are the same.
func (a *App) reshow() {
	var edits []pool.Edit
	var predicted []map[string]pool.Status
	for _, running := range a.actions {
		for _, s := range running.steps {
			edits = append(edits, s.edits...)
			if len(s.statuses) > 0 {
				predicted = append(predicted, s.statuses)
			}
		}
	}
	a.snap, a.statuses = a.observed.snap, a.observed.statuses
	if len(edits) > 0 {
		a.snap = a.observed.snap.With(edits...)
	}
	if len(predicted) > 0 {
		a.statuses = maps.Clone(a.observed.statuses)
		for _, statuses := range predicted {
			maps.Copy(a.statuses, statuses)
		}
	}
}

// working counts the actions whose work has yet to end.
func (a *App) working() int {
	count := 0
	for _, running := range a.actions {
		if !running.ended {
			count++
		}
	}
	return count
}

// workingLabel names the one action whose work has yet to end.
func (a *App) workingLabel() string {
	for _, running := range a.actions {
		if !running.ended {
			return running.label
		}
	}
	return ""
}

// rowVerb is the verb marking row while a step's work on it has yet to
// finish, with its object when that is not the row.
func (a *App) rowVerb(row string) (string, bool) {
	if _, pending, busy := a.workOn(row); busy {
		if pending.object != "" {
			return pending.verb + " " + pending.object, true
		}
		return pending.verb, true
	}
	return "", false
}

// --- shared state helpers ----------------------------------------------------

// freeCount returns how many pool slots are free according to the latest
// statuses. Slots whose status is unknown are not counted.
func (a *App) freeCount() (free int, known bool) {
	known = true
	for _, s := range a.snap.Slots {
		if s.Missing || !s.Detached() || len(a.sessions[s.Path]) > 0 {
			continue
		}
		st, ok := a.statuses[s.Path]
		if !ok {
			known = false
			continue
		}
		if st.Err == "" && !st.Dirty {
			free++
		}
	}
	return free, known
}

// goneHeld counts branches with a deleted upstream, and how many of them hold
// a worktree.
func (a *App) goneCounts() (total, holding int) {
	for _, b := range a.snap.Gone() {
		total++
		if b.Worktree != "" && b.Worktree != a.snap.Main.Path {
			holding++
		}
	}
	return total, holding
}

// slotLabel names a worktree for places that must identify one without a
// branch (exec output, scale plans).
func (a *App) slotLabel(s pool.Slot) string {
	switch {
	case s.Main:
		return "main"
	case s.Branch != "":
		return s.Branch
	default:
		return s.Name
	}
}

// sortedIssues returns sync issues grouped by worktree.
func (a *App) sortedIssues() []pool.SyncIssue {
	out := append([]pool.SyncIssue(nil), a.issues...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Worktree < out[j].Worktree })
	return out
}
