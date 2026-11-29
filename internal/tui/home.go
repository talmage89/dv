package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

type rowKind int

const (
	rowCheckedOut rowKind = iota
	rowParked
	rowIdle
	rowRemote // not a local branch: fetch it from origin
)

type row struct {
	kind rowKind
	name string       // full branch name
	b    *pool.Branch // nil for rowRemote
}

// homeScreen is the branch list: a search box over checked-out and parked
// branches, most recently active first. Typing filters; lowercase always goes
// to the search box and Shift+letter runs commands, which is unambiguous
// because branch names are lowercase. A paste arrives as one event, so a
// pasted name can never trigger a command.
type homeScreen struct {
	input  textinput.Model
	cursor int
	sel    string // selected branch, kept across refreshes
	offset int    // first visible list line

	// The list only changes with the snapshot or the query, but it is read
	// several times per frame and the gradient animates at ~12 fps.
	cacheSnap  *pool.Snapshot
	cacheQuery string
	cacheRows  []row
}

func newHome() *homeScreen {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "search, or paste a branch and press " + keys.Key(keymap.HomeOpen)
	st := textinput.DefaultStyles(true)
	st.Focused.Placeholder = stMuted
	st.Blurred.Placeholder = stMuted
	st.Focused.Text = stBold
	in.SetStyles(st)
	in.Focus()
	return &homeScreen{input: in}
}

func (h *homeScreen) query() string { return strings.TrimSpace(h.input.Value()) }

// rows builds the visible list for the current query.
func (h *homeScreen) rows(a *App) []row {
	if h.cacheSnap == a.snap && h.cacheQuery == h.query() && h.cacheSnap != nil {
		return h.cacheRows
	}
	rows := h.buildRows(a)
	h.cacheSnap, h.cacheQuery, h.cacheRows = a.snap, h.query(), rows
	return rows
}

func (h *homeScreen) buildRows(a *App) []row {
	q := h.query()
	terms := strings.Fields(strings.ToLower(q))
	match := func(name string) bool {
		lower := strings.ToLower(name)
		for _, t := range terms {
			if !strings.Contains(lower, t) {
				return false
			}
		}
		return true
	}
	var rows []row
	for _, b := range a.snap.CheckedOut() {
		if match(b.Name) {
			rows = append(rows, row{kind: rowCheckedOut, name: b.Name, b: b})
		}
	}
	for _, b := range a.snap.Parked() {
		if match(b.Name) {
			rows = append(rows, row{kind: rowParked, name: b.Name, b: b})
		}
	}
	if q == "" {
		return rows
	}
	const maxIdle = 50
	n := 0
	for _, b := range a.snap.Idle() {
		if n < maxIdle && match(b.Name) && b.Name != a.snap.Main.Branch {
			rows = append(rows, row{kind: rowIdle, name: b.Name, b: b})
			n++
		}
	}
	// An exact match jumps to the top, so pasting a
	// branch name and pressing enter always opens that branch.
	exact := -1
	for i, r := range rows {
		if r.name == q {
			exact = i
			break
		}
	}
	if exact > 0 {
		r := rows[exact]
		copy(rows[1:exact+1], rows[:exact])
		rows[0] = r
	}
	if exact < 0 && !strings.ContainsAny(q, " \t") && validRefName(q) && a.snap.Branches[q] == nil {
		rows = append(rows, row{kind: rowRemote, name: q})
	}
	return rows
}

func (h *homeScreen) selected(a *App) (row, bool) {
	rows := h.rows(a)
	h.syncCursor(rows)
	if h.cursor < len(rows) {
		return rows[h.cursor], true
	}
	return row{}, false
}

// syncCursor keeps the selection on the same branch when the list changes.
func (h *homeScreen) syncCursor(rows []row) {
	if h.sel != "" {
		for i, r := range rows {
			if r.name == h.sel {
				h.cursor = i
				return
			}
		}
	}
	h.cursor = min(max(h.cursor, 0), max(len(rows)-1, 0))
	if h.cursor < len(rows) {
		h.sel = rows[h.cursor].name
	}
}

