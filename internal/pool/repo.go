// Package pool models a repository's worktrees as an anonymous pool of slots.
// A slot is a worktree directory under the root named <prefix><n>. Which slot
// holds a branch is an implementation detail: callers ask for a branch and the
// pool finds (or frees up) a place for it.
package pool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/gitx"
)

// Repo is the repository a context manages, with the context's settings.
type Repo struct {
	Context   config.Context
	Config    *config.Config
	Main      string   // main worktree path
	Root      string   // directory holding the pool's slots
	Prefix    string   // slot directory name prefix, e.g. "dev-"
	User      string   // branch namespace treated as the user's own
	Base      string   // ref new branches start from, e.g. "origin/main"
	Emails    []string // commit author emails that make a branch the user's own
	CommonDir string   // absolute path of the shared .git directory

	rootReal string // Root with symlinks resolved, for path comparisons
}

// Open opens the repository a context manages, with the context's settings.
func Open(ctx context.Context, dvContext config.Context) (*Repo, error) {
	r, _, err := open(ctx, dvContext, listWorktrees)
	return r, err
}

// OpenSnapshot opens the repository as Open does and takes its first
// snapshot as Snapshot does, listing the worktrees once for both and making
// the snapshot's other reads alongside. When the repository opens but the
// snapshot cannot be read, it returns the repository with the snapshot's
// error.
func OpenSnapshot(ctx context.Context, dvContext config.Context) (*Repo, *Snapshot, error) {
	r, reads, err := open(ctx, dvContext, readPool)
	if err != nil {
		return nil, nil, err
	}
	snap, err := r.snapshotFrom(ctx, reads)
	return r, snap, err
}

// open opens the repository a context manages, making read's git reads in
// its main clone while the settings' defaults, some of which run git, are
// worked out. read lists the worktrees, at least.
func open(ctx context.Context, dvContext config.Context, read func(context.Context, string) poolReads) (*Repo, poolReads, error) {
	cfg, err := config.Load(ctx, dvContext)
	if err != nil {
		return nil, poolReads{}, err
	}
	main := cfg.String(config.KeyMain)
	if main == "" {
		return nil, poolReads{}, fmt.Errorf("context %s names no main clone; set it with `dv config main <path>`", dvContext.Name())
	}
	switch _, err := os.Stat(main); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, poolReads{}, &CloneMissingError{Main: main}
	case err != nil:
		return nil, poolReads{}, fmt.Errorf("context %s: main clone %s: %w", dvContext.Name(), main, err)
	}
	common, err := gitx.CommonDir(ctx, main)
	if err != nil {
		return nil, poolReads{}, fmt.Errorf("context %s: %s is not a git repository: %s", dvContext.Name(), main, gitx.Message(err))
	}

	var (
		reads   poolReads
		reading sync.WaitGroup
	)
	reading.Go(func() { reads = read(ctx, main) })
	r := &Repo{
		Context:   dvContext,
		Config:    cfg,
		Root:      filepath.Clean(cfg.String(config.KeyRoot)),
		Prefix:    cfg.String(config.KeyPrefix),
		User:      cfg.String(config.KeyUser),
		Base:      cfg.String(config.KeyBase),
		Emails:    splitEmails(cfg.String(config.KeyEmails)),
		CommonDir: filepath.Clean(common),
	}
	r.rootReal = realPath(r.Root)
	reading.Wait()

	if reads.worktreesErr != nil {
		return nil, poolReads{}, reads.worktreesErr
	}
	wts := gitx.ParseWorktrees(reads.worktrees)
	if len(wts) == 0 || wts[0].Bare {
		return nil, poolReads{}, fmt.Errorf("context %s: %s: bare repositories are not supported", dvContext.Name(), main)
	}
	r.Main = wts[0].Path
	return r, reads, nil
}

// Name is the repository's display name: its context's name.
func (r *Repo) Name() string { return r.Context.Name() }

// slotNum parses the slot number from a directory path, or returns -1 if the
// path is not a pool slot.
func (r *Repo) slotNum(path string) int { return slotNumber(path, r.Root, r.rootReal, r.Prefix) }

// slotNumber parses the number of the pooled worktree at path, in a pool
// directory root (rootReal with its symlinks resolved) whose worktrees are
// named prefix and a number with no leading zero. It returns -1 for a path
// that is not one.
func slotNumber(path, root, rootReal, prefix string) int {
	if dir := filepath.Dir(path); dir != root && realPath(dir) != rootReal {
		return -1
	}
	rest, ok := strings.CutPrefix(filepath.Base(path), prefix)
	if !ok || rest == "" || (len(rest) > 1 && rest[0] == '0') {
		return -1
	}
	n := 0
	for _, c := range rest {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// SlotPath returns the directory for slot n.
func (r *Repo) SlotPath(n int) string {
	return filepath.Join(r.Root, fmt.Sprintf("%s%d", r.Prefix, n))
}

// refExists reports whether ref resolves to a commit.
func (r *Repo) refExists(ctx context.Context, ref string) bool { return refExistsIn(ctx, r.Main, ref) }

// refExistsIn reports whether ref resolves to a commit in the repository at
// dir.
func refExistsIn(ctx context.Context, dir, ref string) bool {
	_, err := gitx.Run(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// realPath resolves symlinks in p, returning p unchanged if it cannot.
func realPath(p string) string {
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		return rp
	}
	return p
}
