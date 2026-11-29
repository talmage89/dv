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

// A file the branch ignores but the base ref tracks takes the base ref's
// copy, as DiscardChanges and the sweep's prompt say: the forced checkout
// writes it.
func TestDiscardingGivesAnIgnoredFileTheBaseTracksTheBasesCopy(t *testing.T) {
	f := discardFixture(t, func(f *fixture) {
		f.write(f.main, "local.db", "the base's seed\n")
		f.git(f.main, "add", "local.db")
		f.git(f.main, "commit", "-qm", "seed the database")
	}, func(f *fixture) {
		f.git(f.slot(1), "rm", "-q", "--cached", "local.db")
		f.write(f.slot(1), ".gitignore", "local.db\n")
		f.git(f.slot(1), "add", ".gitignore")
		f.git(f.slot(1), "commit", "-qm", "stop tracking the database")
		f.write(f.slot(1), "local.db", "the user's data\n")
		f.write(f.slot(1), "README.md", "edited\n")
	})

	f.assertDiscardedCleanly()
	if got, _ := os.ReadFile(filepath.Join(f.slot(1), "local.db")); string(got) != "the base's seed\n" {
		t.Errorf("local.db = %q, want the base's copy", got)
	}
}

// discardFixture is a fixture whose dev-1 holds me/work, made from
// origin/main once base has committed to main and pushed; branch then makes
// the branch's own commits and changes.
func discardFixture(t *testing.T, base, branch func(f *fixture)) *fixture {
	t.Helper()
	f := newFixture(t, 1)
	base(f)
	f.git(f.main, "push", "-q", "origin", "main")
	f.git(f.slot(1), "fetch", "-q", "origin")
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	branch(f)
	return f
}

// assertDiscardedCleanly fails unless discarding the changes on me/work
// reported no failure and no warning, and left dev-1 clean.
func (f *fixture) assertDiscardedCleanly() {
	f.t.Helper()
	freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
	if err != nil || freed.Warning != "" {
		f.t.Fatalf("freed = %+v, err = %v", freed, err)
	}
	if status := f.git(f.slot(1), "status", "--porcelain"); status != "" {
		f.t.Fatalf("dev-1 is not clean after the discard:\n%s", status)
	}
}

// The base tracks vendor as a symbolic link to a directory outside every
// worktree; the branch made vendor a directory holding an untracked file of
// the same name as one in the link's target. Discarding must reach nothing
// through the link, nor take the link itself.
func TestDiscardingReachesNothingThroughASymlinkTheBaseTracks(t *testing.T) {
	var shared string
	f := discardFixture(t, func(f *fixture) {
		shared = filepath.Join(f.root, "shared")
		f.write(shared, "new.txt", "outside every worktree\n")
		if err := os.Symlink("../shared", filepath.Join(f.main, "vendor")); err != nil {
			t.Fatal(err)
		}
		f.git(f.main, "add", "vendor")
		f.git(f.main, "commit", "-qm", "vendor is a link")
	}, func(f *fixture) {
		f.git(f.slot(1), "rm", "-q", "vendor")
		f.write(f.slot(1), "vendor/a.txt", "tracked on the branch\n")
		f.git(f.slot(1), "add", "vendor/a.txt")
		f.git(f.slot(1), "commit", "-qm", "vendor is a directory")
		f.write(f.slot(1), "vendor/new.txt", "untracked on the branch\n")
	})

	f.assertDiscardedCleanly()
	if got, _ := os.ReadFile(filepath.Join(shared, "new.txt")); string(got) != "outside every worktree\n" {
		t.Errorf("the file outside the worktree reads %q after the discard", got)
	}
	if info, err := os.Lstat(filepath.Join(f.slot(1), "vendor")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("vendor is no longer the symbolic link the base tracks (%v)", err)
	}
}

