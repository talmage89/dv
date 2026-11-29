package tui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/keymap"
)

// The config screen's columns, in cells: labels are configLabelWidth wide
// at least, followed by configLabelGap, and a value keeps configSourceGap
// before its source at least.
const (
	configLabelWidth = 14
	configLabelGap   = 2
	configSourceGap  = 3
)

func (s *configScreen) view(a *App, w, h int) string {
	inner := w - 4
	rows := s.rows(a)
	labelWidth := configLabelWidth
	for _, row := range rows {
		labelWidth = max(labelWidth, width(row.label)+configLabelGap)
	}

	var body []string
	selectedLine := 0
	for i, row := range rows {
		newSection := i == 0 || row.scope != rows[i-1].scope
		newGroup := i == 0 || row.group != rows[i-1].group
		if newSection {
			if i > 0 {
				body = append(body, "")
			}
			body = append(body, truncate(s.sectionHeading(a, row.scope), inner))
		}
		if newGroup {
			if !newSection {
				body = append(body, "")
			}
			body = append(body, "  "+stMuted.Render(row.group))
		}
		selected := i == s.cursor
		marker, label := " ", pad(row.label, labelWidth)
		if selected {
			marker, label = selMarker(), rainbow(label)
			selectedLine = len(body)
		}
		lead := "  " + marker + " " + label
		body = append(body, lead+s.valueAndSource(a, row, selected, inner-width(lead)))
	}

	visible := h - 1
	if selectedLine < s.offset {
		s.offset = selectedLine
	}
	if selectedLine >= s.offset+visible {
		s.offset = selectedLine - visible + 1
	}
	s.offset = min(s.offset, max(len(body)-visible, 0))
	return panel("", body[s.offset:], w, h, true)
}

// sectionHeading names a section's settings file.
func (s *configScreen) sectionHeading(a *App, scope config.Scope) string {
	if scope == config.ScopeContext {
		return stBold.Render(a.repo.Name()) + stMuted.Render("   "+tildify(a.repo.Context.File().Path, a.home))
	}
	shared := "~/.config/dv/config"
	if file, err := config.SharedFile(); err == nil {
		shared = tildify(file.Path, a.home)
	}
	return stBold.Render("all contexts") + stMuted.Render("   "+shared+"; a context can override any of these")
}

// valueAndSource is a row after its label: its value, and on the right
// where the value comes from, in short when the long form does not fit.
func (s *configScreen) valueAndSource(a *App, row configRow, selected bool, w int) string {
	if selected && s.editing {
		input := s.input
		input.SetWidth(max(w-1, 1))
		return input.View()
	}
	value := s.value(a, row, selected)
	source, short := s.source(a, row)
	if width(value)+configSourceGap+width(source) > w {
		source = short
	}
	if source == "" {
		return truncate(value, w)
	}
	return spread(value, stMuted.Render(source), w)
}

// value is a row's value as the row shows it.
func (s *configScreen) value(a *App, row configRow, selected bool) string {
	switch row.kind {
	case rowPoolSize:
		size := strconv.Itoa(s.poolSizeTarget(a))
		if selected {
			size = stMuted.Render("‹ ") + stBold.Render(size) + stMuted.Render(" ›")
		}
		return size + "    " + s.poolSizeNote(a)
	case rowJumpPlace:
		return placeTarget(a.cfg.JumpPlaces()[row.place].Target)
	case rowAddJumpPlace:
		return stMuted.Render(jumpPlaceForm)
	case rowEnvSuffix:
		value := s.envSuffixValue()
		if selected {
			value += stMuted.Render("    " + keys.Key(keymap.ConfigEdit) + " opens $EDITOR")
		}
		return value
	case rowPreviewSection:
		on := slices.Contains(a.cfg.List(config.KeyPreviewSections), row.section)
		value := onOff(on, true, selected)
		if row.editsCommand() {
			value += stMuted.Render("    " + a.cfg.String(config.KeyPreviewCommand))
		}
		return value
	}

	spec, current := row.spec(), a.cfg.Get(row.key)
	switch {
	case spec.Kind == config.KindBool:
		defaultOn, _ := strconv.ParseBool(spec.Default(a.cfg))
		return onOff(a.cfg.Bool(row.key), defaultOn, selected)
	case spec.Kind == config.KindChoice:
		return choices(spec.Options, current.Value, selected)
	case row.key == config.KeyTemplate:
		return choices(s.templates, current.Value, selected)
	case current.Value == "":
		return stMuted.Render("none")
	case spec.Kind == config.KindPath:
		return tildify(current.Value, a.home)
	}
	return current.Value
}

// envSuffixValue is the env suffix as its row shows it: how many lines,
// and the first.
func (s *configScreen) envSuffixValue() string {
	text := strings.TrimRight(s.envSuffix, "\n")
	if text == "" {
		return stMuted.Render("empty")
	}
	lines := strings.Split(text, "\n")
	return plural(len(lines), "line", "lines") + " · " + lines[0]
}

// placeTarget says where a jump place lands.
func placeTarget(target config.JumpTarget) string {
	switch target {
	case config.JumpToMain:
		return "main worktree"
	case config.JumpToBase:
		return "free worktree at the base ref"
	}
	return "free worktree at " + string(target)
}

