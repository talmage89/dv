package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// newTestPicker opens the picker as dv does from start, at 132 columns,
// with the contexts counted.
func newTestPicker(t *testing.T, start config.Location) *App {
	t.Helper()
	a, err := newPickerApp(context.Background(), start, Options{Version: "test", CanCD: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.cancel)
	a.Update(tea.WindowSizeMsg{Width: 132, Height: 36})
	countContextsNow(t, a)
	return a
}

// newTestPickerFromHome opens project's home screen and the picker over it
// with the contexts key, at 132 columns, with the contexts counted.
func newTestPickerFromHome(t *testing.T, project *testrepo.Repo) *App {
	t.Helper()
	repo, err := pool.Open(context.Background(), project.Context)
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), repo.Config, repo, Options{Version: "test", CanCD: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.cancel)
	a.Update(tea.WindowSizeMsg{Width: 132, Height: 36})
	takeCounts(t, a, press(a, keys.Key(keymap.HomeContexts)))
	return a
}

// takeCounts hands the picker the counts cmd reads, then its free counts.
func takeCounts(t *testing.T, a *App, cmd tea.Cmd) {
	t.Helper()
	_, free := a.Update(mustFind[contextsCountedMsg](t, cmd))
	a.Update(mustFind[contextsFreeCountedMsg](t, free))
}

// countContextsNow counts the picker's contexts and hands it the counts.
func countContextsNow(t *testing.T, a *App) {
	t.Helper()
	takeCounts(t, a, a.stack[a.pickerAt()].(*pickerScreen).init(a))
}

// reloadPicker hands the picker the list reload reads, then its counts.
func reloadPicker(t *testing.T, a *App, reload tea.Cmd) {
	t.Helper()
	_, count := a.Update(mustFind[contextsLoadedMsg](t, reload))
	takeCounts(t, a, count)
}

// twoContexts builds the contexts my-project, opened before, and docs-site,
// opened last, under ~/code, and a clone ~/code/api-gateway that is not a
// context, and changes into that clone. It returns my-project and the clone.
func twoContexts(t *testing.T) (project, unregistered *testrepo.Repo) {
	t.Helper()
	home := testrepo.Isolate(t)
	code := filepath.Join(home, "code")
	project = testrepo.BuildClone(t, code, "my-project", 2)
	project.Register("my-project")
	project.Checkout(1, "me/feature")
	docs := testrepo.BuildClone(t, code, "docs-site", 1)
	docs.Register("docs-site")
	for _, opened := range []*testrepo.Repo{project, docs} {
		if err := opened.Context.MarkOpened(); err != nil {
			t.Fatal(err)
		}
	}
	unregistered = testrepo.BuildClone(t, code, "api-gateway", 0)
	t.Chdir(unregistered.Main)
	return project, unregistered
}

// selectedLine returns the screen's selected row, trimmed.
func selectedLine(t *testing.T, screen string) string {
	t.Helper()
	for _, line := range strings.Split(screen, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "›") {
			return trimmed
		}
	}
	t.Fatalf("no row is selected:\n%s", screen)
	return ""
}