// On a case-insensitive file system a path that differs from a tracked one
// only in letter case is the tracked file. Discarding must leave the base's
// file and the worktree clean: git sees to that when core.ignorecase is on,
// and dv must when it is off, as in a repository copied from a
// case-sensitive volume.
func TestDiscardingKeepsWhatALetterCaseMatchMakesTracked(t *testing.T) {
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(probe, "A")); err != nil {
		t.Skip("the file system is case-sensitive")
	}
	for _, test := range []struct {
		name, ignoreCase, tracked, untracked string
	}{
		{"a file", "true", "notes.txt", "Notes.txt"},
		{"a directory", "false", "docs/guide.md", "Docs/guide.md"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := discardFixture(t, func(f *fixture) {
				f.git(f.main, "config", "core.ignorecase", test.ignoreCase)
				f.write(f.main, test.tracked, "the base's copy\n")
				f.git(f.main, "add", test.tracked)
				f.git(f.main, "commit", "-qm", "add "+test.tracked)
			}, func(f *fixture) {
				f.git(f.slot(1), "rm", "-q", test.tracked)
				f.git(f.slot(1), "commit", "-qm", "drop "+test.tracked)
				f.write(f.slot(1), test.untracked, "untracked on the branch\n")
			})

			freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
			if err != nil || freed.Warning != "" {
				t.Fatalf("freed = %+v, err = %v", freed, err)
			}
			if got, _ := os.ReadFile(filepath.Join(f.slot(1), test.tracked)); string(got) != "the base's copy\n" {
				t.Errorf("%s = %q, want the base's copy", test.tracked, got)
			}
			// With core.ignorecase off, git itself misreads the worktree. The
			// untracked cache dv recorded while it was off would answer for
			// the directory, as it was then, whenever its date allows, so
			// git reads the files themselves.
			f.git(f.main, "config", "core.ignorecase", "true")
			if status := f.git(f.slot(1), "-c", "core.untrackedCache=false", "status", "--porcelain"); status != "" {
				t.Errorf("dev-1 is not clean after the discard:\n%s", status)
			}
		})
	}
}

// The branch has an untracked file where the base tracks a directory, which
// the checkout puts in its place. There is nothing left to remove, so
// nothing to warn about.
func TestDiscardingLeavesTheDirectoryTheBaseTracksAtAnUntrackedFile(t *testing.T) {
	f := discardFixture(t, func(f *fixture) {
		f.write(f.main, "docs/readme.md", "the base's docs\n")
		f.git(f.main, "add", "docs")
		f.git(f.main, "commit", "-qm", "docs")
	}, func(f *fixture) {
		f.git(f.slot(1), "rm", "-rq", "docs")
		f.git(f.slot(1), "commit", "-qm", "no docs")
		f.write(f.slot(1), "docs", "an untracked file named docs\n")
	})

	f.assertDiscardedCleanly()
	if got, _ := os.ReadFile(filepath.Join(f.slot(1), "docs", "readme.md")); string(got) != "the base's docs\n" {
		t.Errorf("docs/readme.md = %q, want the base's", got)
	}
}

