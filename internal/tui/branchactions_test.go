package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// lastAction is the newest entry of the action log.
func lastAction(t *testing.T, a *App) pool.Action {
	t.Helper()
	actions, err := a.repo.Actions()
	if err != nil || len(actions) == 0 {
		t.Fatalf("action log = %v, %v; want an entry", actions, err)
	}
	return actions[0]
}

// promptText is the open prompt's body as plain text on one line.
func promptText(t *testing.T, a *App) string {
	t.Helper()
	if a.modal == nil {
		t.Fatalf("no prompt is open; toast %+v", a.toast)
	}
	return stripANSI(strings.Join(a.modal.content(200, true), " "))
}

// dirtyBranch checks me/work out in dev-1 with one uncommitted change of
// each kind.
func dirtyBranch(r *testrepo.Repo) {
	r.Checkout(1, "me/work")
	r.Write(r.Slot(1), "README.md", "edited\n")
	r.Write(r.Slot(1), "untracked.txt", "untracked\n")
}

func TestDetachGoesAheadAtOnceWhenNothingIsAtStake(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	commit := r.Git(r.Main, "rev-parse", "me/work")
	a := newTestApp(t)

	cmd := press(a, keys.Key(keymap.HomeDetach))
	if a.modal != nil {
		t.Fatal("detaching a clean worktree with no session asked")
	}
	if a.snap.Branches["me/work"].Worktree != "" {
		t.Fatal("the detach did not land at once")
	}
	finishAction(t, a, cmd)
	if a.toast == nil || a.toast.text != "Detached me/work; dev-1 is free" {
		t.Fatalf("toast = %+v", a.toast)
	}
	entry := lastAction(t, a)
	if entry.Kind != pool.ActionDetach || entry.Branch != "me/work" || entry.Commit != commit || entry.Worktree != r.Slot(1) || entry.Stash != "" {
		t.Fatalf("entry = %+v", entry)
	}
}

// The prompt names every change at stake and offers to stash them; s keeps
// them all in a stash whose commit the action log records.
func TestDetachAsksAboutChangesAndStashingKeepsThem(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeDetach))
	if prompt := promptText(t, a); !strings.Contains(prompt, "2 uncommitted changes are discarded. Press s to stash them first.") {
		t.Fatalf("prompt = %q", prompt)
	}
	if hints := stripANSI(renderHints(a.hints(), 100)); !strings.Contains(hints, "y detach   s stash and detach   n cancel") {
		t.Fatalf("hints = %q", hints)
	}
	if len(a.actions) != 0 {
		t.Fatal("the detach started before the answer")
	}

	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	entry := lastAction(t, a)
	if entry.Stash == "" || entry.Discarded != 0 {
		t.Fatalf("entry = %+v, want the stash recorded and nothing discarded", entry)
	}
	stashed := r.Git(r.Main, "show", "--name-only", "--format=", entry.Stash+"^3")
	if stashed != "untracked.txt" || !strings.Contains(a.toast.text, "stashed its changes as "+pool.ShortCommit(entry.Stash)) {
		t.Fatalf("stash holds %q, toast %+v", stashed, a.toast)
	}
	if status := r.Git(r.Slot(1), "status", "--porcelain"); status != "" {
		t.Fatalf("dev-1 is not clean: %s", status)
	}
}

// The prompt's copy agrees in number with the changes it names.
func TestThePromptSaysItForOneChange(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Write(r.Slot(1), "untracked.txt", "untracked\n")
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeDetach))
	if prompt := promptText(t, a); !strings.Contains(prompt, "1 uncommitted change is discarded. Press s to stash it first.") {
		t.Fatalf("prompt = %q", prompt)
	}
	press(a, "n")
	r.Write(r.Slot(1), "late.txt", "late\n")
	_, err := a.repo.Detach(a.ctx, "me/work", pool.RefuseChanges)
	if err == nil || !strings.HasSuffix(err.Error(), "worktree has uncommitted changes (2 files)") {
		t.Fatalf("err = %v", err)
	}
	if err := os.Remove(filepath.Join(r.Slot(1), "late.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.repo.Detach(a.ctx, "me/work", pool.RefuseChanges); err == nil || !strings.HasSuffix(err.Error(), "(1 file)") {
		t.Fatalf("err = %v, want one file", err)
	}
}

