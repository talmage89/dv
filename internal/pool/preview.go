package pool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/talmage89/dv/internal/gitx"
)

// Commit is one commit as a branch's preview lists it.
type Commit struct {
	Hash    string // abbreviated, as git log shows it
	Subject string
	Time    time.Time
}

// FileChange is one file a branch changes, with its line counts. A binary
// file has none.
type FileChange struct {
	Path    string // the file's path after the change
	Added   int
	Removed int
	Binary  bool
}

// CommitsAheadOfBase counts the commits reachable from commit but not from
// the base ref, for a branch the snapshot did not measure against the base.
func (r *Repo) CommitsAheadOfBase(ctx context.Context, commit string) (int, error) {
	if _, err := gitx.Run(ctx, r.Main, "rev-parse", "--verify", "--quiet", r.Base+"^{commit}"); err != nil {
		return 0, fmt.Errorf("%s not found", r.Base)
	}
	out, err := gitx.Run(ctx, r.Main, "rev-list", "--count", r.Base+".."+commit, "--")
	if err != nil {
		return 0, fmt.Errorf("commits ahead of %s: %s", r.Base, gitx.Message(err))
	}
	return strconv.Atoi(out)
}

// CommitsAhead lists up to limit of the commits reachable from commit but not
// from the base ref, newest first.
func (r *Repo) CommitsAhead(ctx context.Context, commit string, limit int) ([]Commit, error) {
	out, err := gitx.Run(ctx, r.Main, "log", "--no-color", "--max-count="+strconv.Itoa(limit),
		"--format=%h%x1f%ct%x1f%s", r.Base+".."+commit, "--")
	if err != nil {
		return nil, fmt.Errorf("commits ahead of %s: %s", r.Base, gitx.Message(err))
	}
	var commits []Commit
	for _, line := range strings.Split(out, "\n") {
		hash, rest, ok := strings.Cut(line, "\x1f")
		if !ok {
			continue
		}
		stamp, subject, _ := strings.Cut(rest, "\x1f")
		seconds, _ := strconv.ParseInt(stamp, 10, 64)
		commits = append(commits, Commit{Hash: hash, Subject: subject, Time: time.Unix(seconds, 0)})
	}
	return commits, nil
}

// FilesChanged lists the files commit changes since it left the base ref,
// diffed against their merge base so that the base's own later changes do
// not count. A renamed file is listed once, under its new path.
func (r *Repo) FilesChanged(ctx context.Context, commit string) ([]FileChange, error) {
	out, err := gitx.RunRaw(ctx, r.Main, "diff", "--no-color", "--no-ext-diff", "--numstat", "-z", r.Base+"..."+commit, "--")
	if err != nil {
		return nil, fmt.Errorf("files changed against %s: %s", r.Base, gitx.Message(err))
	}
	return parseNumstat(out), nil
}

// parseNumstat reads `git diff --numstat -z`: per file, the counts and the
// path ending in NUL, or for a rename the counts, an empty path, and then the
// old and new paths, each ending in NUL. A binary file's counts are dashes.
func parseNumstat(out []byte) []FileChange {
	fields := strings.Split(string(out), "\x00")
	var changes []FileChange
	for i := 0; i < len(fields); i++ {
		added, rest, ok := strings.Cut(fields[i], "\t")
		if !ok {
			continue
		}
		removed, path, _ := strings.Cut(rest, "\t")
		if path == "" && i+2 < len(fields) {
			path = fields[i+2]
			i += 2
		}
		change := FileChange{Path: path, Binary: added == "-" && removed == "-"}
		change.Added, _ = strconv.Atoi(added)
		change.Removed, _ = strconv.Atoi(removed)
		changes = append(changes, change)
	}
	return changes
}

// CommandEnv is the environment a command dv runs for a worktree sees: the
// caller's own, plus DV_WORKTREE, DV_BRANCH, DV_MAIN and DV_ROOT. Either of
// worktree and branch may be empty, as for a branch not checked out or a
// detached worktree.
func (r *Repo) CommandEnv(worktree, branch string) []string {
	return append(os.Environ(),
		"DV_WORKTREE="+worktree,
		"DV_BRANCH="+branch,
		"DV_MAIN="+r.Main,
		"DV_ROOT="+r.Root,
	)
}

// previewOutputLimit caps what PreviewOutput keeps of a command's output; a
// preview shows a screenful at most.
const previewOutputLimit = 64 << 10

// PreviewOutput runs the preview command for a branch with bash, or sh where
// there is no bash, and returns what it printed on stdout and stderr. It runs
// in the branch's worktree, or in the main worktree for a branch not checked
// out, whose DV_WORKTREE is then empty. When ctx ends, the command and
// anything it started are killed.
func (r *Repo) PreviewOutput(ctx context.Context, command, worktree, branch string) ([]byte, error) {
	shell := "sh"
	if path, err := exec.LookPath("bash"); err == nil {
		shell = path
	}
	cmd := exec.CommandContext(ctx, shell, "-c", command)
	cmd.Dir = r.Main
	if worktree != "" {
		cmd.Dir = worktree
	}
	cmd.Env = r.CommandEnv(worktree, branch)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	output := &limitedBuffer{limit: previewOutputLimit}
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Run()
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		err = nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		err = errors.New("took too long, so dv stopped it")
	}
	return output.Bytes(), err
}

// limitedBuffer keeps the first limit bytes written to it and discards the
// rest, so a chatty command cannot grow dv without bound.
type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
