package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// openConfig opens the config screen from home, at 132 columns and tall
// enough for every row.
func openConfig(t *testing.T) (*App, *configScreen) {
	t.Helper()
	a := newTestApp(t)
	a.Update(tea.WindowSizeMsg{Width: 132, Height: 60})
	press(a, keys.Key(keymap.HomeConfig))
	screen, ok := a.top().(*configScreen)
	if !ok {
		t.Fatalf("the config key opened %T", a.top())
	}
	return a, screen
}

// selectRow puts the cursor on the row labeled label.
func selectRow(t *testing.T, a *App, s *configScreen, label string) {
	t.Helper()
	at := slices.IndexFunc(s.rows(a), func(row configRow) bool { return row.label == label })
	if at < 0 {
		t.Fatalf("no row is labeled %q", label)
	}
	s.moveTo(a, at)
}

// saved hands the App the settings change cmd writes.
func saved(t *testing.T, a *App, cmd tea.Cmd) {
	t.Helper()
	msg := mustFind[configSavedMsg](t, cmd)
	if msg.err != nil {
		t.Fatalf("saving failed: %v", msg.err)
	}
	a.Update(msg)
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, _ := os.ReadFile(path)
	return string(data)
}

func TestConfigHasASectionPerSettingsFile(t *testing.T) {
	testrepo.New(t, 3)
	a, _ := openConfig(t)
	screen := assertFrame(t, a)
	shared, err := config.SharedFile()
	if err != nil {
		t.Fatal(err)
	}
	headings := []string{
		"app   ~/config/dv/contexts/app/config",
		"all contexts   " + tildify(shared.Path, a.home) + "; a context can override any of these",
	}
	labels := []string{"pool", "worktrees", "main clone", "root", "prefix", "branches", "base", "jump", "e  empty", "m  main", "add", "sync",
		"syncEnv", "env suffix", "syncClaude", "you", "user", "emails", "preview", "layout", "status", "sessions", "commits", "files", "command",
		"look", "palette", "new contexts", "template", "exec", "parallelism"}
	last := -1
	for _, want := range append(headings[:1], append(labels[:15], append(headings[1:], labels[15:]...)...)...) {
		at := strings.Index(screen[last+1:], want)
		if at < 0 {
			t.Fatalf("%q is missing or out of order:\n%s", want, screen)
		}
		last += 1 + at
	}
	if got := lineWith(t, screen, "› worktrees"); got != "› worktrees     ‹ 3 ›    0 checked out · 3 free" {
		t.Errorf("the pool size row = %q", got)
	}
	if got := lineWith(t, screen, "e  empty"); got != "e  empty      free worktree at the base ref" {
		t.Errorf("the empty jump place's row = %q", got)
	}
}

func TestPoolSizeRowAddsWorktreesThroughTheRunner(t *testing.T) {
	r := testrepo.New(t, 1)
	a, _ := openConfig(t)
	press(a, "right", "right")
	if got := lineWith(t, assertFrame(t, a), "› worktrees"); got != "› worktrees     ‹ 3 ›    enter adds dev-2 to dev-3" {
		t.Fatalf("the pool size row = %q", got)
	}
	if _, err := os.Stat(r.Slot(2)); err == nil {
		t.Fatal("changing the size added a worktree before enter")
	}

	cmd := press(a, keys.Key(keymap.ConfigEdit))
	if len(a.snap.Slots) != 3 || a.workingLabel() != "scaling to 3 worktrees" {
		t.Fatalf("slots = %d, activity = %q; want dev-2 and dev-3 shown at once while scaling", len(a.snap.Slots), a.workingLabel())
	}
	if got := lineWith(t, assertFrame(t, a), "› worktrees"); !strings.HasSuffix(got, "scaling to 3 worktrees") {
		t.Fatalf("while scaling, the pool size row = %q", got)
	}
	finishAction(t, a, cmd)
	if a.toast == nil || a.toast.text != "Scaled to 3 worktrees" {
		t.Fatalf("toast = %+v", a.toast)
	}
	for _, slot := range []int{2, 3} {
		if _, err := os.Stat(r.Slot(slot)); err != nil {
			t.Fatalf("dev-%d was not added: %v", slot, err)
		}
	}
}

