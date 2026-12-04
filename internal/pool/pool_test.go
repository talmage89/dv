package pool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// fixture is a throwaway repository laid out like a real dv setup and
// registered as the context "app":
//
//	<tmp>/origin.git     bare remote
//	<tmp>/root/app       main worktree
//	<tmp>/root/dev-1..n  pool slots, detached at origin/main
type fixture struct {
	t       *testing.T
	dir     string
	root    string
	main    string
	context config.Context
	repo    *Repo
}

func newFixture(t *testing.T, slots int) *fixture {
	t.Helper()
	dir := testrepo.Isolate(t)
	f := &fixture{t: t, dir: dir, root: filepath.Join(dir, "root")}
	f.main = filepath.Join(f.root, "app")
	origin := filepath.Join(dir, "origin.git")
	f.git(dir, "init", "--bare", "-q", origin)
	f.git(dir, "clone", "-q", origin, f.main)
	f.write(f.main, "README.md", "hello\n")
	f.write(f.main, ".gitignore", ".env\n.claude/*.local.md\n.claude/rules/\n")
	f.git(f.main, "add", ".")
	f.git(f.main, "commit", "-qm", "init")
	f.git(f.main, "push", "-q", "origin", "main")
	for i := 1; i <= slots; i++ {
		f.git(f.main, "worktree", "add", "-q", "--detach", filepath.Join(f.root, "dev-"+itoa(i)), "origin/main")
	}
	registered, err := config.Register(context.Background(), config.Registration{Name: "app", Main: f.main, Root: f.root, Prefix: "dev-"})
	if err != nil {
		t.Fatal(err)
	}
	f.context = registered
	f.reopen()
	return f
}

func (f *fixture) reopen() {
	f.t.Helper()
	repo, err := Open(context.Background(), f.context)
	if err != nil {
		f.t.Fatal(err)
	}
	f.repo = repo
}

func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) write(dir, rel, content string) {
	f.t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) slot(n int) string { return filepath.Join(f.root, "dev-"+itoa(n)) }

// branch creates a local branch with one commit, without checking it out.
func (f *fixture) branch(name string) {
	f.t.Helper()
	f.git(f.main, "branch", name, "origin/main")
}

func (f *fixture) snap() *Snapshot {
	f.t.Helper()
	s, err := f.repo.Snapshot(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestSnapshotClassifiesWorktrees(t *testing.T) {
	f := newFixture(t, 3)
	ext := filepath.Join(f.dir, "elsewhere")
	f.git(f.main, "worktree", "add", "-q", "-b", "me/ext", ext, "origin/main")
	s := f.snap()
	if s.Main.Path != f.main || !s.Main.Main {
		t.Fatalf("main = %+v", s.Main)
	}
	if len(s.Slots) != 3 || s.Slots[0].Num != 1 || s.Slots[2].Num != 3 {
		t.Fatalf("slots = %+v", s.Slots)
	}
	if len(s.External) != 1 || s.External[0].Branch != "me/ext" {
		t.Fatalf("external = %+v", s.External)
	}
	if got := s.CheckedOut(); len(got) != 1 || got[0].Name != "me/ext" {
		t.Fatalf("checked out = %v", names(got))
	}
}

// Opening with a snapshot lists the worktrees once, for the opening and the
// snapshot alike, and takes the snapshot Snapshot takes.
func TestOpenSnapshotListsTheWorktreesOnce(t *testing.T) {
	f := newFixture(t, 2)
	f.git(f.main, "worktree", "add", "-q", "-b", "me/ext", filepath.Join(f.dir, "elsewhere"), "origin/main")
	f.git(f.slot(1), "switch", "-q", "-c", "me/work")
	calls := countGit(t)

	repo, snap, err := OpenSnapshot(context.Background(), f.context)
	if err != nil {
		t.Fatal(err)
	}
	if listed := calls("worktree list"); listed != 1 {
		t.Errorf("opening with a snapshot listed the worktrees %d times", listed)
	}
	want := f.snap()
	if repo.Main != f.repo.Main || !reflect.DeepEqual(snap.All(), want.All()) || !reflect.DeepEqual(snap.Branches, want.Branches) {
		t.Fatalf("opened at %s with %+v, want %s with %+v", repo.Main, snap.All(), f.repo.Main, want.All())
	}
}

// A branch is measured against the base when the base names a commit, and
// left unmeasured when it names none.
func TestSnapshotMeasuresBranchesAgainstABaseThatResolves(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.slot(1), "switch", "-q", "-c", "me/work")
	f.git(f.slot(1), "commit", "-q", "--allow-empty", "-m", "work")
	if b := f.snap().Branches["me/work"]; !b.HasBase || b.BaseAhead != 1 || b.BaseBehind != 0 {
		t.Fatalf("against origin/main: %+v", b)
	}

	if err := config.Set(context.Background(), f.context.File(), config.KeyBase, "origin/nowhere"); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	if b := f.snap().Branches["me/work"]; b.HasBase {
		t.Fatalf("against a base that names no commit: %+v", b)
	}
}

// countGit puts a git first on the PATH that notes each call's arguments and
// runs the real git, and returns how many calls so far had args among them.
func countGit(t *testing.T) func(args string) int {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func(args string) int {
		logged, _ := os.ReadFile(calls)
		return strings.Count(string(logged), args)
	}
}

func TestSlotNumbersSortNumerically(t *testing.T) {
	f := newFixture(t, 0)
	for _, n := range []int{10, 2, 1} {
		f.git(f.main, "worktree", "add", "-q", "--detach", f.slot(n), "origin/main")
	}
	s := f.snap()
	var got []int
	for _, sl := range s.Slots {
		got = append(got, sl.Num)
	}
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 10 {
		t.Fatalf("order = %v", got)
	}
}

func TestCheckoutUsesLowestCleanSlot(t *testing.T) {
	f := newFixture(t, 3)
	ctx := context.Background()
	f.write(f.slot(1), "scratch.txt", "dirty\n")
	f.branch("me/a")
	res, err := f.repo.Checkout(ctx, "me/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != f.slot(2) || !res.Moved {
		t.Fatalf("checkout = %+v, want dev-2 (dev-1 is dirty)", res)
	}
	again, err := f.repo.Checkout(ctx, "me/a", nil)
	if err != nil || again.Path != f.slot(2) || again.Moved {
		t.Fatalf("second checkout = %+v, %v", again, err)
	}
}

// A worktree dv checks a branch out into holds git's untracked cache in its
// index afterwards, for the statuses dv reads there, which never write the
// index, to use; the repository's config stays as it was.
func TestCheckoutLeavesAnUntrackedCacheInTheWorktree(t *testing.T) {
	f := newFixture(t, 1)
	f.branch("me/a")
	res, err := f.repo.Checkout(context.Background(), "me/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	index := f.git(res.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	written, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "UNTR") {
		t.Fatal("the worktree's index holds no untracked cache after the checkout")
	}
	if err := exec.Command("git", "-C", res.Path, "config", "--get", "core.untrackedCache").Run(); err == nil {
		t.Fatal("the checkout set core.untrackedCache in the repository's config")
	}
}

func TestFreeSlotIgnoresWorktreeLocks(t *testing.T) {
	f := newFixture(t, 2)
	f.git(f.main, "worktree", "lock", "--reason", "prune protection", f.slot(1))
	slot, err := freeSlot(context.Background(), f.snap(), nil, nil)
	if err != nil || slot.Path != f.slot(1) {
		t.Fatalf("free slot = %v, %v; want dev-1, locked but detached and clean", slot.Path, err)
	}
}

func TestCheckoutRemoteOnlyBranchTracksOrigin(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.main, "push", "-q", "origin", "origin/main:refs/heads/teammate/x")
	res, err := f.repo.Checkout(context.Background(), "teammate/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Tracked {
		t.Fatal("expected a tracking branch to be created")
	}
	if up := f.git(res.Path, "rev-parse", "--abbrev-ref", "@{upstream}"); up != "origin/teammate/x" {
		t.Fatalf("upstream = %q", up)
	}
}

