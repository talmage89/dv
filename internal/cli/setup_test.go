package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// answer makes what is read from stdin the given text for the rest of the
// test.
func answer(t *testing.T, text string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString(text); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	old := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = old; reader.Close() })
}

// run runs dv with args and returns its exit code, stdout and stderr.
func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var code int
	var stdout string
	stderr := captureStderr(t, func() {
		stdout = captureStdout(t, func() { code = Main(context.Background(), args, "test") })
	})
	return code, stdout, stderr
}

func TestInitMovesTheCloneAfterAskingAndChangesIntoIt(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.BuildClone(t, filepath.Join(home, "code"), "api", 0)
	t.Chdir(r.Main)
	cdPath := cdFile(t)
	newMain := filepath.Join(r.Dir, "services", "api")

	answer(t, "n\n")
	code, stdout, stderr := run(t, "init", "--pool", "services", "--worktrees", "2")
	if code != 1 || !strings.Contains(stdout, "Move ~/code/api to ~/code/services/api?") || stderr != "dv: nothing changed\n" {
		t.Fatalf("declined: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(r.Main, ".git")); err != nil || readCD(t, cdPath) != "" {
		t.Fatal("declining moved the clone or changed directory")
	}

	answer(t, "y\n")
	code, stdout, stderr = run(t, "init", "--pool", "services", "--worktrees", "2")
	want := strings.Join([]string{
		"Set up ~/code/api as the context api, with the nested template.",
		"",
		"  ~/code/",
		"  ├─ services/   new · the pool directory",
		"  │  ├─ api/     the clone, moved from ~/code/api",
		"  │  ├─ dev-1/   new worktree, detached at origin/main",
		"  │  └─ dev-2/   new worktree",
		"  └─ …           everything else in ~/code stays as it is",
		"",
		"dv will open api from anywhere under ~/code/services.",
		"The clone moves out from under your shell, so dv changes into ~/code/services/api when it finishes.",
		"",
	}, "\n")
	if code != 0 || !strings.HasPrefix(stdout, want) || !strings.HasSuffix(stdout, "Moved api to ~/code/services/api and added 2 worktrees in ~/code/services.\n") {
		t.Fatalf("exit %d, stderr %q, stdout:\n%s\nwant it to start:\n%s", code, stderr, stdout, want)
	}
	if readCD(t, cdPath) != newMain {
		t.Fatalf("cd %q, want %q", readCD(t, cdPath), newMain)
	}
	registered, found, err := config.Lookup("api")
	if err != nil || !found {
		t.Fatal("not registered", err)
	}
	if stored, _ := registered.Registration(context.Background()); stored.Main != newMain {
		t.Fatalf("registered main %q", stored.Main)
	}
}

// With no answer to read, dv takes it as no.
func TestInitWithoutAnAnswerMovesNothing(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.BuildClone(t, filepath.Join(home, "code"), "api", 0)
	answer(t, "")
	if code, _, _ := run(t, "init", r.Main); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(r.Main, ".git")); err != nil {
		t.Fatal("the clone moved")
	}
	if code, _, stderr := run(t, "init", r.Main, "--yes"); code != 0 {
		t.Fatalf("with --yes: exit %d, %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "api-worktrees", "api", ".git")); err != nil {
		t.Fatal("--yes did not move the clone to the default pool directory")
	}
}

// A template that leaves the clone where it is asks nothing, and the shell
// stays put.
func TestInitBesideAsksNothing(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.BuildClone(t, filepath.Join(home, "code"), "api", 0)
	t.Chdir(r.Main)
	cdPath := cdFile(t)
	code, stdout, stderr := run(t, "init", "--template", "beside", "--worktrees", "1")
	if code != 0 || strings.Contains(stdout, "?") || !strings.Contains(stdout, "The clone stays where it is.") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(r.Slot(1)); err != nil || readCD(t, cdPath) != "" {
		t.Fatalf("dev-1: %v, cd %q", err, readCD(t, cdPath))
	}
}

func TestInitRefusesWithoutChangingAnything(t *testing.T) {
	r := testrepo.New(t, 1)
	code, _, stderr := run(t, "init", "--yes")
	if code != 1 || !strings.Contains(stderr, "is in the context app already") {
		t.Fatalf("in a context: exit %d, stderr %q", code, stderr)
	}

	other := testrepo.BuildClone(t, r.Dir, "web", 0)
	if err := os.Mkdir(filepath.Join(r.Dir, "taken"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := run(t, "init", other.Main, "--pool", "taken", "--yes")
	if code != 1 || stdout != "" || !strings.Contains(stderr, tildify(filepath.Join(r.Dir, "taken"))+" already exists") {
		t.Fatalf("onto a directory: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(other.Main, ".git")); err != nil {
		t.Fatal("the clone moved")
	}

	// Outside every clone, the refusal names the directory rather than ".".
	plain := filepath.Join(r.Dir, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(plain)
	if code, _, stderr := run(t, "init"); code != 1 || stderr != "dv: "+tildify(plain)+" is not inside a git clone. Name a directory inside one, or clone a repository with dv clone <url>.\n" {
		t.Fatalf("outside every clone: exit %d, stderr %q", code, stderr)
	}
}

// A clone an older dv pooled becomes a context as it is, as it does
// wherever dv runs.
func TestInitRegistersAnOlderPoolAsItIs(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.BuildClone(t, filepath.Join(home, "code"), "api", 2)
	code, _, stderr := run(t, "init", r.Main, "--template", "nested")
	if code != 0 || !strings.Contains(stderr, "found an older pool, so ~/code/api is now the context api") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(r.Main, ".git")); err != nil {
		t.Fatal("the clone moved")
	}
}

func TestCloneSetsUpTheNewCloneAndChangesIntoIt(t *testing.T) {
	home := testrepo.Isolate(t)
	source := testrepo.BuildClone(t, filepath.Join(home, "sources"), "api", 0)
	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	cdPath := cdFile(t)
	origin := filepath.Join(source.Dir, "api-origin.git")
	code, stdout, stderr := run(t, "clone", origin, "--template", "main", "--pool", "payments", "--worktrees", "1")
	main := filepath.Join(work, "payments", "main")
	if code != 0 || !strings.Contains(stdout, "├─ main/    new · the clone of "+origin) || readCD(t, cdPath) != main {
		t.Fatalf("exit %d, cd %q, stdout:\n%s\nstderr %q", code, readCD(t, cdPath), stdout, stderr)
	}
	if _, found, _ := config.Lookup("api-origin"); !found {
		t.Fatal("not registered")
	}
	if code, _, _ := run(t, "clone"); code != 2 {
		t.Fatalf("dv clone without a URL: exit %d", code)
	}
}

// Under a home directory kept in git, dv clone warns that the clone will
// sit inside that repository, asks before it goes ahead, and with --yes
// goes ahead, saying so on stderr.
func TestCloneUnderAHomeKeptInGitWarnsAndGoesAhead(t *testing.T) {
	home := testrepo.Isolate(t)
	source := testrepo.BuildClone(t, filepath.Join(home, "sources"), "api", 0)
	origin := filepath.Join(source.Dir, "api-origin.git")
	source.Git(home, "init", "-q")
	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	cdFile(t)
	warning := "warning: ~/work is inside the git working tree ~, so the clone will sit inside that repository.\n"

	noAnswer, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer noAnswer.Close()
	stdin := os.Stdin
	os.Stdin = noAnswer
	code, stdout, stderr := run(t, "clone", origin, "--worktrees", "1")
	os.Stdin = stdin
	if code != 1 || !strings.Contains(stderr, warning) || !strings.Contains(stdout, "Go ahead anyway? [y/N]") || !strings.Contains(stderr, "dv: nothing changed") {
		t.Fatalf("without --yes and no answer: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, found, _ := config.Lookup("api-origin"); found {
		t.Fatal("dv cloned without an answer")
	}

	code, stdout, stderr = run(t, "clone", origin, "--worktrees", "1", "--yes")
	if code != 0 || !strings.Contains(stderr, warning) {
		t.Fatalf("with --yes: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, found, _ := config.Lookup("api-origin"); !found {
		t.Fatal("with --yes, dv did not set the clone up")
	}
}

func TestCtxPicksTheContext(t *testing.T) {
	r := testrepo.New(t, 1)
	t.Chdir(r.Dir)
	cdPath := cdFile(t)
	for _, args := range [][]string{{"--ctx", "app", "main"}, {"main", "--ctx", r.Slot(1)}, {"--ctx=" + r.Root, "main"}} {
		if code, _, stderr := run(t, args...); code != 0 || readCD(t, cdPath) != r.Main {
			t.Fatalf("dv %s: exit %d, cd %q, stderr %q", strings.Join(args, " "), code, readCD(t, cdPath), stderr)
		}
	}

	stray := testrepo.BuildClone(t, r.Dir, "web", 0)
	code, _, stderr := run(t, "--ctx", stray.Main, "ls")
	if want := "dv: not in a context: --ctx " + stray.Main + " points into " + tildify(stray.Main) + ", a clone dv does not manage yet. Run dv init " + tildify(stray.Main) + " to set it up, or pass --ctx with one of: app\n"; code != 1 || stderr != want {
		t.Fatalf("into a clone: exit %d, stderr %q, want %q", code, stderr, want)
	}
	if code, _, stderr := run(t, "--ctx", "nowhere", "ls"); code != 1 || !strings.Contains(stderr, "--ctx: no context is named nowhere") {
		t.Fatalf("naming nothing: exit %d, stderr %q", code, stderr)
	}
	if code, _, _ := run(t, "--ctx", "app", "contexts"); code != 2 {
		t.Fatalf("dv contexts --ctx: exit %d", code)
	}
}

// A context whose main clone is gone, named by --ctx or by a path in its
// pool directory, says so, where dv expected the clone, and how to forget
// the context.
func TestCtxOnAContextWhoseCloneIsMissingSaysSo(t *testing.T) {
	r := testrepo.New(t, 1)
	t.Chdir(r.Dir)
	if err := os.Rename(r.Main, r.Main+"-moved"); err != nil {
		t.Fatal(err)
	}
	want := "dv: app cannot open: its main clone is missing from " + tildify(r.Main) +
		". Put the clone back there, or forget the context with dv contexts forget app, which leaves its directories as they are\n"
	for _, args := range [][]string{{"--ctx", "app", "ls"}, {"--ctx", r.Root, "ls"}} {
		if code, _, stderr := run(t, args...); code != 1 || stderr != want {
			t.Fatalf("dv %s: exit %d, stderr %q, want %q", strings.Join(args, " "), code, stderr, want)
		}
	}
}

func TestContextsListsAndForgets(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/one")
	docs := testrepo.BuildClone(t, r.Dir, "docs", 1)
	docs.Register("docs")
	if err := docs.Context.MarkOpened(); err != nil {
		t.Fatal(err)
	}
	t.Chdir(r.Dir)

	code, stdout, _ := run(t, "contexts")
	want := "docs   ~/docs-worktrees   0 checked out · 1 free   now\napp    ~/root             1 checked out · 1 free   never opened\n"
	if code != 0 || stdout != want {
		t.Fatalf("exit %d, stdout:\n%s\nwant:\n%s", code, stdout, want)
	}

	code, stdout, _ = run(t, "contexts", "forget", "docs")
	if code != 0 || !strings.HasPrefix(stdout, "Forgot docs: dv deleted its settings, its env suffix, its action log and its exec history in ~/config/dv/contexts/docs.") {
		t.Fatalf("forget: exit %d, %q", code, stdout)
	}
	if _, found, _ := config.Lookup("docs"); found {
		t.Fatal("docs is still a context")
	}
	if _, err := os.Stat(docs.Slot(1)); err != nil {
		t.Fatal("forgetting touched the pool")
	}
	if code, _, stderr := run(t, "contexts", "forget", "docs"); code != 1 || !strings.Contains(stderr, "no context is named docs") {
		t.Fatalf("forgetting again: exit %d, %q", code, stderr)
	}
}

// When a step after registering fails, dv still says so and exits 1, and
// the shell follows the clone that moved out from under it.
func TestInitThatFailsAfterRegisteringStillChangesIntoTheClone(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.BuildClone(t, filepath.Join(home, "code"), "api", 0)
	t.Chdir(r.Main)
	cdPath := cdFile(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	failingAdd := "#!/bin/sh\ncase \"$*\" in *\"worktree add --detach\"*dev-2*) echo 'fatal: refused' >&2; exit 128;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(failingAdd), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	code, _, stderr := run(t, "init", "--pool", "services", "--worktrees", "2", "--yes")
	if code != 1 || !strings.Contains(stderr, "api is a context now, with 1 of its 2 new worktrees") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if moved := filepath.Join(r.Dir, "services", "api"); readCD(t, cdPath) != moved {
		t.Fatalf("cd %q, want %q", readCD(t, cdPath), moved)
	}
}

// dv clone of a repository whose name a context has says how to get past
// it, since dv clone has no way to choose another name.
func TestCloneOfATakenNameSaysWhatToDo(t *testing.T) {
	r := testrepo.New(t, 0)
	work := filepath.Join(r.Dir, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	code, _, stderr := run(t, "clone", "https://example.com/team/app.git", "--yes")
	want := "dv: A context named app already exists, and dv names a context after its clone's directory. " +
		"Forget app first, in the picker or with dv contexts forget app, or clone the repository with git clone into a directory of another name and set that clone up.\n"
	if code != 1 || stderr != want {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}
