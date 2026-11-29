package tui

import (
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// openSetUpHere builds the clone ~/code/api-gateway, not a context, opens
// the picker in it, and opens its set-up screen, planned, with the pool name
// it suggests emptied, so a test names the pool itself.
func openSetUpHere(t *testing.T) (*App, *testrepo.Repo) {
	t.Helper()
	a, clone := openSetUpHereSuggesting(t)
	a.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	planNow(t, a, nil)
	if name := a.top().(*setupScreen).pool.Value(); name != "" {
		t.Fatalf("the pool name is %q after emptying it", name)
	}
	return a, clone
}

// openSetUpHereSuggesting opens set-up for the clone ~/code/api-gateway as
// openSetUpHere does, keeping the pool name it suggests.
func openSetUpHereSuggesting(t *testing.T) (*App, *testrepo.Repo) {
	t.Helper()
	home := testrepo.Isolate(t)
	clone := testrepo.BuildClone(t, filepath.Join(home, "code"), "api-gateway", 0)
	t.Chdir(clone.Main)
	a := newTestPicker(t, config.InRepository{Main: clone.Main})
	planNow(t, a, press(a, keys.Key(keymap.PickerOpen)))
	return a, clone
}

// The pool name starts as dv init and dv clone name a pool without --pool,
// after the repository, and stays as the person edits it.
func TestSetUpStartsWithThePoolNameDvInitUses(t *testing.T) {
	a, _ := openSetUpHereSuggesting(t)
	setup := a.top().(*setupScreen)
	if name := setup.pool.Value(); name != "api-gateway-worktrees" || setup.plan.Request.PoolName != name {
		t.Fatalf("the pool name starts as %q, planned for %q; want api-gateway-worktrees", name, setup.plan.Request.PoolName)
	}
	typeAndPlan(t, a, "-x")
	if name := setup.pool.Value(); name != "api-gateway-worktrees-x" {
		t.Fatalf("after editing, the pool name is %q", name)
	}
}

// Cloning under a home directory kept in git, the set-up screen warns, with
// the directories it will make, that the clone will sit inside that
// repository, and the plan can still run.
func TestCloneSetUpWarnsUnderAnEnclosingWorkingTree(t *testing.T) {
	home := testrepo.Isolate(t)
	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", home, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v, %s", err, out)
	}
	t.Chdir(work)
	a := newTestPicker(t, config.Elsewhere{})
	p := a.top().(*pickerScreen)
	for range p.rows() {
		if p.selected().kind == rowCloneURL {
			break
		}
		press(a, "down")
	}
	planNow(t, a, press(a, keys.Key(keymap.PickerOpen)))
	setup := a.top().(*setupScreen)
	typeText(a, "https://example.com/team/web.git")
	planNow(t, a, nil)
	planNow(t, a, nil)
	screen := strings.Join(strings.Fields(assertFrame(t, a)), " ")
	if !setup.plan.Ready() || !strings.Contains(screen, "~/work is inside the git working tree "+home+", so the clone will sit inside that repository.") ||
		!strings.Contains(screen, "dv will open web") {
		t.Fatalf("ready %v, problems %+v; the screen:\n%s", setup.plan.Ready(), setup.plan.Problems, assertFrame(t, a))
	}
}

// Cloning from a URL, the pool name follows the repository the URL names
// until the person changes it.
func TestCloneSetUpNamesThePoolAfterTheURL(t *testing.T) {
	home := testrepo.Isolate(t)
	t.Chdir(home)
	a := newTestPicker(t, config.Elsewhere{})
	p := a.top().(*pickerScreen)
	for range p.rows() {
		if p.selected().kind == rowCloneURL {
			break
		}
		press(a, "down")
	}
	planNow(t, a, press(a, keys.Key(keymap.PickerOpen)))
	setup := a.top().(*setupScreen)
	typeText(a, "https://example.com/team/web.git")
	planNow(t, a, nil)
	planNow(t, a, nil)
	if name := setup.pool.Value(); name != "web-worktrees" {
		t.Fatalf("cloning web.git, the pool name is %q; want web-worktrees", name)
	}
}

