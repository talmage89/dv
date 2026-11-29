package pool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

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
	// them, except where the base ref tracks the same path: the checkout
	// puts the base ref's copy there.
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
	// Upstream is the upstream a removed branch had, which brings it back
	// along with Commit; Remove sets it, and detach and park, which keep
	// the branch and its upstream, leave it empty.
	Upstream Upstream
	// Parked marks a removed branch that was parked, which git unmarks as it
	// deletes the branch; Remove sets it.
	Parked bool
	// Warning is what git reported from a step that still did its work, such
	// as a failing post-checkout hook after the worktree moved.
	Warning string
}

// Entry is the action log entry for kind having freed branch as f says.
func (f Freed) Entry(kind ActionKind, branch string) Action {
	return Action{Kind: kind, Branch: branch, Commit: f.Commit, Worktree: f.Worktree, Stash: f.Stash, Discarded: f.Discarded, Upstream: f.Upstream, Parked: f.Parked}
}

// SweepEntry is the action log entry for sweeping candidate as f says: a
// remove when its branch is gone on origin, else a detach, marked as the
// sweep's.
func (f Freed) SweepEntry(candidate SweepCandidate) Action {
	kind := ActionDetach
	if candidate.Gone {
		kind = ActionRemove
	}
	entry := f.Entry(kind, candidate.Branch)
	entry.By = ActionSweep
	return entry
}

func (f *Freed) warn(text string) {
	if f.Warning != "" {
		f.Warning += "; "
	}
	f.Warning += text
}

// Remains is the failure of a change that could not leave things as they
// were, with what it left behind instead: a worktree whose files are partly
// at the base ref, say, or a stash entry holding changes dv could not put
// back. A change that fails that way returns a Remains or wraps one.
type Remains struct {
	Failure error  // what went wrong
	Left    string // what the change left behind, and how to put it back
}

func (remains *Remains) Error() string { return remains.Failure.Error() + "; " + remains.Left }

func (remains *Remains) Unwrap() error { return remains.Failure }

// LeftBehind lists what err says its failed change left behind, in the order
// the change left it. It is empty when the change left things as they were.
func LeftBehind(err error) []string {
	var remains *Remains
	if !errors.As(err, &remains) {
		return nil
	}
	return append(LeftBehind(remains.Failure), remains.Left)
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
// marked. If freeing fails, the mark comes off again, even once ctx is done:
// a park cancelled partway must not leave the branch marked.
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
		if unparkErr := r.unpark(context.WithoutCancel(ctx), branch); unparkErr != nil {
			err = &Remains{Failure: err, Left: fmt.Sprintf("%s is still marked parked: %s", branch, gitx.Message(unparkErr))}
		}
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
	return r.remove(ctx, snap, branch, changes)
}

// CommitsOnlyOnBranchError is RemoveLosingAtMost refusing a branch that
// more commits exist only on than it may lose.
type CommitsOnlyOnBranchError struct {
	Branch string
	Count  int // commits only on Branch, which removing it would lose
}

func (e *CommitsOnlyOnBranchError) Error() string {
	return fmt.Sprintf("remove %s: %d commits exist only on it", e.Branch, e.Count)
}

// RemoveLosingAtMost removes branch as Remove does, but only while at most
// atMost commits exist only on it: the most an interface has said removing
// it loses. The commits are counted as Stake counts them, in the pool's
// turn, at the branch's tip as it is removed, so a branch that gained a
// commit after the interface last looked never loses it unsaid. When there
// are more, it touches nothing and returns a *CommitsOnlyOnBranchError.
func (r *Repo) RemoveLosingAtMost(ctx context.Context, branch string, changes Changes, atMost int) (Freed, error) {
	poolChange.Lock()
	defer poolChange.Unlock()
	snap, err := r.Snapshot(ctx)
	if err != nil {
		return Freed{}, err
	}
	if _, err := localBranch(snap, branch); err != nil {
		return Freed{}, err
	}
	onlyOnBranch, err := r.commitsOnlyOn(ctx, snap, branch)
	if err != nil {
		return Freed{}, err
	}
	if onlyOnBranch > atMost {
		return Freed{}, &CommitsOnlyOnBranchError{Branch: branch, Count: onlyOnBranch}
	}
	return r.remove(ctx, snap, branch, changes)
}

// remove frees branch's worktree and deletes branch, as Remove describes,
// in the pool's turn the caller holds, from snap read in it.
func (r *Repo) remove(ctx context.Context, snap *Snapshot, branch string, changes Changes) (Freed, error) {
	local, err := localBranch(snap, branch)
	if err != nil {
		return Freed{}, err
	}
	upstream, err := r.upstreamOf(ctx, branch)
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
	freed.Upstream, freed.Parked = upstream, local.Parked
	return freed, nil
}