// Each file that the branch's own rules ignored stays, whichever rule
// ignored it, and every file they did not ignore goes.
func TestDiscardingKeepsWhatEveryIgnoreRuleOfTheBranchIgnores(t *testing.T) {
	branchIgnores := ".env\n*.log\n!keep.log\nbuild/*\n!build/keep/\n"
	f := discardFixture(t, func(*fixture) {}, func(f *fixture) {
		f.write(f.slot(1), "sub/.gitignore", "*.cache\n")
		f.write(f.slot(1), ".gitignore", branchIgnores)
		f.git(f.slot(1), "add", ".")
		f.git(f.slot(1), "commit", "-qm", "the branch's ignore rules")
	})
	worktree := f.slot(1)
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(common, "info/exclude", "private.txt\n")
	f.write(worktree, "sub/x.cache", "ignored by a nested .gitignore\n")
	f.write(worktree, "sub/y.txt", "untracked\n")
	f.write(worktree, "a.log", "ignored\n")
	f.write(worktree, "keep.log", "untracked: a negated rule\n")
	f.write(worktree, "build/out.bin", "ignored\n")
	f.write(worktree, "build/keep/k.txt", "untracked: a negated directory\n")
	f.write(worktree, "private.txt", "ignored by info/exclude\n")
	f.write(worktree, "loose/.gitignore", "secret.txt\n")
	f.write(worktree, "loose/secret.txt", "ignored by an untracked .gitignore\n")
	f.write(worktree, "loose/other.txt", "untracked\n")
	f.git(worktree, "init", "-q", "nested")
	f.write(worktree, "nested/inner.txt", "inside a nested repository\n")
	f.write(worktree, ".gitignore", branchIgnores+"local.db\n")
	f.write(worktree, "local.db", "ignored by an uncommitted rule\n")

	freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
	if err != nil || freed.Warning != "" {
		t.Fatalf("freed = %+v, err = %v", freed, err)
	}
	for _, kept := range []string{"sub/x.cache", "a.log", "build/out.bin", "private.txt", "loose/secret.txt", "nested/inner.txt", "local.db"} {
		if _, err := os.Lstat(filepath.Join(worktree, kept)); err != nil {
			t.Errorf("%s, which the branch ignored, is gone: %v", kept, err)
		}
	}
	for _, gone := range []string{"sub/y.txt", "keep.log", "build/keep", "loose/.gitignore", "loose/other.txt"} {
		if _, err := os.Lstat(filepath.Join(worktree, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was untracked on the branch and is still there (%v)", gone, err)
		}
	}
}

// A worktree in the middle of a conflicted merge is freed with the merge
// abandoned, its untracked file gone and its ignored file kept.
func TestDiscardingAbandonsAMergeInProgress(t *testing.T) {
	f := discardFixture(t, func(*fixture) {}, func(f *fixture) {
		f.write(f.slot(1), "README.md", "mine\n")
		f.git(f.slot(1), "commit", "-qam", "mine")
		f.git(f.main, "checkout", "-q", "-b", "me/other", "origin/main")
		f.write(f.main, "README.md", "theirs\n")
		f.git(f.main, "commit", "-qam", "theirs")
		f.git(f.main, "checkout", "-q", "main")
	})
	worktree := f.slot(1)
	if out, err := exec.Command("git", "-C", worktree, "merge", "me/other").CombinedOutput(); err == nil {
		t.Fatalf("the merge did not conflict:\n%s", out)
	}
	f.write(worktree, "scratch.txt", "untracked\n")
	f.write(worktree, ".env", "ignored\n")

	freed, err := f.repo.Detach(context.Background(), "me/work", DiscardChanges)
	if err != nil || freed.Warning != "" {
		t.Fatalf("freed = %+v, err = %v", freed, err)
	}
	f.assertDetachedAtBase(worktree)
	if _, err := os.Stat(filepath.Join(worktree, "scratch.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scratch.txt was untracked and is still there (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".env")); err != nil {
		t.Errorf(".env was ignored and is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.git(worktree, "rev-parse", "--absolute-git-dir"), "MERGE_HEAD")); err == nil {
		t.Error("the merge is still in progress")
	}
}

// removeFile goes through no symbolic link to reach a file, deletes a link
// rather than what it points to, and deletes no directory.
func TestRemoveFileGoesThroughNoSymbolicLink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree, outside := filepath.Join(dir, "worktree"), filepath.Join(dir, "outside")
	for _, made := range []string{filepath.Join(worktree, "real", "dir"), filepath.Join(worktree, "empty"), outside} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"link":           outside,
		"real/dir/link":  outside,
		"link-to-victim": victim,
	} {
		if err := os.Symlink(target, filepath.Join(worktree, link)); err != nil {
			t.Fatal(err)
		}
	}

	for _, through := range []string{"link/victim.txt", "real/dir/link/victim.txt", "../outside/victim.txt"} {
		if err := removeFile(worktree, through); err == nil {
			t.Errorf("removeFile(%s) reported success", through)
		}
	}
	if err := removeFile(worktree, "real/dir/link/victim.txt"); err == nil || err.Error() != "real/dir/link/victim.txt is beyond the symbolic link real/dir/link" {
		t.Errorf("removeFile through a link says %v; want it to name the link", err)
	}
	if err := removeFile(worktree, "empty"); err == nil {
		t.Error("removeFile deleted a directory")
	}
	if err := removeFile(worktree, "link-to-victim"); err != nil {
		t.Errorf("removeFile(link-to-victim) = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(worktree, "link-to-victim")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link is still there (%v)", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("deleting a link, or a path through one, reached the file outside: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "empty")); err != nil {
		t.Errorf("the directory is gone: %v", err)
	}
}

// removeEmptyParents removes empty directories, and never a symbolic link or
// a file standing where it expects a directory.
func TestRemoveEmptyParentsRemovesOnlyDirectories(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree, outside := filepath.Join(dir, "worktree"), filepath.Join(dir, "outside")
	for _, made := range []string{filepath.Join(worktree, "a", "b"), outside} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(worktree, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, emptied := range []string{"a/b", "link", "file"} {
		removeEmptyParents(worktree, emptied)
	}
	if _, err := os.Lstat(filepath.Join(worktree, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty directories are still there (%v)", err)
	}
	for _, kept := range []string{filepath.Join(worktree, "link"), filepath.Join(worktree, "file"), outside} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s is gone: %v", kept, err)
		}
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
// test can end git's context while git is still at work. It holds until the
// test ends, or for two minutes at most, however slow the machine.
func (f *fixture) holdRefUpdates(ref, state, started string) {
	f.t.Helper()
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(filepath.Join(common, "hooks"), "reference-transaction", `#!/bin/sh
[ "$1" = `+state+` ] || exit 0
grep -q ' `+ref+`$' || exit 0
touch '`+started+`'
`+holdUntilTheTestEnds(f.t, started)+`
`)
	if err := os.Chmod(filepath.Join(common, "hooks", "reference-transaction"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// holdUntilTheTestEnds is a line of shell that waits until the test ends, or
// two minutes at most, for a hook that must still be at work when the test
// acts, however slow the machine. name tells its release file apart.
func holdUntilTheTestEnds(t *testing.T, name string) string {
	t.Helper()
	released := name + ".released"
	t.Cleanup(func() { _ = os.WriteFile(released, nil, 0o644) })
	return "i=0; while [ ! -e '" + released + "' ] && [ $i -lt 1200 ]; do sleep 0.1; i=$((i+1)); done"
}

// cancelOnceCreated returns a context that ends once started exists, however
// long that takes, or when the test ends.
func cancelOnceCreated(t *testing.T, started string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testEnded := make(chan struct{})
	t.Cleanup(func() { close(testEnded); cancel() })
	go func() {
		defer cancel()
		for {
			if _, err := os.Stat(started); err == nil {
				return
			}
			select {
			case <-testEnded:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return ctx
}

// A signal ends dv's context while git checks out the base ref. The detach
// must say it failed, since dev-1 still holds the branch, and name the stash
// entry holding the changes, which stay there rather than go back over the
// files the checkout left at the base ref.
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
	if _, err := os.Stat(filepath.Join(f.slot(1), "untracked.txt")); err == nil {
		t.Fatal("dv put stashed changes back over the files the cancelled checkout left")
	}
	left := LeftBehind(err)
	if len(left) != 2 || !strings.Contains(left[0], "git checkout --force me/work") || !strings.Contains(left[1], freed.Stash) {
		t.Fatalf("left behind %q; want the files partly at the base ref, then the stash entry", left)
	}
}

// A signal ends dv's context while git moves HEAD for a detach whose
// checkout changes no file, as when the branch's tree is the base ref's.
// Nothing is partly at the base ref, so the stashed changes go back, though
// the context has ended, and the failure says nothing about files to put
// back.
func TestCancelledDetachThatMovedNoFilePutsTheChangesBack(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	f.git(f.slot(1), "commit", "-q", "--allow-empty", "-m", "no change to any file")
	f.makeChanges(f.slot(1))
	before := f.stashList()
	started := filepath.Join(f.dir, "checkout-started")
	f.holdRefUpdates("HEAD", "prepared", started)

	freed, err := f.repo.Detach(cancelOnceCreated(t, started), "me/work", StashChanges)
	if err == nil {
		t.Fatalf("the detach reported success (warning %q)", freed.Warning)
	}
	if strings.Contains(err.Error(), "checkout --force") {
		t.Fatalf("err = %v; it tells the user to force a checkout over the changes dv put back", err)
	}
	if freed != (Freed{}) {
		t.Fatalf("freed = %+v, err = %v; want everything put back", freed, err)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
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

// A signal ends dv's context while git checks out the base ref for a park.
// The park fails, so the mark must come off, though the context that would
// have run git to take it off has ended.
func TestCancelledParkLeavesNoMark(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	started := filepath.Join(f.dir, "checkout-started")
	f.holdRefUpdates("HEAD", "prepared", started)

	_, err := f.repo.Park(cancelOnceCreated(t, started), "me/work", RefuseChanges)
	if err == nil {
		t.Fatal("the cancelled park reported success")
	}
	if f.snap().Branches["me/work"].Parked {
		t.Fatal("a park that was cancelled left the branch marked")
	}
	if !strings.Contains(err.Error(), "park me/work") {
		t.Fatalf("err = %v; want it to name the park", err)
	}
}

// A park is cancelled while another git process holds the repository's
// config, so the mark cannot come off. The failure must say the branch is
// left marked.
func TestCancelledParkThatKeepsItsMarkSaysSo(t *testing.T) {
	f := newFixture(t, 1)
	f.git(f.slot(1), "checkout", "-q", "-b", "me/work", "origin/main")
	started := filepath.Join(f.dir, "checkout-started")
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	hook := filepath.Join(common, "hooks", "reference-transaction")
	f.write(filepath.Dir(hook), filepath.Base(hook), `#!/bin/sh
[ "$1" = prepared ] || exit 0
grep -q ' HEAD$' || exit 0
: > '`+filepath.Join(common, "config.lock")+`'
touch '`+started+`'
`+holdUntilTheTestEnds(t, started)+`
`)
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := f.repo.Park(cancelOnceCreated(t, started), "me/work", RefuseChanges)
	if left := LeftBehind(err); len(left) != 1 || !strings.Contains(left[0], "me/work is still marked parked") {
		t.Fatalf("err = %v, left behind %q; want it to say the mark stayed", err, left)
	}
}

// A signal ends dv's context while git deletes the branch, after its
// worktree was freed and its changes stashed. Undoing that must run to the
// end: the branch checked out again with its changes, the stash as it was.
func TestCancelledRemovePutsTheBranchBack(t *testing.T) {
	f := changedFixture(t, 1)
	before := f.stashList()
	started := filepath.Join(f.dir, "delete-started")
	common := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	hook := filepath.Join(common, "hooks", "reference-transaction")
	f.write(filepath.Dir(hook), filepath.Base(hook), `#!/bin/sh
[ "$1" = prepared ] || exit 0
grep -q '^[0-9a-f]* 0* refs/heads/me/work$' || exit 0
touch '`+started+`'
`+holdUntilTheTestEnds(t, started)+`
`)
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}

	freed, err := f.repo.Remove(cancelOnceCreated(t, started), "me/work", StashChanges)
	if err == nil || !strings.Contains(err.Error(), "remove me/work") {
		t.Fatalf("err = %v, want deleting the branch to fail", err)
	}
	if freed != (Freed{}) || LeftBehind(err) != nil {
		t.Fatalf("freed = %+v, err = %v; want everything put back", freed, err)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
	}
}

// A signal ends dv's context once git has stored the stash entry and
// cleaned the worktree, while it updates the branch's reflog. The entry
// must go back into the worktree, though the context has ended.
func TestCancelledStashPutsTheChangesBack(t *testing.T) {
	f := changedFixture(t, 1)
	before := f.stashList()
	started := filepath.Join(f.dir, "stash-cleaned")
	f.holdRefUpdates("refs/heads/me/work", "prepared", started)

	freed, err := f.repo.Detach(cancelOnceCreated(t, started), "me/work", StashChanges)
	if err == nil || !strings.Contains(err.Error(), "stash the changes") {
		t.Fatalf("err = %v, want the stash to fail", err)
	}
	if freed != (Freed{}) {
		t.Fatalf("freed = %+v, err = %v; want everything put back", freed, err)
	}
	f.assertChanges(f.slot(1))
	if after := f.stashList(); after != before {
		t.Fatalf("stash list =\n%s\nwant it as it was:\n%s", after, before)
	}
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
			res, err := f.repo.Checkout(ctx, branch, nil)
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
		_, err := f.repo.Checkout(ctx, "me/b", nil)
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
	case <-time.After(time.Minute):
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
		name                                     string
		stake                                    Stake
		changesAtStake, freeAtOnce, removeAtOnce bool
	}{
		{"not checked out", Stake{}, false, true, true},
		{"not checked out, commits only on the branch", Stake{OnlyOnBranch: 2}, false, true, false},
		{"clean and idle", Stake{Worktree: "dev-1", Status: clean}, false, true, true},
		{"uncommitted changes", Stake{Worktree: "dev-1", Status: Status{Dirty: true, Files: 1, CheckedAt: time.Now()}}, true, false, false},
		{"a session", Stake{Worktree: "dev-1", Status: clean, Sessions: []Session{{Activity: ActivityIdle}}}, false, false, false},
		{"unreadable status", Stake{Worktree: "dev-1", Status: Status{Err: "index locked", CheckedAt: time.Now()}}, true, false, false},
		{"status never read", Stake{Worktree: "dev-1"}, true, false, false},
	}
	for _, c := range cases {
		if got := c.stake.ChangesAtStake(); got != c.changesAtStake {
			t.Errorf("%s: changes at stake = %v, want %v", c.name, got, c.changesAtStake)
		}
		if got := c.stake.FreeAtOnce(); got != c.freeAtOnce {
			t.Errorf("%s: free at once = %v, want %v", c.name, got, c.freeAtOnce)
		}
		if got := c.stake.RemoveAtOnce(); got != c.removeAtOnce {
			t.Errorf("%s: remove at once = %v, want %v", c.name, got, c.removeAtOnce)
		}
	}
}