// lineWith returns the screen's first line holding text, trimmed.
func lineWith(t *testing.T, screen, text string) string {
	t.Helper()
	for _, line := range strings.Split(screen, "\n") {
		if strings.Contains(line, text) {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("no line holds %q:\n%s", text, screen)
	return ""
}

func TestPickerListsContextsMostRecentlyOpenedFirst(t *testing.T) {
	twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	screen := assertFrame(t, a)

	docs, project := strings.Index(screen, "docs-site "), strings.Index(screen, "my-project ")
	if docs < 0 || project < 0 || docs > project {
		t.Fatalf("docs-site, opened last, should come first:\n%s", screen)
	}
	if got := lineWith(t, screen, "my-project "); got != "my-project     ~/code/my-project-worktrees   1 checked out · 1 free     now" {
		t.Errorf("my-project's row = %q", got)
	}
	if got := lineWith(t, screen, "dv  ›"); !strings.HasPrefix(got, "dv  ›  contexts   ") || !strings.HasSuffix(got, "   2 contexts") {
		t.Errorf("header = %q", got)
	}
	for _, want := range []string{"contexts, most recently opened first", "+ clone a repository from a URL", "+ set up a clone already on disk", "esc quit"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the picker does not say %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "not a context yet") {
		t.Errorf("outside every clone, the picker offers to set up a clone:\n%s", screen)
	}
	if want := "main clone ~/code/docs-site  ·  template beside  ·  base origin/main"; !strings.Contains(screen, want) {
		t.Errorf("the selected context's detail does not say %q:\n%s", want, screen)
	}
	if want := "dv opens docs-site from ~/code/docs-site, or from anywhere under ~/code/docs-site-worktrees."; !strings.Contains(screen, want) {
		t.Errorf("the selected context's detail does not say %q:\n%s", want, screen)
	}
}

// The picker's header is drawn as home's is: a breadcrumb, then what fits
// of its summary four cells clear of it, which drops whole before the
// breadcrumb loses a cell.
func TestThePickerHeaderIsDrawnAsHomesIs(t *testing.T) {
	twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	for _, test := range []struct {
		width int
		want  string
	}{
		{132, "  dv  ›  contexts" + strings.Repeat(" ", 132-4-width("dv  ›  contexts")-width("2 contexts")) + "2 contexts  "},
		{29, "  dv  ›  contexts" + strings.Repeat(" ", 29-4-width("dv  ›  contexts")) + "  "},
	} {
		if got := stripANSI(a.renderHeader(test.width)); got != test.want {
			t.Errorf("at %d columns the header is %q, want %q", test.width, got, test.want)
		}
	}
}

// The picker starts from home's constructor: dark until the terminal says
// otherwise, following its answer, and showing the upgrade notice over the
// list until a key closes it.
func TestThePickerStartsAsHomeDoes(t *testing.T) {
	twoContexts(t)
	a, err := newPickerApp(context.Background(), config.Elsewhere{}, Options{Version: "test", CanCD: true, Notice: []string{"dv moved its settings"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.cancel)
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if !a.darkBackground {
		t.Error("the picker does not take the background for dark before the terminal answers")
	}
	asks := false
	for _, cmd := range a.Init()().(tea.BatchMsg) {
		asks = asks || reflect.ValueOf(cmd).Pointer() == reflect.ValueOf(tea.RequestBackgroundColor).Pointer()
	}
	if !asks {
		t.Error("the picker does not ask the terminal for its background color")
	}
	if _, ok := a.top().(*noticeScreen); !ok {
		t.Fatalf("the picker opens on %T, want the upgrade notice", a.top())
	}
	if screen := assertFrame(t, a); !strings.Contains(screen, "dv moved its settings") || !strings.Contains(lineWith(t, screen, "dv  ›"), "upgrade") {
		t.Fatalf("the notice does not show over the picker:\n%s", screen)
	}
	a.Update(tea.BackgroundColorMsg{Color: color.White})
	if a.darkBackground {
		t.Error("the picker kept a dark background after the terminal said it is light")
	}
	press(a, "x")
	if _, ok := a.top().(*pickerScreen); !ok {
		t.Fatalf("a key on the notice left %T on top, want the picker", a.top())
	}
}

// The counts come from the background, so the list shows before them: the
// checked-out counts first, from git worktree list, then the free ones, by
// the home screen's rule, which counts no worktree with changes.
func TestPickerCountsInTheBackground(t *testing.T) {
	project, _ := twoContexts(t)
	project.Write(project.Slot(2), "untracked.txt", "a change\n")
	a, err := newPickerApp(context.Background(), config.Elsewhere{}, Options{Version: "test", CanCD: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.cancel)
	a.Update(tea.WindowSizeMsg{Width: 132, Height: 36})
	counting := a.stack[0].(*pickerScreen).init(a)
	if screen := assertFrame(t, a); strings.Contains(screen, "checked out") || !strings.Contains(screen, "checking worktrees") {
		t.Fatalf("before the counts come, the picker should list the contexts and say it is checking:\n%s", screen)
	}
	_, countingFree := a.Update(mustFind[contextsCountedMsg](t, counting))
	if screen := assertFrame(t, a); !strings.Contains(lineWith(t, screen, "my-project "), "1 checked out  ") || strings.Contains(screen, "free") || !strings.Contains(screen, "checking worktrees") {
		t.Fatalf("before the free counts come, the picker should show the checked-out counts alone:\n%s", screen)
	}
	a.Update(mustFind[contextsFreeCountedMsg](t, countingFree))
	screen := assertFrame(t, a)
	if !strings.Contains(lineWith(t, screen, "my-project "), "1 checked out · 0 free") || !strings.Contains(lineWith(t, screen, "docs-site "), "0 checked out · 1 free") || strings.Contains(screen, "checking worktrees") {
		t.Fatalf("the counts did not show, or counted a worktree with changes as free:\n%s", screen)
	}
}

func TestPickerOffersToSetUpTheCloneDvStartedIn(t *testing.T) {
	_, unregistered := twoContexts(t)
	a := newTestPicker(t, config.InRepository{Main: unregistered.Main})
	screen := assertFrame(t, a)
	first := selectedLine(t, screen)
	if first != "›  + set up ~/code/api-gateway as a context   not a context yet" {
		t.Fatalf("the first row, selected, should offer set-up; it is %q:\n%s", first, screen)
	}
	for _, want := range []string{"This directory is a git clone that dv does not manage yet.", "Enter shows the directories as they will be before anything changes."} {
		if !strings.Contains(screen, want) {
			t.Errorf("the detail does not say %q:\n%s", want, screen)
		}
	}
	press(a, keys.Key(keymap.PickerOpen))
	if setup, ok := a.top().(*setupScreen); !ok || setup.origin != (setUpHere{clone: unregistered.Main}) {
		t.Fatalf("enter opened %#v, want the set-up screen for the clone", a.top())
	}
}

// Opening a context shows its home screen in the same interface, which
// goes on to read its pool.
func TestPickerOpensTheChosenContext(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	press(a, "down")
	cmd := press(a, keys.Key(keymap.PickerOpen))
	if _, quits := find[tea.QuitMsg](cmd); quits {
		t.Fatal("opening a context ended the interface")
	}
	if _, home := a.top().(*homeScreen); !home || len(a.stack) != 1 || !a.inContext() || a.repo.Name() != project.Context.Name() {
		t.Fatalf("after opening my-project the screens are %#v, open on %v", a.stack, a.repo)
	}
	if _, reads := find[statusMsg](cmd); !reads {
		t.Fatal("the context opened without reading its worktrees' statuses")
	}
	screen := assertFrame(t, a)
	if !strings.Contains(lines(screen)[0], "my-project") || !strings.Contains(screen, "me/feature") {
		t.Fatalf("my-project's home screen does not show:\n%s", screen)
	}
}

// Enter on a context whose main clone is gone keeps the picker open and
// says where dv expected the clone and how to forget the context.
func TestOpeningAContextWhoseCloneIsMissingSaysSo(t *testing.T) {
	project, _ := twoContexts(t)
	if err := os.Rename(project.Main, project.Main+"-moved"); err != nil {
		t.Fatal(err)
	}
	a := newTestPicker(t, config.Elsewhere{})
	press(a, "down")
	if got := selectedLine(t, assertFrame(t, a)); !strings.HasPrefix(got, "›  my-project") {
		t.Fatalf("selected %q", got)
	}
	cmd := press(a, keys.Key(keymap.PickerOpen))
	if _, quits := find[tea.QuitMsg](cmd); quits || a.inContext() {
		t.Fatal("opening a context without its clone closed the picker")
	}
	want := "my-project cannot open: its main clone is missing from ~/code/my-project. Put the clone back there, or " +
		keys.Key(keymap.PickerForget) + " forgets my-project."
	if a.toast.text != want {
		t.Fatalf("toast = %q, want %q", a.toast.text, want)
	}
	// At any width the lines under the list say it whole.
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	screen := assertFrame(t, a)
	if flat := strings.Join(strings.Fields(screen), " "); !strings.Contains(flat, want) {
		t.Fatalf("at 60 columns the lines under the list do not say %q:\n%s", want, screen)
	}
}

// Opened from a context's home screen, the picker starts on that context
// and esc goes back to it, still open as it was; started outside every
// context, esc quits.
func TestPickerEscGoesBackToHomeOrQuits(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	home, repo := a.stack[0], a.repo
	screen := assertFrame(t, a)
	if got := selectedLine(t, screen); !strings.HasPrefix(got, "›  my-project") {
		t.Fatalf("the picker should start on the context it came from; the selected row is %q", got)
	}
	if !strings.Contains(screen, "esc back") || !strings.HasPrefix(strings.TrimSpace(lines(screen)[0]), "dv  ›  contexts") {
		t.Fatalf("the picker over home should say where it is and offer going back:\n%s", screen)
	}
	cmd := press(a, keys.Key(keymap.PickerBack))
	if _, quits := find[tea.QuitMsg](cmd); quits || a.top() != home || a.repo != repo {
		t.Fatalf("esc from the picker over home should return to the same home screen and context; the top is %#v", a.top())
	}

	outside := newTestPicker(t, config.Elsewhere{})
	cmd = press(outside, keys.Key(keymap.PickerBack))
	if _, quits := find[tea.QuitMsg](cmd); !quits || outside.result().Exit != ExitQuit {
		t.Fatalf("esc outside every context should quit; it ended with %+v", outside.result())
	}
}

func TestForgettingAContextAsksAndLeavesItsDirectories(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)

	press(a, keys.Key(keymap.PickerForget))
	prompt := assertFrame(t, a)
	if flat := strings.Join(strings.Fields(strings.ReplaceAll(prompt, "│", "")), " "); !strings.Contains(flat, "dv deletes this context's settings, its env suffix, its action log and its exec history") ||
		!strings.Contains(flat, "Its clone and worktrees stay where they are") {
		t.Fatalf("the prompt should say the directories stay:\n%s", prompt)
	}
	press(a, keys.Key(keymap.ModalNo))
	if _, found, _ := config.Lookup("my-project"); !found {
		t.Fatal("cancelling the prompt forgot the context")
	}

	press(a, keys.Key(keymap.PickerForget))
	cmd := press(a, keys.Key(keymap.ModalYes))
	reloadPicker(t, a, finishAction(t, a, cmd))

	if _, found, _ := config.Lookup("my-project"); found {
		t.Fatal("the context is still registered")
	}
	for _, kept := range []string{project.Main, project.Slot(1), project.Slot(2)} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("forgetting removed %s: %v", kept, err)
		}
	}
	screen := assertFrame(t, a)
	if strings.Contains(screen, "my-project ") || !strings.Contains(screen, "Forgot my-project. Its clone and worktrees are still on disk.") {
		t.Fatalf("after forgetting:\n%s", screen)
	}
	// The context the picker came from is gone, so esc quits.
	if !strings.Contains(screen, "esc quit") {
		t.Fatalf("with its context forgotten, esc should quit:\n%s", screen)
	}
}

// Forgetting the context open under the picker closes it, so setting it
// up again opens it fresh, with the settings on disk.
func TestForgettingTheOpenContextClosesIt(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	forgotten := a.repo
	staleRead := a.reloadSnapshot()

	press(a, keys.Key(keymap.PickerForget))
	reloadPicker(t, a, finishAction(t, a, press(a, keys.Key(keymap.ModalYes))))
	if a.inContext() || len(a.stack) != 1 || a.top() != a.stack[a.pickerAt()] {
		t.Fatalf("the forgotten context is still open (%v) with %d screens; want the picker alone", a.inContext(), len(a.stack))
	}
	// A read of the closed context, which closing cancelled, is dropped.
	a.Update(staleRead())
	if message, showing := a.message(); showing && message.level == levelError {
		t.Fatalf("a read of the closed context reached the picker: %q", message.text)
	}
	if out := assertFrame(t, a); !strings.HasPrefix(strings.TrimSpace(lines(out)[0]), "dv  ›  contexts") {
		t.Fatalf("the header still names the forgotten context:\n%s", out)
	}

	project.Register("my-project")
	if err := config.Set(context.Background(), project.Context.File(), config.KeySyncEnv, "true"); err != nil {
		t.Fatal(err)
	}
	openContext(a, project.Context)
	if a.repo == forgotten || !a.repo.Config.Bool(config.KeySyncEnv) {
		t.Fatalf("setting my-project up again kept the forgotten one open (same repository %v, syncEnv %v)", a.repo == forgotten, a.repo.Config.Bool(config.KeySyncEnv))
	}
}

// A context forgotten while an action still works in it closes once that
// action ends; set up again meanwhile, it opens fresh then.
func TestAForgottenContextClosesOnceItsActionsEnd(t *testing.T) {
	for _, setUpAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("set up again %v", setUpAgain), func(t *testing.T) {
			project, _ := twoContexts(t)
			a := newTestPickerFromHome(t, project)
			forgotten := a.repo
			release := make(chan struct{})
			working := a.runOp(action{label: "waiting", steps: []step{{work: func(context.Context) opResult {
				<-release
				return opResult{}
			}}}})

			press(a, keys.Key(keymap.PickerForget))
			reloadPicker(t, a, finishAction(t, a, press(a, keys.Key(keymap.ModalYes))))
			if !a.inContext() {
				t.Fatal("the forgotten context closed while an action still worked in it")
			}
			if setUpAgain {
				openContext(a, project.Register("my-project"))
			}
			close(release)
			runToRest(t, a, finishAction(t, a, working))
			switch {
			case setUpAgain && (!a.inContext() || a.repo == forgotten):
				t.Fatalf("set up again, my-project opened %v, the forgotten repository %v", a.inContext(), a.repo == forgotten)
			case !setUpAgain && (a.inContext() || len(a.stack) != 1):
				t.Fatalf("once the action ended, the forgotten context is still open (%v) with %d screens", a.inContext(), len(a.stack))
			}
		})
	}
}