// Once the worktrees it added exist, the pool size row counts them as free,
// rather than counting free worktrees forever.
func TestThePoolSizeRowCountsTheWorktreesItAdded(t *testing.T) {
	testrepo.New(t, 1)
	a, _ := openConfig(t)
	runToRest(t, a, a.refreshStatuses(nil))
	press(a, "right", "right")
	runToRest(t, a, press(a, keys.Key(keymap.ConfigEdit)))
	press(a, "down", "up")
	if got := lineWith(t, assertFrame(t, a), "› worktrees"); !strings.HasSuffix(got, "0 checked out · 3 free") {
		t.Fatalf("after adding two worktrees, the pool size row = %q", got)
	}
}

// runToRest hands a the steps' reports and the statuses cmd leads to, and
// what each of those leads to in turn, until every command among them has
// returned. Other messages, such as the animation's frames, are dropped
// rather than followed, so the commands they would lead to never start.
// A command that never returns fails the test after a generous wait, which
// only guards against a hang.
func runToRest(t testing.TB, a *App, cmd tea.Cmd) {
	t.Helper()
	const hangGuard = 2 * time.Minute
	arrived := make(chan tea.Msg)
	rested := make(chan struct{})
	defer close(rested)
	running := 0
	start := func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		running++
		go func() {
			msg := cmd()
			select {
			case arrived <- msg:
			case <-rested:
			}
		}()
	}
	start(cmd)
	deadline := time.After(hangGuard)
	for running > 0 {
		var msg tea.Msg
		select {
		case msg = <-arrived:
			running--
		case <-deadline:
			t.Fatalf("%d commands had not returned after %v", running, hangGuard)
		}
		inner := msg
		if bound, ok := msg.(contextMsg); ok {
			inner = bound.msg
		}
		switch inner := inner.(type) {
		case tea.BatchMsg:
			for _, each := range inner {
				start(each)
			}
		case stepDoneMsg, statusMsg, statusDoneMsg:
			_, then := a.Update(msg)
			start(then)
		}
	}
}

// Shrinking stops at the worktrees in use, and removes only free ones.
func TestPoolSizeRowRemovesOnlyFreeWorktrees(t *testing.T) {
	r := testrepo.New(t, 3)
	r.Checkout(2, "me/feature")
	a, _ := openConfig(t)
	for range 5 {
		press(a, "left")
	}
	if got := lineWith(t, assertFrame(t, a), "› worktrees"); got != "› worktrees     ‹ 1 ›    enter removes dev-1 and dev-3" {
		t.Fatalf("the pool size row = %q", got)
	}
	finishAction(t, a, press(a, keys.Key(keymap.ConfigEdit)))
	for slot, kept := range map[int]bool{1: false, 2: true, 3: false} {
		if _, err := os.Stat(r.Slot(slot)); (err == nil) != kept {
			t.Errorf("dev-%d: kept %v, want %v", slot, err == nil, kept)
		}
	}
}

// The pool size row records each worktree it adds or removes in the action
// log, as scale's, so the log shows them.
func TestThePoolSizeRowRecordsItsChangesAsScales(t *testing.T) {
	r := testrepo.New(t, 1)
	a, _ := openConfig(t)
	runToRest(t, a, a.refreshStatuses(nil))
	press(a, "right", "right")
	finishAction(t, a, press(a, keys.Key(keymap.ConfigEdit)))
	runToRest(t, a, a.refreshStatuses(nil))
	press(a, "down", "up", "left")
	finishAction(t, a, press(a, keys.Key(keymap.ConfigEdit)))

	actions, err := a.repo.Actions()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, action := range slices.Backward(actions) {
		got = append(got, fmt.Sprintf("%s by %s %s", action.Kind, action.By, filepath.Base(action.Worktree)))
		if action.Time.IsZero() || action.Branch != "" {
			t.Errorf("entry %+v", action)
		}
	}
	want := "add-worktree by scale dev-2, add-worktree by scale dev-3, remove-worktree by scale dev-3"
	if strings.Join(got, ", ") != want {
		t.Fatalf("the action log holds %q, want %q", got, want)
	}
	if _, err := os.Stat(r.Slot(3)); err == nil {
		t.Fatal("dev-3 was not removed")
	}
}