// planNow hands the set-up screen the plan cmd works out, or, without one,
// a plan of its inputs as they are.
func planNow(t *testing.T, a *App, cmd tea.Cmd) {
	t.Helper()
	planned, ok := find[plannedMsg](cmd)
	if !ok {
		planned = mustFind[plannedMsg](t, a.top().(*setupScreen).planNow(a))
	}
	a.Update(planned)
}

// typeAndPlan types text into the focused field and plans the result.
func typeAndPlan(t *testing.T, a *App, text string) {
	t.Helper()
	typeText(a, text)
	planNow(t, a, nil)
}

// directoriesUnder lists every directory under dir outside git's own, so a
// test can tell that nothing moved.
func directoriesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (entry.Name() == ".git" || strings.HasSuffix(entry.Name(), ".git")) {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSetUpDrawsTheDirectoriesAsTheyWillBe(t *testing.T) {
	a, clone := openSetUpHere(t)
	before := directoriesUnder(t, clone.Dir)

	screen := assertFrame(t, a)
	for _, want := range []string{
		"Set up ~/code/api-gateway as a context.",
		"nothing changes on disk until enter",
		"template    nested   one pool directory holds the clone and its worktrees",
		"Name the pool directory to see where everything goes.",
		"├─ ‹pool name›/      new · the pool directory",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("before the pool is named, set-up does not show %q:\n%s", want, screen)
		}
	}

	typeAndPlan(t, a, "services")
	screen = assertFrame(t, a)
	for _, want := range []string{
		"~/code/",
		"├─ services/         new · the pool directory",
		"│  ├─ api-gateway/   the clone, moved from ~/code/api-gateway",
		"│  ├─ dev-1/         new worktree, detached at origin/main",
		"│  └─ dev-3/         new worktree",
		"└─ …                 everything else in ~/code stays as it is",
		"dv will open api-gateway from anywhere under ~/code/services.",
		"The clone moves out from under your shell, so dv changes into ~/code/services/api-gateway as it closes.",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("set-up does not show %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "Name the pool directory") {
		t.Errorf("the hint stayed after the pool was named:\n%s", screen)
	}

	press(a, "up", "right")
	planNow(t, a, nil)
	screen = assertFrame(t, a)
	for _, want := range []string{
		"› template    ‹ beside ›   the clone stays put, and the pool sits beside it",
		"├─ api-gateway/   the clone, where it is now",
		"dv will open api-gateway from ~/code/api-gateway, or from anywhere under ~/code/services.",
		"The clone stays where it is. dv adds the pool and its worktrees.",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("with the beside template, set-up does not show %q:\n%s", want, screen)
		}
	}

	if after := directoriesUnder(t, clone.Dir); !slices.Equal(before, after) {
		t.Fatalf("planning changed the directories:\nbefore %q\nafter  %q", before, after)
	}
	if contexts, _, _ := config.Contexts(context.Background()); len(contexts) != 0 {
		t.Fatalf("planning registered %v", contexts)
	}
}

