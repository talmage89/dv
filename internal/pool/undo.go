package pool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// ErrNothingToUndo means an action log entry has no undo: it changed nothing
// that dv can put back, such as a checkout.
var ErrNothingToUndo = errors.New("nothing to undo for this entry")

// UndoStep is one thing undoing an action does. The steps run in the order
// UndoSteps lists them, and each finds its work already done when it is, so
// an undo that failed partway can be run again.
type UndoStep int

const (
	// RestoreBranch creates the branch again at the commit it pointed at.
	RestoreBranch UndoStep = iota + 1
	// CheckOutAgain checks the branch out again: into the worktree the action
	// freed when that worktree is free, else into any free worktree.
	CheckOutAgain
	// ApplyStash applies the stash the action made, into the worktree that
	// holds the branch, and only while that worktree is clean, so stashed
	// changes never mix with others.
	ApplyStash
)

// UndoSteps lists what undoing action does: a detach or park that freed a
// worktree checks the branch out again, a remove restores the branch first,
// and either applies the stash it made. A failed action deleted no branch,
// so undoing it only checks the branch out again and applies its stash. It
// is empty for an action dv cannot undo.
func (action Action) UndoSteps() []UndoStep {
	freeing := action.Kind == ActionDetach || action.Kind == ActionPark || action.Kind == ActionRemove
	if !freeing {
		return nil
	}
	var steps []UndoStep
	if action.DeletedBranch() {
		if action.Commit == "" {
			return nil
		}
		steps = append(steps, RestoreBranch)
	}
	if action.Worktree != "" {
		steps = append(steps, CheckOutAgain)
	}
	if action.Stash != "" && action.Worktree != "" {
		steps = append(steps, ApplyStash)
	}
	return steps
}

// DeletedBranch reports whether action deleted its branch: a remove that did
// not fail.
func (action Action) DeletedBranch() bool {
	return action.Kind == ActionRemove && !action.Failed
}

// UndoCommand is the git commands undoing action runs, as one line to show
// beside it; empty when it cannot be undone. The checkout runs in the
// worktree the branch goes back to.
func (action Action) UndoCommand() string {
	var commands []string
	for _, step := range action.UndoSteps() {
		switch step {
		case RestoreBranch:
			commands = append(commands, "git branch "+action.Branch+" "+ShortCommit(action.Commit))
			if action.Parked {
				commands = append(commands, "git config branch."+action.Branch+"."+parkedKey+" true")
			}
			if upstream := action.Upstream; upstream != (Upstream{}) {
				commands = append(commands,
					"git config branch."+action.Branch+".remote "+upstream.Remote,
					"git config branch."+action.Branch+".merge "+upstream.Merge)
			}
		case CheckOutAgain:
			commands = append(commands, "git checkout "+action.Branch)
		case ApplyStash:
			commands = append(commands, "git stash apply --index "+ShortCommit(action.Stash))
		}
	}
	return strings.Join(commands, " && ")
}

// ShortCommit abbreviates a full commit hash for showing, as git log does.
func ShortCommit(commit string) string {
	const shown = 7
	if len(commit) > shown {
		return commit[:shown]
	}
	return commit
}

// Undone is what undoing an action did.
type Undone struct {
	// Worktree holds the branch once the undo is done; empty when the undo
	// did not reach checking it out.
	Worktree string
	// Done lists the steps whose work is done, in order: done by this undo,
	// or found done by an earlier one. An undo that stopped partway lists
	// fewer steps than UndoSteps.
	Done []UndoStep
	// Changed lists the steps of Done that changed something in this undo;
	// a step that found its work done is not among them.
	Changed []UndoStep
	// Upstream is the upstream the restored branch tracks again: zero when
	// it had none, or when the remote branch it tracked is gone, which would
	// make the branch a sweep candidate again.
	Upstream Upstream
}

// UndoEntry is the action log entry for having undone action as far as
// undone says, unstamped, naming only what the undo changed: a removed
// branch restored, else a freed branch checked out again, else a stash
// applied again. Only an undo whose every step is done names the entry it
// undid, so the log still offers the rest of one that stopped partway. ok
// is false when the undo changed nothing, which needs no entry.
func (action Action) UndoEntry(undone Undone) (entry Action, ok bool) {
	changed := func(step UndoStep) bool { return slices.Contains(undone.Changed, step) }
	entry = Action{Branch: action.Branch, Commit: action.Commit}
	switch {
	case changed(RestoreBranch):
		entry.Kind = ActionRestore
	case changed(CheckOutAgain):
		entry.Kind = ActionCheckout
	case changed(ApplyStash):
		entry.Kind, entry.Stash = ActionApplyStash, action.Stash
	default:
		return Action{}, false
	}
	if changed(CheckOutAgain) || changed(ApplyStash) {
		entry.Worktree = undone.Worktree
	}
	if len(undone.Done) == len(action.UndoSteps()) {
		entry.Undoes = action.Time
	}
	return entry, true
}

