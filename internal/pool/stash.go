package pool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// stashChanges saves the uncommitted changes in worktree, untracked files
// included, as a stash entry with a dv message, and returns the entry's
// commit. Every worktree shares one stash list and other processes push to it
// too, so the entry is found by a token unique to this call, never by its
// position. It returns "" when there was nothing to save.
//
// git can store the entry and clean the worktree, then fail on a later step,
// so a failed push is not taken to mean nothing happened: an entry it stored
// is put back into the worktree, even once ctx is done. On error the commit
// is returned only when the changes stay in the stash.
func stashChanges(ctx context.Context, worktree, message string) (string, error) {
	token, err := stashToken()
	if err != nil {
		return "", err
	}
	message = fmt.Sprintf("dv %s [%s]", message, token)
	out, pushErr := gitx.Run(ctx, worktree, "stash", "push", "--include-untracked", "--message", message)
	pushed := pushErr == nil
	nothingToSave := pushed && strings.Contains(out, "No local changes to save")
	if nothingToSave {
		return "", nil
	}

	// The entry is looked for even once ctx is done: a push that ctx cut short
	// may have stored it, and its commit is then the only way to it.
	commit, found, listErr := stashWithToken(context.WithoutCancel(ctx), worktree, token)
	switch {
	case listErr != nil && !pushed:
		return "", &Remains{
			Failure: errors.New(gitx.Message(pushErr)),
			Left:    fmt.Sprintf("dv could not read the stash list to see whether git stored them as %q: %v", message, listErr),
		}
	case listErr != nil:
		return "", &Remains{
			Failure: fmt.Errorf("dv could not read the stash list: %w", listErr),
			Left:    fmt.Sprintf("git stashed them as %q", message),
		}
	case found && !pushed:
		failure := errors.New(gitx.Message(pushErr))
		if err := restoreStash(context.WithoutCancel(ctx), worktree, commit); err != nil {
			return commit, &Remains{Failure: failure, Left: err.Error()}
		}
		return "", failure
	case !pushed:
		return "", errors.New(gitx.Message(pushErr))
	case !found:
		return "", &Remains{
			Failure: errors.New("the stash entry left the stash list before dv noted its commit"),
			Left:    fmt.Sprintf("git stashed them as %q, and `git fsck --unreachable` finds it", message),
		}
	}
	return commit, nil
}

// stashWithToken finds the stash entry whose message ends with token.
func stashWithToken(ctx context.Context, dir, token string) (commit string, found bool, err error) {
	entries, err := stashEntries(ctx, dir)
	if err != nil {
		return "", false, err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.subject, "["+token+"]") {
			return entry.commit, true, nil
		}
	}
	return "", false, nil
}

// stashToken is a short random token that tells one stash entry dv made
// apart from every other.
func stashToken() (string, error) {
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

// stashEntry is one entry of the stash list, which is ordered newest first.
type stashEntry struct {
	commit  string
	subject string // "On <branch>: <message>"
}

func stashEntries(ctx context.Context, dir string) ([]stashEntry, error) {
	out, err := gitx.Run(ctx, dir, "stash", "list", "--format=%H%x00%gs")
	if err != nil {
		return nil, errors.New(gitx.Message(err))
	}
	var entries []stashEntry
	for _, line := range strings.Split(out, "\n") {
		if commit, subject, ok := strings.Cut(line, "\x00"); ok {
			entries = append(entries, stashEntry{commit: commit, subject: subject})
		}
	}
	return entries, nil
}

// restoreStash puts the changes stashed at commit back into worktree, staged
// changes and untracked files included, and drops the entry from the stash
// list. It puts them back only into a clean worktree: git applies them over
// changes in other files, such as those a checkout cancelled partway left at
// the base ref, and the two would mix. Its error says where the changes are.
func restoreStash(ctx context.Context, worktree, commit string) error {
	if !worktreeClean(ctx, worktree) {
		return fmt.Errorf("the worktree holds other changes, so dv left its changes in the stash as %s", commit)
	}
	if _, err := gitx.Run(ctx, worktree, "stash", "apply", "--index", commit); err != nil {
		return fmt.Errorf("dv could not put its changes back (%s), so they are in the stash as %s", gitx.Message(err), commit)
	}
	if err := dropStash(ctx, worktree, commit); err != nil {
		return fmt.Errorf("its changes are back, but stash entry %s stays: %w", commit, err)
	}
	return nil
}

// dropStash removes the entry whose commit is commit from the stash list. An
// entry already gone from the list needs no dropping.
func dropStash(ctx context.Context, dir, commit string) error {
	position, found, err := stashPosition(ctx, dir, commit)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return dropStashEntry(ctx, dir, commit, position)
}

// dropStashEntry drops the entry for commit, expected at position. git drops
// entries by position, and the list shifts when another process pushes or
// drops in between, so an entry dropped in its place is stored back and the
// entry is looked for again.
func dropStashEntry(ctx context.Context, dir, commit string, position int) error {
	const attempts = 3
	for range attempts {
		out, err := gitx.Run(ctx, dir, "stash", "drop", "stash@{"+strconv.Itoa(position)+"}")
		if err != nil {
			return errors.New(gitx.Message(err))
		}
		dropped := droppedCommit(out)
		switch dropped {
		case commit:
			return nil
		case "":
			return fmt.Errorf("could not tell which entry git dropped: %s", out)
		}
		if err := storeStash(ctx, dir, dropped); err != nil {
			return fmt.Errorf("dropped entry %s in its place and could not store it back: %w", dropped, err)
		}
		var found bool
		position, found, err = stashPosition(ctx, dir, commit)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
	}
	return errors.New("the stash list kept changing under dv")
}

func stashPosition(ctx context.Context, dir, commit string) (position int, found bool, err error) {
	entries, err := stashEntries(ctx, dir)
	if err != nil {
		return 0, false, err
	}
	for i, entry := range entries {
		if entry.commit == commit {
			return i, true, nil
		}
	}
	return 0, false, nil
}

// droppedCommit reads the commit from git's "Dropped stash@{0} (<commit>)".
func droppedCommit(out string) string {
	opening, closing := strings.LastIndexByte(out, '('), strings.LastIndexByte(out, ')')
	if opening < 0 || closing < opening {
		return ""
	}
	return out[opening+1 : closing]
}

// storeStash puts the stash commit back on top of the stash list under its
// original message.
func storeStash(ctx context.Context, dir, commit string) error {
	subject, err := gitx.Run(ctx, dir, "log", "-1", "--format=%s", commit)
	if err != nil {
		return errors.New(gitx.Message(err))
	}
	if _, err := gitx.Run(ctx, dir, "stash", "store", "--message", subject, commit); err != nil {
		return errors.New(gitx.Message(err))
	}
	return nil
}
