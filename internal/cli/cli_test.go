package cli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// silence discards stdout/stderr for the duration of a test.
func silence(t *testing.T) {
	t.Helper()
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devnull, devnull
	t.Cleanup(func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		devnull.Close()
	})
}

func cdFile(t *testing.T) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "cd")
	t.Setenv("DV_CD_FILE", f)
	return f
}

func readCD(t *testing.T, f string) string {
	t.Helper()
	data, err := os.ReadFile(f)
	if err != nil {
		return ""
	}
	return string(data)
}

func TestBranchArgumentChecksOutAndHandsOffDirectory(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Git(r.Main, "branch", "me/feature", "origin/main")
	f := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"me/feature"}, "test"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := readCD(t, f); got != r.Slot(1) {
		t.Fatalf("cd = %q, want %q", got, r.Slot(1))
	}
}

func TestMainAndNew(t *testing.T) {
	r := testrepo.New(t, 1)
	f := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"main"}, "test"); code != 0 || readCD(t, f) != r.Main {
		t.Fatalf("dv main: exit %d, cd %q", code, readCD(t, f))
	}
	if code := Main(context.Background(), []string{"new", "me/fresh"}, "test"); code != 0 || readCD(t, f) != r.Slot(1) {
		t.Fatalf("dv new: exit %d, cd %q", code, readCD(t, f))
	}
}

func TestRemovedCommandsExplainThemselves(t *testing.T) {
	testrepo.New(t, 1)
	silence(t)
	for _, args := range [][]string{{"tidy"}, {"init", "3"}, {"3"}, {"branches"}} {
		if code := Main(context.Background(), args, "test"); code != 2 {
			t.Errorf("dv %s: exit %d, want 2", strings.Join(args, " "), code)
		}
	}
}

// Shells opened before the upgrade still have the old wrapper, which calls
// `dv __resolve_path` and treats exit 99 as "run me normally".
func TestLegacyResolvePath(t *testing.T) {
	r := testrepo.New(t, 1)
	t.Setenv("DV_CD_FILE", "")
	silence(t)
	for _, sub := range []string{"run", "prune", "config", "ls", "tidy", "--help", "sync"} {
		if code := Main(context.Background(), []string{"__resolve_path", sub}, "test"); code != exitLegacyPassthrough {
			t.Errorf("__resolve_path %s: exit %d, want %d", sub, code, exitLegacyPassthrough)
		}
	}
	// A cd target prints the directory on stdout.
	out := captureStdout(t, func() {
		if code := Main(context.Background(), []string{"__resolve_path", "main"}, "test"); code != 0 {
			t.Errorf("exit %d", code)
		}
	})
	if strings.TrimSpace(out) != r.Main {
		t.Fatalf("stdout = %q, want %q", out, r.Main)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = wr
	fn()
	os.Stdout = old
	wr.Close()
	data, _ := io.ReadAll(rd)
	return string(data)
}

func TestShellInitParses(t *testing.T) {
	for _, sh := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		if out, err := exec.Command(sh, "-n", "-c", shellInit).CombinedOutput(); err != nil {
			t.Errorf("%s rejects shell-init: %v\n%s", sh, err, out)
		}
	}
}

func TestReorderFlags(t *testing.T) {
	got := reorder([]string{"me/x", "--base", "origin/dev"})
	want := []string{"--base", "origin/dev", "me/x"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("reorder = %q", got)
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = writer
	fn()
	os.Stderr = old
	writer.Close()
	data, _ := io.ReadAll(reader)
	return string(data)
}

func TestOutsideAContextTheCommandLineNamesTheContexts(t *testing.T) {
	r := testrepo.New(t, 1)
	t.Chdir(r.Dir)
	var code int
	out := captureStderr(t, func() { code = Main(context.Background(), []string{"ls"}, "test") })
	if code != 1 || !strings.Contains(out, "not in a context") || !strings.Contains(out, "one of: app") {
		t.Fatalf("exit %d, stderr %q", code, out)
	}

	other := testrepo.Build(t, filepath.Join(r.Dir, "other"), testrepo.Beside, 0)
	t.Chdir(other.Main)
	out = captureStderr(t, func() { code = Main(context.Background(), []string{"main"}, "test") })
	if code != 1 || !strings.Contains(out, other.Main+" is a clone dv does not manage yet") {
		t.Fatalf("in an unregistered clone: exit %d, stderr %q", code, out)
	}

	// When DEV_REPO chose the clone, the refusal says so.
	t.Chdir(r.Dir)
	t.Setenv("DEV_REPO", other.Main)
	out = captureStderr(t, func() { code = Main(context.Background(), []string{"main"}, "test") })
	if want := "dv: not in a context: $DEV_REPO points into " + other.Main + ", a clone dv does not manage yet. Run dv there to set it up, or set DEV_REPO to one of: app\n"; code != 1 || out != want {
		t.Fatalf("with DEV_REPO in an unregistered clone: exit %d, stderr %q, want %q", code, out, want)
	}

	// DEV_REPO picks a context from anywhere.
	t.Setenv("DEV_REPO", "app")
	cdPath := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"main"}, "test"); code != 0 || readCD(t, cdPath) != r.Main {
		t.Fatalf("with DEV_REPO: exit %d, cd %q", code, readCD(t, cdPath))
	}
}

