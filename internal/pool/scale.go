package pool

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// MaxSlots caps the pool so a stray keypress cannot create hundreds of
// worktrees.
const MaxSlots = 64

// ScalePlan is what changing the pool size to a target would do.
type ScalePlan struct {
	Current   int
	Target    int
	Add       []Slot // slots to create, detached at the base ref
	Remove    []Slot // free slots to delete, highest-numbered first
	Removable int    // how many slots could be removed at most
	Shortfall int    // requested removals that cannot happen (slots in use)
}

// PlanScale computes the plan for resizing the pool to target slots. Only
// free slots (detached, clean, no agent session) are ever removed; statuses
// and sessions come from the caller's latest reads.
func (r *Repo) PlanScale(snap *Snapshot, target int, statuses map[string]Status, sessions map[string][]Session) ScalePlan {
	target = min(max(target, 0), MaxSlots)
	p := ScalePlan{Current: len(snap.Slots), Target: target}
	var free []Slot
	for _, s := range snap.Slots {
		st, known := statuses[s.Path]
		if s.Missing || (s.Detached() && !s.Locked && known && st.Known() && st.Err == "" && !st.Dirty && len(sessions[s.Path]) == 0) {
			free = append(free, s)
		}
	}
	sort.Slice(free, func(i, j int) bool {
		// Missing directories go first: removing them is pure bookkeeping.
		if free[i].Missing != free[j].Missing {
			return free[i].Missing
		}
		return free[i].Num > free[j].Num
	})
	p.Removable = len(free)
	switch {
	case target > p.Current:
		used := map[int]bool{}
		for _, s := range snap.Slots {
			used[s.Num] = true
		}
		for n := 1; len(p.Add) < target-p.Current; n++ {
			if used[n] {
				continue
			}
			path := r.SlotPath(n)
			if _, err := os.Stat(path); err == nil {
				continue // a stray directory already has this name
			}
			p.Add = append(p.Add, Slot{Path: path, Name: baseName(path), Num: n})
		}
	case target < p.Current:
		want := p.Current - target
		n := min(want, len(free))
		p.Remove = free[:n]
		p.Shortfall = want - n
	}
	return p
}

// PrepareAdd fetches the base ref once before creating slots.
func (r *Repo) PrepareAdd(ctx context.Context) error {
	if remote, rb, ok := strings.Cut(r.Base, "/"); ok && r.isRemote(ctx, remote) {
		if _, err := gitx.Run(ctx, r.Main, "fetch", remote, rb); err != nil {
			return fmt.Errorf("fetch %s: %s", r.Base, gitx.Message(err))
		}
	}
	return nil
}

// AddSlot creates a detached worktree at path, at the base ref.
func (r *Repo) AddSlot(ctx context.Context, path string) error {
	poolChange.Lock()
	defer poolChange.Unlock()
	if err := os.MkdirAll(r.Root, 0o755); err != nil {
		return err
	}
	if _, err := gitx.Run(ctx, r.Main, "worktree", "add", "--detach", path, detachTarget(ctx, r.Main, r.Base)); err != nil {
		return fmt.Errorf("create %s: %s", baseName(path), gitx.Message(err))
	}
	recordUntrackedCache(ctx, path)
	return nil
}

// detachTarget is what a new slot of the repository at main is detached at:
// the base ref, or the main worktree's HEAD while the base ref does not
// resolve.
func detachTarget(ctx context.Context, main, base string) string {
	if !refExistsIn(ctx, main, base) {
		return "HEAD"
	}
	return base
}

// RemoveSlot deletes the slot a plan chose, if it is still free when its turn
// comes. A plan is made from earlier reads, and a checkout can land in the
// slot after it, so the slot is judged again from fresh ones: it must still
// be detached with no agent session running, and git refuses to remove a
// worktree that is locked or has gained changes, so nothing unsaved is ever
// lost. A slot whose directory is gone is only pruned from git's records, and
// one no longer in the pool needs nothing. It reports whether it removed the
// slot, its records included, which it did not for a slot already gone.
func (r *Repo) RemoveSlot(ctx context.Context, planned Slot) (bool, error) {
	before, err := r.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	sessions := slotSessions(ctx, before)

	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	slot, present := snap.SlotAt(planned.Path)
	switch {
	case !present:
		return false, nil
	case slot.Missing:
		_, err := gitx.Run(ctx, r.Main, "worktree", "prune")
		return err == nil, err
	case !slot.Detached():
		return false, fmt.Errorf("%s holds %s now, so it stays", slot.Name, slot.Branch)
	case len(sessions[slot.Path]) > 0:
		return false, fmt.Errorf("%s has a session running in it now, so it stays", slot.Name)
	}
	// Git refuses to remove a worktree its own status finds changes in.
	if _, err := gitx.Run(ctx, r.Main, slices.Concat(untrackedCacheOff, []string{"worktree", "remove", slot.Path})...); err != nil {
		return false, fmt.Errorf("remove %s: %s", slot.Name, gitx.Message(err))
	}
	return true, nil
}
