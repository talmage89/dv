package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
}

var (
	detaching = freeing{kind: pool.ActionDetach, title: "detach", verb: "detaching"}
	parking   = freeing{kind: pool.ActionPark, title: "park", verb: "parking"}
	removing  = freeing{kind: pool.ActionRemove, title: "remove", verb: "removing"}
)

// free runs act on b, at once when nothing is at stake, otherwise once the
// person answers a prompt naming what is.
func (h *homeScreen) free(a *App, act freeing, b *pool.Branch) tea.Cmd {
	if b.Worktree != "" && b.Worktree == a.snap.Main.Path {
		a.notify(levelWarn, b.Name+" is checked out in the main worktree")
		return nil
	}
	prompt := &stakePrompt{act: act, branch: b.Name, base: a.repo.Base, stake: a.stakeOf(b)}
	var count tea.Cmd
	if act == removing {
		bound, bounded := a.repo.OnlyOnBranchAtMost(a.snap, b.Name)
		prompt.commits = commitsStake{counting: !bounded || bound > 0, count: bound, bounded: bounded}
		if prompt.commits.counting {
			count = countCommitsOnlyOn(a.ctx, a.repo, a.snap, b.Name, prompt)
		}
	}
	if !prompt.asks() {
		return a.runOp(freeAction(a, act, b, pool.RefuseChanges))
	}
	a.modal = &modal{
		title:   act.title,
		confirm: true,
		yesText: act.title,
		stake:   prompt,
		onYes:   func() tea.Cmd { return a.runOp(freeAction(a, act, b, prompt.yesChanges())) },
	}
	if prompt.offersStash() {
		a.modal.stashText = "stash and " + act.title
		a.modal.onStash = func() tea.Cmd { return a.runOp(freeAction(a, act, b, pool.StashChanges)) }
	}
	return count
}

// stakeOf is what freeing b puts at stake, as the screen last read it: its
// worktree's status and sessions. The count of commits only on b is left
// to the caller.
func (a *App) stakeOf(b *pool.Branch) pool.Stake {
	stake := pool.Stake{Worktree: b.Worktree}
	if b.Worktree != "" {
		stake.Status = a.statuses[b.Worktree]
		stake.Sessions = a.sessions[b.Worktree]
	}
	return stake
}

// stakePrompt is what a prompt to detach, park or remove a branch names.
type stakePrompt struct {
	act     freeing
	branch  string
	base    string // where freeing leaves the worktree, and a session in it
	stake   pool.Stake
	commits commitsStake // removing only
}

// commitsStake is what the prompt knows of the commits only on the branch,
// which removing it loses. While dv counts them in the background, count is
// an upper bound if bounded.
type commitsStake struct {
	counting bool
	count    int
	bounded  bool
	err      error // the count failed
}

// commitsCountedMsg brings the count of commits only on a branch to the
// prompt that asked for it.
type commitsCountedMsg struct {
	stake *stakePrompt
	count int
	err   error
}

// countCommitsOnlyOn counts, in the background, the commits on branch that
// no other branch of snap, remote-tracking branch or tag reaches.
func countCommitsOnlyOn(ctx context.Context, repo *pool.Repo, snap *pool.Snapshot, branch string, prompt *stakePrompt) tea.Cmd {
	return func() tea.Msg {
		stake, err := repo.Stake(ctx, snap, branch, nil, nil)
		return commitsCountedMsg{stake: prompt, count: stake.OnlyOnBranch, err: err}
	}
}

// counted takes the count of commits only on the branch.
func (p *stakePrompt) counted(count int, err error) {
	p.commits = commitsStake{count: count, err: err}
}

// asks reports whether anything is at stake, so going ahead needs asking.
func (p *stakePrompt) asks() bool {
	if p.act == removing {
		return !p.stake.FreeAtOnce() || p.commits.counting || p.commits.count > 0
	}
	return !p.stake.FreeAtOnce()
}

// changesAtStake reports whether the worktree has uncommitted changes, or
// may have: its status is unread, or could not be read.
func (p *stakePrompt) changesAtStake() bool {
	status := p.stake.Status
	return p.stake.Worktree != "" && (status.Dirty || !status.Known() || status.Err != "")
}

// offersStash reports whether the prompt offers to stash changes first.
func (p *stakePrompt) offersStash() bool { return p.changesAtStake() }

// yesChanges is what y does with uncommitted changes: it discards them only
// when the prompt said it would.
func (p *stakePrompt) yesChanges() pool.Changes {
	if p.changesAtStake() {
		return pool.DiscardChanges
	}
	return pool.RefuseChanges
}

// danger reports whether going ahead loses commits no other ref holds, or
// may.
func (p *stakePrompt) danger() bool {
	commits := p.commits
	return p.act == removing && (commits.count > 0 || commits.err != nil || (commits.counting && !commits.bounded))
}