// upstreamOf reads branch's upstream from its config: the zero Upstream when
// it has none.
func (r *Repo) upstreamOf(ctx context.Context, branch string) (Upstream, error) {
	var upstream Upstream
	for key, value := range map[string]*string{"remote": &upstream.Remote, "merge": &upstream.Merge} {
		got, err := gitx.Run(ctx, r.Main, "config", "--get", "branch."+branch+"."+key)
		if err != nil && gitx.ExitCode(err) != configKeyMissing {
			return Upstream{}, fmt.Errorf("upstream of %s: %s", branch, gitx.Message(err))
		}
		*value = got
	}
	if upstream.Remote == "" || upstream.Merge == "" {
		return Upstream{}, nil
	}
	return upstream, nil
}

// configKeyMissing is git config --get's exit status for a key that is not
// set.
const configKeyMissing = 1

// free detaches the worktree holding branch at the base ref, first dealing
// with its uncommitted changes as changes says. verb names the action in a
// failure and in a stash entry's message.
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
		return detachKeeping(ctx, freed, verb, branch, target)
	case changes == DiscardChanges:
		return detachDiscarding(ctx, freed, verb, branch, target, status.Files)
	case changes == StashChanges:
		return detachStashing(ctx, freed, verb, branch, target, verb+" from "+slot.Name)
	}
	files := "files"
	if status.Files == 1 {
		files = "file"
	}
	return Freed{}, fmt.Errorf("%s: %w (%d %s)", branch, ErrDirty, status.Files, files)
}