// Leaving the pool size row forgets a size not applied.
func TestLeavingThePoolSizeRowKeepsTheSize(t *testing.T) {
	testrepo.New(t, 2)
	a, s := openConfig(t)
	press(a, "right", "down", "up")
	if s.poolSizeTarget(a) != 2 {
		t.Fatalf("the target is %d after leaving the row, want the pool's 2", s.poolSizeTarget(a))
	}
}

func TestConfigSavesWhereTheValueLives(t *testing.T) {
	r := testrepo.New(t, 1)
	a, s := openConfig(t)
	shared, err := config.SharedFile()
	if err != nil {
		t.Fatal(err)
	}

	selectRow(t, a, s, "syncEnv")
	saved(t, a, press(a, "right"))
	selectRow(t, a, s, "palette")
	saved(t, a, press(a, "right"))
	if own := read(t, r.Context.File().Path); !strings.Contains(own, "syncEnv = true") || strings.Contains(own, "palette") {
		t.Fatalf("context file:\n%s", own)
	}
	if !strings.Contains(read(t, shared.Path), "palette = ember") {
		t.Fatalf("shared file:\n%s", read(t, shared.Path))
	}
	if !a.cfg.Bool(config.KeySyncEnv) || a.cfg.String(config.KeyPalette) != "ember" {
		t.Fatal("the saved settings did not take effect")
	}

	// Editing a value the context overrides edits the override.
	if err := config.Set(context.Background(), r.Context.File(), config.KeyPalette, "mono"); err != nil {
		t.Fatal(err)
	}
	saved(t, a, s.write(a, "", func(context.Context) error { return nil }))
	saved(t, a, press(a, "left"))
	if !strings.Contains(read(t, r.Context.File().Path), "palette = silver") || !strings.Contains(read(t, shared.Path), "palette = ember") {
		t.Fatalf("after editing the override:\ncontext file:\n%s\nshared file:\n%s", read(t, r.Context.File().Path), read(t, shared.Path))
	}
}

