package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

func parked(snap *pool.Snapshot, branch string) bool {
	local := snap.Branches[branch]
	return local != nil && local.Parked && local.Worktree == ""
}

func TestActionLandsAtOnceAndOutlastsStaleSnapshots(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	stale := mustFind[snapshotMsg](t, a.reloadSnapshot()) // requested and read before the action

	cmd := press(a, keys.Key(keymap.HomePark))
	if !parked(a.snap, "me/a") {
		t.Fatal("park did not land at once")
	}
	if parked(a.observed.snap, "me/a") {
		t.Fatal("git cannot have reported the park yet")
	}
	if out := assertFrame(t, a); !strings.Contains(out, "me/a  parking") || !strings.Contains(out, "parking me/a") {
		t.Fatalf("the row and the activity line should name the work:\n%s", out)
	}

	a.Update(stale)
	if !parked(a.snap, "me/a") {
		t.Fatal("a stale snapshot flashed me/a back while git worked")
	}

	done, ok := find[stepDoneMsg](cmd)
	if !ok {
		t.Fatal("park never finished")
	}
	_, after := a.Update(done)
	if len(a.actions) != 1 || a.working() != 0 {
		t.Fatalf("actions = %d, working = %d; want the finished park waiting for a fresh read", len(a.actions), a.working())
	}
	a.Update(stale)
	if !parked(a.snap, "me/a") {
		t.Fatal("a read requested before the park finished flashed it back")
	}

	settled, ok := find[snapshotMsg](after)
	if !ok {
		t.Fatal("finishing did not read the pool again")
	}
	a.Update(settled)
	if len(a.actions) != 0 || a.snap != a.observed.snap {
		t.Fatal("the real snapshot did not take over once it showed the park")
	}
	if !parked(a.snap, "me/a") {
		t.Fatal("git's own snapshot does not show the park")
	}
}

func TestFailedActionPutsTheScreenBackAndSaysWhy(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	r.Write(r.Slot(1), "late.txt", "written after dv read its status")

	cmd := press(a, keys.Key(keymap.HomePark))
	if !parked(a.snap, "me/a") {
		t.Fatal("park did not land at once")
	}
	done, ok := find[stepDoneMsg](cmd)
	if !ok {
		t.Fatal("park never finished")
	}
	a.Update(done)
	if len(a.actions) != 0 || parked(a.snap, "me/a") || a.snap.Branches["me/a"].Worktree != r.Slot(1) {
		t.Fatal("the failed park was not taken back off the screen")
	}
	if a.toast == nil || a.toast.level != levelError || !strings.Contains(a.toast.text, "uncommitted changes") {
		t.Fatalf("toast = %+v, want the reason", a.toast)
	}
	if head := r.Git(r.Slot(1), "symbolic-ref", "--short", "HEAD"); head != "me/a" {
		t.Fatalf("dev-1 is on %q, want me/a", head)
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "late.txt")); err != nil {
		t.Fatal("the uncommitted file is gone")
	}
	if out, err := exec.Command("git", "-C", r.Main, "config", "--get", "branch.me/a.dvparked").CombinedOutput(); err == nil {
		t.Fatalf("the failed park left a mark: %s", out)
	}
}

