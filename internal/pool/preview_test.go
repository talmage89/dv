package pool

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// previewFixture checks me/feature out in dev-1 with three commits of its
// own: two files added, one renamed, and a binary file. origin/main then
// moves on with a change of its own, which the branch's preview must not
// count.
func previewFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, 1)
	work := f.slot(1)
	f.git(work, "checkout", "-q", "-b", "me/feature", "origin/main")
	f.write(work, "src/retry.go", "one\ntwo\nthree\n")
	f.write(work, "src/old.go", "a\nb\n")
	f.git(work, "add", ".")
	f.git(work, "commit", "-qm", "feat: retry")
	f.git(work, "mv", "src/old.go", "src/new.go")
	f.git(work, "commit", "-qm", "refactor: rename old to new")
	f.write(work, "logo.png", "\x00\x01\x02binary")
	f.git(work, "add", ".")
	f.git(work, "commit", "-qm", "chore: add a logo")

	f.write(f.main, "README.md", "hello\nagain\n")
	f.git(f.main, "commit", "-qam", "docs: on main since")
	f.git(f.main, "push", "-q", "origin", "main")
	f.git(f.main, "fetch", "-q", "origin")
	return f
}

func TestCommitsAheadListsTheBranchsOwnNewestFirst(t *testing.T) {
	f := previewFixture(t)
	commit := f.snap().Branches["me/feature"].Commit

	commits, err := f.repo.CommitsAhead(context.Background(), commit, 2)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, c := range commits {
		subjects = append(subjects, c.Subject)
		if len(c.Hash) < 7 || c.Time.IsZero() {
			t.Errorf("commit %+v lacks its hash or time", c)
		}
	}
	if want := []string{"chore: add a logo", "refactor: rename old to new"}; !slices.Equal(subjects, want) {
		t.Fatalf("subjects = %q, want %q", subjects, want)
	}
}

func TestFilesChangedCountsAgainstTheMergeBase(t *testing.T) {
	f := previewFixture(t)
	commit := f.snap().Branches["me/feature"].Commit

	files, err := f.repo.FilesChanged(context.Background(), commit)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]FileChange{}
	for _, file := range files {
		byPath[file.Path] = file
	}
	if _, ok := byPath["README.md"]; ok {
		t.Errorf("the base's own change counts as the branch's: %+v", files)
	}
	if got := byPath["src/retry.go"]; got.Added != 3 || got.Removed != 0 || got.Binary {
		t.Errorf("src/retry.go = %+v, want 3 added", got)
	}
	if got, ok := byPath["src/new.go"]; !ok || got.Added != 2 {
		t.Errorf("the renamed file = %+v (listed %v), want it under its new path with 2 added", got, ok)
	}
	if got := byPath["logo.png"]; !got.Binary {
		t.Errorf("logo.png = %+v, want binary", got)
	}
	if len(files) != 3 {
		t.Errorf("files = %+v, want three", files)
	}
}

func TestParseNumstatReadsRenamesAndBinaries(t *testing.T) {
	out := "4\t1\tsrc/a.go\x00-\t-\timg.png\x000\t0\t\x00old/b.go\x00new/b.go\x007\t2\tlast.go\x00"
	want := []FileChange{
		{Path: "src/a.go", Added: 4, Removed: 1},
		{Path: "img.png", Binary: true},
		{Path: "new/b.go"},
		{Path: "last.go", Added: 7, Removed: 2},
	}
	if got := parseNumstat([]byte(out)); !slices.Equal(got, want) {
		t.Fatalf("parseNumstat = %+v, want %+v", got, want)
	}
}

func TestPreviewOutputRunsWhereTheBranchIs(t *testing.T) {
	f := previewFixture(t)
	f.branch("me/idle")
	ctx := context.Background()
	const command = `printf '%s|%s|%s' "$DV_BRANCH" "$DV_WORKTREE" "$(pwd -P)"`

	out, err := f.repo.PreviewOutput(ctx, command, f.slot(1), "me/feature")
	if err != nil {
		t.Fatal(err)
	}
	if want := "me/feature|" + f.slot(1) + "|" + f.slot(1); string(out) != want {
		t.Errorf("checked out: %q, want %q", out, want)
	}

	out, err = f.repo.PreviewOutput(ctx, command, "", "me/idle")
	if err != nil {
		t.Fatal(err)
	}
	if want := "me/idle||" + f.main; string(out) != want {
		t.Errorf("not checked out: %q, want %q", out, want)
	}
}

func TestPreviewOutputStopsACommandThatRunsTooLong(t *testing.T) {
	f := newFixture(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	started := time.Now()
	out, err := f.repo.PreviewOutput(ctx, "echo started; sleep 600 & wait", "", "main")
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("err = %v, want it to say the command took too long", err)
	}
	if elapsed := time.Since(started); elapsed > time.Minute {
		t.Fatalf("stopping took %s, as if dv waited for the command's ten-minute child", elapsed)
	}
	if !strings.Contains(string(out), "started") {
		t.Errorf("output before the stop = %q", out)
	}
}