func TestDetachDiscardsOnlyWhenTheAnswerIsYes(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeDetach))
	if !a.modal.body.danger() || !strings.Contains(renderHints(a.hints(), 100), stErr.Render("detach")) {
		t.Fatal("discarding uncommitted changes, which no undo brings back, is not marked in red")
	}
	press(a, "n")
	if a.modal != nil || len(a.actions) != 0 {
		t.Fatal("n did not cancel")
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
		t.Fatal("cancelling lost a change")
	}

	press(a, keys.Key(keymap.HomeDetach))
	finishAction(t, a, press(a, "y"))
	if entry := lastAction(t, a); entry.Discarded != 2 || entry.Stash != "" {
		t.Fatalf("entry = %+v, want 2 discarded", entry)
	}
	if status := r.Git(r.Slot(1), "status", "--porcelain"); status != "" {
		t.Fatalf("dev-1 is not clean: %s", status)
	}
}

// Enter is bound to yes, and is the key most often pressed out of habit, as
// after typing a search without first pressing /. A prompt whose yes
// discards changes goes ahead only on the y its hint names; one whose yes
// loses nothing that cannot be undone still takes enter.
func TestEnterNeverConfirmsADiscard(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)

	press(a, "esc", "d") // in the list, d runs D
	press(a, "enter")
	if a.modal == nil || len(a.actions) != 0 {
		t.Fatalf("enter answered a prompt that discards changes; toast %+v", a.toast)
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
		t.Fatal("enter discarded a change")
	}
	saysWhichKey := "Press y to detach, or n to cancel"
	if a.toast == nil || a.toast.text != saysWhichKey {
		t.Fatalf("toast after enter = %+v, want %q", a.toast, saysWhichKey)
	}
	a.toast = nil
	press(a, "Y")
	if a.modal == nil || len(a.actions) != 0 {
		t.Fatal("a key the hint does not name answered a prompt that discards changes")
	}
	if a.toast == nil || a.toast.text != saysWhichKey {
		t.Fatalf("toast after Y = %+v, want %q", a.toast, saysWhichKey)
	}
	press(a, "n")

	r.Git(r.Slot(1), "stash", "-u")
	a.statuses[r.Slot(1)] = pool.StatusOf(a.ctx, r.Slot(1))
	r.ClaudeAgents(`[{"cwd": "` + r.Slot(1) + `", "kind": "interactive", "name": "chat", "status": "waiting"}]`)
	a.Update(a.loadSessions()())
	press(a, "d")
	if prompt := promptText(t, a); strings.Contains(prompt, "discarded") {
		t.Fatalf("the prompt for a session alone names changes: %q", prompt)
	}
	finishAction(t, a, press(a, "enter"))
	if entry := lastAction(t, a); entry.Kind != pool.ActionDetach || entry.Discarded != 0 {
		t.Fatalf("entry = %+v, want the detach that enter confirmed", entry)
	}
}

// A prompt asked only for a session said nothing about changes, so its yes
// must not discard any: changes that appear after the screen read the
// worktree as clean make the detach fail, and they stay.
func TestAYesThatNamedNoChangesDiscardsNone(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.ClaudeAgents(`[{"cwd": "` + r.Slot(1) + `", "kind": "interactive", "name": "chat", "status": "waiting"}]`)
	a := newTestApp(t)
	a.Update(a.loadSessions()())

	press(a, keys.Key(keymap.HomeDetach))
	prompt := promptText(t, a)
	if !strings.Contains(prompt, "A Claude session is waiting for you in dev-1. Detaching moves it to origin/main.") ||
		strings.Contains(prompt, "discarded") {
		t.Fatalf("prompt = %q", prompt)
	}
	if a.modal.onStash != nil {
		t.Fatal("a prompt naming no changes offered to stash them")
	}
	r.Write(r.Slot(1), "late.txt", "written while the prompt was open\n")
	finishAction(t, a, press(a, "y"))
	if a.toast == nil || a.toast.level != levelError {
		t.Fatalf("toast = %+v, want the detach refused", a.toast)
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "late.txt")); err != nil {
		t.Fatal("a change the prompt never named was discarded")
	}
}

