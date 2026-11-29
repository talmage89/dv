package gitx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// heldCheckout makes a repository with two commits whose
// reference-transaction hook, once a checkout has written its files, creates
// started and then holds the checkout until the test ends, holding git's
// output open as well.
func heldCheckout(t *testing.T) (repo, started string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, []byte("[user]\n\tname = dv test\n\temail = dv@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", dir)
	repo = filepath.Join(dir, "app")
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "commit", "-q", "--allow-empty", "-m", "first"},
		{"-C", repo, "commit", "-q", "--allow-empty", "-m", "second"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	started = filepath.Join(dir, "hook-started")
	released := filepath.Join(dir, "hook-released")
	t.Cleanup(func() { _ = os.WriteFile(released, nil, 0o644) })
	hook := filepath.Join(repo, ".git", "hooks", "reference-transaction")
	// The hook holds git's output open until the test ends, or for two
	// minutes at most, far longer than any wait dv may make for it.
	script := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\ntouch '" + started + "'\n" +
		"i=0\nwhile [ ! -e '" + released + "' ] && [ $i -lt 1200 ]; do sleep 0.1; i=$((i+1)); done\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return repo, started
}

// endOnceCreated calls end once started exists, however long that takes,
// or when the test ends.
func endOnceCreated(t *testing.T, started string, end context.CancelFunc) {
	t.Helper()
	testEnded := make(chan struct{})
	t.Cleanup(func() { close(testEnded); end() })
	go func() {
		defer end()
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
}

// A cancelled checkout is signaled while its hook runs. git must get the
// chance to remove its lock, or every later change of HEAD in the worktree
// fails until someone deletes it, and the hook, still running and holding
// git's output open, must not hold up the return.
func TestCancelledGitRemovesItsLocksAndReturnsPromptly(t *testing.T) {
	repo, started := heldCheckout(t)
	ctx, cancel := context.WithCancel(context.Background())
	endOnceCreated(t, started, cancel)

	began := time.Now()
	_, err := Run(ctx, repo, "checkout", "-q", "--detach", "HEAD^")
	waited := time.Since(began)

	if err == nil {
		t.Fatal("the cancelled checkout reported success")
	}
	if waited > time.Minute {
		t.Fatalf("Run returned %.1fs after the checkout began; the hook it left held it up", waited.Seconds())
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "HEAD.lock")); err == nil {
		t.Fatal("the interrupted checkout left HEAD.lock behind")
	}
}

// A git that inherited SIGINT as ignored, as a background job of a
// non-interactive shell does, removes its locks on SIGINT but goes on
// running. Cancelling must still end it, not leave it to be killed.
func TestCancelledGitEndsWhenItInheritedAnIgnoredInterrupt(t *testing.T) {
	repo, started := heldCheckout(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(repo), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	ignoringInterrupts := "#!/bin/sh\ntrap '' INT\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(ignoringInterrupts), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	endOnceCreated(t, started, cancel)

	_, err = Run(ctx, repo, "checkout", "-q", "--detach", "HEAD^")

	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		t.Fatalf("err = %v, want git's exit", err)
	}
	if status, ok := exited.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
		t.Fatal("git outlived the signal that cancelled it and was killed")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "HEAD.lock")); err == nil {
		t.Fatal("the cancelled checkout left HEAD.lock behind")
	}
}

// A git stopped because its time ran out says so; one stopped because its
// work was cancelled says that.
func TestStoppedGitSaysWhetherItTimedOutOrWasCancelled(t *testing.T) {
	repo, started := heldCheckout(t)
	checkout := func(ctx context.Context) string {
		if _, err := Run(ctx, repo, "checkout", "-q", "--detach", "HEAD^"); err != nil {
			return Message(err)
		}
		return "a checkout that succeeded"
	}

	timed, cancelTimer := context.WithTimeout(context.Background(), time.Second)
	defer cancelTimer()
	if got := checkout(timed); got != "timed out" {
		t.Fatalf("a checkout that ran out of time says %q", got)
	}
	if err := os.Remove(started); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	endOnceCreated(t, started, cancel)
	if got := checkout(cancelled); got != "cancelled" {
		t.Fatalf("a cancelled checkout says %q", got)
	}
}
