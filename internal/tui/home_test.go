package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

func homeOf(a *App) *homeScreen { return a.stack[0].(*homeScreen) }

// lines splits a rendered frame into its rows.
func lines(frame string) []string { return strings.Split(frame, "\n") }

// resize renders a at a new size and returns the frame without escapes.
func resize(t *testing.T, a *App, w, h int) string {
	t.Helper()
	a.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return assertFrame(t, a)
}

// readPreview reads the selected branch's preview at once, as the
// background read would once the cursor rests.
func readPreview(t *testing.T, a *App) {
	t.Helper()
	key, ok := homeOf(a).wantedPreview(a)
	if !ok {
		t.Fatal("the selection wants no preview")
	}
	for _, read := range loadPreview(a.ctx, a.repo, key) {
		a.Update(read())
	}
}

// goneBranch makes branch track a branch on origin that was then deleted
// there, as a merged pull request leaves it.
func goneBranch(r *testrepo.Repo, slot int, branch string) {
	r.Checkout(slot, branch)
	r.Git(r.Slot(slot), "push", "-q", "-u", "origin", branch)
	r.Git(r.Main, "push", "-q", "origin", "--delete", branch)
	r.Git(r.Main, "fetch", "-q", "--prune", "origin")
}

func TestCountsShortenToFitTheHeader(t *testing.T) {
	r := testrepo.New(t, 3)
	goneBranch(r, 1, "me/merged")
	r.Git(r.Main, "branch", "me/later", "origin/main")
	r.Git(r.Main, "config", "branch.me/later.dvparked", "true")
	a := newTestApp(t)

	full := "1 checked out · 2 free · 1 parked · 1 deleted on origin"
	short := "1 out · 2 free · 1 parked · 1 gone"
	for _, tc := range []struct {
		maxWidth int
		want     string
	}{
		{len([]rune(full)), full},
		{len([]rune(full)) - 1, short},
		{len([]rune(short)), short},
		{len([]rune(short)) - 1, "2 free"},
		{len("2 free"), "2 free"},
		{len("2 free") - 1, ""},
	} {
		if got := stripANSI(a.counts(tc.maxWidth)); got != tc.want {
			t.Errorf("counts(%d) = %q, want %q", tc.maxWidth, got, tc.want)
		}
	}

	for _, tc := range []struct {
		w    int
		want string
	}{{132, full}, {60, short}, {40, "2 free"}} {
		header := lines(resize(t, a, tc.w, 24))[0]
		if !strings.HasSuffix(strings.TrimRight(header, " "), "  "+tc.want) {
			t.Errorf("at %d columns the header is %q, want it to end in %q", tc.w, header, tc.want)
		}
	}
}

func TestCountsSayWhenNoWorktreeIsFree(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/only")
	a := newTestApp(t)
	if got := stripANSI(a.counts(80)); got != "1 checked out · no free worktrees" {
		t.Errorf("counts = %q", got)
	}
	if got := stripANSI(a.counts(20)); got != "1 out · none free" {
		t.Errorf("short counts = %q", got)
	}
}

func TestFitHintsDropsTheHighestRankFirstAndNeverANegativeOne(t *testing.T) {
	ranked := []rankedHint{
		{hint{"A", "aa"}, 1}, {hint{"B", "bb"}, 3}, {hint{"C", "cc"}, 3}, {hint{"D", "dd"}, 2}, {hint{"?", "help"}, rankNever},
	}
	descs := func(hints []hint) string {
		var out []string
		for _, h := range hints {
			out = append(out, h.key)
		}
		return strings.Join(out, " ")
	}
	full := hintsWidth(ranked)
	for _, tc := range []struct {
		w    int
		want string
	}{
		{full, "A B C D ?"},
		{full - 1, "A B D ?"}, // of equal ranks, the later drops
		{hintsWidth(ranked) - 13, "A D ?"},
		{1, "?"},
	} {
		if got := descs(fitHints(ranked, tc.w)); got != tc.want {
			t.Errorf("fitHints at %d = %q, want %q", tc.w, got, tc.want)
		}
	}
}

