package tui

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// setupOrigin is where the clone the set-up screen sets up comes from:
// setUpHere, cloneFromURL or setUpOnDisk.
type setupOrigin interface{ setupOrigin() }

// setUpHere is the clone dv started in, by its main worktree.
type setUpHere struct{ clone string }

// cloneFromURL is a repository cloned from a URL typed in, into the
// directory into.
type cloneFromURL struct{ into string }

// setUpOnDisk is a clone at a path typed in.
type setUpOnDisk struct{}

func (setUpHere) setupOrigin()    {}
func (cloneFromURL) setupOrigin() {}
func (setUpOnDisk) setupOrigin()  {}

// setupScreen asks how to set a repository up as a context, and draws the
// directories as they will be while the person types: each change plans the
// set-up again in the background, and nothing changes on disk until enter
// on a plan that can run. The picker under it carries the set-up out.
type setupScreen struct {
	picker *pickerScreen
	origin setupOrigin
	source textinput.Model // the URL or the clone's path, when the origin takes one
	pool   textinput.Model
	// poolEdited is set once the person changes the pool name, which until
	// then follows the repository's name as dv init and dv clone name a pool.
	poolEdited bool
	// poolExample is the name the pool name's placeholder suggests.
	poolExample string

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

// planDelay is how long set-up waits after a change before it plans, so
// typing a name does not plan once per letter.
const planDelay = 120 * time.Millisecond

func newSetupScreen(a *App, picker *pickerScreen, origin setupOrigin) *setupScreen {
	s := &setupScreen{picker: picker, origin: origin, worktrees: pool.DefaultWorktrees, field: pool.FieldPoolName}
	s.source = newSetupInput()
	switch origin.(type) {
	case cloneFromURL:
		s.source.Placeholder = "the URL to clone"
		s.field = pool.FieldSource
	case setUpOnDisk:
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
	if here, ok := origin.(setUpHere); ok {
		s.fillPoolName(filepath.Base(here.clone))
	}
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
	if _, here := s.origin.(setUpHere); !here {
		fields = append([]pool.SetupField{pool.FieldSource}, fields...)
	}
	return fields
}

func (s *setupScreen) chosenTemplate() config.Template { return s.templates[s.template] }

// request is what the inputs ask for.
func (s *setupScreen) request() pool.SetupRequest {
	request := pool.SetupRequest{Template: s.chosenTemplate().Name, PoolName: s.pool.Value(), Worktrees: s.worktrees}
	switch origin := s.origin.(type) {
	case setUpHere:
		request.Source = pool.ExistingClone{Path: origin.clone}
	case cloneFromURL:
		request.Source = pool.NewClone{URL: s.source.Value(), Into: origin.into}
	case setUpOnDisk:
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
		if s.fillPoolName(msg.plan.Repo) {
			return s.changed()
		}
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
		s.poolEdited = s.poolEdited || input == &s.pool
		return tea.Batch(cmd, s.changed())
	case tea.KeyPressMsg:
		return s.key(a, msg)
	}
	return nil
}

// suggestPoolName fills the pool name's placeholder with a name that suits
// the template: one beside the clone is named after it.
func (s *setupScreen) suggestPoolName() {
	example := "services"
	if s.chosenTemplate().Name == config.TemplateBeside && s.plan != nil && s.plan.Repo != "" {
		example = config.BesidePoolName(s.plan.Repo)
	}
	s.poolExample = example
	s.pool.Placeholder = "a name for the new pool directory, such as " + example
}

// fillPoolName names the pool after repo, as dv init and dv clone do without
// --pool, until the person changes the name, reporting whether it changed.
func (s *setupScreen) fillPoolName(repo string) bool {
	name := config.BesidePoolName(repo)
	if s.poolEdited || repo == "" || s.pool.Value() == name {
		return false
	}
	s.pool.SetValue(name)
	s.pool.CursorEnd()
	return true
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
			s.poolEdited = s.poolEdited || input == &s.pool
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
	a.pop()
	return s.picker.runSetUp(a, plan, setup)
}

func problemLevel(problem pool.SetupProblem) level {
	if problem.Kind == pool.ProblemIncomplete {
		return levelInfo
	}
	return levelError
}
