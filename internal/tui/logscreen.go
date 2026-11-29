package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// logScreen lists the action log, newest first, with each entry's undo in
// plain words and the git commands it runs; u runs it. Under the log it
// keeps in view what needs a look: sync issues, a failed fetch, and keymap
// warnings.
type logScreen struct {
	actions []pool.Action
	// undone marks each entry of actions that a later entry undid.
	undone []bool
	err    error // the log could not be read
	cursor int
	offset int // first visible entry
	// guard keeps undo and sync from acting on keys typed on past the one
	// that opened the log.
	guard keyGuard
}

func newLogScreen(a *App) *logScreen {
	s := &logScreen{}
	s.guard.start(a.now())
	s.reload(a)
	return s
}

// reload reads the action log again, keeping the cursor on the entry it was
// on.
func (s *logScreen) reload(a *App) {
	var selected time.Time
	if entry, ok := s.selected(); ok {
		selected = entry.Time
	}
	s.actions, s.err = a.repo.Actions()
	s.undone = pool.UndoneEntries(s.actions)
	for i, entry := range s.actions {
		if entry.Time.Equal(selected) {
			s.cursor = i
		}
	}
	s.cursor = min(s.cursor, max(len(s.actions)-1, 0))
}

func (s *logScreen) selected() (pool.Action, bool) {
	if s.cursor < len(s.actions) {
		return s.actions[s.cursor], true
	}
	return pool.Action{}, false
}

func (s *logScreen) update(a *App, msg tea.Msg) tea.Cmd {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	k := press.String()
	listening, redraw := s.guard.press(a.now())
	acts := keys.Is(k, keymap.LogUndo) || keys.Is(k, keymap.LogSync) || keys.Is(k, keymap.LogForceSync)
	if !listening && acts {
		return redraw
	}
	return tea.Batch(redraw, s.key(a, k))
}

func (s *logScreen) key(a *App, k string) tea.Cmd {
	switch {
	case keys.Is(k, keymap.ListHelp):
		a.openHelp()
	case keys.Is(k, keymap.ListBack):
		a.pop()
	case keys.Is(k, keymap.ListUp):
		s.cursor = max(s.cursor-1, 0)
	case keys.Is(k, keymap.ListDown):
		s.cursor = min(s.cursor+1, max(len(s.actions)-1, 0))
	case keys.Is(k, keymap.ListPageUp):
		s.cursor = max(s.cursor-pageStep, 0)
	case keys.Is(k, keymap.ListPageDown):
		s.cursor = min(s.cursor+pageStep, max(len(s.actions)-1, 0))
	case keys.Is(k, keymap.LogUndo):
		return s.undo(a)
	case keys.Is(k, keymap.LogSync):
		return a.syncCmd(pool.SyncAuto)
	case keys.Is(k, keymap.LogForceSync):
		a.confirm("force sync", []string{
			"Overwrites every .env that differs from the shared source (local edits are lost) and replaces regular files in .claude with links to the main worktree's copies.",
		}, true, "force sync", func() tea.Cmd { return a.syncCmd(pool.SyncForce) })
	}
	return nil
}

// undo runs the selected entry's undo through the action runner.
func (s *logScreen) undo(a *App) tea.Cmd {
	entry, ok := s.selected()
	switch {
	case !ok || len(entry.UndoSteps()) == 0:
		a.notify(levelNote, "Nothing to undo for this entry")
		return nil
	case s.undone[s.cursor]:
		a.notify(levelNote, "Already undone")
		return nil
	}
	repo, nearness := a.repo, a.nearnessTo(entry.Commit)
	undoStep := step{
		row:  entry.Branch,
		verb: "undoing",
		work: func(ctx context.Context) opResult {
			undone, err := repo.Undo(ctx, entry, nearness)
			var res opResult
			if undone.Worktree != "" {
				res.touched = []string{undone.Worktree}
			}
			if done, ok := entry.UndoEntry(undone); ok {
				res.warning = record(repo, done)
			}
			if err != nil {
				res.err = err
				if res.warning != "" {
					res.err = fmt.Errorf("%w; %s", err, res.warning)
				}
				return res
			}
			res.toast = undoneMessage(entry, undone)
			return res
		},
		after: func(a *App, _ opResult) tea.Cmd {
			s.reload(a)
			return nil
		},
	}
	checksOutAgain := slices.Contains(entry.UndoSteps(), pool.CheckOutAgain)
	if slot, free := a.snap.SlotToCheckOutAgain(entry.Worktree, a.statuses, a.sessions, nearness); checksOutAgain && free {
		undoStep.edits = []pool.Edit{pool.CheckedOut(entry.Branch, slot.Path)}
	}
	return a.runOp(action{label: "undoing " + string(entry.Kind) + " " + entry.Branch, steps: []step{undoStep}})
}

