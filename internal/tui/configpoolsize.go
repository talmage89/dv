package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// poolSizeTarget is the size the pool size row shows: what the person moved
// it to, else the pool's size.
func (s *configScreen) poolSizeTarget(a *App) int {
	if s.adjusting {
		return s.target
	}
	return len(a.snap.Slots)
}

// poolSizePlan is what applying the target would do, deciding which
// worktrees are free from statuses read since dv opened.
func (s *configScreen) poolSizePlan(a *App, target int) pool.ScalePlan {
	statuses := map[string]pool.Status{}
	for path, status := range a.statuses {
		if a.fresh[path] {
			statuses[path] = status
		}
	}
	return a.repo.PlanScale(a.snap, target, statuses, a.sessions)
}

// adjustPoolSize moves the target by step, no lower than the free
// worktrees allow and no higher than the most dv keeps.
func (s *configScreen) adjustPoolSize(a *App, step int) {
	lowest := len(a.snap.Slots) - s.poolSizePlan(a, 0).Removable
	s.target = min(max(s.poolSizeTarget(a)+step, lowest), pool.MaxSlots)
	s.adjusting = true
}

// poolSizeRow is the row a resize of the pool marks while it works, so the
// runner refuses a second resize until the first ends. A branch never has
// this name, since branch names hold no spaces.
const poolSizeRow = "pool size"

// resizing reports the label of a pool resize still at work.
func (s *configScreen) resizing(a *App) (string, bool) {
	if running, _, busy := a.workOn(poolSizeRow); busy {
		return running.label, true
	}
	return "", false
}

// applyPoolSize adds or removes the worktrees between the pool's size and
// the target, through the action runner: each shows at once, and git adds
// or removes it in the background.
func (s *configScreen) applyPoolSize(a *App) tea.Cmd {
	if label, busy := s.resizing(a); busy {
		a.notify(levelWarn, "Still "+label+"…")
		return nil
	}
	plan := s.poolSizePlan(a, s.poolSizeTarget(a))
	s.adjusting = false
	if len(plan.Add) == 0 && len(plan.Remove) == 0 {
		return nil
	}
	return a.runOp(resizePool(a, plan))
}

// resizePool is the action that adds and removes the plan's worktrees.
// Adding fetches the base ref first, which every worktree added needs; each
// worktree added or removed after that stands alone, and the worktrees
// added get .env and .claude synced into them last. The action log gets an
// entry, as scale's, for each worktree added or removed.
func resizePool(a *App, plan pool.ScalePlan) action {
	const verb = "scaling"
	repo := a.repo
	// The steps' work runs in turn on one goroutine, so done reads every
	// entry the work failed to record.
	var unrecorded []error
	record := func(kind pool.ActionKind, worktree string) {
		entry := pool.Action{Time: time.Now(), Kind: kind, By: pool.ActionScale, Worktree: worktree}
		if err := repo.RecordAction(entry); err != nil {
			unrecorded = append(unrecorded, err)
		}
	}
	var steps []step
	if len(plan.Add) > 0 {
		steps = append(steps, step{row: poolSizeRow, verb: verb, work: func(ctx context.Context) opResult { return opResult{err: repo.PrepareAdd(ctx)} }})
	}
	// The steps' work runs in turn on one goroutine, so the sync step reads
	// what the steps before it added.
	var added []string
	for _, slot := range plan.Add {
		steps = append(steps, step{
			row:         poolSizeRow,
			verb:        verb,
			independent: true,
			edits:       []pool.Edit{pool.SlotAdded(slot)},
			work: func(ctx context.Context) opResult {
				if err := repo.AddSlot(ctx, slot.Path); err != nil {
					return opResult{err: err}
				}
				record(pool.ActionAddWorktree, slot.Path)
				added = append(added, slot.Path)
				return opResult{touched: []string{slot.Path}}
			},
		})
	}
	for _, slot := range plan.Remove {
		steps = append(steps, step{
			row:         poolSizeRow,
			verb:        verb,
			independent: true,
			edits:       []pool.Edit{pool.SlotRemoved(slot)},
			work: func(ctx context.Context) opResult {
				removed, err := repo.RemoveSlot(ctx, slot)
				if removed {
					record(pool.ActionRemoveWorktree, slot.Path)
				}
				return opResult{err: err}
			},
		})
	}
	var report pool.SyncReport
	if len(plan.Add) > 0 {
		steps = append(steps, step{
			row:         poolSizeRow,
			verb:        verb,
			independent: true,
			work: func(ctx context.Context) opResult {
				report = repo.Sync(ctx, added, pool.SyncAuto)
				return opResult{}
			},
			after: func(a *App, _ opResult) tea.Cmd {
				a.issues = append(a.issues, report.Issues...)
				return nil
			},
		})
	}
	changes := len(plan.Add) + len(plan.Remove)
	return action{
		label: verb + " to " + plural(plan.Target, "worktree", "worktrees"),
		steps: steps,
		done: func(a *App, results []opResult) tea.Cmd {
			failed := 0
			for _, res := range results {
				if res.err != nil {
					failed++
				}
			}
			scaled := "Scaled to " + plural(plan.Target, "worktree", "worktrees")
			switch {
			case failed > 0:
				a.notify(levelError, fmt.Sprintf("%d of %d worktree changes failed; %s shows why", failed, changes, keys.Key(keymap.HomeLog)))
			case len(unrecorded) > 0:
				a.notify(levelWarn, fmt.Sprintf("%s, but dv could not record %d of the changes in the action log: %v", scaled, len(unrecorded), unrecorded[0]))
			case len(report.Issues) > 0:
				a.notify(levelWarn, scaled+"; sync reported issues")
			default:
				a.notify(levelInfo, scaled)
			}
			return nil
		},
	}
}

