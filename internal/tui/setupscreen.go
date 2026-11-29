package tui

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// setupStart is what the set-up screen sets up.
type setupStart int

const (
	setupHere    setupStart = iota // the clone dv started in
	setupFromURL                   // a repository cloned from a URL typed in
	setupOnDisk                    // a clone at a path typed in
)

// setupScreen asks how to set a repository up as a context, and draws the
// directories as they will be while the person types: each change plans the
// set-up again in the background, and nothing changes on disk until enter
// on a plan that can run.
type setupScreen struct {
	start setupStart
	// place is, for setupHere, the clone's main worktree, and for
	// setupFromURL the directory the clone goes in.
	place  string
	source textinput.Model // the URL or the clone's path; unused for setupHere
	pool   textinput.Model

	templates      []config.Template
	templateErrors []error // your template files that cannot be read
	template       int     // index into templates
	worktrees      int
	field          pool.SetupField
	plan           *pool.SetupPlan
	planned        pool.SetupRequest // the request plan answers
	plansAsked     int               // numbers each change, so only the latest plan shows
	cancelPlanning context.CancelFunc
}

// setupWorktrees is how many worktrees set-up offers to start with.
const setupWorktrees = 3

// planDelay is how long set-up waits after a change before it plans, so
// typing a name does not plan once per letter.
const planDelay = 120 * time.Millisecond

func newSetupScreen(a *App, start setupStart, place string) *setupScreen {
	s := &setupScreen{start: start, place: place, worktrees: setupWorktrees, field: pool.FieldPoolName}
	s.source = newSetupInput()
	switch start {
	case setupFromURL:
		s.source.Placeholder = "the URL to clone"
		s.field = pool.FieldSource
	case setupOnDisk:
		s.source.Placeholder = "the path of the clone"
		s.field = pool.FieldSource
	}
	s.pool = newSetupInput()
	s.templates, s.templateErrors, _ = config.Templates()
	if len(s.templates) == 0 {
		nested, _ := config.LookupTemplate(config.DefaultTemplate)
		s.templates = []config.Template{nested}
	}
	s.template = max(0, slices.IndexFunc(s.templates, func(template config.Template) bool {
		return template.Name == a.cfg.String(config.KeyTemplate)
	}))
	s.suggestPoolName()
	s.focusField()
	return s
}

func newSetupInput() textinput.Model {
	input := textinput.New()
	input.Prompt = ""
	styles := textinput.DefaultStyles(true)
	styles.Focused.Placeholder = stMuted
	styles.Blurred.Placeholder = stMuted
	styles.Focused.Text = stBold
	input.SetStyles(styles)
	return input
}

// init plans the set-up as the screen opens.
func (s *setupScreen) init(a *App) tea.Cmd { return s.planNow(a) }

// fields are the inputs in screen order.
func (s *setupScreen) fields() []pool.SetupField {
	fields := []pool.SetupField{pool.FieldTemplate, pool.FieldPoolName, pool.FieldWorktrees}
	if s.start != setupHere {
		fields = append([]pool.SetupField{pool.FieldSource}, fields...)
	}
	return fields
}

func (s *setupScreen) chosenTemplate() config.Template { return s.templates[s.template] }

// request is what the inputs ask for.
func (s *setupScreen) request() pool.SetupRequest {
	request := pool.SetupRequest{Template: s.chosenTemplate().Name, PoolName: s.pool.Value(), Worktrees: s.worktrees}
	switch s.start {
	case setupHere:
		request.Source = pool.ExistingClone{Path: s.place}
	case setupFromURL:
		request.Source = pool.NewClone{URL: s.source.Value(), Into: s.place}
	case setupOnDisk:
		request.Source = pool.ExistingClone{Path: s.source.Value()}
	}
	return request
}

// current reports whether the plan shown answers the inputs as they are.
func (s *setupScreen) current() bool { return s.plan != nil && s.planned == s.request() }

type planDueMsg struct {
	screen *setupScreen
	asked  int
}

type plannedMsg struct {
	screen  *setupScreen
	asked   int
	request pool.SetupRequest
	plan    pool.SetupPlan
}

// changed plans again a beat after the inputs stop changing.
func (s *setupScreen) changed() tea.Cmd {
	s.plansAsked++
	asked := s.plansAsked
	return tea.Tick(planDelay, func(time.Time) tea.Msg { return planDueMsg{screen: s, asked: asked} })
}