// undoneMessage says what undoing entry changed, which is less than its
// steps for an undo run again after it stopped partway, or for a failed
// action, which never moved the branch.
func undoneMessage(entry pool.Action, undone pool.Undone) string {
	restored := slices.Contains(undone.Changed, pool.RestoreBranch)
	checkedOut := slices.Contains(undone.Changed, pool.CheckOutAgain)
	worktree := filepath.Base(undone.Worktree)
	var done []string
	for _, step := range undone.Changed {
		switch {
		case step == pool.RestoreBranch:
			restore := "restored " + entry.Branch + " at " + pool.ShortCommit(entry.Commit)
			if upstream := entry.Upstream; upstream != (pool.Upstream{}) && undone.Upstream == (pool.Upstream{}) {
				restore += " without its upstream, which is gone from " + upstream.Remote
			}
			if entry.Parked {
				restore += ", and parked it"
			}
			done = append(done, restore)
		case step == pool.CheckOutAgain && restored:
			done = append(done, "checked it out again in "+worktree)
		case step == pool.CheckOutAgain:
			done = append(done, "checked "+entry.Branch+" out again in "+worktree)
		case step == pool.ApplyStash && checkedOut:
			done = append(done, "applied stash "+pool.ShortCommit(entry.Stash))
		case step == pool.ApplyStash:
			done = append(done, "applied stash "+pool.ShortCommit(entry.Stash)+" in "+worktree)
		}
	}
	if len(done) == 0 {
		return "Nothing was left to undo for " + entry.Branch
	}
	message := strings.Join(done, ", ")
	return strings.ToUpper(message[:1]) + message[1:]
}

// undoWords describes in plain words what undoing entry does.
func undoWords(entry pool.Action) string {
	var words []string
	for _, step := range entry.UndoSteps() {
		switch step {
		case pool.RestoreBranch:
			restore := "restore " + entry.Branch + " at " + pool.ShortCommit(entry.Commit)
			if upstream := entry.Upstream; upstream != (pool.Upstream{}) {
				restore += " tracking " + upstream.Remote + "/" + strings.TrimPrefix(upstream.Merge, "refs/heads/") + " if that still exists"
			}
			if entry.Parked {
				restore += ", and park it"
			}
			words = append(words, restore)
		case pool.CheckOutAgain:
			worktree := filepath.Base(entry.Worktree)
			if entry.DeletedBranch() {
				words = append(words, "check it out again, in "+worktree+" if that is free")
			} else {
				words = append(words, "check "+entry.Branch+" out again, in "+worktree+" if that is free")
			}
		case pool.ApplyStash:
			words = append(words, "apply stash "+pool.ShortCommit(entry.Stash)+" if the worktree is clean")
		}
	}
	return strings.Join(words, ", then ")
}

// actionWords names what an entry did, in the past tense.
var actionWords = map[pool.ActionKind]string{
	pool.ActionCheckout:       "checked out",
	pool.ActionNew:            "created",
	pool.ActionPark:           "parked",
	pool.ActionUnpark:         "unparked",
	pool.ActionDetach:         "detached",
	pool.ActionRemove:         "removed",
	pool.ActionRestore:        "restored",
	pool.ActionApplyStash:     "applied",
	pool.ActionAddWorktree:    "added",
	pool.ActionRemoveWorktree: "dropped",
}

