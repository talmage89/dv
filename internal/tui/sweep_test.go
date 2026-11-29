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

// mergedBranch checks branch out in slot, pushes it, and deletes it on
// origin, as a merge does.
func mergedBranch(r *testrepo.Repo, slot int, branch string) {
	r.Checkout(slot, branch)
	r.Git(r.Slot(slot), "push", "-q", "-u", "origin", branch)
	r.Git(r.Main, "push", "-q", "origin", "--delete", branch)
}

// openSweep presses the sweep key and hands the screen its fetch and its
// candidates, returning what listing them started.
func openSweep(t *testing.T, a *App) tea.Cmd {
	t.Helper()
	fetched := mustFind[sweepFetchMsg](t, press(a, keys.Key(keymap.HomeSweep)))
	_, listing := a.Update(fetched)
	_, started := a.Update(mustFind[sweepListMsg](t, listing))
	return started
}

func sweepEntries(t *testing.T, a *App) []pool.Action {
	t.Helper()
	actions, err := a.repo.Actions()
	if err != nil {
		t.Fatal(err)
	}
	var swept []pool.Action
	for _, entry := range actions {
		if entry.By == pool.ActionSweep {
			swept = append(swept, entry)
		}
	}
	return swept
}

// Clean candidates are swept straight away, without a key; leaving the
// screen does not stop them, the activity line says sweeping, and a
// summary comes at the end.
func TestSweepSweepsCleanBranchesAtOnceAndGoesOnOffScreen(t *testing.T) {
	r := testrepo.New(t, 2)
	mergedBranch(r, 1, "me/merged")
	mergedBranch(r, 2, "me/landed")
	r.Git(r.Main, "fetch", "-q", "--prune")
	a := newTestApp(t)

	started := openSweep(t, a)
	if a.workingLabel() != "sweeping" {
		t.Fatalf("activity = %q, want the clean branches sweeping at once", a.workingLabel())
	}
	if a.snap.Branches["me/merged"] != nil || a.snap.Branches["me/landed"] != nil {
		t.Fatal("the sweep did not land at once")
	}
	press(a, "esc")
	if _, home := a.top().(*homeScreen); !home || a.sweep == nil {
		t.Fatal("leaving should show home and keep the sweep going")
	}
	if out := assertFrame(t, a); !strings.Contains(out, "sweeping") {
		t.Fatalf("the activity line does not say sweeping:\n%s", out)
	}
	finishAction(t, a, started)
	if a.toast == nil || a.toast.text != "Swept 2 branches" || a.sweep != nil {
		t.Fatalf("toast = %+v, sweep kept %v; want the summary and the sweep over", a.toast, a.sweep != nil)
	}
	if out := r.Git(r.Main, "branch", "--list", "me/*"); out != "" {
		t.Fatalf("branches left: %s", out)
	}
	entries := sweepEntries(t, a)
	if len(entries) != 2 || entries[0].Kind != pool.ActionRemove || entries[0].Commit == "" || entries[0].Worktree == "" {
		t.Fatalf("sweep's entries = %+v", entries)
	}
}

// Changes, a session or a park mark keep a candidate unchosen until the
// person chooses it; with one left to choose the screen stays open.
func TestSweepLeavesBranchesWithSomethingAtStakeForThePerson(t *testing.T) {
	r := testrepo.New(t, 3)
	mergedBranch(r, 1, "me/clean")
	mergedBranch(r, 2, "me/dirty")
	mergedBranch(r, 3, "me/busy")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(2), "notes.txt", "unsaved\n")
	r.ClaudeAgents(`[{"cwd": "` + r.Slot(3) + `", "kind": "interactive", "name": "chat", "status": "busy"}]`)
	a := newTestApp(t)

	finishAction(t, a, openSweep(t, a))
	out := assertFrame(t, a)
	for _, want := range []string{"swept 1 · 2 left for you to choose", "✓ me/clean", "removed", "○ me/dirty", "1 uncommitted change", "○ me/busy", "Claude busy"} {
		if !strings.Contains(out, want) {
			t.Errorf("the sweep is missing %q:\n%s", want, out)
		}
	}
	if !a.sweep.closeAt.IsZero() {
		t.Fatal("the screen counts down to closing with branches left to choose")
	}
	if _, err := os.Stat(filepath.Join(r.Slot(2), "notes.txt")); err != nil {
		t.Fatal("the unchosen branch's change is gone")
	}
	press(a, "esc")
	if a.toast == nil || a.toast.text != "Swept 1 branch; kept 2 for later" {
		t.Fatalf("toast = %+v", a.toast)
	}
}

