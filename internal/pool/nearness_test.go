package pool

import (
	"context"
	"testing"
	"time"
)

// nearnessFixture is a pool whose three free worktrees sit at different
// distances from me/x, a branch one file away from origin/main: dev-1 at a
// commit of its own that changes three other files (four files away), dev-2
// at origin/main (one file away), and dev-3 at me/x's own commit (none).
func nearnessFixture(t *testing.T) (f *fixture, far, base, branch string) {
	t.Helper()
	f = newFixture(t, 3)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		f.write(f.slot(1), name, "elsewhere\n")
	}
	f.git(f.slot(1), "add", ".")
	f.git(f.slot(1), "commit", "-qm", "elsewhere")
	f.git(f.main, "checkout", "-q", "-b", "me/x", "origin/main")
	f.write(f.main, "d.txt", "x\n")
	f.git(f.main, "add", ".")
	f.git(f.main, "commit", "-qm", "x")
	f.git(f.main, "checkout", "-q", "main")
	f.git(f.slot(3), "checkout", "-q", "--detach", "me/x")
	return f, f.git(f.slot(1), "rev-parse", "HEAD"), f.git(f.main, "rev-parse", "origin/main"), f.git(f.main, "rev-parse", "me/x")
}

func TestFilesApartCountsTheFilesBetweenEachPair(t *testing.T) {
	f, far, base, branch := nearnessFixture(t)
	pairs := []CommitPair{{Head: far, Target: branch}, {Head: base, Target: branch}, {Head: branch, Target: branch}, {Head: base, Target: far}}
	apart, err := f.repo.FilesApart(context.Background(), pairs)
	if err != nil {
		t.Fatal(err)
	}
	for pair, want := range map[CommitPair]int{pairs[0]: 4, pairs[1]: 1, pairs[2]: 0, pairs[3]: 3} {
		if got, measured := apart[pair]; !measured || got != want {
			t.Errorf("%s..%s: %d files (measured %v), want %d", ShortCommit(pair.Head), ShortCommit(pair.Target), got, measured, want)
		}
	}
}

// Checkout goes into the free worktree whose HEAD is nearest the branch,
// not the lowest-numbered one, and the prediction an interface makes with
// the same nearness names that worktree.
func TestCheckoutGoesIntoTheNearestFreeWorktreeAsPredicted(t *testing.T) {
	f, _, _, _ := nearnessFixture(t)
	ctx := context.Background()
	snap := f.snap()
	statuses := map[string]Status{}
	for _, slot := range snap.Slots {
		statuses[slot.Path] = StatusOf(ctx, slot.Path)
	}

	nearness := f.repo.NearnessTo(ctx, "refs/heads/me/x")
	predicted, free := snap.NextFreeSlot(statuses, nil, nearness)
	if !free || predicted.Path != f.slot(3) {
		t.Fatalf("predicted %s, %v; want dev-3, which already holds me/x's files", predicted.Path, free)
	}
	actual, err := f.repo.Checkout(ctx, "me/x", func() Nearness { return nearness })
	if err != nil || actual.Path != predicted.Path {
		t.Fatalf("checkout chose %s, %v; the prediction said %s", actual.Path, err, predicted.Path)
	}

	// Checked out already, the branch is found without measuring.
	again, err := f.repo.Checkout(ctx, "me/x", func() Nearness {
		t.Error("checking out a branch already checked out measured how near the free worktrees are")
		return nil
	})
	if err != nil || again.Path != actual.Path || again.Moved {
		t.Fatalf("checking me/x out again = %+v, %v; want %s, not moved", again, err, actual.Path)
	}
}

func TestTheNearestFreeSlotIsCleanWithFewestFilesThenLowestNumbered(t *testing.T) {
	snap := &Snapshot{Slots: []Slot{
		{Path: "/p/dev-1", Num: 1, Head: "unmeasured"},
		{Path: "/p/dev-2", Num: 2, Head: "five"},
		{Path: "/p/dev-3", Num: 3, Head: "two"},
		{Path: "/p/dev-4", Num: 4, Head: "two"},
		{Path: "/p/dev-5", Num: 5, Head: "none", Branch: "me/out"},
	}}
	nearness := Nearness{"five": 5, "two": 2, "none": 0}
	clean := Status{CheckedAt: time.Now()}
	dirty := Status{CheckedAt: time.Now(), Dirty: true, Files: 1}
	cases := []struct {
		name     string
		nearness Nearness
		dirty    []string
		want     string
		asked    int // statuses read, nearest first, up to the first clean
	}{
		{"fewest files, the lower-numbered of two", nearness, nil, "/p/dev-3", 1},
		{"the next nearest past a dirty one", nearness, []string{"/p/dev-3"}, "/p/dev-4", 2},
		{"known nearness before unknown", nearness, []string{"/p/dev-2", "/p/dev-3", "/p/dev-4"}, "/p/dev-1", 4},
		{"nothing measured: the lowest-numbered", nil, nil, "/p/dev-1", 1},
	}
	for _, c := range cases {
		asked := 0
		statusOf := func(path string) Status {
			asked++
			for _, unclean := range c.dirty {
				if path == unclean {
					return dirty
				}
			}
			return clean
		}
		slot, free := snap.nearestFreeSlot(c.nearness, nil, statusOf)
		if !free || slot.Path != c.want || asked != c.asked {
			t.Errorf("%s: chose %s (free %v) after %d statuses; want %s after %d", c.name, slot.Path, free, asked, c.want, c.asked)
		}
	}
}
