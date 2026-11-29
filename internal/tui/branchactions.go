package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// The home screen's actions on a branch: checkout, park and unpark, detach
// and remove. Each lands at once through the action runner and writes one
// action log entry. Detach, park and remove go ahead at once when nothing is
// at stake, and otherwise ask, naming what is. Whether to ask is decided from
// what the screen already knows, never by waiting on git.

// freeing is an action that frees a branch's worktree: detach, park or
// remove.
type freeing struct {
	kind  pool.ActionKind
	title string // names the action in its prompt: "detach"
	verb  string // marks the row while git works: "detaching"
	done  string // starts the message once it is done: "Detached"
	// edit shows the pool as the action leaves it.
	edit func(branch string) pool.Edit
	// free does the git work.
	free func(repo *pool.Repo, ctx context.Context, branch string, changes pool.Changes) (pool.Freed, error)
}

var (
	detaching = freeing{kind: pool.ActionDetach, title: "detach", verb: "detaching", done: "Detached",
		edit: pool.Detached, free: (*pool.Repo).Detach}
	parking = freeing{kind: pool.ActionPark, title: "park", verb: "parking", done: "Parked",
		edit: pool.Parked, free: (*pool.Repo).Park}
	removing = freeing{kind: pool.ActionRemove, title: "remove", verb: "removing", done: "Removed",
		edit: pool.Removed, free: (*pool.Repo).Remove}
)

// free runs act on branch, at once when nothing is at stake, otherwise once
// the person answers a prompt naming what is. A remove prompt counts the
// commits only on the branch at its current tip, whatever it opened for.
func free(a *App, act freeing, branch *pool.Branch) tea.Cmd {
	inMain := branch.Worktree != "" && branch.Worktree == a.snap.Main.Path
	if inMain {
		a.notify(levelWarn, branch.Name+" is checked out in the main worktree; check out another branch there first")
		return nil
	}
	prompt := &stakePrompt{act: act, branch: branch.Name, base: a.repo.Base, stake: stakeOf(a, branch)}
	removing := act.kind == pool.ActionRemove
	commitsMayBeLost := false
	if removing {
		bound, bounded := a.repo.OnlyOnBranchAtMost(a.snap, branch.Name)
		commitsMayBeLost = !bounded || bound > 0
		prompt.commits = &commitsStake{counting: true, bounded: bounded, count: bound}
	}
	if prompt.stake.FreeAtOnce() && !commitsMayBeLost {
		return a.runOp(freeAction(a, act.withoutAsking(), branch, pool.RefuseChanges))
	}
	asked := &modal{
		title:   act.title,
		body:    prompt,
		yesText: act.title,
		onYes:   func() tea.Cmd { return a.runOp(freeAction(a, prompt.asSaid(), branch, prompt.yesChanges())) },
	}
	if prompt.stake.ChangesAtStake() {
		asked.stashText = "stash and " + act.title
		asked.onStash = func() tea.Cmd { return a.runOp(freeAction(a, prompt.asSaid(), branch, pool.StashChanges)) }
	}
	a.prompt(asked)
	if removing {
		return countCommitsOnlyOn(a.ctx, a.repo, a.snap, branch.Name, prompt)
	}
	return nil
}

// withoutAsking is act as it goes ahead without a prompt. Remove decided not
// to ask from a snapshot, which may have been read before the branch gained
// a commit only it holds, so it may lose none.
func (act freeing) withoutAsking() freeing {
	if act.kind == pool.ActionRemove {
		return act.losingAtMost(0)
	}
	return act
}

// losingAtMost is remove as it goes ahead having said it loses at most
// count commits only on the branch: it counts them again as git removes the
// branch, and touches nothing when there are more.
func (act freeing) losingAtMost(count int) freeing {
	act.free = func(repo *pool.Repo, ctx context.Context, branch string, changes pool.Changes) (pool.Freed, error) {
		return repo.RemoveLosingAtMost(ctx, branch, changes, count)
	}
	return act
}

