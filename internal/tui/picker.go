package tui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// RunPicker opens the context picker and blocks until it exits. start is
// where dv stands: in a context when the picker opened from that context's
// home screen, so going back returns there; in a clone that is not a
// context yet, which the picker offers to set up first; or elsewhere. It
// ends with ExitOpen on the chosen context, or ExitQuit, or ExitCD when a
// set-up it ran moved the shell's directory.
func RunPicker(ctx context.Context, start config.Location, opts Options, progOpts ...tea.ProgramOption) (Result, error) {
	app, err := newPickerApp(ctx, start, opts)
	if err != nil {
		return Result{}, err
	}
	return app.run(progOpts)
}

// newPickerApp is an App outside every context with the picker as its only
// screen. It reads the contexts before the first frame; their counts come
// in the background.
func newPickerApp(ctx context.Context, start config.Location, opts Options) (*App, error) {
	shared, err := config.LoadShared(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	home, _ := os.UserHomeDir()
	a := &App{
		ctx:     ctx,
		cancel:  cancel,
		opts:    opts,
		cfg:     shared,
		home:    home,
		spinner: spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(plain)),
	}
	for _, warning := range keys.Warnings {
		a.logf(levelWarn, "keymap: %s", warning)
	}
	picker := &pickerScreen{start: start}
	picker.take(loadContexts(ctx, start))
	a.stack = []screen{picker}
	if len(opts.Notice) > 0 {
		a.modal = &modal{title: "upgrade", lines: opts.Notice}
	}
	return a, nil
}

// pickerScreen lists the contexts dv knows, most recently opened first, to
// open one, forget one, or set a repository up as a new one.
type pickerScreen struct {
	start      config.Location
	contexts   []listedContext
	details    map[string]contextDetails // by context name, read in the background
	settingsIn string                    // the settings directory, for the list's heading
	// unregistered is the clone dv started in while it is not a context, which
	// the picker offers to set up first.
	unregistered string
	// settingUp are the set-ups running, until each ends.
	settingUp []pool.SetupPlan
	loadErr   error
	// countsAsked numbers each count of the contexts, so an older one never
	// replaces a newer.
	countsAsked int
	// setUpFailure is why the last set-up failed, which the message line
	// may be too narrow to say, until another starts.
	setUpFailure string
	cursor       int
	// keep is the row the cursor stays on when the list changes under it.
	keep string
}

// listedContext is one context as the picker lists it.
type listedContext struct {
	context      config.Context
	registration config.Registration
	opened       time.Time // zero when never opened
	err          error     // its settings cannot be read
}

// contextDetails are what the picker reads about a context in the
// background: its counts from git worktree list, and its detail line.
type contextDetails struct {
	counts       pool.WorktreeCounts
	countErr     error
	mainMissing  bool
	base         string
	templateName string // the template its layout matches; empty for none
}

// contextList is the picker's list as one read of the settings directory
// gives it.
type contextList struct {
	contexts     []listedContext
	unregistered string
	settingsIn   string
	err          error
}

type contextsLoadedMsg struct{ list contextList }

type contextsCountedMsg struct {
	details map[string]contextDetails
	asked   int // which count of the contexts it is
}

// loadContexts reads the contexts, most recently opened first and never
// opened ones last by name, and, when dv started in a clone that is not a
// context, whether it still is not one.
func loadContexts(ctx context.Context, start config.Location) contextList {
	var list contextList
	list.settingsIn, _ = config.Dir()
	registered, unreadable, err := config.Contexts(ctx)
	if err != nil {
		list.err = err
		return list
	}
	opened, err := config.LastOpened()
	if err != nil {
		list.err = err
		return list
	}
	for _, known := range registered {
		listed := listedContext{context: known, opened: opened[known.Name()]}
		listed.registration, listed.err = known.Registration(ctx)
		list.contexts = append(list.contexts, listed)
	}
	slices.SortStableFunc(list.contexts, func(first, second listedContext) int {
		if order := second.opened.Compare(first.opened); order != 0 {
			return order
		}
		return cmp.Compare(first.context.Name(), second.context.Name())
	})
	for _, broken := range unreadable {
		list.contexts = append(list.contexts, listedContext{context: broken.Context, err: broken.Err})
	}

	if _, inClone := start.(config.InRepository); inClone {
		if working, err := os.Getwd(); err == nil {
			if location, _, err := config.Locate(ctx, working); err == nil {
				if clone, still := location.(config.InRepository); still {
					list.unregistered = clone.Main
				}
			}
		}
	}
	return list
}