// failedWords names what a failed entry did not do. A failed entry is only
// recorded for an action that left changes in a stash, which only detach,
// park and remove make.
var failedWords = map[pool.ActionKind]string{
	pool.ActionDetach: "not detached",
	pool.ActionPark:   "not parked",
	pool.ActionRemove: "not removed",
}

// actionWordsWidth fits every entry of actionWords and failedWords.
const actionWordsWidth = 12

// entryNote is what the log says after an entry's branch: where it
// happened, who did it, and where any changes went.
func entryNote(entry pool.Action) string {
	worktree := filepath.Base(entry.Worktree)
	var note string
	switch {
	case entry.Failed:
		note = "failed"
	case entry.Kind == pool.ActionCheckout, entry.Kind == pool.ActionNew:
		note = "into " + worktree
	case entry.Kind == pool.ActionDetach, entry.Kind == pool.ActionPark, entry.Kind == pool.ActionRemove:
		if entry.Worktree != "" {
			note = "freed " + worktree
		} else if entry.Kind != pool.ActionPark {
			note = "not checked out"
		}
	case entry.Kind == pool.ActionRestore:
		note = "at " + pool.ShortCommit(entry.Commit)
		if entry.Worktree != "" {
			note += ", into " + worktree
		}
	case entry.Kind == pool.ActionApplyStash:
		note = "stash " + pool.ShortCommit(entry.Stash) + " in " + worktree
	}
	switch {
	case entry.Kind == pool.ActionApplyStash:
	case entry.Failed:
		note += "; its changes are in stash " + pool.ShortCommit(entry.Stash)
	case entry.Stash != "":
		note += "; stashed " + pool.ShortCommit(entry.Stash)
	case entry.Discarded > 0:
		note += "; discarded " + plural(entry.Discarded, "change", "changes")
	}
	if entry.By != "" {
		note = strings.TrimSuffix("by "+string(entry.By)+"; "+note, "; ")
	}
	if !entry.Undoes.IsZero() {
		note += ", undoing an earlier entry"
	}
	return note
}

// entryTime is when an entry happened, as briefly as the day allows.
func entryTime(at, now time.Time) string {
	at = at.Local()
	sameDay := func(t time.Time) bool { return t.Year() == at.Year() && t.YearDay() == at.YearDay() }
	switch {
	case sameDay(now):
		return at.Format("15:04")
	case now.Sub(at) < 6*24*time.Hour:
		return at.Format("Mon 15:04")
	case at.Year() == now.Year():
		return at.Format("Jan 2")
	}
	return at.Format("Jan 2006")
}

// The log's widths and heights.
const (
	// entryTimeWidth fits every form entryTime takes.
	entryTimeWidth = 9
	// shortCommitWidth fits a commit as pool.ShortCommit abbreviates it.
	shortCommitWidth = 7
	// detailLabelWidth fits the labels under the list: undo, stored.
	detailLabelWidth = 8
	// footerLabelWidth fits the footer's labels: sync issues, fetch failed.
	footerLabelWidth = 13
	// footerLinesMin is the most the footer takes whatever the height, past
	// which it takes only what leaves the list logListMin rows.
	footerLinesMin = 8
	// logFixedRows are the rows around the list: the heading and a blank
	// row above it, then a blank row, the three detail rows and a blank row
	// before the footer.
	logFixedRows = 7
	// logListMin is the fewest rows the list keeps.
	logListMin = 3
)

func (s *logScreen) view(a *App, w, h int) string {
	inner := w - 4
	footer := s.footer(a, inner, max(footerLinesMin, h-logFixedRows-logListMin))
	listH := max(h-logFixedRows-len(footer), logListMin)
	lines := []string{spreadOrLeft(stMuted.Render("actions, newest first"), stMuted.Render(tildify(a.repo.Context.ActionLogPath(), a.home)), inner), ""}
	lines = append(lines, s.list(a, inner, listH)...)
	lines = append(lines, "")
	lines = append(lines, s.detail(inner)...)
	lines = append(lines, "")
	lines = append(lines, footer...)
	return gutter(lines, w, h)
}

