package tui

import (
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// setupLabelWidth is the width of the fields' labels, and fieldIndent where
// their values start, after the marker, a space and the label.
const (
	setupLabelWidth = 12
	fieldIndent     = setupLabelWidth + 2
)

func (s *setupScreen) view(a *App, w, h int) string {
	inner := w - 4
	valueWidth := inner - fieldIndent
	body := []string{s.introLine(a, inner), ""}
	for _, field := range s.fields() {
		body = append(body, truncate(s.fieldRow(a, field, valueWidth), inner))
		for _, line := range s.fieldNotes(a, field) {
			for _, wrapped := range wrap(line.text, valueWidth) {
				body = append(body, strings.Repeat(" ", fieldIndent)+line.style.Render(wrapped))
			}
		}
	}
	body = append(body, "")
	if s.plan == nil {
		body = append(body, stMuted.Render("Working out where everything goes…"))
		return panel("", body, w, h, true)
	}
	var below []string
	for _, line := range s.outcome(a) {
		for _, wrapped := range wrap(line.text, inner) {
			below = append(below, line.style.Render(wrapped))
		}
	}
	// On a short terminal the tree gives up rows of new worktrees, so the
	// lines under it still show. panel keeps its last row blank.
	treeRows := h - 1 - len(body) - len(below)
	if tree := planTree(*s.plan, inner, a.home, treeRows); len(tree) > 0 {
		body = append(body, tree...)
		body = append(body, "")
	}
	body = append(body, below...)
	return panel("", body, w, h, true)
}

// introLine is the line above the fields: what the screen sets up, with
// the promise that nothing changes before enter on the right, shortened or
// left out when both do not fit.
func (s *setupScreen) introLine(a *App, w int) string {
	const gap = 2
	intro := s.intro(a)
	submit := keys.Key(keymap.SetupSubmit)
	promise := "nothing changes on disk until " + submit
	if width(intro)+gap+width(promise) > w {
		promise = "nothing changes until " + submit
	}
	return spreadOrLeft(intro, stMuted.Render(promise), w)
}

// intro is the line above the fields.
func (s *setupScreen) intro(a *App) string {
	switch origin := s.origin.(type) {
	case setUpHere:
		return "Set up " + tildify(origin.clone, a.home) + " as a context."
	case cloneFromURL:
		return "Clone a repository into " + tildify(origin.into, a.home) + " and set it up as a context."
	}
	return "Set up a clone that is already on disk as a context."
}

// fieldRow is a field's row, its value valueWidth cells at most.
func (s *setupScreen) fieldRow(a *App, field pool.SetupField, valueWidth int) string {
	focused := field == s.field
	marker, label := " ", pad(s.fieldLabel(field), setupLabelWidth)
	if focused {
		marker, label = selMarker(), rainbow(label)
	}
	return marker + " " + label + s.fieldValue(a, field, focused, valueWidth)
}

func (s *setupScreen) fieldLabel(field pool.SetupField) string {
	switch field {
	case pool.FieldTemplate:
		return "template"
	case pool.FieldPoolName:
		return "pool name"
	case pool.FieldWorktrees:
		return "worktrees"
	}
	if _, cloning := s.origin.(cloneFromURL); cloning {
		return "url"
	}
	return "clone"
}

func (s *setupScreen) fieldValue(a *App, field pool.SetupField, focused bool, valueWidth int) string {
	choice := func(value string) string {
		if focused {
			return stMuted.Render("‹ ") + stBold.Render(value) + stMuted.Render(" ›")
		}
		return value
	}
	switch field {
	case pool.FieldSource:
		return inputView(s.source, valueWidth)
	case pool.FieldTemplate:
		template := s.chosenTemplate()
		return choice(template.Name) + stMuted.Render("   "+tildifyWithin(template.Description(), a.home))
	case pool.FieldWorktrees:
		return choice(strconv.Itoa(s.worktrees)) + stMuted.Render("   to start with; config changes it later")
	}
	if template := s.chosenTemplate(); !template.UsesPool() {
		return stMuted.Render("the " + template.Name + " template needs none")
	}
	input := s.pool
	if width(input.Placeholder) >= valueWidth {
		input.Placeholder = "such as " + s.poolExample
	}
	return inputView(input, valueWidth)
}

// inputView draws a text input valueWidth cells wide, placeholder included.
func inputView(input textinput.Model, valueWidth int) string {
	input.SetWidth(max(valueWidth-1, 1))
	return input.View()
}

// styledLine is one line of copy and how it shows.
type styledLine struct {
	text  string
	style lipgloss.Style
}

// fieldNotes are the lines under a field: what the template field has to
// say about the clone and the templates. The plan's problems show under
// the tree instead, so the tree stays put while a name is typed.
func (s *setupScreen) fieldNotes(a *App, field pool.SetupField) []styledLine {
	var notes []styledLine
	if field != pool.FieldTemplate {
		return notes
	}
	if s.plan != nil && s.plan.Recognized {
		notes = append(notes, styledLine{"dv found this clone's worktrees in " + tildify(s.plan.Root, a.home) +
			", laid out by an older dv, so it keeps that layout and moves nothing.", stMuted})
	}
	if field == s.field {
		for _, unreadable := range s.templateErrors {
			notes = append(notes, styledLine{"dv leaves out a template it cannot read: " + unreadable.Error(), stWarn})
		}
	}
	return notes
}

// problemLine is a plan's problem as the screen shows it, with paths under
// the home directory shortened as everywhere else on the screen.
func problemLine(problem pool.SetupProblem, home string) styledLine {
	message := tildifyWithin(problem.Message, home)
	if problem.Kind == pool.ProblemIncomplete {
		return styledLine{message, stMuted}
	}
	return styledLine{message, stErr}
}

// outcome is what the lines under the tree say: what stops the plan from
// running, or, once it can run, where dv will open the context from and
// where the shell ends up.
func (s *setupScreen) outcome(a *App) []styledLine {
	plan := *s.plan
	if len(plan.Problems) > 0 {
		lines := make([]styledLine, 0, len(plan.Problems))
		for _, problem := range plan.Problems {
			lines = append(lines, problemLine(problem, a.home))
		}
		return lines
	}
	lines := []styledLine{{"dv will open " + plan.Name + " " + opensFrom(plan.OpensFrom, a.home) + ".", stMuted}}

	_, cloning := plan.Source.(pool.NewClone)
	var shell string
	switch {
	case cloning:
		shell = "When the clone finishes, dv changes into " + tildify(plan.Main, a.home) + " as it closes."
	case !plan.Moved():
		shell = "The clone stays where it is. dv adds the pool and its worktrees."
	case plan.ChangeInto != "":
		shell = "The clone moves out from under your shell, so dv changes into " + tildify(plan.ChangeInto, a.home) + " as it closes."
	default:
		shell = "dv moves the clone, then runs git worktree repair so any worktrees it already has follow it."
	}
	lines = append(lines, styledLine{shell, stMuted})
	if moving := len(plan.Moves) - 1; moving > 0 {
		lines = append(lines, styledLine{plural(moving, "worktree inside the clone moves", "worktrees inside the clone move") + " along with it.", stMuted})
	}
	switch staying := len(plan.Reconnected); {
	case staying == 1:
		lines = append(lines, styledLine{"1 worktree elsewhere stays where it is, and git worktree repair reconnects it.", stMuted})
	case staying > 1:
		lines = append(lines, styledLine{strconv.Itoa(staying) + " worktrees elsewhere stay where they are, and git worktree repair reconnects them.", stMuted})
	}
	return lines
}

// planTree draws the plan's directories as a tree under its base, each with
// what set-up does to it, notes aligned in a column. Of more than four new
// worktrees it shows three, so the line standing for the rest stands for
// two at least; it shows fewer, down to one, when the tree and the blank
// line after it would take more than room lines. A plan whose clone or
// template is missing or wrong has no tree.
func planTree(plan pool.SetupPlan, w int, home string, room int) []string {
	if len(plan.Directories) == 0 {
		return nil
	}
	type node struct {
		name     string
		notes    []string // what the tree says of it, longest first
		children []*node
	}
	const (
		newRowsMost   = 4  // rows the new worktrees take at most, the line for the rest included
		noteGap       = 3  // between the widest directory and the notes
		noteColumnMin = 20 // where the notes may start at the latest, unless half the width is further
	)
	added := plan.NewWorktrees()
	// The tree's own rows: the base, the "…" for everything else, the blank
	// line after it, and each directory but the new worktrees.
	ownRows := 3 + len(plan.Directories) - len(added)
	newRows := min(newRowsMost, max(room-ownRows, 2))
	collapsed := len(added) > newRows
	newShownOfMany := newRows - 1

	top := &node{}
	byPath := map[string]*node{}
	newSeen := 0
	for _, directory := range plan.Directories {
		if directory.Role == pool.RoleWorktree && !directory.Exists {
			newSeen++
			if collapsed && newSeen > newShownOfMany {
				continue
			}
		}
		parent, ok := byPath[filepath.Dir(directory.Path)]
		if !ok {
			parent = top
		}
		name := filepath.Base(directory.Path) + "/"
		if name == config.PoolPlaceholder+"/" {
			name = stMuted.Render("‹pool name›/")
		} else if directory.Role == pool.RoleClone {
			name = stBold.Render(name)
		}
		child := &node{name: name, notes: treeNotes(plan, directory, newSeen == 1, home)}
		parent.children = append(parent.children, child)
		byPath[directory.Path] = child
	}
	if pooled, ok := byPath[plan.Root]; ok && collapsed {
		last := filepath.Base(added[len(added)-1])
		hidden := len(added) - newShownOfMany
		pooled.children = append(pooled.children, &node{name: "…", notes: []string{
			stMuted.Render(strconv.Itoa(hidden) + " more, to " + last),
			stMuted.Render(strconv.Itoa(hidden) + " more"),
		}})
	}
	top.children = append(top.children, &node{name: "…", notes: []string{
		stMuted.Render("everything else in " + tildify(plan.Base, home) + " stays as it is"),
		stMuted.Render("everything else stays as it is"),
		stMuted.Render("the rest stays"),
	}})

	type row struct {
		left  string
		notes []string
	}
	var rows []row
	var walk func(parent *node, indent string)
	walk = func(parent *node, indent string) {
		for i, child := range parent.children {
			branch, below := "├─ ", "│  "
			if i == len(parent.children)-1 {
				branch, below = "└─ ", "   "
			}
			rows = append(rows, row{left: stMuted.Render(indent+branch) + child.name, notes: child.notes})
			walk(child, indent+below)
		}
	}
	walk(top, "")

	widest := 0
	for _, row := range rows {
		widest = max(widest, width(row.left))
	}
	column := min(widest+noteGap, max(noteColumnMin, w/2))
	lines := []string{truncate(stBold.Render(tildify(plan.Base, home)+"/"), w)}
	for _, row := range rows {
		lines = append(lines, truncate(pad(row.left, column)+fitting(row.notes, w-column), w))
	}
	return lines
}

// fitting is the first of forms, longest first, that fits in w cells, or
// none: a note that keeps its meaning or says nothing, never one cut short.
func fitting(forms []string, w int) string {
	for _, form := range forms {
		if width(form) <= w {
			return form
		}
	}
	return ""
}

// treeNotes say what set-up does to one of the plan's directories, from
// the longest form to the shortest, each whole. firstNew is true for the
// first new worktree, which names the ref the new worktrees are detached
// at.
func treeNotes(plan pool.SetupPlan, directory pool.PlannedDirectory, firstNew bool, home string) []string {
	isNew := func(rest string) string { return stAdd.Render("new") + stMuted.Render(rest) }
	switch directory.Role {
	case pool.RoleClone:
		switch source := plan.Source.(type) {
		case pool.NewClone:
			return []string{isNew(" clone of " + source.URL), isNew(" clone")}
		case pool.ExistingClone:
			if plan.Moved() {
				from := tildify(source.Path, home)
				return []string{stWarn.Render("the clone, moved from " + from), stWarn.Render("moved from " + from), stWarn.Render("the clone, moved"), stWarn.Render("moved")}
			}
		}
		return []string{stMuted.Render("the clone, where it is now"), stMuted.Render("the clone")}
	case pool.RolePool:
		switch {
		case directory.Exists && plan.Recognized:
			return []string{stMuted.Render("the pool directory, as it is"), stMuted.Render("the pool, as it is"), stMuted.Render("as it is")}
		case directory.Exists:
			return []string{stErr.Render("already exists"), stErr.Render("exists")}
		}
		return []string{isNew(" · the pool directory"), isNew(" · the pool"), isNew("")}
	case pool.RoleWorktree:
		switch {
		case directory.Exists:
			return []string{stMuted.Render("worktree, as it is"), stMuted.Render("as it is")}
		case firstNew && plan.BaseRef != "":
			return []string{isNew(" worktree, detached at " + plan.BaseRef), isNew(", detached at " + plan.BaseRef), isNew(" worktree"), isNew("")}
		}
		return []string{isNew(" worktree"), isNew("")}
	}
	if directory.Exists {
		return nil
	}
	return []string{isNew("")}
}

func (s *setupScreen) hints(a *App) []hint {
	submit := "set up"
	if _, cloning := s.origin.(cloneFromURL); cloning {
		submit = "clone and set up"
	}
	return []hint{
		{keys.Pair(keymap.SetupPrevField, keymap.SetupNextField), "field"},
		{keys.Pair(keymap.SetupPrevChoice, keymap.SetupNextChoice), "change"},
		{keys.Key(keymap.SetupSubmit), submit},
		{keys.Key(keymap.SetupCancel), "back"},
	}
}

func (s *setupScreen) help() []helpSection {
	return []helpSection{{"Set up", []hint{
		{keys.Keys(keymap.SetupNextField), "next field"},
		{keys.Keys(keymap.SetupPrevField), "previous field"},
		{keys.Keys(keymap.SetupNextChoice) + " / " + keys.Keys(keymap.SetupPrevChoice), "change the template or the number of worktrees"},
		{keys.Keys(keymap.SetupSubmit), "set up, once the plan shows; nothing changes on disk before"},
		{keys.Keys(keymap.SetupCancel), "back to the contexts"},
	}}}
}

func (s *setupScreen) title() string { return "set up" }