// countContexts reads each context's counts and detail line, all at once.
func countContexts(ctx context.Context, contexts []listedContext) map[string]contextDetails {
	templates, _, _ := config.Templates()
	details := make(map[string]contextDetails, len(contexts))
	var mutex sync.Mutex
	var reads sync.WaitGroup
	for _, listed := range contexts {
		if listed.err != nil {
			continue
		}
		reads.Go(func() {
			read := readDetails(ctx, listed, templates)
			mutex.Lock()
			defer mutex.Unlock()
			details[listed.context.Name()] = read
		})
	}
	reads.Wait()
	return details
}

func readDetails(ctx context.Context, listed listedContext, templates []config.Template) contextDetails {
	var read contextDetails
	registration := listed.registration
	for _, template := range templates {
		if template.Matches(registration, listed.context.Name()) {
			read.templateName = template.Name
			break
		}
	}
	if _, err := os.Stat(registration.Main); err != nil {
		read.mainMissing = true
		return read
	}
	read.counts, read.countErr = pool.CountWorktrees(ctx, registration)
	if settings, err := config.Load(ctx, listed.context); err == nil {
		read.base = settings.String(config.KeyBase)
	}
	return read
}

// take shows a fresh read of the list, keeping the cursor on its row.
func (p *pickerScreen) take(list contextList) {
	p.contexts, p.unregistered, p.settingsIn, p.loadErr = list.contexts, list.unregistered, list.settingsIn, list.err
	p.keepCursor()
}

// init counts the contexts in the background, which the activity line shows
// as checking worktrees.
func (p *pickerScreen) init(a *App) tea.Cmd { return p.count(a) }

func (p *pickerScreen) count(a *App) tea.Cmd {
	a.statusPending++
	p.countsAsked++
	ctx, contexts, asked := a.ctx, slices.Clone(p.contexts), p.countsAsked
	return func() tea.Msg { return contextsCountedMsg{details: countContexts(ctx, contexts), asked: asked} }
}

// reload reads the list again in the background, then counts it.
func (p *pickerScreen) reload(a *App) tea.Cmd {
	ctx, start := a.ctx, p.start
	return func() tea.Msg { return contextsLoadedMsg{list: loadContexts(ctx, start)} }
}

// pickerRowKind is what a picker row offers.
type pickerRowKind int

const (
	rowSetUpHere   pickerRowKind = iota // set up the clone dv started in
	rowSettingUp                        // a set-up running, before its context is listed
	rowContext                          // a context
	rowCloneURL                         // clone a repository from a URL, then set it up
	rowSetUpOnDisk                      // set up a clone elsewhere on disk
)

type pickerRow struct {
	kind    pickerRowKind
	listed  listedContext  // with rowContext
	planned pool.SetupPlan // with rowSettingUp
}

// key identifies the row across reads of the list.
func (r pickerRow) key() string {
	switch r.kind {
	case rowContext:
		return "context " + r.listed.context.Name()
	case rowSettingUp:
		return "context " + r.planned.Name
	}
	return fmt.Sprint(r.kind)
}

// name is the context a context or set-up row stands for.
func (r pickerRow) name() string {
	if r.kind == rowSettingUp {
		return r.planned.Name
	}
	return r.listed.context.Name()
}

// group sorts rows into the blocks the list separates with a blank line.
func (r pickerRow) group() int {
	switch r.kind {
	case rowSetUpHere:
		return 0
	case rowSettingUp, rowContext:
		return 1
	}
	return 2
}