func TestHintRowFollowsTheSpecsOrderAndDropsByRank(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/feature")
	a := newTestApp(t)
	hintRow := func(w int) string {
		frame := lines(resize(t, a, w, 24))
		return strings.TrimSpace(frame[len(frame)-1])
	}

	if got := hintRow(132); got != "J jump   P park   D detach   S sweep   X exec   C contexts   ? help" {
		t.Errorf("search focus: %q", got)
	}
	if got := hintRow(60); got != "J jump   P park   D detach   S sweep   X exec   ? help" {
		t.Errorf("at 60 columns contexts should drop first: %q", got)
	}
	if got := hintRow(40); !strings.HasSuffix(got, "? help") {
		t.Errorf("help must never drop: %q", got)
	}

	typeText(a, "feat")
	if got := hintRow(132); !strings.HasPrefix(got, "N new   J jump") {
		t.Errorf("once typed, new leads: %q", got)
	}

	press(a, "esc")
	if got := hintRow(132); got != "/ search   J jump   P park   D detach   S sweep   X exec   C contexts   esc quit   ? help" {
		t.Errorf("list focus: %q", got)
	}
}

func TestHintsSayUnparkOnAParkedBranch(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/later", "origin/main")
	r.Git(r.Main, "config", "branch.me/later.dvparked", "true")
	a := newTestApp(t)
	frame := lines(assertFrame(t, a))
	if hints := frame[len(frame)-1]; !strings.Contains(hints, "P unpark") || strings.Contains(hints, "detach") {
		t.Errorf("hints on a parked branch = %q", hints)
	}
}

func TestPreviewLayoutFollowsTheSettingAndTheWidth(t *testing.T) {
	for _, tc := range []struct {
		setting string
		width   int
		want    previewLayout
	}{
		{"auto", 180, layoutRight}, {"auto", 110, layoutRight}, {"auto", 109, layoutBelow},
		{"auto", 72, layoutBelow}, {"auto", 71, layoutCompact}, {"auto", 60, layoutCompact},
		{"right", 94, layoutRight}, {"right", 93, layoutBelow}, {"right", 59, layoutCompact},
		{"below", 180, layoutBelow}, {"below", 60, layoutBelow}, {"below", 59, layoutCompact},
		{"off", 180, layoutOff}, {"off", 60, layoutOff},
	} {
		if got := resolveLayout(tc.setting, tc.width); got != tc.want {
			t.Errorf("resolveLayout(%s, %d) = %v, want %v", tc.setting, tc.width, got, tc.want)
		}
	}
}

func TestPreviewSitsWhereTheWidthPutsIt(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/feature")
	r.Write(r.Slot(1), "src/retry.go", "one\ntwo\n")
	r.Git(r.Slot(1), "add", ".")
	r.Git(r.Slot(1), "commit", "-qm", "feat: retry")
	a := newTestApp(t)
	resize(t, a, 132, 36)
	readPreview(t, a)

	right := resize(t, a, 132, 36)
	if row := lines(right)[4]; !strings.Contains(row, "me/feature") || !strings.Contains(row, "│ me/feature") {
		t.Errorf("at 132 columns the preview should sit right of the list:\n%s", right)
	}

	twoColumns := resize(t, a, 100, 32)
	if !strings.Contains(twoColumns, "────") || !regexpLine(twoColumns, `^  me/feature +commits · 1 ahead of main`) {
		t.Errorf("at 100 columns the preview should sit below in two columns:\n%s", twoColumns)
	}

	oneColumn := resize(t, a, 80, 24)
	if !strings.Contains(oneColumn, "────") || regexpLine(oneColumn, `me/feature +commits`) || !strings.Contains(oneColumn, "commits · 1 ahead of main") {
		t.Errorf("at 80 columns the preview should sit below in one column:\n%s", oneColumn)
	}

	compact := resize(t, a, 60, 24)
	if strings.Contains(compact, "────") || !strings.Contains(compact, "feat: retry") || !strings.Contains(compact, "· 1 ahead") {
		t.Errorf("under 72 columns the detail lines should replace the preview:\n%s", compact)
	}

	if err := config.Set(context.Background(), r.Context.File(), config.KeyPreviewLayout, "off"); err != nil {
		t.Fatal(err)
	}
	a.cfg = reloadConfig(t, r)
	off := resize(t, a, 132, 36)
	if strings.Contains(off, "│") || strings.Contains(off, "commits ·") {
		t.Errorf("with the layout off there is no preview:\n%s", off)
	}
}

