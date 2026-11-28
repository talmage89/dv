package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/talmage89/dv/internal/config"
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

// homeScreen is the branch list: a search over checked-out and parked
// branches, most recently active first, with a preview of the selected one.
// The search has focus when dv opens, and letters type into it while
// uppercase letters run commands, which is unambiguous because branch names
// are lowercase. Once focus moves to the list, lowercase letters run commands
// too. A paste arrives as one event, so a pasted name can never trigger a
// command.
type homeScreen struct {
	input  textinput.Model
	focus  homeFocus
	cursor int
	sel    string // selected branch, kept across refreshes
	offset int    // first visible list line
	// jumping is jump mode: the hint row lists the jump places, and one more
	// key goes to one.
	jumping bool
	// places are the jump places as config last listed them, for the help
	// sheet.
	places  []config.JumpPlace
	preview previewState

	// The list only changes with the snapshot or the query, but it is read
	// several times per frame and the gradient animates at ~12 fps.
	cacheSnap  *pool.Snapshot
	cacheQuery string
	cacheRows  []row
}

// homeFocus is where the home screen's keys go: into the search, or to the
// list.
type homeFocus int

const (
	focusSearch homeFocus = iota
	focusList
)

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
	return &homeScreen{input: in, preview: newPreviewState()}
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
	h.places = a.cfg.JumpPlaces()
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.PasteMsg:
		cmd = h.paste(msg)
	case tea.KeyPressMsg:
		cmd = h.key(a, msg)
	case previewDueMsg:
		cmd = h.previewDue(a, msg)
	case previewLoadedMsg:
		h.preview.loaded(msg)
	default:
		h.input, cmd = h.input.Update(msg)
	}
	return tea.Batch(cmd, h.followSelection(a))
}

// paste types a pasted branch name into the search, focusing it first. Only
// the first line counts, trimmed: copying a branch name from a web page often
// brings a trailing newline or spaces along.
func (h *homeScreen) paste(msg tea.PasteMsg) tea.Cmd {
	text, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
	msg.Content = strings.TrimSpace(text)
	h.jumping = false
	focus := h.focusSearch()
	var cmd tea.Cmd
	h.input, cmd = h.input.Update(msg)
	h.resetSelection()
	return tea.Batch(focus, cmd)
}

func (h *homeScreen) resetSelection() {
	h.sel = ""
	h.cursor = 0
	h.offset = 0
}

func (h *homeScreen) focusSearch() tea.Cmd {
	h.focus = focusSearch
	return h.input.Focus()
}

// focusList clears the search and gives the list the keys.
func (h *homeScreen) focusList() {
	h.focus = focusList
	h.input.SetValue("")
	h.input.Blur()
	h.resetSelection()
}

// listOnly are the home actions on keys that type into the search while it
// has focus, so they act only from the list.
var listOnly = []keymap.Action{keymap.HomeSearch, keymap.HomeQuit, keymap.HomeListUp, keymap.HomeListDown}

func (h *homeScreen) key(a *App, msg tea.KeyPressMsg) tea.Cmd {
	pressed := msg.String()
	if h.jumping {
		return h.jumpKey(a, pressed)
	}
	if h.focus == focusList {
		pressed = keys.ListFocus(pressed, keymap.ScopeHome)
	} else if isLowercaseLetter(pressed) {
		return h.typeKey(msg)
	}
	if action, ok := h.action(pressed); ok {
		return h.run(a, action)
	}
	if h.focus == focusSearch {
		return h.typeKey(msg)
	}
	if msg.Text != "" {
		a.notify(levelInfo, "press "+keys.Key(keymap.HomeSearch)+" to search")
	}
	return nil
}

// action is the home action pressed runs where focus is: the first bound to
// it, as the keymap settles a key bound to two, of those that act there.
func (h *homeScreen) action(pressed string) (keymap.Action, bool) {
	for _, action := range keys.Bound(pressed, keymap.ScopeHome) {
		if h.focus == focusSearch && slices.Contains(listOnly, action) {
			continue
		}
		return action, true
	}
	return "", false
}

func isLowercaseLetter(key string) bool {
	return len(key) == 1 && 'a' <= key[0] && key[0] <= 'z'
}

// typeKey types into the search.
func (h *homeScreen) typeKey(msg tea.KeyPressMsg) tea.Cmd {
	before := h.input.Value()
	var cmd tea.Cmd
	h.input, cmd = h.input.Update(msg)
	if h.input.Value() != before {
		h.resetSelection()
	}
	return cmd
}

