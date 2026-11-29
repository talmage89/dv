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

// configScreen edits dv's settings, one section per settings file: this
// context's, then those for all contexts, each row saying where its value
// comes from. Its first row is the pool size, which previews the worktrees
// a new size adds or removes before enter applies it.
type configScreen struct {
	cursor int
	offset int // the first body line shown
	// editing is true while the selected row's value is typed into input.
	editing bool
	input   textinput.Model
	// adjusting is true once the pool size row's target moved away from the
	// pool's size; target is that size.
	adjusting bool
	target    int
	templates []string // the template names the template row offers
	envSuffix string   // the env suffix as last read
}

func newConfigScreen(a *App) *configScreen {
	input := textinput.New()
	input.Prompt = ""
	styles := textinput.DefaultStyles(true)
	styles.Focused.Text = stBold
	styles.Focused.Placeholder = stMuted
	input.SetStyles(styles)
	s := &configScreen{input: input}
	templates, _, _ := config.Templates()
	for _, template := range templates {
		s.templates = append(s.templates, template.Name)
	}
	s.envSuffix, _, _ = a.repo.Context.EnvSuffix()
	return s
}

// init reads again, in the background, the statuses the pool size preview
// decides which worktrees are free by.
func (s *configScreen) init(a *App) tea.Cmd {
	var stale []string
	for _, slot := range a.snap.Slots {
		if slot.Detached() && !slot.Missing && !a.fresh[slot.Path] {
			stale = append(stale, slot.Path)
		}
	}
	return a.refreshStatuses(stale)
}

// configRowKind is what a config row shows and edits.
type configRowKind int

const (
	rowPoolSize       configRowKind = iota // the number of pooled worktrees
	rowSetting                             // one setting's value
	rowJumpPlace                           // one of the jump places
	rowAddJumpPlace                        // a new jump place
	rowPreviewSection                      // one preview section, on or off
	rowEnvSuffix                           // the env suffix file
)

type configRow struct {
	kind  configRowKind
	scope config.Scope // the section the row is in
	group string
	label string
	// key is the setting the row edits: its own with rowSetting, KeyJump
	// with the jump place rows, and KeyPreviewSections with
	// rowPreviewSection.
	key     config.Key
	place   int    // with rowJumpPlace, its index among the places
	section string // with rowPreviewSection
}

// jumpPlaceForm is what a jump place's line holds.
const jumpPlaceForm = "a key, a label, and main, base or a ref"

// settingLabels are the config screen's short names for the settings it
// shows in a row of their own.
var settingLabels = map[config.Key]string{
	config.KeyMain:          "main clone",
	config.KeyRoot:          "root",
	config.KeyPrefix:        "prefix",
	config.KeyBase:          "base",
	config.KeySyncEnv:       "syncEnv",
	config.KeyEnvSource:     "env source",
	config.KeySyncClaude:    "syncClaude",
	config.KeyUser:          "user",
	config.KeyEmails:        "emails",
	config.KeyPreviewLayout: "layout",
	config.KeyPalette:       "palette",
	config.KeyTemplate:      "template",
	config.KeyRunJobs:       "parallelism",
}

// rows are the screen's rows in order, grouped as the settings belong
// together.
func (s *configScreen) rows(a *App) []configRow {
	setting := func(scope config.Scope, group string, key config.Key) configRow {
		return configRow{kind: rowSetting, scope: scope, group: group, label: settingLabels[key], key: key}
	}
	own, shared := config.ScopeContext, config.ScopeShared
	rows := []configRow{
		{kind: rowPoolSize, scope: own, group: "pool", label: "worktrees"},
		setting(own, "pool", config.KeyMain),
		setting(own, "pool", config.KeyRoot),
		setting(own, "pool", config.KeyPrefix),
		setting(own, "branches", config.KeyBase),
	}
	for i, place := range a.cfg.JumpPlaces() {
		rows = append(rows, configRow{kind: rowJumpPlace, scope: own, group: "jump", label: place.Key + "  " + place.Label, key: config.KeyJump, place: i})
	}
	rows = append(rows,
		configRow{kind: rowAddJumpPlace, scope: own, group: "jump", label: "add", key: config.KeyJump},
		setting(own, "sync", config.KeySyncEnv),
		setting(own, "sync", config.KeyEnvSource),
		configRow{kind: rowEnvSuffix, scope: own, group: "sync", label: "env suffix"},
		setting(own, "sync", config.KeySyncClaude),
		setting(shared, "you", config.KeyUser),
		setting(shared, "you", config.KeyEmails),
		setting(shared, "preview", config.KeyPreviewLayout),
	)
	for _, section := range config.PreviewSections {
		rows = append(rows, configRow{kind: rowPreviewSection, scope: shared, group: "preview", label: section, key: config.KeyPreviewSections, section: section})
	}
	return append(rows,
		setting(shared, "look", config.KeyPalette),
		setting(shared, "new contexts", config.KeyTemplate),
		setting(shared, "exec", config.KeyRunJobs),
	)
}