// planNow plans the inputs as they are in the background, stopping any
// plan still working out older ones.
func (s *setupScreen) planNow(a *App) tea.Cmd {
	s.stopPlanning()
	ctx, cancel := context.WithCancel(a.ctx)
	s.cancelPlanning = cancel
	asked, request := s.plansAsked, s.request()
	return func() tea.Msg {
		defer cancel()
		return plannedMsg{screen: s, asked: asked, request: request, plan: pool.PlanSetup(ctx, request)}
	}
}

func (s *setupScreen) stopPlanning() {
	if s.cancelPlanning != nil {
		s.cancelPlanning()
	}
}

func (s *setupScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case planDueMsg:
		if msg.screen != s || msg.asked != s.plansAsked {
			return nil
		}
		return s.planNow(a)
	case plannedMsg:
		if msg.screen != s || msg.asked != s.plansAsked {
			return nil
		}
		s.plan, s.planned = &msg.plan, msg.request
		s.suggestPoolName()
		return nil
	case tea.PasteMsg:
		input := s.input()
		if input == nil {
			return nil
		}
		text, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
		msg.Content = strings.TrimSpace(text)
		var cmd tea.Cmd
		*input, cmd = input.Update(msg)
		return tea.Batch(cmd, s.changed())
	case tea.KeyPressMsg:
		return s.key(a, msg)
	}
	return nil
}

// input is the text input of the focused field, or nil on a choice.
func (s *setupScreen) input() *textinput.Model {
	switch {
	case s.field == pool.FieldSource:
		return &s.source
	case s.field == pool.FieldPoolName && s.chosenTemplate().UsesPool():
		return &s.pool
	}
	return nil
}

func (s *setupScreen) focusField() tea.Cmd {
	s.source.Blur()
	s.pool.Blur()
	if input := s.input(); input != nil {
		return input.Focus()
	}
	return nil
}

func (s *setupScreen) key(a *App, msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()
	fields := s.fields()
	at := slices.Index(fields, s.field)
	switch {
	case keys.Is(k, keymap.SetupCancel):
		s.stopPlanning()
		a.pop()
		return nil
	case keys.Is(k, keymap.SetupSubmit):
		return s.submit(a)
	case keys.Is(k, keymap.SetupNextField):
		s.field = fields[min(at+1, len(fields)-1)]
		return s.focusField()
	case keys.Is(k, keymap.SetupPrevField):
		s.field = fields[max(at-1, 0)]
		return s.focusField()
	}

	if input := s.input(); input != nil {
		before := input.Value()
		var cmd tea.Cmd
		*input, cmd = input.Update(msg)
		if input.Value() != before {
			return tea.Batch(cmd, s.changed())
		}
		return cmd
	}
	step := 0
	switch {
	case keys.Is(k, keymap.SetupNextChoice):
		step = 1
	case keys.Is(k, keymap.SetupPrevChoice):
		step = -1
	default:
		return nil
	}
	switch s.field {
	case pool.FieldTemplate:
		s.template = (s.template + step + len(s.templates)) % len(s.templates)
		s.suggestPoolName()
	case pool.FieldWorktrees:
		s.worktrees = min(max(s.worktrees+step, 0), pool.MaxSlots)
	default:
		return nil
	}
	return s.changed()
}

// submit carries out the plan the screen shows, once it answers the inputs
// as they are and can run, and goes back to the picker, which shows the
// set-up's progress.
func (s *setupScreen) submit(a *App) tea.Cmd {
	if !s.current() {
		a.notify(levelInfo, "dv is still working out where everything goes; press "+keys.Key(keymap.SetupSubmit)+" once it shows.")
		return nil
	}
	plan := *s.plan
	if !plan.Ready() {
		problem := plan.Problems[0]
		a.notify(problemLevel(problem), problem.Message)
		return nil
	}
	setup, err := plan.Start()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	picker := a.stack[0].(*pickerScreen)
	a.pop()
	return picker.runSetUp(a, plan, setup)
}

func problemLevel(problem pool.SetupProblem) level {
	if problem.Kind == pool.ProblemIncomplete {
		return levelInfo
	}
	return levelError
}

// setupLabelWidth is the width of the fields' labels.
const setupLabelWidth = 12

