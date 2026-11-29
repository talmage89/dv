package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// RunPicker opens the interface outside every context, on the context
// picker, and blocks until it exits, as Run does. start is where dv stands:
// in a clone that is not a context yet, which the picker offers to set up
// first, or elsewhere. Opening a context shows its home screen in the same
// interface.
func RunPicker(ctx context.Context, start config.Location, opts Options, progOpts ...tea.ProgramOption) (Result, error) {
	app, err := newPickerApp(ctx, start, opts)
	if err != nil {
		return Result{}, err
	}
	return app.run(progOpts)
}

// newPickerApp is the interface outside every context, with the picker as
// its only screen. It reads the contexts before the first frame; their
// counts come in the background.
func newPickerApp(ctx context.Context, start config.Location, opts Options) (*App, error) {
	shared, err := config.LoadShared(ctx)
	if err != nil {
		return nil, err
	}
	return newAppShowing(ctx, shared, opts, newPicker(ctx, start)), nil
}

// newPicker is the picker for where dv stands, start, with the contexts
// read; their counts come in the background once it opens.
func newPicker(ctx context.Context, start config.Location) *pickerScreen {
	picker := &pickerScreen{start: start}
	picker.take(loadContexts(ctx, start))
	return picker
}

// pickerScreen lists the contexts dv knows, most recently opened first, to
// open one, forget one, or set a repository up as a new one.
type pickerScreen struct {
	// start is where dv stood when the picker opened: in the open context,
	// when it opened over that context's home screen, so going back returns
	// there; in a clone that is not a context yet; or elsewhere.
	start    config.Location
	contexts []listedContext
	details  map[string]contextDetails // by context name, read in the background
	// free counts each context's free worktrees by name, read in the
	// background once its details are; a context missing from it shows its
	// checked-out count alone.
	free       map[string]int
	settingsIn string // the settings directory, for the list's heading
	// unregistered is the clone dv started in while it is not a context, which
	// the picker offers to set up first.
	unregistered string
	// settingUp are the set-ups running, until each ends.
	settingUp []pool.SetupPlan
	loadErr   error // why the list could not be read
	// countsAsked numbers each count of the contexts, so an older one never
	// replaces a newer; counting is how many are still out.
	countsAsked, counting int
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
// background: its counts from git worktree list, and its detail line. Its
// free worktrees come after, from CountFree.
type contextDetails struct {
	counts       pool.WorktreeCounts
	countErr     error  // pool.ErrCloneMissing when the main clone is gone
	base         string // empty when the main clone is gone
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

type contextsLoadedMsg struct {
	picker *pickerScreen // the picker that asked
	list   contextList
}

type contextsCountedMsg struct {
	picker  *pickerScreen // the picker that asked
	details map[string]contextDetails
	asked   int // which count of the contexts it is
}

// contextsFreeCountedMsg is each context's free worktrees by name, for the
// count of the contexts asked numbers.
type contextsFreeCountedMsg struct {
	picker *pickerScreen // the picker that asked
	free   map[string]int
	asked  int
}

// loadContexts reads the contexts in the order config.Contexts gives them,
// those whose settings cannot be read last, and, when dv started in a clone
// that is not a context, whether it still is not one.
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
	for _, broken := range unreadable {
		list.contexts = append(list.contexts, listedContext{context: broken.Context, err: broken.Err})
	}

	if clone, inClone := start.(config.InRepository); inClone {
		if location, _, err := config.Locate(ctx, clone.Main); err == nil {
			if _, still := location.(config.InRepository); still {
				list.unregistered = clone.Main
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

// readDetails reads one context's counts and detail line.
func readDetails(ctx context.Context, listed listedContext, templates []config.Template) contextDetails {
	var read contextDetails
	registration := listed.registration
	for _, template := range templates {
		if template.Matches(registration, listed.context.Name()) {
			read.templateName = template.Name
			break
		}
	}
	read.counts, read.countErr = pool.CountWorktrees(ctx, registration)
	if errors.Is(read.countErr, pool.ErrCloneMissing) {
		return read
	}
	if settings, err := config.Load(ctx, listed.context); err == nil {
		read.base = settings.String(config.KeyBase)
	}
	return read
}

// countFree counts each context's free worktrees by the rule the home
// screen counts by, all at once, from the details read before.
func countFree(ctx context.Context, details map[string]contextDetails) map[string]int {
	free := make(map[string]int, len(details))
	var mutex sync.Mutex
	var reads sync.WaitGroup
	for name, read := range details {
		if read.countErr != nil {
			continue
		}
		reads.Go(func() {
			count := pool.CountFree(ctx, read.counts.Detached)
			mutex.Lock()
			defer mutex.Unlock()
			free[name] = count
		})
	}
	reads.Wait()
	return free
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
	p.counting++
	p.countsAsked++
	ctx, contexts, asked := a.ctx, slices.Clone(p.contexts), p.countsAsked
	return func() tea.Msg {
		return contextsCountedMsg{picker: p, details: countContexts(ctx, contexts), asked: asked}
	}
}

// checkingWorktrees reports whether counts the picker asked for are still
// out, which the activity line shows as checking worktrees.
func (p *pickerScreen) checkingWorktrees() bool { return p.counting > 0 }

// reload reads the list again in the background, then counts it.
func (p *pickerScreen) reload(a *App) tea.Cmd {
	ctx, start := a.ctx, p.start
	return func() tea.Msg { return contextsLoadedMsg{picker: p, list: loadContexts(ctx, start)} }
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

// key identifies the row across reads of the list. A set-up's row and the
// context it registers share one, so the cursor stays on it once the
// context is listed.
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

// move moves the cursor by delta rows and keeps it on the row it lands on.
func (p *pickerScreen) move(delta int) {
	rows := p.rows()
	p.cursor = min(max(p.cursor+delta, 0), len(rows)-1)
	p.keep = rows[p.cursor].key()
}

func (p *pickerScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case contextsLoadedMsg:
		p.take(msg.list)
		return p.count(a)
	case contextsCountedMsg:
		p.counting--
		if msg.asked != p.countsAsked {
			return nil
		}
		p.details = msg.details
		p.counting++
		ctx, details := a.ctx, msg.details
		return func() tea.Msg {
			return contextsFreeCountedMsg{picker: p, free: countFree(ctx, details), asked: msg.asked}
		}
	case contextsFreeCountedMsg:
		p.counting--
		if msg.asked == p.countsAsked {
			p.free = msg.free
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
		return a.push(newSetupScreen(a, p, setUpHere{clone: p.unregistered}))
	case rowCloneURL:
		return a.push(newSetupScreen(a, p, cloneFromURL{into: p.cloneInto()}))
	case rowSetUpOnDisk:
		return a.push(newSetupScreen(a, p, setUpOnDisk{}))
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
	// The lines under the list say where dv expected the clone, once the
	// count that finds it gone comes in.
	if errors.Is(pool.CheckMainClone(row.listed.registration), pool.ErrCloneMissing) {
		a.notify(levelWarn, cloneMissing(row.name(), row.listed.registration.Main, a.home))
		return p.count(a)
	}
	return openContext(a, row.listed.context)
}

// cloneInto is where the clone-from-URL row clones: beside the pool
// directory of the context whose home opened the picker, or else the
// directory dv runs in.
func (p *pickerScreen) cloneInto() string {
	if origin, fromHome := p.start.(config.InContext); fromHome {
		for _, listed := range p.contexts {
			if listed.err == nil && listed.context.Name() == origin.Context.Name() {
				return filepath.Dir(listed.registration.Root)
			}
		}
	}
	working, _ := os.Getwd()
	return working
}

// cloneMissing says that a context cannot open because its main clone is
// not at main, and how to recover.
func cloneMissing(name, main, home string) string {
	return fmt.Sprintf("%s cannot open: its main clone is missing from %s. Put the clone back there, or %s forgets %s.",
		name, tildify(main, home), keys.Key(keymap.PickerForget), name)
}

// openContext opens dvContext's home screen. The open context's own home is
// under the picker, so it only closes the picker, unless the picker forgot
// that context: then it opens afresh, as any other does. Any other context takes
// the open one's place once every action still working has ended, as a
// quit waits for them (see holdQuit).
func openContext(a *App, dvContext config.Context) tea.Cmd {
	alreadyOpen := a.inContext() && !a.forgotten && a.repo.Name() == dvContext.Name()
	if alreadyOpen {
		a.stack = a.stack[:1]
		return nil
	}
	if a.working() > 0 {
		a.leaving, a.modal, a.opensNext = true, nil, &dvContext
		return nil
	}
	return a.switchTo(dvContext)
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
		"dv deletes this context's settings, its env suffix, its action log and its exec history, all in " + tildify(forgotten.Dir(), a.home) +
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
			done: func(a *App, results []opResult) tea.Cmd {
				forgot := len(results) == 1 && results[0].err == nil
				if forgot && a.inContext() && a.repo.Name() == name {
					a.closeForgotten()
				}
				return p.reload(a)
			},
		})
	})
}

// runSetUp carries a set-up out through the action runner, one step after
// another, each stopping the rest when it fails. A cancel does not stop
// them between steps: the next step finds the set-up cancelled and ends it,
// as pool.Setup.Steps asks. The set-up's row shows the step at work, and the
// picker lists the new context once it is registered. Once it is
// registered the clone is where the plan put it, so every step after says
// the shell follows it, even one that failed, and even when the interface
// closed before the set-up ended.
func (p *pickerScreen) runSetUp(a *App, plan pool.SetupPlan, setup *pool.Setup) tea.Cmd {
	var steps []step
	for _, setupStep := range setup.Steps() {
		steps = append(steps, step{
			row:             plan.Name,
			verb:            setupStep.Verb,
			object:          setupStep.Object,
			runsAfterCancel: true,
			work: func(ctx context.Context) opResult {
				res := opResult{err: setupStep.Do(ctx)}
				if _, registered := setup.Context(); registered {
					res.changeInto = plan.ChangeInto
				}
				return res
			},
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
// step said why on the message line already.
func (p *pickerScreen) setUpEnded(a *App, plan pool.SetupPlan, setup *pool.Setup, results []opResult) {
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