func (h *homeScreen) run(a *App, action keymap.Action) tea.Cmd {
	switch action {
	case keymap.HomeOpen:
		return h.activate(a)
	case keymap.HomeEscape:
		if h.focus == focusSearch {
			h.focusList()
			return nil
		}
		return tea.Quit
	case keymap.HomeQuit:
		return tea.Quit
	case keymap.HomeUp, keymap.HomeListUp:
		h.move(a, -1)
	case keymap.HomeDown, keymap.HomeListDown:
		h.move(a, 1)
	case keymap.HomePageUp:
		h.move(a, -10)
	case keymap.HomePageDown:
		h.move(a, 10)
	case keymap.HomeSearch:
		return h.focusSearch()
	case keymap.HomeHelp:
		a.openHelp()
	case keymap.HomeNew:
		return a.push(newNewBranch(a, h.newBranchSeed(a)))
	case keymap.HomeJump:
		h.input.SetValue("")
		h.resetSelection()
		h.jumping = true
	case keymap.HomePark:
		return h.park(a)
	case keymap.HomeDetach:
		return h.release(a)
	case keymap.HomeRemove:
		return h.remove(a)
	case keymap.HomeCopy:
		return h.copy(a)
	case keymap.HomeSweep:
		return a.push(newSweep())
	case keymap.HomeExec:
		return a.push(newRun(a))
	case keymap.HomeContexts:
		return a.openPicker()
	case keymap.HomeConfig:
		return a.push(newConfigScreen())
	case keymap.HomeLog:
		return a.push(newLogScreen())
	case keymap.HomeFetch:
		return a.maybeFetch(true)
	case keymap.HomeMoved:
		a.notify(levelInfo, fmt.Sprintf("Main and fresh are jump places now: %s, then a place's key. Park is %s.",
			keys.Key(keymap.HomeJump), keys.Key(keymap.HomePark)))
	}
	return nil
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
	rows := h.rows(a)
	h.syncCursor(rows)
	lines := append([]string{h.searchLine(rows, inner), ""}, h.body(a, rows, w, ht-2)...)
	return gutter(lines, w, ht)
}

// gutter lays lines out in exactly w×h cells, inside a two-cell gutter on
// either side.
func gutter(lines []string, w, h int) string {
	out := make([]string, h)
	for i := range out {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		out[i] = "  " + pad(line, w-4) + "  "
	}
	return strings.Join(out, "\n")
}

// searchLine is the search, or while the list has focus how to get back to
// it, or in jump mode what to do next.
func (h *homeScreen) searchLine(rows []row, w int) string {
	switch {
	case h.jumping:
		return stMuted.Render("/ ") + stBold.Render("jump to") +
			stMuted.Render("  press a key from the row below, or "+keys.Key(keymap.HomeEscape))
	case h.focus == focusList:
		return stMuted.Render("/ press " + keys.Key(keymap.HomeSearch) + " to search")
	}
	matches := ""
	if h.query() != "" {
		count := 0
		for _, r := range rows {
			if r.kind != rowRemote {
				count++
			}
		}
		matches = stMuted.Render(plural(count, "match", "matches"))
	}
	h.input.SetWidth(max(w-2-width(matches)-2, 1))
	return spread(stBold.Render("/ ")+h.input.View(), matches, w)
}

// body is the list with the preview where its layout puts it, in h lines of
// a terminal w cells wide.
func (h *homeScreen) body(a *App, rows []row, w, ht int) []string {
	inner := w - 4
	layout := resolveLayout(a.cfg.String(config.KeyPreviewLayout), w)
	listW, listH := inner, ht
	previewH := 0
	switch layout {
	case layoutRight:
		listW = min(78, max(50, inner*46/100))
	case layoutBelow:
		previewH = min(12, max(5, ht*42/100))
		listH = ht - previewH - 1
		if listH < 4 {
			layout = layoutCompact
		}
	}
	if layout == layoutCompact {
		previewH = compactLines
		listH = max(ht-previewH-1, 0)
	}
	list := h.visibleList(a, rows, listW, listH)

	switch layout {
	case layoutRight:
		previewW := inner - listW - 3
		preview := h.previewLines(a, rows, previewW, ht, false)
		lines := make([]string, ht)
		for i := range lines {
			lines[i] = pad(at(list, i), listW) + stMuted.Render(" │ ") + pad(at(preview, i), previewW)
		}
		return lines
	case layoutBelow:
		list = append(list, rule(inner))
		return append(list, h.previewLines(a, rows, inner, previewH, w >= twoColumnsFrom)...)
	case layoutCompact:
		return append(append(list, ""), h.detail(a, rows, inner)...)
	}
	return list
}