// detachKeeping detaches a worktree without forcing, so git refuses rather
// than overwrite anything that appeared since its status was read.
func detachKeeping(ctx context.Context, freed Freed, verb, branch, target string) (Freed, error) {
	moved, err := detachWorktree(ctx, freed.Worktree, branch, target, false)
	if err != nil && !moved {
		return Freed{}, detachFailure(ctx, freed, verb, branch, target, err)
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
// own ignore rules apply, so a file only the branch ignores stays, unless
// the base ref tracks it and the checkout puts the base ref's copy there.
func detachDiscarding(ctx context.Context, freed Freed, verb, branch, target string, changed int) (Freed, error) {
	untracked, err := untrackedFiles(ctx, freed.Worktree)
	if err != nil {
		return Freed{}, fmt.Errorf("list the untracked files in %s: %s", branch, gitx.Message(err))
	}
	moved, err := detachWorktree(ctx, freed.Worktree, branch, target, true)
	if err != nil && !moved {
		return Freed{}, detachFailure(ctx, freed, verb, branch, target, err)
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
	out, err := gitx.Run(ctx, worktree, slices.Concat(untrackedCacheOff, []string{"ls-files", "-z", "--others", "--exclude-standard"})...)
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

// removeUntracked deletes those of files, the untracked files listed before
// the worktree moved, that are untracked still, then the directories that
// deleting them left empty. A path the checkout made tracked holds what the
// checkout put there, not the discarded change, so it stays, and so does a
// path that names a tracked file in other letter case, which on a
// case-insensitive file system is that file.
func removeUntracked(ctx context.Context, worktree string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	untracked, err := untrackedNow(ctx, worktree)
	if err != nil {
		return err
	}
	tracked, err := trackedByCase(ctx, worktree)
	if err != nil {
		return err
	}
	var failures []error
	for _, file := range files {
		stillUntracked := untracked.holds(file)
		sameFileAsTracked := tracked.sameFile(worktree, file)
		if !stillUntracked || sameFileAsTracked {
			continue
		}
		if err := removeFile(worktree, file); err != nil {
			failures = append(failures, err)
			continue
		}
		removeEmptyParents(worktree, filepath.Dir(file))
	}
	return errors.Join(failures...)
}

// untrackedPaths is what git lists as untracked in a worktree: files, and
// directories holding nothing tracked, which end in a slash.
type untrackedPaths map[string]bool

// untrackedNow lists the untracked paths in worktree as it stands, ignored
// ones included, since a file only the base ref ignores was still a change
// on the branch.
func untrackedNow(ctx context.Context, worktree string) (untrackedPaths, error) {
	out, err := gitx.Run(ctx, worktree, slices.Concat(untrackedCacheOff, []string{"ls-files", "-z", "--others", "--directory"})...)
	if err != nil {
		return nil, errors.New(gitx.Message(err))
	}
	untracked := untrackedPaths{}
	for _, entry := range strings.Split(out, "\x00") {
		untracked[entry] = true
	}
	return untracked, nil
}

// holds reports whether file, as git names it, is untracked: listed itself,
// or inside a directory that holds nothing tracked.
func (untracked untrackedPaths) holds(file string) bool {
	if untracked[file] {
		return true
	}
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		if untracked[dir+"/"] {
			return true
		}
	}
	return false
}

// trackedPaths groups the paths tracked in a worktree by their lowercase
// form, so a path differing from one only in letter case is found.
type trackedPaths map[string][]string

// trackedByCase lists the paths tracked in worktree as it stands.
func trackedByCase(ctx context.Context, worktree string) (trackedPaths, error) {
	out, err := gitx.Run(ctx, worktree, "ls-files", "-z")
	if err != nil {
		return nil, errors.New(gitx.Message(err))
	}
	tracked := trackedPaths{}
	for _, file := range strings.Split(out, "\x00") {
		lowercase := strings.ToLower(file)
		tracked[lowercase] = append(tracked[lowercase], file)
	}
	return tracked, nil
}

// sameFile reports whether file, in worktree, is the file a tracked path in
// other letter case names, as it is on a case-insensitive file system.
func (tracked trackedPaths) sameFile(worktree, file string) bool {
	info, err := os.Lstat(filepath.Join(worktree, file))
	if err != nil {
		return false
	}
	for _, other := range tracked[strings.ToLower(file)] {
		otherInfo, err := os.Lstat(filepath.Join(worktree, other))
		if other != file && err == nil && os.SameFile(info, otherInfo) {
			return true
		}
	}
	return false
}

// removeFile deletes file, a path git reported inside worktree. A directory
// on its way that is a symbolic link stops it, so nothing beyond the link,
// inside the worktree or outside it, is reached. A symbolic link at file is
// itself deleted, never its target, and a directory is never deleted.
func removeFile(worktree, file string) error {
	if !filepath.IsLocal(file) {
		return fmt.Errorf("%s is not inside the worktree", file)
	}
	dir := ""
	for _, name := range strings.Split(filepath.Dir(file), string(filepath.Separator)) {
		if name == "." {
			break
		}
		dir = filepath.Join(dir, name)
		info, err := os.Lstat(filepath.Join(worktree, dir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is beyond the symbolic link %s", file, dir)
		}
	}
	full := filepath.Join(worktree, file)
	if err := syscall.Unlink(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &fs.PathError{Op: "remove", Path: full, Err: err}
	}
	return nil
}

// removeEmptyParents removes dir, relative to worktree, and each directory
// above it in turn while it is empty. It removes directories only: rmdir
// refuses a symbolic link or a file standing where a directory was.
func removeEmptyParents(worktree, dir string) {
	for dir != "." && syscall.Rmdir(filepath.Join(worktree, dir)) == nil {
		dir = filepath.Dir(dir)
	}
}

// detachStashing stashes a worktree's changes, then detaches it. If the
// worktree cannot be detached, the changes go back where they were.
func detachStashing(ctx context.Context, freed Freed, verb, branch, target, message string) (Freed, error) {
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
		failure := detachFailure(ctx, freed, verb, branch, target, err)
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
	recordUntrackedCache(ctx, worktree)
	return true, nil
}

// detachFailure says why the checkout detaching branch for the action verb
// names failed, leaving HEAD on branch. A checkout that ctx cut short can
// have left the worktree's files partly at target; unless the worktree is
// clean, the failure says so and how to put them back.
func detachFailure(ctx context.Context, freed Freed, verb, branch, target string, err error) error {
	cutShort := ctx.Err() != nil
	if cutShort && !worktreeClean(context.WithoutCancel(ctx), freed.Worktree) {
		return &Remains{
			Failure: fmt.Errorf("%s %s was cancelled partway", verb, branch),
			Left: fmt.Sprintf("%s still holds it, though its files may be partly at %s (git checkout --force %s puts them back)",
				baseName(freed.Worktree), target, branch),
		}
	}
	return fmt.Errorf("%s %s: %s", verb, branch, gitx.Message(err))
}

// worktreeClean reports whether git status reads worktree as holding nothing
// uncommitted.
func worktreeClean(ctx context.Context, worktree string) bool {
	status := StatusOf(ctx, worktree)
	return status.Err == "" && !status.Dirty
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
// back any stash free made, after a later step of an action failed. It runs
// to the end even once ctx is done, since the step that failed may have been
// cancelled, and an undo cut short would leave the branch out of its
// worktree. It returns failure, adding whatever could not be put back.
func (r *Repo) unfree(ctx context.Context, branch string, freed Freed, failure error) (Freed, error) {
	if freed.Worktree == "" {
		return Freed{}, failure
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := gitx.Run(ctx, freed.Worktree, "checkout", branch); err != nil {
		failure = &Remains{Failure: failure, Left: "dv could not check it out again: " + gitx.Message(err)}
		if freed.Stash != "" {
			return freed, &Remains{Failure: failure, Left: "its changes are in the stash as " + freed.Stash}
		}
		return Freed{}, failure
	}
	if freed.Discarded > 0 {
		failure = &Remains{Failure: failure, Left: "it is checked out again, but its discarded changes are gone"}
	}
	return restoreAfter(ctx, freed, failure)
}

// restoreAfter puts back the stash freed made, if any, after failure undid
// the rest of an action. Like the rest of an undo, it runs to the end even
// once ctx is done. It returns failure, adding where the changes are if they
// could not be put back.
func restoreAfter(ctx context.Context, freed Freed, failure error) (Freed, error) {
	if freed.Stash == "" {
		return Freed{}, failure
	}
	if err := restoreStash(context.WithoutCancel(ctx), freed.Worktree, freed.Stash); err != nil {
		return freed, &Remains{Failure: failure, Left: err.Error()}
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