// Another context's broken settings file costs a warning naming it, not the
// command.
func TestAnUnreadableContextOnlyWarns(t *testing.T) {
	r := testrepo.New(t, 1)
	docs := testrepo.Build(t, filepath.Join(r.Dir, "docs"), testrepo.Beside, 0)
	broken := docs.Register("docs")
	if err := os.WriteFile(broken.File().Path, []byte("[dv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	out := captureStderr(t, func() {
		captureStdout(t, func() { code = Main(context.Background(), []string{"ls"}, "test") })
	})
	want := "dv: left out the context docs until its settings file is fixed: read " + broken.File().Path
	if code != 0 || !strings.HasPrefix(out, want) {
		t.Fatalf("exit %d, stderr %q, want it to start %q", code, out, want)
	}
}

// A clone no context holds is in no context, even inside a context's pool
// directory, so dv new there makes no branch in the pool's repository.
func TestAnUnregisteredCloneInAPoolActsOnNoContext(t *testing.T) {
	r := testrepo.New(t, 1)
	stray := testrepo.BuildClone(t, r.Root, "docs", 0)
	t.Chdir(stray.Main)
	var code int
	out := captureStderr(t, func() {
		captureStdout(t, func() { code = Main(context.Background(), []string{"new", "stray-branch"}, "test") })
	})
	if code != 1 || !strings.Contains(out, "not in a context: "+stray.Main+" is a clone dv does not manage yet") {
		t.Fatalf("dv new in a clone inside app's pool: exit %d, stderr %q", code, out)
	}
	for _, clone := range []*testrepo.Repo{r, stray} {
		if branch := clone.Git(clone.Main, "branch", "--list", "stray-branch"); branch != "" {
			t.Fatalf("dv new made the branch in %s", clone.Main)
		}
	}
}