func regexpLine(frame, pattern string) bool {
	for _, line := range lines(frame) {
		if matched, _ := regexp.MatchString(pattern, line); matched {
			return true
		}
	}
	return false
}

func reloadConfig(t *testing.T, r *testrepo.Repo) *config.Config {
	t.Helper()
	cfg, err := config.Load(context.Background(), r.Context)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A local branch that is neither checked out nor parked, which the snapshot
// does not measure against the base, still previews its commits and files.
func TestPreviewShowsCommitsAndFilesOfAnIdleBranch(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/idle")
	r.Write(r.Slot(1), "src/idle.go", "one\ntwo\n")
	r.Git(r.Slot(1), "add", ".")
	r.Git(r.Slot(1), "commit", "-qm", "feat: idle work")
	r.Git(r.Slot(1), "checkout", "-q", "--detach", "origin/main")
	a := newTestApp(t)
	resize(t, a, 132, 36)
	typeText(a, "me/idle")
	if selected, ok := homeOf(a).selected(a); !ok || selected.name != "me/idle" || selected.branch.HasBase {
		t.Fatalf("selected %+v; want me/idle, unmeasured by the snapshot", selected)
	}
	if frame := assertFrame(t, a); !strings.Contains(frame, "  …") || strings.Contains(frame, "not found") {
		t.Fatalf("before the preview is read, it should say it is pending:\n%s", frame)
	}
	readPreview(t, a)
	frame := assertFrame(t, a)
	for _, want := range []string{"commits · 1 ahead of main", "feat: idle work", "files · 1 changed against main", "src/idle.go"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the preview is missing %q:\n%s", want, frame)
		}
	}
}

// A slow preview command never holds back the commits and files: they come
// as soon as git answers, and the command's output comes on its own.
func TestASlowPreviewCommandDoesNotHoldBackTheHistory(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/feature")
	r.Write(r.Slot(1), "src/retry.go", "one\n")
	r.Git(r.Slot(1), "add", ".")
	r.Git(r.Slot(1), "commit", "-qm", "feat: retry")
	release := filepath.Join(t.TempDir(), "release")
	command := `while [ ! -e '` + release + `' ]; do sleep 0.05; done; echo finished`
	if err := config.Set(context.Background(), r.Context.File(), config.KeyPreviewCommand, command); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t)
	resize(t, a, 132, 36)
	key, ok := homeOf(a).wantedPreview(a)
	if !ok {
		t.Fatal("the selection wants no preview")
	}
	arrived := make(chan tea.Msg, 2)
	for _, read := range loadPreview(a.ctx, a.repo, key) {
		go func() { arrived <- read() }()
	}

	select {
	case first := <-arrived:
		a.Update(first)
	case <-time.After(5 * time.Second):
		t.Fatal("the history waited for the preview command")
	}
	frame := assertFrame(t, a)
	if !strings.Contains(frame, "feat: retry") || !strings.Contains(frame, "src/retry.go") || strings.Contains(frame, "finished") {
		t.Fatalf("the history should show while the command runs:\n%s", frame)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	a.Update(<-arrived)
	if frame := assertFrame(t, a); !strings.Contains(frame, "finished") || !strings.Contains(frame, "feat: retry") {
		t.Fatalf("the command's output should join the history:\n%s", frame)
	}
}

func TestPreviewShowsCommitsFilesAndTheCommandsOutput(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/feature")
	r.Write(r.Slot(1), "src/retry.go", "one\ntwo\nthree\n")
	r.Git(r.Slot(1), "add", ".")
	r.Git(r.Slot(1), "commit", "-qm", "feat: retry on a transient error")
	if err := config.Set(context.Background(), r.Context.File(), config.KeyPreviewCommand, `echo "branch=$DV_BRANCH in $(basename "$DV_WORKTREE")"`); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t)
	resize(t, a, 132, 36)
	readPreview(t, a)
	frame := assertFrame(t, a)
	for _, want := range []string{
		"dev-1 · clean",
		"commits · 1 ahead of main",
		"feat: retry on a transient error",
		"files · 1 changed against main  +3 −0",
		"src/retry.go",
		"+3 −0  ++++++++++",
		"branch=me/feature in dev-1",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("the preview is missing %q:\n%s", want, frame)
		}
	}

	colored := render(a)
	hash := strings.Fields(r.Git(r.Slot(1), "log", "-1", "--format=%h"))[0]
	if !strings.Contains(colored, stHash.Render(hash)) || !strings.Contains(colored, stAdd.Render("+3")) || !strings.Contains(colored, stDel.Render(" −0")) {
		t.Error("hashes should be yellow, additions green and removals red")
	}
}

