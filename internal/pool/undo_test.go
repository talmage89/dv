package pool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// workEntry is the action log entry for freeing me/work, stamped now.
func workEntry(kind ActionKind, freed Freed) Action {
	entry := freed.Entry(kind, "me/work")
	entry.Time = time.Now()
	return entry
}

func TestUndoStepsFollowWhatTheActionDid(t *testing.T) {
	cases := []struct {
		name   string
		action Action
		want   []UndoStep
		cmd    string
	}{
		{"detach", Action{Kind: ActionDetach, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1"},
			[]UndoStep{CheckOutAgain}, "git checkout me/x"},
		{"park with a stash", Action{Kind: ActionPark, Branch: "me/x", Worktree: "/p/dev-1", Stash: "abcdef0123"},
			[]UndoStep{CheckOutAgain, ApplyStash}, "git checkout me/x && git stash apply --index abcdef0"},
		{"park of a branch not checked out", Action{Kind: ActionPark, Branch: "me/x"}, nil, ""},
		{"remove not checked out", Action{Kind: ActionRemove, Branch: "me/x", Commit: "0123456789"},
			[]UndoStep{RestoreBranch}, "git branch me/x 0123456"},
		{"remove by sweep with a stash", Action{Kind: ActionRemove, By: ActionSweep, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1", Stash: "abcdef0123"},
			[]UndoStep{RestoreBranch, CheckOutAgain, ApplyStash}, "git branch me/x 0123456 && git checkout me/x && git stash apply --index abcdef0"},
		{"remove of a tracking branch", Action{Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Upstream: Upstream{Remote: "origin", Merge: "refs/heads/me/x"}},
			[]UndoStep{RestoreBranch}, "git branch me/x 0123456 && git config branch.me/x.remote origin && git config branch.me/x.merge refs/heads/me/x"},
		{"remove of a parked branch", Action{Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Parked: true},
			[]UndoStep{RestoreBranch}, "git branch me/x 0123456 && git config branch.me/x.dvparked true"},
		{"remove without its commit", Action{Kind: ActionRemove, Branch: "me/x"}, nil, ""},
		{"failed remove that left a stash", Action{Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1", Stash: "abcdef0123", Failed: true},
			[]UndoStep{CheckOutAgain, ApplyStash}, "git checkout me/x && git stash apply --index abcdef0"},
		{"checkout", Action{Kind: ActionCheckout, Branch: "me/x", Worktree: "/p/dev-1"}, nil, ""},
		{"unpark", Action{Kind: ActionUnpark, Branch: "me/x"}, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.action.UndoSteps(); !slices.Equal(got, c.want) {
				t.Fatalf("steps = %v, want %v", got, c.want)
			}
			if got := c.action.UndoCommand(); got != c.cmd {
				t.Fatalf("command = %q, want %q", got, c.cmd)
			}
		})
	}
}

func TestAnUndoIsRecordedAsARestoreOrACheckout(t *testing.T) {
	removed := Action{Time: time.Now(), Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1"}
	both := []UndoStep{RestoreBranch, CheckOutAgain}
	restore, ok := removed.UndoEntry(Undone{Worktree: "/p/dev-2", Done: both, Changed: both})
	if !ok || restore.Kind != ActionRestore || restore.Commit != removed.Commit || restore.Worktree != "/p/dev-2" || !restore.Undoes.Equal(removed.Time) {
		t.Errorf("undoing a remove recorded %+v", restore)
	}
	detached := Action{Time: time.Now(), Kind: ActionDetach, Branch: "me/x", Worktree: "/p/dev-1"}
	checkedOut := []UndoStep{CheckOutAgain}
	if checkout, ok := detached.UndoEntry(Undone{Worktree: "/p/dev-1", Done: checkedOut, Changed: checkedOut}); !ok || checkout.Kind != ActionCheckout {
		t.Errorf("undoing a detach recorded %+v", checkout)
	}
}

// An undo that stopped partway records what it did without naming the
// entry it undid, so the log still offers the rest; one that put nothing
// back records nothing.
func TestAPartialUndoIsRecordedWithoutUndoingItsEntry(t *testing.T) {
	removed := Action{Time: time.Now(), Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1"}
	restored := []UndoStep{RestoreBranch}
	restore, ok := removed.UndoEntry(Undone{Done: restored, Changed: restored})
	if !ok || restore.Kind != ActionRestore || restore.Worktree != "" || !restore.Undoes.IsZero() {
		t.Errorf("a restore that could not check the branch out recorded %+v, %v", restore, ok)
	}
	if entry, ok := removed.UndoEntry(Undone{}); ok {
		t.Errorf("an undo that put nothing back recorded %+v", entry)
	}
}

// A retried undo records only what it changed: steps an earlier try did
// write nothing, and a retry that only applied the stash records that.
func TestARetriedUndoRecordsOnlyWhatItChanged(t *testing.T) {
	removed := Action{Time: time.Now(), Kind: ActionRemove, Branch: "me/x", Commit: "0123456789", Worktree: "/p/dev-1", Stash: "abcdef0123"}
	earlier := []UndoStep{RestoreBranch, CheckOutAgain}
	if entry, ok := removed.UndoEntry(Undone{Worktree: "/p/dev-1", Done: earlier}); ok {
		t.Errorf("a retry that changed nothing recorded %+v", entry)
	}
	every := []UndoStep{RestoreBranch, CheckOutAgain, ApplyStash}
	applied, ok := removed.UndoEntry(Undone{Worktree: "/p/dev-1", Done: every, Changed: []UndoStep{ApplyStash}})
	if !ok || applied.Kind != ActionApplyStash || applied.Stash != removed.Stash || applied.Worktree != "/p/dev-1" || !applied.Undoes.Equal(removed.Time) {
		t.Errorf("a retry that applied the stash recorded %+v", applied)
	}
}

func TestUndoneEntriesMarksEveryEntryAnotherUndid(t *testing.T) {
	detached := Action{Time: time.Unix(100, 5), Kind: ActionDetach, Branch: "me/x", Worktree: "/p/dev-1"}
	removed := Action{Time: time.Unix(200, 0), Kind: ActionRemove, Branch: "me/y", Commit: "0123456789"}
	checkedOut := []UndoStep{CheckOutAgain}
	undid, _ := detached.UndoEntry(Undone{Worktree: "/p/dev-1", Done: checkedOut, Changed: checkedOut})
	undid.Time = time.Unix(300, 0)
	newestFirst := []Action{undid, removed, detached}
	if got, want := UndoneEntries(newestFirst), []bool{false, false, true}; !slices.Equal(got, want) {
		t.Fatalf("undone = %v, want %v", got, want)
	}
}

func TestSlotToCheckOutAgainPrefersTheWorktreeTheActionFreed(t *testing.T) {
	clean := Status{CheckedAt: time.Now()}
	snap := &Snapshot{
		Main:  Slot{Path: "/p/main", Num: -1, Main: true, Branch: "main"},
		Slots: []Slot{{Path: "/p/dev-1", Num: 1}, {Path: "/p/dev-2", Num: 2}},
	}
	statuses := map[string]Status{"/p/dev-1": clean, "/p/dev-2": clean}
	if slot, free := snap.SlotToCheckOutAgain("/p/dev-2", statuses, nil, nil); !free || slot.Path != "/p/dev-2" {
		t.Errorf("with the freed worktree free: %s, %v", slot.Path, free)
	}
	busy := map[string][]Session{"/p/dev-2": {{Activity: ActivityIdle}}}
	if slot, free := snap.SlotToCheckOutAgain("/p/dev-2", statuses, busy, nil); !free || slot.Path != "/p/dev-1" {
		t.Errorf("with a session in the freed worktree: %s, %v", slot.Path, free)
	}
	if slot, free := snap.SlotToCheckOutAgain("/p/main", statuses, nil, nil); !free || slot.Path != "/p/dev-1" {
		t.Errorf("for the main worktree: %s, %v", slot.Path, free)
	}
}

// Undoing a stashing detach checks the branch out again in the worktree it
// left and brings back every change, staged state and untracked files
// included.
func TestUndoingADetachPutsTheBranchAndItsChangesBack(t *testing.T) {
	f := changedFixture(t, 2)
	ctx := context.Background()
	freed, err := f.repo.Detach(ctx, "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}

	undone, err := f.repo.Undo(ctx, workEntry(ActionDetach, freed), nil)
	if err != nil {
		t.Fatal(err)
	}
	if undone.Worktree != f.slot(1) {
		t.Fatalf("checked out in %s, want dev-1, the worktree it left", undone.Worktree)
	}
	f.assertChanges(f.slot(1))
}

// The worktree a detach freed may hold something else by the time of the
// undo; the branch then goes to another free worktree.
func TestUndoingADetachUsesAnotherWorktreeWhenItsOwnIsTaken(t *testing.T) {
	f := changedFixture(t, 2)
	ctx := context.Background()
	freed, err := f.repo.Detach(ctx, "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	f.git(f.slot(1), "checkout", "-q", "-b", "me/other", "origin/main")

	undone, err := f.repo.Undo(ctx, workEntry(ActionDetach, freed), nil)
	if err != nil {
		t.Fatal(err)
	}
	if undone.Worktree != f.slot(2) {
		t.Fatalf("checked out in %s, want dev-2", undone.Worktree)
	}
	f.assertChanges(f.slot(2))
}

// A stash goes back only into a clean worktree. Here a post-checkout hook
// leaves a file in the worktree the branch goes back to, so applying the
// stash would mix its changes with that file: the undo stops, says where the
// changes are, and running it again once the worktree is clean finishes it.
func TestUndoNeverAppliesAStashIntoAWorktreeWithChanges(t *testing.T) {
	f := changedFixture(t, 1)
	ctx := context.Background()
	freed, err := f.repo.Detach(ctx, "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir"), "hooks")
	f.write(hooks, "post-checkout", "#!/bin/sh\necho stray > stray.txt\n")
	if err := os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}
	entry := workEntry(ActionDetach, freed)

	_, err = f.repo.Undo(ctx, entry, nil)
	if err == nil || !strings.Contains(err.Error(), "git stash apply --index "+freed.Stash) {
		t.Fatalf("err = %v, want it to say how to apply the stash once the worktree is clean", err)
	}
	if left := LeftBehind(err); len(left) != 1 || !strings.Contains(left[0], "checked me/work out in dev-1") {
		t.Fatalf("left behind = %q, want the checkout named", left)
	}
	if status := f.git(f.slot(1), "status", "--porcelain"); status != "?? stray.txt" {
		t.Fatalf("dev-1 =\n%s\nwant only the hook's file: the stash must not be applied over it", status)
	}

	retried, err := f.repo.Undo(ctx, entry, nil)
	if err == nil || len(LeftBehind(err)) != 0 || len(retried.Changed) != 0 || !slices.Equal(retried.Done, []UndoStep{CheckOutAgain}) {
		t.Fatalf("a retry with the stray file still there: %+v, %v; want it to change nothing and say nothing was put back", retried, err)
	}

	os.Remove(filepath.Join(hooks, "post-checkout"))
	os.Remove(filepath.Join(f.slot(1), "stray.txt"))
	finished, err := f.repo.Undo(ctx, entry, nil)
	if err != nil {
		t.Fatalf("undoing again: %v", err)
	}
	if !slices.Equal(finished.Changed, []UndoStep{ApplyStash}) || len(finished.Done) != 2 {
		t.Fatalf("the finishing retry = %+v, want every step done and only the stash applied", finished)
	}
	f.assertChanges(f.slot(1))
}

// A step that made its change but left part of it undone counts as done:
// here the checkout of a parked branch goes back, but git cannot take the
// park mark off. The undo says what it left, and its log entry names the
// park it undid, since running it again would find the branch checked out
// and change nothing.
func TestAStepThatFailedPartwayCountsAsDone(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/work")
	if _, err := f.repo.Checkout(ctx, "me/work", nil); err != nil {
		t.Fatal(err)
	}
	freed, err := f.repo.Park(ctx, "me/work", RefuseChanges)
	if err != nil {
		t.Fatal(err)
	}
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(common, "config.lock", "")

	entry := workEntry(ActionPark, freed)
	undone, err := f.repo.Undo(ctx, entry, nil)
	if left := LeftBehind(err); len(left) != 1 || !strings.Contains(left[0], "still marked parked") {
		t.Fatalf("err = %v, want it to say the park mark stayed", err)
	}
	if !slices.Equal(undone.Done, []UndoStep{CheckOutAgain}) || !slices.Equal(undone.Changed, []UndoStep{CheckOutAgain}) {
		t.Fatalf("undone = %+v, want the checkout done and changed", undone)
	}
	if recorded, ok := entry.UndoEntry(undone); !ok || recorded.Kind != ActionCheckout || !recorded.Undoes.Equal(entry.Time) {
		t.Fatalf("recorded %+v, %v; want the checkout, undoing the park", recorded, ok)
	}
}

// Undoing a remove restores the branch at its commit, checks it out again
// where it was, and applies its stash.
func TestUndoingARemoveRestoresTheBranchAtItsCommit(t *testing.T) {
	f := changedFixture(t, 1)
	ctx := context.Background()
	tip := f.git(f.main, "rev-parse", "me/work")
	freed, err := f.repo.Remove(ctx, "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	if freed.Commit != tip {
		t.Fatalf("freed.Commit = %s, want the tip %s", freed.Commit, tip)
	}

	if _, err := f.repo.Undo(ctx, workEntry(ActionRemove, freed), nil); err != nil {
		t.Fatal(err)
	}
	if got := f.git(f.main, "rev-parse", "me/work"); got != tip {
		t.Fatalf("me/work restored at %s, want %s", got, tip)
	}
	f.assertChanges(f.slot(1))
}

// git deletes a branch's upstream along with it. The remove records it, and
// the undo sets it again, so the restored branch tracks what it tracked.
func TestUndoingARemoveRestoresItsUpstream(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/done")
	if _, err := f.repo.Checkout(ctx, "me/done", nil); err != nil {
		t.Fatal(err)
	}
	f.git(f.slot(1), "push", "-q", "-u", "origin", "me/done")
	freed, err := f.repo.Remove(ctx, "me/done", RefuseChanges)
	if err != nil {
		t.Fatal(err)
	}
	want := Upstream{Remote: "origin", Merge: "refs/heads/me/done"}
	if freed.Upstream != want {
		t.Fatalf("freed.Upstream = %+v, want %+v", freed.Upstream, want)
	}

	entry := freed.Entry(ActionRemove, "me/done")
	entry.Time = time.Now()
	if _, err := f.repo.Undo(ctx, entry, nil); err != nil {
		t.Fatal(err)
	}
	if branch := f.snap().Branches["me/done"]; branch == nil || branch.Upstream != "origin/me/done" || branch.Gone {
		t.Fatalf("me/done = %+v, want it tracking origin/me/done again", branch)
	}
}

// A branch whose remote branch was deleted is a sweep candidate. Undoing
// its remove must not make it one again by setting an upstream that is
// gone: the restored branch tracks nothing.
func TestUndoingARemoveLeavesAGoneUpstreamOff(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/done")
	f.git(f.main, "push", "-q", "-u", "origin", "me/done")
	f.git(f.main, "push", "-q", "origin", "--delete", "me/done")
	f.git(f.main, "fetch", "-q", "--prune")
	freed, err := f.repo.Remove(ctx, "me/done", RefuseChanges)
	if err != nil {
		t.Fatal(err)
	}
	if freed.Upstream == (Upstream{}) {
		t.Fatal("the remove did not record the upstream")
	}

	entry := freed.Entry(ActionRemove, "me/done")
	entry.Time = time.Now()
	undone, err := f.repo.Undo(ctx, entry, nil)
	if err != nil {
		t.Fatal(err)
	}
	if undone.Upstream != (Upstream{}) {
		t.Fatalf("undone.Upstream = %+v, want none", undone.Upstream)
	}
	if branch := f.snap().Branches["me/done"]; branch == nil || branch.Upstream != "" || branch.Gone {
		t.Fatalf("me/done = %+v, want it restored tracking nothing", branch)
	}
}

// git deletes a branch's park mark along with it. The remove records the
// mark, and the undo sets it again, so the restored branch stays listed.
func TestUndoingARemoveOfAParkedBranchParksItAgain(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/parked")
	if _, err := f.repo.Park(ctx, "me/parked", RefuseChanges); err != nil {
		t.Fatal(err)
	}
	freed, err := f.repo.Remove(ctx, "me/parked", RefuseChanges)
	if err != nil {
		t.Fatal(err)
	}
	if !freed.Parked {
		t.Fatal("the remove did not record the park mark")
	}

	entry := freed.Entry(ActionRemove, "me/parked")
	entry.Time = time.Now()
	if _, err := f.repo.Undo(ctx, entry, nil); err != nil {
		t.Fatal(err)
	}
	if branch := f.snap().Branches["me/parked"]; branch == nil || !branch.Parked {
		t.Fatalf("me/parked = %+v, want it restored parked", branch)
	}
}

// A branch of the removed one's name made since is someone's work: the undo
// leaves it alone.
func TestUndoingARemoveLeavesANewBranchOfTheSameNameAlone(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.git(f.main, "branch", "me/x", "origin/main")
	f.write(f.main, "other.txt", "x")
	f.git(f.main, "add", "other.txt")
	f.git(f.main, "commit", "-qm", "other")
	removed := Action{Kind: ActionRemove, Branch: "me/x", Commit: f.git(f.main, "rev-parse", "HEAD")}

	_, err := f.repo.Undo(ctx, removed, nil)
	if err == nil || !strings.Contains(err.Error(), "exists again") {
		t.Fatalf("err = %v, want the existing branch named", err)
	}
	if got, want := f.git(f.main, "rev-parse", "me/x"), f.git(f.main, "rev-parse", "origin/main"); got != want {
		t.Fatalf("me/x moved to %s", got)
	}
}

func TestUndoingACheckoutHasNothingToDo(t *testing.T) {
	f := newFixture(t, 1)
	if _, err := f.repo.Undo(context.Background(), Action{Kind: ActionCheckout, Branch: "main"}, nil); !errors.Is(err, ErrNothingToUndo) {
		t.Fatalf("err = %v, want ErrNothingToUndo", err)
	}
}

// The bound never undercounts: each branch's exact count is at most what the
// snapshot bounds it by.
func TestOnlyOnBranchAtMostBoundsTheExactCount(t *testing.T) {
	f := newFixture(t, 3)
	ctx := context.Background()
	commit := func(worktree, file string) {
		f.write(worktree, file, file)
		f.git(worktree, "add", file)
		f.git(worktree, "commit", "-qm", file)
	}
	// me/pushed: one commit, pushed. me/ahead: pushed, then one more.
	// me/local: never pushed. me/stacked: on top of me/local, so me/local's
	// commit is not only on me/local. me/merged: at the base.
	f.git(f.slot(1), "checkout", "-q", "-b", "me/pushed", "origin/main")
	commit(f.slot(1), "pushed.txt")
	f.git(f.slot(1), "push", "-q", "-u", "origin", "me/pushed")
	f.git(f.slot(2), "checkout", "-q", "-b", "me/ahead", "origin/main")
	commit(f.slot(2), "ahead-1.txt")
	f.git(f.slot(2), "push", "-q", "-u", "origin", "me/ahead")
	commit(f.slot(2), "ahead-2.txt")
	f.git(f.slot(3), "checkout", "-q", "-b", "me/local", "origin/main")
	commit(f.slot(3), "local.txt")
	f.git(f.main, "branch", "me/stacked", "me/local")
	f.git(f.main, "branch", "me/merged", "origin/main")
	f.git(f.main, "config", "branch.me/stacked.dvparked", "true")
	f.git(f.main, "config", "branch.me/merged.dvparked", "true")
	snap := f.snap()

	wantBounds := map[string]int{"me/pushed": 0, "me/ahead": 1, "me/local": 1, "me/merged": 0}
	for branch, want := range wantBounds {
		bound, known := f.repo.OnlyOnBranchAtMost(snap, branch)
		if !known || bound != want {
			t.Errorf("%s bound = %d (known %v), want %d", branch, bound, known, want)
		}
		stake, err := f.repo.Stake(ctx, snap, branch, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if stake.OnlyOnBranch > bound {
			t.Errorf("%s: %d commits only on it, above its bound %d", branch, stake.OnlyOnBranch, bound)
		}
	}
}

// A branch that tracks a local branch, or a base that names one, bounds
// nothing: removing that local branch too could lose what it holds.
func TestOnlyOnBranchAtMostIgnoresLocalUpstreamsAndBases(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.main, "branch", "team/base", "origin/main")
	f.git(f.slot(1), "checkout", "-q", "-b", "me/x", "--track", "team/base")
	f.repo.Base = "team/base"
	if bound, known := f.repo.OnlyOnBranchAtMost(f.snap(), "me/x"); known {
		t.Fatalf("bound = %d, want none from a local upstream or base", bound)
	}
}