// The picker offers forgetting only on a row that is a context.
func TestThePickerOffersForgetOnlyOnAContext(t *testing.T) {
	_, unregistered := twoContexts(t)
	a := newTestPicker(t, config.InRepository{Main: unregistered.Main})
	p := a.top().(*pickerScreen)
	forget := keys.Key(keymap.PickerForget) + " forget"
	for range p.rows() {
		row := p.selected()
		hints := stripANSI(renderHints(a.hints(), 120))
		if offered := strings.Contains(hints, forget); offered != (row.kind == rowContext) {
			t.Errorf("on %s the hints are %q", row.key(), hints)
		}
		press(a, keys.Key(keymap.ListDown))
	}
}

// Opened from a context's home, the picker clones beside that context's pool
// directory, not into the clone dv happens to run in.
func TestThePickerFromHomeClonesBesideThePoolDirectory(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	p := a.top().(*pickerScreen)
	for range p.rows() {
		if p.selected().kind == rowCloneURL {
			break
		}
		press(a, "down")
	}
	want := filepath.Dir(project.Root)
	if screen := assertFrame(t, a); !strings.Contains(screen, "Clones into "+tildify(want, a.home)+", then sets") {
		t.Fatalf("the clone row should clone into %s:\n%s", want, screen)
	}
	press(a, keys.Key(keymap.PickerOpen))
	setup, ok := a.top().(*setupScreen)
	if !ok || setup.origin != (cloneFromURL{into: want}) {
		t.Fatalf("the set-up screen clones from %+v, want into %s", a.top(), want)
	}
}