func (s *configScreen) selected(a *App) configRow {
	rows := s.rows(a)
	s.cursor = min(max(s.cursor, 0), len(rows)-1)
	return rows[s.cursor]
}

// spec is the spec of the setting a row edits.
func (row configRow) spec() config.Spec {
	spec, _ := config.SpecFor(row.key)
	return spec
}

// editsCommand reports whether the row is the command section's, whose
// enter edits the preview command.
func (row configRow) editsCommand() bool {
	return row.kind == rowPreviewSection && row.section == "command"
}

// cycles reports whether a setting's row steps through options, or turns on
// and off, rather than taking a typed value.
func (row configRow) cycles() bool {
	kind := row.spec().Kind
	return kind == config.KindBool || kind == config.KindChoice || row.key == config.KeyTemplate
}

func (s *configScreen) update(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case envSuffixEditedMsg:
		return s.envSuffixEdited(a, msg)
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
			return s.editKey(a, msg)
		}
		return s.key(a, msg.String())
	}
	if s.editing {
		var cmd tea.Cmd
		s.input, cmd = s.input.Update(msg)
		return cmd
	}
	return nil
}

func (s *configScreen) editKey(a *App, msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); {
	case keys.Is(k, keymap.TextCancel):
		s.editing = false
		return nil
	case keys.Is(k, keymap.TextSubmit):
		s.editing = false
		return s.submitEdit(a, s.selected(a), s.input.Value())
	}
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(msg)
	return cmd
}

func (s *configScreen) key(a *App, k string) tea.Cmd {
	rows := s.rows(a)
	switch {
	case keys.Is(k, keymap.ListHelp):
		a.openHelp()
		return nil
	case keys.Is(k, keymap.ListBack):
		a.pop()
		return nil
	case keys.Is(k, keymap.ListUp):
		s.moveTo(a, s.cursor-1)
		return nil
	case keys.Is(k, keymap.ListDown):
		s.moveTo(a, min(s.cursor+1, len(rows)-1))
		return nil
	}

	row := s.selected(a)
	switch {
	case keys.Is(k, keymap.ConfigPrev):
		return s.change(a, row, -1)
	case keys.Is(k, keymap.ConfigNext):
		return s.change(a, row, 1)
	case keys.Is(k, keymap.ListToggle):
		turnsOnAndOff := row.kind == rowPreviewSection || row.kind == rowSetting && row.spec().Kind == config.KindBool
		if turnsOnAndOff {
			return s.change(a, row, 1)
		}
	case keys.Is(k, keymap.ConfigEdit):
		return s.edit(a, row)
	case keys.Is(k, keymap.ConfigReset):
		return s.reset(a, row)
	}
	return nil
}

// moveTo moves the cursor to a row, leaving the pool size as it is when
// the cursor leaves that row.
func (s *configScreen) moveTo(a *App, row int) {
	s.cursor = max(row, 0)
	if s.selected(a).kind != rowPoolSize {
		s.adjusting = false
	}
}

// change steps a row's value: the pool size's target, an option, or on
// and off.
func (s *configScreen) change(a *App, row configRow, step int) tea.Cmd {
	switch row.kind {
	case rowPoolSize:
		s.adjustPoolSize(a, step)
		return nil
	case rowPreviewSection:
		return s.toggleSection(a, row)
	case rowSetting:
		return s.changeSetting(a, row, step)
	}
	return nil
}

// changeSetting steps a setting's value to the next option or turns it on
// or off, unless its environment variable sets it.
func (s *configScreen) changeSetting(a *App, row configRow, step int) tea.Cmd {
	if s.setByEnvironment(a, row.key) {
		return nil
	}
	spec, value := row.spec(), a.cfg.String(row.key)
	switch {
	case spec.Kind == config.KindBool:
		return s.save(a, row.key, strconv.FormatBool(!a.cfg.Bool(row.key)))
	case spec.Kind == config.KindChoice:
		return s.save(a, row.key, cycle(spec.Options, value, step))
	case row.key == config.KeyTemplate && len(s.templates) > 0:
		return s.save(a, row.key, cycle(s.templates, value, step))
	}
	return nil
}

// cycle returns the option step places after current, wrapping around.
func cycle(options []string, current string, step int) string {
	i := slices.Index(options, current)
	return options[((i+step)%len(options)+len(options))%len(options)]
}