func TestActionsOnDifferentRowsRunTogether(t *testing.T) {
	r := testrepo.New(t, 3)
	r.Checkout(1, "me/a")
	r.Checkout(2, "me/b")
	a := newTestApp(t)

	a.Update(tea.PasteMsg{Content: "me/a"})
	parkA := press(a, keys.Key(keymap.HomePark))
	press(a, "esc")
	a.Update(tea.PasteMsg{Content: "me/b"})
	detachB := press(a, keys.Key(keymap.HomeDetach))
	if a.working() != 2 {
		t.Fatalf("working = %d, want both actions running at once", a.working())
	}
	if out := assertFrame(t, a); !strings.Contains(out, "2 actions running") {
		t.Fatalf("activity line should count the actions:\n%s", out)
	}
	for row, want := range map[string]string{"me/a": "parking", "me/b": "detaching"} {
		if verb, _ := a.rowVerb(row); verb != want {
			t.Errorf("%s is marked %q, want %q", row, verb, want)
		}
	}

	press(a, "esc")
	a.Update(tea.PasteMsg{Content: "me/a"})
	press(a, keys.Key(keymap.HomePark))
	if a.working() != 2 || a.toast == nil || !strings.Contains(a.toast.text, "Still parking me/a") {
		t.Fatalf("a second action on a row still at work should be refused; toast = %+v", a.toast)
	}

	doneB, okB := find[stepDoneMsg](detachB)
	doneA, okA := find[stepDoneMsg](parkA)
	if !okA || !okB {
		t.Fatal("an action never finished")
	}
	a.Update(doneB)
	_, after := a.Update(doneA)
	settled, ok := find[snapshotMsg](after)
	if !ok {
		t.Fatal("finishing did not read the pool again")
	}
	a.Update(settled)
	if len(a.actions) != 0 {
		t.Fatalf("%d actions still showing after a read that reflects both", len(a.actions))
	}
	if !parked(a.snap, "me/a") || parked(a.snap, "me/b") || a.snap.Branches["me/b"].Worktree != "" {
		t.Fatal("git does not show me/a parked and me/b detached")
	}
}

func TestAnEarlierSnapshotReadNeverReplacesALaterOne(t *testing.T) {
	r := testrepo.New(t, 2)
	a := newTestApp(t)
	earlier := mustFind[snapshotMsg](t, a.reloadSnapshot())
	r.Checkout(1, "me/new")
	later := mustFind[snapshotMsg](t, a.reloadSnapshot())

	a.Update(later)
	a.Update(earlier)
	if a.snap.Branches["me/new"] == nil {
		t.Fatal("a read requested earlier replaced a later one")
	}
}

func TestActionWorkFinishesWithoutItsCommand(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomePark)) // dv quits before running the command
	var ran []string
	a.runOp(action{label: "tidying", steps: []step{tidy("me/x", true, &ran, nil), tidy("me/y", true, &ran, nil)}})
	a.running.Wait()
	if out, err := exec.Command("git", "-C", r.Slot(1), "symbolic-ref", "-q", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("dev-1 still holds %s; the park's work did not run to the end", out)
	}
	if len(ran) != 2 {
		t.Fatalf("ran %d of 2 steps before dv let go", len(ran))
	}
}

func TestPredictedStatusesWaitForAStatusReadAfterTheWork(t *testing.T) {
	r := testrepo.New(t, 1)
	scratch := filepath.Join(r.Slot(1), "scratch.txt")
	r.Write(r.Slot(1), "scratch.txt", "x")
	a := newTestApp(t)
	earlier, ok := find[statusMsg](a.refreshStatuses([]string{r.Slot(1)}))
	if !ok || !earlier.st.Dirty {
		t.Fatalf("status before the action = %+v, want dirty", earlier.st)
	}

	cmd := a.runOp(action{label: "cleaning dev-1", steps: []step{{
		statuses: map[string]pool.Status{r.Slot(1): {CheckedAt: time.Now()}},
		work: func(context.Context) opResult {
			if err := os.Remove(scratch); err != nil {
				return opResult{err: err}
			}
			return opResult{}
		},
	}}})
	if a.statuses[r.Slot(1)].Dirty {
		t.Fatal("the predicted status does not show")
	}
	a.Update(earlier)
	if a.statuses[r.Slot(1)].Dirty {
		t.Fatal("a status read before the action replaced its prediction")
	}

	done, ok := find[stepDoneMsg](cmd)
	if !ok {
		t.Fatal("the action never finished")
	}
	_, after := a.Update(done)
	a.Update(earlier)
	if len(a.actions) != 1 || a.statuses[r.Slot(1)].Dirty {
		t.Fatal("a status read before the work finished settled the action")
	}
	fresh, ok := find[statusMsg](after)
	if !ok {
		t.Fatal("finishing did not read the predicted worktree's status again")
	}
	a.Update(fresh)
	if len(a.actions) != 0 || a.statuses[r.Slot(1)].Dirty {
		t.Fatalf("actions = %d, status = %+v; want git's clean status to take over", len(a.actions), a.statuses[r.Slot(1)])
	}
	a.Update(earlier)
	if a.statuses[r.Slot(1)].Dirty {
		t.Fatal("a status read requested before the action replaced its settled result")
	}
}