func TestPickerFitsEveryWidth(t *testing.T) {
	_, unregistered := twoContexts(t)
	a := newTestPicker(t, config.InRepository{Main: unregistered.Main})
	for _, size := range [][2]int{{60, 24}, {80, 24}, {100, 30}, {132, 36}, {180, 40}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for range 5 {
			assertFrame(t, a)
			press(a, "down")
		}
		press(a, "up", "up", "up", "up", "up")
	}
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	if screen := assertFrame(t, a); strings.Contains(screen, "~/code/my-project-worktrees") {
		t.Errorf("at 60 columns the pool column should give way:\n%s", screen)
	}
}

// Quitting after a set-up moved the clone out from under the shell ends
// in the clone's new place, from the picker or from a context opened since.
func TestAQuitAfterSetUpChangesIntoTheMovedClone(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	a.changeInto = "/moved/clone"
	if res := a.result(); res.Exit != ExitCD || res.CD != "/moved/clone" {
		t.Fatalf("quitting ended with %+v", res)
	}
	openContext(a, project.Context)
	if res := a.result(); !a.inContext() || res.Exit != ExitCD || res.CD != "/moved/clone" {
		t.Fatalf("quitting from the context opened since ended with %+v", res)
	}
}

// The picker and a context's home screen are screens of one program: a key
// opens the context chosen, the contexts key and esc go to the picker and
// back, and none of it clears the screen or leaves the alternate screen to
// draw it again.
func TestThePickerAndHomeAreOneProgram(t *testing.T) {
	twoContexts(t)
	input, keyboard := io.Pipe()
	t.Cleanup(func() { _ = keyboard.Close() })
	output := &screenOutput{}
	ended := make(chan Result, 1)
	go func() {
		res, err := RunPicker(context.Background(), config.Elsewhere{}, Options{Version: "test", CanCD: true},
			tea.WithInput(input), tea.WithOutput(output), tea.WithWindowSize(100, 30))
		if err != nil {
			t.Error(err)
		}
		ended <- res
	}()
	typeKeys := func(text string) {
		time.Sleep(300 * time.Millisecond)
		_, _ = keyboard.Write([]byte(text))
	}
	waitFor(t, "the picker", func() bool { return output.shows("2 contexts") })
	output.mutex.Lock()
	opened := output.drawn.Len()
	output.mutex.Unlock()

	typeKeys("j")
	typeKeys("\r")
	waitFor(t, "my-project's home screen", func() bool { return output.shows("me/feature") })
	typeKeys(keys.Key(keymap.HomeContexts))
	waitFor(t, "the picker over home", func() bool { return strings.Contains(stripANSI(output.drawnSince(opened)), "2 contexts") })
	output.mutex.Lock()
	overHome := output.drawn.Len()
	output.mutex.Unlock()
	typeKeys("\x1b")
	waitFor(t, "my-project's home screen again", func() bool { return strings.Contains(stripANSI(output.drawnSince(overHome)), "me/feature") })
	switched := output.drawnSince(opened)
	for _, redraw := range []string{"\x1b[2J", "\x1b[?1049l", "\x1b[?1049h"} {
		if strings.Contains(switched, redraw) {
			t.Errorf("moving between the picker and home drew %q, a redraw from scratch", redraw)
		}
	}

	typeKeys("\x03")
	select {
	case res := <-ended:
		if res.Exit != ExitQuit {
			t.Fatalf("ctrl+c ended with %+v, want a quit", res)
		}
	case <-time.After(time.Minute):
		t.Fatal("the interface did not end")
	}
}