func TestConfigSaysWhereEachValueComesFrom(t *testing.T) {
	r := testrepo.New(t, 1)
	t.Setenv("DEV_USER", "someone")
	ctx := context.Background()
	shared, err := config.SharedFile()
	if err != nil {
		t.Fatal(err)
	}
	for file, value := range map[config.File]string{shared: "ember", r.Context.File(): "orchid"} {
		if err := config.Set(ctx, file, config.KeyPalette, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.Set(ctx, shared, config.KeyPreviewLayout, "below"); err != nil {
		t.Fatal(err)
	}
	a, s := openConfig(t)
	screen := assertFrame(t, a)
	for row, source := range map[string]string{
		"palette": "this context, over all contexts' ember",
		"user":    "$DEV_USER",
	} {
		if got := lineWith(t, screen, "  "+row+"  "); !strings.HasSuffix(got, source) {
			t.Errorf("the %s row = %q, want it to end with %q", row, got, source)
		}
	}
	// A value from the section's own file, or a default, says nothing more:
	// the heading names the file.
	for row, whole := range map[string]string{
		"layout": "layout        below",
		"emails": "emails        dv@example.com",
		"root":   "root          " + tildify(r.Root, a.home),
	} {
		if got := lineWith(t, screen, "  "+row+"  "); got != whole {
			t.Errorf("the %s row = %q, want %q", row, got, whole)
		}
	}

	// On a narrow terminal the value outranks its source, and the selected
	// row's options give way to the value between arrows.
	a.Update(tea.WindowSizeMsg{Width: 48, Height: 60})
	selectRow(t, a, s, "palette")
	if got := lineWith(t, assertFrame(t, a), "› palette"); !strings.HasPrefix(got, "› palette       ‹ orchid ›") || !strings.HasSuffix(got, " this context") {
		t.Errorf("at 48 columns the selected palette row = %q", got)
	}
	if got := lineWith(t, assertFrame(t, a), "  root  "); got != "root          "+tildify(r.Root, a.home) {
		t.Errorf("at 48 columns the root row = %q", got)
	}
}

func TestJumpPlacesCanBeEditedAddedAndRemoved(t *testing.T) {
	r := testrepo.New(t, 1)
	a, s := openConfig(t)

	selectRow(t, a, s, "add")
	press(a, keys.Key(keymap.ConfigEdit))
	typeText(a, "r release origin/release")
	saved(t, a, press(a, keys.Key(keymap.TextSubmit)))
	if got := lineWith(t, assertFrame(t, a), "r  release"); !strings.Contains(got, "r  release    free worktree at origin/release") {
		t.Fatalf("the added place's row = %q", got)
	}

	selectRow(t, a, s, "m  main")
	press(a, keys.Key(keymap.ConfigEdit))
	s.input.SetValue("h home main")
	saved(t, a, press(a, keys.Key(keymap.TextSubmit)))

	selectRow(t, a, s, "e  empty")
	saved(t, a, press(a, keys.Key(keymap.ConfigReset)))
	if own := read(t, r.Context.File().Path); !strings.Contains(own, "jump = h home main\n") || !strings.Contains(own, "jump = r release origin/release\n") || strings.Contains(own, "empty") {
		t.Fatalf("context file:\n%s", own)
	}
	places := a.cfg.JumpPlaces()
	if len(places) != 2 || places[0].String() != "h home main" || places[1].String() != "r release origin/release" {
		t.Fatalf("places = %v", places)
	}
}

// A path is edited as its row shows it, under ~, and saved whole.
func TestEditingAPathStartsFromItsShortForm(t *testing.T) {
	r := testrepo.New(t, 1)
	a, s := openConfig(t)
	selectRow(t, a, s, "env source")
	press(a, keys.Key(keymap.ConfigEdit))
	short := tildify(filepath.Join(r.Root, ".env"), a.home)
	if got := s.input.Value(); got != short || !strings.HasPrefix(got, "~/") {
		t.Fatalf("editing the env source starts from %q, want %q", got, short)
	}
	typeText(a, ".shared")
	saved(t, a, press(a, keys.Key(keymap.TextSubmit)))
	if got, want := a.cfg.String(config.KeyEnvSource), filepath.Join(r.Root, ".env.shared"); got != want {
		t.Fatalf("saved env source = %q, want %q", got, want)
	}
}

func TestTheMainCloneIsReadOnly(t *testing.T) {
	r := testrepo.New(t, 1)
	a, s := openConfig(t)
	selectRow(t, a, s, "main clone")
	for _, key := range []keymap.Action{keymap.ConfigEdit, keymap.ConfigReset, keymap.ConfigNext} {
		if cmd := press(a, keys.Key(key)); cmd != nil {
			if _, wrote := find[configSavedMsg](cmd); wrote {
				t.Fatalf("%s changed the main clone", key)
			}
		}
	}
	if s.editing || strings.Contains(read(t, r.Context.File().Path), "main = /elsewhere") {
		t.Fatal("the main clone opened for editing")
	}
}

// editSuffix is the editor closing on a draft of r's env suffix after it
// wrote text there, or, with editorErr, failing after it did.
func editSuffix(t *testing.T, r *testrepo.Repo, text string, editorErr error) envSuffixEditedMsg {
	t.Helper()
	edit, err := r.Context.BeginEnvSuffixEdit()
	if err != nil {
		t.Fatal(err)
	}
	draft, err := edit.Draft()
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(t.TempDir(), "saved")
	if err := os.WriteFile(saved, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", "cp '"+saved+"'")
	editor, _ := draft.Editor(context.Background())
	if out, err := editor.CombinedOutput(); err != nil {
		t.Fatalf("editor: %v, %s", err, out)
	}
	return envSuffixEditedMsg{draft: draft, editor: "vi", err: editorErr}
}

// Once the editor changes the env suffix, every worktree's .env syncs when
// syncEnv is on.
func TestEditingTheEnvSuffixSyncs(t *testing.T) {
	r := testrepo.New(t, 1)
	a, s := openConfig(t)
	selectRow(t, a, s, "env suffix")
	if got := lineWith(t, assertFrame(t, a), "env suffix"); !strings.Contains(got, "empty    enter opens $EDITOR") {
		t.Fatalf("the env suffix row = %q", got)
	}

	s.update(a, editSuffix(t, r, "", nil))
	if a.toast.text != "The env suffix is unchanged." {
		t.Fatalf("toast = %q", a.toast.text)
	}

	if cmd := s.update(a, editSuffix(t, r, "PORT=3{name}\nDEBUG=1\n", nil)); cmd != nil || !strings.Contains(a.toast.text, "syncEnv is off") {
		t.Fatalf("with syncEnv off: toast %q, cmd %v", a.toast.text, cmd != nil)
	}
	if got := lineWith(t, assertFrame(t, a), "env suffix"); !strings.Contains(got, "2 lines · PORT=3{name}") {
		t.Fatalf("the env suffix row = %q", got)
	}

	selectRow(t, a, s, "syncEnv")
	saved(t, a, press(a, "right"))
	r.Write(r.Root, ".env", "SHARED=1\n")
	if err := r.Context.SetEnvSuffix(""); err != nil {
		t.Fatal(err)
	}
	sync := s.update(a, editSuffix(t, r, "PORT=3{name}\nDEBUG=1\n", nil))
	a.Update(mustFind[syncDoneMsg](t, sync))
	if env := read(t, r.Slot(1)+"/.env"); env != "SHARED=1\nPORT=3dev-1\nDEBUG=1\n" {
		t.Fatalf("dev-1's .env = %q", env)
	}

	failed := s.update(a, editSuffix(t, r, "PORT=3{name}\nDEBUG=1\n", os.ErrPermission))
	if failed != nil || !strings.Contains(a.toast.text, "vi did not finish") {
		t.Fatalf("a failed editor: toast %q", a.toast.text)
	}
	saved := s.update(a, editSuffix(t, r, "PORT=4{name}\n", os.ErrPermission))
	a.Update(mustFind[syncDoneMsg](t, saved))
	if env := read(t, r.Slot(1)+"/.env"); env != "SHARED=1\nPORT=4dev-1\n" {
		t.Fatalf("after an editor that saved, then failed, dev-1's .env = %q", env)
	}
}

// While a sync runs, the env suffix does not open, so the sync after the
// edit never runs alongside another.
func TestTheEnvSuffixWaitsForARunningSync(t *testing.T) {
	testrepo.New(t, 1)
	a, s := openConfig(t)
	selectRow(t, a, s, "env suffix")
	a.syncing = true
	if cmd := press(a, keys.Key(keymap.ConfigEdit)); cmd != nil || a.toast.text != "A sync is running. Edit the env suffix once it ends." {
		t.Fatalf("enter during a sync: toast %q, cmd %v", a.toast.text, cmd != nil)
	}
}

// Editing the env suffix on the config screen rewrites only the .env files
// dv wrote, and says which it left.
func TestEditingTheEnvSuffixKeepsAHandEditedEnv(t *testing.T) {
	r := testrepo.New(t, 2)
	a, s := openConfig(t)
	selectRow(t, a, s, "syncEnv")
	saved(t, a, press(a, "right"))
	r.Write(r.Root, ".env", "SHARED=1\n")
	r.Write(r.Slot(1), ".env", "SHARED=1\n")
	r.Write(r.Slot(2), ".env", "SHARED=1\nHAND=1\n")
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(r.Slot(2)+"/.env", hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	a.Update(mustFind[syncDoneMsg](t, s.update(a, editSuffix(t, r, "PORT=3{name}\n", nil))))
	if env := read(t, r.Slot(1)+"/.env"); env != "SHARED=1\nPORT=3dev-1\n" {
		t.Fatalf("dev-1's .env = %q", env)
	}
	if env := read(t, r.Slot(2)+"/.env"); env != "SHARED=1\nHAND=1\n" {
		t.Fatalf("dev-2's .env = %q", env)
	}
	if a.toast.level != levelWarn || !strings.Contains(a.toast.text, "rewrote 2 .env files; dev-2 env: .env is not what dv wrote") {
		t.Fatalf("toast = %q", a.toast.text)
	}

	// The syncs dv runs on its own after the edit keep reporting the hand
	// edit rather than rewriting it: a sync from the log, and the one that
	// opening the interface again runs.
	a.Update(mustFind[syncDoneMsg](t, a.syncCmd(pool.SyncAuto)))
	reopened := newTestApp(t)
	reopened.Update(mustFind[syncDoneMsg](t, reopened.Init()))
	for _, synced := range []*App{a, reopened} {
		if env := read(t, r.Slot(2)+"/.env"); env != "SHARED=1\nHAND=1\n" {
			t.Fatalf("after a later sync, dev-2's .env = %q", env)
		}
		if len(synced.issues) != 1 || synced.issues[0].Worktree != "dev-2" || !strings.Contains(synced.issues[0].Message, "force sync to overwrite") {
			t.Fatalf("a later sync reported %+v, want dev-2's .env", synced.issues)
		}
	}
}

func TestConfigFitsEveryWidth(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a-very-long-branch-name-that-goes-on-and-on-and-on-past-the-edge-of-the-screen")
	a, s := openConfig(t)
	for _, size := range [][2]int{{60, 16}, {80, 24}, {100, 30}, {132, 36}, {180, 40}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for range s.rows(a) {
			screen := assertFrame(t, a)
			label := s.selected(a).label
			if !strings.Contains(screen, "› "+label) {
				t.Fatalf("at %dx%d the selected row %q is off screen:\n%s", size[0], size[1], label, screen)
			}
			press(a, "down")
		}
		s.moveTo(a, 0)
	}
}

// However narrow, the pool size row names what enter would add or remove,
// in a shorter form rather than one cut short.
func TestThePoolSizeRowNamesWhatEnterChangesWhenNarrow(t *testing.T) {
	testrepo.New(t, 3)
	a, _ := openConfig(t)
	runToRest(t, a, a.refreshStatuses(nil))
	type preview struct {
		keys  []string
		names []string // each must show, as itself or as a range's end
	}
	previews := []preview{
		{[]string{"right"}, []string{"dev-4"}},
		{[]string{"right"}, []string{"dev-4", "5"}},
		{[]string{"left", "left", "left"}, []string{"dev-3"}},
		{[]string{"left"}, []string{"dev-2", "3"}},
		{[]string{"left"}, []string{"3 free"}},
		{[]string{"right", "right", "right"}, []string{"3 free"}},
	}
	for _, columns := range []int{40, 44, 50, 60, 80} {
		a.Update(tea.WindowSizeMsg{Width: columns, Height: 40})
		for _, want := range previews {
			press(a, want.keys...)
			row := lineWith(t, assertFrame(t, a), "› worktrees")
			for _, name := range want.names {
				if !strings.Contains(row, name) || strings.Contains(row, "…") {
					t.Errorf("at %d columns the pool size row = %q, want it to name %q whole", columns, row, name)
				}
			}
		}
	}
}
