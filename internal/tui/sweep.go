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
}

type sweepPhase int

const (
	sweepFetching sweepPhase = iota
	sweepListing
	sweepListed
)

type sweepItem struct {
	c      pool.SweepCandidate
	chosen bool
	stash  bool // stash the worktree's changes rather than discard them
	state  sweepItemState
	note   string // once swept, what sweeping did; once failed, why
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
func (it *sweepItem) open() bool { return it.state == itemWaiting && it.c.Selectable() }

// sweepCloseDelay is how long the screen stays once the work has ended and
// nothing is left to choose.
const sweepCloseDelay = 3 * time.Second

type (
	sweepFetchMsg struct{ err error }
	sweepListMsg  struct {
		cands []pool.SweepCandidate
		err   error
	}
	// sweepCloseMsg says the countdown it numbers may have run out.
	sweepCloseMsg struct{ countdown int }
)

// openSweep shows the sweep under way, or starts one.
func (a *App) openSweep() tea.Cmd {
	if a.sweep == nil {
		a.sweep = &sweepScreen{}
		return a.push(a.sweep)
	}
	if a.top() != a.sweep {
		a.stack = append(a.stack, a.sweep)
	}
	return nil
}

func (s *sweepScreen) animating() bool { return s.phase != sweepListed }

func (s *sweepScreen) init(a *App) tea.Cmd {
	s.ctx, s.cancel = context.WithCancel(a.ctx)
	if a.fetching {
		return nil // the background fetch's result comes to fetched
	}
	repo, ctx := a.repo, s.ctx
	return func() tea.Msg { return sweepFetchMsg{err: repo.Fetch(ctx)} }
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
	return tea.Batch(a.reloadSnapshot(), func() tea.Msg {
		cands, err := repo.SweepCandidates(ctx)
		return sweepListMsg{cands: cands, err: err}
	})
}

// listed takes the candidates, choosing the clean ones and sweeping them at
// once.
func (s *sweepScreen) listed(a *App, msg sweepListMsg) tea.Cmd {
	if s.phase != sweepListing {
		return nil
	}
	s.phase = sweepListed
	if msg.err != nil {
		s.err = msg.err.Error()
		return nil
	}
	for _, c := range msg.cands {
		s.items = append(s.items, sweepItem{c: c, chosen: c.DefaultSelected()})
	}
	if len(s.items) == 0 {
		return s.countDown()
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
	case fetchDoneMsg:
		return a.sweep.fetched(a, msg.err)
	}
	return nil
}

func (s *sweepScreen) update(a *App, msg tea.Msg) tea.Cmd {
	if press, ok := msg.(tea.KeyPressMsg); ok {
		return s.key(a, press.String())
	}
	return nil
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
		if item.open() && item.c.Status.Dirty {
			item.stash = !item.stash
			item.chosen = item.chosen || item.stash
		}
	case keys.Is(k, keymap.ListToggleAll):
		s.chooseAll()
	case keys.Is(k, keymap.ListConfirm):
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
	if text, lvl := s.summary(); text != "" {
		a.notify(lvl, text)
	}
}

// summary says what the sweep did and kept for later.
func (s *sweepScreen) summary() (string, level) {
	if s.err != "" && len(s.items) == 0 {
		return "", levelInfo
	}
	swept, failed, kept := s.counts()
	var parts []string
	switch {
	case len(s.items) == 0:
		return "Nothing to sweep", levelInfo
	case swept > 0:
		parts = append(parts, "Swept "+plural(swept, "branch", "branches"))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	if kept > 0 {
		keptWords := plural(kept, "branch", "branches") + " for later"
		if swept == 0 && failed == 0 {
			parts = append(parts, "Kept "+keptWords)
		} else {
			parts = append(parts, "kept "+keptWords)
		}
	}
	if failed > 0 {
		return strings.Join(parts, "; "), levelError
	}
	return strings.Join(parts, "; "), levelInfo
}

// counts tallies the items swept, failed, and left unswept.
func (s *sweepScreen) counts() (swept, failed, kept int) {
	for _, it := range s.items {
		switch it.state {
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
	for _, it := range s.items {
		if it.state == itemSweeping {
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
		if it := &s.items[i]; it.open() && it.chosen {
			chosen = append(chosen, it)
			steps = append(steps, s.sweepStep(a, it))
		}
	}
	if len(steps) == 0 {
		if s.leftToChoose() > 0 {
			a.notify(levelInfo, "Nothing chosen: "+keys.Key(keymap.ListToggle)+" chooses a branch")
		}
		return nil
	}
	cmd := a.runOp(action{label: "sweeping", steps: steps, done: s.workEnded})
	if cmd == nil {
		return nil // refused: another action is at work on one of them
	}
	for _, it := range chosen {
		it.state = itemSweeping
	}
	s.closeAt = time.Time{}
	return cmd
}

// sweepStep is the step that sweeps one item. A worktree with changes has
// them discarded, or stashed when the person said so; a clean one is freed
// only while it stays clean, so changes made since the sweep read it are
// never discarded.
func (s *sweepScreen) sweepStep(a *App, item *sweepItem) step {
	candidate, repo := item.c, a.repo
	changes := pool.RefuseChanges
	switch {
	case candidate.Status.Dirty && item.stash:
		changes = pool.StashChanges
	case candidate.Status.Dirty:
		changes = pool.DiscardChanges
	}
	kind, verb := pool.ActionDetach, "freeing"
	if candidate.Gone {
		kind, verb = pool.ActionRemove, "removing"
	}
	// note is what sweeping did, which the work leaves for the row; the
	// step's report reaches the screen only after the work has written it.
	var note string
	swept := step{
		row:         candidate.Branch,
		verb:        verb,
		independent: true,
		work: func(ctx context.Context) opResult {
			var res opResult
			if candidate.Worktree != "" {
				res.touched = []string{candidate.Worktree}
			}
			freed, err := repo.Sweep(ctx, candidate, changes)
			if err != nil {
				res.err = friendly(err)
				return res
			}
			note = sweptNote(candidate, freed)
			res.warning = joinWarnings(gitWarning(freed.Warning), record(repo, pool.Action{
				Kind:      kind,
				By:        pool.ActionSweep,
				Branch:    candidate.Branch,
				Commit:    freed.Commit,
				Worktree:  freed.Worktree,
				Stash:     freed.Stash,
				Discarded: freed.Discarded,
			}))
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
	if candidate.Gone {
		swept.edits = []pool.Edit{pool.Removed(candidate.Branch)}
	} else {
		swept.edits = []pool.Edit{pool.Detached(candidate.Branch)}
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

// --- view ----------------------------------------------------------------------

func (s *sweepScreen) view(a *App, w, h int) string {
	inner := w - 4
	var lines []string
	if s.err != "" {
		lines = append(lines, wrap(stWarn.Render(s.err), inner)...)
		lines = append(lines, "")
	}
	switch {
	case s.phase == sweepFetching:
		lines = append(lines, a.spinner.View()+" "+stMuted.Render("Fetching origin to see which branches were deleted…"))
		return gutter(lines, w, h)
	case s.phase == sweepListing:
		lines = append(lines, a.spinner.View()+" "+stMuted.Render("Checking branches…"))
		return gutter(lines, w, h)
	case len(s.items) == 0 && s.err != "":
		return gutter(lines, w, h)
	case len(s.items) == 0:
		lines = append(lines, "Nothing to sweep.",
			stMuted.Render("No local branch was deleted on origin, and every checked-out branch has a commit of yours."))
		if !s.closeAt.IsZero() {
			lines = append(lines, "", stMuted.Render(s.closingIn()))
		}
		return gutter(lines, w, h)
	}
	lines = append(lines, stMuted.Render(s.progress()), "")
	var list []string
	cursorLine := 0
	nameW := s.nameWidth()
	for i := range s.items {
		it := &s.items[i]
		if i == 0 || it.c.Gone != s.items[i-1].c.Gone {
			if i > 0 {
				list = append(list, "")
			}
			if it.c.Gone {
				list = append(list, stMuted.Render("Deleted on origin, usually after a merge. Sweeping removes the local branch."))
			} else {
				list = append(list, stMuted.Render("Branches with no commit of yours. Sweeping frees the worktree and keeps the branch."))
			}
		}
		if i == s.cursor {
			cursorLine = len(list)
		}
		list = append(list, truncate(s.row(a, it, i == s.cursor, nameW), inner))
	}
	listH := max(h-len(lines), 1)
	start := 0
	if cursorLine >= listH {
		start = cursorLine - listH + 1
	}
	lines = append(lines, list[start:min(len(list), start+listH)]...)
	return gutter(lines, w, h)
}

// progress is the line above the list: what is being swept, what was, what
// waits for the person, and when the screen closes.
func (s *sweepScreen) progress() string {
	sweeping := 0
	swept := 0
	for _, it := range s.items {
		switch it.state {
		case itemSweeping:
			sweeping++
		case itemSwept, itemFailed:
			swept++
		}
	}
	var parts []string
	if sweeping > 0 {
		parts = append(parts, fmt.Sprintf("sweeping %d", sweeping))
	}
	if swept > 0 {
		parts = append(parts, fmt.Sprintf("swept %d", swept))
	}
	if left := s.leftToChoose(); left > 0 {
		parts = append(parts, fmt.Sprintf("%d left for you to choose", left))
	}
	if !s.closeAt.IsZero() {
		parts = append(parts, s.closingIn())
	}
	return strings.Join(parts, " · ")
}

// closingIn counts down to the screen closing itself.
func (s *sweepScreen) closingIn() string {
	seconds := max(int((time.Until(s.closeAt)+time.Second-1)/time.Second), 1)
	return fmt.Sprintf("closing in %ds", seconds)
}

// nameWidth fits the longest branch name, up to a limit.
func (s *sweepScreen) nameWidth() int {
	widest := 0
	for _, it := range s.items {
		widest = max(widest, width(it.c.Branch))
	}
	return min(40, widest+2)
}

func (s *sweepScreen) row(a *App, it *sweepItem, selected bool, nameW int) string {
	bar := " "
	if selected {
		bar = selMarker()
	}
	var mark string
	switch {
	case it.state == itemSwept:
		mark = stMuted.Render("✓")
	case it.state == itemFailed:
		mark = stErr.Render("×")
	case it.state == itemSweeping:
		mark = a.spinner.View()
	case !it.c.Selectable():
		mark = stMuted.Render("–")
	case it.chosen && it.c.Status.Dirty && !it.stash:
		mark = stErr.Render("●")
	case it.chosen:
		mark = "●"
	default:
		mark = stMuted.Render("○")
	}
	name := pad(it.c.Branch, nameW)
	if selected {
		name = rainbow(name)
	}
	return bar + " " + mark + " " + name + s.notes(it)
}

// notes describe an item: what sweeping it did or is doing, or else where
// it is checked out and what is at stake there.
func (s *sweepScreen) notes(it *sweepItem) string {
	separator := stMuted.Render(" · ")
	switch it.state {
	case itemSwept:
		return stMuted.Render(it.note)
	case itemFailed:
		return stErr.Render(firstLine(it.note))
	case itemSweeping:
		if it.c.Gone {
			return stMuted.Render("removing")
		}
		return stMuted.Render("freeing " + filepath.Base(it.c.Worktree))
	}
	var notes []string
	switch {
	case it.c.InMain:
		notes = append(notes, stMuted.Render("checked out in the main worktree; switch it there first"))
	case it.c.Worktree == "":
		notes = append(notes, stMuted.Render("not checked out"))
	default:
		notes = append(notes, stMuted.Render(filepath.Base(it.c.Worktree)))
	}
	if it.c.Status.Err != "" {
		notes = append(notes, stWarn.Render("status failed: "+firstLine(it.c.Status.Err)))
	}
	if it.c.Status.Dirty {
		changes := plural(it.c.Status.Files, "uncommitted change", "uncommitted changes")
		switch {
		case it.chosen && it.stash:
			changes += " will be stashed"
		case it.chosen:
			changes += " will be discarded"
		}
		notes = append(notes, stErr.Render(changes))
	}
	if len(it.c.Sessions) > 0 {
		foremost, others := sessionSummary(it.c.Sessions)
		notes = append(notes, stWarn.Render(runtimeName(foremost)+" "+string(foremost.Activity)+others))
	}
	if it.c.Parked {
		notes = append(notes, stMuted.Render("parked"))
	}
	return strings.Join(notes, separator)
}

func (s *sweepScreen) hints(a *App) []hint {
	back := hint{keys.Key(keymap.ListBack), "back"}
	switch {
	case s.phase != sweepListed:
		return []hint{{keys.Key(keymap.ListBack), "cancel"}}
	case s.leftToChoose() == 0 && !s.working():
		return []hint{back}
	}
	hints := []hint{{keys.Key(keymap.ListToggle), "choose"}}
	if it := &s.items[s.cursor]; it.open() && it.c.Status.Dirty {
		instead := "stash instead"
		if it.stash {
			instead = "discard instead"
		}
		hints = append(hints, hint{keys.Key(keymap.ListStash), instead})
	}
	return append(hints,
		hint{keys.Key(keymap.ListToggleAll), "all"},
		hint{keys.Key(keymap.ListConfirm), "sweep chosen"},
		hint{keys.Key(keymap.ListBack), "leave"})
}

func (s *sweepScreen) help() []helpSection {
	return []helpSection{{"sweep", []hint{
		{keys.Keys(keymap.ListToggle), "choose a branch, or unchoose it"},
		{keys.Keys(keymap.ListStash), "stash a chosen branch's changes instead of discarding them, or discard them again"},
		{keys.Keys(keymap.ListToggleAll), "choose every branch left, or none"},
		{keys.Keys(keymap.ListConfirm), "sweep the chosen: remove branches deleted on origin, free worktrees holding others' branches"},
		{keys.Keys(keymap.ListBack), "leave; a sweep at work goes on and sums itself up when it ends"},
	}}, {"on its own", []hint{
		{"swept at once", "anything clean, not parked, and with no session running"},
		{"left to you", "uncommitted changes, parked branches, and running sessions"},
		{"never", "a branch in the main worktree, or one whose status cannot be read"},
	}}}
}

func (s *sweepScreen) title() string { return "sweep" }