// s marks a branch's changes to be stashed and chooses it; the row and the
// hint say which way the changes go, and the stash is recorded.
func TestSweepStashesAChosenBranchsChangesWhenAsked(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/dirty")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(1), "notes.txt", "unsaved\n")
	a := newTestApp(t)
	openSweep(t, a)

	if hints := stripANSI(renderHints(a.hints(), 120)); !strings.Contains(hints, "space choose   s stash instead   a all   enter sweep chosen   esc leave") {
		t.Fatalf("hints = %q", hints)
	}
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	if hints := stripANSI(renderHints(a.hints(), a.w)); !strings.Contains(hints, "space choose   s stash   a all   enter sweep   esc leave") {
		t.Fatalf("hints at 60 columns = %q, want every answer in fewer words", hints)
	}
	a.Update(tea.WindowSizeMsg{Width: 44, Height: 24})
	if hints := stripANSI(renderHints(a.hints(), a.w)); !strings.Contains(hints, "space choose   enter sweep   esc leave") {
		t.Fatalf("hints at 44 columns = %q, want stash and all dropped before sweeping and leaving", hints)
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(a, keys.Key(keymap.ListToggle))
	if out := assertFrame(t, a); !strings.Contains(out, "1 uncommitted change will be discarded") {
		t.Fatalf("a chosen branch does not say its changes go:\n%s", out)
	}
	press(a, keys.Key(keymap.ListStash))
	if out := assertFrame(t, a); !strings.Contains(out, "1 uncommitted change will be stashed") {
		t.Fatalf("the row does not say the changes are stashed:\n%s", out)
	}
	if hints := stripANSI(renderHints(a.hints(), 120)); !strings.Contains(hints, "s discard instead") {
		t.Fatalf("hints = %q", hints)
	}
	a.Update(tea.WindowSizeMsg{Width: 40, Height: 16})
	if out := assertFrame(t, a); !strings.Contains(out, "● me/dirty  stashing 1 change") {
		t.Fatalf("a narrow row does not say the changes are stashed:\n%s", out)
	}
	press(a, keys.Key(keymap.ListStash))
	if out := assertFrame(t, a); !strings.Contains(out, "● me/dirty  discarding 1 change") {
		t.Fatalf("a narrow row does not say the changes go:\n%s", out)
	}
	press(a, keys.Key(keymap.ListStash))
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	finishAction(t, a, press(a, keys.Key(keymap.ListConfirm)))
	entries := sweepEntries(t, a)
	if len(entries) != 1 || entries[0].Stash == "" {
		t.Fatalf("entries = %+v, want the stash recorded", entries)
	}
	if stashed := r.Git(r.Main, "show", "--name-only", "--format=", entries[0].Stash+"^3"); stashed != "notes.txt" {
		t.Fatalf("the stash holds %q", stashed)
	}
}

// A sweep that stashed a branch's changes, then failed to remove it and
// could not put them back, records the failure with its stash.
func TestAFailedSweepThatLeftAStashIsLogged(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/work")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(1), "notes.txt", "unsaved\n")
	refuseDeletingWork(t, r)
	a := newTestApp(t)
	openSweep(t, a)

	press(a, keys.Key(keymap.ListStash))
	finishAction(t, a, press(a, keys.Key(keymap.ListConfirm)))
	entries := sweepEntries(t, a)
	if len(entries) != 1 || !entries[0].Failed || entries[0].Kind != pool.ActionRemove || entries[0].Stash == "" {
		t.Fatalf("entries = %+v, want the failed remove with its stash", entries)
	}
	if stashes := r.Git(r.Main, "stash", "list", "--format=%H"); stashes != entries[0].Stash {
		t.Fatalf("stash list = %q, want the entry's stash %s", stashes, entries[0].Stash)
	}
}

// On a narrow row a long branch name gives way, so the row still says what
// sweeping does with the changes.
func TestANarrowSweepRowSaysWhereTheChangesGo(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "alex/invoice-rounding-fix")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(1), "notes.txt", "unsaved\n")
	a := newTestApp(t)
	openSweep(t, a)
	press(a, keys.Key(keymap.ListToggle))

	a.Update(tea.WindowSizeMsg{Width: 40, Height: 16})
	if out := assertFrame(t, a); !strings.Contains(out, "● alex/invoi…  discarding 1 change") {
		t.Fatalf("a narrow row does not say the changes go:\n%s", out)
	}
	press(a, keys.Key(keymap.ListStash))
	if out := assertFrame(t, a); !strings.Contains(out, "stashing 1 change") {
		t.Fatalf("a narrow row does not say the changes are stashed:\n%s", out)
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if out := assertFrame(t, a); !strings.Contains(out, "alex/invoice-rounding-fix  dev-1") {
		t.Fatalf("a wide row cut the name short:\n%s", out)
	}
}

// With nothing clean to sweep, the screen opens without a message, as no
// key was pressed; enter with nothing chosen says how to choose.
func TestSweepSaysNothingIsChosenOnlyWhenAskedToSweep(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/dirty")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(1), "notes.txt", "unsaved\n")
	a := newTestApp(t)
	openSweep(t, a)
	if a.toast != nil {
		t.Fatalf("the sweep opened with a message: %+v", a.toast)
	}
	press(a, keys.Key(keymap.ListConfirm))
	if a.toast == nil || a.toast.text != "Nothing chosen: space chooses a branch" {
		t.Fatalf("toast = %+v, want how to choose", a.toast)
	}
}