func mustFind[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	msg, ok := find[T](cmd)
	if !ok {
		var zero T
		t.Fatalf("no %T came", zero)
	}
	return msg
}

// finishAction hands a each step report cmd leads to, up to the action's
// last, and returns what the last one asked for.
func finishAction(t *testing.T, a *App, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	for {
		msg, ok := find[stepDoneMsg](cmd)
		if !ok {
			t.Fatal("a step never finished")
		}
		_, cmd = a.Update(msg)
		if msg.last {
			return cmd
		}
	}
}

// tidy is a step on branch's row whose prediction parks it and whose work
// notes that it ran, then reports err, which may be nil.
func tidy(branch string, independent bool, ran *[]string, err error) step {
	return step{
		row:         branch,
		verb:        "tidying",
		edits:       []pool.Edit{pool.Parked(branch)},
		independent: independent,
		work: func(context.Context) opResult {
			*ran = append(*ran, branch)
			return opResult{err: err}
		},
	}
}

func TestStepsRunInTurnAndOneThatStandsAloneFailsAlone(t *testing.T) {
	r := testrepo.New(t, 3)
	for i, branch := range []string{"me/a", "me/b", "me/c"} {
		r.Checkout(i+1, branch)
	}
	a := newTestApp(t)
	var ran []string
	var results []opResult
	cmd := a.runOp(action{label: "tidying", steps: []step{
		tidy("me/a", true, &ran, nil),
		tidy("me/b", true, &ran, errors.New("me/b refused")),
		tidy("me/c", true, &ran, nil),
	}, done: func(_ *App, got []opResult) tea.Cmd {
		results = got
		return nil
	}})
	for _, branch := range []string{"me/a", "me/b", "me/c"} {
		if verb, _ := a.rowVerb(branch); !parked(a.snap, branch) || verb != "tidying" {
			t.Fatalf("%s is not shown landed and marked at once", branch)
		}
	}
	if a.workingLabel() != "tidying" {
		t.Fatalf("activity = %q, want the action's label", a.workingLabel())
	}
	if a.runOp(action{label: "parking me/c", steps: []step{{row: "me/c", work: func(context.Context) opResult { return opResult{} }}}}) != nil {
		t.Fatal("an action started on a row a queued step holds")
	}

	_, cmd = a.Update(mustFind[stepDoneMsg](t, cmd))
	_, cmd = a.Update(mustFind[stepDoneMsg](t, cmd))
	if parked(a.snap, "me/b") || !strings.Contains(a.toast.text, "me/b refused") {
		t.Fatal("the failed step's prediction should go at once, with the reason")
	}
	if verb, _ := a.rowVerb("me/c"); !parked(a.snap, "me/c") || verb != "tidying" {
		t.Fatal("the step after a failure that stands alone should still be coming")
	}
	finishAction(t, a, cmd)
	if strings.Join(ran, " ") != "me/a me/b me/c" {
		t.Fatalf("ran %v, want each step in turn", ran)
	}
	if len(results) != 3 || results[1].err == nil || results[0].err != nil || results[2].err != nil {
		t.Fatalf("done got %+v, want three results with the second failed", results)
	}
}

func TestAFailedStepEndsTheActionWhenTheRestDependOnIt(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	r.Checkout(2, "me/b")
	a := newTestApp(t)
	var ran []string
	var results []opResult
	cmd := a.runOp(action{label: "setting up", steps: []step{
		tidy("me/a", false, &ran, errors.New("me/a refused")),
		tidy("me/b", false, &ran, nil),
	}, done: func(_ *App, got []opResult) tea.Cmd {
		results = got
		return nil
	}})
	finished := mustFind[stepDoneMsg](t, cmd)
	if !finished.last {
		t.Fatal("the failure did not end the action")
	}
	a.Update(finished)
	a.running.Wait()
	if verb, marked := a.rowVerb("me/b"); parked(a.snap, "me/b") || marked {
		t.Fatalf("me/b still shows as coming (%q)", verb)
	}
	if strings.Join(ran, " ") != "me/a" || len(results) != 1 || len(a.actions) != 0 {
		t.Fatalf("ran %v, results %+v, %d actions left; want me/a alone", ran, results, len(a.actions))
	}
}

