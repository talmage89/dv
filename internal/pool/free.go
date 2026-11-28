package pool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// Changes chooses what freeing a worktree does with its uncommitted changes.
type Changes int

const (
	// RefuseChanges frees only a worktree without uncommitted changes, and
	// returns ErrDirty for one with them. It is the zero value, so nothing is
	// discarded unless a caller asks.
	RefuseChanges Changes = iota
	// DiscardChanges throws the changes away, untracked files included.
	// Files the branch ignores stay, even where the base ref does not ignore
	// them.
	DiscardChanges
	// StashChanges saves the changes as a stash entry first, untracked files
	// included, so `git stash apply` brings them back.
	StashChanges
)

// Freed is what freeing a branch's worktree did.
type Freed struct {
	// Commit is the branch's tip, which brings a removed branch back:
	// git branch <name> <commit>.
	Commit string
	// Worktree is the worktree freed; empty when the branch held none.
	Worktree string
	// Stash is the commit of the stash entry holding the worktree's changes;
	// empty when none was made.
	Stash string
	// Discarded counts the changed and untracked paths thrown away.
	Discarded int
	// Warning is what git reported from a step that still did its work, such
	// as a failing post-checkout hook after the worktree moved.
	Warning string
}

func (f *Freed) warn(text string) {
	if f.Warning != "" {
		f.Warning += "; "
	}
	f.Warning += text
}

// Detach frees the worktree holding branch and keeps the branch, so it can be
// checked out again later. The worktree is detached at the base ref rather
// than removed, so a session running in it keeps a valid directory and finds
// itself on the base ref. A branch that holds no worktree is left alone.
//
// On error the worktree is as it was, or the error says what was left behind
// and Freed.Stash names any stash entry holding its changes.
func (r *Repo) Detach(ctx context.Context, branch string, changes Changes) (Freed, error) {
	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return Freed{}, err
	}
	return r.free(ctx, snap, branch, "detach", changes)
}

// Park marks branch parked, so it stays listed on the home screen, and frees
// its worktree as Detach does. A branch that holds no worktree is only
// marked. If freeing fails, the branch is not left marked.
func (r *Repo) Park(ctx context.Context, branch string, changes Changes) (Freed, error) {
	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return Freed{}, err
	}
	local, err := localBranch(snap, branch)
	if err != nil {
		return Freed{}, err
	}
	if _, err := gitx.Run(ctx, r.Main, "config", "--local", "branch."+branch+"."+parkedKey, "true"); err != nil {
		return Freed{}, fmt.Errorf("park %s: %s", branch, gitx.Message(err))
	}
	freed, err := r.free(ctx, snap, branch, "park", changes)
	if err != nil && !local.Parked {
		_ = r.unpark(ctx, branch)
	}
	return freed, err
}

// Unpark removes the parked mark. The branch stays wherever it is.
func (r *Repo) Unpark(ctx context.Context, branch string) error {
	poolChange.Lock()
	defer poolChange.Unlock()
	return r.unpark(ctx, branch)
}

func (r *Repo) unpark(ctx context.Context, branch string) error {
	_, err := gitx.Run(ctx, r.Main, "config", "--local", "--unset", "branch."+branch+"."+parkedKey)
	if err != nil && gitx.ExitCode(err) == configKeyNotSet {
		return nil // was not parked
	}
	return err
}

// configKeyNotSet is git config's exit status for unsetting a key that is not
// set.
const configKeyNotSet = 5

// Remove deletes branch from the clone (git branch -D), first freeing its
// worktree as Detach does when it is checked out. Commits only on the branch
// leave with it; Freed.Commit brings them back. If git cannot delete the
// branch, it is checked out in its worktree again with any stashed changes
// put back, though discarded changes stay discarded.
func (r *Repo) Remove(ctx context.Context, branch string, changes Changes) (Freed, error) {
	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return Freed{}, err
	}
	freed, err := r.free(ctx, snap, branch, "remove", changes)
	if err != nil {
		return freed, err
	}
	if _, err := gitx.Run(ctx, r.Main, "branch", "-D", branch); err != nil {
		return r.unfree(ctx, branch, freed, fmt.Errorf("remove %s: %s", branch, gitx.Message(err)))
	}
	return freed, nil
}

