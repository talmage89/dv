package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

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
	kind   rowKind
	name   string       // full branch name
	branch *pool.Branch // nil for rowRemote
}

// homeScreen is the branch list: a search over checked-out and parked
// branches, most recently active first, with a preview of the selected one.
// The search has focus when dv opens, and letters type into it while
// uppercase letters run commands, which is unambiguous because branch names
// are lowercase. Once focus moves to the list, lowercase letters run commands
// too. A paste arrives as one event, so a pasted name can never trigger a
// command.
type homeScreen struct {
	input        textinput.Model
	focus        homeFocus
	cursor       int
	selectedName string // the selected branch, kept across refreshes
	// displacedFrom is the selected branch while it is gone from the list,
	// as when an action on it took its row away. The row that took its
	// place is not one the person chose, so actions on a branch refuse it
	// until the cursor moves. If the branch comes back, as when the action
	// failed, the selection goes back to it.
	displacedFrom string
	offset        int // first visible list line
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

// idleRowsMax caps the branches neither checked out nor parked that a search
// lists.
const idleRowsMax = 50

func (h *homeScreen) buildRows(a *App) []row {
	query := h.query()
	terms := strings.Fields(strings.ToLower(query))
	match := func(name string) bool {
		lower := strings.ToLower(name)
		for _, term := range terms {
			if !strings.Contains(lower, term) {
				return false
			}
		}
		return true
	}
	var rows []row
	for _, branch := range a.snap.CheckedOut() {
		if match(branch.Name) {
			rows = append(rows, row{kind: rowCheckedOut, name: branch.Name, branch: branch})
		}
	}
	for _, branch := range a.snap.Parked() {
		if match(branch.Name) {
			rows = append(rows, row{kind: rowParked, name: branch.Name, branch: branch})
		}
	}
	if query == "" {
		return rows
	}
	idleRows := 0
	for _, branch := range a.snap.Idle() {
		if idleRows < idleRowsMax && match(branch.Name) && branch.Name != a.snap.Main.Branch {
			rows = append(rows, row{kind: rowIdle, name: branch.Name, branch: branch})
			idleRows++
		}
	}
	// An exact match jumps to the top, so pasting a branch name and pressing
	// enter always opens that branch.
	exact := slices.IndexFunc(rows, func(listed row) bool { return listed.name == query })
	if exact > 0 {
		exactRow := rows[exact]
		copy(rows[1:exact+1], rows[:exact])
		rows[0] = exactRow
	}
	if exact < 0 && !strings.ContainsAny(query, " \t") && validRefName(query) && a.snap.Branches[query] == nil {
		rows = append(rows, row{kind: rowRemote, name: query})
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
// When that branch is gone, the selection falls on the row now at the
// cursor, which is displaced until the branch comes back or the cursor
// moves.
func (h *homeScreen) syncCursor(rows []row) {
	rowOf := func(name string) int {
		return slices.IndexFunc(rows, func(listed row) bool { return listed.name == name })
	}
	if h.displacedFrom != "" {
		if back := rowOf(h.displacedFrom); back >= 0 {
			h.cursor, h.selectedName, h.displacedFrom = back, h.displacedFrom, ""
			return
		}
	}
	if h.selectedName != "" {
		if listed := rowOf(h.selectedName); listed >= 0 {
			h.cursor = listed
			return
		}
		if h.displacedFrom == "" {
			h.displacedFrom = h.selectedName
		}
	}
	h.cursor = min(max(h.cursor, 0), max(len(rows)-1, 0))
	if h.cursor < len(rows) {
		h.selectedName = rows[h.cursor].name
	}
}

func (h *homeScreen) move(a *App, delta int) {
	rows := h.rows(a)
	if len(rows) == 0 {
		return
	}
	h.syncCursor(rows)
	h.cursor = min(max(h.cursor+delta, 0), len(rows)-1)
	h.selectedName = rows[h.cursor].name
	h.displacedFrom = ""
}

// chosen is the selected row for an action on a branch. A row displaced
// into the selection is not one the person chose, so a second press of a
// key whose action took the first branch's row away never acts on its
// neighbor: chosen refuses it, saying so, until the cursor moves.
func (h *homeScreen) chosen(a *App) (row, bool) {
	selected, ok := h.selected(a)
	if ok && h.displacedFrom != "" {
		a.notify(levelNote, h.displacedFrom+" is no longer listed; move to choose another branch")
		return row{}, false
	}
	return selected, ok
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
	h.selectedName = ""
	h.displacedFrom = ""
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
	typedFromList := h.focus == focusList && isLowercaseLetter(pressed)
	if h.focus == focusList {
		pressed = keys.ListFocus(pressed, keymap.ScopeHome)
	} else if isLowercaseLetter(pressed) {
		return h.typePressed(a, msg)
	}
	if action, ok := h.action(pressed); ok {
		cmd := h.run(a, action)
		typing := func(typed string) tea.Cmd { return h.typeIntoSearch(a, typed) }
		switch {
		case a.modal != nil:
			a.modal.takeTyping(msg.Text, typing)
		case typedFromList && a.top() != h:
			a.guardTyping(msg.Text, typing)
		}
		return cmd
	}
	if h.focus == focusSearch {
		return h.typePressed(a, msg)
	}
	if msg.Text != "" {
		a.notify(levelNote, "press "+keys.Key(keymap.HomeSearch)+" to search")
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

// typePressed types a key the person pressed into the search. A note on the
// message line, which says how keys work, goes once the search changes: the
// person has moved on.
func (h *homeScreen) typePressed(a *App, msg tea.KeyPressMsg) tea.Cmd {
	before := h.query()
	cmd := h.typeKey(msg)
	if h.query() != before && a.toast != nil && a.toast.level == levelNote {
		a.toast = nil
	}
	return cmd
}

// typeIntoSearch types text into the search, as if the search had focus
// before the first of it was typed.
func (h *homeScreen) typeIntoSearch(a *App, text string) tea.Cmd {
	h.jumping = false
	cmds := []tea.Cmd{h.focusSearch()}
	for _, typed := range text {
		cmds = append(cmds, h.typeKey(tea.KeyPressMsg{Code: typed, Text: string(typed)}))
	}
	return tea.Batch(append(cmds, h.followSelection(a))...)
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
		h.move(a, -pageStep)
	case keymap.HomePageDown:
		h.move(a, pageStep)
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
		return h.detach(a)
	case keymap.HomeRemove:
		return h.remove(a)
	case keymap.HomeCopy:
		return h.copy(a)
	case keymap.HomeSweep:
		return a.openSweep()
	case keymap.HomeExec:
		return a.push(newExec(a))
	case keymap.HomeContexts:
		return a.openPicker()
	case keymap.HomeConfig:
		return a.push(newConfigScreen(a))
	case keymap.HomeLog:
		return a.push(newLogScreen(a))
	case keymap.HomeFetch:
		return a.maybeFetch(true)
	case keymap.HomeMoved:
		a.notify(levelNote, fmt.Sprintf("Main and fresh are jump places now: %s, then a place's key. Park is %s.",
			keys.Key(keymap.HomeJump), keys.Key(keymap.HomePark)))
	}
	return nil
}

// newBranchSeed prefills the new-branch screen with the search text when it
// names a branch that does not exist yet.
func (h *homeScreen) newBranchSeed(a *App) string {
	query := h.query()
	if query != "" && a.snap.Branches[query] == nil && validRefName(query) {
		return query
	}
	return ""
}

func (h *homeScreen) activate(a *App) tea.Cmd {
	selected, ok := h.chosen(a)
	if !ok {
		return nil
	}
	if selected.kind == rowCheckedOut {
		return a.open(selected.branch.Worktree)
	}
	name := selected.name
	verb := "checking out"
	if selected.kind == rowRemote {
		verb = "fetching"
	}
	var nearness pool.Nearness
	if selected.branch != nil {
		nearness = a.nearnessTo(selected.branch.Commit)
	}
	checkout := step{row: name, verb: verb, work: checkoutWork(a.repo, name, "Checked out "+name, nearness)}
	if slot, ok := a.snap.NextFreeSlot(a.statuses, a.sessions, nearness); ok {
		checkout.edits = []pool.Edit{pool.CheckedOut(name, slot.Path)}
	}
	return a.runOp(action{label: verb + " " + name, steps: []step{checkout}})
}

// park parks the selected branch, freeing its worktree, or unparks it when
// it is parked. A branch that is not checked out is only marked.
func (h *homeScreen) park(a *App) tea.Cmd {
	selected, ok := h.chosen(a)
	if !ok || selected.kind == rowRemote {
		return nil
	}
	if selected.kind == rowParked {
		return unpark(a, selected.branch)
	}
	return free(a, parking, selected.branch)
}

// detach frees the selected branch's worktree, keeping the branch.
func (h *homeScreen) detach(a *App) tea.Cmd {
	selected, ok := h.chosen(a)
	if !ok || selected.kind != rowCheckedOut {
		return nil
	}
	return free(a, detaching, selected.branch)
}

// remove deletes the selected branch, freeing its worktree first.
func (h *homeScreen) remove(a *App) tea.Cmd {
	selected, ok := h.chosen(a)
	if !ok || selected.kind == rowRemote {
		return nil
	}
	return free(a, removing, selected.branch)
}

func (h *homeScreen) copy(a *App) tea.Cmd {
	selected, ok := h.chosen(a)
	if !ok {
		return nil
	}
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(selected.name)
		_ = cmd.Run()
	}
	a.notify(levelInfo, "Copied "+selected.name)
	return tea.SetClipboard(selected.name)
}

// status is the message line's resting text: what about the context needs a
// look before going on, which is the main worktree off its usual branch or
// holding changes, and a shell that dv cannot change the directory of.
func (h *homeScreen) status(a *App) string {
	var notes []string
	mainStatus := a.statuses[a.snap.Main.Path]
	switch {
	case a.snap.Main.Branch != shortRef(a.repo.Base):
		label := a.snap.Main.Branch
		if label == "" {
			label = "detached"
		}
		notes = append(notes, stMuted.Render("main worktree on ")+label)
	case mainStatus.Dirty:
		notes = append(notes, stMuted.Render("main worktree has changes"))
	}
	if !a.opts.CanCD {
		notes = append(notes, stWarn.Render("no shell integration"))
	}
	return strings.Join(notes, stMuted.Render("  ·  "))
}

// title names jump mode in the header's breadcrumb.
func (h *homeScreen) title() string {
	if h.jumping {
		return "jump"
	}
	return ""
}

// The home hints' ranks: on a narrow row the highest drops first, and help
// never does.
const (
	rankNever    = -1
	rankSearch   = 1
	rankNew      = rankSearch
	rankPark     = 2
	rankQuit     = rankPark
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
		add(keymap.HomeNew, "new", rankNew)
	}
	add(keymap.HomeJump, "jump", rankJump)
	if selected, ok := h.selected(a); ok && h.displacedFrom == "" {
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
		add(keymap.HomeEscape, "quit", rankQuit)
	}
	add(keymap.HomeHelp, "help", rankNever)
	return fitHints(ranked, a.w-4)
}

func (h *homeScreen) help() []helpSection {
	return []helpSection{
		{"search", []hint{
			{"type, paste", "filter; a pasted full name finds any branch"},
			{keys.Key(keymap.HomeOpen), "open the selected branch"},
			{searchMoveKeys(), "move"},
			{keys.Key(keymap.HomeEscape), "clear the search and go to the list"},
		}},
		{"list", []hint{
			{keys.Key(keymap.HomeListDown) + " " + keys.Key(keymap.HomeListUp) + "  " + keys.Key(keymap.HomeUp) + " " + keys.Key(keymap.HomeDown), "move"},
			{keys.Key(keymap.HomeOpen), "open"},
			{keys.Pair(keymap.HomePageUp, keymap.HomePageDown), "move a page"},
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
			{keys.Key(keymap.HomeRemove), "remove the branch; asks only if something would be lost"},
			{keys.Key(keymap.HomeCopy), "copy its name"},
		}},
		{"pool", []hint{
			{keys.Key(keymap.HomeSweep), "sweep: clean branches at once, then choose the rest"},
			{keys.Key(keymap.HomeExec), "exec: one command in every worktree"},
			{keys.Key(keymap.HomeFetch), "fetch origin"},
		}},
		{"app", []hint{
			{keys.Key(keymap.HomeContexts), "contexts: switch repository, or set one up"},
			{keys.Key(keymap.HomeConfig), "config: pool size, jumps, preview, palette"},
			{keys.Key(keymap.HomeLog), "action log; " + keys.Key(keymap.LogUndo) + " undoes an entry"},
			{keys.Key(keymap.HomeHelp), "this help"},
		}},
	}
}

// searchMoveKeys names the keys that move through the list while searching:
// the arrows, then the last key bound to moving down, tab by default, which
// is easy to miss among the arrows.
func searchMoveKeys() string {
	arrows := keys.Key(keymap.HomeUp) + " " + keys.Key(keymap.HomeDown)
	downKeys := strings.Fields(keys.Keys(keymap.HomeDown))
	if len(downKeys) < 2 {
		return arrows
	}
	return arrows + "  " + downKeys[len(downKeys)-1]
}

// lowercaseHelp says what a lowercase letter does in the list, with park as
// the example when it sits on an uppercase letter.
func lowercaseHelp() string {
	const general = "runs its uppercase command"
	park := keys.Key(keymap.HomePark)
	parkIsUppercaseLetter := len(park) == 1 && 'A' <= park[0] && park[0] <= 'Z'
	if !parkIsUppercaseLetter {
		return general
	}
	return general + ", so " + strings.ToLower(park) + " parks"
}