func TestPreviewWaitsForTheCursorToRestAndKeepsWhatItRead(t *testing.T) {
	r := testrepo.New(t, 3)
	for slot, branch := range map[int]string{1: "me/first", 2: "me/second"} {
		r.Checkout(slot, branch)
		r.Write(r.Slot(slot), "notes.md", branch+"\n")
		r.Git(r.Slot(slot), "add", ".")
		r.Git(r.Slot(slot), "commit", "-qm", "docs: notes for "+branch)
	}
	a := newTestApp(t)
	resize(t, a, 132, 36)
	first := homeOf(a).selectedName

	cmd := press(a, "down")
	second := homeOf(a).selectedName
	if frame := assertFrame(t, a); strings.Contains(frame, "docs: notes for "+second) || !strings.Contains(frame, "  …") {
		t.Fatalf("moving should not wait for git; the preview shows what is pending:\n%s", frame)
	}
	due, ok := find[previewDueMsg](cmd)
	if !ok {
		t.Fatal("moving did not start the wait for the cursor to rest")
	}
	_, read := a.Update(due)
	loaded, ok := find[previewLoadedMsg](read)
	if !ok {
		t.Fatal("the rested cursor did not read the preview")
	}
	a.Update(loaded)
	if frame := assertFrame(t, a); !strings.Contains(frame, "docs: notes for "+second) {
		t.Fatalf("the read preview is not shown:\n%s", frame)
	}

	press(a, "up")
	press(a, "down")
	if _, ok := find[previewDueMsg](press(a, "up")); !ok {
		t.Fatal("returning to an unread branch should wait to read it")
	}
	if homeOf(a).selectedName != first {
		t.Fatalf("selection = %q", homeOf(a).selectedName)
	}
	if cmd := press(a, "down"); cmd != nil {
		if _, waits := find[previewDueMsg](cmd); waits {
			t.Fatal("a preview already read should not be read again")
		}
	}
	if frame := assertFrame(t, a); !strings.Contains(frame, "docs: notes for "+second) {
		t.Fatalf("a preview already read should show at once:\n%s", frame)
	}

	stale := previewDueMsg{due: homeOf(a).preview.due - 1}
	if _, cmd := a.Update(stale); cmd != nil {
		if _, ok := find[previewLoadedMsg](cmd); ok {
			t.Fatal("a wait the cursor moved on from should read nothing")
		}
	}
}

// A late read for a branch the cursor left can find the preview cache full.
// Clearing it must keep the selected branch's preview, which nothing reads
// again until the cursor moves.
func TestAFullPreviewCacheKeepsTheSelectedPreview(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/one")
	r.Checkout(2, "me/two")
	a := newTestApp(t)
	home := homeOf(a)
	home.followSelection(a)
	key, ok := home.wantedPreview(a)
	if !ok || home.preview.wanted != key {
		t.Fatal("no preview wanted")
	}
	home.preview.loaded(previewLoadedMsg{key: key, history: &previewHistory{}})
	for i := len(home.preview.cache); i < previewCacheSize; i++ {
		home.preview.cache[previewKey{branch: "other", baseAhead: i}] = &previewData{}
	}

	home.update(a, previewLoadedMsg{key: previewKey{branch: "left-behind"}, history: &previewHistory{}})
	if home.preview.cache[key] == nil {
		t.Fatal("clearing the full cache dropped the selected branch's preview")
	}
	if len(home.preview.cache) != 2 {
		t.Fatalf("the cache keeps %d previews, want the selected one and the late one", len(home.preview.cache))
	}
}

