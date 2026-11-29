package pool

import (
	"cmp"
	"slices"
	"time"
)

// An Edit is one change an action makes to the pool. Applied to a snapshot
// with With, it shows the action's result before git finishes, so an
// interface can show the action landed the moment it starts.
type Edit struct {
	apply func(*Snapshot)
}

// With returns a copy of the snapshot with edits applied in order. The
// snapshot itself never changes.
func (s *Snapshot) With(edits ...Edit) *Snapshot {
	edited := &Snapshot{
		Main:     s.Main,
		Slots:    slices.Clone(s.Slots),
		External: slices.Clone(s.External),
		Branches: make(map[string]*Branch, len(s.Branches)),
		TakenAt:  s.TakenAt,
	}
	for name, branch := range s.Branches {
		copied := *branch
		edited.Branches[name] = &copied
	}
	for _, edit := range edits {
		edit.apply(edited)
	}
	return edited
}

// CheckedOut is checking branch out into worktree. A branch that exists only
// on origin appears as a new local branch, and a parked branch is unparked,
// as Checkout does.
func CheckedOut(branch, worktree string) Edit {
	return Edit{func(s *Snapshot) {
		local := s.Branches[branch]
		if local == nil {
			local = &Branch{Name: branch}
			s.Branches[branch] = local
		}
		s.eachSlot(func(slot *Slot) {
			if slot.Path == worktree {
				slot.Branch = branch
			}
		})
		local.Worktree = worktree
		local.Parked = false
		local.LastActive = time.Now()
	}}
}

// Detached is freeing the worktree holding branch, keeping the branch.
func Detached(branch string) Edit {
	return Edit{func(s *Snapshot) { s.freeWorktreeOf(branch) }}
}

// Parked is parking branch: its worktree is freed and it stays listed.
func Parked(branch string) Edit {
	return Edit{func(s *Snapshot) {
		s.freeWorktreeOf(branch)
		if local := s.Branches[branch]; local != nil {
			local.Parked = true
		}
	}}
}

// Unparked is removing branch's park mark.
func Unparked(branch string) Edit {
	return Edit{func(s *Snapshot) {
		if local := s.Branches[branch]; local != nil {
			local.Parked = false
		}
	}}
}

// Removed is deleting branch, freeing its worktree first.
func Removed(branch string) Edit {
	return Edit{func(s *Snapshot) {
		s.freeWorktreeOf(branch)
		delete(s.Branches, branch)
	}}
}

// SlotAdded is creating slot, which starts detached and free, as AddSlot
// does.
func SlotAdded(slot Slot) Edit {
	return Edit{func(s *Snapshot) {
		s.Slots = append(s.Slots, slot)
		slices.SortFunc(s.Slots, func(a, b Slot) int { return cmp.Compare(a.Num, b.Num) })
	}}
}

// SlotRemoved is deleting slot.
func SlotRemoved(slot Slot) Edit {
	return Edit{func(s *Snapshot) {
		s.Slots = slices.DeleteFunc(s.Slots, func(other Slot) bool { return other.Path == slot.Path })
	}}
}

// freeWorktreeOf detaches every worktree but main that holds branch, as the
// pool operations never free main.
func (s *Snapshot) freeWorktreeOf(branch string) {
	s.eachSlot(func(slot *Slot) {
		if slot.Branch == branch && !slot.Main {
			slot.Branch = ""
		}
	})
	if local := s.Branches[branch]; local != nil && local.Worktree != s.Main.Path {
		local.Worktree = ""
	}
}

func (s *Snapshot) eachSlot(visit func(*Slot)) {
	visit(&s.Main)
	for i := range s.Slots {
		visit(&s.Slots[i])
	}
	for i := range s.External {
		visit(&s.External[i])
	}
}

// NextFreeSlot returns the worktree the next checkout would land in, judged
// from the caller's latest statuses and sessions rather than fresh reads, so
// an interface can show it before git runs; a worktree whose status is not
// known yet counts as clean. Checkout decides for real, by the same rule and
// the nearness the caller hands both.
func (s *Snapshot) NextFreeSlot(statuses map[string]Status, sessions map[string][]Session, nearness Nearness) (Slot, bool) {
	return s.nearestFreeSlot(nearness, sessions, func(path string) Status { return statuses[path] })
}

// nearestFreeSlot returns, of the slots that are detached, present on disk,
// clean by statusOf, and have no agent session running, the nearest by
// nearness: the one with fewest files to change, any of known nearness before
// one of unknown, and the lowest-numbered of equals. It asks statusOf about
// the nearest first and stops at the first clean one, since a fresh status
// is the costly part.
func (s *Snapshot) nearestFreeSlot(nearness Nearness, sessions map[string][]Session, statusOf func(path string) Status) (Slot, bool) {
	var candidates []Slot
	for _, slot := range s.Slots {
		holdsBranch := !slot.Detached()
		hasSession := len(sessions[slot.Path]) > 0
		if !holdsBranch && !slot.Missing && !hasSession {
			candidates = append(candidates, slot)
		}
	}
	slices.SortStableFunc(candidates, func(a, b Slot) int { return nearness.compare(a.Head, b.Head) })
	for _, slot := range candidates {
		status := statusOf(slot.Path)
		clean := status.Err == "" && !status.Dirty
		if clean {
			return slot, true
		}
	}
	return Slot{}, false
}