func (p *pickerScreen) rows() []pickerRow {
	var rows []pickerRow
	if p.unregistered != "" && !p.settingUpClone(p.unregistered) {
		rows = append(rows, pickerRow{kind: rowSetUpHere})
	}
	for _, planned := range p.settingUp {
		if !slices.ContainsFunc(p.contexts, func(listed listedContext) bool { return listed.context.Name() == planned.Name }) {
			rows = append(rows, pickerRow{kind: rowSettingUp, planned: planned})
		}
	}
	for _, listed := range p.contexts {
		rows = append(rows, pickerRow{kind: rowContext, listed: listed})
	}
	return append(rows, pickerRow{kind: rowCloneURL}, pickerRow{kind: rowSetUpOnDisk})
}

// settingUpClone reports whether a running set-up started from the clone
// whose main worktree is main.
func (p *pickerScreen) settingUpClone(main string) bool {
	return slices.ContainsFunc(p.settingUp, func(planned pool.SetupPlan) bool {
		clone, existing := planned.Source.(pool.ExistingClone)
		return existing && clone.Path == main
	})
}

func (p *pickerScreen) selected() pickerRow {
	rows := p.rows()
	p.cursor = min(max(p.cursor, 0), len(rows)-1)
	return rows[p.cursor]
}

// keepCursor puts the cursor back on the row it was on, or, opened from a
// context's home screen, on that context.
func (p *pickerScreen) keepCursor() {
	rows := p.rows()
	keep := p.keep
	if origin, fromHome := p.start.(config.InContext); fromHome && keep == "" {
		keep = pickerRow{kind: rowContext, listed: listedContext{context: origin.Context}}.key()
	}
	if at := slices.IndexFunc(rows, func(row pickerRow) bool { return row.key() == keep }); at >= 0 {
		p.cursor = at
	}
	p.cursor = min(max(p.cursor, 0), len(rows)-1)
	p.keep = rows[p.cursor].key()
}

func (p *pickerScreen) move(delta int) {
	p.cursor += delta
	p.keep = ""
	p.keepCursor()
}

func (p *pickerScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case contextsLoadedMsg:
		p.take(msg.list)
		return p.count(a)
	case contextsCountedMsg:
		a.statusPending--
		if msg.asked == p.countsAsked {
			p.details = msg.details
		}
		return nil
	case tea.KeyPressMsg:
		return p.key(a, msg.String())
	}
	return nil
}

func (p *pickerScreen) key(a *App, k string) tea.Cmd {
	switch {
	case keys.Is(k, keymap.ListUp):
		p.move(-1)
	case keys.Is(k, keymap.ListDown):
		p.move(1)
	case keys.Is(k, keymap.ListHelp):
		a.openHelp()
	case keys.Is(k, keymap.PickerOpen):
		return p.open(a, p.selected())
	case keys.Is(k, keymap.PickerForget):
		p.confirmForget(a, p.selected())
	case keys.Is(k, keymap.PickerBack):
		if origin, ok := p.origin(); ok {
			return openContext(a, origin)
		}
		return tea.Quit
	}
	return nil
}

// origin is the context whose home screen opened the picker, while it is
// still a context.
func (p *pickerScreen) origin() (config.Context, bool) {
	origin, fromHome := p.start.(config.InContext)
	if !fromHome {
		return config.Context{}, false
	}
	listed := slices.ContainsFunc(p.contexts, func(listed listedContext) bool {
		return listed.err == nil && listed.context.Name() == origin.Context.Name()
	})
	return origin.Context, listed
}

// open opens a context's home screen, or the set-up screen for a set-up row.
func (p *pickerScreen) open(a *App, row pickerRow) tea.Cmd {
	switch row.kind {
	case rowSetUpHere:
		return a.push(newSetupScreen(a, setupHere, p.unregistered))
	case rowCloneURL:
		working, _ := os.Getwd()
		return a.push(newSetupScreen(a, setupFromURL, working))
	case rowSetUpOnDisk:
		return a.push(newSetupScreen(a, setupOnDisk, ""))
	}
	if verb, busy := a.rowVerb(row.name()); busy {
		a.notify(levelWarn, "Still "+verb+"…")
		return nil
	}
	if row.kind == rowSettingUp {
		return nil
	}
	if row.listed.err != nil {
		a.notify(levelError, row.listed.err.Error())
		return nil
	}
	return openContext(a, row.listed.context)
}