// A problem shows under the tree, as the lines that say where dv opens the
// context from do once the plan can run, so the tree stays put while a name
// is typed.
func TestSetUpShowsProblemsUnderTheTreeWhichStaysPut(t *testing.T) {
	a, clone := openSetUpHere(t)
	if err := os.Mkdir(filepath.Join(clone.Dir, "services"), 0o755); err != nil {
		t.Fatal(err)
	}
	lineOf := func(screen, text string) int {
		t.Helper()
		for i, line := range strings.Split(screen, "\n") {
			if strings.Contains(line, text) {
				return i
			}
		}
		t.Fatalf("no line shows %q:\n%s", text, screen)
		return -1
	}
	typeAndPlan(t, a, "service")
	treeAt := lineOf(assertFrame(t, a), "~/code/")

	typeAndPlan(t, a, "s")
	screen := assertFrame(t, a)
	if got := lineOf(screen, "~/code/"); got != treeAt {
		t.Errorf("the tree moved from line %d to %d when the name had a problem:\n%s", treeAt, got, screen)
	}
	lineOf(screen, "├─ services/         already exists")
	if problem, treeEnd := lineOf(screen, "~/code/services already exists. Pick another pool name."), lineOf(screen, "└─ …"); problem < treeEnd {
		t.Fatalf("the pool name's problem should sit under the tree:\n%s", screen)
	}
}

// Enter runs nothing while the plan shown is not for what is typed, nor on
// a plan that cannot run.
func TestEnterChangesNothingWithoutAPlanThatCanRun(t *testing.T) {
	a, clone := openSetUpHere(t)
	before := directoriesUnder(t, clone.Dir)

	press(a, keys.Key(keymap.SetupSubmit))
	if a.working() != 0 || !strings.Contains(a.toast.text, "Name the pool directory") {
		t.Fatalf("enter without a pool name: working %d, message %+v", a.working(), a.toast)
	}

	typeText(a, "services")
	press(a, keys.Key(keymap.SetupSubmit))
	if a.working() != 0 || !strings.Contains(a.toast.text, "still working out where everything goes") {
		t.Fatalf("enter before the plan came: working %d, message %+v", a.working(), a.toast)
	}
	if _, onSetUp := a.top().(*setupScreen); !onSetUp {
		t.Fatalf("enter left the set-up screen for %T", a.top())
	}
	if after := directoriesUnder(t, clone.Dir); !slices.Equal(before, after) {
		t.Fatalf("enter changed the directories:\nbefore %q\nafter  %q", before, after)
	}
}

// A plan worked out for inputs typed since is never shown.
func TestAnOlderPlanNeverReplacesTheLatest(t *testing.T) {
	a, _ := openSetUpHere(t)
	setup := a.top().(*setupScreen)
	typeText(a, "old")
	older := setup.planNow(a)
	setup.changed()
	typeText(a, "-new")
	planNow(t, a, nil)
	a.Update(mustFind[plannedMsg](t, older))
	if setup.plan.Request.PoolName != "old-new" || !setup.current() {
		t.Fatalf("the plan shown is for %q", setup.plan.Request.PoolName)
	}
}

// Enter on a plan that can run goes back to the picker, which shows the
// set-up's steps as they run and then the new context.
func TestSetUpRunsThroughTheRunnerAndThePickerShowsTheContext(t *testing.T) {
	a, clone := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	cmd := press(a, keys.Key(keymap.SetupSubmit))
	if _, onPicker := a.top().(*pickerScreen); !onPicker {
		t.Fatalf("enter left %T on top, want the picker", a.top())
	}
	screen := assertFrame(t, a)
	if got := selectedLine(t, screen); !strings.HasPrefix(got, "›  api-gateway") || !strings.Contains(got, "moving the clone to services/api-gateway") {
		t.Fatalf("the set-up's row should show its first step; it is %q:\n%s", got, screen)
	}
	if strings.Contains(screen, "not a context yet") {
		t.Fatalf("the clone is still offered for set-up while it is set up:\n%s", screen)
	}
	if !strings.Contains(screen, "dv is setting api-gateway up; enter opens it once set-up finishes.") {
		t.Fatalf("the set-up's row should say enter opens it once set-up finishes:\n%s", screen)
	}

	reloadPicker(t, a, finishAction(t, a, cmd))
	moved := filepath.Join(clone.Dir, "services", "api-gateway")
	for _, made := range []string{filepath.Join(moved, ".git"), filepath.Join(clone.Dir, "services", "dev-3")} {
		if _, err := os.Stat(made); err != nil {
			t.Fatalf("set-up did not make %s: %v", made, err)
		}
	}
	if _, found, _ := config.Lookup("api-gateway"); !found {
		t.Fatal("set-up did not register the context")
	}
	screen = assertFrame(t, a)
	if got := selectedLine(t, screen); got != "›  api-gateway    ~/code/services   0 checked out · 3 free     now" {
		t.Fatalf("the new context's row = %q:\n%s", got, screen)
	}
	if !strings.Contains(screen, "Moved api-gateway to ~/code/services/api-gateway and added 3 worktrees in ~/code/services.") {
		t.Fatalf("set-up did not sum up:\n%s", screen)
	}
	if res := a.result(); res.Exit != ExitCD || res.CD != moved {
		t.Fatalf("quitting now ends with %+v, want the shell in the moved clone", res)
	}
}