// stakeOf is what freeing branch puts at stake, as the screen last read it:
// its worktree's status and sessions. The count of commits only on branch is
// left to the caller.
func stakeOf(a *App, branch *pool.Branch) pool.Stake {
	stake := pool.Stake{Worktree: branch.Worktree}
	if branch.Worktree != "" {
		stake.Status = a.statuses[branch.Worktree]
		stake.Sessions = a.sessions[branch.Worktree]
	}
	return stake
}

// stakePrompt is what a prompt to detach, park or remove a branch names. It
// is the prompt's body, and changes once the commits are counted.
type stakePrompt struct {
	act    freeing
	branch string
	base   string // where freeing leaves the worktree, and a session in it
	stake  pool.Stake
	// commits is what removing would lose; nil for detach and park, which
	// keep the branch.
	commits *commitsStake
}

// commitsStake is what a prompt knows of the commits only on the branch.
// While dv counts them in the background, count is an upper bound if
// bounded.
type commitsStake struct {
	counting bool
	bounded  bool
	count    int
	err      error // the count failed
}

// commitsCountedMsg brings the count of commits only on a branch to the
// prompt that asked for it.
type commitsCountedMsg struct {
	prompt *stakePrompt
	count  int
	err    error
}

// countCommitsOnlyOn counts, in the background, the commits on branch that
// no other branch of snap, remote-tracking branch or tag reaches.
func countCommitsOnlyOn(ctx context.Context, repo *pool.Repo, snap *pool.Snapshot, branch string, prompt *stakePrompt) tea.Cmd {
	return func() tea.Msg {
		stake, err := repo.Stake(ctx, snap, branch, nil, nil)
		return commitsCountedMsg{prompt: prompt, count: stake.OnlyOnBranch, err: err}
	}
}

// counted takes the count of commits only on the branch.
func (p *stakePrompt) counted(count int, err error) {
	p.commits = &commitsStake{count: count, err: err}
}

// asSaid is the prompt's action as its answers run it: a remove loses no
// more commits only on the branch than the prompt has said it would.
func (p *stakePrompt) asSaid() freeing {
	if p.commits == nil {
		return p.act
	}
	atMost, bounded := p.commits.said()
	if !bounded {
		return p.act
	}
	return p.act.losingAtMost(atMost)
}

// said is how many commits only on the branch the prompt says removing it
// loses: at most atMost, or any number there are when bounded is false, as
// while it counts without a bound, or once counting failed.
func (commits *commitsStake) said() (atMost int, bounded bool) {
	unbounded := commits.err != nil || (commits.counting && !commits.bounded)
	return commits.count, !unbounded
}

// yesChanges is what y does with uncommitted changes: it discards them only
// when the prompt said it would.
func (p *stakePrompt) yesChanges() pool.Changes {
	if p.stake.ChangesAtStake() {
		return pool.DiscardChanges
	}
	return pool.RefuseChanges
}

// danger reports whether going ahead discards uncommitted changes, which no
// undo brings back. Commits only on a removed branch are not counted: the
// action log keeps the commit, and undoing the remove restores them.
func (p *stakePrompt) danger() bool {
	return p.yesChanges() == pool.DiscardChanges
}

// lines are the prompt's body: the branch, then each thing at stake.
func (p *stakePrompt) lines() []string {
	lines := []string{stBold.Render(p.branch)}
	for _, line := range []string{p.commitsLine(), p.changesLine(), p.sessionsLine()} {
		if line != "" {
			lines = append(lines, "", line)
		}
	}
	return lines
}

func (p *stakePrompt) commitsLine() string {
	commits := p.commits
	switch {
	case commits == nil:
		return ""
	case commits.err != nil:
		return stErr.Render("dv could not count the commits only in this branch (" + firstLine(commits.err.Error()) + "); removing it loses any there are.")
	case commits.counting && commits.bounded && commits.count == 0:
		return stMuted.Render("Counting the commits only in this branch…")
	case commits.counting && commits.bounded:
		return stWarn.Render("Up to "+plural(commits.count, "commit", "commits")+" may exist only in this branch and would be lost.") +
			stMuted.Render(" Counting…")
	case commits.counting:
		return stErr.Render("Commits that exist only in this branch would be lost.") + stMuted.Render(" Counting…")
	case commits.count > 0:
		return stErr.Render(plural(commits.count, "commit exists", "commits exist") + " only in this branch and will be lost.")
	}
	return stMuted.Render("Every commit is on another branch or on origin too.")
}

