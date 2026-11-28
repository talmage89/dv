package pool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// changedFixture is a fixture whose dev-1 holds me/work, one commit ahead of
// origin/main, with every kind of uncommitted change: an edited tracked file,
// a staged new file and an untracked file, plus an ignored file.
func changedFixture(t *testing.T, slots int) *fixture {
	t.Helper()
	f := newFixture(t, slots)
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	f.write(f.slot(1), "work.txt", "committed\n")
	f.git(f.slot(1), "add", "work.txt")
	f.git(f.slot(1), "commit", "-qm", "work")
	f.makeChanges(f.slot(1))
	return f
}

func (f *fixture) makeChanges(worktree string) {
	f.t.Helper()
	f.write(worktree, "README.md", "edited\n")
	f.write(worktree, "staged.txt", "staged\n")
	f.git(worktree, "add", "staged.txt")
	f.write(worktree, "untracked.txt", "untracked\n")
	f.write(worktree, ".env", "ignored\n")
}

// assertChanges fails unless worktree holds me/work with exactly the changes
// makeChanges left, staged state included.
func (f *fixture) assertChanges(worktree string) {
	f.t.Helper()
	if head := f.git(worktree, "symbolic-ref", "--short", "HEAD"); head != "me/work" {
		f.t.Fatalf("%s is on %q, want me/work", filepath.Base(worktree), head)
	}
	want := "M README.md\nA  staged.txt\n?? untracked.txt"
	if got := f.git(worktree, "status", "--porcelain"); got != want {
		f.t.Fatalf("status of %s =\n%s\nwant\n%s", filepath.Base(worktree), got, want)
	}
	if got, _ := os.ReadFile(filepath.Join(worktree, "README.md")); string(got) != "edited\n" {
		f.t.Fatalf("README.md = %q, want the edit", got)
	}
}

// assertDetachedAtBase fails unless worktree is detached at origin/main with
// nothing uncommitted.
func (f *fixture) assertDetachedAtBase(worktree string) {
	f.t.Helper()
	if out, err := exec.Command("git", "-C", worktree, "symbolic-ref", "-q", "HEAD").CombinedOutput(); err == nil {
		f.t.Fatalf("%s still holds %s", filepath.Base(worktree), out)
	}
	if head, base := f.git(worktree, "rev-parse", "HEAD"), f.git(f.main, "rev-parse", "origin/main"); head != base {
		f.t.Fatalf("%s is at %s, want origin/main at %s", filepath.Base(worktree), head, base)
	}
	if status := f.git(worktree, "status", "--porcelain"); status != "" {
		f.t.Fatalf("%s is not clean:\n%s", filepath.Base(worktree), status)
	}
}

func (f *fixture) stashList() string {
	f.t.Helper()
	return f.git(f.main, "stash", "list", "--format=%H %gs")
}

// breakBase points the repo's base ref at a commit whose tree is missing, so
// any checkout of it fails before git touches the worktree.
func (f *fixture) breakBase() {
	f.t.Helper()
	cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
	cmd.Dir = f.main
	cmd.Stdin = strings.NewReader("tree 1234567890abcdef1234567890abcdef12345678\nauthor a <a@example.com> 0 +0000\ncommitter a <a@example.com> 0 +0000\n\nbroken\n")
	out, err := cmd.Output()
	if err != nil {
		f.t.Fatal(err)
	}
	f.git(f.main, "update-ref", "refs/dv-test/broken", strings.TrimSpace(string(out)))
	f.repo.Base = "refs/dv-test/broken"
}