// When registering fails, the clone moves back, the picker offers to set
// it up again, and the shell stays where it is.
func TestAFailedSetUpLeavesTheCloneWhereItWas(t *testing.T) {
	a, clone := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	contexts := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "dv", "contexts")
	if err := os.MkdirAll(contexts, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(contexts, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(contexts, 0o755) })

	cmd := press(a, keys.Key(keymap.SetupSubmit))
	reloadPicker(t, a, finishAction(t, a, cmd))
	if _, err := os.Stat(filepath.Join(clone.Main, ".git")); err != nil {
		t.Fatalf("the clone is not back where it was: %v", err)
	}
	screen := assertFrame(t, a)
	words := strings.Join(strings.Fields(screen), " ") // the failure wraps wherever the width puts it
	if !strings.Contains(screen, "Set-up failed: register api-gateway") || !strings.Contains(words, "clone back to ~/code/api-gateway, and nothing else changed") || selectedLine(t, screen) != "›  + set up ~/code/api-gateway as a context   not a context yet" {
		t.Fatalf("after the failure:\n%s", screen)
	}
	if res := a.result(); res.Exit != ExitQuit {
		t.Fatalf("quitting now ends with %+v, want the shell left alone", res)
	}
}

// stallGit puts a git first on the PATH that stalls the first call whose
// arguments hold match, until the test ends, and returns a file that
// appears once it stalls.
func stallGit(t *testing.T, match string) (stalled string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	mark, stalled := filepath.Join(bin, "stall"), filepath.Join(bin, "stalled")
	hold, _ := holdUntilReleased(t)
	script := "#!/bin/sh\ncase \"$*\" in *\"" + match + "\"*) if [ -f '" + mark + "' ]; then rm '" + mark + "'; touch '" + stalled + "'; " + hold + "; exit 0; fi;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mark, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return stalled
}

// waitForFile waits for path to appear.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	waitFor(t, path+" to appear", func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

// A cancel that lands while set-up plans again, in a git call whose failure
// planning passes over, never lets the clone move unregistered: the picker
// says the set-up was cancelled, claims nothing, and the clone stays.
func TestACancelledSetUpLeavesTheCloneAndClaimsNothing(t *testing.T) {
	a, clone := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	stalled := stallGit(t, "rev-parse --verify --quiet")

	cmd := press(a, keys.Key(keymap.SetupSubmit))
	waitForFile(t, stalled)
	a.interruptLeaving()
	reloadPicker(t, a, finishAction(t, a, cmd))

	if _, err := os.Stat(filepath.Join(clone.Main, ".git")); err != nil {
		t.Fatalf("the clone is not where it was: %v", err)
	}
	if _, registered, _ := config.Lookup("api-gateway"); registered {
		t.Fatal("a cancelled set-up registered the context")
	}
	screen := assertFrame(t, a)
	if !strings.Contains(screen, "Set-up failed: set-up was cancelled before the clone moved, so it stays at ~/code/api-gateway.") || strings.Contains(screen, "Moved api-gateway") {
		t.Fatalf("after the cancel:\n%s", screen)
	}
	if res := a.result(); res.Exit != ExitQuit {
		t.Fatalf("quitting now ends with %+v, want the shell left alone", res)
	}
}

