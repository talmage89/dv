package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// sweepScreen clears away branches that no longer need a place: it removes
// branches whose upstream was deleted on origin, and frees worktrees holding
// branches that are not the user's, keeping those branches. It fetches and
// finds the candidates by itself, and sweeps the clean ones one after
// another straight away. The rest wait, unchosen, for the person. Leaving
// the screen does not stop the work; the App keeps the sweep until it ends.
type sweepScreen struct {
	phase  sweepPhase
	items  []sweepItem
	cursor int
	err    string // the fetch or the search for candidates failed
	// ctx is what the fetch and the search for candidates run under, and
	// cancel stops them when the person leaves before they end.
	ctx    context.Context
	cancel context.CancelFunc
	// closeAt is when the screen closes itself, once nothing is left to
	// choose and the work has ended; closes numbers the countdowns, so only
	// the latest closes the screen.
	closeAt time.Time
	closes  int
	// guard keeps choose, choose all, stash and sweep from acting on keys
	// typed on past the one that opened the screen, from when it opens and
	// from when its candidates appear.
	guard keyGuard
}

type sweepPhase int

const (
	sweepFetching sweepPhase = iota
	sweepListing
	sweepListed
)

type sweepItem struct {
	candidate pool.SweepCandidate
	chosen    bool
	stash     bool // stash the worktree's changes rather than discard them
	state     sweepItemState
	note      string // once swept, what sweeping did; once failed, why
}

type sweepItemState int

const (
	itemWaiting sweepItemState = iota
	itemSweeping
	itemSwept
	itemFailed
)

// open reports whether the item still waits for the person: not swept,
// not being swept, and allowed to be.
func (item *sweepItem) open() bool { return item.state == itemWaiting && item.candidate.Selectable() }

// sweepCloseDelay is how long the screen stays once the work has ended and
// nothing is left to choose.
const sweepCloseDelay = 3 * time.Second

type (
	sweepFetchMsg struct{ err error }
	sweepListMsg  struct {
		candidates []pool.SweepCandidate
		err        error
	}
	// sweepCloseMsg says the countdown it numbers may have run out.
	sweepCloseMsg struct{ countdown int }
	// sweepHeldMsg says the typing guard that held sweep's start may
	// listen now.
	sweepHeldMsg struct{ sweep *sweepScreen }
)

// openSweep shows the sweep under way, or starts one.
func (a *App) openSweep() tea.Cmd {
	if a.sweep == nil {
		a.sweep = &sweepScreen{}
		a.sweep.guard.start(a.now())
		return a.push(a.sweep)
	}
	if a.top() != a.sweep {
		a.sweep.guard.start(a.now())
		a.stack = append(a.stack, a.sweep)
	}
	return nil
}

func (s *sweepScreen) animating() bool { return s.phase != sweepListed }

func (s *sweepScreen) init(a *App) tea.Cmd {
	s.ctx, s.cancel = context.WithCancel(a.background)
	if a.fetching {
		return nil // the background fetch's result comes to fetched
	}
	repo, ctx := a.repo, s.ctx
	return a.bound(func() tea.Msg { return sweepFetchMsg{err: repo.Fetch(ctx)} })
}

// fetched goes on to find the candidates once origin has been fetched. A
// failed fetch is no reason not to sweep from the last one.
func (s *sweepScreen) fetched(a *App, err error) tea.Cmd {
	if s.phase != sweepFetching {
		return nil
	}
	if err != nil {
		s.err = firstLine(err.Error()) + "; showing results from the last fetch"
	}
	s.phase = sweepListing
	repo, ctx := a.repo, s.ctx
	return tea.Batch(a.reloadSnapshot(), a.bound(func() tea.Msg {
		candidates, err := repo.SweepCandidates(ctx)
		return sweepListMsg{candidates: candidates, err: err}
	}))
}

// listed takes the candidates, choosing the clean ones and sweeping them as
// soon as typing cannot have opened the screen.
func (s *sweepScreen) listed(a *App, msg sweepListMsg) tea.Cmd {
	if s.phase != sweepListing {
		return nil
	}
	s.phase = sweepListed
	if msg.err != nil {
		s.err = msg.err.Error()
		return nil
	}
	for _, candidate := range msg.candidates {
		s.items = append(s.items, sweepItem{candidate: candidate, chosen: candidate.DefaultSelected()})
	}
	if len(s.items) == 0 {
		return s.countDown()
	}
	s.guard.start(a.now())
	return s.sweepOnceTypingListens(a)
}

// sweepOnceTypingListens sweeps the chosen candidates, unless typing may
// have opened the screen and its guard does not listen yet. Then it waits
// for the guard: a key that types meanwhile closes the screen, and a sweep
// that typing closed never starts.
func (s *sweepScreen) sweepOnceTypingListens(a *App) tea.Cmd {
	if wait, held := a.typingHolds(s); held {
		return tea.Tick(wait, func(time.Time) tea.Msg { return sweepHeldMsg{sweep: s} })
	}
	return s.sweepChosen(a)
}