// UndoneEntries marks each of actions, a log as Actions returns it, that an
// entry of the log undid.
func UndoneEntries(actions []Action) []bool {
	undoneAt := map[int64]bool{}
	for _, action := range actions {
		if !action.Undoes.IsZero() {
			undoneAt[action.Undoes.UnixNano()] = true
		}
	}
	undone := make([]bool, len(actions))
	for i, action := range actions {
		undone[i] = undoneAt[action.Time.UnixNano()]
	}
	return undone
}

// Undo puts back what action did, step by step as UndoSteps lists. A step
// that fails stops the undo; what the steps before it put back stays, the
// error says what that is, and Undone lists those steps. Running the undo
// again picks up where it stopped: the steps already done find nothing left
// to do, and change nothing. A branch checked out again goes into the
// worktree the action freed, or else the free one nearest by nearness.
func (r *Repo) Undo(ctx context.Context, action Action, nearness Nearness) (Undone, error) {
	steps := action.UndoSteps()
	if len(steps) == 0 {
		return Undone{}, ErrNothingToUndo
	}
	var undone Undone
	var putBack []string
	for _, step := range steps {
		var changed bool
		var err error
		switch step {
		case RestoreBranch:
			changed, undone.Upstream, err = r.restoreBranch(ctx, action)
			if changed && err == nil {
				putBack = append(putBack, "restored "+action.Branch+" at "+ShortCommit(action.Commit))
			}
		case CheckOutAgain:
			undone.Worktree, changed, err = r.checkOutAgain(ctx, action.Branch, action.Worktree, nearness)
			if changed && err == nil {
				putBack = append(putBack, "checked "+action.Branch+" out in "+baseName(undone.Worktree))
			}
		case ApplyStash:
			err = applyStash(ctx, undone.Worktree, action.Stash)
			changed = err == nil
		}
		// A step that failed with a Remains made its change but left part of
		// it undone, as a checkout leaves the park mark on when taking it off
		// fails, so it counts as done.
		var remains *Remains
		if err == nil || errors.As(err, &remains) {
			undone.Done = append(undone.Done, step)
		}
		if changed {
			undone.Changed = append(undone.Changed, step)
		}
		if err != nil && len(putBack) > 0 {
			return undone, &Remains{Failure: err, Left: "dv " + strings.Join(putBack, " and ") + "; undoing again tries the rest"}
		}
		if err != nil {
			return undone, err
		}
	}
	return undone, nil
}