func (p *stakePrompt) changesLine() string {
	if p.stake.Worktree == "" {
		return ""
	}
	status, worktree := p.stake.Status, filepath.Base(p.stake.Worktree)
	stash := func(them string) string {
		return " Press " + keys.Key(keymap.ModalStash) + " to stash " + them + " first."
	}
	switch {
	case !status.Known():
		return "dv has not read " + worktree + "'s status yet, so any uncommitted changes there are discarded." + stash("them")
	case status.Err != "":
		return stWarn.Render("dv could not read "+worktree+"'s status ("+firstLine(status.Err)+").") + " Any uncommitted changes there are discarded." + stash("them")
	case status.Dirty && status.Files == 1:
		return "1 uncommitted change is discarded." + stash("it")
	case status.Dirty:
		return fmt.Sprintf("%d uncommitted changes are discarded.", status.Files) + stash("them")
	}
	return ""
}

// sessionsLine names the sessions running in the worktree, which freeing it
// leaves on the base ref.
func (p *stakePrompt) sessionsLine() string {
	sessions := p.stake.Sessions
	if len(sessions) == 0 {
		return ""
	}
	worktree := filepath.Base(p.stake.Worktree)
	foremost, _ := sessionSummary(sessions)
	if p.act.kind == pool.ActionRemove {
		if len(sessions) == 1 {
			return "A " + runtimeName(foremost) + " session in " + worktree + " moves to " + p.base + "."
		}
		return fmt.Sprintf("%d sessions in %s move to %s.", len(sessions), worktree, p.base)
	}
	moving := strings.ToUpper(p.act.verb[:1]) + p.act.verb[1:]
	doing := string(foremost.Activity)
	if foremost.Activity == pool.ActivityWaiting {
		doing = "waiting for you"
	}
	if len(sessions) == 1 {
		return "A " + runtimeName(foremost) + " session is " + doing + " in " + worktree + ". " + moving + " moves it to " + p.base + "."
	}
	return fmt.Sprintf("%d sessions run in %s, one %s. %s moves them to %s.", len(sessions), worktree, doing, moving, p.base)
}

// freeAction is act on branch, doing changes with uncommitted changes, as an
// action for the runner: the screen shows its result at once, and its work
// records what it did in the action log.
func freeAction(a *App, act freeing, branch *pool.Branch, changes pool.Changes) action {
	name, worktree, repo := branch.Name, branch.Worktree, a.repo
	freeStep := step{
		row:   name,
		verb:  act.verb,
		edits: []pool.Edit{act.edit(name)},
		work: func(ctx context.Context) opResult {
			var res opResult
			if worktree != "" {
				res.touched = []string{worktree}
			}
			freed, err := act.free(repo, ctx, name, changes)
			if err != nil {
				res.err = failedFreeing(repo, err, freed, freed.Entry(act.kind, name))
				return res
			}
			res.toast = freedMessage(act, name, freed)
			res.warning = joinWarnings(gitWarning(freed.Warning), record(repo, freed.Entry(act.kind, name)))
			return res
		},
	}
	if worktree != "" && changes != pool.RefuseChanges {
		freeStep.statuses = map[string]pool.Status{worktree: {CheckedAt: time.Now()}}
	}
	return action{label: act.verb + " " + name, steps: []step{freeStep}}
}

// freedMessage says what act did to branch, and where any changes went.
func freedMessage(act freeing, branch string, freed pool.Freed) string {
	text := act.done + " " + branch
	keptBranch := act.kind != pool.ActionRemove
	if freed.Worktree != "" && keptBranch {
		text += "; " + filepath.Base(freed.Worktree) + " is free"
	}
	return text + changesNote(freed)
}

