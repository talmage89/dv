// Package testrepo builds throwaway repositories laid out like a dv setup for
// tests in other packages, inside an environment isolated from the
// developer's own.
package testrepo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/config"
)

// Repo is a repository with a bare origin, a main worktree, and pool slots
// detached at origin/main. Context is set once it is registered.
type Repo struct {
	T       testing.TB
	Dir     string // the directory it was built in
	Root    string // its pool directory
	Main    string // its main worktree
	Context config.Context
}

// Layout places a repository's clone relative to its pool.
type Layout int

const (
	// Nested puts the clone and its pool slots in one pool directory:
	// <dir>/root/app and <dir>/root/dev-<n>.
	Nested Layout = iota
	// Beside keeps the clone at <dir>/app with its pool beside it:
	// <dir>/app-worktrees/dev-<n>.
	Beside
)

// New isolates the test, builds a Nested repository with the given number of
// slots in the isolated home, registers it as the context "app", and changes
// into its main worktree, so dv finds the context the way a user's shell
// would.
func New(t testing.TB, slots int) *Repo {
	t.Helper()
	home := Isolate(t)
	r := Build(t, home, Nested, slots)
	r.Register("app")
	t.Chdir(r.Main)
	return r
}

// Isolate points everything dv and git read from the environment into a fresh
// temporary directory and returns it: HOME, git's global and system config,
// the XDG directories (so dv's settings directory too), the Claude config, a
// stand-in `claude`, and dv's own variables. Tests then never read or write
// the developer's real settings.
func Isolate(t testing.TB) string {
	t.Helper()
	// Resolve symlinks (macOS temp dirs live under /var -> /private/var) so
	// paths compare equal to the real paths git reports.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, []byte("[user]\n\tname = dv test\n\temail = dv@example.com\n[init]\n\tdefaultBranch = main\n[advice]\n\tdetachedHead = false\n[protocol \"file\"]\n\tallow = always\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude"))
	t.Setenv("USER", "me")
	for _, name := range []string{config.SelectorEnvVar, "DEV_ROOT", "DEV_USER"} {
		t.Setenv(name, "")
	}
	FakeClaude(t, dir)
	return dir
}

// Build creates a repository named app under dir in the given layout, with
// slots pool slots, without registering it. Call it after Isolate.
func Build(t testing.TB, dir string, layout Layout, slots int) *Repo {
	t.Helper()
	r := &Repo{T: t, Dir: dir}
	switch layout {
	case Nested:
		r.Root = filepath.Join(dir, "root")
		r.Main = filepath.Join(r.Root, "app")
	case Beside:
		r.Main = filepath.Join(dir, "app")
		r.Root = r.Main + "-worktrees"
	}
	r.build(filepath.Join(dir, "origin.git"), slots)
	return r
}

// BuildClone creates a repository in the Beside layout whose clone is
// dir/name, with its own origin, so several can share dir. Call it after
// Isolate.
func BuildClone(t testing.TB, dir, name string, slots int) *Repo {
	t.Helper()
	r := &Repo{T: t, Dir: dir, Main: filepath.Join(dir, name)}
	r.Root = r.Main + "-worktrees"
	r.build(filepath.Join(dir, name+"-origin.git"), slots)
	return r
}

// BuildSeparateGitDir creates a repository like BuildClone whose clone keeps
// its git directory at gitDir rather than inside it, as `git clone
// --separate-git-dir` makes it. Call it after Isolate.
func BuildSeparateGitDir(t testing.TB, dir, name, gitDir string, slots int) *Repo {
	t.Helper()
	r := &Repo{T: t, Dir: dir, Main: filepath.Join(dir, name)}
	r.Root = r.Main + "-worktrees"
	// git creates the git directory but not its parent.
	if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
		t.Fatal(err)
	}
	r.build(filepath.Join(dir, name+"-origin.git"), slots, "--separate-git-dir", gitDir)
	return r
}

// build makes r's bare origin, its clone at r.Main with any further clone
// options, and slots pool slots.
func (r *Repo) build(origin string, slots int, cloneOptions ...string) {
	r.T.Helper()
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		r.T.Fatal(err)
	}
	r.Git(r.Dir, "init", "--bare", "-q", origin)
	r.Git(r.Dir, append(append([]string{"clone", "-q"}, cloneOptions...), origin, r.Main)...)
	r.Write(r.Main, "README.md", "hello\n")
	r.Write(r.Main, ".gitignore", ".env\n")
	r.Git(r.Main, "add", ".")
	r.Git(r.Main, "commit", "-qm", "init")
	r.Git(r.Main, "push", "-q", "origin", "main")
	for i := 1; i <= slots; i++ {
		r.Git(r.Main, "worktree", "add", "-q", "--detach", r.Slot(i), "origin/main")
	}
}

// Register registers the repository as a context named name, with its main
// worktree, pool directory and the dev- prefix.
func (r *Repo) Register(name string) config.Context {
	r.T.Helper()
	registered, err := config.Register(context.Background(), config.Registration{Name: name, Main: r.Main, Root: r.Root, Prefix: "dev-"})
	if err != nil {
		r.T.Fatal(err)
	}
	r.Context = registered
	return registered
}

// FakeClaude puts a stand-in `claude` first on the PATH so tests never reach
// a real Claude Code installation. Its `agents --json` prints the file at
// ClaudeAgentsPath(dir), or an empty list.
func FakeClaude(t testing.TB, dir string) {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n[ \"$1 $2\" = \"agents --json\" ] || exit 1\ncat '" + ClaudeAgentsPath(dir) + "' 2>/dev/null || echo '[]'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// ClaudeAgentsPath is the file the fake `claude agents --json` prints.
func ClaudeAgentsPath(dir string) string { return filepath.Join(dir, "claude-agents.json") }

// ClaudeAgents sets what the fake `claude agents --json` prints. Isolate
// installed the fake in the isolated home.
func (r *Repo) ClaudeAgents(json string) {
	r.T.Helper()
	if err := os.WriteFile(ClaudeAgentsPath(os.Getenv("HOME")), []byte(json), 0o644); err != nil {
		r.T.Fatal(err)
	}
}

// Slot returns the path of pool slot n.
func (r *Repo) Slot(n int) string { return filepath.Join(r.Root, "dev-"+strconv.Itoa(n)) }

// Git runs git in dir and returns trimmed output, failing the test on error.
func (r *Repo) Git(dir string, args ...string) string {
	r.T.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.T.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Write creates a file under dir.
func (r *Repo) Write(dir, rel, content string) {
	r.T.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.T.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.T.Fatal(err)
	}
}

// Checkout checks branch out (creating it from origin/main) in slot n.
func (r *Repo) Checkout(n int, branch string) {
	r.T.Helper()
	r.Git(r.Slot(n), "checkout", "-q", "-b", branch, "origin/main")
}