// onOff shows an on/off value: plainly, or, on the selected row, both
// words, the default first and the value bold.
func onOff(on, defaultOn, selected bool) string {
	value := "off"
	if on {
		value = "on"
	}
	options := []string{"off", "on"}
	if defaultOn {
		options = []string{"on", "off"}
	}
	if selected {
		return choices(options, value, true)
	}
	if !on {
		return stMuted.Render(value)
	}
	return value
}

// choices shows a value with options: plainly, or, on the selected row,
// every option with the value bold.
func choices(options []string, value string, selected bool) string {
	if !selected {
		return value
	}
	shown := make([]string, len(options))
	for i, option := range options {
		if option == value {
			shown[i] = stBold.Render(option)
		} else {
			shown[i] = stMuted.Render(option)
		}
	}
	return strings.Join(shown, "  ")
}

// source says where a row's value comes from, and whether this context
// overrides the value for all contexts, in full and in short.
func (s *configScreen) source(a *App, row configRow) (full, short string) {
	key := row.key
	switch row.kind {
	case rowPoolSize, rowEnvSuffix, rowAddJumpPlace:
		return "", ""
	case rowPreviewSection:
		if row.editsCommand() && a.cfg.Get(config.KeyPreviewCommand).Source != config.SourceDefault {
			key = config.KeyPreviewCommand
		}
	}
	value := a.cfg.Get(key)
	short = value.SourceLabel()
	if value.Source == config.SourceContext && a.cfg.Overridden(key) {
		return short + ", over all contexts' " + strings.ReplaceAll(a.cfg.Shared(key).Value, "\n", " · "), short
	}
	return short, short
}

// status explains the selected row on the message line.
func (s *configScreen) status(a *App) string {
	row := s.selected(a)
	var help string
	switch row.kind {
	case rowPoolSize:
		help = "How many worktrees the pool keeps. " + keys.Pair(keymap.ConfigPrev, keymap.ConfigNext) + " changes it, and " +
			keys.Key(keymap.ConfigEdit) + " adds or removes the difference; only free worktrees are removed."
	case rowEnvSuffix:
		help = "Lines dv appends to every worktree's .env, with {name} replaced by the worktree's directory name."
	case rowPreviewSection:
		help = row.spec().Help
		if row.editsCommand() {
			command, _ := config.SpecFor(config.KeyPreviewCommand)
			help = command.Help
		}
	default:
		spec := row.spec()
		help = spec.Help
		if spec.EnvVar != "" {
			help += " $" + spec.EnvVar + " overrides it."
		}
	}
	return stMuted.Render(help)
}

func (s *configScreen) hints(a *App) []hint {
	if s.editing {
		return []hint{{keys.Key(keymap.TextSubmit), "save"}, {keys.Key(keymap.TextCancel), "cancel"}}
	}
	move := hint{keys.Pair(keymap.ListUp, keymap.ListDown), "move"}
	change := hint{keys.Pair(keymap.ConfigPrev, keymap.ConfigNext), "change"}
	reset := hint{keys.Key(keymap.ConfigReset), "reset"}
	back := hint{keys.Key(keymap.ListBack), "back"}
	row := s.selected(a)
	switch row.kind {
	case rowPoolSize:
		return []hint{move, change, {keys.Key(keymap.ConfigEdit), "apply"}, back}
	case rowEnvSuffix:
		return []hint{move, {keys.Key(keymap.ConfigEdit), "edit"}, back}
	case rowJumpPlace:
		return []hint{move, {keys.Key(keymap.ConfigEdit), "edit"}, {keys.Key(keymap.ConfigReset), "remove"}, back}
	case rowAddJumpPlace:
		return []hint{move, {keys.Key(keymap.ConfigEdit), "add"}, back}
	case rowPreviewSection:
		if row.editsCommand() {
			return []hint{move, change, {keys.Key(keymap.ConfigEdit), "edit command"}, reset, back}
		}
		return []hint{move, change, reset, back}
	}
	switch {
	case row.key == config.KeyMain:
		return []hint{move, back}
	case row.cycles():
		return []hint{move, change, reset, back}
	}
	return []hint{move, {keys.Key(keymap.ConfigEdit), "edit"}, reset, back}
}

func (s *configScreen) help() []helpSection {
	return []helpSection{{"Config", []hint{
		{keys.Keys(keymap.ListUp), "move up"},
		{keys.Keys(keymap.ListDown), "move down"},
		{keys.Keys(keymap.ConfigPrev) + " / " + keys.Keys(keymap.ConfigNext), "change: the pool size, an option, on or off"},
		{keys.Keys(keymap.ListToggle), "turn a setting on or off"},
		{keys.Keys(keymap.ConfigEdit), "edit; on worktrees, add or remove the difference; on the env suffix, open $EDITOR"},
		{keys.Keys(keymap.ConfigReset), "reset (removes it from the file it came from); on a jump place, remove it"},
		{keys.Keys(keymap.TextSubmit) + " / " + keys.Keys(keymap.TextCancel), "save / cancel an edit"},
		{keys.Keys(keymap.ListBack), "back"},
	}}}
}

func (s *configScreen) title() string { return "config" }