// at is lines[i], or an empty line past the end.
func at(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}

// visibleList is the part of the list that fits in h lines, scrolled to the
// selected row, and padded to exactly h lines.
func (h *homeScreen) visibleList(a *App, rows []row, w, ht int) []string {
	lines, selLine := h.listLines(a, rows, w)
	if selLine >= 0 {
		if selLine < h.offset {
			h.offset = selLine
		}
		if selLine >= h.offset+ht {
			h.offset = selLine - ht + 1
		}
	}
	h.offset = max(min(h.offset, len(lines)-ht), 0)
	visible := make([]string, ht)
	for i := range visible {
		visible[i] = at(lines, h.offset+i)
	}
	return visible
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
		selected := !h.jumping && i == h.cursor
		if selected {
			sel = len(lines)
		}
		lines = append(lines, h.renderRow(a, r, selected, w))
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

// compactLines is how many lines the compact detail under the list takes.
const compactLines = 3

// detail describes the selected branch in quiet lines under the list, where
// there is no room for the preview: its last commit, its state, then its
// worktree's agent sessions. In jump mode it lists the places instead.
func (h *homeScreen) detail(a *App, rows []row, w int) []string {
	indent := nameIndent(a)
	textW := w - len(indent)
	if h.jumping {
		var lines []string
		for _, place := range a.cfg.JumpPlaces() {
			lines = append(lines, indent+truncate(stBold.Render(place.Key)+" "+place.Label+"  "+stMuted.Render(placeLanding(a, place)), textW))
		}
		return lines[:min(len(lines), compactLines)]
	}
	if h.cursor >= len(rows) {
		return nil
	}
	r := rows[h.cursor]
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
		facts = append(facts, stMuted.Render("parked"))
	case rowIdle:
		facts = append(facts, stMuted.Render("not checked out"))
	}
	if b.Worktree != "" {
		facts = append(facts, worktreeState(a, b.Worktree))
	}
	facts = append(facts, upstreamState(b))
	if b.HasBase {
		facts = append(facts, stMuted.Render(fmt.Sprintf("%d ahead, %d behind %s", b.BaseAhead, b.BaseBehind, shortRef(a.repo.Base))))
	}
	if t := clock(b.LastActive); t != "" {
		facts = append(facts, stMuted.Render("active "+t))
	}
	lines = append(lines, indent+truncate(strings.Join(facts, stMuted.Render(" · ")), textW))
	if sessions := a.sessions[b.Worktree]; b.Worktree != "" && len(sessions) > 0 {
		lines = append(lines, indent+truncate(sessionsLine(sessions), textW))
	}
	return lines
}

// worktreeState says whether the worktree at path has uncommitted changes,
// as its latest status reports.
func worktreeState(a *App, path string) string {
	st, ok := a.statuses[path]
	switch {
	case !ok:
		return stMuted.Render("checking…")
	case st.Err != "":
		return stWarn.Render("status failed: " + firstLine(st.Err))
	case st.Dirty:
		return stErr.Render(plural(st.Files, "uncommitted change", "uncommitted changes"))
	}
	return stMuted.Render("clean")
}

// upstreamState says how a branch stands with its upstream on origin.
func upstreamState(b *pool.Branch) string {
	switch {
	case b.Gone:
		return stWarn.Render("deleted on origin")
	case b.Upstream == "":
		return stMuted.Render("not pushed")
	case b.Ahead == 0 && b.Behind == 0:
		return stMuted.Render("pushed")
	}
	return stMuted.Render(fmt.Sprintf("%d to push, %d to pull", b.Ahead, b.Behind))
}

