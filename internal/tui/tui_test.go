package tui

import (
	"context"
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

func newTestApp(t testing.TB) *App {
	t.Helper()
	return newTestAppWith(t, Options{Version: "test", CanCD: true})
}

func newTestAppWith(t testing.TB, opts Options) *App {
	t.Helper()
	ctx := context.Background()
	location, _, _, err := config.Resolve(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	in, ok := location.(config.InContext)
	if !ok {
		t.Fatalf("the test repository resolves to %#v, not a context", location)
	}
	repo, err := pool.Open(ctx, in.Context)
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(ctx, repo.Config, repo, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.cancel)
	stopClock(a, time.Now())
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	// Fill statuses synchronously instead of streaming.
	for _, s := range a.snap.All() {
		a.statuses[s.Path] = pool.StatusOf(ctx, s.Path)
		a.fresh[s.Path] = true
	}
	return a
}

// stopClock stops a's clock at at: it moves only as keys are pressed.
func stopClock(a *App, at time.Time) {
	a.now = func() time.Time { return at }
}

// readingPause is how long a person takes between two keys pressed through
// press, by a's clock: long enough to read what the first opened.
const readingPause = time.Second

// typingPause is how long fast typing takes between two keys.
const typingPause = 120 * time.Millisecond

// press presses keys as a person does, reading the screen between them.
func press(a *App, keys ...string) tea.Cmd {
	return pressPaced(a, readingPause, keys...)
}

// pressPaced presses keys pause apart by a's clock.
func pressPaced(a *App, pause time.Duration, keys ...string) tea.Cmd {
	var last tea.Cmd
	for _, k := range keys {
		stopClock(a, a.now().Add(pause))
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		_, last = a.Update(msg)
	}
	return last
}

// find runs cmd (expanding batches) and returns the first message of type T.
// Commands are run concurrently with a deadline so timers (cursor blink,
// ticks) cannot stall the test.
func find[T tea.Msg](cmd tea.Cmd) (T, bool) {
	var zero T
	if cmd == nil {
		return zero, false
	}
	out := make(chan tea.Msg, 1)
	go func() { out <- cmd() }()
	select {
	case msg := <-out:
		if m, ok := msg.(T); ok {
			return m, true
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				if m, ok := find[T](c); ok {
					return m, true
				}
			}
		}
	case <-time.After(5 * time.Second):
	}
	return zero, false
}

func typeText(a *App, s string) {
	for _, r := range s {
		a.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func render(a *App) string { return a.View().Content }

// Every rendered line must be exactly the terminal width, or the layout
// wraps and the whole screen shifts.
func assertFrame(t *testing.T, a *App) string {
	t.Helper()
	out := render(a)
	lines := strings.Split(out, "\n")
	if len(lines) != a.h {
		t.Errorf("frame has %d lines, want %d", len(lines), a.h)
	}
	for i, l := range lines {
		if w := width(l); w != a.w {
			t.Errorf("line %d is %d wide, want %d: %q", i, w, a.w, stripANSI(l))
		}
		if strings.ContainsRune(l, '\t') {
			t.Errorf("line %d contains a tab: %q", i, stripANSI(l))
		}
	}
	return stripANSI(out)
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			n, _, ok := scanEscape([]byte(s[i:]))
			if ok {
				i += n - 1
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestHomeListsBranchesAndFrameFits(t *testing.T) {
	r := testrepo.New(t, 3)
	r.Checkout(1, "me/first")
	r.Checkout(2, "someone/else")
	a := newTestApp(t)
	out := assertFrame(t, a)
	for _, want := range []string{"me/first", "someone/else", "2 checked out", "1 free"} {
		if !strings.Contains(out, want) {
			t.Errorf("home is missing %q:\n%s", want, out)
		}
	}
}

func TestHomeShowsWhatClaudeSessionsAreDoing(t *testing.T) {
	r := testrepo.New(t, 3)
	r.Checkout(1, "me/first")
	r.Checkout(2, "me/second")
	r.ClaudeAgents(`[
		{"cwd": "` + r.Slot(1) + `", "kind": "interactive", "name": "first-chat", "status": "busy"},
		{"cwd": "` + r.Slot(1) + `", "kind": "interactive", "name": "first-review", "status": "idle"},
		{"cwd": "` + r.Slot(2) + `", "kind": "background", "name": "second-agent", "status": "idle", "state": "done"}
	]`)
	a := newTestApp(t)
	a.Update(a.loadSessions()())
	out := assertFrame(t, a)
	for _, want := range []string{"busy +1 me/first", "done    me/second"} {
		if !strings.Contains(out, want) {
			t.Errorf("home is missing %q:\n%s", want, out)
		}
	}
	previews := map[string][]string{
		"me/first":  {"claude  first-chat     busy", "claude  first-review   idle"},
		"me/second": {"claude  second-agent   done  background"},
	}
	details := map[string]string{
		"me/first":  "Claude: first-chat busy, first-review",
		"me/second": "Claude: second-agent (background)",
	}
	for branch, want := range previews {
		a.Update(tea.PasteMsg{Content: branch})
		a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		out := assertFrame(t, a)
		for _, line := range want {
			if !strings.Contains(out, line) {
				t.Errorf("the preview of %s is missing %q:\n%s", branch, line, out)
			}
		}
		a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
		if out := assertFrame(t, a); !strings.Contains(out, details[branch]) {
			t.Errorf("the compact detail of %s is missing %q:\n%s", branch, details[branch], out)
		}
		press(a, "esc")
	}
}

func TestEveryScreenFits(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a-very-long-branch-name-that-goes-on-and-on-and-on-past-the-edge-of-the-screen")
	a := newTestApp(t)
	screens := []keymap.Action{keymap.HomeNew, keymap.HomeSweep, keymap.HomeConfig, keymap.HomeRemove, keymap.HomeExec, keymap.HomeLog, keymap.HomeHelp}
	for _, size := range [][2]int{{100, 30}, {60, 16}, {200, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, opener := range screens {
			press(a, keys.Key(opener))
			assertFrame(t, a)
			press(a, "esc")
		}
		press(a, keys.Key(keymap.HomeConfig), "enter") // the pool size row opens the scale screen
		assertFrame(t, a)
		press(a, "esc", "esc")
		assertFrame(t, a)
	}
}

func TestContextsKeyEndsAskingForThePicker(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	cmd := press(a, keys.Key(keymap.HomeContexts))
	if a.exit != ExitPicker || a.cdTarget != "" {
		t.Fatalf("exit = %v, cd = %q; want the picker and no directory", a.exit, a.cdTarget)
	}
	if _, ok := find[tea.QuitMsg](cmd); !ok {
		t.Fatal("the contexts key did not end the interface")
	}
}

func TestPoolSizeIsConfigsFirstRow(t *testing.T) {
	testrepo.New(t, 3)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeConfig))
	if out := assertFrame(t, a); !strings.Contains(out, "worktrees           3   0 checked out · 3 free") {
		t.Fatalf("config should open on the pool size:\n%s", out)
	}
	press(a, "enter")
	if _, ok := a.top().(*scaleScreen); !ok {
		t.Fatalf("enter on the pool size opened %T, want the scale screen", a.top())
	}
}

func TestShiftLettersAreCommandsLowercaseIsSearch(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	typeText(a, "np")
	if len(a.stack) != 1 {
		t.Fatal("lowercase letters must not open screens")
	}
	if got := a.stack[0].(*homeScreen).input.Value(); got != "np" {
		t.Fatalf("search = %q", got)
	}
	press(a, "N")
	if _, ok := a.top().(*newBranchScreen); !ok {
		t.Fatalf("N opened %T", a.top())
	}
	// The search text seeds the new branch name.
	if got := a.top().(*newBranchScreen).name.Value(); got != "np" {
		t.Fatalf("seed = %q", got)
	}
}

func TestPasteNeverTriggersCommands(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "  me/Some-Branch-NP\n"})
	if len(a.stack) != 1 {
		t.Fatal("paste opened a screen")
	}
	if got := a.stack[0].(*homeScreen).input.Value(); got != "me/Some-Branch-NP" {
		t.Fatalf("search = %q", got)
	}
}

func TestEnterOnCheckedOutBranchOpensIt(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(2, "me/target")
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "me/target"})
	cmd := press(a, "enter")
	if a.cdTarget != r.Slot(2) {
		t.Fatalf("cd = %q, want %q", a.cdTarget, r.Slot(2))
	}
	if cmd == nil {
		t.Fatal("expected quit")
	}
}

