package tui

import (
	"context"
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

// countContextsNow counts the picker's contexts and hands it the counts.
func countContextsNow(t *testing.T, a *App) {
	t.Helper()
	a.Update(mustFind[contextsCountedMsg](t, a.stack[0].(*pickerScreen).init(a)))
}

// reloadPicker hands the picker the list reload reads, then its counts.
func reloadPicker(t *testing.T, a *App, reload tea.Cmd) {
	t.Helper()
	_, count := a.Update(mustFind[contextsLoadedMsg](t, reload))
	a.Update(mustFind[contextsCountedMsg](t, count))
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

// The counts come from the background, so the list shows before them.
func TestPickerCountsInTheBackground(t *testing.T) {
	twoContexts(t)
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
	a.Update(mustFind[contextsCountedMsg](t, counting))
	if screen := assertFrame(t, a); !strings.Contains(screen, "1 checked out · 1 free") || strings.Contains(screen, "checking worktrees") {
		t.Fatalf("the counts did not show:\n%s", screen)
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

func TestPickerOpensTheChosenContext(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	press(a, "down")
	cmd := press(a, keys.Key(keymap.PickerOpen))
	if _, quits := find[tea.QuitMsg](cmd); !quits {
		t.Fatal("opening a context did not end the picker")
	}
	res := a.result()
	if res.Exit != ExitOpen || res.Context.Name() != project.Context.Name() {
		t.Fatalf("result = %+v, want my-project opened", res)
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
	if _, quits := find[tea.QuitMsg](cmd); quits || a.result().Exit == ExitOpen {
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
// and esc goes back to it; started outside every context, esc quits.
func TestPickerEscGoesBackToHomeOrQuits(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.InContext{Context: project.Context})
	screen := assertFrame(t, a)
	if got := selectedLine(t, screen); !strings.HasPrefix(got, "›  my-project") {
		t.Fatalf("the picker should start on the context it came from; the selected row is %q", got)
	}
	if !strings.Contains(screen, "esc back") {
		t.Fatalf("hints should offer going back:\n%s", screen)
	}
	press(a, keys.Key(keymap.PickerBack))
	if res := a.result(); res.Exit != ExitOpen || res.Context.Name() != "my-project" {
		t.Fatalf("esc from home ended with %+v, want my-project's home again", res)
	}

	outside := newTestPicker(t, config.Elsewhere{})
	cmd := press(outside, keys.Key(keymap.PickerBack))
	if _, quits := find[tea.QuitMsg](cmd); !quits || outside.result().Exit != ExitQuit {
		t.Fatalf("esc outside every context should quit; it ended with %+v", outside.result())
	}
}

func TestForgettingAContextAsksAndLeavesItsDirectories(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.InContext{Context: project.Context})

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
// in the clone's new place; opening a context carries that along.
func TestAQuitAfterSetUpChangesIntoTheMovedClone(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.Elsewhere{})
	a.changeInto = "/moved/clone"
	if res := a.result(); res.Exit != ExitCD || res.CD != "/moved/clone" {
		t.Fatalf("quitting ended with %+v", res)
	}
	openContext(a, project.Context)
	if res := a.result(); res.Exit != ExitOpen || res.ChangeInto != "/moved/clone" {
		t.Fatalf("opening a context ended with %+v", res)
	}
}

// The picker runs as a program of its own: a key opens the context chosen,
// and esc outside every context quits.
func TestRunPickerEndsWithTheChoice(t *testing.T) {
	project, _ := twoContexts(t)
	run := func(keys string) Result {
		t.Helper()
		input, keyboard := io.Pipe()
		t.Cleanup(func() { _ = keyboard.Close() })
		ended := make(chan Result, 1)
		go func() {
			res, err := RunPicker(context.Background(), config.Elsewhere{}, Options{Version: "test", CanCD: true},
				tea.WithInput(input), tea.WithOutput(io.Discard), tea.WithWindowSize(100, 30))
			if err != nil {
				t.Error(err)
			}
			ended <- res
		}()
		time.Sleep(300 * time.Millisecond)
		_, _ = keyboard.Write([]byte(keys))
		select {
		case res := <-ended:
			return res
		case <-time.After(10 * time.Second):
			t.Fatal("the picker did not end")
			return Result{}
		}
	}
	if res := run("j\r"); res.Exit != ExitOpen || res.Context.Name() != project.Context.Name() {
		t.Fatalf("j and enter ended with %+v, want my-project opened", res)
	}
	if res := run("q"); res.Exit != ExitQuit {
		t.Fatalf("q ended with %+v, want a quit", res)
	}
}

// Opened from a context's home screen, the picker starts on that context
// and moves off it like any list.
func TestThePickerFromHomeMovesOffTheContextItCameFrom(t *testing.T) {
	project, _ := twoContexts(t)
	a := newTestPicker(t, config.InContext{Context: project.Context})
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