func (h *homeScreen) move(a *App, delta int) {
	rows := h.rows(a)
	if len(rows) == 0 {
		return
	}
	h.syncCursor(rows)
	h.cursor = min(max(h.cursor+delta, 0), len(rows)-1)
	h.sel = rows[h.cursor].name
}

func (h *homeScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		// Keep only the first line, trimmed: copying a branch name from a web
		// page often brings a trailing newline or spaces along.
		text, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
		msg.Content = strings.TrimSpace(text)
		var cmd tea.Cmd
		h.input, cmd = h.input.Update(msg)
		h.resetSelection()
		return cmd
	case tea.KeyPressMsg:
		return h.key(a, msg)
	}
	var cmd tea.Cmd
	h.input, cmd = h.input.Update(msg)
	return cmd
}

func (h *homeScreen) resetSelection() {
	h.sel = ""
	h.cursor = 0
	h.offset = 0
}

func (h *homeScreen) key(a *App, msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()
	switch {
	case keys.Is(k, keymap.HomeUp):
		h.move(a, -1)
		return nil
	case keys.Is(k, keymap.HomeDown):
		h.move(a, 1)
		return nil
	case keys.Is(k, keymap.HomePageUp):
		h.move(a, -10)
		return nil
	case keys.Is(k, keymap.HomePageDown):
		h.move(a, 10)
		return nil
	case keys.Is(k, keymap.HomeOpen):
		return h.activate(a)
	case keys.Is(k, keymap.HomeEscape):
		if h.input.Value() != "" {
			h.input.SetValue("")
			h.resetSelection()
			return nil
		}
		return tea.Quit
	case keys.Is(k, keymap.HomeHelp):
		a.openHelp()
		return nil
	case keys.Is(k, keymap.HomeNew):
		return a.push(newNewBranch(a, h.newBranchSeed(a)))
	case keys.Is(k, keymap.HomeSweep):
		return a.push(newSweep())
	case keys.Is(k, keymap.HomeExec):
		return a.push(newRun(a))
	case keys.Is(k, keymap.HomeContexts):
		return a.openPicker()
	case keys.Is(k, keymap.HomeConfig):
		return a.push(newConfigScreen(a))
	case keys.Is(k, keymap.HomeLog):
		return a.push(newLogScreen())
	case keys.Is(k, keymap.HomeFetch):
		return a.maybeFetch(true)
	case keys.Is(k, keymap.HomePark):
		return h.park(a)
	case keys.Is(k, keymap.HomeDetach):
		return h.release(a)
	case keys.Is(k, keymap.HomeRemove):
		return h.remove(a)
	case keys.Is(k, keymap.HomeCopy):
		return h.copy(a)
	}
	before := h.input.Value()
	var cmd tea.Cmd
	h.input, cmd = h.input.Update(msg)
	if h.input.Value() != before {
		h.resetSelection()
	}
	return cmd
}

// newBranchSeed prefills the new-branch screen with the search text when it
// names a branch that does not exist yet.
func (h *homeScreen) newBranchSeed(a *App) string {
	q := h.query()
	if q != "" && a.snap.Branches[q] == nil && validRefName(q) {
		return q
	}
	return ""
}

func (h *homeScreen) activate(a *App) tea.Cmd {
	r, ok := h.selected(a)
	if !ok {
		return nil
	}
	if r.kind == rowCheckedOut {
		return a.open(r.b.Worktree)
	}
	name, repo := r.name, a.repo
	verb := "checking out"
	if r.kind == rowRemote {
		verb = "fetching"
	}
	checkout := step{
		row:  name,
		verb: verb,
		work: func(ctx context.Context) opResult {
			res, err := repo.Checkout(ctx, name)
			if err != nil {
				return opResult{err: friendly(err)}
			}
			return opResult{cd: res.Path, touched: []string{res.Path}, toast: "Checked out " + name}
		},
	}
	if slot, ok := a.snap.NextFreeSlot(a.statuses, a.sessions); ok {
		checkout.edits = []pool.Edit{pool.CheckedOut(name, slot.Path)}
	}
	return a.runOp(action{label: verb + " " + name, steps: []step{checkout}})
}

