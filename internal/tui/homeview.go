package tui

import (
	"fmt"
	"strings"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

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

// sessionsWidth is the width of the home list's sessions column, 0 when it
// is hidden. It fits every activity word, so only a long multi-session
// summary moves the names.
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

func (h *homeScreen) view(a *App, w, height int) string {
	inner := w - 4
	rows := h.rows(a)
	h.syncCursor(rows)
	lines := append([]string{h.searchLine(rows, inner), ""}, h.body(a, rows, w, height-2)...)
	return gutter(lines, w, height)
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
		for _, listed := range rows {
			if listed.kind != rowRemote {
				count++
			}
		}
		matches = stMuted.Render(plural(count, "match", "matches"))
	}
	h.input.SetWidth(max(w-2-width(matches)-2, 1))
	return spread(stBold.Render("/ ")+h.input.View(), matches, w)
}

// How the list and the preview share the body.
const (
	// Beside the preview, the list takes this share of the inner width,
	// within these bounds, in columns.
	rightListPercent = 46
	rightListMin     = 50
	rightListMax     = 78
	// Below the list, the preview takes this share of the body's height,
	// within these bounds, in rows.
	belowPreviewPercent = 42
	belowPreviewMin     = 5
	belowPreviewMax     = 12
	// belowListMin is the fewest rows the list keeps above the preview; with
	// less, the detail lines replace the preview.
	belowListMin = 4
	// compactLines is how many detail lines the compact layout shows.
	compactLines = 3
)