// openContext quits the picker, asking the command line to open dvContext's
// home screen. A set-up running holds the quit until it ends.
func openContext(a *App, dvContext config.Context) tea.Cmd {
	a.exit, a.opened = ExitOpen, dvContext
	return tea.Quit
}

// confirmForget asks before forgetting a context, saying that its
// directories stay.
func (p *pickerScreen) confirmForget(a *App, row pickerRow) {
	if row.kind != rowContext {
		return
	}
	forgotten := row.listed.context
	name := forgotten.Name()
	lines := []string{
		stBold.Render(name),
		"",
		"dv deletes this context's settings and env file from " + tildify(forgotten.Dir(), a.home) +
			". Its clone and worktrees stay where they are, and dv init sets it up again.",
	}
	a.confirm("forget", lines, true, "forget", func() tea.Cmd {
		return a.runOp(action{
			label: "forgetting " + name,
			steps: []step{{
				row:  name,
				verb: "forgetting",
				work: func(ctx context.Context) opResult {
					if err := forgotten.Forget(ctx); err != nil {
						return opResult{err: err}
					}
					return opResult{toast: "Forgot " + name + ". Its clone and worktrees are still on disk."}
				},
			}},
			done: func(a *App, _ []opResult) tea.Cmd { return p.reload(a) },
		})
	})
}

// runSetUp carries a set-up out through the action runner, one step after
// another, each stopping the rest when it fails. The set-up's row shows
// the step at work, and the picker lists the new context once it is
// registered.
func (p *pickerScreen) runSetUp(a *App, plan pool.SetupPlan, setup *pool.Setup) tea.Cmd {
	var steps []step
	for _, setupStep := range setup.Steps() {
		steps = append(steps, step{
			row:  plan.Name,
			verb: setupStep.Label,
			work: func(ctx context.Context) opResult { return opResult{err: setupStep.Do(ctx)} },
		})
	}
	label := "setting up " + plan.Name
	if _, cloning := plan.Source.(pool.NewClone); cloning {
		label = "cloning " + plan.Name
	}
	cmd := a.runOp(action{label: label, steps: steps, done: func(a *App, results []opResult) tea.Cmd {
		p.settingUp = slices.DeleteFunc(p.settingUp, func(running pool.SetupPlan) bool { return running.Name == plan.Name })
		p.setUpEnded(a, plan, setup, results)
		return p.reload(a)
	}})
	if cmd != nil {
		p.setUpFailure = ""
		p.settingUp = append(p.settingUp, plan)
		p.keep = pickerRow{kind: rowSettingUp, planned: plan}.key()
		p.keepCursor()
	}
	return cmd
}

// setUpEnded says how a set-up went, once its steps have run. A failed
// step said why on the message line already. Once the context is
// registered the clone is where the plan put it, so the shell follows it
// even when a later step failed.
func (p *pickerScreen) setUpEnded(a *App, plan pool.SetupPlan, setup *pool.Setup, results []opResult) {
	if _, registered := setup.Context(); registered && plan.ChangeInto != "" {
		a.changeInto = plan.ChangeInto
	}
	failed := slices.IndexFunc(results, func(res opResult) bool { return res.err != nil })
	switch {
	case failed >= 0:
		p.setUpFailure = results[failed].err.Error()
	case len(setup.Warnings()) > 0:
		a.notify(levelWarn, setUpSummary(plan, a.home)+" Syncing reported: "+strings.Join(setup.Warnings(), "; "))
	default:
		a.notify(levelInfo, setUpSummary(plan, a.home))
	}
}