// restoreBranch creates the branch action removed at its commit, parked if
// it was, tracking its upstream while that remote branch still exists, and
// returns whether it created the branch and the upstream it tracks. A branch
// already there at that commit needs nothing; one at another commit is
// someone else's work, which dv leaves alone.
func (r *Repo) restoreBranch(ctx context.Context, action Action) (created bool, upstream Upstream, err error) {
	poolChange.Lock()
	defer poolChange.Unlock()
	branch, commit := action.Branch, action.Commit
	existing, err := gitx.Run(ctx, r.Main, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	switch {
	case err == nil && existing == commit:
		return false, Upstream{}, nil
	case err == nil:
		return false, Upstream{}, fmt.Errorf("restore %s: a branch of that name exists again, at %s", branch, ShortCommit(existing))
	}
	if _, err := gitx.Run(ctx, r.Main, "branch", branch, commit); err != nil {
		return false, Upstream{}, fmt.Errorf("restore %s at %s: %s", branch, ShortCommit(commit), gitx.Message(err))
	}
	if action.Parked {
		if _, err := gitx.Run(ctx, r.Main, "config", "--local", "branch."+branch+"."+parkedKey, "true"); err != nil {
			return true, Upstream{}, &Remains{
				Failure: fmt.Errorf("park %s again: %s", branch, gitx.Message(err)),
				Left:    branch + " is restored at " + ShortCommit(commit) + " but not parked, so search to find it",
			}
		}
	}
	if action.Upstream == (Upstream{}) {
		return true, Upstream{}, nil
	}
	upstream, err = r.trackAgain(ctx, branch, commit, action.Upstream)
	return true, upstream, err
}

// trackAgain sets upstream as restored branch's upstream, and takes it off
// again when git finds that remote branch gone, as it finds a branch whose
// remote branch was deleted. It returns the upstream branch tracks.
func (r *Repo) trackAgain(ctx context.Context, branch, commit string, upstream Upstream) (Upstream, error) {
	withoutUpstream := branch + " is restored at " + ShortCommit(commit) + " without its upstream"
	for key, value := range map[string]string{"remote": upstream.Remote, "merge": upstream.Merge} {
		if _, err := gitx.Run(ctx, r.Main, "config", "--local", "branch."+branch+"."+key, value); err != nil {
			return Upstream{}, &Remains{Failure: fmt.Errorf("set the upstream of %s: %s", branch, gitx.Message(err)), Left: withoutUpstream}
		}
	}
	track, err := gitx.Run(ctx, r.Main, "for-each-ref", "--format=%(upstream:track,nobracket)", "refs/heads/"+branch)
	if err == nil && track != "gone" {
		return upstream, nil
	}
	if _, unsetErr := gitx.Run(ctx, r.Main, "branch", "--unset-upstream", branch); unsetErr != nil {
		return upstream, &Remains{
			Failure: fmt.Errorf("take off the upstream of %s, which is gone: %s", branch, gitx.Message(unsetErr)),
			Left:    branch + " is restored tracking a remote branch that is gone, so a sweep removes it",
		}
	}
	return Upstream{}, nil
}

// checkOutAgain checks branch out into worktree when that is a free pool
// worktree, else into the worktree Checkout would choose by nearness, and
// returns where it is checked out, and whether this checked it out. A branch
// already checked out stays where it is.
func (r *Repo) checkOutAgain(ctx context.Context, branch, worktree string, nearness Nearness) (path string, checkedOut bool, err error) {
	before, err := r.Snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	if slot, held := before.SlotFor(branch); held {
		return slot.Path, false, nil
	}
	sessions := slotSessions(ctx, before)

	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	local, err := localBranch(snap, branch)
	if err != nil {
		return "", false, fmt.Errorf("check %s out again: it no longer exists", branch)
	}
	if local.Worktree != "" {
		return local.Worktree, false, nil // checked out while dv waited its turn
	}
	slot, free := snap.slotToCheckOutAgain(worktree, nearness, sessions, func(path string) Status { return StatusOf(ctx, path) })
	if !free {
		return "", false, fmt.Errorf("check %s out again: %w", branch, ErrNoFreeSlot)
	}
	if _, err := gitx.Run(ctx, slot.Path, "checkout", branch); err != nil {
		return "", false, fmt.Errorf("check %s out again: %s", branch, gitx.Message(err))
	}
	recordUntrackedCache(ctx, slot.Path)
	if local.Parked {
		if err := r.unpark(ctx, branch); err != nil {
			return slot.Path, true, &Remains{
				Failure: fmt.Errorf("unpark %s: %s", branch, gitx.Message(err)),
				Left:    branch + " is checked out in " + slot.Name + " but still marked parked",
			}
		}
	}
	return slot.Path, true, nil
}

// SlotToCheckOutAgain is the worktree undoing a freeing of worktree checks
// the branch out into, judged from the caller's latest reads of statuses and
// sessions: the worktree the action freed, while it is still a free pool
// worktree, else the free one nearest by nearness. An interface predicts an
// undo with it, handing the undo the same nearness; the undo itself reads
// every status fresh.
func (s *Snapshot) SlotToCheckOutAgain(worktree string, statuses map[string]Status, sessions map[string][]Session, nearness Nearness) (Slot, bool) {
	return s.slotToCheckOutAgain(worktree, nearness, sessions, func(path string) Status { return statuses[path] })
}

func (s *Snapshot) slotToCheckOutAgain(worktree string, nearness Nearness, sessions map[string][]Session, statusOf func(path string) Status) (Slot, bool) {
	if freed, ok := s.SlotAt(worktree); ok && !freed.Main && !freed.External {
		own := &Snapshot{Slots: []Slot{freed}}
		if slot, free := own.nearestFreeSlot(nil, sessions, statusOf); free {
			return slot, true
		}
	}
	return s.nearestFreeSlot(nearness, sessions, statusOf)
}

// applyStash applies the stash entry at commit in worktree, staged changes
// and untracked files included, leaving the entry in the stash list. It
// applies nothing unless the worktree is clean: git would apply the stash
// over other changes, and the two would mix.
func applyStash(ctx context.Context, worktree, commit string) error {
	status := StatusOf(ctx, worktree)
	switch {
	case status.Err != "":
		return fmt.Errorf("apply stash %s: status of %s: %s", ShortCommit(commit), baseName(worktree), status.Err)
	case status.Dirty:
		return fmt.Errorf("apply stash %s: %s has other uncommitted changes, so dv left the stash alone; "+
			"once it is clean, git stash apply --index %s brings them back", ShortCommit(commit), baseName(worktree), commit)
	}
	if _, err := gitx.Run(ctx, worktree, "stash", "apply", "--index", commit); err != nil {
		return fmt.Errorf("apply stash %s in %s: %s", ShortCommit(commit), baseName(worktree), gitx.Message(err))
	}
	return nil
}