func (h *homeScreen) park(a *App) tea.Cmd {
	r, ok := h.selected(a)
	if !ok || r.kind == rowRemote {
		return nil
	}
	name, repo, worktree := r.name, a.repo, r.b.Worktree
	if r.kind == rowParked {
		unpark := step{
			row:   name,
			verb:  "unparking",
			edits: []pool.Edit{pool.Unparked(name)},
			work: func(ctx context.Context) opResult {
				if err := repo.Unpark(ctx, name); err != nil {
					return opResult{err: err}
				}
				return opResult{toast: "Unparked " + name + " (search to find it)"}
			},
		}
		return a.runOp(action{label: "unparking " + name, steps: []step{unpark}})
	}
	do := func() tea.Cmd {
		park := step{
			row:   name,
			verb:  "parking",
			edits: []pool.Edit{pool.Parked(name)},
			work: func(ctx context.Context) opResult {
				var res opResult
				if worktree != "" {
					res.touched = []string{worktree}
				}
				if _, err := repo.Park(ctx, name, pool.RefuseChanges); err != nil {
					res.err = friendly(err)
					return res
				}
				res.toast = "Parked " + name
				return res
			},
		}
		return a.runOp(action{label: "parking " + name, steps: []step{park}})
	}
	if r.kind == rowCheckedOut {
		if err := h.checkReleasable(a, r); err != nil {
			a.notify(levelWarn, err.Error())
			return nil
		}
		if len(a.sessions[worktree]) > 0 {
			a.confirm("park", []string{stBold.Render(name), "",
				"A Claude session is running in this worktree. Parking detaches it, so the session will find itself on " + a.repo.Base + " instead of " + name + ".",
			}, false, "park anyway", do)
			return nil
		}
	}
	return do()
}

func (h *homeScreen) release(a *App) tea.Cmd {
	r, ok := h.selected(a)
	if !ok || r.kind != rowCheckedOut {
		return nil
	}
	if err := h.checkReleasable(a, r); err != nil {
		a.notify(levelWarn, err.Error())
		return nil
	}
	name, repo, worktree := r.name, a.repo, r.b.Worktree
	do := func() tea.Cmd {
		detach := step{
			row:   name,
			verb:  "detaching",
			edits: []pool.Edit{pool.Detached(name)},
			work: func(ctx context.Context) opResult {
				res := opResult{touched: []string{worktree}}
				if _, err := repo.Detach(ctx, name, pool.RefuseChanges); err != nil {
					res.err = friendly(err)
					return res
				}
				res.toast = "Freed the worktree holding " + name + " and kept the branch"
				return res
			},
		}
		return a.runOp(action{label: "detaching " + name, steps: []step{detach}})
	}
	if len(a.sessions[worktree]) > 0 {
		a.confirm("detach", []string{stBold.Render(name), "",
			"A Claude session is running in this worktree. Detaching moves it off " + name + ".",
		}, false, "detach anyway", do)
		return nil
	}
	return do()
}

// checkReleasable refuses early, with a clear message, when the worktree has
// changes. The pool re-checks before acting.
func (h *homeScreen) checkReleasable(a *App, r row) error {
	if r.b.Worktree == a.snap.Main.Path {
		return fmt.Errorf("%s is checked out in the main worktree", r.name)
	}
	if st := a.statuses[r.b.Worktree]; st.Dirty {
		return fmt.Errorf("%s has %s; commit, stash, or discard them first", r.name, plural(st.Files, "uncommitted change", "uncommitted changes"))
	}
	return nil
}

