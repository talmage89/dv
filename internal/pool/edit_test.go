package pool

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/testrepo"
)

func TestEditsShowAnActionLandedWithoutChangingTheSnapshot(t *testing.T) {
	f := newFixture(t, 3)
	f.git(f.slot(1), "checkout", "-q", "-b", "me/out", "origin/main")
	f.git(f.slot(2), "checkout", "-q", "-b", "me/parking", "origin/main")
	f.branch("me/idle")
	f.branch("me/parked")
	f.git(f.main, "config", "branch.me/parked.dvparked", "true")
	snap := f.snap()

	edited := snap.With(
		Detached("me/out"),
		Parked("me/parking"),
		Unparked("me/parked"),
		CheckedOut("me/idle", f.slot(3)),
		CheckedOut("teammate/new", f.slot(1)),
		Removed("me/out"),
	)
	checkedOut := names(edited.CheckedOut())
	slices.Sort(checkedOut)
	if strings.Join(checkedOut, " ") != "me/idle teammate/new" {
		t.Fatalf("checked out = %v, want me/idle and teammate/new", checkedOut)
	}
	if got := names(edited.Parked()); len(got) != 1 || got[0] != "me/parking" {
		t.Fatalf("parked = %v, want me/parking", got)
	}
	if edited.Branches["me/out"] != nil || edited.Branches["me/parked"].Parked {
		t.Fatal("me/out should be gone and me/parked unparked")
	}
	if slot, _ := edited.SlotFor("me/idle"); slot.Path != f.slot(3) {
		t.Fatalf("me/idle is in %s, want dev-3", slot.Path)
	}
	if branch := edited.Branches["teammate/new"]; branch == nil || branch.Worktree != f.slot(1) {
		t.Fatalf("teammate/new = %+v, want a new branch in dev-1", branch)
	}

	if got := names(snap.CheckedOut()); len(got) != 2 {
		t.Fatalf("the snapshot changed: checked out = %v", got)
	}
	if snap.Branches["me/out"] == nil || snap.Branches["me/parking"].Parked || snap.Branches["teammate/new"] != nil {
		t.Fatal("the snapshot's branches changed")
	}
	if slot, _ := snap.SlotAt(f.slot(3)); !slot.Detached() {
		t.Fatal("the snapshot's slots changed")
	}
}

func TestNextFreeSlotAgreesWithTheSlotCheckoutChooses(t *testing.T) {
	f := newFixture(t, 4)
	ctx := context.Background()
	f.git(f.slot(1), "checkout", "-q", "-b", "me/out", "origin/main")
	f.write(f.slot(2), "scratch.txt", "x")
	f.write(f.dir, filepath.Base(testrepo.ClaudeAgentsPath(f.dir)), `[{"cwd": "`+f.slot(3)+`", "status": "idle"}]`)
	snap := f.snap()
	statuses := map[string]Status{}
	for _, slot := range snap.Slots {
		statuses[slot.Path] = StatusOf(ctx, slot.Path)
	}
	sessions := Sessions(ctx, []string{f.slot(3)})

	predicted, ok := snap.NextFreeSlot(statuses, sessions, nil)
	if !ok || predicted.Path != f.slot(4) {
		t.Fatalf("predicted %v, %v; want dev-4", predicted.Path, ok)
	}
	f.branch("me/next")
	if actual, err := f.repo.Checkout(ctx, "me/next", nil); err != nil || actual.Path != predicted.Path {
		t.Fatalf("checkout chose %v, %v; the prediction said %s", actual.Path, err, predicted.Path)
	}
}
