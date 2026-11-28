package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// configScreen edits dv's settings, stored in the settings directory: each
// one in the file its scope names. Its first row is the pool size, which
// opens the scale screen; the settings follow it.
type configScreen struct {
	cursor  int
	editing bool
	input   textinput.Model
	err     string
}

func newConfigScreen() *configScreen {
	in := textinput.New()
	in.Prompt = ""
	st := textinput.DefaultStyles(true)
	st.Focused.Text = stBold
	in.SetStyles(st)
	return &configScreen{input: in}
}

// firstSettingRow is the row of config.Specs[0]; the pool size row is above
// it.
const firstSettingRow = 1

// onPoolSize reports whether the cursor is on the pool size row.
func (s *configScreen) onPoolSize() bool { return s.cursor < firstSettingRow }

func (s *configScreen) spec() config.Spec { return config.Specs[s.cursor-firstSettingRow] }

func (s *configScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if s.editing {
			text, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
			msg.Content = text
			var cmd tea.Cmd
			s.input, cmd = s.input.Update(msg)
			return cmd
		}
	case tea.KeyPressMsg:
		if s.editing {
			switch k := msg.String(); {
			case keys.Is(k, keymap.TextCancel):
				s.editing = false
				s.err = ""
				return nil
			case keys.Is(k, keymap.TextSubmit):
				return s.save(a, s.input.Value())
			}
			var cmd tea.Cmd
			s.input, cmd = s.input.Update(msg)
			return cmd
		}
		k := msg.String()
		switch {
		case keys.Is(k, keymap.ListHelp):
			a.openHelp()
			return nil
		case keys.Is(k, keymap.ListBack):
			a.pop()
			return nil
		case keys.Is(k, keymap.ListUp):
			s.cursor = max(s.cursor-1, 0)
			s.err = ""
			return nil
		case keys.Is(k, keymap.ListDown):
			lastRow := firstSettingRow + len(config.Specs) - 1
			s.cursor = min(s.cursor+1, lastRow)
			s.err = ""
			return nil
		case s.onPoolSize():
			if keys.Is(k, keymap.ConfigEdit) {
				return a.push(newScale(a))
			}
			return nil
		}

		spec := s.spec()
		setting := a.cfg.Get(spec.Key)
		switch {
		case keys.Is(k, keymap.ConfigEdit), keys.Is(k, keymap.ListToggle):
			if setting.Source == config.SourceEnv {
				s.err = "Set by $" + setting.EnvVar + " in your environment; change it there."
				return nil
			}
			switch spec.Kind {
			case config.KindBool:
				return s.save(a, strconv.FormatBool(!a.cfg.Bool(spec.Key)))
			case config.KindChoice:
				return s.save(a, cycle(spec.Options, setting.Value, 1))
			case config.KindPlaces:
				s.err = "Set jump places with dv config " + string(spec.Key) + ", one place per line."
				return nil
			}
			if !keys.Is(k, keymap.ConfigEdit) {
				return nil
			}
			s.editing = true
			s.err = ""
			s.input.SetValue(setting.Value)
			s.input.CursorEnd()
			return s.input.Focus()
		case keys.Is(k, keymap.ConfigPrev), keys.Is(k, keymap.ConfigNext):
			if spec.Kind != config.KindChoice || setting.Source == config.SourceEnv {
				return nil
			}
			step := 1
			if keys.Is(k, keymap.ConfigPrev) {
				step = -1
			}
			return s.save(a, cycle(spec.Options, setting.Value, step))
		case keys.Is(k, keymap.ConfigReset):
			file, stored, err := s.storedIn(a, setting.Source)
			if err != nil {
				s.err = err.Error()
				return nil
			}
			if !stored {
				return nil
			}
			if err := config.Unset(a.ctx, file, spec.Key); err != nil {
				s.err = err.Error()
				return nil
			}
			return s.reload(a, "Reset "+spec.Label+" to its default")
		}
	}
	if s.editing {
		var cmd tea.Cmd
		s.input, cmd = s.input.Update(msg)
		return cmd
	}
	return nil
}