// Opened from a context's home screen, the picker starts on that context
// and moves off it like any list.
func TestThePickerFromHomeMovesOffTheContextItCameFrom(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	if got := selectedLine(t, assertFrame(t, a)); !strings.HasPrefix(got, "›  my-project") {
		t.Fatalf("the picker opened on %q", got)
	}
	press(a, "up")
	if got := selectedLine(t, assertFrame(t, a)); !strings.HasPrefix(got, "›  docs-site") {
		t.Fatalf("up selected %q", got)
	}
	press(a, "down", "down")
	if got := selectedLine(t, assertFrame(t, a)); !strings.HasPrefix(got, "›  + clone a repository from a URL") {
		t.Fatalf("down twice selected %q", got)
	}
	press(a, "up", "up")
	if got := selectedLine(t, assertFrame(t, a)); !strings.HasPrefix(got, "›  docs-site") {
		t.Fatalf("up twice more selected %q", got)
	}
}

// On a narrow terminal the picker leaves out what does not fit whole rather
// than cutting it off: the note on the set-up row, and the base in the
// detail line.
func TestThePickerLeavesOutWhatDoesNotFitWhole(t *testing.T) {
	_, clone := twoContexts(t)
	a := newTestPicker(t, config.InRepository{Main: clone.Main})
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	if got := lineWith(t, assertFrame(t, a), "+ set up"); got != "›  + set up ~/code/api-gateway as a context" {
		t.Errorf("at 60 columns the set-up row = %q", got)
	}
	press(a, "down")
	if got := lineWith(t, assertFrame(t, a), "main clone"); got != "main clone ~/code/docs-site  ·  template beside" {
		t.Errorf("at 60 columns the detail line = %q", got)
	}
}

