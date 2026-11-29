package tui

import (
	"context"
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
	// key is the setting the row edits: with rowSetting, and
	// KeyPreviewSections with rowPreviewSection.
	key     config.Key
	place   int    // with rowJumpPlace, its index among the places
	section string // with rowPreviewSection
}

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
	config.KeyRunJobs:       "exec parallelism",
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
		if row.kind == rowPreviewSection || row.kind == rowSetting && row.spec().Kind == config.KindBool {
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
	default:
		return nil
	}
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
		return s.startEditing("", "a key, a label, and main, base or a ref")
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
	switch row.spec().Kind {
	case config.KindBool, config.KindChoice:
		return s.change(a, row, 1)
	}
	if row.key == config.KeyTemplate {
		return s.change(a, row, 1)
	}
	return s.startEditing(a.cfg.String(row.key), "")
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

func placeLines(places []config.JumpPlace) []string {
	lines := make([]string, len(places))
	for i, place := range places {
		lines[i] = place.String()
	}
	return lines
}

// saveJumpPlaces writes the jump places, one per line, to the context's
// file. With none left, jump offers its default places again.
func (s *configScreen) saveJumpPlaces(a *App, lines []string, toast string) tea.Cmd {
	lines = slices.DeleteFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" })
	file := a.repo.Context.File()
	if len(lines) == 0 {
		return s.write(a, toast+"; jump offers its default places again", func(ctx context.Context) error {
			return config.Unset(ctx, file, config.KeyJump)
		})
	}
	value := strings.Join(lines, "\n")
	return s.write(a, toast, func(ctx context.Context) error { return config.Set(ctx, file, config.KeyJump, value) })
}

// toggleSection turns a preview section on or off. The preview keeps one
// at least.
func (s *configScreen) toggleSection(a *App, row configRow) tea.Cmd {
	if s.setByEnvironment(a, config.KeyPreviewSections) {
		return nil
	}
	sections := a.cfg.List(config.KeyPreviewSections)
	if slices.Contains(sections, row.section) {
		sections = slices.DeleteFunc(sections, func(section string) bool { return section == row.section })
	} else {
		sections = append(sections, row.section)
	}
	if len(sections) == 0 {
		a.notify(levelWarn, "The preview keeps one section at least; set its layout to off to hide it.")
		return nil
	}
	return s.save(a, config.KeyPreviewSections, strings.Join(sections, ","))
}

// reset removes a row's value from the file it came from, so the value for
// all contexts or the default applies again; on a jump place, it removes
// that place.
func (s *configScreen) reset(a *App, row configRow) tea.Cmd {
	key := row.key
	switch row.kind {
	case rowJumpPlace:
		places := placeLines(a.cfg.JumpPlaces())
		return s.saveJumpPlaces(a, slices.Delete(places, row.place, row.place+1), "Removed the jump place")
	case rowPreviewSection:
		if row.editsCommand() {
			key = config.KeyPreviewCommand
		}
	case rowSetting:
		if key == config.KeyMain {
			return nil
		}
	default:
		return nil
	}
	file, stored, err := s.storedIn(a, a.cfg.Get(key).Source)
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	if !stored {
		return nil
	}
	spec, _ := config.SpecFor(key)
	return s.write(a, "Reset "+spec.Label, func(ctx context.Context) error { return config.Unset(ctx, file, key) })
}

// setByEnvironment says so when key's value comes from an environment
// variable, which no file can change.
func (s *configScreen) setByEnvironment(a *App, key config.Key) bool {
	value := a.cfg.Get(key)
	if value.Source != config.SourceEnv {
		return false
	}
	a.notify(levelWarn, "Set by $"+value.EnvVar+" in your environment; change it there.")
	return true
}

