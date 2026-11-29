package pool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"
)

// Action is one entry of a context's action log: what dv did, to which
// branch or worktree, and the commit the branch pointed at, so the action can
// be undone even after the branch's name is gone. Sweep and scale change
// several branches or worktrees at once, and each change is an entry of its
// own whose By names them. The JSON keys are the log's file format, declared
// here so renaming a field never breaks a log already written.
type Action struct {
	Time     time.Time  `json:"time"`
	Kind     ActionKind `json:"action"`
	By       ActionKind `json:"by,omitempty"` // ActionSweep or ActionScale, for one of their changes
	Branch   string     `json:"branch,omitempty"`
	Commit   string     `json:"commit,omitempty"`   // full hash the branch pointed at
	Worktree string     `json:"worktree,omitempty"` // path of the worktree it acted in
	Stash    string     `json:"stash,omitempty"`    // commit of the stash dv made first
	// Upstream is the upstream a removed branch had, which git deletes along
	// with the branch; undoing the remove sets it again.
	Upstream Upstream `json:"upstream,omitzero"`
	// Parked marks a removed branch that was parked, which git unmarks along
	// with the branch; undoing the remove marks it parked again.
	Parked bool `json:"parked,omitempty"`
	// Discarded counts the changed and untracked paths the action threw
	// away, which no undo brings back.
	Discarded int `json:"discarded,omitempty"`
	// Failed marks an action that failed yet left the worktree's changes in
	// the stash it made, recorded so the log can reach the stash. The branch
	// is still there.
	Failed bool `json:"failed,omitempty"`
	// Undoes is the Time of the entry this one undid, for an action that
	// undid another.
	Undoes time.Time `json:"undoes,omitzero"`
}

// Upstream is a branch's upstream as its config names it: the remote, and
// the ref there that the branch merges (branch.<name>.remote and
// branch.<name>.merge). The JSON keys are the log's file format.
type Upstream struct {
	Remote string `json:"remote"`
	Merge  string `json:"merge"`
}

// ActionKind names what an action did. The log keeps it as written, so a kind
// added later reads back unchanged in an older dv.
type ActionKind string

const (
	ActionCheckout ActionKind = "checkout"
	ActionNew      ActionKind = "new"
	ActionPark     ActionKind = "park"
	ActionUnpark   ActionKind = "unpark"
	ActionDetach   ActionKind = "detach"
	ActionRemove   ActionKind = "remove"
	// ActionRestore is a removed branch created again at its commit, by
	// undoing its removal.
	ActionRestore ActionKind = "restore"
	// ActionApplyStash is a freeing's stash applied again by undoing it,
	// when that was all its undo had left to do.
	ActionApplyStash ActionKind = "apply-stash"
	// ActionAddWorktree and ActionRemoveWorktree are a worktree added to the
	// pool and a free one removed from it. They name no branch.
	ActionAddWorktree    ActionKind = "add-worktree"
	ActionRemoveWorktree ActionKind = "remove-worktree"
	// ActionSweep and ActionScale appear only in By: sweep records each branch
	// it detaches or removes, and scale each worktree it adds or removes.
	ActionSweep ActionKind = "sweep"
	ActionScale ActionKind = "scale"
)

// Entry is the action log entry for checking branch out as res says. Only a
// checkout that moved a worktree is worth recording.
func (res CheckoutResult) Entry(branch string) Action {
	return Action{Kind: ActionCheckout, Branch: branch, Commit: res.Commit, Worktree: res.Path}
}

// NewBranchEntry is the action log entry for creating branch in worktree.
func NewBranchEntry(branch, worktree string) Action {
	return Action{Kind: ActionNew, Branch: branch, Worktree: worktree}
}

// UnparkEntry is the action log entry for unparking branch at commit.
func UnparkEntry(branch, commit string) Action {
	return Action{Kind: ActionUnpark, Branch: branch, Commit: commit}
}

// AddedByScale and RemovedByScale are the action log entries for scaling
// the pool by adding or removing worktree.
func AddedByScale(worktree string) Action {
	return Action{Kind: ActionAddWorktree, By: ActionScale, Worktree: worktree}
}

func RemovedByScale(worktree string) Action {
	return Action{Kind: ActionRemoveWorktree, By: ActionScale, Worktree: worktree}
}

// RecordAction appends action to the context's action log as one JSON line,
// stamped now unless it carries its own Time. The line goes out in a single
// append, so two dv processes recording at once never interleave their
// lines. dv writes the log only locally.
func (r *Repo) RecordAction(action Action) error {
	if action.Time.IsZero() {
		action.Time = time.Now()
	}
	line, err := json.Marshal(action)
	if err != nil {
		return err
	}
	path := r.Context.ActionLogPath()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("record %s in %s: %w", action.Kind, path, err)
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		file.Close()
		return fmt.Errorf("record %s in %s: %w", action.Kind, path, err)
	}
	return file.Close()
}

// Actions returns the context's action log, newest first. A line that does
// not parse, such as one cut short when its writer died, is skipped.
func (r *Repo) Actions() ([]Action, error) {
	data, err := os.ReadFile(r.Context.ActionLogPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var actions []Action
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var action Action
		if len(line) > 0 && json.Unmarshal(line, &action) == nil {
			actions = append(actions, action)
		}
	}
	slices.Reverse(actions)
	return actions, nil
}