// setUpSummary says what a set-up did, once it finished.
func setUpSummary(plan pool.SetupPlan, home string) string {
	did := "Set up " + plan.Name
	_, cloned := plan.Source.(pool.NewClone)
	switch {
	case cloned:
		did = "Cloned " + plan.Name + " into " + tildify(plan.Main, home)
	case plan.Moved():
		did = "Moved " + plan.Name + " to " + tildify(plan.Main, home)
	}
	if added := len(plan.NewWorktrees()); added > 0 {
		return did + " and added " + plural(added, "worktree", "worktrees") + " in " + tildify(plan.Root, home) + "."
	}
	return did + "."
}

// pickerCountsWidth is the column the counts take, as wide as the longest
// counts the list usually shows.
const pickerCountsWidth = 26

func (p *pickerScreen) view(a *App, w, h int) string {
	inner := w - 4
	settings := tildify(p.settingsIn, a.home)
	body := []string{spread(stMuted.Render("contexts, most recently opened first"), stMuted.Render(settings), inner), ""}
	if p.loadErr != nil {
		body = append(body, wrap(stErr.Render(p.loadErr.Error()), inner)...)
		body = append(body, "")
	}

	rows := p.rows()
	row := p.selected()
	nameWidth, poolWidth := 12, 0
	for _, listed := range rows {
		if listed.kind == rowContext || listed.kind == rowSettingUp {
			nameWidth = max(nameWidth, width(listed.name()))
			poolWidth = max(poolWidth, width(p.poolOf(a, listed)))
		}
	}
	nameWidth += 3
	poolWidth += 3
	showPool := inner >= 4+nameWidth+poolWidth+pickerCountsWidth+4

	for i, listed := range rows {
		if i > 0 && listed.group() != rows[i-1].group() {
			body = append(body, "")
		}
		marker := " "
		if i == p.cursor {
			marker = selMarker()
		}
		body = append(body, truncate(marker+"  "+p.rowText(a, listed, i == p.cursor, nameWidth, poolWidth, showPool), inner))
	}

	body = append(body, "")
	for _, detail := range p.detail(a, row, inner-4) {
		body = append(body, "    "+detail)
	}
	if p.setUpFailure != "" {
		body = append(body, "")
		for _, line := range wrapLong("Set-up failed: "+tildifyWithin(p.setUpFailure, a.home), inner-4) {
			body = append(body, "    "+stErr.Render(line))
		}
	}
	return panel("", body, w, h, true)
}

// rowText is a row after its marker.
func (p *pickerScreen) rowText(a *App, row pickerRow, selected bool, nameWidth, poolWidth int, showPool bool) string {
	emphasize := func(text string) string { return text }
	if selected {
		emphasize = rainbow
	}
	switch row.kind {
	case rowSetUpHere:
		return stMuted.Render("+ ") + emphasize("set up "+tildify(p.unregistered, a.home)+" as a context") + stMuted.Render("   not a context yet")
	case rowCloneURL:
		return stMuted.Render("+ ") + emphasize("clone a repository from a URL")
	case rowSetUpOnDisk:
		return stMuted.Render("+ ") + emphasize("set up a clone already on disk")
	}

	text := emphasize(pad(row.name(), nameWidth))
	if row.kind == rowContext && row.listed.err != nil {
		return text + stErr.Render(row.listed.err.Error())
	}
	if showPool {
		text += stMuted.Render(pad(p.poolOf(a, row), poolWidth))
	}
	if verb, busy := a.rowVerb(row.name()); busy {
		return text + a.spinner.View() + " " + stMuted.Render(verb)
	}
	opened := ""
	if row.kind == rowContext {
		opened = ago(row.listed.opened)
		if opened == "" {
			opened = "never"
		}
	}
	return text + pad(p.countsOf(row), pickerCountsWidth) + stMuted.Render(fmt.Sprintf("%4s", opened))
}

// poolOf is the pool directory a context or set-up row shows.
func (p *pickerScreen) poolOf(a *App, row pickerRow) string {
	if row.kind == rowSettingUp {
		return tildify(row.planned.Root, a.home)
	}
	if row.listed.err != nil {
		return ""
	}
	return tildify(row.listed.registration.Root, a.home)
}