// shortRef drops the remote from a ref: origin/main → main.
func shortRef(ref string) string {
	if i := strings.LastIndexByte(ref, '/'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

// status is the message line's resting text: what about the context needs a
// look.
func (h *homeScreen) status(a *App) string { return a.attention() }

// title names jump mode in the header's breadcrumb.
func (h *homeScreen) title() string {
	if h.jumping {
		return "jump"
	}
	return ""
}

// The home hints' ranks: on a narrow row the highest drops first, and help
// never does. New shares search's rank, and quit shares park's.
const (
	rankNever    = -1
	rankSearch   = 1
	rankPark     = 2
	rankJump     = 3
	rankDetach   = 4
	rankSweep    = 5
	rankExec     = 6
	rankContexts = 7
)

// hints are ordered so related actions sit together, evenly spaced. Enter is
// not hinted, and config and the log are listed under help.
func (h *homeScreen) hints(a *App) []hint {
	if h.jumping {
		return fitHints(h.jumpHints(a), a.w-4)
	}
	listFocus := h.focus == focusList
	var ranked []rankedHint
	add := func(action keymap.Action, desc string, rank int) {
		ranked = append(ranked, rankedHint{hint{keys.Key(action), desc}, rank})
	}
	if listFocus {
		add(keymap.HomeSearch, "search", rankSearch)
	}
	if h.query() != "" {
		add(keymap.HomeNew, "new", rankSearch)
	}
	add(keymap.HomeJump, "jump", rankJump)
	if selected, ok := h.selected(a); ok {
		switch selected.kind {
		case rowCheckedOut:
			add(keymap.HomePark, "park", rankPark)
			add(keymap.HomeDetach, "detach", rankDetach)
		case rowParked:
			add(keymap.HomePark, "unpark", rankPark)
		case rowIdle:
			add(keymap.HomePark, "park", rankPark)
		}
	}
	add(keymap.HomeSweep, "sweep", rankSweep)
	add(keymap.HomeExec, "exec", rankExec)
	add(keymap.HomeContexts, "contexts", rankContexts)
	if listFocus {
		add(keymap.HomeEscape, "quit", rankPark)
	}
	add(keymap.HomeHelp, "help", rankNever)
	return fitHints(ranked, a.w-4)
}

func (h *homeScreen) help() []helpSection {
	return []helpSection{
		{"search", []hint{
			{"type, paste", "filter; a pasted full name finds any branch"},
			{keys.Key(keymap.HomeOpen), "open the selected branch"},
			{keys.Key(keymap.HomeUp) + " " + keys.Key(keymap.HomeDown), "move"},
			{keys.Key(keymap.HomeEscape), "clear the search and go to the list"},
		}},
		{"list", []hint{
			{keys.Key(keymap.HomeListDown) + " " + keys.Key(keymap.HomeListUp) + "  " + keys.Key(keymap.HomeUp) + " " + keys.Key(keymap.HomeDown), "move"},
			{keys.Key(keymap.HomeOpen), "open"},
			{keys.Key(keymap.HomeSearch), "search again"},
			{"lowercase", lowercaseHelp()},
			{keys.Key(keymap.HomeEscape) + "  " + keys.Key(keymap.HomeQuit), "quit (ctrl+c quits anywhere)"},
		}},
		{"go to", []hint{
			{keys.Key(keymap.HomeNew), "new branch, named from the search"},
			{keys.Key(keymap.HomeJump), "jump: then " + placesList(h.places) + ", in either case"},
		}},
		{"branch", []hint{
			{keys.Key(keymap.HomePark), "park / unpark"},
			{keys.Key(keymap.HomeDetach), "detach: free its worktree, keep the branch"},
			{keys.Key(keymap.HomeRemove), "remove the branch, freeing its worktree"},
			{keys.Key(keymap.HomeCopy), "copy its name"},
		}},
		{"pool", []hint{
			{keys.Key(keymap.HomeSweep), "sweep: branches deleted on origin, and worktrees holding others' branches"},
			{keys.Key(keymap.HomeExec), "exec: one command in every worktree"},
			{keys.Key(keymap.HomeFetch), "fetch origin"},
		}},
		{"app", []hint{
			{keys.Key(keymap.HomeContexts), "contexts: switch repository, or set one up"},
			{keys.Key(keymap.HomeConfig), "config: pool size, jumps, preview, palette"},
			{keys.Key(keymap.HomeLog), "log: messages and sync issues"},
			{keys.Key(keymap.HomeHelp), "this help"},
		}},
	}
}

// lowercaseHelp says what a lowercase letter does in the list, with park as
// the example when it sits on an uppercase letter.
func lowercaseHelp() string {
	const general = "runs its uppercase command"
	park := keys.Key(keymap.HomePark)
	if len(park) != 1 || park[0] < 'A' || park[0] > 'Z' {
		return general
	}
	return general + ", so " + strings.ToLower(park) + " parks"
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