func TestFocusMovesBetweenTheSearchAndTheList(t *testing.T) {
	r := testrepo.New(t, 3)
	r.Checkout(1, "me/first")
	r.Checkout(2, "me/second")
	a := newTestApp(t)
	h := homeOf(a)
	if h.focus != focusSearch {
		t.Fatal("the search should have focus when dv opens")
	}

	typeText(a, "me/j")
	if got := h.input.Value(); got != "me/j" {
		t.Fatalf("slashes and j type in the search: %q", got)
	}
	if cmd := press(a, "q"); h.input.Value() != "me/jq" {
		t.Fatalf("q types in the search: %q", h.input.Value())
	} else if _, quit := find[tea.QuitMsg](cmd); quit {
		t.Fatal("q in the search quit")
	}

	press(a, "esc")
	if h.focus != focusList || h.input.Value() != "" {
		t.Fatalf("esc in the search should clear it and focus the list: focus %v, search %q", h.focus, h.input.Value())
	}
	if frame := assertFrame(t, a); !strings.Contains(lines(frame)[2], "/ press / to search") {
		t.Errorf("the search line should say how to search again:\n%s", frame)
	}

	start := h.selectedName
	press(a, "j")
	if h.selectedName == start {
		t.Error("j should move down in the list")
	}
	press(a, "k")
	if h.selectedName != start {
		t.Error("k should move up in the list")
	}

	press(a, "/")
	if h.focus != focusSearch || h.input.Value() != "" {
		t.Fatalf("/ in the list should focus an empty search: focus %v, search %q", h.focus, h.input.Value())
	}

	press(a, "esc")
	if _, quit := find[tea.QuitMsg](press(a, "q")); !quit {
		t.Error("q in the list should quit")
	}
	if _, quit := find[tea.QuitMsg](press(a, "esc")); !quit {
		t.Error("esc in the list should quit")
	}
}

func TestPasteInTheListGoesToTheSearch(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	press(a, "esc")
	a.Update(tea.PasteMsg{Content: "me/Pasted-X"})
	h := homeOf(a)
	if h.focus != focusSearch || h.input.Value() != "me/Pasted-X" || len(a.stack) != 1 {
		t.Fatalf("focus %v, search %q, screens %d; want the paste in the search", h.focus, h.input.Value(), len(a.stack))
	}
}

func TestLowercaseLettersRunCommandsOnlyInTheList(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/feature")
	a := newTestApp(t)

	press(a, "p")
	if len(a.actions) != 0 || homeOf(a).input.Value() != "p" {
		t.Fatal("p in the search should type, not park")
	}

	press(a, "esc", "p")
	if a.working() != 1 || !parked(a.snap, "me/feature") {
		t.Fatal("p in the list should park the selected branch")
	}

	press(a, "a")
	if a.toast == nil || a.toast.text != "press / to search" {
		t.Fatalf("a letter that runs nothing should say how to search: %+v", a.toast)
	}

	press(a, "x")
	if _, ok := a.top().(*execScreen); !ok {
		t.Fatalf("x in the list opened %T, want exec", a.top())
	}
}

func TestJumpModeListsThePlacesAndGoesToMain(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/feature")
	a := newTestApp(t)
	resize(t, a, 132, 36)
	typeText(a, "feat")

	press(a, keys.Key(keymap.HomeJump))
	h := homeOf(a)
	if !h.jumping || h.input.Value() != "" {
		t.Fatalf("jump should clear the search: jumping %v, search %q", h.jumping, h.input.Value())
	}
	frame := lines(assertFrame(t, a))
	if !strings.Contains(frame[0], "dv  app  ›  jump") {
		t.Errorf("header = %q", frame[0])
	}
	if hints := strings.TrimSpace(frame[len(frame)-1]); hints != "jump to   e empty   m main   esc cancel" {
		t.Errorf("hints = %q", hints)
	}
	body := strings.Join(frame, "\n")
	for _, want := range []string{"e  empty    dev-2, a free worktree, detached at origin/main", "m  main     the main worktree, ~/root/app"} {
		if !strings.Contains(body, want) {
			t.Errorf("the preview should say where %q lands:\n%s", want, body)
		}
	}
	if strings.Contains(body, "›  now") {
		t.Errorf("jump mode clears the selection:\n%s", body)
	}

	press(a, "esc")
	if h.jumping {
		t.Fatal("esc should leave jump mode")
	}

	press(a, keys.Key(keymap.HomeJump), "M")
	if a.exit != ExitCD || a.cdTarget != r.Main {
		t.Fatalf("M in jump mode: exit %v, cd %q; want the main worktree", a.exit, a.cdTarget)
	}
}

