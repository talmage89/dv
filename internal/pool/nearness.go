package pool

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// Nearness is how near free worktrees are to what a checkout puts in one:
// for a worktree's HEAD commit, how many files differ between it and the
// checkout's target, which is how many files git rewrites to check the
// target out there. A HEAD it does not hold is of unknown nearness.
type Nearness map[string]int

// compare orders two worktree HEADs nearest first: fewer files to change
// first, and any of known nearness before one of unknown.
func (nearness Nearness) compare(head, other string) int {
	files, known := nearness[head]
	otherFiles, otherKnown := nearness[other]
	switch {
	case known && otherKnown:
		return cmp.Compare(files, otherFiles)
	case known:
		return -1
	case otherKnown:
		return 1
	}
	return 0
}

// CommitPair is a worktree's HEAD and a commit a checkout might put there.
type CommitPair struct {
	Head, Target string
}

// NearnessFrom is how near the worktrees whose HEADs are heads are to target,
// as far as apart has measured them.
func NearnessFrom(apart map[CommitPair]int, heads []string, target string) Nearness {
	nearness := Nearness{}
	for _, head := range heads {
		if files, measured := apart[CommitPair{Head: head, Target: target}]; measured {
			nearness[head] = files
		}
	}
	return nearness
}

// FreeHeads are the HEAD commits of the pooled worktrees a checkout could
// take: detached and present on disk, each once.
func (s *Snapshot) FreeHeads() []string {
	var heads []string
	for _, slot := range s.Slots {
		if slot.Detached() && !slot.Missing && slot.Head != "" && !slices.Contains(heads, slot.Head) {
			heads = append(heads, slot.Head)
		}
	}
	return heads
}

// diffHeader starts each pair's part of FilesApart's output. Git never
// starts a path it lists with a slash, so a header cannot pass for a path.
const diffHeader = "/"

// FilesApart counts, for each pair, the files that differ between its two
// commits, comparing their trees in one git process.
func (r *Repo) FilesApart(ctx context.Context, pairs []CommitPair) (map[CommitPair]int, error) {
	apart := make(map[CommitPair]int, len(pairs))
	if len(pairs) == 0 {
		return apart, nil
	}
	var input strings.Builder
	for _, pair := range pairs {
		fmt.Fprintf(&input, "%s %s\n", pair.Head, pair.Target)
	}
	// Each line names a commit and one to compare it with, which diff-tree
	// takes for its parent; --always gives a pair with no difference its
	// header too, so the headers number the pairs in order.
	out, err := gitx.RunInput(ctx, r.Main, []byte(input.String()),
		"diff-tree", "--stdin", "--always", "-r", "--name-only", "--no-renames", "-z", "--format="+diffHeader+"%H")
	if err != nil {
		return nil, fmt.Errorf("compare worktrees with what a checkout puts there: %s", gitx.Message(err))
	}
	measured := -1
	for _, field := range strings.Split(string(out), "\x00") {
		field = strings.TrimPrefix(field, "\n")
		switch {
		case strings.HasPrefix(field, diffHeader):
			measured++
			if measured >= len(pairs) || field != diffHeader+pairs[measured].Head {
				return nil, fmt.Errorf("compare worktrees with what a checkout puts there: git answered %q out of turn", field)
			}
			apart[pairs[measured]] = 0
		case field != "" && measured >= 0:
			apart[pairs[measured]]++
		}
	}
	if measured != len(pairs)-1 {
		return nil, fmt.Errorf("compare worktrees with what a checkout puts there: git compared %d of %d", measured+1, len(pairs))
	}
	return apart, nil
}

// ResolveCommits resolves each of refs to the commit it points at, all in one
// git process, leaving out those that point at none.
func (r *Repo) ResolveCommits(ctx context.Context, refs []string) map[string]string {
	commits := map[string]string{}
	if len(refs) == 0 {
		return commits
	}
	var input strings.Builder
	for _, ref := range refs {
		input.WriteString(ref + "^{commit}\n")
	}
	out, err := gitx.RunInput(ctx, r.Main, []byte(input.String()), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return commits
	}
	// A ref that resolves to no commit gets its line all the same, naming
	// the ref and why, such as "missing" or "ambiguous"; a commit's is its
	// name alone.
	for i, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if i < len(refs) && !strings.Contains(line, " ") {
			commits[refs[i]] = line
		}
	}
	return commits
}

// NearnessTo measures how near each free pooled worktree is to target, a
// revision a command is about to check out. Measuring is only a preference
// among free worktrees, so a target git cannot resolve yet, such as a branch
// still to be fetched from origin, or a measure that fails, leaves every
// worktree of unknown nearness.
func (r *Repo) NearnessTo(ctx context.Context, target string) Nearness {
	commit, err := gitx.Run(ctx, r.Main, "rev-parse", "--verify", "--quiet", target+"^{commit}")
	if err != nil {
		return Nearness{}
	}
	out, err := gitx.Run(ctx, r.Main, "worktree", "list", "--porcelain")
	if err != nil {
		return Nearness{}
	}
	var heads []string
	for _, worktree := range gitx.ParseWorktrees(out) {
		free := worktree.Detached && !worktree.Prunable && r.slotNum(worktree.Path) >= 0
		if free && !slices.Contains(heads, worktree.Head) {
			heads = append(heads, worktree.Head)
		}
	}
	pairs := make([]CommitPair, len(heads))
	for i, head := range heads {
		pairs[i] = CommitPair{Head: head, Target: commit}
	}
	apart, err := r.FilesApart(ctx, pairs)
	if err != nil {
		return Nearness{}
	}
	return NearnessFrom(apart, heads, commit)
}