// Narrow, the picker's counts shorten as the home screen's do, and never
// stop mid-word.
func TestThePickerShortensItsCountsWhenNarrow(t *testing.T) {
	twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	for columns, want := range map[int]string{60: "my-project 1 checked out · 1 free now", 44: "my-project 1 out · 1 free now", 40: "my-project 1 free now"} {
		a.Update(tea.WindowSizeMsg{Width: columns, Height: 24})
		row := strings.Join(strings.Fields(lineWith(t, assertFrame(t, a), "my-project")), " ")
		if row != want {
			t.Errorf("at %d columns my-project's row = %q, want %q", columns, row, want)
		}
	}
}

// The lines under the list wrap without splitting a word or a path at any
// width: every word they show is a whole word of what they say, unless that
// word is wider than a line, and none is cut short.
func TestThePickerDetailLinesKeepWordsWhole(t *testing.T) {
	_, unregistered := twoContexts(t)
	docs := filepath.Join(filepath.Dir(unregistered.Main), "docs-site")
	if err := os.Rename(docs, docs+"-away"); err != nil {
		t.Fatal(err)
	}
	a := newTestPicker(t, config.InRepository{Main: unregistered.Main})
	p := a.top().(*pickerScreen)
	for _, row := range p.rows() {
		words := strings.Fields(ansi.Strip(strings.Join(p.detail(a, row, 1000), " ")))
		for columns := 24; columns <= 80; columns++ {
			lines := p.detail(a, row, columns)
			for _, line := range lines {
				plain := ansi.Strip(line)
				if width(plain) > columns {
					t.Fatalf("at %d columns, a line under %s is %d wide: %q", columns, row.key(), width(plain), plain)
				}
				for _, shown := range strings.Fields(plain) {
					tooWide := slices.ContainsFunc(words, func(word string) bool { return width(word) > columns && strings.Contains(word, shown) })
					if !slices.Contains(words, shown) && !tooWide {
						t.Errorf("at %d columns, the lines under %s show %q, part of a word:\n%s", columns, row.key(), shown, ansi.Strip(strings.Join(lines, "\n")))
					}
				}
			}
		}
	}
}