func TestJumpToARefOpensAFreeWorktreeDetachedThere(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Git(r.Main, "push", "-q", "origin", "main:release")
	if err := config.Set(context.Background(), r.Context.File(), config.KeyJump, "e empty base\nm main main\nr release origin/release"); err != nil {
		t.Fatal(err)
	}
	r.Git(r.Main, "commit", "-q", "--allow-empty", "-m", "on release only")
	r.Git(r.Main, "push", "-q", "origin", "HEAD:release")
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeJump))
	if hints := lines(assertFrame(t, a)); !strings.Contains(hints[len(hints)-1], "r release") {
		t.Fatalf("hints = %q", hints[len(hints)-1])
	}
	cmd := press(a, "R")
	if homeOf(a).jumping || a.working() != 1 {
		t.Fatal("R should leave jump mode and open a free worktree")
	}
	done, ok := find[stepDoneMsg](cmd)
	if !ok {
		t.Fatal("the jump never finished")
	}
	a.Update(done)
	if a.exit != ExitCD || a.cdTarget != r.Slot(1) {
		t.Fatalf("exit %v, cd %q; want dev-1", a.exit, a.cdTarget)
	}
	if head, release := r.Git(r.Slot(1), "rev-parse", "HEAD"), r.Git(r.Main, "rev-parse", "origin/release"); head != release {
		t.Fatalf("dev-1 is at %s, want origin/release at %s", head, release)
	}
}

func TestJumpWithNoFreeWorktreeSaysSo(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/only")
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeJump))
	if frame := assertFrame(t, a); !strings.Contains(frame, "no free worktree for origin/main") {
		t.Errorf("the preview should say there is no free worktree:\n%s", frame)
	}
	press(a, "e")
	if a.working() != 0 || a.toast == nil || !strings.Contains(a.toast.text, "no free worktree") {
		t.Fatalf("working %d, toast %+v", a.working(), a.toast)
	}
}

func TestMovedKeysSayWhereTheirActionsWent(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	for _, key := range []string{"M", "W", "Z"} {
		a.toast = nil
		press(a, key)
		if a.toast == nil || !strings.Contains(a.toast.text, "jump places") || !strings.Contains(a.toast.text, "Park is "+keys.Key(keymap.HomePark)) {
			t.Errorf("%s: toast = %+v", key, a.toast)
		}
	}
}

// A message that only says where a key went or how to search is drawn
// quieter than news of an action, as the mockup draws it.
func TestMessagesThatReportNoActionAreQuiet(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	press(a, "M")
	if a.toast == nil || a.toast.render() != stMuted.Render(a.toast.text) {
		t.Fatalf("the moved keys' message is not muted: %+v", a.toast)
	}
	press(a, "esc", "a")
	if a.toast == nil || a.toast.text != "press / to search" || a.toast.render() != stMuted.Render(a.toast.text) {
		t.Fatalf("press / to search is not muted: %+v", a.toast)
	}
	a.notify(levelInfo, "Parked me/a")
	if a.toast.render() != "Parked me/a" {
		t.Fatalf("news of an action is drawn as %q", a.toast.render())
	}
}

func TestHelpSheetGroupsTheKeys(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeHelp))
	frame := resize(t, a, 132, 36)
	if !strings.Contains(lines(frame)[0], "dv  app  ›  help") {
		t.Errorf("header = %q", lines(frame)[0])
	}
	for _, want := range []string{"search", "list", "go to", "branch", "pool", "app", "config: pool size", "action log; u undoes an entry", "jump: then e empty, m main, in either case", "↑ ↓  tab    move"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the help sheet is missing %q:\n%s", want, frame)
		}
	}
	resize(t, a, 60, 16)
	press(a, "esc")
	if _, ok := a.top().(*homeScreen); !ok {
		t.Fatalf("esc on help left %T on top", a.top())
	}
}

