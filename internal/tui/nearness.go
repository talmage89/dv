package tui

import (
	"maps"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

// nearnessMeasuredMsg is what a background measure of nearness found.
type nearnessMeasuredMsg struct {
	// refCommits are the commits the base and the jump places' refs point
	// at, when the measure resolved them; nil when it did not.
	refCommits map[string]string
	apart      map[pool.CommitPair]int
}

// nearnessTo is how near the free worktrees are to commit, as far as the
// background measures know. A checkout's prediction and its work both
// choose by it, so they choose alike; a keypress never waits for a measure.
func (a *App) nearnessTo(commit string) pool.Nearness {
	return pool.NearnessFrom(a.filesApart, a.snap.FreeHeads(), commit)
}

// nearnessToRef is how near the free worktrees are to the commit ref
// pointed at when nearness was last measured.
func (a *App) nearnessToRef(ref string) pool.Nearness {
	return a.nearnessTo(a.refCommits[ref])
}

// nearnessRefs are the refs a checkout from home can put in a free worktree
// besides a branch: the base, and each jump place's ref.
func (a *App) nearnessRefs() []string {
	refs := []string{a.repo.Base}
	for _, place := range a.cfg.JumpPlaces() {
		if ref := placeRef(a, place); place.Target != config.JumpToMain && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// measureNearness measures in the background how many files differ between
// each free worktree's HEAD and each commit a checkout from home might put
// there that no measure has counted yet: the branches not checked out, the
// base, and the jump places' refs, which it resolves again after a fetch may
// have moved them. Commits never change, so a count holds while the context
// is open. One measure runs at a time, and each snapshot read starts the
// next when anything is left.
func (a *App) measureNearness() tea.Cmd {
	if !a.inContext() || a.measuring {
		return nil
	}
	heads := a.observed.snap.FreeHeads()
	targets := slices.Collect(maps.Values(a.refCommits))
	for _, branch := range a.observed.snap.Branches {
		if branch.Worktree == "" {
			targets = append(targets, branch.Commit)
		}
	}
	unmeasured := unmeasuredPairs(a.filesApart, heads, targets)
	resolveRefs := !a.refsResolved
	if len(unmeasured) == 0 && !resolveRefs {
		return nil
	}
	a.measuring = true
	repo, ctx := a.repo, a.background
	measured := make(map[pool.CommitPair]int, len(a.filesApart))
	maps.Copy(measured, a.filesApart)
	var refs []string
	if resolveRefs {
		refs = a.nearnessRefs()
	}
	return a.bound(func() tea.Msg {
		var refCommits map[string]string
		if resolveRefs {
			refCommits = repo.ResolveCommits(ctx, refs)
			for _, pair := range unmeasured {
				measured[pair] = 0 // already to be measured
			}
			unmeasured = append(unmeasured, unmeasuredPairs(measured, heads, slices.Collect(maps.Values(refCommits)))...)
		}
		apart, _ := repo.FilesApart(ctx, unmeasured)
		return nearnessMeasuredMsg{refCommits: refCommits, apart: apart}
	})
}

// unmeasuredPairs are the pairs of heads and targets that measured has not
// counted, each once.
func unmeasuredPairs(measured map[pool.CommitPair]int, heads, targets []string) []pool.CommitPair {
	var pairs []pool.CommitPair
	for _, head := range heads {
		for _, target := range targets {
			pair := pool.CommitPair{Head: head, Target: target}
			if _, counted := measured[pair]; !counted && !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	return pairs
}

// tookNearness keeps what a measure found. A measure that failed leaves its
// pairs to the measure the next snapshot read starts.
func (a *App) tookNearness(msg nearnessMeasuredMsg) {
	a.measuring = false
	if msg.refCommits != nil {
		a.refCommits, a.refsResolved = msg.refCommits, true
	}
	maps.Copy(a.filesApart, msg.apart)
}