// edit is enter on a row: it applies the pool size, toggles on and off,
// opens the env suffix in the editor, or types a new value in place.
func (s *configScreen) edit(a *App, row configRow) tea.Cmd {
	switch row.kind {
	case rowPoolSize:
		return s.applyPoolSize(a)
	case rowEnvSuffix:
		return s.editEnvSuffix(a)
	case rowJumpPlace:
		return s.startEditing(a.cfg.JumpPlaces()[row.place].String(), "")
	case rowAddJumpPlace:
		return s.startEditing("", jumpPlaceForm)
	case rowPreviewSection:
		if !row.editsCommand() {
			return s.toggleSection(a, row)
		}
		if s.setByEnvironment(a, config.KeyPreviewCommand) {
			return nil
		}
		return s.startEditing(a.cfg.String(config.KeyPreviewCommand), "")
	}

	if row.key == config.KeyMain {
		a.notify(levelInfo, "The main clone is where the clone is on disk, so it cannot change here.")
		return nil
	}
	if s.setByEnvironment(a, row.key) {
		return nil
	}
	if row.cycles() {
		return s.changeSetting(a, row, 1)
	}
	value := a.cfg.String(row.key)
	if row.spec().Kind == config.KindPath {
		// Shown as the row shows it; dv expands ~ when it saves a path.
		value = tildify(value, a.home)
	}
	return s.startEditing(value, "")
}

func (s *configScreen) startEditing(value, placeholder string) tea.Cmd {
	s.editing = true
	s.input.Placeholder = placeholder
	s.input.SetValue(value)
	s.input.CursorEnd()
	return s.input.Focus()
}

// submitEdit saves what was typed into a row.
func (s *configScreen) submitEdit(a *App, row configRow, typed string) tea.Cmd {
	switch row.kind {
	case rowJumpPlace:
		places := placeLines(a.cfg.JumpPlaces())
		places[row.place] = typed
		return s.saveJumpPlaces(a, places, "Saved the jump place")
	case rowAddJumpPlace:
		return s.saveJumpPlaces(a, append(placeLines(a.cfg.JumpPlaces()), typed), "Added the jump place")
	case rowPreviewSection:
		return s.save(a, config.KeyPreviewCommand, typed)
	}
	return s.save(a, row.key, typed)
}

// --- the env suffix ----------------------------------------------------------

// envSuffixEditedMsg is the editor closing on a draft of the env suffix.
type envSuffixEditedMsg struct {
	draft  config.EnvSuffixDraft
	editor string
	err    error
}

// editEnvSuffix suspends the interface and opens a draft of the env suffix
// in the editor; the interface comes back when the editor closes. It waits
// for a running sync to end first, so the sync after the edit never runs
// alongside another.
func (s *configScreen) editEnvSuffix(a *App) tea.Cmd {
	if a.syncing {
		a.notify(levelWarn, "A sync is running. Edit the env suffix once it ends.")
		return nil
	}
	suffixEdit, err := a.repo.Context.BeginEnvSuffixEdit()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	draft, err := suffixEdit.Draft()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	edit, editor := draft.Editor(a.ctx)
	return tea.ExecProcess(edit, func(err error) tea.Msg { return envSuffixEditedMsg{draft: draft, editor: editor, err: err} })
}

// envSuffixEdited saves the draft once the editor closed, and when that
// changed the env suffix and syncEnv is on, syncs every worktree's .env,
// rewriting only those that hold what dv wrote with the suffix before. No
// other sync runs meanwhile: the editor opens only while none does, and the
// interface waits for the editor.
func (s *configScreen) envSuffixEdited(a *App, msg envSuffixEditedMsg) tea.Cmd {
	path := tildify(a.repo.Context.EnvSuffixPath(), a.home)
	after, changed, err := msg.draft.Finish()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	s.envSuffix = after
	savedLevel, saved := levelInfo, "Saved the env suffix"
	switch {
	case msg.err != nil && !changed:
		a.notify(levelError, fmt.Sprintf("%s did not finish (%v), so dv synced nothing; the env suffix is %s", msg.editor, msg.err, path))
		return nil
	case msg.err != nil:
		savedLevel, saved = levelWarn, fmt.Sprintf("%s did not finish (%v), but it saved the env suffix", msg.editor, msg.err)
	case !changed:
		a.notify(levelInfo, "The env suffix is unchanged.")
		return nil
	}
	if !a.cfg.Bool(config.KeySyncEnv) {
		a.notify(savedLevel, saved+". syncEnv is off, so no .env changed.")
		return nil
	}
	a.notify(savedLevel, saved+"; syncing every worktree's .env with what it saved")
	a.syncing = true
	repo, paths, before := a.repo, a.syncTargets(), msg.draft.Before
	return func() tea.Msg {
		return syncDoneMsg{report: repo.SyncEnvAfterSuffixEdit(paths, before), suffixEdited: true}
	}
}

// envSuffixSynced says how syncing the .env files after an env suffix edit
// went: the .env files dv rewrote, and each it left because it holds
// something dv did not write.
func envSuffixSynced(report pool.SyncReport) (level, string) {
	said := "Saved the env suffix and rewrote " + plural(len(report.Changes), ".env file", ".env files")
	if len(report.Issues) == 0 {
		return levelInfo, said + "."
	}
	var issues []string
	for _, issue := range report.Issues {
		issues = append(issues, issue.String())
	}
	return levelWarn, said + "; " + strings.Join(issues, "; ")
}