// A cancel that lands between steps runs the next step still when it runs
// after a cancel, with the cancelled context, and stops before one that
// does not.
func TestACancelBetweenStepsRunsOnlyTheStepsThatRunAfterIt(t *testing.T) {
	testrepo.New(t, 0)
	a := newTestApp(t)
	release := make(chan struct{})
	var ran []string
	note := func(name string, runsAfterCancel bool) step {
		return step{runsAfterCancel: runsAfterCancel, work: func(ctx context.Context) opResult {
			ran = append(ran, name+" "+fmt.Sprint(ctx.Err() != nil))
			return opResult{}
		}}
	}
	var results []opResult
	cmd := a.runOp(action{label: "setting up", steps: []step{
		{work: func(context.Context) opResult { <-release; return opResult{} }},
		note("repair", true),
		note("register", true),
		note("add", false),
	}, done: func(_ *App, got []opResult) tea.Cmd {
		results = got
		return nil
	}})
	a.cancelActions()
	close(release)
	finishAction(t, a, cmd)
	if strings.Join(ran, ", ") != "repair true, register true" || len(results) != 3 {
		t.Fatalf("ran %q with %d results, want repair and register under the cancel, and nothing after", ran, len(results))
	}
}

// A failure says why and reads the worktree's status again, so pressing the
// key again asks from what git now reports, not the status that let the
// failed attempt start.
func TestAFailureRechecksTheWorktreeItTouched(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	r.Write(r.Slot(1), "late.txt", "written after dv read its status")

	_, after := a.Update(mustFind[stepDoneMsg](t, press(a, keys.Key(keymap.HomePark))))
	recheck, ok := find[statusMsg](after)
	if !ok || recheck.path != r.Slot(1) {
		t.Fatal("the failed park did not read dev-1's status again")
	}
	a.Update(recheck)
	if !a.statuses[r.Slot(1)].Dirty {
		t.Fatal("dev-1 still shows clean")
	}
	press(a, keys.Key(keymap.HomePark))
	if len(a.actions) != 0 {
		t.Fatal("a second park started from the stale status")
	}
}

// Actions run together, so their reports go to the code that started each,
// not to whichever screen is on top.
func TestAStepReportsToWhatStartedIt(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	r.Checkout(2, "me/b")
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeNew))
	newBranch, ok := a.top().(*newBranchScreen)
	if !ok {
		t.Fatalf("top screen is %T", a.top())
	}

	other := a.runOp(action{label: "tidying me/a", steps: []step{{row: "me/a", work: func(context.Context) opResult {
		return opResult{err: errors.New("another action failed")}
	}}}})
	a.Update(mustFind[stepDoneMsg](t, other))
	if newBranch.err != "" {
		t.Fatalf("the new-branch screen shows another action's failure: %q", newBranch.err)
	}

	typeText(a, "me/new")
	a.Update(mustFind[stepDoneMsg](t, press(a, "enter")))
	if !strings.Contains(newBranch.err, "no free worktree") {
		t.Fatalf("err = %q, want its own failure", newBranch.err)
	}
}