func (s *setupScreen) view(a *App, w, h int) string {
	inner := w - 4
	body := []string{spread(s.intro(a), stMuted.Render("nothing changes on disk until enter"), inner), ""}
	var problems []pool.SetupProblem
	if s.plan != nil {
		problems = s.plan.Problems
	}
	for _, field := range s.fields() {
		body = append(body, truncate(s.fieldRow(field, inner-setupLabelWidth-2), inner))
		for _, line := range s.fieldNotes(a, field, problems) {
			for _, wrapped := range wrapLong(line.text, inner-setupLabelWidth-2) {
				body = append(body, strings.Repeat(" ", setupLabelWidth+2)+line.style.Render(wrapped))
			}
		}
	}
	body = append(body, "")
	if s.plan == nil {
		body = append(body, stMuted.Render("Working out where everything goes…"))
		return panel("", body, w, h, true)
	}
	if tree := planTree(*s.plan, inner, a.home); len(tree) > 0 {
		body = append(body, tree...)
		body = append(body, "")
	}
	for _, line := range s.outcome(a, problems) {
		for _, wrapped := range wrapLong(line.text, inner) {
			body = append(body, line.style.Render(wrapped))
		}
	}
	return panel("", body, w, h, true)
}

// intro is the line above the fields.
func (s *setupScreen) intro(a *App) string {
	switch s.start {
	case setupHere:
		return "Set up " + tildify(s.place, a.home) + " as a context."
	case setupFromURL:
		return "Clone a repository into " + tildify(s.place, a.home) + " and set it up as a context."
	}
	return "Set up a clone that is already on disk as a context."
}

// fieldRow is a field's row, its value valueWidth cells at most.
func (s *setupScreen) fieldRow(field pool.SetupField, valueWidth int) string {
	focused := field == s.field
	marker := " "
	label := pad(map[pool.SetupField]string{
		pool.FieldSource:    s.sourceLabel(),
		pool.FieldTemplate:  "template",
		pool.FieldPoolName:  "pool name",
		pool.FieldWorktrees: "worktrees",
	}[field], setupLabelWidth)
	if focused {
		marker, label = selMarker(), rainbow(label)
	}
	return marker + " " + label + s.fieldValue(field, focused, valueWidth)
}

func (s *setupScreen) sourceLabel() string {
	if s.start == setupFromURL {
		return "url"
	}
	return "clone"
}

func (s *setupScreen) fieldValue(field pool.SetupField, focused bool, valueWidth int) string {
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
		return choice(template.Name) + stMuted.Render("   "+template.Description())
	case pool.FieldWorktrees:
		return choice(strconv.Itoa(s.worktrees)) + stMuted.Render("   to start with; config changes it later")
	}
	if template := s.chosenTemplate(); !template.UsesPool() {
		return stMuted.Render("the " + template.Name + " template needs none")
	}
	return inputView(s.pool, valueWidth)
}

// inputView draws a text input valueWidth cells wide, placeholder included.
func inputView(input textinput.Model, valueWidth int) string {
	input.SetWidth(max(valueWidth-1, 1))
	return input.View()
}

// wrapLong breaks text into lines of at most w cells, breaking a word
// longer than a line, such as a path, where it must.
func wrapLong(text string, w int) []string {
	if w <= 0 {
		return nil
	}
	return strings.Split(ansi.Wrap(text, w, ""), "\n")
}

// suggestPoolName fills the pool name's placeholder with a name that suits
// the template: one beside the clone is named after it.
func (s *setupScreen) suggestPoolName() {
	example := "services"
	if s.chosenTemplate().Name == config.TemplateBeside && s.plan != nil && s.plan.Repo != "" {
		example = s.plan.Repo + "-worktrees"
	}
	s.pool.Placeholder = "a name for the new pool directory, such as " + example
}

// styledLine is one line of copy and how it shows.
type styledLine struct {
	text  string
	style lipgloss.Style
}

