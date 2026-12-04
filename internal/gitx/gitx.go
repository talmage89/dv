// Package gitx runs git commands and parses the porcelain formats dv relies on.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Error is returned when git exits non-zero. Stderr carries git's own message,
// which is usually the most useful thing to show the user.
type Error struct {
	Args   []string
	Dir    string
	Stderr string
	Err    error
	// Stopped is why git was stopped before it finished: its context's
	// error, context.Canceled or context.DeadlineExceeded. It says more than
	// whatever git printed before it stopped.
	Stopped error
}

func (e *Error) Error() string {
	return fmt.Sprintf("git %s: %s", strings.Join(e.Args, " "), e.message())
}

func (e *Error) message() string {
	msg := strings.TrimSpace(e.Stderr)
	switch {
	case errors.Is(e.Stopped, context.DeadlineExceeded):
		return "timed out"
	case e.Stopped != nil:
		return "cancelled"
	case msg == "":
		return e.Err.Error()
	}
	return firstLines(msg, 3)
}

func (e *Error) Unwrap() error { return e.Err }

// Message is git's stderr without the "git <args>:" prefix, for UI surfaces
// that already say which operation failed.
func Message(err error) string {
	var ge *Error
	if errors.As(err, &ge) {
		return ge.message()
	}
	return err.Error()
}

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// baseEnv keeps git from ever blocking on a credential prompt and from taking
// optional locks. dv reads worktrees while other git processes (editors,
// Claude sessions) work in them; an opportunistic index.lock taken by a
// background `git status` can make those processes fail.
func baseEnv() []string {
	return append(lockingEnv(), "GIT_OPTIONAL_LOCKS=0")
}

// lockingEnv is baseEnv without the ban on optional locks.
func lockingEnv() []string {
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	)
}

// Run executes git in dir and returns stdout with the trailing newline trimmed.
func Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := RunRaw(ctx, dir, args...)
	return strings.TrimRight(string(out), "\n"), err
}

// RunRaw executes git in dir and returns stdout untouched.
func RunRaw(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return RunInput(ctx, dir, nil, args...)
}

// RunInput executes git with the given stdin. When ctx ends, git is sent
// SIGTERM rather than killed, so it removes its lock files on the way out,
// and it is killed only if it is still running after cancelGrace. SIGTERM
// rather than SIGINT, because a git that inherited SIGINT as ignored removes
// its locks on SIGINT and then goes on running.
func RunInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	return run(ctx, dir, baseEnv(), stdin, args)
}

// RunWritingIndex executes git in dir as RunRaw does, except that git may
// take optional locks, so a command such as git status writes back to the
// index what it refreshed there. dv runs it only in a worktree whose index
// its own operation has just written, so it contends for the index lock no
// more than that operation did.
func RunWritingIndex(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return run(ctx, dir, lockingEnv(), nil, args)
}

// run executes git in dir with env, as RunInput describes.
func run(ctx context.Context, dir string, env []string, stdin []byte, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = cancelGrace
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// ErrWaitDelay means git succeeded and only a child it left behind, such
	// as a hook's background job, held its output open.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return stdout.Bytes(), &Error{Args: args, Dir: dir, Stderr: stderr.String(), Err: err, Stopped: ctx.Err()}
	}
	return stdout.Bytes(), nil
}

// cancelGrace is how long git has to exit once signaled, and how long dv
// waits for the output of a child that outlives git, such as ssh still
// connecting when a fetch is cancelled or a hook's background job.
const cancelGrace = 2 * time.Second

// ExitCode returns git's exit status from an error returned by Run, or -1.
func ExitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// CommonDir is the absolute path of the .git directory every worktree of the
// repository at path shares. A main worktree's own .git directory is that
// directory, so the common case needs no git.
func CommonDir(ctx context.Context, path string) (string, error) {
	own := filepath.Join(path, ".git")
	if info, err := os.Stat(own); err == nil && info.IsDir() {
		return filepath.Abs(own)
	}
	return Run(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// Worktree is one entry of `git worktree list --porcelain`.
type Worktree struct {
	Path     string
	Head     string
	Branch   string // short name; empty when detached
	Detached bool
	Bare     bool
	Locked   bool
	Prunable bool
}

// ParseWorktrees parses `git worktree list --porcelain` output. The main
// worktree is always first.
func ParseWorktrees(out string) []Worktree {
	var (
		wts []Worktree
		cur *Worktree
	)
	flush := func() {
		if cur != nil {
			wts = append(wts, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &Worktree{Path: strings.TrimPrefix(line, "worktree ")}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "detached":
			cur.Detached = true
		case line == "bare":
			cur.Bare = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.Locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return wts
}

// ValidBranchName reports whether name is acceptable as a new branch name,
// using git's own rules.
func ValidBranchName(ctx context.Context, name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	_, err := Run(ctx, "", "check-ref-format", "--branch", name)
	return err == nil
}
