package pool

import (
	"context"
	"fmt"
	"strconv"

	"github.com/talmage89/dv/internal/gitx"
)

// Stake is what freeing or removing a branch would put at stake, so a prompt
// can name it, or an action can go ahead without asking when nothing is.
type Stake struct {
	// Worktree holds the branch; empty when it is not checked out.
	Worktree string
	// OnlyOnBranch counts the commits that no other branch, remote-tracking
	// branch or tag reaches. Removing the branch loses them.
	OnlyOnBranch int
	// Status is the worktree's uncommitted state, as the caller last read it.
	Status Status
	// Sessions are the agent sessions running in the worktree. Freeing it
	// leaves them on the base ref.
	Sessions []Session
}

// FreeAtOnce reports whether detaching or parking can go ahead without
// asking: the branch holds no worktree, or its worktree's status has been
// read without error, shows no uncommitted changes, and no session runs in
// it.
func (s Stake) FreeAtOnce() bool {
	if s.Worktree == "" {
		return true
	}
	read := s.Status.Known() && s.Status.Err == ""
	clean := !s.Status.Dirty
	idle := len(s.Sessions) == 0
	return read && clean && idle
}

// RemoveAtOnce reports whether removing can go ahead without asking: freeing
// can, and no commit exists only on the branch.
func (s Stake) RemoveAtOnce() bool {
	return s.FreeAtOnce() && s.OnlyOnBranch == 0
}

// Stake reports what freeing or removing branch would put at stake. Commits
// are counted fresh; the worktree's status and sessions come from the
// caller's latest reads, as with PlanScale, so deciding whether to ask never
// waits on git status. The pool operations check uncommitted changes again
// before acting.
func (r *Repo) Stake(ctx context.Context, snap *Snapshot, branch string, statuses map[string]Status, sessions map[string][]Session) (Stake, error) {
	local, err := localBranch(snap, branch)
	if err != nil {
		return Stake{}, err
	}
	onlyOnBranch, err := r.commitsOnlyOn(ctx, branch)
	if err != nil {
		return Stake{}, err
	}
	stake := Stake{OnlyOnBranch: onlyOnBranch}
	if local.Worktree != "" {
		stake.Worktree = local.Worktree
		stake.Status = statuses[local.Worktree]
		stake.Sessions = sessions[local.Worktree]
	}
	return stake, nil
}

// commitsOnlyOn counts the commits on branch that no other branch,
// remote-tracking branch or tag reaches. Branch names cannot hold glob
// characters, so the exclusion matches branch alone.
func (r *Repo) commitsOnlyOn(ctx context.Context, branch string) (int, error) {
	out, err := gitx.Run(ctx, r.Main, "rev-list", "--count", "refs/heads/"+branch,
		"--not", "--exclude="+branch, "--branches", "--remotes", "--tags")
	if err != nil {
		return 0, fmt.Errorf("commits only on %s: %s", branch, gitx.Message(err))
	}
	return strconv.Atoi(out)
}