// A broken settings file once let dv fall through from its context's clone
// to the context whose pool directory holds that clone, so scale and new
// acted on the other repository. dv refuses there instead, in one line
// naming the file.
func TestAnUnreadableContextsCloneActsOnNoOtherRepository(t *testing.T) {
	home := testrepo.Isolate(t)
	code := filepath.Join(home, "code")
	app := testrepo.BuildClone(t, code, "app", 1)
	broken := app.Register("app")
	mono := testrepo.BuildClone(t, home, "mono", 0)
	if _, err := config.Register(context.Background(), config.Registration{Name: "mono", Main: mono.Main, Root: code, Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	mono.Git(mono.Main, "worktree", "add", "-q", "-b", "mono-feature", filepath.Join(code, "dev-1"), "origin/main")
	if err := os.WriteFile(broken.File().Path, []byte("[dv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	monoWorktrees := mono.Git(mono.Main, "worktree", "list", "--porcelain")

	want := "dv: " + app.Main + " is the clone of the context app, whose settings file cannot be read: read " + broken.File().Path
	for _, dir := range []string{app.Main, app.Slot(1)} {
		t.Chdir(dir)
		for _, args := range [][]string{{"scale", "2"}, {"new", "oops"}} {
			var exit int
			out := captureStderr(t, func() {
				captureStdout(t, func() { exit = Main(context.Background(), args, "test") })
			})
			if exit != 1 || !strings.HasPrefix(out, want) || strings.Count(out, "\n") != 1 {
				t.Fatalf("dv %s in %s: exit %d, stderr %q, want one line starting %q", strings.Join(args, " "), dir, exit, out, want)
			}
		}
	}
	if after := mono.Git(mono.Main, "worktree", "list", "--porcelain"); after != monoWorktrees {
		t.Fatalf("mono's worktrees changed:\n%s", after)
	}
	for _, clone := range []*testrepo.Repo{app, mono} {
		if branch := clone.Git(clone.Main, "branch", "--list", "oops"); branch != "" {
			t.Fatalf("dv new made the branch in %s", clone.Main)
		}
	}
}

func TestConfigWritesEachKeyInItsScope(t *testing.T) {
	r := testrepo.New(t, 1)
	silence(t)
	ctx := context.Background()
	for _, args := range [][]string{{"config", "palette", "ember"}, {"config", "prefix", "wt-"}} {
		if code := Main(ctx, args, "test"); code != 0 {
			t.Fatalf("dv %s: exit %d", strings.Join(args, " "), code)
		}
	}
	shared, err := config.SharedFile()
	if err != nil {
		t.Fatal(err)
	}
	sharedText, _ := os.ReadFile(shared.Path)
	ownText, _ := os.ReadFile(r.Context.File().Path)
	if !strings.Contains(string(sharedText), "palette = ember") || strings.Contains(string(sharedText), "prefix") {
		t.Errorf("shared file:\n%s", sharedText)
	}
	if !strings.Contains(string(ownText), "prefix = wt-") || strings.Contains(string(ownText), "palette") {
		t.Errorf("context file:\n%s", ownText)
	}

	// Outside a context only shared settings can be read or written.
	t.Chdir(r.Dir)
	if code := Main(ctx, []string{"config", "palette", "orchid"}, "test"); code != 0 {
		t.Errorf("writing a shared setting outside a context: exit %d", code)
	}
	if code := Main(ctx, []string{"config", "prefix", "x-"}, "test"); code != 1 {
		t.Errorf("writing a per-context setting outside a context: exit %d", code)
	}
	if code := Main(ctx, []string{"config", "prefix", "--unset"}, "test"); code != 1 {
		t.Errorf("unsetting a per-context setting outside a context: exit %d", code)
	}
}

// The override note does not depend on which value applies here: an
// environment variable over the override still leaves it in force.
func TestConfigNotesAContextsOverrideUnderTheEnvironment(t *testing.T) {
	r := testrepo.New(t, 1)
	if err := config.Set(context.Background(), r.Context.File(), config.KeyUser, "own"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_USER", "fromenv")
	var code int
	out := captureStderr(t, func() {
		captureStdout(t, func() { code = Main(context.Background(), []string{"config", "user", "sam"}, "test") })
	})
	if code != 0 || !strings.Contains(out, "app overrides user") || !strings.Contains(out, "$DEV_USER is set") {
		t.Fatalf("exit %d, stderr %q", code, out)
	}
}

// A deleted working directory is outside every context, so the command line
// refuses as it does anywhere outside one and dv config still shows the
// settings for all contexts.
func TestADeletedWorkingDirectoryIsOutsideEveryContext(t *testing.T) {
	r := testrepo.New(t, 1)
	gone := filepath.Join(r.Root, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var code int
	out := captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	if want := "dv: not in a context. Run dv inside one, or set DEV_REPO to one of: app\n"; code != 1 || out != want {
		t.Fatalf("dv ls: exit %d, stderr %q, want %q", code, out, want)
	}
	var stdout string
	captureStderr(t, func() {
		stdout = captureStdout(t, func() { code = Main(ctx, []string{"config", "palette"}, "test") })
	})
	if code != 0 || stdout != "tide  (default)\n" {
		t.Fatalf("dv config palette: exit %d, stdout %q", code, stdout)
	}
}

// Unsetting a shared setting from inside a context that overrides it leaves
// the override in force there, and dv says so.
func TestConfigUnsetNotesAContextsOverride(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	shared, _ := config.SharedFile()
	for _, file := range []config.File{shared, r.Context.File()} {
		if err := config.Set(ctx, file, config.KeyPalette, "ember"); err != nil {
			t.Fatal(err)
		}
	}
	var code int
	out := captureStderr(t, func() {
		captureStdout(t, func() { code = Main(ctx, []string{"config", "palette", "--unset"}, "test") })
	})
	want := "note: app overrides palette in " + r.Context.File().Path + ", so its own value still applies there\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, stderr %q, want %q", code, out, want)
	}
}

func TestDevRepoWorksFromADeletedWorkingDirectory(t *testing.T) {
	r := testrepo.New(t, 1)
	gone := filepath.Join(r.Dir, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_REPO", "app")
	cdPath := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"main"}, "test"); code != 0 || readCD(t, cdPath) != r.Main {
		t.Fatalf("dv main: exit %d, cd %q", code, readCD(t, cdPath))
	}
}