func TestDetachRefusesChangesUnlessAsked(t *testing.T) {
	f := changedFixture(t, 1)
	_, err := f.repo.Detach(context.Background(), "me/work", RefuseChanges)
	if !errors.Is(err, ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	f.assertChanges(f.slot(1))
}

func TestDetachDiscardingFreesTheWorktreeAtBase(t *testing.T) {
	f := changedFixture(t, 1)
	tip := f.git(f.main, "rev-parse", "me/work")
	freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
	if err != nil {
		t.Fatal(err)
	}
	f.assertDetachedAtBase(f.slot(1))
	if _, err := os.Stat(filepath.Join(f.slot(1), ".env")); err != nil {
		t.Fatalf("the ignored file went with the changes: %v", err)
	}
	want := Freed{Commit: tip, Worktree: f.slot(1), Discarded: 3}
	if freed != want {
		t.Fatalf("freed = %+v, want %+v", freed, want)
	}
	if f.snap().Branches["me/work"] == nil {
		t.Fatal("detaching deleted the branch")
	}
}

// Discarding goes by the branch's own ignore rules, not the base's: a file
// only the branch ignores, such as a local database its feature introduces,
// stays, and a file only the base ignores was a change on the branch, so it
// goes. A file the base tracks holds the base's content afterwards.
func TestDetachDiscardingJudgesUntrackedFilesByTheBranch(t *testing.T) {
	f := newFixture(t, 1)
	f.write(f.main, "notes.txt", "the base's notes\n")
	f.git(f.main, "add", "notes.txt")
	f.git(f.main, "commit", "-qm", "add notes")
	f.git(f.main, "push", "-q", "origin", "main")
	f.git(f.slot(1), "fetch", "-q", "origin")
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	f.write(f.slot(1), ".gitignore", ".claude/*.local.md\n.claude/rules/\nlocal.db\ndata/*.db\n")
	f.git(f.slot(1), "rm", "-q", "notes.txt")
	f.git(f.slot(1), "commit", "-qam", "ignore local databases, track .env, drop the notes")

	f.write(f.slot(1), "local.db", "only the branch ignores this\n")
	f.write(f.slot(1), "data/cache.db", "only the branch ignores this too\n")
	f.write(f.slot(1), "data/new.txt", "untracked\n")
	f.write(f.slot(1), "scratch/deep/new.txt", "untracked\n")
	f.write(f.slot(1), ".env", "only the base ignores this\n")
	f.write(f.slot(1), "notes.txt", "untracked on the branch, tracked on the base\n")
	f.write(f.slot(1), "README.md", "edited\n")
	if status := f.git(f.slot(1), "status", "--porcelain", "--untracked-files=all"); status != "M README.md\n?? .env\n?? data/new.txt\n?? notes.txt\n?? scratch/deep/new.txt" {
		t.Fatalf("the branch sees other changes than the test means:\n%s", status)
	}

	freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
	if err != nil {
		t.Fatal(err)
	}
	if freed.Warning != "" {
		t.Fatalf("warning = %q", freed.Warning)
	}
	if head, base := f.git(f.slot(1), "rev-parse", "HEAD"), f.git(f.main, "rev-parse", "origin/main"); head != base {
		t.Fatalf("dev-1 is at %s, want origin/main at %s", head, base)
	}
	// The base does not ignore what the branch did, so it sees those files.
	if status := f.git(f.slot(1), "status", "--porcelain"); status != "?? data/\n?? local.db" {
		t.Fatalf("status of dev-1 =\n%s\nwant only the files the branch ignores", status)
	}
	for _, kept := range []string{"local.db", "data/cache.db"} {
		if _, err := os.Stat(filepath.Join(f.slot(1), kept)); err != nil {
			t.Errorf("discarding deleted %s, which the branch ignores: %v", kept, err)
		}
	}
	for _, gone := range []string{".env", "data/new.txt", "scratch"} {
		if _, err := os.Stat(filepath.Join(f.slot(1), gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was a change on the branch and is still there (%v)", gone, err)
		}
	}
	if notes, _ := os.ReadFile(filepath.Join(f.slot(1), "notes.txt")); string(notes) != "the base's notes\n" {
		t.Errorf("notes.txt = %q, want the base's", notes)
	}
}

func TestDetachStashingKeepsEveryChangeInTheStash(t *testing.T) {
	f := changedFixture(t, 1)
	freed, err := f.repo.Detach(context.Background(), "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	f.assertDetachedAtBase(f.slot(1))
	top := f.git(f.main, "stash", "list", "-1", "--format=%H %gs")
	if !strings.HasPrefix(top, freed.Stash+" On me/work: dv detach from dev-1 [") {
		t.Fatalf("stash list top = %q, want the entry for %s with a dv message", top, freed.Stash)
	}
	if untracked := f.git(f.main, "show", "--name-only", "--format=", freed.Stash+"^3"); untracked != "untracked.txt" {
		t.Fatalf("stashed untracked files = %q", untracked)
	}

	f.git(f.slot(1), "checkout", "-q", "me/work")
	f.git(f.slot(1), "stash", "apply", "-q", "--index", freed.Stash)
	f.assertChanges(f.slot(1))
}

// The stash list is shared by every worktree. A hook pushes another
// worktree's changes the moment dv's entry lands, so dv's entry is no longer
// on top when dv looks for it.
func TestStashFindsItsOwnEntryWhenOthersPushAtOnce(t *testing.T) {
	f := changedFixture(t, 3)
	f.write(f.slot(2), "before.txt", "x")
	f.git(f.slot(2), "stash", "push", "-q", "--include-untracked", "--message", "foreign before")
	f.write(f.slot(3), "after.txt", "x")
	hook := filepath.Join(f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir"), "hooks", "reference-transaction")
	marker := filepath.Join(f.dir, "pushed")
	f.write(filepath.Dir(hook), filepath.Base(hook), `#!/bin/sh
[ "$1" = committed ] || exit 0
grep -q ' refs/stash$' || exit 0
[ -e '`+marker+`' ] && exit 0
: > '`+marker+`'
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX GIT_COMMON_DIR
cd '`+f.slot(3)+`' && git stash push -q --include-untracked --message 'foreign after'
`)
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}

	freed, err := f.repo.Detach(context.Background(), "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	subjects := f.git(f.main, "stash", "list", "--format=%gs")
	if !strings.HasPrefix(subjects, "On (no branch): foreign after\nOn me/work: dv detach from dev-1 [") || !strings.HasSuffix(subjects, "\nOn (no branch): foreign before") {
		t.Fatalf("stash list =\n%s\nwant the hook's entry on top of dv's", subjects)
	}
	if ours := f.git(f.main, "stash", "list", "--format=%H", "--skip=1", "-1"); freed.Stash != ours {
		t.Fatalf("freed.Stash = %s, want dv's own entry %s", freed.Stash, ours)
	}
}

func TestFailedDetachPutsStashedChangesBack(t *testing.T) {
	f := changedFixture(t, 2)
	f.write(f.slot(2), "other.txt", "x")
	f.git(f.slot(2), "stash", "push", "-q", "--include-untracked", "--message", "someone else's")
	before := f.stashList()
	f.breakBase()

	freed, err := f.repo.Detach(context.Background(), "me/work", StashChanges)
	if err == nil {
		t.Fatal("detached at a base whose tree is missing")
	}
	if freed != (Freed{}) {
		t.Fatalf("freed = %+v after a failure that put everything back", freed)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
	}
}

// holdRefUpdates installs a hook that holds every update of ref in f's
// worktrees once the transaction reaches state, first creating started, so a
// test can end git's context while git is still at work.
func (f *fixture) holdRefUpdates(ref, state, started string) {
	f.t.Helper()
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(filepath.Join(common, "hooks"), "reference-transaction", `#!/bin/sh
[ "$1" = `+state+` ] || exit 0
grep -q ' `+ref+`$' || exit 0
touch '`+started+`'
sleep 2
`)
	if err := os.Chmod(filepath.Join(common, "hooks", "reference-transaction"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// cancelOnceCreated returns a context that ends once started exists.
func cancelOnceCreated(t *testing.T, started string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer cancel()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				return
			}
		}
	}()
	return ctx
}

// A signal ends dv's context while git checks out the base ref. The detach
// must say it failed, since dev-1 still holds the branch, and name the stash
// entry holding the changes.
func TestCancelledDetachSaysTheWorktreeKeptTheBranch(t *testing.T) {
	f := changedFixture(t, 1)
	started := filepath.Join(f.dir, "checkout-started")
	f.holdRefUpdates("HEAD", "prepared", started)

	freed, err := f.repo.Detach(cancelOnceCreated(t, started), "me/work", StashChanges)
	if err == nil {
		t.Fatalf("the detach reported success (warning %q)", freed.Warning)
	}
	if head := f.git(f.slot(1), "symbolic-ref", "--short", "HEAD"); head != "me/work" {
		t.Fatalf("dev-1 is on %q; the test means the checkout to stop before HEAD moved", head)
	}
	if freed.Stash == "" || !strings.Contains(err.Error(), freed.Stash) {
		t.Fatalf("err = %v, freed = %+v; want both to name the stash entry", err, freed)
	}
	if untracked := f.git(f.main, "show", "--name-only", "--format=", freed.Stash+"^3"); untracked != "untracked.txt" {
		t.Fatalf("the stash entry holds untracked files %q", untracked)
	}
}

// A signal ends dv's context once git has stored the stash entry but before
// git stash returns. The entry's commit is the only way to it, so the
// failure must name it.
func TestCancelledStashNamesTheEntryGitStored(t *testing.T) {
	f := changedFixture(t, 1)
	started := filepath.Join(f.dir, "stash-stored")
	f.holdRefUpdates("refs/stash", "committed", started)

	freed, err := f.repo.Detach(cancelOnceCreated(t, started), "me/work", StashChanges)
	if err == nil {
		t.Fatalf("the detach reported success (warning %q)", freed.Warning)
	}
	stored := f.git(f.main, "rev-parse", "refs/stash")
	if freed.Stash != stored || !strings.Contains(err.Error(), stored) {
		t.Fatalf("err = %v, freed = %+v; want both to name %s", err, freed, stored)
	}
}

func TestFailedDetachDiscardsNothing(t *testing.T) {
	f := changedFixture(t, 1)
	f.breakBase()
	if _, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges); err == nil {
		t.Fatal("detached at a base whose tree is missing")
	}
	f.assertChanges(f.slot(1))
}

func TestParkThatFailsLeavesNoMark(t *testing.T) {
	f := changedFixture(t, 1)
	if _, err := f.repo.Park(context.Background(), "me/work", RefuseChanges); !errors.Is(err, ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	if f.snap().Branches["me/work"].Parked {
		t.Fatal("a park that failed left the branch marked")
	}
	f.assertChanges(f.slot(1))
}

func TestRemoveStashingReportsWhatBringsItBack(t *testing.T) {
	f := changedFixture(t, 1)
	tip := f.git(f.main, "rev-parse", "me/work")
	freed, err := f.repo.Remove(context.Background(), "me/work", StashChanges)
	if err != nil {
		t.Fatal(err)
	}
	if f.snap().Branches["me/work"] != nil {
		t.Fatal("branch still exists")
	}
	f.assertDetachedAtBase(f.slot(1))
	if freed.Commit != tip || freed.Worktree != f.slot(1) || freed.Stash == "" {
		t.Fatalf("freed = %+v, want commit %s, dev-1 and a stash", freed, tip)
	}

	f.git(f.main, "branch", "me/work", freed.Commit)
	f.git(f.slot(1), "checkout", "-q", "me/work")
	f.git(f.slot(1), "stash", "apply", "-q", "--index", freed.Stash)
	f.assertChanges(f.slot(1))
}

// lockBranchRef creates the lock file another git process holds while it
// updates the branch's ref.
func (f *fixture) lockBranchRef(branch string) {
	f.t.Helper()
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(filepath.Join(common, "refs", "heads"), branch+".lock", "")
}

// git stores a stash entry and cleans the worktree before it updates HEAD,
// so a locked branch ref makes the push fail with the entry already stored.
func TestStashThatGitStoresThenFailsPutsChangesBack(t *testing.T) {
	f := changedFixture(t, 1)
	before := f.stashList()
	f.lockBranchRef("me/work")

	freed, err := f.repo.Detach(context.Background(), "me/work", StashChanges)
	if err == nil {
		t.Fatal("detached despite the failed stash")
	}
	if freed != (Freed{}) {
		t.Fatalf("freed = %+v after a failure that put everything back", freed)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
	}
}

func TestFailedRemovePutsTheBranchBack(t *testing.T) {
	f := changedFixture(t, 1)
	before := f.stashList()
	// Another git process takes the branch's ref the moment dev-1 detaches
	// at the base ref, so deleting the branch fails after the worktree is
	// free.
	base := f.git(f.main, "rev-parse", "origin/main")
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	hook := filepath.Join(common, "hooks", "reference-transaction")
	f.write(filepath.Dir(hook), filepath.Base(hook), `#!/bin/sh
[ "$1" = committed ] || exit 0
while read -r old new ref; do
	if [ "$ref" = HEAD ] && [ "$new" = `+base+` ]; then
		: > '`+filepath.Join(common, "refs", "heads", "me", "work.lock")+`'
	fi
done
`)
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}

	freed, err := f.repo.Remove(context.Background(), "me/work", StashChanges)
	if err == nil || !strings.Contains(err.Error(), "remove me/work") {
		t.Fatalf("err = %v, want deleting the branch to fail", err)
	}
	if freed != (Freed{}) {
		t.Fatalf("freed = %+v after a failure that put everything back", freed)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
	}
}

func TestRemoveRefusesChangesUnlessAsked(t *testing.T) {
	f := changedFixture(t, 1)
	if _, err := f.repo.Remove(context.Background(), "me/work", RefuseChanges); !errors.Is(err, ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	if f.snap().Branches["me/work"] == nil {
		t.Fatal("removed the branch anyway")
	}
	f.assertChanges(f.slot(1))
}

func TestDropStashEntryStoresBackAnEntryDroppedInItsPlace(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.write(f.slot(1), "ours.txt", "x")
	f.git(f.slot(1), "stash", "push", "-q", "--include-untracked", "--message", "ours")
	ours := f.git(f.main, "rev-parse", "refs/stash")
	f.write(f.slot(2), "theirs.txt", "x")
	f.git(f.slot(2), "stash", "push", "-q", "--include-untracked", "--message", "theirs")
	theirs := f.git(f.main, "rev-parse", "refs/stash")

	// Ours was on top when its position was read; theirs landed since.
	if err := dropStashEntry(ctx, f.main, ours, 0); err != nil {
		t.Fatal(err)
	}
	if got := f.git(f.main, "stash", "list", "--format=%H %gs"); got != theirs+" On (no branch): theirs" {
		t.Fatalf("stash list = %q, want only theirs", got)
	}
}

// Actions run at once from the interface. The pool takes turns where they
// share state: two checkouts must not choose the same free worktree, and
// stashes from several worktrees must each find their own entry.
func TestPoolChangesRunningAtOnceTakeTurns(t *testing.T) {
	f := newFixture(t, 4)
	ctx := context.Background()
	for _, branch := range []string{"me/a", "me/b"} {
		f.branch(branch)
	}
	f.git(f.slot(3), "checkout", "-q", "-b", "me/c", "origin/main")
	f.git(f.slot(4), "checkout", "-q", "-b", "me/d", "origin/main")
	f.write(f.slot(3), "c.txt", "c")
	f.write(f.slot(4), "d.txt", "d")

	var running sync.WaitGroup
	paths, checkoutErrs := make([]string, 2), make([]error, 2)
	stashes, detachErrs := make([]string, 2), make([]error, 2)
	for i, branch := range []string{"me/a", "me/b"} {
		running.Add(1)
		go func() {
			defer running.Done()
			res, err := f.repo.Checkout(ctx, branch)
			paths[i], checkoutErrs[i] = res.Path, err
		}()
	}
	for i, branch := range []string{"me/c", "me/d"} {
		running.Add(1)
		go func() {
			defer running.Done()
			freed, err := f.repo.Detach(ctx, branch, StashChanges)
			stashes[i], detachErrs[i] = freed.Stash, err
		}()
	}
	running.Wait()
	for _, err := range append(checkoutErrs, detachErrs...) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if paths[0] == paths[1] {
		t.Fatalf("both checkouts chose %s", paths[0])
	}
	for i, file := range []string{"c.txt", "d.txt"} {
		if got := f.git(f.main, "show", "--name-only", "--format=", stashes[i]+"^3"); got != file {
			t.Fatalf("stash %s holds %q, want %s", stashes[i], got, file)
		}
	}
}

// stalledRuntime is an agent runtime that does not answer until released.
type stalledRuntime struct {
	asked, release chan struct{}
}

func (stalledRuntime) Name() string    { return "stalled" }
func (stalledRuntime) Installed() bool { return true }
func (r stalledRuntime) Sessions(ctx context.Context) ([]Session, error) {
	select {
	case r.asked <- struct{}{}:
	default:
	}
	select {
	case <-r.release:
	case <-ctx.Done():
	}
	return nil, nil
}

// A checkout asks the agent runtimes which worktrees have sessions. Asking
// can take seconds, and other actions' git work goes on meanwhile.
func TestASlowRuntimeHoldsUpNoOtherAction(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.git(f.slot(1), "checkout", "-q", "-b", "me/a", "origin/main")
	f.branch("me/b")
	stalled := stalledRuntime{asked: make(chan struct{}, 1), release: make(chan struct{})}
	registerRuntimes(t, stalled)

	checkout := make(chan error, 1)
	go func() {
		_, err := f.repo.Checkout(ctx, "me/b")
		checkout <- err
	}()
	<-stalled.asked
	detach := make(chan error, 1)
	go func() {
		_, err := f.repo.Detach(ctx, "me/a", RefuseChanges)
		detach <- err
	}()
	select {
	case err := <-detach:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the detach waited for the checkout's question to the runtimes")
	}

	close(stalled.release)
	if err := <-checkout; err != nil {
		t.Fatal(err)
	}
}

func TestStakeNamesWhatIsAtStake(t *testing.T) {
	f := changedFixture(t, 2)
	ctx := context.Background()
	f.git(f.main, "branch", "me/merged", "origin/main")
	snap := f.snap()
	statuses := map[string]Status{f.slot(1): StatusOf(ctx, f.slot(1))}
	sessions := map[string][]Session{f.slot(1): {{Runtime: "claude", Activity: ActivityBusy}}}

	work, err := f.repo.Stake(ctx, snap, "me/work", statuses, sessions)
	if err != nil {
		t.Fatal(err)
	}
	if work.Worktree != f.slot(1) || work.OnlyOnBranch != 1 || work.Status.Files != 3 || len(work.Sessions) != 1 {
		t.Fatalf("stake = %+v, want dev-1, 1 commit only here, 3 changes, 1 session", work)
	}
	merged, err := f.repo.Stake(ctx, snap, "me/merged", statuses, sessions)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Worktree != "" || merged.OnlyOnBranch != 0 || !merged.RemoveAtOnce() {
		t.Fatalf("stake = %+v, want nothing at stake", merged)
	}

	// A commit another local branch also reaches is not only on this one.
	f.git(f.main, "branch", "me/copy", "me/work")
	if again, _ := f.repo.Stake(ctx, f.snap(), "me/work", statuses, sessions); again.OnlyOnBranch != 0 {
		t.Fatalf("only on branch = %d with me/copy holding the commit too", again.OnlyOnBranch)
	}
}

// Two branches point at the same unpushed commit. While an action removes
// one, an interface shows it removed, and the other's stake, read from what
// the interface shows, must count the commit as only on the other: removing
// both leaves it on no ref.
func TestStakeCountsOnlyTheBranchesTheSnapshotKeeps(t *testing.T) {
	f := changedFixture(t, 1)
	ctx := context.Background()
	f.git(f.main, "branch", "me/copy", "me/work")
	snap := f.snap()

	both, err := f.repo.Stake(ctx, snap, "me/copy", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if both.OnlyOnBranch != 0 {
		t.Fatalf("only on me/copy = %d while me/work holds its commit too", both.OnlyOnBranch)
	}
	removing, err := f.repo.Stake(ctx, snap.With(Removed("me/work")), "me/copy", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if removing.OnlyOnBranch != 1 || removing.RemoveAtOnce() {
		t.Fatalf("stake = %+v with me/work being removed, want its commit only on me/copy", removing)
	}

	// A branch the snapshot holds before git does reaches nothing.
	creating, err := f.repo.Stake(ctx, snap.With(Removed("me/work"), CheckedOut("me/new", f.slot(1))), "me/copy", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if creating.OnlyOnBranch != 1 {
		t.Fatalf("only on me/copy = %d with me/new not created yet", creating.OnlyOnBranch)
	}
}

func TestStakeDecidesWhenToAsk(t *testing.T) {
	clean := Status{CheckedAt: time.Now()}
	cases := []struct {
		name                     string
		stake                    Stake
		freeAtOnce, removeAtOnce bool
	}{
		{"not checked out", Stake{}, true, true},
		{"not checked out, commits only on the branch", Stake{OnlyOnBranch: 2}, true, false},
		{"clean and idle", Stake{Worktree: "dev-1", Status: clean}, true, true},
		{"uncommitted changes", Stake{Worktree: "dev-1", Status: Status{Dirty: true, Files: 1, CheckedAt: time.Now()}}, false, false},
		{"a session", Stake{Worktree: "dev-1", Status: clean, Sessions: []Session{{Activity: ActivityIdle}}}, false, false},
		{"unreadable status", Stake{Worktree: "dev-1", Status: Status{Err: "index locked", CheckedAt: time.Now()}}, false, false},
		{"status never read", Stake{Worktree: "dev-1"}, false, false},
	}
	for _, c := range cases {
		if got := c.stake.FreeAtOnce(); got != c.freeAtOnce {
			t.Errorf("%s: free at once = %v, want %v", c.name, got, c.freeAtOnce)
		}
		if got := c.stake.RemoveAtOnce(); got != c.removeAtOnce {
			t.Errorf("%s: remove at once = %v, want %v", c.name, got, c.removeAtOnce)
		}
	}
}