// save writes the row's setting to the file its shown value came from, so
// editing a context's override changes the override; a value no file holds
// goes to the file the setting's scope names.
func (s *configScreen) save(a *App, value string) tea.Cmd {
	spec := s.spec()
	file, stored, err := s.storedIn(a, a.cfg.Get(spec.Key).Source)
	if err == nil && !stored {
		file, err = a.repo.Context.FileFor(spec.Key)
	}
	if err != nil {
		s.err = err.Error()
		return nil
	}
	if err := config.Set(a.ctx, file, spec.Key, value); err != nil {
		s.err = err.Error()
		return nil
	}
	s.editing = false
	return s.reload(a, "Saved "+spec.Label)
}

// storedIn returns the settings file a value with this source was read
// from, and false for a value no file holds.
func (s *configScreen) storedIn(a *App, source config.Source) (config.File, bool, error) {
	switch source {
	case config.SourceContext:
		return a.repo.Context.File(), true, nil
	case config.SourceShared:
		file, err := config.SharedFile()
		return file, err == nil, err
	default:
		return config.File{}, false, nil
	}
}

// reload reopens the repo with the saved settings so they take effect
// immediately.
func (s *configScreen) reload(a *App, toast string) tea.Cmd {
	repo, err := pool.Open(a.ctx, a.repo.Context)
	if err != nil {
		s.err = "Saved, but the repo no longer opens: " + err.Error()
		return nil
	}
	snap, err := repo.Snapshot(a.ctx)
	if err != nil {
		s.err = err.Error()
		return nil
	}
	a.cfg, a.repo = repo.Config, repo
	a.replaceSnapshot(snap)
	a.notify(levelInfo, toast)
	return tea.Batch(a.loadSessions(), a.refreshStatuses(nil), a.startAnimation())
}

func (s *configScreen) view(a *App, w, h int) string {
	inner := w - 4
	const labelW = 20
	body := []string{s.poolSizeRow(a, labelW, inner)}
	for i, spec := range config.Specs {
		v := a.cfg.Get(spec.Key)
		selected := firstSettingRow+i == s.cursor
		bar := "  "
		label := pad(strings.ToLower(spec.Label), labelW)
		if selected {
			bar = selMarker() + " "
			label = rainbow(label)
		}
		if selected && s.editing {
			body = append(body, bar+label+s.input.View())
			continue
		}
		src := stMuted.Render(v.SourceLabel())
		if v.Source == config.SourceEnv {
			src = stWarn.Render(v.SourceLabel())
		}
		body = append(body, bar+label+spread(s.value(a, spec, v), src, inner-labelW-2))
	}
	body = append(body, "")
	indent := strings.Repeat(" ", labelW+2)
	help := "How many worktrees the pool keeps. " + keys.Key(keymap.ConfigEdit) + " shows the worktrees a new size adds or removes before anything changes."
	if !s.onPoolSize() {
		spec := s.spec()
		help = spec.Help
		if spec.EnvVar != "" {
			help += " $" + spec.EnvVar + " overrides it."
		}
	}
	for _, l := range wrap(help, inner-labelW-2) {
		body = append(body, indent+stMuted.Render(l))
	}
	if s.err != "" {
		body = append(body, "")
		for _, l := range wrap(s.err, inner-labelW-2) {
			body = append(body, indent+stErr.Render(l))
		}
	}
	body = append(body, "")
	integration := "shell integration installed"
	if !a.opts.CanCD {
		integration = stWarn.Render("shell integration not installed") + stMuted.Render(", run dv install")
	}
	if shared, err := config.SharedFile(); err == nil {
		body = append(body, indent+stMuted.Render("settings live in "+tildify(shared.Path, a.home)+" and "+tildify(a.repo.Context.File().Path, a.home)))
	}
	body = append(body, indent+stMuted.Render("env suffix: "+tildify(a.repo.Context.EnvSuffixPath(), a.home)))
	body = append(body, indent+stMuted.Render(integration+" · dv "+a.opts.Version))
	return panel("", body, w, h, true)
}