// lines are the prompt's body: the branch, then each thing at stake.
func (p *stakePrompt) lines() []string {
	lines := []string{stBold.Render(p.branch)}
	add := func(line string) { lines = append(lines, "", line) }
	if p.act == removing {
		if line := p.commitsLine(); line != "" {
			add(line)
		}
	}
	if line := p.changesLine(); line != "" {
		add(line)
	}
	if line := p.sessionsLine(); line != "" {
		add(line)
	}
	return lines
}

func (p *stakePrompt) commitsLine() string {
	commits := p.commits
	switch {
	case commits.err != nil:
		return stErr.Render("dv could not count the commits only in this branch (" + firstLine(commits.err.Error()) + "); removing it loses any there are.")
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
	stash := " Press " + keys.Key(keymap.ModalStash) + " to stash them first."
	switch {
	case !status.Known():
		return "dv has not read " + worktree + "'s status yet, so any uncommitted changes there are discarded." + stash
	case status.Err != "":
		return stWarn.Render("dv could not read "+worktree+"'s status ("+firstLine(status.Err)+").") + " Any uncommitted changes there are discarded." + stash
	case status.Dirty:
		return plural(status.Files, "uncommitted change is", "uncommitted changes are") + " discarded." + stash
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
	moving := strings.ToUpper(p.act.verb[:1]) + p.act.verb[1:]
	if p.act == removing {
		if len(sessions) == 1 {
			return "A " + runtimeName(foremost) + " session in " + worktree + " moves to " + p.base + "."
		}
		return fmt.Sprintf("%d sessions in %s move to %s.", len(sessions), worktree, p.base)
	}
	doing := string(foremost.Activity)
	if foremost.Activity == pool.ActivityWaiting {
		doing = "waiting for you"
	}
	if len(sessions) == 1 {
		return "A " + runtimeName(foremost) + " session is " + doing + " in " + worktree + ". " + moving + " moves it to " + p.base + "."
	}
	return fmt.Sprintf("%d sessions run in %s, one %s. %s moves them to %s.", len(sessions), worktree, doing, moving, p.base)
}

// runtimeName is the name of a session's runtime as a sentence shows it.
func runtimeName(session pool.Session) string {
	first, size := utf8.DecodeRuneInString(session.Runtime)
	if first == utf8.RuneError {
		return "agent"
	}
	return string(unicode.ToUpper(first)) + session.Runtime[size:]
}

// freeAction is act on b, doing changes with uncommitted changes, as an
// action for the runner: the screen shows its result at once, and its work
// records what it did in the action log.
func freeAction(a *App, act freeing, b *pool.Branch, changes pool.Changes) action {
	name, worktree, repo := b.Name, b.Worktree, a.repo
	freeStep := step{
		row:  name,
		verb: act.verb,
		work: func(ctx context.Context) opResult {
			var res opResult
			if worktree != "" {
				res.touched = []string{worktree}
			}
			freed, err := freeBranch(ctx, repo, act, name, changes)
			if err != nil {
				res.err = friendly(err)
				return res
			}
			res.toast = freedMessage(act, name, freed)
			res.warning = joinWarnings(gitWarning(freed.Warning), record(repo, pool.Action{
				Kind:      act.kind,
				Branch:    name,
				Commit:    freed.Commit,
				Worktree:  freed.Worktree,
				Stash:     freed.Stash,
				Discarded: freed.Discarded,
			}))
			return res
		},
	}
	switch act {
	case detaching:
		freeStep.edits = []pool.Edit{pool.Detached(name)}
	case parking:
		freeStep.edits = []pool.Edit{pool.Parked(name)}
	case removing:
		freeStep.edits = []pool.Edit{pool.Removed(name)}
	}
	if worktree != "" && changes != pool.RefuseChanges {
		freeStep.statuses = map[string]pool.Status{worktree: {CheckedAt: time.Now()}}
	}
	return action{label: act.verb + " " + name, steps: []step{freeStep}}
}

// freeBranch does act's git work.
func freeBranch(ctx context.Context, repo *pool.Repo, act freeing, branch string, changes pool.Changes) (pool.Freed, error) {
	switch act {
	case parking:
		return repo.Park(ctx, branch, changes)
	case removing:
		return repo.Remove(ctx, branch, changes)
	}
	return repo.Detach(ctx, branch, changes)
}

// freedMessage says what act did to branch, and where any changes went.
func freedMessage(act freeing, branch string, freed pool.Freed) string {
	var text string
	switch act {
	case detaching:
		text = "Detached " + branch
	case parking:
		text = "Parked " + branch
	case removing:
		text = "Removed " + branch
	}
	if freed.Worktree != "" && act != removing {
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

// record appends action to the action log, stamped now, and returns what to
// warn when it could not.
func record(repo *pool.Repo, action pool.Action) string {
	action.Time = time.Now()
	if err := repo.RecordAction(action); err != nil {
		return "dv could not record it in the action log: " + err.Error()
	}
	return ""
}

// unpark takes b's park mark off at once.
func unpark(a *App, b *pool.Branch) tea.Cmd {
	name, repo := b.Name, a.repo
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
				warning: record(repo, pool.Action{Kind: pool.ActionUnpark, Branch: name, Commit: b.Commit}),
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