// changesNote says where a freed worktree's uncommitted changes went.
func changesNote(freed pool.Freed) string {
	switch {
	case freed.Stash != "":
		return "; stashed its changes as " + pool.ShortCommit(freed.Stash)
	case freed.Discarded > 0:
		return "; discarded " + plural(freed.Discarded, "change", "changes")
	}
	return ""
}

// gitWarning is what to say about a warning from git in work that still
// succeeded.
func gitWarning(warning string) string {
	if warning == "" {
		return ""
	}
	return "git warned: " + firstLine(warning)
}

// joinWarnings joins the warnings that are not empty.
func joinWarnings(warnings ...string) string {
	var said []string
	for _, warning := range warnings {
		if warning != "" {
			said = append(said, warning)
		}
	}
	return strings.Join(said, "; ")
}

// record appends entry to the action log, stamped now, and returns what to
// warn when it could not.
func record(repo *pool.Repo, entry pool.Action) string {
	entry.Time = time.Now()
	if err := repo.RecordAction(entry); err != nil {
		return "dv could not record it in the action log: " + err.Error()
	}
	return ""
}

// failedFreeing is the failure err of work freeing a branch. Work that
// failed yet left the worktree's changes in a stash is recorded in the
// action log as entry, marked failed, so the log names the stash and its
// undo can apply it.
func failedFreeing(repo *pool.Repo, err error, freed pool.Freed, entry pool.Action) error {
	failure := friendly(err)
	if freed.Stash == "" {
		return failure
	}
	entry.Failed = true
	if warning := record(repo, entry); warning != "" {
		return fmt.Errorf("%w; %s", failure, warning)
	}
	return failure
}

// unpark takes branch's park mark off at once.
func unpark(a *App, branch *pool.Branch) tea.Cmd {
	name, commit, repo := branch.Name, branch.Commit, a.repo
	unparkStep := step{
		row:   name,
		verb:  "unparking",
		edits: []pool.Edit{pool.Unparked(name)},
		work: func(ctx context.Context) opResult {
			if err := repo.Unpark(ctx, name); err != nil {
				return opResult{err: err}
			}
			return opResult{
				toast:   "Unparked " + name + " (search to find it)",
				warning: record(repo, pool.Action{Kind: pool.ActionUnpark, Branch: name, Commit: commit}),
			}
		},
	}
	return a.runOp(action{label: "unparking " + name, steps: []step{unparkStep}})
}

// checkoutWork checks branch out into a free worktree, or finds the one
// holding it, recording a checkout that moved a worktree; toast says what
// happened.
func checkoutWork(repo *pool.Repo, branch, toast string) func(ctx context.Context) opResult {
	return func(ctx context.Context) opResult {
		res, err := repo.Checkout(ctx, branch)
		if err != nil {
			return opResult{err: friendly(err)}
		}
		done := opResult{cd: res.Path, touched: []string{res.Path}, toast: toast}
		if res.Moved {
			done.warning = record(repo, pool.Action{Kind: pool.ActionCheckout, Branch: branch, Commit: res.Commit, Worktree: res.Path})
		}
		return done
	}
}

// friendly rewrites pool errors into what to do about them.
func friendly(err error) error {
	switch {
	case errors.Is(err, pool.ErrNoFreeSlot):
		return fmt.Errorf("no free worktree — %s adds more in config, or %s sweeps merged and others' branches", keys.Key(keymap.HomeConfig), keys.Key(keymap.HomeSweep))
	case errors.Is(err, pool.ErrDirty):
		return fmt.Errorf("%w — commit, stash, or discard first", err)
	}
	var onlyOnBranch *pool.CommitsOnlyOnBranchError
	if errors.As(err, &onlyOnBranch) {
		return fmt.Errorf("did not remove %s: %s only on it now — press %s to be asked",
			onlyOnBranch.Branch, plural(onlyOnBranch.Count, "commit exists", "commits exist"), keys.Key(keymap.HomeRemove))
	}
	return err
}
