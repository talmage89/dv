package cli

import (
	"context"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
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
	for _, args := range [][]string{{"tidy"}, {"3"}, {"branches"}} {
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
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	set.String("base", "", "")
	set.Bool("yes", false, "")
	for _, test := range []struct{ args, want string }{
		{"me/x --base origin/dev", "--base origin/dev me/x"},
		{"dir --yes --base=origin/dev", "--yes --base=origin/dev dir"},
		{"--yes dir -- --base", "--yes dir --base"},
	} {
		if got := strings.Join(reorder(set, strings.Fields(test.args)), " "); got != test.want {
			t.Errorf("reorder(%s) = %q, want %q", test.args, got, test.want)
		}
	}
}

func TestTakeSelector(t *testing.T) {
	for _, test := range []struct{ args, selector, rest string }{
		{"--ctx app ls", "app", "ls"},
		{"ls --ctx=app", "app", "ls"},
		{"new me/x --ctx ~/code/app --base y", "~/code/app", "new me/x --base y"},
		{"exec --ctx app -x dev-1 grep --ctx x", "app", "exec -x dev-1 grep --ctx x"},
		{"run make --ctx app", "", "run make --ctx app"},
		{"ls -- --ctx app", "", "ls -- --ctx app"},
	} {
		selector, rest, err := takeSelector(strings.Fields(test.args))
		if err != nil || selector != test.selector || strings.Join(rest, " ") != test.rest {
			t.Errorf("takeSelector(%s) = %q, %q, %v; want %q, %q", test.args, selector, rest, err, test.selector, test.rest)
		}
	}
	for _, args := range []string{"ls --ctx", "--ctx= ls"} {
		if _, _, err := takeSelector(strings.Fields(args)); err == nil {
			t.Errorf("takeSelector(%s) took an empty selector", args)
		}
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
	if want := "dv: not in a context: " + tildify(other.Main) + " is a clone dv does not manage yet. Run dv init to set it up, or pass --ctx with one of: app\n"; code != 1 || out != want {
		t.Fatalf("in an unregistered clone: exit %d, stderr %q", code, out)
	}

	// When DEV_REPO chose the clone, the refusal says so.
	t.Chdir(r.Dir)
	t.Setenv("DEV_REPO", other.Main)
	out = captureStderr(t, func() { code = Main(context.Background(), []string{"main"}, "test") })
	if want := "dv: not in a context: $DEV_REPO points into " + tildify(other.Main) + ", a clone dv does not manage yet. Run dv init " + tildify(other.Main) + " to set it up, or pass --ctx with one of: app\n"; code != 1 || out != want {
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
	if code != 1 || !strings.Contains(out, "not in a context: "+tildify(stray.Main)+" is a clone dv does not manage yet") {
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
	if want := "dv: not in a context. Run dv inside one, or pass --ctx with one of: app\n"; code != 1 || out != want {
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

// dv exec runs a command in every worktree, and dv run is the same command.
func TestExecRunsInEveryWorktree(t *testing.T) {
	r := testrepo.New(t, 2)
	for _, sub := range []string{"exec", "run"} {
		code, stdout, stderr := run(t, sub, "-x", "dev-2", "sh", "-c", `echo "$DV_WORKTREE"`)
		if want := r.Main + "\n" + r.Slot(1) + "\n"; code != 0 || stdout != want {
			t.Fatalf("dv %s: exit %d, stdout %q, stderr %q, want %q", sub, code, stdout, stderr, want)
		}
	}
	if code, _, _ := run(t, "exec"); code != 2 {
		t.Fatalf("dv exec without a command: exit %d", code)
	}
	// It hands each command the environment the exec screen does.
	code, stdout, stderr := run(t, "exec", "-x", "dev-2", "sh", "-c", `echo "$DV_WORKTREE|$DV_BRANCH|$DV_MAIN|$DV_ROOT"`)
	if want := r.Main + "|main|" + r.Main + "|" + r.Root + "\n" + r.Slot(1) + "||" + r.Main + "|" + r.Root + "\n"; code != 0 || stdout != want {
		t.Fatalf("dv exec: exit %d, stdout %q, stderr %q, want %q", code, stdout, stderr, want)
	}
}

func TestLogListsActionsNewestFirst(t *testing.T) {
	r := testrepo.New(t, 1)
	repo, err := pool.Open(context.Background(), r.Context)
	if err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := run(t, "log"); code != 0 || stdout != "dv has recorded no actions in app yet.\n" {
		t.Fatalf("empty log: exit %d, %q", code, stdout)
	}
	first := time.Date(2026, 11, 28, 9, 30, 0, 0, time.Local)
	for _, action := range []pool.Action{
		{Time: first, Kind: pool.ActionPark, Branch: "me/one", Commit: "0123456789abcdef", Worktree: r.Slot(1)},
		{Time: first.Add(time.Hour), Kind: pool.ActionRemove, By: pool.ActionSweep, Branch: "me/two", Commit: "fedcba9876543210", Stash: "abcdef0123456789"},
		{Time: first.Add(2 * time.Hour), Kind: pool.ActionRemove, Branch: "me/three", Commit: "0011223344556677", Stash: "7766554433221100", Failed: true},
		{Time: first.Add(3 * time.Hour), Kind: pool.ActionCheckout, Branch: "me/one", Commit: "0123456789abcdef", Worktree: r.Slot(1), Undoes: first},
	} {
		if err := repo.RecordAction(action); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, _ := run(t, "log")
	want := "2026-11-28 12:30  checkout, an undo  me/one    0123456  dev-1\n" +
		"2026-11-28 11:30  remove, failed     me/three  0011223         stash 7766554\n" +
		"2026-11-28 10:30  remove by sweep    me/two    fedcba9         stash abcdef0\n" +
		"2026-11-28 09:30  park               me/one    0123456  dev-1\n"
	if code != 0 || stdout != want {
		t.Fatalf("exit %d, stdout:\n%s\nwant:\n%s", code, stdout, want)
	}
}

// Every action the command line takes lands in the action log as the
// interface's would, sweep's and scale's marked as theirs, so dv log and
// the log screen's undo see it.
func TestCommandLineActionsAreLogged(t *testing.T) {
	r := testrepo.New(t, 1)
	cdFile(t)
	for _, args := range [][]string{
		{"new", "me/fresh"},
		{"park", "me/fresh"},
		{"unpark", "me/fresh"},
		{"me/fresh"},
		{"scale", "2"},
		{"scale", "1"},
	} {
		if code, _, stderr := run(t, args...); code != 0 {
			t.Fatalf("dv %s: exit %d, %s", strings.Join(args, " "), code, stderr)
		}
	}
	r.Git(r.Slot(1), "push", "-q", "-u", "origin", "me/fresh")
	r.Git(r.Main, "push", "-q", "origin", "--delete", "me/fresh")
	r.Git(r.Main, "fetch", "-q", "--prune")
	if code, _, stderr := run(t, "sweep", "--no-fetch"); code != 0 {
		t.Fatalf("dv sweep: exit %d, %s", code, stderr)
	}

	repo, err := pool.Open(context.Background(), r.Context)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := repo.Actions()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, action := range slices.Backward(actions) {
		what := string(action.Kind) + " " + action.Branch + " " + filepath.Base(action.Worktree)
		if action.By != "" {
			what += " by " + string(action.By)
		}
		if action.Time.IsZero() {
			t.Errorf("%s is not stamped", what)
		}
		got = append(got, what)
	}
	want := []string{
		"new me/fresh dev-1",
		"park me/fresh dev-1",
		"unpark me/fresh .",
		"checkout me/fresh dev-1",
		"add-worktree  dev-2 by scale",
		"remove-worktree  dev-2 by scale",
		"remove me/fresh dev-1 by sweep",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if commit := actions[4].Commit; commit == "" {
		t.Error("unpark recorded no commit, so its entry cannot name what it unparked")
	}
}

// dv config shows both scopes, says where each value comes from, and says
// when this context overrides a setting for all contexts.
func TestConfigShowsBothScopes(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	shared, _ := config.SharedFile()
	if err := config.Set(ctx, shared, config.KeyPalette, "ember"); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run(t, "config", "--local", "palette", "mono"); code != 0 {
		t.Fatalf("--local: exit %d, %s", code, stderr)
	}
	if own, _ := os.ReadFile(r.Context.File().Path); !strings.Contains(string(own), "palette = mono") {
		t.Fatalf("the override is not in the context's file:\n%s", own)
	}
	if code, _, _ := run(t, "config", "--local", "prefix", "dev-"); code != 0 {
		t.Fatalf("--local on a per-context setting: exit %d", code)
	}

	code, stdout, _ := run(t, "config")
	for _, want := range []string{
		"app: ~/config/dv/contexts/app/config\n",
		"  prefix           dev-  (this context)\n",
		"  base             origin/main  (default)\n",
		"  palette          mono  (this context, over all contexts' ember)\n",
		"  env suffix       0 lines  (dv config env edits ~/config/dv/contexts/app/env)\n",
		"\nall contexts: ~/config/dv/config\n",
		"  palette          ember  (all contexts; app overrides it)\n",
		"  template         nested  (default)\n",
	} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Errorf("exit %d, stdout lacks %q:\n%s", code, want, stdout)
		}
	}

	if code, _, _ := run(t, "config", "--local", "palette", "--unset"); code != 0 {
		t.Fatalf("--local --unset: exit %d", code)
	}
	if code, stdout, _ := run(t, "config", "palette"); code != 0 || stdout != "ember  (all contexts)\n" {
		t.Fatalf("after removing the override: exit %d, %q", code, stdout)
	}
	t.Chdir(r.Dir)
	if code, _, _ := run(t, "config", "--local", "palette", "mono"); code != 1 {
		t.Fatalf("--local outside a context: exit %d", code)
	}
}

// dv config env opens the env suffix in $EDITOR and syncs every worktree's
// .env once it changed.
func TestConfigEnvEditsTheSuffixAndSyncs(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	if err := config.Set(ctx, r.Context.File(), config.KeySyncEnv, "true"); err != nil {
		t.Fatal(err)
	}
	r.Write(r.Root, ".env", "SHARED=1\n")
	editor := filepath.Join(t.TempDir(), "editor")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\necho 'PORT_{name}=1' >> \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editor)

	code, stdout, stderr := run(t, "config", "env")
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	suffix, _, _ := r.Context.EnvSuffix()
	env, _ := os.ReadFile(filepath.Join(r.Slot(1), ".env"))
	if suffix != "PORT_{name}=1\n" || string(env) != "SHARED=1\nPORT_dev-1=1\n" {
		t.Fatalf("suffix %q, dev-1's .env %q", suffix, env)
	}

	t.Setenv("EDITOR", "true")
	if code, stdout, _ := run(t, "config", "env"); code != 0 || stdout != "The env suffix is unchanged.\n" {
		t.Fatalf("unchanged: exit %d, %q", code, stdout)
	}
	t.Setenv("EDITOR", "false")
	if code, _, stderr := run(t, "config", "env"); code != 1 || !strings.Contains(stderr, "dv synced nothing") {
		t.Fatalf("a failing editor: exit %d, %q", code, stderr)
	}
}

// dv config env rewrites only the .env files dv wrote, and reports one
// edited by hand for a force sync rather than overwrite it.
func TestConfigEnvKeepsAHandEditedEnv(t *testing.T) {
	r := testrepo.New(t, 2)
	ctx := context.Background()
	if err := config.Set(ctx, r.Context.File(), config.KeySyncEnv, "true"); err != nil {
		t.Fatal(err)
	}
	r.Write(r.Root, ".env", "SHARED=1\n")
	if code, _, stderr := run(t, "sync", "env"); code != 0 {
		t.Fatalf("dv sync env: exit %d, %q", code, stderr)
	}
	handEdited := filepath.Join(r.Slot(2), ".env")
	r.Write(r.Slot(2), ".env", "SHARED=1\nHAND=1\n")
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(handEdited, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	editor := filepath.Join(t.TempDir(), "editor")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\necho 'PORT_{name}=1' >> \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editor)

	code, stdout, stderr := run(t, "config", "env")
	if code != 1 || !strings.Contains(stdout, "dev-1: wrote .env") || !strings.Contains(stderr, "dev-2 env: .env is not what dv wrote") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if env, _ := os.ReadFile(handEdited); string(env) != "SHARED=1\nHAND=1\n" {
		t.Fatalf("dev-2's .env = %q", env)
	}

	// A plain sync after the edit keeps reporting the hand edit.
	code, stdout, stderr = run(t, "sync")
	if code != 1 || strings.Contains(stdout, "dev-2: wrote .env") || !strings.Contains(stderr, "dev-2 env: .env was edited after the shared source and the env suffix; force sync to overwrite") {
		t.Fatalf("dv sync after the edit: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if env, _ := os.ReadFile(handEdited); string(env) != "SHARED=1\nHAND=1\n" {
		t.Fatalf("after dv sync, dev-2's .env = %q", env)
	}
}

// An editor that saves the env suffix without changing it leaves its date
// as it was, so a .env edited by hand after the suffix last changed stays
// newer than it, and the next sync keeps it.
func TestConfigEnvSavedUnchangedKeepsAHandEditedEnv(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	if err := config.Set(ctx, r.Context.File(), config.KeySyncEnv, "true"); err != nil {
		t.Fatal(err)
	}
	r.Write(r.Root, ".env", "SHARED=1\n")
	if err := r.Context.SetEnvSuffix("PORT_{name}=1\n"); err != nil {
		t.Fatal(err)
	}
	dayAgo := time.Now().Add(-24 * time.Hour)
	for _, path := range []string{filepath.Join(r.Root, ".env"), r.Context.EnvSuffixPath()} {
		if err := os.Chtimes(path, dayAgo, dayAgo); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, stderr := run(t, "sync", "env"); code != 0 {
		t.Fatalf("dv sync env: exit %d, %q", code, stderr)
	}
	handEdited := filepath.Join(r.Slot(1), ".env")
	r.Write(r.Slot(1), ".env", "SHARED=1\nPORT_dev-1=1\nHAND=1\n")
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(handEdited, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	editor := filepath.Join(t.TempDir(), "editor")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\ncat \"$1\" > \"$1.tmp\" && mv \"$1.tmp\" \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editor)

	if code, stdout, _ := run(t, "config", "env"); code != 0 || stdout != "The env suffix is unchanged.\n" {
		t.Fatalf("an editor that saved unchanged: exit %d, %q", code, stdout)
	}
	if info, err := os.Stat(r.Context.EnvSuffixPath()); err != nil || !info.ModTime().Equal(dayAgo) {
		t.Fatalf("the env suffix's date moved: %v, %v", info.ModTime(), err)
	}
	if code, stdout, stderr := run(t, "sync", "env"); code != 1 || strings.Contains(stdout, "wrote") || !strings.Contains(stderr, "dev-1 env: .env was edited after") {
		t.Fatalf("dv sync env after: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if env, _ := os.ReadFile(handEdited); string(env) != "SHARED=1\nPORT_dev-1=1\nHAND=1\n" {
		t.Fatalf("dev-1's .env = %q", env)
	}
}

func TestTildifyWithinShortensTheHomeDirectoryAndPathsUnderIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for text, want := range map[string]string{
		home + " is not inside a git clone.":       "~ is not inside a git clone.",
		home + "/code/services already exists.":    "~/code/services already exists.",
		"from " + home + ", or " + home + "/code.": "from ~, or ~/code.",
		home + "-other/code is elsewhere":          home + "-other/code is elsewhere",
		home + ".d/x":                              home + ".d/x",
	} {
		if got := tildifyWithin(text); got != want {
			t.Errorf("tildifyWithin(%q) = %q, want %q", text, got, want)
		}
	}
}
