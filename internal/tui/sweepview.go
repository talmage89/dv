package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/talmage89/dv/keymap"
)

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
	nameW := s.nameWidth(inner)
	for i := range s.items {
		item := &s.items[i]
		if i == 0 || item.candidate.Gone != s.items[i-1].candidate.Gone {
			if i > 0 {
				list = append(list, "")
			}
			if item.candidate.Gone {
				list = append(list, stMuted.Render("Deleted on origin, usually after a merge. Sweeping removes the local branch."))
			} else {
				list = append(list, stMuted.Render("Branches with no commit of yours. Sweeping frees the worktree and keeps the branch."))
			}
		}
		if i == s.cursor {
			cursorLine = len(list)
		}
		list = append(list, truncate(s.row(a, item, i == s.cursor, nameW, inner), inner))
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
	for _, item := range s.items {
		switch item.state {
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

const (
	// sweepNameMax is the widest the column of branch names grows.
	sweepNameMax = 40
	// sweepNameMin is the narrowest the column of branch names shrinks to
	// leave room for what is at stake.
	sweepNameMin = 12
)

// nameWidth fits the longest branch name, up to a limit, in rows w cells
// wide. On a narrow row it shrinks, cutting long names short, so that each
// item's shortest note, which says what sweeping it does with what is at
// stake, still fits beside it.
func (s *sweepScreen) nameWidth(w int) int {
	widest, stakeNote := 0, 0
	for i := range s.items {
		item := &s.items[i]
		widest = max(widest, width(item.candidate.Branch))
		if shorter := s.shorterNotes(item); len(shorter) > 0 {
			stakeNote = max(stakeNote, width(shorter[len(shorter)-1]))
		}
	}
	nameW := min(sweepNameMax, widest+2)
	if room := w - sweepRowLead - stakeNote; room < nameW {
		nameW = max(room, sweepNameMin)
	}
	return nameW
}

// sweepRowLead is the width of a row before its name: the selection
// marker, the item's mark, and the spaces after each.
const sweepRowLead = 4

// row draws an item in w cells, with notes short enough to fit when the full
// ones would not.
func (s *sweepScreen) row(a *App, item *sweepItem, selected bool, nameW, w int) string {
	bar := " "
	if selected {
		bar = selMarker()
	}
	var mark string
	switch {
	case item.state == itemSwept:
		mark = stMuted.Render("✓")
	case item.state == itemFailed:
		mark = stErr.Render("×")
	case item.state == itemSweeping:
		mark = a.spinner.View()
	case !item.candidate.Selectable():
		mark = stMuted.Render("–")
	case item.chosen && item.candidate.Status.Dirty && !item.stash:
		mark = stErr.Render("●")
	case item.chosen:
		mark = "●"
	default:
		mark = stMuted.Render("○")
	}
	name := pad(truncate(item.candidate.Branch, nameW-2), nameW)
	if selected {
		name = rainbow(name)
	}
	notes := s.notes(item)
	for _, shorter := range s.shorterNotes(item) {
		if width(notes) <= w-sweepRowLead-nameW {
			break
		}
		notes = shorter
	}
	return bar + " " + mark + " " + name + notes
}

// notes describe an item: what sweeping it did or is doing, or else where
// it is checked out and what is at stake there.
func (s *sweepScreen) notes(item *sweepItem) string {
	separator := stMuted.Render(" · ")
	switch item.state {
	case itemSwept:
		return stMuted.Render(item.note)
	case itemFailed:
		return stErr.Render(firstLine(item.note))
	case itemSweeping:
		if item.candidate.Gone {
			return stMuted.Render("removing")
		}
		return stMuted.Render("freeing " + filepath.Base(item.candidate.Worktree))
	}
	changes := plural(item.candidate.Status.Files, "uncommitted change", "uncommitted changes")
	switch {
	case item.chosen && item.stash:
		changes += " will be stashed"
	case item.chosen:
		changes += " will be discarded"
	}
	notes := append([]string{stMuted.Render(s.place(item))}, s.stakeNotes(item, changes)...)
	return strings.Join(notes, separator)
}

// place says where a waiting item is checked out.
func (s *sweepScreen) place(item *sweepItem) string {
	switch {
	case item.candidate.InMain:
		return "checked out in the main worktree; check out another branch there first"
	case item.candidate.Worktree == "":
		return "not checked out"
	}
	return filepath.Base(item.candidate.Worktree)
}

// shorterNotes are a waiting item's notes for a narrow row, longest first:
// what is at stake in fewer words after where it is checked out, then
// without where unless nothing is at stake.
func (s *sweepScreen) shorterNotes(item *sweepItem) []string {
	if item.state != itemWaiting {
		return nil
	}
	count := plural(item.candidate.Status.Files, "change", "changes")
	changes := count
	switch {
	case item.chosen && item.stash:
		changes = "stashing " + count
	case item.chosen:
		changes = "discarding " + count
	}
	stake := s.stakeNotes(item, changes)
	if len(stake) == 0 {
		return nil
	}
	separator := stMuted.Render(" · ")
	place := stMuted.Render(s.place(item))
	return []string{place + separator + strings.Join(stake, separator), strings.Join(stake, separator)}
}

// stakeNotes say what sweeping a waiting item puts at stake, with its
// uncommitted changes in the given words.
func (s *sweepScreen) stakeNotes(item *sweepItem, changes string) []string {
	var notes []string
	if item.candidate.Status.Err != "" {
		notes = append(notes, stWarn.Render("status failed: "+firstLine(item.candidate.Status.Err)))
	}
	if item.candidate.Status.Dirty {
		notes = append(notes, stErr.Render(changes))
	}
	if len(item.candidate.Sessions) > 0 {
		foremost, others := sessionSummary(item.candidate.Sessions)
		notes = append(notes, stWarn.Render(runtimeName(foremost)+" "+string(foremost.Activity)+others))
	}
	if item.candidate.Parked {
		notes = append(notes, stMuted.Render("parked"))
	}
	return notes
}

// How the sweep's hints drop on a narrow row: stash and all first, then
// choose and sweep; the way out never drops.
const (
	rankSweepChoose = 0
	rankSweepExtra  = 1
)

func (s *sweepScreen) hints(a *App) []hint {
	back := hint{keys.Key(keymap.ListBack), "back"}
	switch {
	case s.phase != sweepListed:
		return []hint{{keys.Key(keymap.ListBack), "cancel"}}
	case s.leftToChoose() == 0 && !s.working():
		return []hint{back}
	case s.guard.deaf(a.now()):
		return []hint{notListening, back}
	}
	item := &s.items[s.cursor]
	answers := func(short bool) []rankedHint {
		ranked := []rankedHint{{hint{keys.Key(keymap.ListToggle), "choose"}, rankSweepChoose}}
		if item.open() && item.candidate.Status.Dirty {
			instead := "stash instead"
			if item.stash {
				instead = "discard instead"
			}
			if short {
				instead = strings.TrimSuffix(instead, " instead")
			}
			ranked = append(ranked, rankedHint{hint{keys.Key(keymap.ListStash), instead}, rankSweepExtra})
		}
		sweep := "sweep chosen"
		if short {
			sweep = "sweep"
		}
		return append(ranked,
			rankedHint{hint{keys.Key(keymap.ListToggleAll), "all"}, rankSweepExtra},
			rankedHint{hint{keys.Key(keymap.ListConfirm), sweep}, rankSweepChoose},
			rankedHint{hint{keys.Key(keymap.ListBack), "leave"}, rankNever})
	}
	// On a narrow row the hints say less before any drops.
	full := answers(false)
	if hintsWidth(full) <= a.w-4 {
		return fitHints(full, a.w-4)
	}
	return fitHints(answers(true), a.w-4)
}

func (s *sweepScreen) help() []helpSection {
	return []helpSection{{"sweep", []hint{
		{keys.Key(keymap.ListUp) + " " + keys.Key(keymap.ListDown), "move"},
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
