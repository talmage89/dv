package pool

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// Stake is what freeing or removing a branch would put at stake, so a prompt
// can name it, or an action can go ahead without asking when nothing is.
type Stake struct {
	// Worktree holds the branch; empty when it is not checked out.
	Worktree string
	// OnlyOnBranch counts the commits that no other branch of the snapshot,
	// remote-tracking branch or tag reaches. Removing the branch loses them.
	OnlyOnBranch int
	// Status is the worktree's uncommitted state, as the caller last read it.
	Status Status
	// Sessions are the agent sessions running in the worktree. Freeing it
	// leaves them on the base ref.
	Sessions []Session
}

// ChangesAtStake reports whether freeing the branch may lose uncommitted
// changes: its worktree has them, or its status is unread or could not be
// read, which is never taken for clean.
func (s Stake) ChangesAtStake() bool {
	if s.Worktree == "" {
		return false
	}
	unread := !s.Status.Known() || s.Status.Err != ""
	return s.Status.Dirty || unread
}

// FreeAtOnce reports whether detaching or parking can go ahead without
// asking: no uncommitted changes are at stake, and no session runs in the
// branch's worktree.
func (s Stake) FreeAtOnce() bool {
	idle := len(s.Sessions) == 0
	return !s.ChangesAtStake() && idle
}

// RemoveAtOnce reports whether removing can go ahead without asking: freeing
// can, and no commit exists only on the branch.
func (s Stake) RemoveAtOnce() bool {
	return s.FreeAtOnce() && s.OnlyOnBranch == 0
}

// Stake reports what freeing or removing branch would put at stake. Commits
// are counted fresh, against the other branches snap holds rather than every
// branch git has: an interface passes the pool as its running actions will
// leave it, so a branch another action is removing does not count as keeping
// a commit. The worktree's status and sessions come from the caller's latest
// reads, as with PlanScale, so deciding whether to ask never waits on git
// status. The pool operations check uncommitted changes again before acting.
func (r *Repo) Stake(ctx context.Context, snap *Snapshot, branch string, statuses map[string]Status, sessions map[string][]Session) (Stake, error) {
	local, err := localBranch(snap, branch)
	if err != nil {
		return Stake{}, err
	}
	onlyOnBranch, err := r.commitsOnlyOn(ctx, snap, branch)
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

// commitsOnlyOn counts the commits on branch that no other branch in snap,
// remote-tracking branch or tag reaches. A branch snap holds that git does
// not, such as one an action is about to create, reaches nothing yet.
func (r *Repo) commitsOnlyOn(ctx context.Context, snap *Snapshot, branch string) (int, error) {
	var otherBranches strings.Builder
	for name := range snap.Branches {
		if name != branch {
			otherBranches.WriteString("^refs/heads/" + name + "\n")
		}
	}
	out, err := gitx.RunInput(ctx, r.Main, []byte(otherBranches.String()),
		"rev-list", "--count", "--ignore-missing", "refs/heads/"+branch, "--not", "--remotes", "--tags", "--stdin")
	if err != nil {
		return 0, fmt.Errorf("commits only on %s: %s", branch, gitx.Message(err))
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// OnlyOnBranchAtMost bounds what Stake would count for OnlyOnBranch from
// what snap already holds, without running git, so an interface can decide
// at once whether removing branch needs asking. Commits ahead of the
// branch's upstream on a remote, or ahead of the base ref when that is a
// remote's branch, include every commit only on the branch, so the smaller
// of the two bounds the count. known is false when neither applies: no
// upstream on a remote, and no position against the base.
func (r *Repo) OnlyOnBranchAtMost(snap *Snapshot, branch string) (count int, known bool) {
	local := snap.Branches[branch]
	if local == nil {
		return 0, false
	}
	remoteBranch := func(ref string) bool {
		_, namesLocalBranch := snap.Branches[ref]
		return strings.Contains(ref, "/") && !namesLocalBranch
	}
	if local.Upstream != "" && !local.Gone && remoteBranch(local.Upstream) {
		count, known = local.Ahead, true
	}
	if local.HasBase && remoteBranch(r.Base) && (!known || local.BaseAhead < count) {
		count, known = local.BaseAhead, true
	}
	return count, known
}