// writeHook installs a git hook shared by every worktree of r.
func writeHook(t *testing.T, r *testrepo.Repo, name, body string) {
	t.Helper()
	common := r.Git(r.Main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	r.Write(filepath.Join(common, "hooks"), name, body)
	if err := os.Chmod(filepath.Join(common, "hooks", name), 0o755); err != nil {
		t.Fatal(err)
	}
}

// holdUntilReleased is a line of shell that waits until release is called,
// or the test ends, or two minutes at most: for a hook or a stand-in that
// must still be at work when the test acts, however slow the machine.
func holdUntilReleased(t *testing.T) (line string, release func()) {
	t.Helper()
	released := filepath.Join(t.TempDir(), "released")
	release = func() { _ = os.WriteFile(released, nil, 0o644) }
	t.Cleanup(release)
	return "i=0; while [ ! -e '" + released + "' ] && [ $i -lt 1200 ]; do sleep 0.1; i=$((i+1)); done", release
}

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

// Asked to quit while an action works, the interface stays open and says
// what it waits for. ctrl+c then cancels the work, the steps after the one
// at work do not run, the failure the cancel brings is kept for dv to print
// once the screen clears, and the interface quits once the work has ended.
func TestQuittingWaitsForActionsAndCtrlCCancelsThem(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	var ran []string
	cmd := a.runOp(action{label: "tidying me/x", steps: []step{
		{row: "me/x", independent: true, work: func(ctx context.Context) opResult {
			<-ctx.Done()
			return opResult{err: fmt.Errorf("tidy me/x: %w", ctx.Err())}
		}},
		tidy("me/y", true, &ran, nil),
	}})

	held := a.holdQuit(a, tea.QuitMsg{})
	if _, ok := held.(quitHeldMsg); !ok {
		t.Fatalf("quitting while an action works passed as %T", held)
	}
	a.Update(held)
	if out := assertFrame(t, a); !strings.Contains(out, "Quitting after tidying me/x · ctrl+c cancels it") {
		t.Fatalf("the screen does not say what quitting waits for:\n%s", out)
	}
	if press(a, keys.Key(keymap.HomeRemove)); a.modal != nil {
		t.Fatal("a key other than ctrl+c acted while dv waited to quit")
	}

	a.Update(ctrlC)
	if out := assertFrame(t, a); !strings.Contains(out, "Cancelled tidying me/x; quitting once it stops… · ctrl+c quits now") {
		t.Fatalf("the screen does not say the work is being cancelled:\n%s", out)
	}
	_, after := a.Update(mustFind[stepDoneMsg](t, cmd))
	if _, ok := find[tea.QuitMsg](after); !ok {
		t.Fatal("the interface did not quit once the cancelled work ended")
	}
	a.running.Wait()
	if len(ran) != 0 {
		t.Fatalf("ran %v after the work was cancelled", ran)
	}
	if passed := a.holdQuit(a, tea.QuitMsg{}); passed != (tea.QuitMsg{}) {
		t.Fatalf("quitting with no work left was held as %T", passed)
	}
	if note := a.exitNoteLines(); note != "cancelled tidying me/x" {
		t.Fatalf("exit note = %q, want the cancelled work's failure", note)
	}
}

// Work outside git may go on after it is cancelled. While it does, a further
// ctrl+c quits without waiting for it, rather than every key being ignored.
func TestAFurtherCtrlCQuitsWithoutWaitingForCancelledWork(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	release := make(chan struct{})
	defer func() {
		close(release)
		a.running.Wait()
	}()
	a.runOp(action{label: "asking me/x", steps: []step{{row: "me/x", work: func(context.Context) opResult {
		<-release
		return opResult{}
	}}}})
	a.Update(a.holdQuit(a, tea.QuitMsg{}))
	a.Update(ctrlC)

	_, cmd := a.Update(ctrlC)
	quit, ok := find[tea.QuitMsg](cmd)
	if !ok {
		t.Fatal("a further ctrl+c did not quit")
	}
	if passed := a.holdQuit(a, quit); passed != (tea.QuitMsg{}) {
		t.Fatalf("the quit was held as %T while the cancelled work went on", passed)
	}
}

// The interface is closed while an action's work ignores the cancel: the
// creation's fetch runs over an ssh connection that ignores SIGTERM and
// keeps git's output open, so the work runs on until dv stops waiting for
// it. dv says on stderr what it still waits for before it waits, so before
// it returns, which it does once the work has stopped.
func TestQuittingWithoutWaitingSaysWhatStillRuns(t *testing.T) {
	r := testrepo.New(t, 1)
	started, children := filepath.Join(r.Dir, "ssh-started"), filepath.Join(r.Dir, "children")
	t.Cleanup(func() {
		recorded, _ := os.ReadFile(children)
		for _, pid := range strings.Fields(string(recorded)) {
			if number, err := strconv.Atoi(pid); err == nil {
				_ = syscall.Kill(number, syscall.SIGKILL)
			}
		}
	})
	stalling := filepath.Join(r.Dir, "stalling-ssh")
	script := "#!/bin/sh\ntrap '' TERM\necho $$ >> '" + children + "'\nsleep 20 &\necho $! >> '" + children + "'\n: > '" + started + "'\nwait\n"
	if err := os.WriteFile(stalling, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", stalling)
	t.Setenv("GIT_SSH_VARIANT", "simple") // no -G probe: the one run is the connection
	r.Git(r.Main, "remote", "set-url", "origin", "ssh://example.invalid/app.git")
	common := r.Git(r.Main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	r.Write(common, "FETCH_HEAD", "") // keeps dv from fetching on its own
	reports := make(chan string, 4)
	stderr = writerFunc(func(text []byte) (int, error) {
		reports <- string(text)
		return len(text), nil
	})
	t.Cleanup(func() { stderr = os.Stderr })
	var screen screenOutput
	typeKeys, ended := startRun(t, context.Background(), r, tea.WithOutput(&screen))
	typeKeys(keys.Key(keymap.HomeNew))
	typeKeys("me/new")
	typeKeys("\r")
	// Only the creation's fetch reaches the ssh command, so once it has
	// started, the creation's work is the work that ignores the cancel.
	waitFor(t, "the creation to reach its fetch", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	typeKeys("\x03") // quit, held for the creation
	waitFor(t, "the quit to be held", func() bool { return screen.shows("Quitting after creating me/new") })
	// The cancel and the quit without waiting arrive together, so the
	// interface closes while the cancelled work still runs.
	typeKeys("\x03\x03")

	// Run writes the report before it waits for the work, so by the time
	// Run has returned the report must be there.
	var got runOutcome
	select {
	case got = <-ended:
	case <-time.After(time.Minute):
		t.Fatal("Run never returned once the work stopped")
	}
	select {
	case report := <-reports:
		if report != "dv is waiting for creating me/new to stop; ctrl+c quits without waiting\n" {
			t.Errorf("report = %q", report)
		}
	default:
		t.Fatalf("Run returned without saying what it waited for: %+v, %v", got.res, got.err)
	}
	if got.err != nil || got.res.Note != "cancelled creating me/new" {
		t.Fatalf("result %+v, err %v; want the cancelled creation in the note", got.res, got.err)
	}
}

// screenOutput collects what the interface draws, for a test to wait on.
type screenOutput struct {
	mutex sync.Mutex
	drawn strings.Builder
}

func (screen *screenOutput) Write(text []byte) (int, error) {
	screen.mutex.Lock()
	defer screen.mutex.Unlock()
	return screen.drawn.Write(text)
}

// shows reports whether text has been drawn, escape sequences aside.
func (screen *screenOutput) shows(text string) bool {
	screen.mutex.Lock()
	defer screen.mutex.Unlock()
	return strings.Contains(stripANSI(screen.drawn.String()), text)
}

// drawnSince is what has been drawn after the first from bytes.
func (screen *screenOutput) drawnSince(from int) string {
	screen.mutex.Lock()
	defer screen.mutex.Unlock()
	return screen.drawn.String()[from:]
}

// waitFor waits until happened reports true, failing the test if it has not
// within a generous deadline.
func waitFor(t *testing.T, what string, happened func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !happened(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// writerFunc is an io.Writer made of a function.
type writerFunc func([]byte) (int, error)

func (write writerFunc) Write(text []byte) (int, error) { return write(text) }

// A step whose action is cancelled fails in the words the screen used for
// its work, not those of whatever git command was stopped, and keeps what
// the pool says the work left behind.
func TestACancelledStepNamesItsWorkAndWhatItLeft(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	stopped := func(left string) func(context.Context) opResult {
		return func(ctx context.Context) opResult {
			<-ctx.Done()
			failure := fmt.Errorf("git worktree list --porcelain: %w", ctx.Err())
			if left != "" {
				failure = &pool.Remains{Failure: failure, Left: left}
			}
			return opResult{err: failure}
		}
	}
	parking := a.runOp(action{label: "parking me/x", steps: []step{{row: "me/x", verb: "parking", work: stopped("")}}})
	sweeping := a.runOp(action{label: "sweeping", steps: []step{{row: "me/y", verb: "sweeping", work: stopped("dev-2 still holds it")}}})
	moving := a.runOp(action{label: "setting up api", steps: []step{{row: "api", verb: "moving", object: "the clone to services/api", work: stopped("")}}})
	if verb, _ := a.rowVerb("api"); verb != "moving the clone to services/api" {
		t.Errorf("the set-up's row reads %q", verb)
	}

	a.cancelActions()
	if got := mustFind[stepDoneMsg](t, parking).res.err.Error(); got != "cancelled parking me/x" {
		t.Errorf("the cancelled park failed with %q", got)
	}
	if got := mustFind[stepDoneMsg](t, sweeping).res.err.Error(); got != "cancelled sweeping me/y: dev-2 still holds it" {
		t.Errorf("the cancelled sweep failed with %q", got)
	}
	if got := mustFind[stepDoneMsg](t, moving).res.err.Error(); got != "cancelled moving the clone to services/api" {
		t.Errorf("the cancelled set-up step failed with %q", got)
	}
}

// slowOrigin points origin at an ssh connection that hangs until the test
// ends, or two minutes at most, and then times out, and keeps dv from
// fetching on its own. It returns a file that appears once a fetch has
// reached the connection.
func slowOrigin(t *testing.T, r *testrepo.Repo) (connecting string) {
	t.Helper()
	connecting = filepath.Join(r.Dir, "ssh-connecting")
	hold, _ := holdUntilReleased(t)
	fakeSSH := filepath.Join(r.Dir, "slow-ssh")
	script := "#!/bin/sh\n: > '" + connecting + "'\n" + hold + "\necho 'ssh: connect to host example.invalid: Operation timed out' >&2\nexit 255\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", fakeSSH)
	r.Git(r.Main, "remote", "set-url", "origin", "ssh://example.invalid/app.git")
	common := r.Git(r.Main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	r.Write(common, "FETCH_HEAD", "")
	return connecting
}

// runOutcome is what Run returned.
type runOutcome struct {
	res Result
	err error
}

// startRun runs the interface on keys written to the returned function, one
// write at a time, as a terminal would deliver them.
func startRun(t *testing.T, ctx context.Context, r *testrepo.Repo, programOptions ...tea.ProgramOption) (typeKeys func(string), ended <-chan runOutcome) {
	t.Helper()
	repo, snap, err := pool.OpenSnapshot(ctx, r.Context)
	if err != nil {
		t.Fatal(err)
	}
	input, keyboard := io.Pipe()
	t.Cleanup(func() { _ = keyboard.Close() })
	outcome := make(chan runOutcome, 1)
	go func() {
		options := append([]tea.ProgramOption{tea.WithInput(input), tea.WithOutput(io.Discard), tea.WithWindowSize(100, 30)}, programOptions...)
		res, err := Run(ctx, repo.Config, repo, snap, Options{Version: "test", CanCD: true}, options...)
		outcome <- runOutcome{res, err}
	}()
	typeKeys = func(text string) {
		time.Sleep(300 * time.Millisecond)
		_, _ = keyboard.Write([]byte(text))
	}
	return typeKeys, outcome
}

// Creating a branch fetches the base first, here over an ssh connection
// that hangs until the test ends. Quitting waits; a second ctrl+c cancels
// the fetch, dv quits then rather than when the connection would give up,
// and the cancelled creation is in what dv prints on the way out.
func TestCancellingAFetchWhileQuittingReportsIt(t *testing.T) {
	r := testrepo.New(t, 1)
	slowOrigin(t, r)
	typeKeys, ended := startRun(t, context.Background(), r)
	typeKeys(keys.Key(keymap.HomeNew))
	typeKeys("me/new")
	typeKeys("\r")
	typeKeys("\x03")

	select {
	case got := <-ended:
		t.Fatalf("Run returned while the fetch still ran: %+v, %v", got.res, got.err)
	case <-time.After(time.Second):
	}
	typeKeys("\x03")
	select {
	case got := <-ended:
		if got.err != nil || got.res.Note != "cancelled creating me/new" {
			t.Fatalf("result %+v, err %v; want the cancelled creation in the note", got.res, got.err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Run never returned after the fetch was cancelled, as if it waited for the hanging connection")
	}
}

// The interface ends without waiting, as when a signal cancels dv's
// context, while a fetch hangs. The failure the fetch reports afterwards
// reaches no screen, so Run must return it.
func TestAFailureAfterTheInterfaceEndsIsReturned(t *testing.T) {
	r := testrepo.New(t, 1)
	connecting := slowOrigin(t, r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	typeKeys, ended := startRun(t, ctx, r)
	typeKeys(keys.Key(keymap.HomeNew))
	typeKeys("me/new")
	typeKeys("\r")
	waitForFile(t, connecting)
	cancel()

	select {
	case got := <-ended:
		if got.err == nil || !strings.Contains(got.err.Error(), "cancelled creating me/new") {
			t.Fatalf("err = %v; want it to carry the cancelled creation", got.err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Run never returned, as if it waited for the hanging connection")
	}
}

// The interface is interrupted, as by a SIGINT when its input is no
// terminal, while a fetch hangs. It ends at once, so dv must cancel the
// fetch rather than wait on a cleared screen, and return its failure.
func TestAnInterruptedInterfaceCancelsItsActions(t *testing.T) {
	r := testrepo.New(t, 1)
	slowOrigin(t, r)
	interruptOnCtrlC := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		if key, ok := msg.(tea.KeyPressMsg); ok && key.String() == "ctrl+c" {
			return tea.InterruptMsg{}
		}
		return msg
	})
	typeKeys, ended := startRun(t, context.Background(), r, interruptOnCtrlC)
	typeKeys(keys.Key(keymap.HomeNew))
	typeKeys("me/new")
	typeKeys("\r")
	typeKeys("\x03")

	select {
	case got := <-ended:
		if !errors.Is(got.err, tea.ErrInterrupted) || !strings.Contains(got.err.Error(), "cancelled creating me/new") {
			t.Fatalf("err = %v; want the interrupt and the cancelled creation", got.err)
		}
	case <-time.After(time.Minute):
		t.Fatal("Run never returned after the interrupt, as if it waited for the hanging connection")
	}
}

// A message on a narrow terminal keeps the line while an action runs: the
// activity on its right gives way first, since the row's spinner still marks
// the work and the message is up for only a few seconds.
func TestAMessageKeepsItsLineOverTheActivity(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	a.runOp(action{label: "tidying me/a", steps: []step{{row: "me/a", work: func(context.Context) opResult { return opResult{} }}}})
	message := "Parked me/a; dev-1 is free, and dv says so in full"
	a.notify(levelInfo, message)

	line := stripANSI(a.renderStatus(a.w))
	if !strings.Contains(line, message) || strings.Contains(line, "tidying") {
		t.Fatalf("status line = %q, want the whole message and no activity", line)
	}
	if width(line) != a.w {
		t.Fatalf("status line is %d wide, want %d", width(line), a.w)
	}

	a.toast = nil
	if line := stripANSI(a.renderStatus(a.w)); !strings.Contains(line, "tidying me/a") {
		t.Fatalf("status line = %q, want the activity once the message is gone", line)
	}
}

// A failure of several lines, as git's output makes one, takes one row of
// the message line, joined, so the frame never shifts; dv prints it whole
// when it exits.
func TestAFailureOfSeveralLinesKeepsTheFrame(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	resize(t, a, 132, 36)
	failure := "remove me/work: hook refused the delete\nfatal: in 'prepared' phase, update aborted by the reference-transaction hook\n"
	finishAction(t, a, a.runOp(action{label: "removing me/work", steps: []step{{
		row:  "me/work",
		verb: "removing",
		work: func(context.Context) opResult { return opResult{err: errors.New(failure)} },
	}}}))

	frame := lines(assertFrame(t, a))
	want := "remove me/work: hook refused the delete; fatal: in 'prepared' phase, update aborted by the reference-transaction hook"
	if message := strings.TrimSpace(frame[len(frame)-2]); message != want {
		t.Fatalf("the message line reads %q, want %q", message, want)
	}
	if hints := frame[len(frame)-1]; !strings.Contains(hints, "? help") {
		t.Fatalf("the hint row moved: %q", hints)
	}
	if note := a.result().Note; !strings.Contains(note, failure) {
		t.Fatalf("on exit dv prints %q, want the failure whole", note)
	}
}