func (h *homeScreen) remove(a *App) tea.Cmd {
	r, ok := h.selected(a)
	if !ok || r.kind == rowRemote {
		return nil
	}
	if r.b.Worktree != "" {
		if err := h.checkReleasable(a, r); err != nil {
			a.notify(levelWarn, err.Error())
			return nil
		}
	}
	name, repo := r.name, a.repo
	stake, err := repo.Stake(a.ctx, a.snap, name, a.statuses, a.sessions)
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	var lines []string
	danger := stake.OnlyOnBranch > 0
	if danger {
		lines = append(lines, stErr.Render(plural(stake.OnlyOnBranch, "commit exists", "commits exist")+" only in this branch and will be lost."))
	} else {
		lines = append(lines, "Every commit is on another branch or on origin too.")
	}
	if r.b.Worktree != "" {
		lines = append(lines, "Its worktree is freed.")
		if len(a.sessions[r.b.Worktree]) > 0 {
			lines = append(lines, stWarn.Render("A Claude session is running in that worktree."))
		}
	}
	worktree := r.b.Worktree
	a.confirm("remove", append([]string{stBold.Render(name), ""}, lines...), danger, "remove", func() tea.Cmd {
		remove := step{
			row:   name,
			verb:  "removing",
			edits: []pool.Edit{pool.Removed(name)},
			work: func(ctx context.Context) opResult {
				var res opResult
				if worktree != "" {
					res.touched = []string{worktree}
				}
				if _, err := repo.Remove(ctx, name, pool.RefuseChanges); err != nil {
					res.err = friendly(err)
					return res
				}
				res.toast = "Removed " + name
				return res
			},
		}
		return a.runOp(action{label: "removing " + name, steps: []step{remove}})
	})
	return nil
}

func (h *homeScreen) copy(a *App) tea.Cmd {
	r, ok := h.selected(a)
	if !ok {
		return nil
	}
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(r.name)
		_ = cmd.Run()
	}
	a.notify(levelInfo, "Copied "+r.name)
	return tea.SetClipboard(r.name)
}

// --- view ----------------------------------------------------------------------

// Every row shares one grid: selection marker, age, the uncommitted-changes
// marker, the sessions column when an agent runtime is in use, then the name.
// Section headings, the detail lines, and empty states start at the name
// column, so the screen reads as one aligned column of text.
const ageW = 4

func nameCol(a *App) int {
	col := 2 + ageW + 1 + 1 + 1
	if columnWidth := sessionsWidth(a); columnWidth > 0 {
		col += columnWidth + 1
	}
	return col
}

func nameIndent(a *App) string { return strings.Repeat(" ", nameCol(a)) }

// sessionsWidth is the width of the sessions column, 0 when it is hidden. It
// fits every activity word, so only a long multi-session summary moves the
// names.
func sessionsWidth(a *App) int {
	if !a.agents && len(a.sessions) == 0 {
		return 0
	}
	widest := len(pool.ActivityWaiting)
	for _, sessions := range a.sessions {
		foremost, others := sessionSummary(sessions)
		widest = max(widest, width(string(foremost.Activity)+others))
	}
	return widest
}

// activityRank orders session activities by how much they want attention.
var activityRank = map[pool.Activity]int{
	pool.ActivityWaiting: 0,
	pool.ActivityBusy:    1,
	pool.ActivityFailed:  2,
	pool.ActivityRunning: 3,
	pool.ActivityIdle:    4,
	pool.ActivityDone:    5,
	pool.ActivityStopped: 6,
}

// sessionSummary describes a worktree's sessions in a few cells: the session
// that most wants attention, then a count of the others.
func sessionSummary(sessions []pool.Session) (foremost pool.Session, others string) {
	if len(sessions) == 0 {
		return pool.Session{}, ""
	}
	foremost = sessions[0]
	for _, s := range sessions[1:] {
		if activityRank[s.Activity] < activityRank[foremost.Activity] {
			foremost = s
		}
	}
	if len(sessions) > 1 {
		others = fmt.Sprintf(" +%d", len(sessions)-1)
	}
	return foremost, others
}