func TestFrameStaysPutWhileTheListFilters(t *testing.T) {
	r := testrepo.New(t, 4)
	for slot := 1; slot <= 3; slot++ {
		r.Checkout(slot, fmt.Sprintf("me/branch-%d", slot))
	}
	a := newTestApp(t)
	for _, size := range [][2]int{{180, 40}, {132, 36}, {100, 30}, {80, 24}, {60, 20}, {40, 12}} {
		before := lines(resize(t, a, size[0], size[1]))
		typeText(a, "branch-2")
		after := lines(assertFrame(t, a))
		for _, row := range []int{0, len(before) - 1} {
			if before[row] == "" || (row == 0 && before[row] != after[row]) {
				t.Errorf("%dx%d: row %d moved: %q, then %q", size[0], size[1], row, before[row], after[row])
			}
		}
		if rule := slices.IndexFunc(before, isRule); rule != slices.IndexFunc(after, isRule) {
			t.Errorf("%dx%d: the preview moved when the list filtered", size[0], size[1])
		}
		press(a, "esc", "/")
	}
}

func isRule(line string) bool { return strings.Contains(line, "────") }

// recordingScreen is a screen that keeps every message it receives.
type recordingScreen struct {
	received    []tea.Msg
	interrupted bool
}

func (s *recordingScreen) update(_ *App, msg tea.Msg) tea.Cmd {
	s.received = append(s.received, msg)
	return nil
}
func (s *recordingScreen) view(_ *App, w, h int) string { return gutter(nil, w, h) }
func (s *recordingScreen) hints(*App) []hint            { return nil }
func (s *recordingScreen) help() []helpSection {
	return []helpSection{{"keys", []hint{{"x", "does a thing"}}}}
}

// interruptedMsg is what recordingScreen's interrupt answers with.
type interruptedMsg struct{}

func (s *recordingScreen) interrupt(*App) tea.Cmd {
	s.interrupted = true
	return func() tea.Msg { return interruptedMsg{} }
}

func TestHelpLetsTheScreenUnderItWorkOn(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	under := &recordingScreen{}
	a.push(under)
	a.openHelp()

	type progress struct{}
	a.Update(progress{})
	if !slices.ContainsFunc(under.received, func(msg tea.Msg) bool { _, ok := msg.(progress); return ok }) {
		t.Fatal("the screen under help missed a background message")
	}
	if frame := assertFrame(t, a); !strings.Contains(frame, "does a thing") {
		t.Fatalf("help should list the keys of the screen under it:\n%s", frame)
	}

	_, cmd := a.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if _, answered := find[interruptedMsg](cmd); !under.interrupted || !answered || a.top() != under {
		t.Fatal("ctrl+c on help should close it and reach the screen under it")
	}
}

// On a narrow terminal the exec screen's hints drop scrolling, editing and
// the failures filter before the way back, which never drops.
func TestExecHintsKeepTheWayBackWhenNarrow(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	screen := newExec(a)
	if hints := stripANSI(renderHints(screen.hints(a), a.w)); hints != "  enter run   tab where   ↑↓ history   esc back" {
		t.Fatalf("composing hints = %q", hints)
	}
	screen.composing = false
	screen.jobs = []*job{{label: "main", state: jobOK}}
	if hints := stripANSI(renderHints(screen.hints(a), a.w)); hints != "  ↑↓ worktree   enter zoom   r rerun failed   esc back" {
		t.Fatalf("output hints = %q", hints)
	}
}

// With nothing checked out, home says so whole at every width, wrapped
// within the list beside the preview rather than cut off at its edge.
func TestHomeSaysItIsEmptyWholeAtEveryWidth(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	want := "No branches checked out. Type or paste a branch name, or press " + keys.Key(keymap.HomeNew) + "."
	for _, size := range [][2]int{{80, 24}, {110, 30}, {132, 36}, {200, 40}} {
		screen := resize(t, a, size[0], size[1])
		var listed []string
		for _, line := range lines(screen) {
			list, _, _ := strings.Cut(line, "│")
			listed = append(listed, strings.Fields(list)...)
		}
		if flat := strings.Join(listed, " "); !strings.Contains(flat, want) {
			t.Errorf("at %d columns the list does not say %q:\n%s", size[0], want, screen)
		}
	}
}

// A help sheet of one section fills the first of its two columns rather
// than leaving it empty.
func TestOneHelpSectionFillsTheFirstColumn(t *testing.T) {
	section := helpSection{"contexts", []hint{{"j", "move down"}, {"k", "move up"}}}
	first, second := splitSections([]helpSection{section}, 40)
	if len(first) != 1 || len(second) != 0 {
		t.Fatalf("one section split into %d and %d", len(first), len(second))
	}
}
