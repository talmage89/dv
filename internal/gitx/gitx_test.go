package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A cancelled checkout is interrupted while its hook runs. git must get the
// chance to remove its lock, or every later change of HEAD in the worktree
// fails until someone deletes it, and the hook, still running and holding
// git's output open, must not hold up the return.
func TestCancelledGitRemovesItsLocksAndReturnsPromptly(t *testing.T) {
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
	repo := filepath.Join(dir, "app")
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "commit", "-q", "--allow-empty", "-m", "first"},
		{"-C", repo, "commit", "-q", "--allow-empty", "-m", "second"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	started := filepath.Join(dir, "hook-started")
	hook := filepath.Join(repo, ".git", "hooks", "reference-transaction")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\ntouch '"+started+"'\nsleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				return
			}
		}
	}()
	began := time.Now()
	_, err = Run(ctx, repo, "checkout", "-q", "--detach", "HEAD^")
	waited := time.Since(began)

	if err == nil {
		t.Fatal("the cancelled checkout reported success")
	}
	if waited > 2*cancelGrace+time.Second {
		t.Fatalf("Run returned %.1fs after the checkout began; the hook it left held it up", waited.Seconds())
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "HEAD.lock")); err == nil {
		t.Fatal("the interrupted checkout left HEAD.lock behind")
	}
}