// poolSizeRow is the first row: how many worktrees the pool keeps.
func (s *configScreen) poolSizeRow(a *App, labelW, inner int) string {
	bar, label := "  ", pad("worktrees", labelW)
	if s.onPoolSize() {
		bar, label = selMarker()+" ", rainbow(label)
	}
	free, _ := a.freeCount()
	value := strconv.Itoa(len(a.snap.Slots)) + stMuted.Render(fmt.Sprintf("   %d checked out · %d free", len(a.snap.CheckedOut()), free))
	return bar + label + truncate(value, inner-labelW-2)
}

// value renders a setting's current value for its row.
func (s *configScreen) value(a *App, spec config.Spec, v config.Value) string {
	switch {
	case spec.Kind == config.KindBool:
		if a.cfg.Bool(spec.Key) {
			return "on"
		}
		return stMuted.Render("off")
	case spec.Kind == config.KindPlaces:
		var places []string
		for _, place := range a.cfg.JumpPlaces() {
			places = append(places, place.Key+" "+place.Label)
		}
		return strings.Join(places, " · ")
	case spec.Kind == config.KindChoice:
		var parts []string
		for _, o := range spec.Options {
			if o == v.Value {
				parts = append(parts, o)
			} else {
				parts = append(parts, stMuted.Render(o))
			}
		}
		return strings.Join(parts, "   ")
	case v.Value == "":
		return stMuted.Render("none")
	case spec.Kind == config.KindPath:
		return tildify(v.Value, a.home)
	}
	return v.Value
}

func (s *configScreen) hints(a *App) []hint {
	if s.editing {
		return []hint{{keys.Key(keymap.TextSubmit), "save"}, {keys.Key(keymap.TextCancel), "cancel"}}
	}
	move := hint{keys.Pair(keymap.ListUp, keymap.ListDown), "move"}
	reset := hint{keys.Key(keymap.ConfigReset), "reset"}
	back := hint{keys.Key(keymap.ListBack), "back"}
	if s.onPoolSize() {
		return []hint{move, {keys.Key(keymap.ConfigEdit), "change"}, back}
	}
	switch s.spec().Kind {
	case config.KindBool:
		return []hint{move, {keys.Key(keymap.ListToggle), "toggle"}, reset, back}
	case config.KindChoice:
		return []hint{move, {keys.Pair(keymap.ConfigPrev, keymap.ConfigNext), "choose"}, reset, back}
	case config.KindPlaces:
		return []hint{move, reset, back}
	}
	return []hint{move, {keys.Key(keymap.ConfigEdit), "edit"}, reset, back}
}

func (s *configScreen) help() []helpSection {
	return []helpSection{{"Config", []hint{
		{keys.Keys(keymap.ListUp), "move up"},
		{keys.Keys(keymap.ListDown), "move down"},
		{keys.Keys(keymap.ConfigEdit), "edit (toggles on/off settings; on worktrees, changes the pool size)"},
		{keys.Keys(keymap.ListToggle), "toggle an on/off setting"},
		{keys.Keys(keymap.ConfigPrev) + " / " + keys.Keys(keymap.ConfigNext), "choose an option"},
		{keys.Keys(keymap.ConfigReset), "reset (removes it from the file it came from)"},
		{keys.Keys(keymap.TextSubmit) + " / " + keys.Keys(keymap.TextCancel), "save / cancel an edit"},
		{keys.Keys(keymap.ListBack), "back"},
	}}}
}

func (s *configScreen) title() string { return "config" }

// cycle returns the option step places after current, wrapping around.
func cycle(options []string, current string, step int) string {
	i := slices.Index(options, current)
	return options[((i+step)%len(options)+len(options))%len(options)]
}
