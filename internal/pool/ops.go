package pool

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/talmage89/dv/internal/gitx"
)

var (
	// ErrNoFreeSlot means every pool slot holds a branch, has uncommitted
	// changes, or has an agent session running in it.
	ErrNoFreeSlot = errors.New("no free worktree: every one holds a branch, has changes, or has a session running")
	// ErrBranchNotFound means the branch exists neither locally nor on origin.
	ErrBranchNotFound = errors.New("branch not found locally or on origin")
	// ErrBranchExists means a new branch's name is taken.
	ErrBranchExists = errors.New("branch already exists")
	// ErrDirty means an operation would lose uncommitted changes.
	ErrDirty = errors.New("worktree has uncommitted changes")
	// ErrInMain means an operation would change the main worktree.
	ErrInMain = errors.New("branch is checked out in the main worktree")
)

// poolChange serializes the pool operations that read the pool and then
// change it, so operations running at once cannot both choose the same free
// worktree, or collide on the stash list, branch config and refs that every
// worktree shares. dv works on one repository at a time, so one lock serves.
// Network fetches and questions to agent runtimes come before an operation
// takes its turn, so neither holds up another operation's git work.
var poolChange sync.Mutex

// slotSessions asks the agent runtimes which pool slots have sessions
// running in them, for an operation about to choose a free slot. It is asked
// before the operation takes its turn: a runtime can take seconds to answer,
// and nothing dv does starts or ends a session.
func slotSessions(ctx context.Context, snap *Snapshot) map[string][]Session {
	paths := make([]string, 0, len(snap.Slots))
	for _, slot := range snap.Slots {
		paths = append(paths, slot.Path)
	}
	return Sessions(ctx, paths)
}

// freeSlot returns the slot nearest by nearness that is detached, clean,
// present on disk, and has no agent session running, as NextFreeSlot
// predicts it. Cleanliness is checked fresh: the caller is about to check
// something out into it.
func freeSlot(ctx context.Context, snap *Snapshot, sessions map[string][]Session, nearness Nearness) (Slot, error) {
	slot, ok := snap.nearestFreeSlot(nearness, sessions, func(path string) Status { return StatusOf(ctx, path) })
	if !ok {
		return Slot{}, ErrNoFreeSlot
	}
	return slot, nil
}

// CheckoutResult describes where a branch ended up.
type CheckoutResult struct {
	Path    string
	Moved   bool   // false when the branch was already checked out
	Tracked bool   // true when a local branch was created from origin
	Commit  string // the branch's commit once moved; empty when not moved
}

// Checkout returns the worktree holding branch, checking it out into the
// free slot nearest it first if needed. It asks measure how near each free
// slot is only then, never for a branch already checked out; a nil measure
// prefers none. A branch that only exists on origin is fetched and created
// as a tracking branch. Checking out a parked branch unparks it.
func (r *Repo) Checkout(ctx context.Context, branch string, measure func() Nearness) (CheckoutResult, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return CheckoutResult{}, errors.New("empty branch name")
	}
	localRef, remoteRef := "refs/heads/"+branch, "refs/remotes/origin/"+branch
	if !r.refExists(ctx, localRef) && !r.refExists(ctx, remoteRef) {
		// A teammate's freshly pushed branch: fetch just that ref.
		_, _ = gitx.Run(ctx, r.Main, "fetch", "origin", branch)
	}

	before, err := r.Snapshot(ctx)
	if err != nil {
		return CheckoutResult{}, err
	}
	if slot, held := before.SlotFor(branch); held {
		return CheckoutResult{Path: slot.Path}, nil
	}
	sessions := slotSessions(ctx, before)
	var nearness Nearness
	if measure != nil {
		nearness = measure()
	}

	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return CheckoutResult{}, err
	}
	if slot, held := snap.SlotFor(branch); held {
		return CheckoutResult{Path: slot.Path}, nil // checked out while dv waited its turn
	}
	local := snap.Branches[branch] != nil
	if !local && !r.refExists(ctx, remoteRef) {
		return CheckoutResult{}, fmt.Errorf("%s: %w", branch, ErrBranchNotFound)
	}
	slot, err := freeSlot(ctx, snap, sessions, nearness)
	if err != nil {
		return CheckoutResult{}, err
	}
	res := CheckoutResult{Path: slot.Path, Moved: true}
	if local {
		_, err = gitx.Run(ctx, slot.Path, "checkout", branch)
	} else {
		_, err = gitx.Run(ctx, slot.Path, "checkout", "-b", branch, "--track", "origin/"+branch)
		res.Tracked = true
	}
	if err != nil {
		return CheckoutResult{}, fmt.Errorf("check out %s: %s", branch, gitx.Message(err))
	}
	recordUntrackedCache(ctx, slot.Path)
	if b := snap.Branches[branch]; b != nil && b.Parked {
		_ = r.unpark(ctx, branch)
	}
	res.Commit, _ = gitx.Run(ctx, slot.Path, "rev-parse", "HEAD")
	return res, nil
}