// Opening another context while an action works in the open one waits for
// it, as quitting does, and says so; then the other context opens, with no
// message carried over from the one it left.
func TestOpeningAnotherContextWaitsForTheActionsOfTheOpenOne(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	release := make(chan struct{})
	cmd := a.runOp(action{label: "parking me/feature", steps: []step{{
		row:  "me/feature",
		verb: "parking",
		work: func(context.Context) opResult { <-release; return opResult{toast: "Parked me/feature"} },
	}}})

	press(a, "up")
	press(a, keys.Key(keymap.PickerOpen))
	if !a.leaving || a.repo.Name() != "my-project" {
		t.Fatalf("docs-site opened while my-project's action worked (leaving %v)", a.leaving)
	}
	if screen := assertFrame(t, a); !strings.Contains(screen, "Opening docs-site after parking me/feature · ctrl+c cancels it") {
		t.Fatalf("the screen does not say what opening docs-site waits for:\n%s", screen)
	}
	press(a, "j")
	if _, picking := a.top().(*pickerScreen); !picking {
		t.Fatal("a key other than ctrl+c acted while dv waited to open docs-site")
	}

	close(release)
	finishAction(t, a, cmd)
	if _, home := a.top().(*homeScreen); !home || a.leaving || a.repo.Name() != "docs-site" {
		t.Fatalf("once the action ended, the screens are %#v on %v, leaving %v; want docs-site's home", a.stack, a.repo, a.leaving)
	}
	if a.toast != nil {
		t.Fatalf("my-project's message carried over to docs-site: %+v", a.toast)
	}
}

// A message shown in one context never carries over to the next one opened.
func TestAMessageDoesNotCarryOverASwitch(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	a.notify(levelInfo, "Parked me/feature")
	press(a, "up")
	press(a, keys.Key(keymap.PickerOpen))
	if a.repo.Name() != "docs-site" || a.toast != nil {
		t.Fatalf("open on %v with message %+v; want docs-site with none", a.repo.Name(), a.toast)
	}
}