// free detaches the worktree holding branch at the base ref, first dealing
// with its uncommitted changes as changes says. verb names the action in a
// stash entry's message.
func (r *Repo) free(ctx context.Context, snap *Snapshot, branch, verb string, changes Changes) (Freed, error) {
	local, err := localBranch(snap, branch)
	if err != nil {
		return Freed{}, err
	}
	freed := Freed{Commit: local.Commit}
	slot, held := snap.SlotFor(branch)
	if !held {
		return freed, nil
	}
	if slot.Main {
		return Freed{}, fmt.Errorf("%s: %w", branch, ErrInMain)
	}
	status := StatusOf(ctx, slot.Path)
	if status.Err != "" {
		return Freed{}, fmt.Errorf("status of %s: %s", branch, status.Err)
	}
	freed.Worktree = slot.Path
	target := r.detachTarget(ctx)

	switch {
	case !status.Dirty:
		return detachKeeping(ctx, freed, branch, target)
	case changes == DiscardChanges:
		return detachDiscarding(ctx, freed, branch, target, status.Files)
	case changes == StashChanges:
		return detachStashing(ctx, freed, branch, target, verb+" from "+slot.Name)
	}
	return Freed{}, fmt.Errorf("%s: %w (%d files)", branch, ErrDirty, status.Files)
}

// detachKeeping detaches a worktree without forcing, so git refuses rather
// than overwrite anything that appeared since its status was read.
func detachKeeping(ctx context.Context, freed Freed, branch, target string) (Freed, error) {
	moved, err := detachWorktree(ctx, freed.Worktree, branch, target, false)
	if err != nil && !moved {
		return Freed{}, detachFailure(ctx, freed, branch, target, err)
	}
	if err != nil {
		freed.warn(gitx.Message(err))
	}
	return freed, nil
}

// detachDiscarding detaches a worktree, throwing its changes away. Tracked
// changes go with the forced checkout, which git either does or refuses as a
// whole; untracked files go after it, so a refused checkout loses nothing.
// Which files are untracked is read before the checkout, while the branch's
// own ignore rules apply, so a file only the branch ignores stays.
func detachDiscarding(ctx context.Context, freed Freed, branch, target string, changed int) (Freed, error) {
	untracked, err := untrackedFiles(ctx, freed.Worktree)
	if err != nil {
		return Freed{}, fmt.Errorf("list the untracked files in %s: %s", branch, gitx.Message(err))
	}
	moved, err := detachWorktree(ctx, freed.Worktree, branch, target, true)
	if err != nil && !moved {
		return Freed{}, detachFailure(ctx, freed, branch, target, err)
	}
	if err != nil {
		freed.warn(gitx.Message(err))
	}
	if err := removeUntracked(ctx, freed.Worktree, untracked); err != nil {
		freed.warn("could not remove untracked files: " + err.Error())
	}
	freed.Discarded = changed
	return freed, nil
}

// untrackedFiles lists the files in worktree that git status counts as
// untracked, by the ignore rules of what is checked out there. A nested
// repository is left out, as git clean leaves it.
func untrackedFiles(ctx context.Context, worktree string) ([]string, error) {
	out, err := gitx.Run(ctx, worktree, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, file := range strings.Split(out, "\x00") {
		nestedRepository := strings.HasSuffix(file, "/")
		if file != "" && !nestedRepository {
			files = append(files, file)
		}
	}
	return files, nil
}

// removeUntracked deletes files from worktree, then the directories that
// deleting them left empty. A file the checkout made tracked holds what the
// checkout put there, not the discarded change, so it stays.
func removeUntracked(ctx context.Context, worktree string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	out, err := gitx.Run(ctx, worktree, "ls-files", "-z")
	if err != nil {
		return errors.New(gitx.Message(err))
	}
	tracked := map[string]bool{}
	for _, file := range strings.Split(out, "\x00") {
		tracked[file] = true
	}
	var failures []error
	for _, file := range files {
		if tracked[file] {
			continue
		}
		if err := os.Remove(filepath.Join(worktree, file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, err)
			continue
		}
		removeEmptyParents(worktree, filepath.Dir(file))
	}
	return errors.Join(failures...)
}

// removeEmptyParents removes dir, relative to worktree, and each directory
// above it in turn while it is empty.
func removeEmptyParents(worktree, dir string) {
	for dir != "." && os.Remove(filepath.Join(worktree, dir)) == nil {
		dir = filepath.Dir(dir)
	}
}

// detachStashing stashes a worktree's changes, then detaches it. If the
// worktree cannot be detached, the changes go back where they were.
func detachStashing(ctx context.Context, freed Freed, branch, target, message string) (Freed, error) {
	stash, err := stashChanges(ctx, freed.Worktree, message)
	if err != nil {
		failure := fmt.Errorf("stash the changes in %s: %w", branch, err)
		if stash == "" {
			return Freed{}, failure
		}
		freed.Stash = stash
		return freed, failure
	}
	freed.Stash = stash
	moved, err := detachWorktree(ctx, freed.Worktree, branch, target, false)
	if err != nil && !moved {
		failure := detachFailure(ctx, freed, branch, target, err)
		return restoreAfter(ctx, freed, failure)
	}
	if err != nil {
		freed.warn(gitx.Message(err))
	}
	return freed, nil
}

// detachWorktree checks target out detached in worktree. A failing
// post-checkout hook makes git report an error after the worktree has moved,
// so moved says whether HEAD left branch despite an error.
func detachWorktree(ctx context.Context, worktree, branch, target string, force bool) (moved bool, err error) {
	args := []string{"checkout", "--detach"}
	if force {
		args = append(args, "--force")
	}
	if _, err := gitx.Run(ctx, worktree, append(args, target)...); err != nil {
		return headLeft(ctx, worktree, branch), err
	}
	return true, nil
}

// detachFailure says why the checkout detaching branch failed, leaving HEAD
// on branch. A checkout that ctx cut short can have left the worktree's files
// partly at target, so the failure says so and how to put them back.
func detachFailure(ctx context.Context, freed Freed, branch, target string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("detach %s was cancelled partway: %s still holds it, though its files may be partly at %s (git checkout --force %s puts them back)",
			branch, baseName(freed.Worktree), target, branch)
	}
	return fmt.Errorf("detach %s: %s", branch, gitx.Message(err))
}