// poolSizeNote is what the pool size row says beside the size, w cells at
// most: the resize at work, what enter would add or remove, or how the
// pool's worktrees are used. Where the long form does not fit, a shorter
// one says the same, so the note always names what enter changes rather
// than stopping mid-word.
func (s *configScreen) poolSizeNote(a *App, w int) string {
	if label, busy := s.resizing(a); busy {
		return truncate(a.spinner.View()+" "+stMuted.Render(label), w)
	}
	forms := s.poolSizeNoteForms(a)
	for _, form := range forms {
		if width(form) <= w {
			return stMuted.Render(form)
		}
	}
	return stMuted.Render(truncate(forms[len(forms)-1], w))
}

// poolSizeNoteForms are the ways the pool size row's note can say what it
// says, longest first.
func (s *configScreen) poolSizeNoteForms(a *App) []string {
	// Removing more than this many, the note counts them rather than naming
	// them.
	const removalsNamed = 2
	plan := s.poolSizePlan(a, s.poolSizeTarget(a))
	apply := keys.Key(keymap.ConfigEdit)
	switch {
	case len(plan.Add) == 1:
		added := plan.Add[0].Name
		return []string{apply + " adds " + added, "adds " + added, "+" + added}
	case len(plan.Add) > 1:
		first, last := plan.Add[0], plan.Add[len(plan.Add)-1]
		added := first.Name + " to " + last.Name
		return []string{apply + " adds " + added, "adds " + added, "+" + added, "+" + slotRange(first, last)}
	case len(plan.Remove) > 0 && len(plan.Remove) <= removalsNamed:
		removed := slices.SortedFunc(slices.Values(plan.Remove), func(first, second pool.Slot) int { return first.Num - second.Num })
		var names []string
		for _, slot := range removed {
			names = append(names, slot.Name)
		}
		listed := strings.Join(names, " and ")
		forms := []string{apply + " removes " + listed, "removes " + listed, "−" + strings.Join(names, ", ")}
		if len(removed) == 2 {
			forms = append(forms, "−"+slotRange(removed[0], removed[1]))
		}
		return forms
	case len(plan.Remove) > removalsNamed:
		count := len(plan.Remove)
		return []string{apply + " removes " + plural(count, "free worktree", "free worktrees"), "removes " + strconv.Itoa(count) + " free", "−" + strconv.Itoa(count) + " free"}
	}
	free, known := a.freeCount()
	checkedOut := len(a.snap.CheckedOut())
	if !known {
		return []string{fmt.Sprintf("%d checked out · counting free…", checkedOut), fmt.Sprintf("%d out · counting…", checkedOut)}
	}
	return []string{fmt.Sprintf("%d checked out · %d free", checkedOut, free), fmt.Sprintf("%d out · %d free", checkedOut, free), fmt.Sprintf("%d free", free)}
}

// slotRange names two worktrees as one short range, such as dev-4–6, when
// the second's name is the first's with another number, and otherwise
// both, joined by a comma.
func slotRange(first, last pool.Slot) string {
	prefix := strings.TrimSuffix(first.Name, strconv.Itoa(first.Num))
	if last.Name == prefix+strconv.Itoa(last.Num) {
		return first.Name + "–" + strconv.Itoa(last.Num)
	}
	return first.Name + "," + last.Name
}