// A failure that arrives while opening another context waits reaches the
// next context's message line, named with the context it came from; were
// the interface to close first, it would print on stderr, as quitting does.
func TestAFailureWhileASwitchWaitsReachesTheNextScreen(t *testing.T) {
	for _, quits := range []bool{false, true} {
		t.Run(fmt.Sprintf("quits %v", quits), func(t *testing.T) {
			project, _ := twoContexts(t)
			a := newTestPickerFromHome(t, project)
			failing, lasting := make(chan struct{}), make(chan struct{})
			failed := a.runOp(action{label: "parking me/feature", steps: []step{{
				row:  "me/feature",
				verb: "parking",
				work: func(context.Context) opResult {
					<-failing
					return opResult{err: errors.New("cancelled parking me/feature: dev-1 still holds it")}
				},
			}}})
			lasted := a.runOp(action{label: "detaching me/other", steps: []step{{
				row:  "me/other",
				verb: "detaching",
				work: func(context.Context) opResult { <-lasting; return opResult{} },
			}}})

			press(a, "up")
			press(a, keys.Key(keymap.PickerOpen))
			close(failing)
			finishAction(t, a, failed)
			if quits {
				a.Update(quitHeldMsg{})
			}
			close(lasting)
			finishAction(t, a, lasted)

			want := "my-project: cancelled parking me/feature: dev-1 still holds it"
			if quits {
				if res, err := a.closed(nil); err != nil || !strings.Contains(res.Note, "cancelled parking me/feature: dev-1 still holds it") {
					t.Fatalf("quitting instead ended with %+v, %v; want the failure for stderr", res, err)
				}
				return
			}
			if a.repo.Name() != "docs-site" || a.toast == nil || a.toast.text != want {
				t.Fatalf("open on %v with message %+v; want docs-site saying %q", a.repo.Name(), a.toast, want)
			}
		})
	}
}

// Closing a context ends its background reads, and what one of them reports
// afterwards never reaches the context opened since.
func TestAClosedContextsBackgroundReportsAreDropped(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	background := a.background
	stale := a.reloadSnapshot()()

	press(a, "up")
	press(a, keys.Key(keymap.PickerOpen))
	if a.repo.Name() != "docs-site" {
		t.Fatalf("open on %v, want docs-site", a.repo)
	}
	if background.Err() == nil {
		t.Error("my-project's background reads go on after it closed")
	}
	docs := a.observed.snap
	a.Update(stale)
	if a.observed.snap != docs {
		t.Fatalf("my-project's snapshot replaced docs-site's: main %s", a.observed.snap.Main.Path)
	}
}

// A step that would open a worktree finishes without opening it once the
// picker is open over home: the person has moved on. Its message still says
// what it did.
func TestAStepOpensNoWorktreeWhileThePickerIsOpen(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	cmd := a.runOp(action{label: "checking out me/feature", steps: []step{{
		row:  "me/feature",
		verb: "checking out",
		work: func(context.Context) opResult { return opResult{cd: project.Slot(1), toast: "Checked out me/feature"} },
	}}})
	if quit, quits := find[tea.QuitMsg](finishAction(t, a, cmd)); quits || a.cdTarget != "" {
		t.Fatalf("the step opened %q from the picker (%v)", a.cdTarget, quit)
	}
	if a.toast == nil || a.toast.text != "Checked out me/feature" {
		t.Fatalf("the step's message = %+v", a.toast)
	}
}

// A settings change saved for a context that has closed since is written,
// and said, but never applied to the context open now.
func TestASettingsChangeForAClosedContextIsNotApplied(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPickerFromHome(t, project)
	saved := configSavedMsg{context: a.repo.Context, repo: a.repo, snap: a.snap, toast: "Saved prefix"}

	press(a, "up")
	press(a, keys.Key(keymap.PickerOpen))
	docs := a.repo
	a.Update(saved)
	if a.repo != docs || a.cfg != docs.Config {
		t.Fatalf("my-project's settings took over docs-site: open on %v", a.repo)
	}
	if a.toast == nil || a.toast.text != "Saved prefix" {
		t.Fatalf("the save was not said: %+v", a.toast)
	}
}
