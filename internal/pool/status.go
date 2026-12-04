package pool

import (
	"bytes"
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/talmage89/dv/internal/gitx"
)

// Status is a worktree's uncommitted state.
type Status struct {
	Dirty     bool
	Files     int // changed + untracked paths
	Untracked int
	Err       string // non-empty when git status failed (locked index, ...)
	CheckedAt time.Time
}

// Known reports whether the status was ever computed.
func (s Status) Known() bool { return !s.CheckedAt.IsZero() }

// statusArgs is the git status dv reads a worktree's state with. It turns
// git's untracked cache on for this command alone, leaving every repository's
// config as it is: git then reads the cache an index holds, and records one
// whenever the command also writes the index.
var statusArgs = []string{"-c", "core.untrackedCache=true", "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=dirty"}

// untrackedCacheOff turns git's untracked cache off for one command, and for
// the git commands it runs in turn. A read that decides whether a
// worktree's files may be deleted passes it, so an untracked cache that a
// file system keeps badly, missing a new file, can never make a worktree
// holding untracked files look clean.
var untrackedCacheOff = []string{"-c", "core.untrackedCache=false"}

// StatusOf runs `git status` in a worktree. It never takes the index lock.
func StatusOf(ctx context.Context, path string) Status {
	out, err := gitx.RunRaw(ctx, path, statusArgs...)
	st := Status{CheckedAt: time.Now()}
	if err != nil {
		st.Err = gitx.Message(err)
		return st
	}
	recs := bytes.Split(out, []byte{0})
	for i := 0; i < len(recs); i++ {
		rec := recs[i]
		if len(rec) < 4 {
			continue
		}
		// Renames and copies are followed by a record holding the source path.
		if rec[0] == 'R' || rec[0] == 'C' || rec[1] == 'R' || rec[1] == 'C' {
			i++
		}
		st.Files++
		if rec[0] == '?' {
			st.Untracked++
		}
	}
	st.Dirty = st.Files > 0
	return st
}

// recordUntrackedCache runs git status in worktree right after a dv
// operation wrote its index, letting git write the index back: git records
// its untracked cache and the file stats it refreshed there, which the
// statuses dv reads later, never writing the index, then use. A failure
// costs only those statuses' speed, so nobody hears of it.
func recordUntrackedCache(ctx context.Context, worktree string) {
	_, _ = gitx.RunWritingIndex(ctx, worktree, statusArgs...)
}

// StatusAll computes statuses for paths with bounded concurrency, calling
// onEach as each finishes. Parallel `git status` across many worktrees of a
// large repo thrashes the filesystem, so concurrency stays bounded: past
// about half the cores, more at once finishes no sooner.
func StatusAll(ctx context.Context, paths []string, onEach func(path string, st Status)) {
	sem := make(chan struct{}, statusConcurrency())
	var wg sync.WaitGroup
	for _, p := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			onEach(p, StatusOf(ctx, p))
		}()
	}
	wg.Wait()
}

func statusConcurrency() int {
	return min(max(runtime.NumCPU()/2, 2), 8)
}