// list is the entries that fit in h lines, scrolled to the cursor.
func (s *logScreen) list(a *App, w, h int) []string {
	switch {
	case s.err != nil:
		return append(wrap(stErr.Render("dv could not read the action log: "+s.err.Error()), w), make([]string, h)...)[:h]
	case len(s.actions) == 0:
		return append([]string{stMuted.Render("   No actions yet. Checking out, parking, detaching, removing and sweeping each add one.")}, make([]string, h-1)...)
	}
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+h {
		s.offset = s.cursor - h + 1
	}
	now := time.Now()
	columns := s.columns(w)
	lines := make([]string, h)
	for i := range lines {
		index := s.offset + i
		if index >= len(s.actions) {
			break
		}
		lines[i] = s.row(a, index, now, w, columns)
	}
	return lines
}

// logColumns are the columns the list draws before an entry's words and
// name.
type logColumns struct{ time, commit bool }

// logNameWant is the room the list keeps for an entry's name before it
// drops a column: the longest name, up to this.
const logNameWant = 24

// columns are the columns that leave the entries' names their room in w
// cells: the commit goes first, which the detail rows show in full, then the
// time. The name is what the entry's undo acts on.
func (s *logScreen) columns(w int) logColumns {
	nameW := 0
	for _, entry := range s.actions {
		nameW = max(nameW, min(width(entryName(entry)), logNameWant))
	}
	lead := 2 + actionWordsWidth
	for _, columns := range []logColumns{{time: true, commit: true}, {time: true}} {
		used := lead
		if columns.time {
			used += entryTimeWidth + 2
		}
		if columns.commit {
			used += shortCommitWidth + 2
		}
		if used+nameW <= w {
			return columns
		}
	}
	return logColumns{}
}

// entryName is what an entry names: its branch, or the worktree for an
// entry about a worktree.
func entryName(entry pool.Action) string {
	if entry.Branch == "" {
		return filepath.Base(entry.Worktree)
	}
	return entry.Branch
}

// row is the entry at index, as the list shows it.
func (s *logScreen) row(a *App, index int, now time.Time, w int, columns logColumns) string {
	entry, selected, undone := s.actions[index], index == s.cursor, s.undone[index]
	bar := "  "
	if selected {
		bar = selMarker() + " "
	}
	words := actionWords[entry.Kind]
	if entry.Failed {
		words = failedWords[entry.Kind]
	}
	if words == "" {
		words = string(entry.Kind)
	}
	words = pad(words, actionWordsWidth)
	name := entryName(entry)
	switch {
	case selected:
		words = rainbow(words)
	case undone:
		words, name = stMuted.Render(words), stMuted.Render(name)
	}
	line := bar
	if columns.time {
		line += stMuted.Render(fmt.Sprintf("%*s", entryTimeWidth, entryTime(entry.Time, now))) + "  "
	}
	if columns.commit {
		commit := strings.Repeat(" ", shortCommitWidth)
		if entry.Commit != "" {
			commit = stHash.Render(pad(pool.ShortCommit(entry.Commit), shortCommitWidth))
		}
		line += commit + "  "
	}
	line += words + name
	if note := entryNote(entry); note != "" {
		line += stMuted.Render("  " + note)
	}
	if verb, acting := a.rowVerb(entry.Branch); acting && entry.Branch != "" && selected {
		line += "  " + a.spinner.View() + stMuted.Render(" "+verb)
	} else if undone {
		line += stMuted.Render("  undone")
	}
	return truncate(line, w)
}