// headLeft reports whether worktree's HEAD no longer holds branch: it is
// detached or on another branch. HEAD is read even once ctx is done, since a
// checkout that ctx cut short is the case that must not pass for one that
// moved. A HEAD that cannot be read has not been seen to leave.
func headLeft(ctx context.Context, worktree, branch string) bool {
	head, err := gitx.Run(context.WithoutCancel(ctx), worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
	detached := gitx.ExitCode(err) == symbolicRefNotSymbolic
	return detached || (err == nil && head != branch)
}

// symbolicRefNotSymbolic is git symbolic-ref --quiet's exit status for a HEAD
// that names no branch.
const symbolicRefNotSymbolic = 1

// unfree checks branch out again in the worktree free took it from, and puts
// back any stash free made, after a later step of an action failed. It
// returns failure, adding whatever could not be put back.
func (r *Repo) unfree(ctx context.Context, branch string, freed Freed, failure error) (Freed, error) {
	if freed.Worktree == "" {
		return Freed{}, failure
	}
	if _, err := gitx.Run(ctx, freed.Worktree, "checkout", branch); err != nil {
		failure = fmt.Errorf("%w; dv could not check it out again: %s", failure, gitx.Message(err))
		if freed.Stash != "" {
			return freed, fmt.Errorf("%w; its changes are in the stash as %s", failure, freed.Stash)
		}
		return Freed{}, failure
	}
	if freed.Discarded > 0 {
		failure = fmt.Errorf("%w; it is checked out again, but its discarded changes are gone", failure)
	}
	return restoreAfter(ctx, freed, failure)
}

// restoreAfter puts back the stash freed made, if any, after failure undid
// the rest of an action. It returns failure, adding where the changes are if
// they could not be put back. Once ctx is done it runs no more git, so the
// changes stay in the stash.
func restoreAfter(ctx context.Context, freed Freed, failure error) (Freed, error) {
	if freed.Stash == "" {
		return Freed{}, failure
	}
	if ctx.Err() != nil {
		return freed, fmt.Errorf("%w; its changes are in the stash as %s", failure, freed.Stash)
	}
	if err := restoreStash(ctx, freed.Worktree, freed.Stash); err != nil {
		return freed, fmt.Errorf("%w; %w", failure, err)
	}
	return Freed{}, failure
}

// detachTarget is where freed worktrees are detached: the base ref, so the
// next branch checked out there starts from a recent tree, or HEAD when the
// base ref does not resolve.
func (r *Repo) detachTarget(ctx context.Context) string {
	if r.refExists(ctx, r.Base) {
		return r.Base
	}
	return "HEAD"
}

func localBranch(snap *Snapshot, name string) (*Branch, error) {
	if branch := snap.Branches[name]; branch != nil {
		return branch, nil
	}
	return nil, fmt.Errorf("%s: no such local branch", name)
}