// When the interface closes at once, a second ctrl+c, after a set-up
// registered the clone it moved, the shell still follows the clone, though
// the set-up's end never reached a screen.
func TestClosingAtOnceAfterSetUpRegisteredStillChangesIntoTheClone(t *testing.T) {
	a, clone := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	stalled := stallGit(t, "worktree add")
	stderr = io.Discard
	t.Cleanup(func() { stderr = os.Stderr })

	press(a, keys.Key(keymap.SetupSubmit))
	waitForFile(t, stalled)
	a.interruptLeaving()
	a.interruptLeaving()
	res, err := a.closed(nil)
	if err != nil {
		t.Fatal(err)
	}

	moved := filepath.Join(clone.Dir, "services", "api-gateway")
	if _, registered, _ := config.Lookup("api-gateway"); !registered {
		t.Fatal("the set-up did not register the context before the cancel")
	}
	if res.Exit != ExitCD || res.CD != moved {
		t.Fatalf("closing at once ended with %+v, want the shell in %s", res, moved)
	}
	if !strings.Contains(res.Note, "cancelled while adding dev-1") {
		t.Fatalf("the note does not say what the cancel left: %q", res.Note)
	}
}

// Cloning from a URL clones into the directory dv started in, and draws
// the new clone.
func TestSetUpFromAURLDrawsTheNewClone(t *testing.T) {
	home := testrepo.Isolate(t)
	code := filepath.Join(home, "code")
	if err := os.MkdirAll(code, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(code)
	a := newTestPicker(t, config.Elsewhere{})
	planNow(t, a, press(a, keys.Key(keymap.PickerOpen)))
	screen := assertFrame(t, a)
	if !strings.Contains(screen, "Clone a repository into ~/code and set it up as a context.") || !strings.Contains(screen, "Enter the URL to clone.") ||
		!strings.Contains(screen, "enter clone and set up") {
		t.Fatalf("set-up from a URL:\n%s", screen)
	}
	typeText(a, "https://example.com/team/payments.git")
	press(a, "down", "down")
	typeAndPlan(t, a, "services")
	screen = assertFrame(t, a)
	for _, want := range []string{
		"│  ├─ payments/   new clone of https://example.com/team/payments.git",
		"When the clone finishes, dv changes into ~/code/services/payments as it closes.",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("set-up from a URL does not show %q:\n%s", want, screen)
		}
	}
}

func TestSetUpFitsEveryWidth(t *testing.T) {
	a, _ := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	for _, size := range [][2]int{{60, 24}, {80, 24}, {100, 30}, {132, 36}, {180, 40}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		assertFrame(t, a)
	}
	setup := a.top().(*setupScreen)
	setup.worktrees = 9
	planNow(t, a, nil)
	if screen := assertFrame(t, a); !strings.Contains(screen, "6 more, to dev-9") {
		t.Fatalf("of nine new worktrees the tree should show three:\n%s", screen)
	}
	if setup.plan.Request.Worktrees != 9 || len(setup.plan.NewWorktrees()) != 9 {
		t.Fatalf("plan: %+v", setup.plan.Request)
	}
}

// On a narrow terminal what set-up is about stays whole: the clone's path
// keeps its line before the promise beside it, and the pool name still
// suggests a name.
func TestSetUpKeepsWhatMattersWhenNarrow(t *testing.T) {
	a, _ := openSetUpHere(t)
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	screen := assertFrame(t, a)
	for _, want := range []string{"Set up ~/code/api-gateway as a context.", "› pool name   such as services"} {
		if !strings.Contains(screen, want) {
			t.Errorf("at 60 columns set-up does not show %q:\n%s", want, screen)
		}
	}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if want := "Set up ~/code/api-gateway as a context.  nothing changes on disk until enter"; !strings.Contains(assertFrame(t, a), want) {
		t.Errorf("at 80 columns set-up does not show %q:\n%s", want, assertFrame(t, a))
	}
}