// A jump place opens a free worktree at a ref, such as a release branch
// pushed since the last fetch.
func TestFreshDetachesAFreeWorktreeAtARef(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.git(f.slot(1), "checkout", "-q", "-b", "me/busy", "origin/main")
	f.write(f.main, "release.txt", "release\n")
	f.git(f.main, "add", "release.txt")
	f.git(f.main, "commit", "-qm", "release")
	f.git(f.main, "push", "-q", "origin", "HEAD:refs/heads/release")
	f.git(f.main, "reset", "-q", "--hard", "origin/main")
	f.git(f.main, "update-ref", "-d", "refs/remotes/origin/release")
	pushed := f.git(filepath.Join(f.dir, "origin.git"), "rev-parse", "release")

	path, err := f.repo.Fresh(ctx, "origin/release", nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != f.slot(2) {
		t.Fatalf("opened %s, want dev-2, the free worktree", path)
	}
	if head := f.git(path, "rev-parse", "HEAD"); head != pushed {
		t.Fatalf("dev-2 is at %s, want origin/release at %s", head, pushed)
	}
	if _, err := exec.Command("git", "-C", path, "symbolic-ref", "-q", "HEAD").CombinedOutput(); err == nil {
		t.Fatal("dev-2 holds a branch; it should stay free")
	}
	if _, err := f.repo.Fresh(ctx, "origin/nope", nil); err == nil || !strings.Contains(err.Error(), "origin/nope") {
		t.Fatalf("err = %v, want one naming origin/nope", err)
	}
}

func TestCheckoutErrors(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	if _, err := f.repo.Checkout(ctx, "nope", nil); !errors.Is(err, ErrBranchNotFound) {
		t.Fatalf("err = %v, want ErrBranchNotFound", err)
	}
	f.branch("me/a")
	f.branch("me/b")
	if _, err := f.repo.Checkout(ctx, "me/a", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Checkout(ctx, "me/b", nil); !errors.Is(err, ErrNoFreeSlot) {
		t.Fatalf("err = %v, want ErrNoFreeSlot", err)
	}
}

func TestNewBranchStartsFromBaseWithoutUpstream(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	path, err := f.repo.NewBranch(ctx, "me/new", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != f.slot(1) {
		t.Fatalf("path = %s", path)
	}
	if got := f.git(path, "branch", "--show-current"); got != "me/new" {
		t.Fatalf("branch = %q", got)
	}
	if out, err := exec.Command("git", "-C", path, "rev-parse", "--abbrev-ref", "@{upstream}").CombinedOutput(); err == nil {
		t.Fatalf("unexpected upstream %s", out)
	}
	if _, err := f.repo.NewBranch(ctx, "me/new", "", nil); !errors.Is(err, ErrBranchExists) {
		t.Fatalf("err = %v, want ErrBranchExists", err)
	}
	if _, err := f.repo.NewBranch(ctx, "bad..name", "", nil); err == nil {
		t.Fatal("expected invalid name error")
	}
}

func TestParkRefusesDirtyAndFreesSlot(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/spike")
	res, err := f.repo.Checkout(ctx, "me/spike", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.write(res.Path, "test.md", "")
	if _, err := f.repo.Park(ctx, "me/spike", RefuseChanges); !errors.Is(err, ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	os.Remove(filepath.Join(res.Path, "test.md"))
	if _, err := f.repo.Park(ctx, "me/spike", RefuseChanges); err != nil {
		t.Fatal(err)
	}
	s := f.snap()
	if !s.Slots[0].Detached() {
		t.Fatal("slot still holds the branch")
	}
	if got := s.Parked(); len(got) != 1 || got[0].Name != "me/spike" {
		t.Fatalf("parked = %v", names(got))
	}
	// Checking a parked branch out again unparks it.
	if _, err := f.repo.Checkout(ctx, "me/spike", nil); err != nil {
		t.Fatal(err)
	}
	if b := f.snap().Branches["me/spike"]; b.Parked {
		t.Fatal("still parked after checkout")
	}
}

func TestParkedMarkDisappearsWithBranch(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/old")
	if _, err := f.repo.Park(ctx, "me/old", RefuseChanges); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Remove(ctx, "me/old", RefuseChanges); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", f.main, "config", "--get", "branch.me/old.dvparked").CombinedOutput(); err == nil {
		t.Fatalf("parked mark survived deletion: %s", out)
	}
}

func TestRemoveFreesSlot(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/done")
	if _, err := f.repo.Checkout(ctx, "me/done", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Remove(ctx, "me/done", RefuseChanges); err != nil {
		t.Fatal(err)
	}
	s := f.snap()
	if s.Branches["me/done"] != nil || !s.Slots[0].Detached() {
		t.Fatal("branch or slot not cleaned up")
	}
}

// RemoveLosingAtMost counts the commits only on the branch as it removes
// it: one made since anything read the pool stops a remove that may lose
// none, and it touches nothing; one that may lose it, or once origin holds
// that commit too, removes the branch.
func TestRemoveLosingAtMostCountsAtTheBranchsTip(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.branch("me/done")
	if _, err := f.repo.Checkout(ctx, "me/done", nil); err != nil {
		t.Fatal(err)
	}
	f.write(f.slot(1), "late.txt", "x")
	f.git(f.slot(1), "add", "late.txt")
	f.git(f.slot(1), "commit", "-qm", "made after the pool was read")

	_, err := f.repo.RemoveLosingAtMost(ctx, "me/done", RefuseChanges, 0)
	var onlyOnBranch *CommitsOnlyOnBranchError
	if !errors.As(err, &onlyOnBranch) || onlyOnBranch.Count != 1 {
		t.Fatalf("err = %v, want 1 commit only on me/done", err)
	}
	if branch := f.snap().Branches["me/done"]; branch == nil || branch.Worktree != f.slot(1) {
		t.Fatalf("me/done = %+v, want it untouched in dev-1", branch)
	}

	f.git(f.slot(1), "push", "-q", "origin", "me/done")
	if _, err := f.repo.RemoveLosingAtMost(ctx, "me/done", RefuseChanges, 0); err != nil {
		t.Fatal(err)
	}
	if f.snap().Branches["me/done"] != nil {
		t.Fatal("me/done survived a remove that lost nothing")
	}

	f.branch("me/said")
	if _, err := f.repo.Checkout(ctx, "me/said", nil); err != nil {
		t.Fatal(err)
	}
	f.write(f.slot(1), "said.txt", "x")
	f.git(f.slot(1), "add", "said.txt")
	f.git(f.slot(1), "commit", "-qm", "the one commit the prompt named")
	if _, err := f.repo.RemoveLosingAtMost(ctx, "me/said", RefuseChanges, 1); err != nil {
		t.Fatal(err)
	}
	if f.snap().Branches["me/said"] != nil {
		t.Fatal("me/said survived a remove that may lose its one commit")
	}
}

func TestRemoveRefusesMainWorktree(t *testing.T) {
	f := newFixture(t, 1)
	if _, err := f.repo.Remove(context.Background(), "main", DiscardChanges); !errors.Is(err, ErrInMain) {
		t.Fatalf("err = %v, want ErrInMain", err)
	}
}

func TestSweepGoneBranches(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	for _, b := range []string{"me/merged", "me/dirty"} {
		if _, err := f.repo.NewBranch(ctx, b, "", nil); err != nil {
			t.Fatal(err)
		}
		slot, _ := f.snap().SlotFor(b)
		f.git(slot.Path, "push", "-q", "-u", "origin", b)
		f.git(f.main, "push", "-q", "origin", "--delete", b)
	}
	dirtySlot, _ := f.snap().SlotFor("me/dirty")
	f.write(dirtySlot.Path, "wip.txt", "x")
	if err := f.repo.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	cands, err := f.repo.SweepCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]SweepCandidate{}
	for _, c := range cands {
		byName[c.Branch] = c
	}
	if c := byName["me/merged"]; !c.DefaultSelected() {
		t.Fatalf("clean gone branch should be selected: %+v", c)
	}
	if c := byName["me/dirty"]; c.DefaultSelected() || !c.Status.Dirty {
		t.Fatalf("dirty gone branch should not be selected: %+v", c)
	}
	if _, err := f.repo.Sweep(ctx, byName["me/merged"], RefuseChanges); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Sweep(ctx, byName["me/dirty"], RefuseChanges); !errors.Is(err, ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	freed, err := f.repo.Sweep(ctx, byName["me/dirty"], StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	if untracked := f.git(f.main, "show", "--name-only", "--format=", freed.Stash+"^3"); untracked != "wip.txt" {
		t.Fatalf("stash holds %q, want wip.txt", untracked)
	}
	if n := len(f.snap().Gone()); n != 0 {
		t.Fatalf("%d gone branches remain", n)
	}
}

func TestPlanScale(t *testing.T) {
	f := newFixture(t, 3)
	ctx := context.Background()
	// Leave a gap at dev-2 and make dev-3 hold a branch.
	f.git(f.main, "worktree", "remove", f.slot(2))
	f.branch("me/a")
	if _, err := f.repo.Checkout(ctx, "me/a", nil); err != nil { // lands in dev-1
		t.Fatal(err)
	}
	s := f.snap()
	statuses := map[string]Status{}
	for _, sl := range s.Slots {
		statuses[sl.Path] = StatusOf(ctx, sl.Path)
	}
	up := f.repo.PlanScale(s, 4, statuses, nil)
	if len(up.Add) != 2 || up.Add[0].Path != f.slot(2) || up.Add[1].Path != f.slot(4) {
		t.Fatalf("add = %+v", up.Add)
	}
	down := f.repo.PlanScale(s, 0, statuses, nil)
	if len(down.Remove) != 1 || down.Remove[0].Path != f.slot(3) || down.Shortfall != 1 {
		t.Fatalf("remove = %+v shortfall %d", down.Remove, down.Shortfall)
	}
	sessions := map[string][]Session{f.slot(3): {{Activity: ActivityIdle}}}
	if p := f.repo.PlanScale(s, 1, statuses, sessions); len(p.Remove) != 0 {
		t.Fatalf("removed a slot with a live session: %+v", p.Remove)
	}
	predicted := s.With(SlotAdded(up.Add[0]), SlotAdded(up.Add[1]), SlotRemoved(down.Remove[0]))
	for _, slot := range up.Add {
		if err := f.repo.AddSlot(ctx, slot.Path); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := f.repo.RemoveSlot(ctx, down.Remove[0]); err != nil || !removed {
		t.Fatalf("removing %s: %v, %v", down.Remove[0].Name, removed, err)
	}
	// A slot already gone from the pool needs nothing, and nothing is removed.
	if removed, err := f.repo.RemoveSlot(ctx, down.Remove[0]); err != nil || removed {
		t.Fatalf("removing %s again: %v, %v", down.Remove[0].Name, removed, err)
	}
	if got, want := slotNames(f.snap()), slotNames(predicted); got != want {
		t.Fatalf("slots = %s; the prediction said %s", got, want)
	}
	grown := s.With(SlotAdded(up.Add[0]), SlotAdded(up.Add[1]))
	if next, ok := grown.NextFreeSlot(statuses, nil, nil); !ok || next.Path != f.slot(2) {
		t.Fatalf("next free = %v, %v; want dev-2, added free and lower than dev-3", next.Path, ok)
	}
}

// A scale-down never removes a worktree holding an untracked file, even
// when git's untracked cache misses that file. Here the cache misses it as
// on a file system that keeps it badly: git trusts the directory's own
// date and size alone, and the new file takes an ignored one's place.
func TestRemoveSlotKeepsAnUntrackedFileTheUntrackedCacheMisses(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	f.git(f.main, "config", "core.trustctime", "false")
	f.git(f.main, "config", "core.checkStat", "minimal")
	f.write(filepath.Join(f.main, ".git", "info"), "exclude", "*.log\n")
	slot := f.slot(1)
	f.write(slot, "build.log", "ignored\n")
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(slot, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	recordUntrackedCache(ctx, slot)
	if err := os.Rename(filepath.Join(slot, "build.log"), filepath.Join(slot, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(slot, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	if status := f.git(slot, "-c", "core.untrackedCache=true", "status", "--porcelain"); status != "" {
		t.Skipf("the untracked cache saw the new file (%q), so this git cannot show it missing one", status)
	}

	removed, err := f.repo.RemoveSlot(ctx, f.snap().Slots[0])
	if removed || err == nil {
		t.Fatalf("removing dev-1 = %v, %v; want it kept for its untracked file", removed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(slot, "notes.txt")); string(got) != "ignored\n" {
		t.Fatalf("notes.txt reads %q after the scale-down", got)
	}
}

// A scale-down plans its removals from earlier reads. A checkout that lands
// in a planned worktree before its removal runs, or a session started there,
// keeps it in the pool.
func TestRemoveSlotJudgesTheSlotAgainWhenItsTurnComes(t *testing.T) {
	f := newFixture(t, 3)
	ctx := context.Background()
	f.branch("me/x")
	statuses := map[string]Status{}
	for n := 1; n <= 3; n++ {
		statuses[f.slot(n)] = Status{CheckedAt: time.Now()}
	}
	plan := f.repo.PlanScale(f.snap(), 0, statuses, nil)
	if len(plan.Remove) != 3 {
		t.Fatalf("plan = %+v", plan)
	}

	landed, err := f.repo.Checkout(ctx, "me/x", nil)
	if err != nil || landed.Path != f.slot(1) {
		t.Fatalf("checkout = %v, %v; want dev-1", landed.Path, err)
	}
	f.write(f.dir, filepath.Base(testrepo.ClaudeAgentsPath(f.dir)), `[{"pid": 1, "cwd": "`+f.slot(2)+`", "kind": "interactive", "status": "busy"}]`)
	failures := map[string]string{}
	for _, planned := range plan.Remove {
		if _, err := f.repo.RemoveSlot(ctx, planned); err != nil {
			failures[planned.Name] = err.Error()
		}
	}

	if !strings.Contains(failures["dev-1"], "holds me/x") {
		t.Errorf("removing dev-1, which holds me/x since the plan, said %q", failures["dev-1"])
	}
	if !strings.Contains(failures["dev-2"], "session") {
		t.Errorf("removing dev-2, where a session started since the plan, said %q", failures["dev-2"])
	}
	if failures["dev-3"] != "" {
		t.Errorf("removing dev-3, still free, failed: %s", failures["dev-3"])
	}
	if got := slotNames(f.snap()); got != "1:dev-1:me/x 2:dev-2:" {
		t.Fatalf("slots = %s, want dev-1 holding me/x and dev-2 kept", got)
	}
}

// slotNames lists a snapshot's pool slots in order, each with the branch it
// holds, if any.
func slotNames(snap *Snapshot) string {
	var names []string
	for _, slot := range snap.Slots {
		names = append(names, fmt.Sprintf("%d:%s:%s", slot.Num, slot.Name, slot.Branch))
	}
	return strings.Join(names, " ")
}

func TestSyncEnv(t *testing.T) {
	f := newFixture(t, 2)
	past := time.Now().Add(-time.Hour)
	suffix := f.context.EnvSuffixPath()
	f.write(filepath.Dir(suffix), filepath.Base(suffix), "DATABASE_URL=postgres://localhost/app-{name}\n")
	os.Chtimes(suffix, past, past)
	src := filepath.Join(f.root, ".env")
	f.write(f.root, ".env", "A=1")
	os.Chtimes(src, past, past)
	wts := []string{f.main, f.slot(1), f.slot(2)}

	rep := f.repo.SyncEnv(wts, SyncAuto)
	if len(rep.Issues) != 0 || len(rep.Changes) != 3 {
		t.Fatalf("first sync = %+v", rep)
	}
	got, _ := os.ReadFile(filepath.Join(f.slot(1), ".env"))
	want := "A=1\nDATABASE_URL=postgres://localhost/app-dev-1\n"
	if string(got) != want {
		t.Fatalf(".env = %q, want %q", got, want)
	}
	if rep := f.repo.SyncEnv(wts, SyncAuto); len(rep.Changes) != 0 {
		t.Fatalf("second sync changed %v", rep.Changes)
	}

	// A local edit newer than the source is reported, not overwritten.
	f.write(f.slot(2), ".env", "LOCAL=1\n")
	rep = f.repo.SyncEnv(wts, SyncAuto)
	if len(rep.Issues) != 1 || rep.Issues[0].Worktree != "dev-2" {
		t.Fatalf("issues = %+v", rep.Issues)
	}
	if rep := f.repo.SyncEnv(wts, SyncForce); len(rep.Changes) != 1 {
		t.Fatalf("force changes = %v", rep.Changes)
	}

	// A source edited after the worktree copies propagates automatically.
	f.write(f.root, ".env", "A=2\n")
	if rep := f.repo.SyncEnv(wts, SyncAuto); len(rep.Changes) != 3 || len(rep.Issues) != 0 {
		t.Fatalf("propagate = %+v", rep)
	}
}

// The worktree copies are newer than the shared source, so only the suffix
// having changed after them lets auto sync rewrite them.
func TestSyncEnvPropagatesANewerSuffix(t *testing.T) {
	f := newFixture(t, 2)
	hourAgo, halfHourAgo := time.Now().Add(-time.Hour), time.Now().Add(-30*time.Minute)
	f.write(f.root, ".env", "A=1\n")
	os.Chtimes(filepath.Join(f.root, ".env"), hourAgo, hourAgo)
	worktrees := []string{f.slot(1), f.slot(2)}
	for _, worktree := range worktrees {
		f.write(worktree, ".env", "A=1\n")
		os.Chtimes(filepath.Join(worktree, ".env"), halfHourAgo, halfHourAgo)
	}

	suffix := f.context.EnvSuffixPath()
	f.write(filepath.Dir(suffix), filepath.Base(suffix), "PORT_FILE=/tmp/{name}.port\nDEBUG=1\n\n\n")
	report := f.repo.SyncEnv(worktrees, SyncAuto)
	if len(report.Issues) != 0 || len(report.Changes) != 2 {
		t.Fatalf("sync after the suffix changed = %+v", report)
	}
	got, _ := os.ReadFile(filepath.Join(f.slot(2), ".env"))
	if want := "A=1\nPORT_FILE=/tmp/dev-2.port\nDEBUG=1\n"; string(got) != want {
		t.Fatalf(".env = %q, want %q", got, want)
	}
}

// After an env suffix edit, sync rewrites only the .env files that hold
// what dv wrote with the suffix before it, whatever their age, and creates
// missing ones; a .env edited by hand stays and is reported.
func TestSyncEnvAfterSuffixEditKeepsWhatDvDidNotWrite(t *testing.T) {
	f := newFixture(t, 3)
	f.write(f.root, ".env", "A=1\n")
	before := "PORT={name}\n"
	suffix := f.context.EnvSuffixPath()
	f.write(filepath.Dir(suffix), filepath.Base(suffix), before)
	if report := f.repo.SyncEnv([]string{f.slot(1), f.slot(2)}, SyncForce); len(report.Changes) != 2 {
		t.Fatalf("first sync = %+v", report)
	}
	f.write(f.slot(2), ".env", "A=1\nPORT=dev-2\nHAND=1\n")
	// The hand-edited .env is older than the edit, so the staleness rule
	// alone would overwrite it.
	hourAgo := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(f.slot(2), ".env"), hourAgo, hourAgo)
	f.write(filepath.Dir(suffix), filepath.Base(suffix), before+"DEBUG=1\n")

	report := f.repo.SyncEnvAfterSuffixEdit([]string{f.slot(1), f.slot(2), f.slot(3)}, before)
	if strings.Join(report.Changes, ", ") != "dev-1: wrote .env, dev-3: wrote .env" || len(report.Issues) != 1 || report.Issues[0].Worktree != "dev-2" ||
		!strings.Contains(report.Issues[0].Message, "not what dv wrote with the env suffix before this edit") {
		t.Fatalf("sync after the edit = %+v", report)
	}
	for worktree, want := range map[string]string{
		f.slot(1): "A=1\nPORT=dev-1\nDEBUG=1\n",
		f.slot(2): "A=1\nPORT=dev-2\nHAND=1\n",
		f.slot(3): "A=1\nPORT=dev-3\nDEBUG=1\n",
	} {
		if got, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(got) != want {
			t.Errorf("%s/.env = %q, want %q", filepath.Base(worktree), got, want)
		}
	}

	// The .env the edit kept counts as edited after the new suffix, so an
	// auto sync keeps reporting it; only a force sync overwrites it.
	all := []string{f.slot(1), f.slot(2), f.slot(3)}
	auto := f.repo.SyncEnv(all, SyncAuto)
	if len(auto.Changes) != 0 || len(auto.Issues) != 1 || auto.Issues[0].Worktree != "dev-2" || !strings.Contains(auto.Issues[0].Message, "force sync to overwrite") {
		t.Fatalf("auto sync after the edit = %+v", auto)
	}
	if got, _ := os.ReadFile(filepath.Join(f.slot(2), ".env")); string(got) != "A=1\nPORT=dev-2\nHAND=1\n" {
		t.Fatalf("after an auto sync, dev-2/.env = %q", got)
	}
	if forced := f.repo.SyncEnv(all, SyncForce); strings.Join(forced.Changes, ", ") != "dev-2: wrote .env" {
		t.Fatalf("force sync after the edit = %+v", forced)
	}
}

func TestExpectedEnv(t *testing.T) {
	for _, example := range []struct {
		source, suffix, want string
	}{
		{"A=1\n", "", "A=1\n"},
		{"A=1\n", "\n\n", "A=1\n"},
		// A suffix of one line, with or without its newline, gives exactly what
		// the one-line envLine setting gave, so upgrading rewrites no .env.
		{"A=1", "URL=db-{name}", "A=1\nURL=db-dev-3\n"},
		{"A=1", "URL=db-{name}\n", "A=1\nURL=db-dev-3\n"},
		{"A=1\n", "X={name}\n\nY={name}\n\n", "A=1\nX=dev-3\n\nY=dev-3\n"},
		{"", "X=1\n", "X=1\n"},
	} {
		if got := string(expectedEnv([]byte(example.source), []byte(example.suffix), "dev-3")); got != example.want {
			t.Errorf("expectedEnv(%q, %q) = %q, want %q", example.source, example.suffix, got, example.want)
		}
	}
}

func TestSyncEnvMissingSource(t *testing.T) {
	f := newFixture(t, 1)
	rep := f.repo.SyncEnv([]string{f.slot(1)}, SyncAuto)
	if len(rep.Issues) != 1 || rep.Issues[0].Severity != SeverityWarn {
		t.Fatalf("issues = %+v", rep.Issues)
	}
}

func TestSyncClaude(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.write(f.main, ".claude/CLAUDE.local.md", "local")
	f.write(f.main, ".claude/rules/react.md", "rules")
	f.write(f.main, ".claude/settings.json", "tracked") // not ignored
	wts := []string{f.main, f.slot(1), f.slot(2)}

	rep := f.repo.SyncClaude(ctx, wts, SyncAuto)
	if len(rep.Issues) != 0 || len(rep.Changes) != 4 {
		t.Fatalf("first sync = %+v", rep)
	}
	link := filepath.Join(f.slot(1), ".claude", "rules", "react.md")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(f.main, ".claude", "rules", "react.md") {
		t.Fatalf("link = %q, %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(f.slot(1), ".claude", "settings.json")); err == nil {
		t.Fatal("tracked file was linked")
	}

	// A regular file where a link belongs is reported in auto mode.
	conflict := filepath.Join(f.slot(2), ".claude", "CLAUDE.local.md")
	os.Remove(conflict)
	f.write(f.slot(2), ".claude/CLAUDE.local.md", "mine")
	rep = f.repo.SyncClaude(ctx, wts, SyncAuto)
	if len(rep.Issues) != 1 {
		t.Fatalf("issues = %+v", rep.Issues)
	}
	if rep := f.repo.SyncClaude(ctx, wts, SyncForce); len(rep.Changes) != 1 {
		t.Fatalf("force = %+v", rep)
	}

	// Removing the source removes links and the directories they emptied.
	os.RemoveAll(filepath.Join(f.main, ".claude", "rules"))
	f.repo.SyncClaude(ctx, wts, SyncAuto)
	if _, err := os.Lstat(filepath.Join(f.slot(1), ".claude", "rules")); err == nil {
		t.Fatal("emptied directory was left behind")
	}
}

func TestActivityPrefersClaudeTranscripts(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.branch("me/a")
	f.branch("me/b")
	a, _ := f.repo.Checkout(ctx, "me/a", nil)
	b, err := f.repo.Checkout(ctx, "me/b", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Timestamps have one-second resolution, so pin them apart: a commit on
	// me/b puts it first until a Claude session touches me/a's worktree.
	f.write(b.Path, "b.txt", "b")
	f.git(b.Path, "add", ".")
	t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(30*time.Second).Format(time.RFC3339))
	f.git(b.Path, "commit", "-qm", "b")
	if got := f.snap().CheckedOut(); got[0].Name != "me/b" {
		t.Fatalf("order = %v", names(got))
	}
	proj := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", claudeProjectKey(a.Path))
	f.write(proj, "session.jsonl", "{}")
	future := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(proj, "session.jsonl"), future, future)
	if got := f.snap().CheckedOut(); got[0].Name != "me/a" {
		t.Fatalf("order = %v, want me/a first", names(got))
	}
}

func TestSessionsComeFromClaudeAgents(t *testing.T) {
	f := newFixture(t, 3)
	ctx := context.Background()
	f.write(f.dir, filepath.Base(testrepo.ClaudeAgentsPath(f.dir)), `[
		{"pid": 1, "cwd": "`+f.slot(1)+`", "kind": "interactive", "name": "one", "status": "busy"},
		{"pid": 2, "cwd": "`+filepath.Join(f.slot(1), "web")+`", "kind": "interactive", "name": "two", "status": "waiting", "waitingFor": "permission"},
		{"pid": 3, "cwd": "`+f.slot(2)+`", "kind": "background", "name": "three", "status": "idle", "state": "done"},
		{"pid": 4, "cwd": "`+f.slot(3)+`0", "kind": "interactive", "status": "idle"}
	]`)
	got := Sessions(ctx, []string{f.slot(1), f.slot(2), f.slot(3)})
	if one := got[f.slot(1)]; len(one) != 2 || one[0].Activity != ActivityBusy || one[1].Activity != ActivityWaiting || one[1].WaitingFor != "permission" {
		t.Fatalf("dev-1 sessions = %+v", one)
	}
	if two := got[f.slot(2)]; len(two) != 1 || !two[0].Background || two[0].Activity != ActivityDone {
		t.Fatalf("dev-2 sessions = %+v", two)
	}
	if three := got[f.slot(3)]; len(three) != 0 {
		t.Fatalf("a session in dev-30 counted for dev-3: %+v", three)
	}
	for _, session := range got[f.slot(1)] {
		if session.Runtime != "claude" {
			t.Fatalf("session %q names runtime %q, want claude", session.Name, session.Runtime)
		}
	}
	f.branch("me/new")
	res, err := f.repo.Checkout(ctx, "me/new", nil)
	if err != nil || res.Path != f.slot(3) {
		t.Fatalf("checkout = %v, %v; want dev-3, the only worktree without a session", res.Path, err)
	}
}

// Claude Code answers, then leaves a child holding its output open for ten
// minutes. The answer must not wait for the child, only for the grace a
// command gets: it must come long before the child would end, however slow
// the machine.
func TestSessionsWaitForNoChildHoldingClaudeCodesOutput(t *testing.T) {
	f := newFixture(t, 1)
	children := filepath.Join(f.dir, "children")
	t.Cleanup(func() {
		recorded, _ := os.ReadFile(children)
		for _, pid := range strings.Fields(string(recorded)) {
			if number, err := strconv.Atoi(pid); err == nil {
				_ = syscall.Kill(number, syscall.SIGKILL)
			}
		}
	})
	answer := `[{"pid": 1, "cwd": "` + f.slot(1) + `", "kind": "interactive", "name": "one", "status": "busy"}]`
	script := "#!/bin/sh\n[ \"$1 $2\" = \"agents --json\" ] || exit 1\nsleep 600 &\necho $! >> '" + children + "'\necho '" + answer + "'\n"
	if err := os.WriteFile(filepath.Join(f.dir, "bin", "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	began := time.Now()
	got := Sessions(context.Background(), []string{f.slot(1)})
	if waited := time.Since(began); waited > time.Minute {
		t.Fatalf("the answer took %.1fs, waiting on the child Claude Code left", waited.Seconds())
	}
	if len(got[f.slot(1)]) != 1 {
		t.Fatalf("sessions = %+v; want the one Claude Code reported", got)
	}
}

// fakeRuntime is an agent runtime whose sessions a test sets.
type fakeRuntime struct {
	name     string
	sessions []Session
	err      error
}

func (r fakeRuntime) Name() string                                { return r.name }
func (r fakeRuntime) Installed() bool                             { return true }
func (r fakeRuntime) Sessions(context.Context) ([]Session, error) { return r.sessions, r.err }

// registerRuntimes adds runtimes for one test, restoring the registry after.
func registerRuntimes(t *testing.T, added ...Runtime) {
	t.Helper()
	before := Runtimes()
	t.Cleanup(func() {
		runtimesLock.Lock()
		runtimes = before
		runtimesLock.Unlock()
	})
	for _, runtime := range added {
		RegisterRuntime(runtime)
	}
}

func TestSessionsMergeEveryRuntimeAndNameIt(t *testing.T) {
	f := newFixture(t, 2)
	f.write(f.dir, filepath.Base(testrepo.ClaudeAgentsPath(f.dir)), `[
		{"cwd": "`+f.slot(1)+`", "kind": "interactive", "name": "chat", "status": "busy"}
	]`)
	registerRuntimes(t,
		fakeRuntime{name: "other", sessions: []Session{
			{Runtime: "spoofed", Dir: filepath.Join(f.slot(1), "pkg"), Name: "helper", Activity: ActivityIdle},
			{Dir: f.slot(2), Name: "solo", Activity: ActivityWaiting},
		}},
		fakeRuntime{name: "broken", err: errors.New("not answering")},
	)
	got := Sessions(context.Background(), []string{f.slot(1), f.slot(2)})
	sessionsIn := func(worktree string) []string {
		var names []string
		for _, session := range got[worktree] {
			names = append(names, session.Runtime+"/"+session.Name)
		}
		return names
	}
	if one := sessionsIn(f.slot(1)); strings.Join(one, " ") != "claude/chat other/helper" {
		t.Fatalf("dev-1 sessions = %v, want claude/chat other/helper", one)
	}
	if two := sessionsIn(f.slot(2)); strings.Join(two, " ") != "other/solo" {
		t.Fatalf("dev-2 sessions = %v, want other/solo", two)
	}
}

// A pool kept inside the main worktree puts every slot under main's
// directory. A session in a slot is the slot's, not main's.
func TestSessionsBelongToTheDeepestWorktree(t *testing.T) {
	dir := testrepo.Isolate(t)
	main := filepath.Join(dir, "app")
	slot := filepath.Join(main, ".worktrees", "dev-1")
	reported := []Session{
		{Dir: filepath.Join(slot, "web"), Name: "in-slot", Activity: ActivityBusy},
		{Dir: main, Name: "in-main", Activity: ActivityIdle},
	}
	registerRuntimes(t, fakeRuntime{name: "other", sessions: reported})

	got := Sessions(context.Background(), []string{main, slot})
	if len(got[slot]) != 1 || got[slot][0].Name != "in-slot" {
		t.Fatalf("slot sessions = %+v, want in-slot", got[slot])
	}
	if len(got[main]) != 1 || got[main][0].Name != "in-main" {
		t.Fatalf("main sessions = %+v, want in-main alone", got[main])
	}
	if reported[0].Runtime != "" {
		t.Fatal("naming the sessions changed the slice the runtime returned")
	}
}

func TestCacheKeepsStatusesAndSessions(t *testing.T) {
	f := newFixture(t, 1)
	checked := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	saved := Cache{
		Statuses: map[string]Status{f.slot(1): {Dirty: true, Files: 3, Untracked: 1, CheckedAt: checked}},
		Sessions: map[string][]Session{f.slot(1): {
			{Runtime: "claude", Dir: filepath.Join(f.slot(1), "web"), Name: "chat", Activity: ActivityWaiting, WaitingFor: "permission"},
			{Runtime: "other", Dir: f.slot(1), Name: "agent", Background: true, Activity: ActivityDone},
		}},
	}
	f.repo.SaveCache(saved)
	loaded := f.repo.LoadCache()
	if status := loaded.Statuses[f.slot(1)]; !status.CheckedAt.Equal(checked) || status.Files != 3 || status.Untracked != 1 || !status.Dirty {
		t.Fatalf("status = %+v, want %+v", status, saved.Statuses[f.slot(1)])
	}
	if got, want := loaded.Sessions[f.slot(1)], saved.Sessions[f.slot(1)]; !slices.Equal(got, want) {
		t.Fatalf("sessions = %+v, want %+v", got, want)
	}
}

// A cache written before sessions named their runtime still gives its
// statuses, but not sessions it cannot say the runtime of.
func TestCacheFromBeforeRuntimesLeavesItsSessionsOut(t *testing.T) {
	f := newFixture(t, 1)
	path := f.repo.cachePath()
	f.write(filepath.Dir(path), filepath.Base(path), `{
		"statuses": {"`+f.slot(1)+`": {"Dirty": true, "Files": 2, "Untracked": 0, "Err": "", "CheckedAt": "2026-11-27T10:00:00Z"}},
		"sessions": {"`+f.slot(1)+`": [{"name": "chat", "status": "waiting", "waitingFor": "permission"}]}
	}`)
	cache := f.repo.LoadCache()
	if status := cache.Statuses[f.slot(1)]; !status.Dirty || status.Files != 2 || !status.Known() {
		t.Fatalf("status = %+v, want 2 changes, known", status)
	}
	if sessions := cache.Sessions[f.slot(1)]; len(sessions) != 0 {
		t.Fatalf("sessions = %+v, want none", sessions)
	}
}

func TestClaudeAgentActivity(t *testing.T) {
	cases := []struct {
		status, state string
		want          Activity
	}{
		{"busy", "", ActivityBusy},
		{"waiting", "", ActivityWaiting},
		{"idle", "", ActivityIdle},
		{"", "working", ActivityBusy},
		{"", "blocked", ActivityWaiting},
		{"idle", "done", ActivityDone},
		{"", "failed", ActivityFailed},
		{"", "stopped", ActivityStopped},
		{"", "", ActivityRunning},
	}
	for _, c := range cases {
		if got := claudeAgentActivity(c.status, c.state); got != c.want {
			t.Errorf("status %q, state %q: activity %q, want %q", c.status, c.state, got, c.want)
		}
	}
}

func TestClaudeProjectKey(t *testing.T) {
	if got := claudeProjectKey("/Users/x/code/utils/dev-cli"); got != "-Users-x-code-utils-dev-cli" {
		t.Fatal(got)
	}
	if got := claudeProjectKey("/a/b.c_d"); got != "-a-b-c-d" {
		t.Fatal(got)
	}
}

func TestParseTrack(t *testing.T) {
	cases := map[string]Branch{
		"":                  {},
		"gone":              {Gone: true},
		"ahead 2":           {Ahead: 2},
		"behind 3":          {Behind: 3},
		"ahead 1, behind 4": {Ahead: 1, Behind: 4},
	}
	for in, want := range cases {
		var got Branch
		parseTrack(&got, in)
		if got.Gone != want.Gone || got.Ahead != want.Ahead || got.Behind != want.Behind {
			t.Errorf("parseTrack(%q) = %+v", in, got)
		}
	}
}

func TestStatusCountsRenamesOnce(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.slot(1), "mv", "README.md", "READ ME.md")
	st := StatusOf(context.Background(), f.slot(1))
	if !st.Dirty || st.Files != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func names(bs []*Branch) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Name
	}
	return out
}

func TestActionLogReadsNewestFirst(t *testing.T) {
	f := newFixture(t, 1)
	if actions, err := f.repo.Actions(); err != nil || len(actions) != 0 {
		t.Fatalf("before any action: %v, %v", actions, err)
	}
	at := time.Date(2026, 11, 25, 9, 58, 0, 0, time.UTC)
	recorded := []Action{
		{Time: at, Kind: ActionCheckout, Branch: "me/one", Commit: "2c7e9b0b3f9a1c0e27d4f6a8c1b3e5d7f9a0c2e4", Worktree: f.slot(1)},
		{Time: at.Add(time.Minute), Kind: ActionDetach, Branch: "me/one", Commit: "2c7e9b0b3f9a1c0e27d4f6a8c1b3e5d7f9a0c2e4", Worktree: f.slot(1), Stash: "d81b3f0d81b3f0d81b3f0d81b3f0d81b3f0d81b3"},
		{Time: at.Add(2 * time.Minute), Kind: ActionRemove, By: ActionSweep, Branch: "me/one", Commit: "2c7e9b0b3f9a1c0e27d4f6a8c1b3e5d7f9a0c2e4"},
		{Time: at.Add(3 * time.Minute), Kind: ActionAddWorktree, By: ActionScale, Worktree: f.slot(2)},
	}
	for _, action := range recorded {
		if err := f.repo.RecordAction(action); err != nil {
			t.Fatal(err)
		}
	}
	// A line cut short by a crash is skipped rather than hiding the rest.
	file, err := os.OpenFile(f.context.ActionLogPath(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString(`{"time":"2026-11-25T10:00:00Z","act`)
	file.Close()

	actions, err := f.repo.Actions()
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 4 || actions[0].Kind != ActionAddWorktree || actions[3].Kind != ActionCheckout {
		t.Fatalf("actions = %+v", actions)
	}
	if swept := actions[1]; swept.Kind != ActionRemove || swept.By != ActionSweep {
		t.Fatalf("the swept branch read back as %+v", swept)
	}
	detach := actions[2]
	if !detach.Time.Equal(recorded[1].Time) {
		t.Fatalf("detach time read back as %v", detach.Time)
	}
	detach.Time = recorded[1].Time
	if detach != recorded[1] {
		t.Fatalf("detach read back as %+v", detach)
	}

	data, _ := os.ReadFile(f.context.ActionLogPath())
	lines := strings.Split(string(data), "\n")
	for i, want := range map[int]string{
		0: `{"time":"2026-11-25T09:58:00Z","action":"checkout","branch":"me/one","commit":"2c7e9b0b3f9a1c0e27d4f6a8c1b3e5d7f9a0c2e4","worktree":"` + f.slot(1) + `"}`,
		2: `{"time":"2026-11-25T10:00:00Z","action":"remove","by":"sweep","branch":"me/one","commit":"2c7e9b0b3f9a1c0e27d4f6a8c1b3e5d7f9a0c2e4"}`,
		3: `{"time":"2026-11-25T10:01:00Z","action":"add-worktree","by":"scale","worktree":"` + f.slot(2) + `"}`,
	} {
		if lines[i] != want {
			t.Fatalf("stored line %d\n%s\nwant\n%s", i, lines[i], want)
		}
	}
}

func TestActionLogKeepsConcurrentLinesWhole(t *testing.T) {
	f := newFixture(t, 1)
	const writers, each = 8, 25
	done := make(chan error, writers)
	for writer := range writers {
		go func() {
			for i := range each {
				action := Action{Time: time.Now(), Kind: ActionCheckout, Branch: fmt.Sprintf("writer-%d/branch-%d-%s", writer, i, strings.Repeat("x", 200))}
				if err := f.repo.RecordAction(action); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range writers {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	actions, err := f.repo.Actions()
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != writers*each {
		t.Fatalf("read %d whole actions, want %d", len(actions), writers*each)
	}
}

func TestOpenExplainsAMissingClone(t *testing.T) {
	f := newFixture(t, 1)
	if err := os.Rename(f.main, f.main+"-moved"); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), f.context)
	var missing *CloneMissingError
	if !errors.As(err, &missing) || missing.Main != f.main || !errors.Is(err, ErrCloneMissing) || err.Error() != "main clone missing at "+f.main {
		t.Fatalf("opening a context whose clone moved gave %v", err)
	}
}