// body is the list with the preview where its layout puts it, in height
// lines of a terminal w cells wide.
func (h *homeScreen) body(a *App, rows []row, w, height int) []string {
	inner := w - 4
	layout := resolveLayout(a.cfg.String(config.KeyPreviewLayout), w)
	listW, listH := inner, height
	previewH := 0
	switch layout {
	case layoutRight:
		listW = min(rightListMax, max(rightListMin, inner*rightListPercent/100))
	case layoutBelow:
		previewH = min(belowPreviewMax, max(belowPreviewMin, height*belowPreviewPercent/100))
		listH = height - previewH - 1
		if listH < belowListMin {
			layout = layoutCompact
		}
	}
	if layout == layoutCompact {
		previewH = compactLines
		listH = max(height-previewH-1, 0)
	}
	list := h.visibleList(a, rows, listW, listH)

	switch layout {
	case layoutRight:
		previewW := inner - listW - 3
		preview := h.previewLines(a, rows, previewW, height, false)
		lines := make([]string, height)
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

// visibleList is the part of the list that fits in height lines, scrolled
// to the selected row, and padded to exactly height lines.
func (h *homeScreen) visibleList(a *App, rows []row, w, height int) []string {
	lines, selectedLine := h.listLines(a, rows, w)
	if selectedLine >= 0 {
		if selectedLine < h.offset {
			h.offset = selectedLine
		}
		if selectedLine >= h.offset+height {
			h.offset = selectedLine - height + 1
		}
	}
	h.offset = max(min(h.offset, len(lines)-height), 0)
	visible := make([]string, height)
	for i := range visible {
		visible[i] = at(lines, h.offset+i)
	}
	return visible
}

// listLines renders rows with section headings, returning the line index of
// the selected row.
func (h *homeScreen) listLines(a *App, rows []row, w int) ([]string, int) {
	if len(rows) == 0 {
		empty := "No matches."
		if h.query() == "" {
			empty = "No branches checked out. Type or paste a branch name, or press " + keys.Key(keymap.HomeNew) + "."
		}
		var lines []string
		for _, line := range wrap(empty, w-nameCol(a)) {
			lines = append(lines, stMuted.Render(nameIndent(a)+line))
		}
		return lines, -1
	}
	var lines []string
	selectedLine := -1
	previous := rowKind(-1)
	for i, listed := range rows {
		startsSection := listed.kind != previous && listed.kind != rowCheckedOut && listed.kind != rowRemote
		if startsSection {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			heading := "parked"
			if listed.kind == rowIdle {
				heading = "other branches"
			}
			lines = append(lines, stMuted.Render(nameIndent(a)+heading))
		}
		if listed.kind == rowRemote && len(lines) > 0 {
			lines = append(lines, "")
		}
		previous = listed.kind
		selected := !h.jumping && h.displacedFrom == "" && i == h.cursor
		if selected {
			selectedLine = len(lines)
		}
		lines = append(lines, h.renderRow(a, listed, selected, w))
	}
	return lines, selectedLine
}

func (h *homeScreen) renderRow(a *App, listed row, selected bool, w int) string {
	bar := "  "
	if selected {
		bar = selMarker() + " "
	}
	styled := listed.name
	switch {
	case selected:
		styled = rainbow(listed.name)
	case listed.kind == rowIdle:
		styled = stMuted.Render(listed.name)
	}
	if listed.kind == rowRemote {
		lead := bar + strings.Repeat(" ", ageW+1) + stMuted.Render("+")
		lead += strings.Repeat(" ", nameCol(a)-width(lead))
		return lead + truncate(stMuted.Render("fetch ")+styled+stMuted.Render(" from origin"), w-width(lead))
	}
	branch := listed.branch
	dirty, sessionsCell := " ", ""
	verb, acting := a.rowVerb(listed.name)
	if branch.Worktree != "" {
		status := a.statuses[branch.Worktree]
		switch {
		case status.Err != "":
			dirty = stWarn.Render("?")
		case status.Dirty:
			dirty = stErr.Render("*")
		}
		foremost, others := sessionSummary(a.sessions[branch.Worktree])
		sessionsCell = activityStyle(foremost.Activity).Render(string(foremost.Activity)) + stMuted.Render(others)
	}
	if acting {
		dirty = a.spinner.View() // in the marker's place while git works on the row
	}
	age := stMuted.Render(fmt.Sprintf("%*s", ageW, ago(branch.LastActive)))
	lead := bar + age + " " + dirty + " "
	if columnWidth := sessionsWidth(a); columnWidth > 0 {
		lead += pad(sessionsCell, columnWidth) + " "
	}
	if branch.Gone {
		styled += stWarn.Render("  gone")
	}
	if acting {
		styled += stMuted.Render("  " + verb)
	}
	return lead + truncate(styled, w-width(lead))
}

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
	if h.displacedFrom != "" {
		return h.displacedNote(indent, textW)
	}
	if h.cursor >= len(rows) {
		return nil
	}
	selected := rows[h.cursor]
	if selected.kind == rowRemote {
		return []string{indent + truncate(stMuted.Render("fetches from origin and checks out into a free worktree"), textW)}
	}
	branch := selected.branch
	var lines []string
	if branch.Subject != "" {
		lines = append(lines, indent+truncate(branch.Subject+stMuted.Render("  "+ago(branch.CommitTime)), textW))
	}
	var facts []string
	switch selected.kind {
	case rowParked:
		facts = append(facts, stMuted.Render("parked"))
	case rowIdle:
		facts = append(facts, stMuted.Render("not checked out"))
	}
	if branch.Worktree != "" {
		facts = append(facts, worktreeState(a, branch.Worktree))
	}
	facts = append(facts, upstreamState(branch))
	if branch.HasBase {
		facts = append(facts, stMuted.Render(fmt.Sprintf("%d ahead, %d behind %s", branch.BaseAhead, branch.BaseBehind, shortRef(a.repo.Base))))
	}
	if active := clock(branch.LastActive); active != "" {
		facts = append(facts, stMuted.Render("active "+active))
	}
	lines = append(lines, indent+truncate(strings.Join(facts, stMuted.Render(" · ")), textW))
	if sessions := a.sessions[branch.Worktree]; branch.Worktree != "" && len(sessions) > 0 {
		lines = append(lines, indent+truncate(sessionsLine(sessions), textW))
	}
	return lines
}

// sessionsLine names each session in a worktree with what it is doing,
// grouped under the runtime running it.
func sessionsLine(sessions []pool.Session) string {
	var runtimes []string
	byRuntime := map[string][]string{}
	for _, session := range sessions {
		name := runtimeName(session)
		if _, seen := byRuntime[name]; !seen {
			runtimes = append(runtimes, name)
		}
		byRuntime[name] = append(byRuntime[name], sessionWords(session))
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

// worktreeState says whether the worktree at path has uncommitted changes,
// as its latest status reports.
func worktreeState(a *App, path string) string {
	status, ok := a.statuses[path]
	switch {
	case !ok:
		return stMuted.Render("checking…")
	case status.Err != "":
		return stWarn.Render("status failed: " + firstLine(status.Err))
	case status.Dirty:
		return stErr.Render(plural(status.Files, "uncommitted change", "uncommitted changes"))
	}
	return stMuted.Render("clean")
}

// upstreamState says how a branch stands with its upstream on origin.
func upstreamState(branch *pool.Branch) string {
	switch {
	case branch.Gone:
		return stWarn.Render("deleted on origin")
	case branch.Upstream == "":
		return stMuted.Render("not pushed")
	case branch.Ahead == 0 && branch.Behind == 0:
		return stMuted.Render("pushed")
	}
	return stMuted.Render(fmt.Sprintf("%d to push, %d to pull", branch.Ahead, branch.Behind))
}

// displacedNote stands in for the preview and the detail lines, w cells
// wide after indent, while an action has taken the selected branch's row
// away: no row is selected until the cursor moves, so none is described.
func (h *homeScreen) displacedNote(indent string, w int) []string {
	var lines []string
	for _, line := range wrap(h.displacedFrom+" is no longer listed. Move to choose a branch.", w) {
		lines = append(lines, indent+stMuted.Render(line))
	}
	return lines
}
