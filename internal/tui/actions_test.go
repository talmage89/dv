package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

func parked(snap *pool.Snapshot, branch string) bool {
	b := snap.Branches[branch]
	return b != nil && b.Parked && b.Worktree == ""
}

func TestActionLandsAtOnceAndOutlastsStaleSnapshots(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	a := newTestApp(t)
	stale := a.reloadSnapshot()().(snapshotMsg) // requested and read before the action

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

	done, ok := find[opDoneMsg](cmd)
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
	done, ok := find[opDoneMsg](cmd)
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

	doneB, okB := find[opDoneMsg](detachB)
	doneA, okA := find[opDoneMsg](parkA)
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
	earlier := a.reloadSnapshot()().(snapshotMsg)
	r.Checkout(1, "me/new")
	later := a.reloadSnapshot()().(snapshotMsg)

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
	a.running.Wait()
	if out, err := exec.Command("git", "-C", r.Slot(1), "symbolic-ref", "-q", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("dev-1 still holds %s; the park's work did not run to the end", out)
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

	cmd := a.runOp(action{
		label:    "cleaning dev-1",
		statuses: map[string]pool.Status{r.Slot(1): {CheckedAt: time.Now()}},
		work: func(context.Context) opResult {
			if err := os.Remove(scratch); err != nil {
				return opResult{err: err}
			}
			return opResult{}
		},
	})
	if a.statuses[r.Slot(1)].Dirty {
		t.Fatal("the predicted status does not show")
	}
	a.Update(earlier)
	if a.statuses[r.Slot(1)].Dirty {
		t.Fatal("a status read before the action replaced its prediction")
	}

	done, ok := find[opDoneMsg](cmd)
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
}