func activityStyle(activity pool.Activity) lipgloss.Style {
	switch activity {
	case pool.ActivityWaiting:
		return stWarn
	case pool.ActivityFailed:
		return stErr
	case pool.ActivityBusy:
		return plain
	}
	return stMuted
}

// sessionsLine names each session in a worktree with what it is doing,
// grouped under the runtime running it.
func sessionsLine(sessions []pool.Session) string {
	var runtimes []string
	byRuntime := map[string][]string{}
	for _, session := range sessions {
		if _, seen := byRuntime[session.Runtime]; !seen {
			runtimes = append(runtimes, session.Runtime)
		}
		byRuntime[session.Runtime] = append(byRuntime[session.Runtime], sessionWords(session))
	}
	groups := make([]string, 0, len(runtimes))
	for _, name := range runtimes {
		groups = append(groups, stMuted.Render(name+": ")+strings.Join(byRuntime[name], stMuted.Render(", ")))
	}
	return strings.Join(groups, stMuted.Render(" · "))
}

// sessionWords names one session and what it is doing.
func sessionWords(session pool.Session) string {
	var words []string
	if session.Name != "" {
		words = append(words, stMuted.Render(session.Name))
	}
	if session.Background {
		words = append(words, stMuted.Render("(background)"))
	}
	text := activityStyle(session.Activity).Render(string(session.Activity))
	if session.WaitingFor != "" && session.Activity == pool.ActivityWaiting {
		text += stMuted.Render(" (" + session.WaitingFor + ")")
	}
	return strings.Join(append(words, text), " ")
}

func (h *homeScreen) view(a *App, w, ht int) string {
	inner := w - 4
	h.input.SetWidth(inner - 3)
	rows := h.rows(a)
	h.syncCursor(rows)

	body := []string{stMuted.Render("/ ") + h.input.View(), ""}
	detail := h.detail(a, rows, inner)
	listH := ht - 1 - len(body) - 1 - len(detail)
	lines, selLine := h.listLines(a, rows, inner)
	if selLine >= 0 {
		if selLine < h.offset {
			h.offset = selLine
		}
		if selLine >= h.offset+listH {
			h.offset = selLine - listH + 1
		}
	}
	h.offset = min(h.offset, max(len(lines)-listH, 0))
	visible := lines[min(h.offset, len(lines)):]
	if len(visible) > listH {
		visible = visible[:listH]
	}
	body = append(body, visible...)
	// The detail follows the list, next to the row it describes.
	if len(detail) > 0 {
		body = append(body, "")
		body = append(body, detail...)
	}
	return panel("", body, w, ht, true)
}

// listLines renders rows with section headings, returning the line index of
// the selected row.
func (h *homeScreen) listLines(a *App, rows []row, w int) ([]string, int) {
	if len(rows) == 0 {
		if h.query() == "" {
			return []string{stMuted.Render(nameIndent(a) + "No branches checked out. Type or paste a branch name, or press " + keys.Key(keymap.HomeNew) + ".")}, -1
		}
		return []string{stMuted.Render(nameIndent(a) + "No matches.")}, -1
	}
	var lines []string
	sel := -1
	prev := rowKind(-1)
	for i, r := range rows {
		if r.kind != prev && r.kind != rowCheckedOut && r.kind != rowRemote {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			heading := "parked"
			if r.kind == rowIdle {
				heading = "other branches"
			}
			lines = append(lines, stMuted.Render(nameIndent(a)+heading))
		}
		if r.kind == rowRemote && len(lines) > 0 {
			lines = append(lines, "")
		}
		prev = r.kind
		if i == h.cursor {
			sel = len(lines)
		}
		lines = append(lines, h.renderRow(a, r, i == h.cursor, w))
	}
	return lines, sel
}