// Until dv has read a worktree's status, the prompt cannot say it is clean:
// it says any changes are discarded, and offers to stash them.
func TestAnUnreadStatusIsNeverTakenForClean(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	a := newTestApp(t)
	delete(a.statuses, r.Slot(1))

	press(a, keys.Key(keymap.HomePark))
	if prompt := promptText(t, a); !strings.Contains(prompt, "dv has not read dev-1's status yet, so any uncommitted changes there are discarded.") {
		t.Fatalf("prompt = %q", prompt)
	}
	if a.modal.onStash == nil {
		t.Fatal("no stash offered")
	}
}

// Removing decides from the snapshot alone: a branch whose commits may be
// only its own asks at once, before git counts them, and never says fewer
// than there may be; the count then fills the prompt in.
func TestRemoveAsksBeforeCountingAndFillsTheCountIn(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Write(r.Slot(1), "work.txt", "work\n")
	r.Git(r.Slot(1), "add", "work.txt")
	r.Git(r.Slot(1), "commit", "-qm", "unpushed work")
	commit := r.Git(r.Main, "rev-parse", "me/work")
	a := newTestApp(t)

	count := press(a, keys.Key(keymap.HomeRemove))
	if prompt := promptText(t, a); !strings.Contains(prompt, "Up to 1 commit may exist only in this branch and would be lost. Counting…") {
		t.Fatalf("prompt before the count = %q", prompt)
	}
	a.Update(mustFind[commitsCountedMsg](t, count))
	if prompt := promptText(t, a); !strings.Contains(prompt, "1 commit exists only in this branch and will be lost.") {
		t.Fatalf("prompt after the count = %q", prompt)
	}
	if a.modal.body.danger() {
		t.Fatal("a commit the action log restores is marked as something no undo brings back")
	}
	finishAction(t, a, press(a, "y"))
	entry := lastAction(t, a)
	if entry.Kind != pool.ActionRemove || entry.Commit != commit {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestRemoveGoesAheadAtOnceWhenEveryCommitIsElsewhere(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	a := newTestApp(t)

	cmd := press(a, keys.Key(keymap.HomeRemove))
	if a.modal != nil {
		t.Fatalf("removing a branch at the base asked: %q", promptText(t, a))
	}
	if verb, _ := a.rowVerb("me/a"); verb != "removing" || a.workingLabel() != "removing me/a" {
		t.Fatalf("row verb %q, activity %q; want removing", verb, a.workingLabel())
	}
	finishAction(t, a, cmd)
	if a.toast == nil || a.toast.text != "Removed me/a" {
		t.Fatalf("toast = %+v, want Removed me/a", a.toast)
	}
	if entry := lastAction(t, a); entry.Kind != pool.ActionRemove || entry.Worktree != r.Slot(1) || entry.Commit == "" {
		t.Fatalf("entry = %+v", entry)
	}
}

// Removing decides from the snapshot, which may be seconds old. A commit
// made on the branch since, which only the branch holds, must not be lost
// without asking: the remove touches nothing and says why, and once the
// snapshot shows the commit, R asks.
func TestRemoveAtOnceNeverLosesACommitTheSnapshotMissed(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Git(r.Slot(1), "push", "-q", "-u", "origin", "me/work")
	a := newTestApp(t)
	a.replaceSnapshot(mustSnapshot(t, a))

	r.Write(r.Slot(1), "new.txt", "new\n")
	r.Git(r.Slot(1), "add", "-A")
	r.Git(r.Slot(1), "commit", "-qm", "only here")
	commit := r.Git(r.Main, "rev-parse", "me/work")
	cmd := press(a, keys.Key(keymap.HomeRemove))
	if a.modal != nil {
		t.Fatal("the snapshot shows nothing at stake, yet remove asked")
	}
	finishAction(t, a, cmd)
	want := "did not remove me/work: 1 commit exists only on it now — press R to be asked"
	if a.toast == nil || a.toast.level != levelError || a.toast.text != want {
		t.Fatalf("toast = %+v, want %q", a.toast, want)
	}
	if got := r.Git(r.Main, "rev-parse", "me/work"); got != commit {
		t.Fatalf("me/work is at %s, want %s", got, commit)
	}
	if actions, _ := a.repo.Actions(); len(actions) != 0 {
		t.Fatalf("action log = %+v, want nothing recorded", actions)
	}

	a.replaceSnapshot(mustSnapshot(t, a))
	press(a, keys.Key(keymap.HomeRemove))
	if a.modal == nil {
		t.Fatal("with the commit in the snapshot, remove did not ask")
	}
}

// A remove prompt that opens for uncommitted changes counts the commits
// only on the branch at its tip, as one that opens for commits does: the
// snapshot that said none are at stake may be older than a commit only the
// branch holds. Until the count arrives the prompt says it is counting, and
// an answer then removes no commit the prompt did not name.
func TestARemovePromptForChangesCountsTheCommitsAtTheTip(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Git(r.Slot(1), "push", "-q", "-u", "origin", "me/work")
	a := newTestApp(t)
	a.replaceSnapshot(mustSnapshot(t, a))

	r.Write(r.Slot(1), "new.txt", "new\n")
	r.Git(r.Slot(1), "add", "-A")
	r.Git(r.Slot(1), "commit", "-qm", "only here")
	commit := r.Git(r.Main, "rev-parse", "me/work")
	r.Write(r.Slot(1), "untracked.txt", "untracked\n")
	a.statuses[r.Slot(1)] = pool.StatusOf(a.ctx, r.Slot(1))

	press(a, keys.Key(keymap.HomeRemove))
	if prompt := promptText(t, a); !strings.Contains(prompt, "Counting the commits only in this branch…") || strings.Contains(prompt, "Every commit") {
		t.Fatalf("prompt before the count = %q", prompt)
	}
	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	want := "did not remove me/work: 1 commit exists only on it now — press R to be asked"
	if a.toast == nil || a.toast.text != want {
		t.Fatalf("toast = %+v, want %q", a.toast, want)
	}
	if got := r.Git(r.Main, "rev-parse", "me/work"); got != commit {
		t.Fatalf("me/work is at %s, want %s", got, commit)
	}
	if stashes := r.Git(r.Main, "stash", "list"); stashes != "" {
		t.Fatalf("a refused remove stashed the changes: %s", stashes)
	}

	count := press(a, keys.Key(keymap.HomeRemove))
	a.Update(mustFind[commitsCountedMsg](t, count))
	if prompt := promptText(t, a); !strings.Contains(prompt, "1 commit exists only in this branch and will be lost.") {
		t.Fatalf("prompt after the count = %q", prompt)
	}
	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	if entry := lastAction(t, a); entry.Kind != pool.ActionRemove || entry.Commit != commit || entry.Stash == "" {
		t.Fatalf("entry = %+v, want the remove of %s the prompt named", entry, pool.ShortCommit(commit))
	}
}

// A detach takes its row off the list at once, and the row below takes the
// selection. A second D, pressed out of habit or as a repeat, must not
// detach that neighbor, which the person never chose; once the cursor
// moves, the row under it is chosen.
func TestARepeatedKeyNeverActsOnTheRowThatTookItsPlace(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	r.Checkout(2, "me/b")
	a := newTestApp(t)
	press(a, "esc")
	first, _ := homeOf(a).selected(a)
	neighbor := map[string]string{"me/a": "me/b", "me/b": "me/a"}[first.name]

	detaching := press(a, "d")
	press(a, "d")
	if verb, busy := a.rowVerb(neighbor); busy {
		t.Fatalf("the second d is %s %s, the row that took %s's place", verb, neighbor, first.name)
	}
	if a.toast == nil || !strings.Contains(a.toast.text, first.name+" is no longer listed") {
		t.Fatalf("toast = %+v, want the second d refused", a.toast)
	}
	if hints := stripANSI(renderHints(a.hints(), 100)); strings.Contains(hints, "detach") {
		t.Fatalf("hints offer to detach the displaced row: %q", hints)
	}
	frame := resize(t, a, 132, 36)
	if strings.Contains(frame, "›") || strings.Contains(frame, "commits ·") || !strings.Contains(frame, first.name+" is no longer listed. Move to choose a branch.") {
		t.Fatalf("until the cursor moves, no row should be drawn as selected, nor previewed:\n%s", frame)
	}
	if _, wanted := homeOf(a).wantedPreview(a); wanted {
		t.Fatal("the displaced row's preview is read as if it were selected")
	}
	finishAction(t, a, detaching)
	press(a, "k", "j")
	if selected, _ := homeOf(a).selected(a); selected.name != neighbor {
		t.Fatalf("selected %s, want %s", selected.name, neighbor)
	}
	if frame := assertFrame(t, a); !strings.Contains(frame, "›") {
		t.Fatalf("once the cursor moved, its row should be drawn as selected:\n%s", frame)
	}
	if press(a, "d") == nil {
		t.Fatalf("d on a row the cursor moved to did nothing; toast %+v", a.toast)
	}
}

// When the action that took the selected row away fails, the row comes back
// and the selection with it.
func TestTheSelectionReturnsToARowWhoseActionFailed(t *testing.T) {
	r := testrepo.New(t, 2)
	r.Checkout(1, "me/a")
	r.Checkout(2, "me/b")
	r.Git(r.Slot(1), "push", "-q", "-u", "origin", "me/a")
	r.Git(r.Slot(2), "push", "-q", "-u", "origin", "me/b")
	a := newTestApp(t)
	press(a, "esc")
	a.replaceSnapshot(mustSnapshot(t, a))
	first, _ := homeOf(a).selected(a)
	slot := map[string]string{"me/a": r.Slot(1), "me/b": r.Slot(2)}[first.name]
	r.Write(slot, "new.txt", "new\n")
	r.Git(slot, "add", "-A")
	r.Git(slot, "commit", "-qm", "only here")

	removing := press(a, "r")
	press(a, "r")
	if a.working() != 1 {
		t.Fatalf("%d actions work, want only the first remove", a.working())
	}
	finishAction(t, a, removing)
	if selected, _ := homeOf(a).selected(a); selected.name != first.name || homeOf(a).displacedFrom != "" {
		t.Fatalf("selected %s, displaced from %q; want the selection back on %s", selected.name, homeOf(a).displacedFrom, first.name)
	}
}

func mustSnapshot(t *testing.T, a *App) *pool.Snapshot {
	t.Helper()
	snap, err := a.repo.Snapshot(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// me/a and me/b point at the same unpushed commit. While git still removes
// me/a, the count for removing me/b must say the commit lives only there:
// once both are gone, it is on no ref.
func TestRemovePromptCountsABranchBeingRemovedAsGone(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/a")
	r.Write(r.Slot(1), "work.txt", "work\n")
	r.Git(r.Slot(1), "add", "work.txt")
	r.Git(r.Slot(1), "commit", "-qm", "unpushed work")
	r.Git(r.Slot(1), "checkout", "-q", "--detach", "origin/main")
	r.Git(r.Main, "branch", "me/b", "me/a")
	// Deleting me/a takes a while, as it can behind another action's turn:
	// here until the test has read me/b's prompt.
	hold, releaseA := holdUntilReleased(t)
	writeHook(t, r, "reference-transaction", `#!/bin/sh
[ "$1" = prepared ] || exit 0
grep -q ' refs/heads/me/a$' && { `+hold+`; }
exit 0
`)
	a := newTestApp(t)

	a.Update(tea.PasteMsg{Content: "me/a"})
	a.Update(mustFind[commitsCountedMsg](t, press(a, keys.Key(keymap.HomeRemove))))
	if prompt := promptText(t, a); !strings.Contains(prompt, "Every commit is on another branch or on origin too.") {
		t.Fatalf("prompt for me/a, whose commit me/b holds too = %q", prompt)
	}
	removingA := press(a, "y")
	press(a, "esc")
	a.Update(tea.PasteMsg{Content: "me/b"})
	a.Update(mustFind[commitsCountedMsg](t, press(a, keys.Key(keymap.HomeRemove))))
	if prompt := promptText(t, a); !strings.Contains(prompt, "1 commit exists only in this branch") {
		t.Fatalf("prompt for me/b while me/a is being removed = %q", prompt)
	}
	press(a, "esc")
	releaseA()
	finishAction(t, a, removingA)
}

func TestParkAndUnparkABranchNotCheckedOutAtOnce(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/idle", "origin/main")
	a := newTestApp(t)

	a.Update(tea.PasteMsg{Content: "me/idle"})
	finishAction(t, a, press(a, keys.Key(keymap.HomePark)))
	if a.modal != nil || !parked(a.snap, "me/idle") || a.toast.text != "Parked me/idle" {
		t.Fatalf("park: modal %v, toast %+v", a.modal, a.toast)
	}
	if entry := lastAction(t, a); entry.Kind != pool.ActionPark || entry.Worktree != "" {
		t.Fatalf("entry = %+v", entry)
	}
	finishAction(t, a, press(a, keys.Key(keymap.HomePark)))
	if parked(a.snap, "me/idle") {
		t.Fatal("unpark did not take the mark off")
	}
	if entry := lastAction(t, a); entry.Kind != pool.ActionUnpark {
		t.Fatalf("entry = %+v", entry)
	}
}

// A warning from work that still succeeded, here a failing post-checkout
// hook after the worktree moved, reaches the message line.
func TestAFinishedActionsWarningReachesTheMessageLine(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	writeHook(t, r, "post-checkout", "#!/bin/sh\necho 'hook says no' >&2\nexit 1\n")
	a := newTestApp(t)

	finishAction(t, a, press(a, keys.Key(keymap.HomeDetach)))
	if a.toast == nil || a.toast.level != levelWarn || !strings.Contains(a.toast.text, "Detached me/work; dev-1 is free; git warned:") {
		t.Fatalf("toast = %+v, want the detach with git's warning", a.toast)
	}
}

func TestCheckoutIsRecorded(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/idle", "origin/main")
	a := newTestApp(t)

	a.Update(tea.PasteMsg{Content: "me/idle"})
	finishAction(t, a, press(a, "enter"))
	entry := lastAction(t, a)
	if entry.Kind != pool.ActionCheckout || entry.Worktree != r.Slot(1) || entry.Commit != r.Git(r.Main, "rev-parse", "me/idle") {
		t.Fatalf("entry = %+v", entry)
	}
}

// The prompt sits in a box over the dimmed screen, which keeps its frame at
// every size.
func TestThePromptIsDrawnOverTheDimmedScreen(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeDetach))
	for _, size := range [][2]int{{132, 36}, {100, 30}, {80, 24}, {60, 24}, {40, 12}} {
		out := resize(t, a, size[0], size[1])
		if !strings.Contains(out, "╭─ detach ") || !strings.Contains(out, "me/work") {
			t.Errorf("at %dx%d the prompt is missing:\n%s", size[0], size[1], out)
		}
	}
	a.Update(tea.WindowSizeMsg{Width: 132, Height: 36})
	frame := lines(render(a))
	if header := frame[0]; strings.Contains(header, "\x1b[1m") {
		t.Errorf("the header under the prompt is not dimmed: %q", header)
	}
}

// At the smallest size dv draws, a prompt gives up the room around its
// sentences rather than the sentences: every word of the prompt is in the
// box, the box is whole, and the hint row keeps yes and cancel.
func TestAPromptKeepsEveryWordAtTheSmallestSize(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	r.ClaudeAgents(`[{"cwd": "` + r.Slot(1) + `", "kind": "interactive", "name": "chat", "status": "waiting"}]`)
	a := newTestApp(t)
	a.Update(a.loadSessions()())
	for _, action := range []keymap.Action{keymap.HomeDetach, keymap.HomeRemove} {
		press(a, keys.Key(action))
		if action == keymap.HomeRemove {
			a.modal.body.(*stakePrompt).counted(1, nil)
		}
		want := strings.Join(strings.Fields(promptText(t, a)), " ")
		for _, size := range [][2]int{{40, 12}, {44, 12}, {60, 16}} {
			frame := lines(stripANSI(resize(t, a, size[0], size[1])))
			var inBox []string
			closed := false
			for _, line := range frame {
				if _, inside, ok := strings.Cut(line, "│"); ok {
					inside, _, _ = strings.Cut(inside, "│")
					inBox = append(inBox, inside)
				}
				closed = closed || strings.Contains(line, "╰")
			}
			if got := strings.Join(strings.Fields(strings.Join(inBox, " ")), " "); got != want || !closed {
				t.Errorf("%s at %dx%d: the box says %q (closed %v), want %q", action, size[0], size[1], got, closed, want)
			}
			if hints := frame[len(frame)-1]; !strings.Contains(hints, "y "+a.modal.yesText) || !strings.Contains(hints, "n cancel") {
				t.Errorf("%s at %dx%d: hints = %q, want yes and cancel", action, size[0], size[1], hints)
			}
		}
		press(a, "n")
	}
}