// routeSweep hands the sweep the messages of its own background work,
// wherever its screen is.
func (a *App) routeSweep(msg tea.Msg) tea.Cmd {
	if a.sweep == nil {
		return nil
	}
	switch msg := msg.(type) {
	case sweepFetchMsg:
		return a.sweep.fetched(a, msg.err)
	case sweepListMsg:
		return a.sweep.listed(a, msg)
	case sweepCloseMsg:
		return a.sweep.closeDue(a, msg)
	case sweepHeldMsg:
		if msg.sweep != a.sweep {
			return nil // typing closed it
		}
		return a.sweep.sweepOnceTypingListens(a)
	case fetchDoneMsg:
		return a.sweep.fetched(a, msg.err)
	}
	return nil
}

func (s *sweepScreen) update(a *App, msg tea.Msg) tea.Cmd {
	if press, ok := msg.(tea.KeyPressMsg); ok {
		listening, redraw := s.guard.press(a.now())
		if !listening && s.answers(press.String()) {
			return redraw
		}
		return tea.Batch(redraw, s.key(a, press.String()))
	}
	return nil
}

// answers reports whether k chooses, stashes or sweeps, which the guard
// holds back.
func (s *sweepScreen) answers(k string) bool {
	for _, action := range []keymap.Action{keymap.ListToggle, keymap.ListToggleAll, keymap.ListStash, keymap.ListConfirm} {
		if keys.Is(k, action) {
			return true
		}
	}
	return false
}

func (s *sweepScreen) key(a *App, k string) tea.Cmd {
	if keys.Is(k, keymap.ListHelp) {
		a.openHelp()
		return nil
	}
	if keys.Is(k, keymap.ListBack) {
		s.leave(a)
		return nil
	}
	if s.phase != sweepListed || len(s.items) == 0 {
		return nil
	}
	item := &s.items[s.cursor]
	switch {
	case keys.Is(k, keymap.ListUp):
		s.cursor = max(s.cursor-1, 0)
	case keys.Is(k, keymap.ListDown):
		s.cursor = min(s.cursor+1, len(s.items)-1)
	case keys.Is(k, keymap.ListToggle):
		if item.open() {
			item.chosen = !item.chosen
		}
	case keys.Is(k, keymap.ListStash):
		if item.open() && item.candidate.Status.Dirty {
			item.stash = !item.stash
			item.chosen = item.chosen || item.stash
		}
	case keys.Is(k, keymap.ListToggleAll):
		s.chooseAll()
	case keys.Is(k, keymap.ListConfirm):
		if !s.anyChosen() && s.leftToChoose() > 0 {
			a.notify(levelNote, "Nothing chosen: "+keys.Key(keymap.ListToggle)+" chooses a branch")
			return nil
		}
		return s.sweepChosen(a)
	}
	return nil
}

// chooseAll chooses every open item, or unchooses them all when every one
// is chosen already.
func (s *sweepScreen) chooseAll() {
	all := true
	for i := range s.items {
		if s.items[i].open() && !s.items[i].chosen {
			all = false
		}
	}
	for i := range s.items {
		if s.items[i].open() {
			s.items[i].chosen = !all
		}
	}
}

// leave closes the screen. A sweep still at work goes on and sums itself up
// when it ends; otherwise it ends here, saying what it did.
func (s *sweepScreen) leave(a *App) {
	a.pop()
	if s.phase != sweepListed {
		s.cancel()
		a.sweep = nil
		return
	}
	if !s.working() {
		s.end(a)
	}
}

// end forgets the sweep, saying what it did and kept.
func (s *sweepScreen) end(a *App) {
	a.sweep = nil
	if lvl, text := s.summary(); text != "" {
		a.notify(lvl, text)
	}
}