// NewBranch fetches the base ref and creates branch from it in the free slot
// nearest the base by nearness. The branch does not track the base; its
// upstream is set on first push.
func (r *Repo) NewBranch(ctx context.Context, branch, base string, nearness Nearness) (string, error) {
	branch = strings.TrimSpace(branch)
	if base == "" {
		base = r.Base
	}
	if !gitx.ValidBranchName(ctx, branch) {
		return "", fmt.Errorf("%q is not a valid branch name", branch)
	}
	if err := r.fetchRef(ctx, base); err != nil {
		return "", err
	}
	before, err := r.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	sessions := slotSessions(ctx, before)

	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	if snap.Branches[branch] != nil {
		return "", fmt.Errorf("%s: %w", branch, ErrBranchExists)
	}
	slot, err := freeSlot(ctx, snap, sessions, nearness)
	if err != nil {
		return "", err
	}
	if _, err := gitx.Run(ctx, slot.Path, "checkout", "--no-track", "-b", branch, base); err != nil {
		return "", fmt.Errorf("create %s: %s", branch, gitx.Message(err))
	}
	recordUntrackedCache(ctx, slot.Path)
	return slot.Path, nil
}

// Fresh detaches the free slot nearest ref by nearness at ref, for work that
// has no branch yet, fetching ref first when it names a remote's branch. The
// slot stays free until it has changes or an agent session.
func (r *Repo) Fresh(ctx context.Context, ref string, nearness Nearness) (string, error) {
	if err := r.fetchRef(ctx, ref); err != nil {
		return "", err
	}
	before, err := r.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	sessions := slotSessions(ctx, before)

	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	slot, err := freeSlot(ctx, snap, sessions, nearness)
	if err != nil {
		return "", err
	}
	if _, err := gitx.Run(ctx, slot.Path, "checkout", "--detach", ref); err != nil {
		return "", fmt.Errorf("detach at %s: %s", ref, gitx.Message(err))
	}
	recordUntrackedCache(ctx, slot.Path)
	return slot.Path, nil
}

// fetchRef updates ref from its remote when it names a remote's branch, and
// confirms it resolves.
func (r *Repo) fetchRef(ctx context.Context, ref string) error {
	if remote, branch, ok := strings.Cut(ref, "/"); ok && r.isRemote(ctx, remote) {
		if _, err := gitx.Run(ctx, r.Main, "fetch", remote, branch); err != nil {
			return fmt.Errorf("fetch %s: %s", ref, gitx.Message(err))
		}
	}
	if !r.refExists(ctx, ref) {
		return fmt.Errorf("%s does not exist", ref)
	}
	return nil
}

func (r *Repo) isRemote(ctx context.Context, name string) bool {
	_, err := gitx.Run(ctx, r.Main, "config", "--get", "remote."+name+".url")
	return err == nil
}