// detail is the selected entry's undo, in plain words and as the git
// commands it runs, then the entry as the log stores it.
func (s *logScreen) detail(w int) []string {
	entry, ok := s.selected()
	if !ok {
		return []string{"", "", ""}
	}
	label := stMuted.Render(pad("undo", detailLabelWidth))
	indent := strings.Repeat(" ", detailLabelWidth)
	var lines []string
	if command := entry.UndoCommand(); command != "" {
		state := stMuted.Render("   " + keys.Key(keymap.LogUndo) + " runs it")
		if s.undone[s.cursor] {
			state = stMuted.Render("   done")
		}
		lines = append(lines, truncate(label+undoWords(entry), w), truncate(indent+command+state, w))
	} else {
		lines = append(lines, stMuted.Render("nothing to undo for this entry"), "")
	}
	if entry.Discarded > 0 && len(lines) > 0 {
		lines[1] = truncate(lines[1]+stMuted.Render("  · the "+plural(entry.Discarded, "discarded change", "discarded changes")+" cannot come back"), w)
	}
	stored, _ := json.Marshal(entry)
	return append(lines, truncate(stMuted.Render(pad("stored", detailLabelWidth)+string(stored)), w))
}

// footer is what needs a look besides the log, in at most maxLines lines w
// cells wide: sync issues, a failed fetch, and keymap warnings, each wrapped
// whole so none is cut short, as one that says where an old action went.
func (s *logScreen) footer(a *App, w, maxLines int) []string {
	label := func(text string) string { return stMuted.Render(pad(text, footerLabelWidth)) }
	indent := strings.Repeat(" ", footerLabelWidth)
	wrapped := func(lead string, style lipgloss.Style, text string) []string {
		var lines []string
		for i, line := range wrap(text, max(w-footerLabelWidth, 1)) {
			if i == 0 {
				lines = append(lines, lead+style.Render(line))
				continue
			}
			lines = append(lines, indent+style.Render(line))
		}
		return lines
	}
	issues := a.sortedIssues()
	var lines []string
	if len(issues) == 0 {
		lines = append(lines, label("sync issues")+stMuted.Render("none"))
	} else {
		lines = append(lines, label("sync issues")+stMuted.Render(keys.Key(keymap.LogSync)+" syncs again; "+keys.Key(keymap.LogForceSync)+" forces it, overwriting diverged files"))
		for _, issue := range issues {
			style := stWarn
			if issue.Severity == pool.SeverityError {
				style = stErr
			}
			lines = append(lines, wrapped(indent, style, issue.String())...)
		}
	}
	if a.fetchErr != "" {
		lines = append(lines, truncate(label("fetch failed")+stWarn.Render(firstLine(a.fetchErr)), w))
	}
	for _, warning := range keys.Warnings {
		lines = append(lines, wrapped(label("keymap"), stWarn, warning)...)
	}
	return limitLines(lines, maxLines)
}

func (s *logScreen) hints(a *App) []hint {
	if s.guard.deaf(a.now()) {
		return []hint{notListening, {keys.Key(keymap.ListBack), "back"}}
	}
	hints := []hint{{keys.Pair(keymap.ListUp, keymap.ListDown), "move"}, {keys.Key(keymap.LogUndo), "undo"}}
	if len(a.issues) > 0 {
		hints = append(hints, hint{keys.Key(keymap.LogSync), "sync"}, hint{keys.Key(keymap.LogForceSync), "force sync"})
	}
	return append(hints, hint{keys.Key(keymap.ListBack), "back"})
}

func (s *logScreen) help() []helpSection {
	return []helpSection{{"log", []hint{
		{keys.Keys(keymap.ListUp) + " " + keys.Keys(keymap.ListDown) + " " + keys.Keys(keymap.ListPageUp) + " " + keys.Keys(keymap.ListPageDown), "move"},
		{keys.Keys(keymap.LogUndo), "undo the entry: check the branch out again, restore a removed branch at its commit, apply its stash into a clean worktree"},
		{keys.Keys(keymap.LogSync), "sync .env and .claude now (safe changes only)"},
		{keys.Keys(keymap.LogForceSync), "force sync: overwrite diverged files"},
		{keys.Keys(keymap.ListBack), "back"},
	}}}
}

func (s *logScreen) title() string { return "log" }