func TestEnterChecksOutIdleBranch(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Git(r.Main, "branch", "me/idle", "origin/main")
	a := newTestApp(t)
	typeText(a, "idle")
	cmd := press(a, "enter")
	if a.working() != 1 || cmd == nil {
		t.Fatal("expected a checkout action to start")
	}
	done, ok := find[stepDoneMsg](cmd)
	if !ok {
		t.Fatal("checkout never finished")
	}
	a.Update(done)
	if a.exit != ExitCD || a.cdTarget != r.Slot(1) {
		t.Fatalf("exit = %v, cd = %q; want dev-1", a.exit, a.cdTarget)
	}
}

func TestRemoteRowOffersFetch(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	typeText(a, "teammate/new-thing")
	out := assertFrame(t, a)
	if !strings.Contains(out, "fetch teammate/new-thing from origin") {
		t.Fatalf("missing remote row:\n%s", out)
	}
}

func TestOutBuf(t *testing.T) {
	var o outBuf
	o.write([]byte("progress 10%\rprogress 100%\nred \x1b[31mtext\x1b[0m\x1b[2K done\r\n"))
	o.write([]byte("split \x1b[3"))
	o.write([]byte("2mgreen\x1b[0m"))
	got := o.all()
	want := []string{"progress 100%", "red \x1b[31mtext\x1b[0m done", "split \x1b[32mgreen\x1b[0m"}
	if len(got) != len(want) {
		t.Fatalf("lines = %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestValidRefName(t *testing.T) {
	for _, ok := range []string{"me/feature", "bot-123-x", "a.b"} {
		if !validRefName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "-x", "a..b", "a b", "a:b", "x.lock", "a/", "a//b", "a?", "@", "a/.b"} {
		if validRefName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestHistoryRoundTrip(t *testing.T) {
	r := testrepo.New(t, 1)
	path := r.Context.ExecHistoryPath()
	saveHistory(path, nil, "git status")
	saveHistory(path, loadHistory(path), "npm test")
	saveHistory(path, loadHistory(path), "git status")
	got := loadHistory(path)
	if len(got) != 2 || got[0] != "npm test" || got[1] != "git status" {
		t.Fatalf("history = %q", got)
	}
	if want := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dv", "contexts", "app", "exec-history"); path != want {
		t.Fatalf("history lives at %s, want %s", path, want)
	}

	// Each context keeps its own.
	other := testrepo.Build(t, filepath.Join(r.Dir, "other"), testrepo.Beside, 0)
	if history := loadHistory(other.Register("other").ExecHistoryPath()); len(history) != 0 {
		t.Fatalf("another context's history = %q", history)
	}
}

func TestConfigScreenSavesWhereTheValueLives(t *testing.T) {
	r := testrepo.New(t, 1)
	a := newTestApp(t)
	screen := newConfigScreen()
	a.push(screen)
	saveSetting := func(key config.Key, value string) {
		t.Helper()
		screen.cursor = firstSettingRow + slices.IndexFunc(config.Specs, func(spec config.Spec) bool { return spec.Key == key })
		screen.save(a, value)
		if screen.err != "" {
			t.Fatalf("saving %s: %s", key, screen.err)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, _ := os.ReadFile(path)
		return string(data)
	}
	shared, err := config.SharedFile()
	if err != nil {
		t.Fatal(err)
	}

	saveSetting(config.KeySyncEnv, "true")
	saveSetting(config.KeyPalette, "ember")
	if own := read(r.Context.File().Path); !strings.Contains(own, "syncEnv = true") || strings.Contains(own, "palette") {
		t.Fatalf("context file:\n%s", own)
	}
	if !strings.Contains(read(shared.Path), "palette = ember") {
		t.Fatalf("shared file:\n%s", read(shared.Path))
	}

	// Editing a value the context overrides edits the override.
	if err := config.Set(context.Background(), r.Context.File(), config.KeyPalette, "mono"); err != nil {
		t.Fatal(err)
	}
	screen.reload(a, "")
	saveSetting(config.KeyPalette, "orchid")
	if !strings.Contains(read(r.Context.File().Path), "palette = orchid") || !strings.Contains(read(shared.Path), "palette = ember") {
		t.Fatalf("after editing the override:\ncontext file:\n%s\nshared file:\n%s", read(r.Context.File().Path), read(shared.Path))
	}
}

func TestUpgradeNoticeShowsOnceWhenTheInterfaceOpens(t *testing.T) {
	testrepo.New(t, 1)
	notice := []string{
		"dv: copied your settings from [dev] in your global git config into ~/.config/dv:",
		"  context app  ~/code/app, pool ~/code/app-worktrees",
	}
	a := newTestAppWith(t, Options{Version: "test", CanCD: true, Notice: notice})
	screen := assertFrame(t, a)
	for _, line := range notice {
		if !strings.Contains(screen, strings.TrimSpace(line)) {
			t.Fatalf("the notice line %q is not on screen:\n%s", line, screen)
		}
	}
	press(a, "x")
	if screen := assertFrame(t, a); strings.Contains(screen, "copied your settings") {
		t.Fatalf("a key did not close the notice:\n%s", screen)
	}
	if _, home := a.top().(*homeScreen); !home {
		t.Fatalf("the notice is still open: %T", a.top())
	}
}

// A word longer than the line, such as a settings path in the upgrade notice,
// breaks across lines instead of running off the edge and being clipped.
func TestWrapBreaksAWordLongerThanTheLine(t *testing.T) {
	text := "copied into /home/alex/.config/dv/contexts/myproject/config: done"
	lines := wrap(text, 20)
	for _, line := range lines {
		if width(line) > 20 {
			t.Errorf("line %q is %d cells wide, want at most 20", line, width(line))
		}
	}
	joined := strings.ReplaceAll(strings.Join(lines, ""), " ", "")
	if want := strings.ReplaceAll(text, " ", ""); joined != want {
		t.Fatalf("wrapped text = %q, want every character of %q", joined, want)
	}
}

// A command in a message wraps between its words, never at a hyphen inside a
// flag, so it can still be read and copied.
func TestWrapNeverBreaksAtAHyphen(t *testing.T) {
	lines := wrap("remove it with git config --global --remove-section dev", 40)
	want := []string{"remove it with git config --global", "--remove-section dev"}
	if !slices.Equal(lines, want) {
		t.Fatalf("wrap = %q, want %q", lines, want)
	}
}