// summary says what the sweep did and kept for later.
func (s *sweepScreen) summary() (level, string) {
	if s.err != "" && len(s.items) == 0 {
		return levelInfo, ""
	}
	swept, failed, kept := s.counts()
	var parts []string
	switch {
	case len(s.items) == 0:
		return levelNote, "Nothing to sweep"
	case swept > 0:
		parts = append(parts, "Swept "+plural(swept, "branch", "branches"))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	switch {
	case kept > 0 && swept == 0 && failed == 0:
		return levelNote, "Kept " + plural(kept, "branch", "branches") + " for later"
	case kept > 0:
		parts = append(parts, fmt.Sprintf("kept %d for later", kept))
	}
	if failed > 0 {
		return levelError, strings.Join(parts, "; ")
	}
	return levelInfo, strings.Join(parts, "; ")
}

// counts tallies the items swept, failed, and left unswept.
func (s *sweepScreen) counts() (swept, failed, kept int) {
	for _, item := range s.items {
		switch item.state {
		case itemSwept:
			swept++
		case itemFailed:
			failed++
		case itemWaiting:
			kept++
		}
	}
	return swept, failed, kept
}

// working reports whether any item is being swept.
func (s *sweepScreen) working() bool {
	for _, item := range s.items {
		if item.state == itemSweeping {
			return true
		}
	}
	return false
}

// anyChosen reports whether an item waiting to be swept is chosen.
func (s *sweepScreen) anyChosen() bool {
	for i := range s.items {
		if s.items[i].open() && s.items[i].chosen {
			return true
		}
	}
	return false
}

// leftToChoose counts the items still waiting for the person.
func (s *sweepScreen) leftToChoose() int {
	count := 0
	for i := range s.items {
		if s.items[i].open() {
			count++
		}
	}
	return count
}

// sweepChosen sweeps the chosen items one after another. Each stands alone,
// so one that fails leaves the rest to run.
func (s *sweepScreen) sweepChosen(a *App) tea.Cmd {
	var chosen []*sweepItem
	var steps []step
	for i := range s.items {
		if item := &s.items[i]; item.open() && item.chosen {
			chosen = append(chosen, item)
			steps = append(steps, s.sweepStep(a, item))
		}
	}
	if len(steps) == 0 {
		return nil
	}
	cmd := a.runOp(action{label: "sweeping", steps: steps, done: s.workEnded})
	if cmd == nil {
		return nil // refused: another action is at work on one of them
	}
	for _, item := range chosen {
		item.state = itemSweeping
	}
	s.closeAt = time.Time{}
	return cmd
}

// sweepStep is the step that sweeps one item. A worktree with changes has
// them discarded, or stashed when the person said so; a clean one is freed
// only while it stays clean, so changes made since the sweep read it are
// never discarded.
func (s *sweepScreen) sweepStep(a *App, item *sweepItem) step {
	candidate, repo := item.candidate, a.repo
	changes := pool.RefuseChanges
	switch {
	case candidate.Status.Dirty && item.stash:
		changes = pool.StashChanges
	case candidate.Status.Dirty:
		changes = pool.DiscardChanges
	}
	verb, edit := "freeing", pool.Detached
	if candidate.Gone {
		verb, edit = "removing", pool.Removed
	}
	// note is what sweeping did, which the work leaves for the row; the
	// step's report reaches the screen only after the work has written it.
	var note string
	swept := step{
		row:         candidate.Branch,
		verb:        verb,
		edits:       []pool.Edit{edit(candidate.Branch)},
		independent: true,
		work: func(ctx context.Context) opResult {
			var res opResult
			if candidate.Worktree != "" {
				res.touched = []string{candidate.Worktree}
			}
			freed, err := repo.Sweep(ctx, candidate, changes)
			entry := freed.SweepEntry(candidate)
			if err != nil {
				res.err = failedFreeing(repo, err, freed, entry)
				return res
			}
			note = sweptNote(candidate, freed)
			res.warning = joinWarnings(gitWarning(freed.Warning), record(repo, entry))
			if res.warning != "" {
				res.warning = candidate.Branch + ": " + res.warning
			}
			return res
		},
		after: func(_ *App, res opResult) tea.Cmd {
			item.state, item.note = itemSwept, note
			if res.err != nil {
				item.state, item.note = itemFailed, res.err.Error()
			}
			return nil
		},
	}
	if changes != pool.RefuseChanges {
		swept.statuses = map[string]pool.Status{candidate.Worktree: {CheckedAt: time.Now()}}
	}
	return swept
}

// sweptNote says what sweeping a candidate did.
func sweptNote(candidate pool.SweepCandidate, freed pool.Freed) string {
	note := "removed"
	if !candidate.Gone {
		note = "freed " + filepath.Base(freed.Worktree)
	}
	if freed.Stash != "" {
		note += "; changes stashed as " + pool.ShortCommit(freed.Stash)
	}
	return note
}

// workEnded follows one batch of sweeping to its end. Once nothing is being
// swept, a sweep whose screen was left sums itself up; on screen, it counts
// down to closing when nothing is left to choose.
func (s *sweepScreen) workEnded(a *App, _ []opResult) tea.Cmd {
	if s.working() {
		return nil
	}
	if !slices.Contains(a.stack, screen(s)) {
		s.end(a)
		return nil
	}
	if s.leftToChoose() == 0 {
		return s.countDown()
	}
	return nil
}

// countDown starts the wait before the screen closes itself.
func (s *sweepScreen) countDown() tea.Cmd {
	s.closes++
	s.closeAt = time.Now().Add(sweepCloseDelay)
	countdown := s.closes
	return tea.Tick(sweepCloseDelay, func(time.Time) tea.Msg { return sweepCloseMsg{countdown: countdown} })
}

// closeDue closes the screen when the latest countdown has run out. Under
// the help sheet it waits for the sheet to close.
func (s *sweepScreen) closeDue(a *App, msg sweepCloseMsg) tea.Cmd {
	if msg.countdown != s.closes || s.closeAt.IsZero() {
		return nil
	}
	if a.top() != s {
		return tea.Tick(time.Second, func(time.Time) tea.Msg { return msg })
	}
	s.closeAt = time.Time{}
	a.pop()
	s.end(a)
	return nil
}