func (h *homeScreen) renderRow(a *App, r row, selected bool, w int) string {
	bar := "  "
	if selected {
		bar = selMarker() + " "
	}
	name := r.name
	styled := name
	switch {
	case selected:
		styled = rainbow(name)
	case r.kind == rowIdle:
		styled = stMuted.Render(name)
	}
	if r.kind == rowRemote {
		lead := bar + strings.Repeat(" ", ageW+1) + stMuted.Render("+")
		lead += strings.Repeat(" ", nameCol(a)-width(lead))
		return lead + truncate(stMuted.Render("fetch ")+styled+stMuted.Render(" from origin"), w-width(lead))
	}
	dirty, sessionsCell := " ", ""
	verb, acting := a.rowVerb(r.name)
	if r.b.Worktree != "" {
		st := a.statuses[r.b.Worktree]
		switch {
		case st.Err != "":
			dirty = stWarn.Render("?")
		case st.Dirty:
			dirty = stErr.Render("*")
		}
		foremost, others := sessionSummary(a.sessions[r.b.Worktree])
		sessionsCell = activityStyle(foremost.Activity).Render(string(foremost.Activity)) + stMuted.Render(others)
	}
	if acting {
		dirty = a.spinner.View() // in the marker's place while git works on the row
	}
	age := stMuted.Render(fmt.Sprintf("%*s", ageW, ago(r.b.LastActive)))
	lead := bar + age + " " + dirty + " "
	if columnWidth := sessionsWidth(a); columnWidth > 0 {
		lead += pad(sessionsCell, columnWidth) + " "
	}
	if r.b.Gone {
		styled += stWarn.Render("  gone")
	}
	if acting {
		styled += stMuted.Render("  " + verb)
	}
	return lead + truncate(styled, w-width(lead))
}

// detail describes the selected branch in quiet lines under the list: its
// last commit, its state, then its worktree's agent sessions.
func (h *homeScreen) detail(a *App, rows []row, w int) []string {
	if h.cursor >= len(rows) {
		return nil
	}
	r := rows[h.cursor]
	indent := nameIndent(a)
	textW := w - len(indent)
	if r.kind == rowRemote {
		return []string{indent + truncate(stMuted.Render("fetches from origin and checks out into a free worktree"), textW)}
	}
	b := r.b
	var lines []string
	if b.Subject != "" {
		lines = append(lines, indent+truncate(b.Subject+stMuted.Render("  "+ago(b.CommitTime)), textW))
	}
	var facts []string
	switch r.kind {
	case rowParked:
		facts = append(facts, "parked")
	case rowIdle:
		facts = append(facts, "not checked out")
	}
	if b.Worktree != "" {
		st, ok := a.statuses[b.Worktree]
		switch {
		case !ok:
			facts = append(facts, "checking…")
		case st.Err != "":
			facts = append(facts, stWarn.Render("status failed: "+firstLine(st.Err)))
		case st.Dirty:
			facts = append(facts, stErr.Render(plural(st.Files, "uncommitted change", "uncommitted changes")))
		default:
			facts = append(facts, "clean")
		}
	}
	switch {
	case b.Gone:
		facts = append(facts, stWarn.Render("deleted on origin"))
	case b.Upstream == "":
		facts = append(facts, "not pushed")
	case b.Ahead == 0 && b.Behind == 0:
		facts = append(facts, "pushed")
	default:
		facts = append(facts, fmt.Sprintf("%d to push, %d to pull", b.Ahead, b.Behind))
	}
	if b.HasBase {
		facts = append(facts, fmt.Sprintf("%d ahead, %d behind %s", b.BaseAhead, b.BaseBehind, shortRef(a.repo.Base)))
	}
	if t := clock(b.LastActive); t != "" {
		facts = append(facts, "active "+t)
	}
	lines = append(lines, indent+truncate(stMuted.Render(strings.Join(facts, " · ")), textW))
	if sessions := a.sessions[b.Worktree]; b.Worktree != "" && len(sessions) > 0 {
		lines = append(lines, indent+truncate(sessionsLine(sessions), textW))
	}
	return lines
}