// On a short terminal the tree gives up rows of new worktrees rather than
// letting the lines under it fall off the screen.
func TestSetUpKeepsTheLinesUnderTheTreeOnAShortTerminal(t *testing.T) {
	a, _ := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 22})
	screen := assertFrame(t, a)
	for _, want := range []string{"as it closes.", "│  ├─ dev-1/", "│  └─ …              2 more, to dev-3"} {
		if !strings.Contains(screen, want) {
			t.Errorf("at 60x22 set-up does not show %q:\n%s", want, screen)
		}
	}
}

// Your own template names its file the way the screen names every path.
func TestSetUpNamesYourTemplateFileShort(t *testing.T) {
	a, _ := openSetUpHere(t)
	dir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "templates", "work")
	if err := os.WriteFile(file, []byte("main {pool}/{repo}\nroot {pool}/trees\nprefix wt-\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	press(a, keys.Key(keymap.SetupCancel))
	planNow(t, a, press(a, keys.Key(keymap.PickerOpen)))
	press(a, "up", "right", "right", "right")
	if want := "‹ work ›   yours, from " + tildify(file, os.Getenv("HOME")); !strings.Contains(assertFrame(t, a), want) {
		t.Fatalf("set-up does not show %q:\n%s", want, assertFrame(t, a))
	}
}

// A worktree outside the clone stays where it is when the clone moves, and
// set-up says so in the singular for one.
func TestSetUpSaysWhichWorktreesStayBehind(t *testing.T) {
	a, clone := openSetUpHere(t)
	clone.Git(clone.Main, "worktree", "add", "-q", "--detach", filepath.Join(clone.Dir, "elsewhere"))
	typeAndPlan(t, a, "services")
	if want := "1 worktree elsewhere stays where it is, and git worktree repair reconnects it."; !strings.Contains(assertFrame(t, a), want) {
		t.Fatalf("set-up does not say %q:\n%s", want, assertFrame(t, a))
	}
}

func TestWrapKeepsHyphenatedPathsWhole(t *testing.T) {
	got := wrap("dv will open api-gateway from ~/code/gateway/api-gateway, or from anywhere", 50)
	want := []string{"dv will open api-gateway from", "~/code/gateway/api-gateway, or from anywhere"}
	if !slices.Equal(got, want) {
		t.Errorf("wrap = %q, want %q", got, want)
	}
	if got := wrap("~/a-very-long-path-that-is-longer-than-the-line", 20); len(got) != 3 || got[0] != "~/a-very-long-path-t" {
		t.Errorf("a word longer than the line should still break: %q", got)
	}
}

// Narrow, the tree's notes take a shorter form that keeps their meaning
// rather than stop mid-word.
func TestSetUpTreeNotesStayWholeWhenNarrow(t *testing.T) {
	a, _ := openSetUpHere(t)
	typeAndPlan(t, a, "services")
	for _, columns := range []int{40, 44, 50, 60} {
		a.Update(tea.WindowSizeMsg{Width: columns, Height: 30})
		screen := assertFrame(t, a)
		if !strings.Contains(screen, "the clone, moved") && !strings.Contains(screen, "moved from ~/code/api-gateway") {
			t.Errorf("at %d columns the tree does not say the clone moves:\n%s", columns, screen)
		}
		inTree := false
		for _, line := range strings.Split(screen, "\n") {
			line = strings.TrimSpace(line)
			inTree = inTree || line == "~/code/"
			if inTree && strings.HasSuffix(line, "…") {
				t.Errorf("at %d columns a tree note is cut: %q", columns, line)
			}
			if strings.HasPrefix(line, "└─") {
				inTree = false
			}
		}
	}
}