// save writes key to the file its shown value came from, so editing a
// context's override changes the override; a value no file holds goes to
// the file the setting's scope names.
func (s *configScreen) save(a *App, key config.Key, value string) tea.Cmd {
	file, stored, err := s.storedIn(a, a.cfg.Get(key).Source)
	if err == nil && !stored {
		file, err = a.repo.Context.FileFor(key)
	}
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	spec, _ := config.SpecFor(key)
	return s.write(a, "Saved "+spec.Label, func(ctx context.Context) error { return config.Set(ctx, file, key, value) })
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

// configSavedMsg is a settings change written, with the context opened
// again so it takes effect.
type configSavedMsg struct {
	repo  *pool.Repo
	snap  *pool.Snapshot
	toast string
	err   error
}

// write changes a settings file in the background, then opens the context
// again so the change takes effect at once.
func (s *configScreen) write(a *App, toast string, change func(ctx context.Context) error) tea.Cmd {
	ctx, dvContext := a.ctx, a.repo.Context
	return func() tea.Msg {
		if err := change(ctx); err != nil {
			return configSavedMsg{err: err}
		}
		repo, err := pool.Open(ctx, dvContext)
		if err != nil {
			return configSavedMsg{err: fmt.Errorf("saved, but the context no longer opens: %w", err)}
		}
		snap, err := repo.Snapshot(ctx)
		return configSavedMsg{repo: repo, snap: snap, toast: toast, err: err}
	}
}

// takeSettings applies a settings change written in the background,
// whichever screen is open by then.
func (a *App) takeSettings(msg configSavedMsg) tea.Cmd {
	if msg.err != nil {
		a.notify(levelError, msg.err.Error())
		return nil
	}
	a.cfg, a.repo = msg.repo.Config, msg.repo
	a.replaceSnapshot(msg.snap)
	a.notify(levelInfo, msg.toast)
	return tea.Batch(a.loadSessions(), a.refreshStatuses(nil), a.startAnimation())
}

// --- the pool size ---------------------------------------------------------

// poolSizeTarget is the size the pool size row shows: what the person moved
// it to, else the pool's size.
func (s *configScreen) poolSizeTarget(a *App) int {
	if s.adjusting {
		return s.target
	}
	return len(a.snap.Slots)
}

// poolSizePlan is what applying the target would do, deciding which
// worktrees are free from statuses read since dv opened.
func (s *configScreen) poolSizePlan(a *App, target int) pool.ScalePlan {
	statuses := map[string]pool.Status{}
	for path, status := range a.statuses {
		if a.fresh[path] {
			statuses[path] = status
		}
	}
	return a.repo.PlanScale(a.snap, target, statuses, a.sessions)
}

// adjustPoolSize moves the target by step, no lower than the free
// worktrees allow and no higher than the most dv keeps.
func (s *configScreen) adjustPoolSize(a *App, step int) {
	lowest := len(a.snap.Slots) - s.poolSizePlan(a, 0).Removable
	s.target = min(max(s.poolSizeTarget(a)+step, lowest), pool.MaxSlots)
	s.adjusting = true
}

// poolSizeVerb starts the label of the action that resizes the pool.
const poolSizeVerb = "scaling"

// resizing reports the label of a pool resize still at work.
func (s *configScreen) resizing(a *App) (string, bool) {
	for _, running := range a.actions {
		if !running.ended && strings.HasPrefix(running.label, poolSizeVerb+" ") {
			return running.label, true
		}
	}
	return "", false
}

// applyPoolSize adds or removes the worktrees between the pool's size and
// the target, through the action runner: each shows at once, and git adds
// or removes it in the background.
func (s *configScreen) applyPoolSize(a *App) tea.Cmd {
	if label, busy := s.resizing(a); busy {
		a.notify(levelWarn, "Still "+label+"…")
		return nil
	}
	plan := s.poolSizePlan(a, s.poolSizeTarget(a))
	s.adjusting = false
	if len(plan.Add) == 0 && len(plan.Remove) == 0 {
		return nil
	}
	return a.runOp(resizePool(a, plan))
}

// resizePool is the action that adds and removes the plan's worktrees.
// Adding fetches the base ref first, which every worktree added needs; each
// worktree added or removed after that stands alone, and the worktrees
// added get .env and .claude synced into them last.
func resizePool(a *App, plan pool.ScalePlan) action {
	repo := a.repo
	var steps []step
	if len(plan.Add) > 0 {
		steps = append(steps, step{work: func(ctx context.Context) opResult { return opResult{err: repo.PrepareAdd(ctx)} }})
	}
	// The steps' work runs in turn on one goroutine, so the sync step reads
	// what the steps before it added.
	var added []string
	for _, slot := range plan.Add {
		steps = append(steps, step{
			independent: true,
			edits:       []pool.Edit{pool.SlotAdded(slot)},
			work: func(ctx context.Context) opResult {
				if err := repo.AddSlot(ctx, slot.Path); err != nil {
					return opResult{err: err}
				}
				added = append(added, slot.Path)
				return opResult{}
			},
		})
	}
	for _, slot := range plan.Remove {
		steps = append(steps, step{
			independent: true,
			edits:       []pool.Edit{pool.SlotRemoved(slot)},
			work:        func(ctx context.Context) opResult { return opResult{err: repo.RemoveSlot(ctx, slot)} },
		})
	}
	var report pool.SyncReport
	if len(plan.Add) > 0 {
		steps = append(steps, step{
			independent: true,
			work: func(ctx context.Context) opResult {
				report = repo.Sync(ctx, added, pool.SyncAuto)
				return opResult{}
			},
			after: func(a *App, _ opResult) tea.Cmd {
				a.issues = append(a.issues, report.Issues...)
				return nil
			},
		})
	}
	changes := len(plan.Add) + len(plan.Remove)
	return action{
		label: fmt.Sprintf("%s to %s", poolSizeVerb, plural(plan.Target, "worktree", "worktrees")),
		steps: steps,
		done: func(a *App, results []opResult) tea.Cmd {
			failed := 0
			for _, res := range results {
				if res.err != nil {
					failed++
				}
			}
			switch {
			case failed > 0:
				a.notify(levelError, fmt.Sprintf("%d of %d worktree changes failed; %s shows why", failed, changes, keys.Key(keymap.HomeLog)))
			case len(report.Issues) > 0:
				a.notify(levelWarn, "Scaled to "+plural(plan.Target, "worktree", "worktrees")+"; sync reported issues")
			default:
				a.notify(levelInfo, "Scaled to "+plural(plan.Target, "worktree", "worktrees"))
			}
			return nil
		},
	}
}

// poolSizeNote is what the pool size row says beside the size: the resize
// at work, what enter would add or remove, or how the pool's worktrees are
// used.
func (s *configScreen) poolSizeNote(a *App) string {
	if label, busy := s.resizing(a); busy {
		return a.spinner.View() + " " + stMuted.Render(label)
	}
	target := s.poolSizeTarget(a)
	plan := s.poolSizePlan(a, target)
	switch {
	case len(plan.Add) == 1:
		return stMuted.Render(keys.Key(keymap.ConfigEdit) + " adds " + plan.Add[0].Name)
	case len(plan.Add) > 1:
		return stMuted.Render(keys.Key(keymap.ConfigEdit) + " adds " + plan.Add[0].Name + " to " + plan.Add[len(plan.Add)-1].Name)
	case len(plan.Remove) > 0 && len(plan.Remove) <= 2:
		removed := slices.SortedFunc(slices.Values(plan.Remove), func(first, second pool.Slot) int { return first.Num - second.Num })
		var names []string
		for _, slot := range removed {
			names = append(names, slot.Name)
		}
		return stMuted.Render(keys.Key(keymap.ConfigEdit) + " removes " + strings.Join(names, " and "))
	case len(plan.Remove) > 2:
		return stMuted.Render(keys.Key(keymap.ConfigEdit) + " removes " + plural(len(plan.Remove), "free worktree", "free worktrees"))
	}
	free, known := a.freeCount()
	counts := fmt.Sprintf("%d checked out · %d free", len(a.snap.CheckedOut()), free)
	if !known {
		counts = fmt.Sprintf("%d checked out · counting free…", len(a.snap.CheckedOut()))
	}
	return stMuted.Render(counts)
}

// --- the env suffix ----------------------------------------------------------

// envSuffixEditedMsg is the editor closing on the env suffix.
type envSuffixEditedMsg struct {
	before string
	editor string
	err    error
}

// editEnvSuffix suspends the interface and opens the env suffix in the
// editor; the interface comes back when the editor closes.
func (s *configScreen) editEnvSuffix(a *App) tea.Cmd {
	before, _, err := a.repo.Context.EnvSuffix()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	edit, editor := a.repo.Context.EditEnvSuffix(a.ctx)
	return tea.ExecProcess(edit, func(err error) tea.Msg { return envSuffixEditedMsg{before: before, editor: editor, err: err} })
}

// envSuffixEdited syncs every worktree's .env once the editor changed the
// env suffix, when syncEnv is on.
func (s *configScreen) envSuffixEdited(a *App, msg envSuffixEditedMsg) tea.Cmd {
	path := tildify(a.repo.Context.EnvSuffixPath(), a.home)
	if msg.err != nil {
		a.notify(levelError, fmt.Sprintf("%s did not finish (%v), so dv synced nothing; the env suffix is %s", msg.editor, msg.err, path))
		return nil
	}
	after, _, err := a.repo.Context.EnvSuffix()
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	s.envSuffix = after
	switch {
	case after == msg.before:
		a.notify(levelInfo, "The env suffix is unchanged.")
		return nil
	case !a.cfg.Bool(config.KeySyncEnv):
		a.notify(levelInfo, "Saved the env suffix. syncEnv is off, so no .env changed.")
		return nil
	}
	a.notify(levelInfo, "Saved the env suffix; syncing every worktree's .env")
	return a.syncCmd(pool.SyncAuto)
}

// envSuffixValue is the env suffix as its row shows it: how many lines,
// and the first.
func (s *configScreen) envSuffixValue() string {
	text := strings.TrimRight(s.envSuffix, "\n")
	if text == "" {
		return stMuted.Render("empty")
	}
	lines := strings.Split(text, "\n")
	first, _, _ := strings.Cut(text, "\n")
	return plural(len(lines), "line", "lines") + " · " + first
}

// --- drawing -------------------------------------------------------------------

func (s *configScreen) view(a *App, w, h int) string {
	inner := w - 4
	rows := s.rows(a)
	labelWidth := 14
	for _, row := range rows {
		labelWidth = max(labelWidth, width(row.label)+2)
	}

	var body []string
	selectedLine := 0
	for i, row := range rows {
		if i == 0 || row.scope != rows[i-1].scope {
			if i > 0 {
				body = append(body, "")
			}
			body = append(body, truncate(s.sectionHeading(a, row.scope), inner))
		}
		if i == 0 || row.group != rows[i-1].group {
			if i > 0 && row.scope == rows[i-1].scope {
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
	if width(value)+width(source)+3 > w {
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
		return stMuted.Render("a key, a label, and main, base or a ref")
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
	case rowAddJumpPlace:
		help = row.spec().Help
	case rowPreviewSection:
		help = row.spec().Help
		if row.editsCommand() {
			spec, _ := config.SpecFor(config.KeyPreviewCommand)
			help = spec.Help
		}
	default:
		help = row.spec().Help
		if row.spec().EnvVar != "" {
			help += " $" + row.spec().EnvVar + " overrides it."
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
	case row.spec().Kind == config.KindBool, row.spec().Kind == config.KindChoice, row.key == config.KeyTemplate:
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

// cycle returns the option step places after current, wrapping around.
func cycle(options []string, current string, step int) string {
	i := slices.Index(options, current)
	return options[((i+step)%len(options)+len(options))%len(options)]
}