// shortRef drops the remote from a ref: origin/main → main.
func shortRef(ref string) string {
	if i := strings.LastIndexByte(ref, '/'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

func (h *homeScreen) status(a *App) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%d checked out", len(a.snap.CheckedOut())))
	free, known := a.freeCount()
	switch {
	case !known:
		parts = append(parts, "counting free…")
	case free == 0:
		parts = append(parts, stWarn.Render("no free worktrees")+stMuted.Render(", "+keys.Key(keymap.HomeConfig)+" adds more"))
	default:
		parts = append(parts, fmt.Sprintf("%d free", free))
	}
	if n := len(a.snap.Parked()); n > 0 {
		parts = append(parts, fmt.Sprintf("%d parked", n))
	}
	if total, _ := a.goneCounts(); total > 0 {
		parts = append(parts, stWarn.Render(plural(total, "branch", "branches")+" deleted on origin")+stMuted.Render(", "+keys.Key(keymap.HomeSweep)+" sweeps"))
	}
	return stMuted.Render(strings.Join(parts, stMuted.Render(" · ")))
}

func (h *homeScreen) hints(a *App) []hint {
	hints := []hint{{keys.Key(keymap.HomeNew), "new"}}
	if selected, ok := h.selected(a); ok {
		switch selected.kind {
		case rowCheckedOut:
			hints = append(hints, hint{keys.Key(keymap.HomePark), "park"}, hint{keys.Key(keymap.HomeDetach), "detach"})
		case rowParked:
			hints = append(hints, hint{keys.Key(keymap.HomePark), "unpark"})
		case rowIdle:
			hints = append(hints, hint{keys.Key(keymap.HomePark), "park"})
		}
	}
	return append(hints,
		hint{keys.Key(keymap.HomeSweep), "sweep"},
		hint{keys.Key(keymap.HomeExec), "exec"},
		hint{keys.Key(keymap.HomeContexts), "contexts"},
		hint{keys.Key(keymap.HomeHelp), "help"},
	)
}

func (h *homeScreen) help() []helpSection {
	return []helpSection{
		{"Search", []hint{
			{"type / paste", "filter branches; paste a full name to find any branch"},
			{keys.Keys(keymap.HomeOpen), "open the selected branch, checking it out into a free worktree if needed"},
			{keys.Keys(keymap.HomeUp), "move up"},
			{keys.Keys(keymap.HomeDown), "move down"},
			{keys.Pair(keymap.HomePageUp, keymap.HomePageDown), "move a page"},
			{keys.Keys(keymap.HomeEscape), "clear the search, or quit"},
		}},
		{"Branch", []hint{
			{keys.Keys(keymap.HomePark), "park (free its worktree, keep it listed) / unpark"},
			{keys.Keys(keymap.HomeDetach), "detach: free its worktree, keep the branch"},
			{keys.Keys(keymap.HomeRemove), "remove the branch from the clone, freeing its worktree"},
			{keys.Keys(keymap.HomeCopy), "copy the branch name"},
		}},
		{"Go to", []hint{
			{keys.Keys(keymap.HomeNew), "new branch"},
			{keys.Keys(keymap.HomeSweep), "sweep: delete branches deleted on origin, free worktrees holding others' branches"},
			{keys.Keys(keymap.HomeExec), "exec: one command in every worktree"},
			{keys.Keys(keymap.HomeContexts), "contexts: switch repository, or set one up"},
			{keys.Keys(keymap.HomeConfig), "config: pool size and settings"},
			{keys.Keys(keymap.HomeLog), "log and sync issues"},
			{keys.Keys(keymap.HomeFetch), "fetch origin now"},
		}},
	}
}

// friendly rewrites pool errors into what to do about them.
func friendly(err error) error {
	switch {
	case errors.Is(err, pool.ErrNoFreeSlot):
		return fmt.Errorf("no free worktree — %s adds more in config, or %s sweeps merged and others' branches", keys.Key(keymap.HomeConfig), keys.Key(keymap.HomeSweep))
	case errors.Is(err, pool.ErrDirty):
		return fmt.Errorf("%w — commit, stash, or discard first", err)
	}
	return err
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}