// fieldNotes are the lines under a field: the plan's problems with it, and
// what the field alone has to say.
func (s *setupScreen) fieldNotes(a *App, field pool.SetupField, problems []pool.SetupProblem) []styledLine {
	var notes []styledLine
	for _, problem := range problems {
		if problem.Field == field {
			notes = append(notes, problemLine(problem, a.home))
		}
	}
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

// tildifyWithin shortens every path under home in text to start with ~.
func tildifyWithin(text, home string) string {
	if home == "" {
		return text
	}
	return strings.ReplaceAll(text, home+string(filepath.Separator), "~"+string(filepath.Separator))
}

// outcome is what the lines under the tree say: the problems with the plan
// as a whole, or, once it can run, where dv will open the context from and
// where the shell ends up.
func (s *setupScreen) outcome(a *App, problems []pool.SetupProblem) []styledLine {
	var lines []styledLine
	for _, problem := range problems {
		if problem.Field == pool.FieldNone {
			lines = append(lines, problemLine(problem, a.home))
		}
	}
	if len(problems) > 0 {
		return lines
	}
	plan := *s.plan
	opens := "dv will open " + plan.Name + " from anywhere under " + tildify(plan.Root, a.home) + "."
	if len(plan.OpensFrom) > 1 {
		opens = "dv will open " + plan.Name + " from " + tildify(plan.Main, a.home) + ", or from anywhere under " + tildify(plan.Root, a.home) + "."
	}
	lines = append(lines, styledLine{opens, stMuted})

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
	if staying := len(plan.Reconnected); staying > 0 {
		lines = append(lines, styledLine{plural(staying, "worktree elsewhere stays", "worktrees elsewhere stay") +
			" where they are, and git worktree repair reconnects them.", stMuted})
	}
	return lines
}

// planTree draws the plan's directories as a tree under its base, each with
// what set-up does to it, notes aligned in a column. Of more than four new
// worktrees it shows three. A plan whose clone or template is missing or
// wrong has no tree.
func planTree(plan pool.SetupPlan, w int, home string) []string {
	if len(plan.Directories) == 0 {
		return nil
	}
	type node struct {
		name     string
		note     string
		children []*node
	}
	const newShownOfMany = 3
	added := plan.NewWorktrees()
	collapsed := len(added) > newShownOfMany+1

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
		child := &node{name: name, note: treeNote(plan, directory, newSeen == 1, home)}
		parent.children = append(parent.children, child)
		byPath[directory.Path] = child
	}
	if pooled, ok := byPath[plan.Root]; ok && collapsed {
		last := filepath.Base(added[len(added)-1])
		pooled.children = append(pooled.children, &node{name: "…", note: stMuted.Render(plural(len(added)-newShownOfMany, "more", "more") + ", to " + last)})
	}
	top.children = append(top.children, &node{name: "…", note: stMuted.Render("everything else in " + tildify(plan.Base, home) + " stays as it is")})

	type row struct{ left, note string }
	var rows []row
	var walk func(parent *node, indent string)
	walk = func(parent *node, indent string) {
		for i, child := range parent.children {
			branch, below := "├─ ", "│  "
			if i == len(parent.children)-1 {
				branch, below = "└─ ", "   "
			}
			rows = append(rows, row{left: stMuted.Render(indent+branch) + child.name, note: child.note})
			walk(child, indent+below)
		}
	}
	walk(top, "")

	widest := 0
	for _, row := range rows {
		widest = max(widest, width(row.left))
	}
	column := min(widest+3, max(20, w/2))
	lines := []string{truncate(stBold.Render(tildify(plan.Base, home)+"/"), w)}
	for _, row := range rows {
		lines = append(lines, truncate(pad(row.left, column)+row.note, w))
	}
	return lines
}

// treeNote says what set-up does to one of the plan's directories. firstNew
// is true for the first new worktree, which names the ref the new
// worktrees are detached at.
func treeNote(plan pool.SetupPlan, directory pool.PlannedDirectory, firstNew bool, home string) string {
	isNew := func(rest string) string { return stAdd.Render("new") + stMuted.Render(rest) }
	switch directory.Role {
	case pool.RoleClone:
		switch source := plan.Source.(type) {
		case pool.NewClone:
			return isNew(" · the clone of " + source.URL)
		case pool.ExistingClone:
			if plan.Moved() {
				return stWarn.Render("the clone, moved from " + tildify(source.Path, home))
			}
		}
		return stMuted.Render("the clone, where it is now")
	case pool.RolePool:
		switch {
		case directory.Exists && plan.Recognized:
			return stMuted.Render("the pool directory, as it is")
		case directory.Exists:
			return stErr.Render("already exists")
		}
		return isNew(" · the pool directory")
	case pool.RoleWorktree:
		switch {
		case directory.Exists:
			return stMuted.Render("worktree, as it is")
		case firstNew && plan.BaseRef != "":
			return isNew(" worktree, detached at " + plan.BaseRef)
		}
		return isNew(" worktree")
	}
	if directory.Exists {
		return ""
	}
	return isNew("")
}

func (s *setupScreen) hints(a *App) []hint {
	return []hint{
		{keys.Pair(keymap.SetupPrevField, keymap.SetupNextField), "field"},
		{keys.Pair(keymap.SetupPrevChoice, keymap.SetupNextChoice), "change"},
		{keys.Key(keymap.SetupSubmit), "set up"},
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