func TestSweepDiscardsAChosenBranchsChanges(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/dirty")
	r.Git(r.Main, "fetch", "-q", "--prune")
	r.Write(r.Slot(1), "notes.txt", "unsaved\n")
	a := newTestApp(t)
	openSweep(t, a)

	press(a, keys.Key(keymap.ListToggleAll))
	finishAction(t, a, press(a, keys.Key(keymap.ListConfirm)))
	if entries := sweepEntries(t, a); len(entries) != 1 || entries[0].Stash != "" || entries[0].Discarded != 1 {
		t.Fatalf("entries = %+v, want 1 discarded", entries)
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "notes.txt")); !os.IsNotExist(err) {
		t.Fatalf("notes.txt is still there: %v", err)
	}
}

// A candidate swept at once was clean when the sweep read it. Changes made
// since are not the sweep's to discard: it fails, and they stay.
func TestSweepNeverDiscardsChangesMadeAfterItLooked(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/merged")
	r.Git(r.Main, "fetch", "-q", "--prune")
	a := newTestApp(t)
	fetched := mustFind[sweepFetchMsg](t, press(a, keys.Key(keymap.HomeSweep)))
	_, listing := a.Update(fetched)
	listed := mustFind[sweepListMsg](t, listing)
	r.Write(r.Slot(1), "late.txt", "written after the sweep read the worktree\n")

	_, started := a.Update(listed)
	finishAction(t, a, started)
	if _, err := os.Stat(filepath.Join(r.Slot(1), "late.txt")); err != nil {
		t.Fatal("the sweep discarded a change made after it looked")
	}
	if out := assertFrame(t, a); !strings.Contains(out, "× me/merged") {
		t.Fatalf("the failed sweep does not show:\n%s", out)
	}
}

// Once nothing is left to choose and the work has ended, the screen counts
// down and closes itself with a summary.
func TestSweepClosesItselfOnceNothingIsLeftToChoose(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/merged")
	r.Git(r.Main, "fetch", "-q", "--prune")
	a := newTestApp(t)

	countdown := finishAction(t, a, openSweep(t, a))
	if out := assertFrame(t, a); !strings.Contains(out, "swept 1 · closing in 3s") {
		t.Fatalf("no countdown:\n%s", out)
	}
	a.Update(mustFind[sweepCloseMsg](t, countdown))
	if _, home := a.top().(*homeScreen); !home || a.sweep != nil {
		t.Fatalf("the sweep did not close; top is %T", a.top())
	}
	if a.toast == nil || a.toast.text != "Swept 1 branch" {
		t.Fatalf("toast = %+v", a.toast)
	}
}

func TestSweepWithNothingToSweepSaysSoAndCloses(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	countdown := openSweep(t, a)
	if out := assertFrame(t, a); !strings.Contains(out, "Nothing to sweep.") || !strings.Contains(out, "closing in 3s") {
		t.Fatalf("the empty sweep:\n%s", out)
	}
	a.Update(mustFind[sweepCloseMsg](t, countdown))
	if a.sweep != nil || a.toast == nil || a.toast.text != "Nothing to sweep" {
		t.Fatalf("sweep kept %v, toast %+v", a.sweep != nil, a.toast)
	}
}

// Leaving while the sweep fetches cancels it; opening it again while it
// works returns to the same sweep.
func TestSweepCancelsWhileFetchingAndReturnsWhileWorking(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/merged")
	r.Git(r.Main, "fetch", "-q", "--prune")
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeSweep))
	if hints := stripANSI(renderHints(a.hints(), 100)); !strings.Contains(hints, "esc cancel") {
		t.Fatalf("hints while fetching = %q", hints)
	}
	press(a, "esc")
	if a.sweep != nil {
		t.Fatal("leaving while fetching did not cancel the sweep")
	}

	started := openSweep(t, a)
	sweep := a.sweep
	press(a, "esc")
	press(a, keys.Key(keymap.HomeSweep))
	if a.top() != sweep {
		t.Fatal("the sweep key did not return to the sweep at work")
	}
	finishAction(t, a, started)
}

// Sweep removes a branch whose remote branch is gone. Undoing that keeps
// the branch, so the restored branch must not be a candidate the next sweep
// removes at once: it comes back tracking nothing, and the message says so.
func TestAnUndoneSweepRemovalIsNotSweptAgain(t *testing.T) {
	r := testrepo.New(t, 1)
	mergedBranch(r, 1, "me/merged")
	r.Git(r.Main, "fetch", "-q", "--prune")
	a := newTestApp(t)
	finishAction(t, a, openSweep(t, a))
	if entries := sweepEntries(t, a); len(entries) != 1 || entries[0].Kind != pool.ActionRemove {
		t.Fatalf("entries = %+v, want the sweep's remove", entries)
	}
	press(a, keys.Key(keymap.ListBack))

	press(a, keys.Key(keymap.HomeLog))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if a.toast == nil || !strings.Contains(a.toast.text, "without its upstream, which is gone from origin") {
		t.Fatalf("toast = %+v, want it to say the upstream was left off", a.toast)
	}
	candidates, err := a.repo.SweepCandidates(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		if candidate.Branch == "me/merged" {
			t.Fatalf("after undoing its sweep, me/merged is a sweep candidate again: %+v", candidate)
		}
	}
}