// countsOf is a context's counts as git worktree list gives them.
func (p *pickerScreen) countsOf(row pickerRow) string {
	details, counted := p.details[row.name()]
	switch {
	case !counted:
		return ""
	case details.mainMissing:
		return stWarn.Render("main clone missing")
	case details.countErr != nil:
		return stErr.Render(details.countErr.Error())
	}
	return stMuted.Render(fmt.Sprintf("%d checked out · %d free", details.counts.CheckedOut, details.counts.Free))
}

// detail is what the lines under the list say about the selected row.
func (p *pickerScreen) detail(a *App, row pickerRow, w int) []string {
	var lines []string
	add := func(text string) { lines = append(lines, wrap(text, w)...) }
	switch row.kind {
	case rowSetUpHere:
		add(stMuted.Render("This directory is a git clone that dv does not manage yet."))
		add(stMuted.Render("Enter shows the directories as they will be before anything changes."))
	case rowCloneURL:
		working, _ := os.Getwd()
		add(stMuted.Render("Clones into " + tildify(working, a.home) + ", then sets the repository up as a context."))
	case rowSetUpOnDisk:
		add(stMuted.Render("Sets up a clone from anywhere on disk. dv shows the directories as they will be first."))
	case rowSettingUp:
		add(stMuted.Render("dv is setting " + row.name() + " up. It opens once set-up finishes."))
	case rowContext:
		if row.listed.err != nil {
			add(stErr.Render(row.listed.err.Error()))
			add(stMuted.Render(keys.Key(keymap.PickerForget) + " forgets it, leaving its directories as they are."))
			break
		}
		registration := row.listed.registration
		details := p.details[row.name()]
		about := stMuted.Render("main clone ") + tildify(registration.Main, a.home)
		if details.templateName != "" {
			about += stMuted.Render("  ·  template ") + details.templateName
		}
		if details.base != "" {
			about += stMuted.Render("  ·  base ") + details.base
		}
		lines = append(lines, truncate(about, w))
		add(stMuted.Render("dv opens " + row.name() + " from " + opensFrom(registration.Main, registration.Root, a.home) + "."))
	}
	return lines
}

// opensFrom says where dv opens a context from: anywhere under its pool
// directory, and from its clone too when the pool directory does not hold
// it.
func opensFrom(main, root, home string) string {
	if strings.HasPrefix(main, root+string(os.PathSeparator)) {
		return "anywhere under " + tildify(root, home)
	}
	return tildify(main, home) + ", or anywhere under " + tildify(root, home)
}

// renderPickerHeader is the header outside every context: a breadcrumb of
// the screens open, with how many contexts the picker lists on the right.
func (a *App) renderPickerHeader(w int) []string {
	title := stBold.Render("dv")
	for _, open := range a.stack {
		if named, ok := open.(titled); ok {
			title += stMuted.Render("  ›  ") + named.title()
		}
	}
	right := ""
	if picker, onTop := a.top().(*pickerScreen); onTop {
		right = stMuted.Render(plural(len(picker.contexts), "context", "contexts"))
	}
	inner := w - 4
	return []string{"  " + pad(spread(title, right, inner), inner) + "  ", ""}
}

func (p *pickerScreen) hints(a *App) []hint {
	back := "quit"
	if _, ok := p.origin(); ok {
		back = "back"
	}
	return []hint{
		{keys.Pair(keymap.ListUp, keymap.ListDown), "move"},
		{keys.Key(keymap.PickerOpen), "open"},
		{keys.Key(keymap.PickerForget), "forget"},
		{keys.Key(keymap.PickerBack), back},
	}
}

func (p *pickerScreen) help() []helpSection {
	return []helpSection{{"Contexts", []hint{
		{keys.Keys(keymap.ListUp), "move up"},
		{keys.Keys(keymap.ListDown), "move down"},
		{keys.Keys(keymap.PickerOpen), "open the context, or set one up"},
		{keys.Keys(keymap.PickerForget), "forget the context: dv deletes its settings and leaves its directories alone"},
		{keys.Keys(keymap.PickerBack), "back to the context you came from, or quit"},
	}}}
}

func (p *pickerScreen) title() string { return "contexts" }
