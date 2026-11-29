package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// A stashing detach, undone from the log: the entry says in plain words and
// as git commands what its undo does, u checks the branch out again and
// applies the stash, and the entry then reads as undone.
func TestTheLogUndoesADetachAndSaysItIsDone(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeDetach))
	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	stash := pool.ShortCommit(lastAction(t, a).Stash)

	press(a, keys.Key(keymap.HomeLog))
	out := resize(t, a, 132, 36)
	for _, want := range []string{
		"actions, newest first",
		"detached    me/work  freed dev-1; stashed " + stash,
		"undo    check me/work out again, in dev-1 if that is free, then apply stash " + stash + " if the worktree is clean",
		"git checkout me/work && git stash apply --index " + stash + "   u runs it",
		`stored  {"time":`,
		"sync issues  none",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log is missing %q:\n%s", want, out)
		}
	}

	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if a.toast == nil || a.toast.text != "Checked me/work out again in dev-1, applied stash "+stash {
		t.Fatalf("toast = %+v", a.toast)
	}
	if status := r.Git(r.Slot(1), "status", "--porcelain"); status != "M README.md\n?? untracked.txt" {
		t.Fatalf("dev-1 =\n%s\nwant the stashed changes back", status)
	}
	out = assertFrame(t, a)
	for _, want := range []string{"checked out me/work  into dev-1, undoing an earlier entry", "freed dev-1; stashed " + stash + "  undone"} {
		if !strings.Contains(out, want) {
			t.Errorf("after the undo the log is missing %q:\n%s", want, out)
		}
	}
	press(a, "down")
	if out := assertFrame(t, a); !strings.Contains(out, "   done") {
		t.Errorf("the undone entry's undo does not say done:\n%s", out)
	}
	press(a, keys.Key(keymap.LogUndo))
	if a.toast == nil || a.toast.text != "Already undone" || a.working() != 0 {
		t.Fatalf("undoing twice: toast %+v, %d working", a.toast, a.working())
	}
}

func TestTheLogRestoresARemovedBranchAtItsCommit(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/idle", "origin/main")
	commit := r.Git(r.Main, "rev-parse", "me/idle")
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "me/idle"})
	finishAction(t, a, press(a, keys.Key(keymap.HomeRemove)))

	press(a, keys.Key(keymap.HomeLog))
	if out := assertFrame(t, a); !strings.Contains(out, "git branch me/idle "+pool.ShortCommit(commit)) {
		t.Fatalf("the log does not show the restore:\n%s", out)
	}
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if got := r.Git(r.Main, "rev-parse", "me/idle"); got != commit {
		t.Fatalf("me/idle restored at %s, want %s", got, commit)
	}
	if entry := lastAction(t, a); entry.Kind != pool.ActionRestore || !entry.Undoes.Equal(a.top().(*logScreen).actions[1].Time) {
		t.Fatalf("entry = %+v, want a restore that names what it undid", entry)
	}
}

// refuseDeletingWork makes git refuse to delete me/work, and makes checking
// any branch out leave an untracked file, so a stash dv made before the
// refusal cannot go back into the worktree.
func refuseDeletingWork(t *testing.T, r *testrepo.Repo) {
	t.Helper()
	writeHook(t, r, "reference-transaction", `#!/bin/sh
[ "$1" = prepared ] || exit 0
while read old new ref; do
  if [ "$ref" = refs/heads/me/work ] && [ "$new" = 0000000000000000000000000000000000000000 ]; then exit 1; fi
done
exit 0
`)
	writeHook(t, r, "post-checkout", `#!/bin/sh
git symbolic-ref -q HEAD >/dev/null && echo made > hook-made.txt
exit 0
`)
}

// A remove that stashed the changes, then failed and could not put them
// back, leaves them in the stash. The log records the failed remove with
// its stash, and its undo applies the stash once the worktree is clean.
func TestAFailedRemoveThatLeftAStashIsLoggedAndUndone(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	refuseDeletingWork(t, r)
	a := newTestApp(t)

	press(a, keys.Key(keymap.HomeRemove))
	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	if a.toast == nil || a.toast.level != levelError {
		t.Fatalf("toast = %+v, want the remove's failure", a.toast)
	}
	entry := lastAction(t, a)
	if !entry.Failed || entry.Kind != pool.ActionRemove || entry.Stash == "" || entry.Worktree != r.Slot(1) {
		t.Fatalf("entry = %+v, want the failed remove with its stash", entry)
	}
	if stashes := r.Git(r.Main, "stash", "list", "--format=%H"); stashes != entry.Stash {
		t.Fatalf("stash list = %q, want the entry's stash %s", stashes, entry.Stash)
	}
	stash := pool.ShortCommit(entry.Stash)

	press(a, keys.Key(keymap.HomeLog))
	out := resize(t, a, 132, 36)
	for _, want := range []string{
		"not removed me/work  failed; its changes are in stash " + stash,
		"undo    check me/work out again, in dev-1 if that is free, then apply stash " + stash + " if the worktree is clean",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log is missing %q:\n%s", want, out)
		}
	}
	if err := os.Remove(filepath.Join(r.Slot(1), "hook-made.txt")); err != nil {
		t.Fatal(err)
	}
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if status := r.Git(r.Slot(1), "status", "--porcelain"); status != "M README.md\n?? untracked.txt" {
		t.Fatalf("dev-1 =\n%s\nwant the stashed changes back; toast %+v", status, a.toast)
	}
	if want := "Applied stash " + stash + " in dev-1"; a.toast == nil || a.toast.text != want {
		t.Fatalf("toast = %+v, want %q: the branch never left dev-1", a.toast, want)
	}
}

// An undo whose work someone has already done changes nothing, and says so
// rather than claiming it checked the branch out.
func TestAnUndoWithNothingLeftSaysSo(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	a := newTestApp(t)
	finishAction(t, a, press(a, keys.Key(keymap.HomeDetach)))
	r.Git(r.Slot(1), "checkout", "-q", "me/work")

	press(a, keys.Key(keymap.HomeLog))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if want := "Nothing was left to undo for me/work"; a.toast == nil || a.toast.text != want {
		t.Fatalf("toast = %+v, want %q", a.toast, want)
	}
	if actions, _ := a.repo.Actions(); len(actions) != 1 {
		t.Fatalf("action log = %+v, want the detach alone", actions)
	}
}

// Undoing a remove when no worktree is free restores the branch, then
// stops. The log records the restore, and still offers the rest of the
// undo, which checks the branch out once a worktree is free.
func TestAPartialUndoIsRecordedAndTheRestOffered(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	a := newTestApp(t)
	finishAction(t, a, press(a, keys.Key(keymap.HomeRemove)))
	r.Checkout(1, "me/other") // something else takes the only worktree

	press(a, keys.Key(keymap.HomeLog))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if a.toast == nil || a.toast.level != levelError || !strings.Contains(a.toast.text, "dv restored me/work at") {
		t.Fatalf("toast = %+v, want the undo's partial failure", a.toast)
	}
	restore := lastAction(t, a)
	if restore.Kind != pool.ActionRestore || restore.Branch != "me/work" || restore.Worktree != "" || !restore.Undoes.IsZero() {
		t.Fatalf("entry = %+v, want the restore, undoing nothing yet", restore)
	}
	press(a, "down")
	if out := resize(t, a, 200, 36); !strings.Contains(out, "u runs it") {
		t.Fatalf("the remove's undo is no longer offered:\n%s", out)
	}

	r.Git(r.Slot(1), "checkout", "-q", "--detach", "origin/main")
	a.statuses[r.Slot(1)] = pool.StatusOf(a.ctx, r.Slot(1))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if entry := lastAction(t, a); entry.Kind != pool.ActionCheckout || entry.Worktree != r.Slot(1) || entry.Undoes.IsZero() {
		t.Fatalf("entry = %+v, want the checkout that finished the undo, naming the remove", entry)
	}
}

// A removed branch comes back tracking what it tracked, and the log says so.
func TestTheLogRestoresARemovedBranchsUpstream(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Git(r.Slot(1), "push", "-q", "-u", "origin", "me/work")
	a := newTestApp(t)
	finishAction(t, a, press(a, keys.Key(keymap.HomeRemove)))

	press(a, keys.Key(keymap.HomeLog))
	if out := resize(t, a, 132, 36); !strings.Contains(out, "tracking origin/me/work") {
		t.Fatalf("the log's undo does not name the upstream:\n%s", out)
	}
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if upstream := r.Git(r.Main, "rev-parse", "--abbrev-ref", "me/work@{upstream}"); upstream != "origin/me/work" {
		t.Fatalf("me/work's upstream = %q, want origin/me/work", upstream)
	}
}

// The branch is what an entry's undo acts on, so a narrow log drops the
// commit and then the time before it cuts the branch's name.
func TestANarrowLogKeepsTheBranchName(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "alex/dark-mode-tokens", "origin/main")
	commit := pool.ShortCommit(r.Git(r.Main, "rev-parse", "alex/dark-mode-tokens"))
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "alex/dark-mode-tokens"})
	finishAction(t, a, press(a, keys.Key(keymap.HomeRemove)))
	press(a, keys.Key(keymap.HomeLog))

	if out := resize(t, a, 100, 30); !regexpLine(out, `\d\d:\d\d  `+commit+`  removed     alex/dark-mode-tokens  not checked out`) {
		t.Errorf("a wide row is missing a column:\n%s", out)
	}
	if out := resize(t, a, 56, 20); !regexpLine(out, `\d\d:\d\d  removed     alex/dark-mode-tokens`) || regexpLine(out, commit+`  removed`) {
		t.Errorf("at 56 columns the row keeps its commit or loses its time:\n%s", out)
	}
	if out := resize(t, a, 40, 12); !strings.Contains(out, "› removed     alex/dark-mode-tokens") {
		t.Errorf("at 40 columns the row cuts the branch's name:\n%s", out)
	}
}

func TestTheLogHasNothingToUndoForACheckout(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/idle", "origin/main")
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "me/idle"})
	finishAction(t, a, press(a, "enter"))

	press(a, keys.Key(keymap.HomeLog))
	if out := assertFrame(t, a); !strings.Contains(out, "nothing to undo for this entry") {
		t.Fatalf("the log offers an undo for a checkout:\n%s", out)
	}
	press(a, keys.Key(keymap.LogUndo))
	if a.toast == nil || a.toast.text != "Nothing to undo for this entry" || a.working() != 0 {
		t.Fatalf("toast %+v, %d working", a.toast, a.working())
	}

	// The message belongs to the log: neither home nor config shows it.
	press(a, keys.Key(keymap.ListBack))
	if out := assertFrame(t, a); strings.Contains(out, "Nothing to undo") {
		t.Fatalf("home shows the log's message:\n%s", out)
	}
	press(a, keys.Key(keymap.HomeConfig))
	if out := assertFrame(t, a); strings.Contains(out, "Nothing to undo") {
		t.Fatalf("config shows the log's message:\n%s", out)
	}
}

// A note on how keys work goes once the person types into the search, and
// a message from home goes once another screen opens.
func TestHomesMessagesGoWhenThePersonMovesOn(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	press(a, "esc", "M")
	if out := assertFrame(t, a); !strings.Contains(out, "Main and fresh are jump places now") {
		t.Fatalf("M does not say where main went:\n%s", out)
	}
	press(a, keys.Key(keymap.HomeSearch), "x")
	if out := assertFrame(t, a); strings.Contains(out, "Main and fresh are jump places now") {
		t.Fatalf("the note on M stayed while the person typed:\n%s", out)
	}

	a.notify(levelInfo, "Parked me/feature")
	press(a, "esc", keys.Key(keymap.HomeLog))
	if out := assertFrame(t, a); strings.Contains(out, "Parked me/feature") {
		t.Fatalf("the log shows home's message:\n%s", out)
	}
	press(a, keys.Key(keymap.ListBack))
	if out := assertFrame(t, a); strings.Contains(out, "Parked me/feature") {
		t.Fatalf("home's message came back after another screen opened:\n%s", out)
	}
}

// The log keeps sync issues in view, as the screen it replaced did.
func TestTheLogKeepsSyncIssuesInView(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	a.issues = []pool.SyncIssue{{Worktree: "dev-1", Kind: "env", Severity: pool.SeverityWarn, Message: ".env differs from the shared source"}}
	press(a, keys.Key(keymap.HomeLog))
	out := assertFrame(t, a)
	for _, want := range []string{"No actions yet.", "sync issues  s syncs again; f forces it", "dev-1", ".env differs from the shared source"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log is missing %q:\n%s", want, out)
		}
	}
	for _, size := range [][2]int{{132, 36}, {80, 24}, {60, 20}, {40, 12}} {
		resize(t, a, size[0], size[1])
	}
}

func TestEntryTimeIsAsBriefAsTheDayAllows(t *testing.T) {
	now := time.Date(2026, 11, 28, 16, 0, 0, 0, time.Local)
	cases := map[time.Time]string{
		time.Date(2026, 11, 28, 9, 58, 0, 0, time.Local):  "09:58",
		time.Date(2026, 11, 24, 17, 40, 0, 0, time.Local): "Tue 17:40",
		time.Date(2026, 10, 2, 8, 5, 0, 0, time.Local):    "Oct 2",
		time.Date(2025, 12, 30, 8, 5, 0, 0, time.Local):   "Dec 2025",
	}
	for at, want := range cases {
		if got := entryTime(at, now); got != want {
			t.Errorf("entryTime(%v) = %q, want %q", at, got, want)
		}
	}
}

// On a narrow terminal the log's heading keeps its words and lets the file's
// path go, rather than cutting the heading down to fit the path.
func TestTheLogHeadingOutranksItsPath(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeLog))
	out := resize(t, a, 60, 24)
	if !strings.Contains(out, "actions, newest first") || strings.Contains(out, "actions.log") {
		t.Fatalf("the log's heading at 60 columns:\n%s", out)
	}
	out = resize(t, a, 180, 46)
	if !strings.Contains(out, "actions, newest first") || !strings.Contains(out, "actions.log") {
		t.Fatalf("the log's heading at 180 columns:\n%s", out)
	}
}

// Undoing the remove of a parked branch brings it back parked, so home
// lists it again, and the message says so.
func TestTheLogRestoresARemovedBranchParked(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Git(r.Main, "branch", "me/parked", "origin/main")
	r.Git(r.Main, "config", "branch.me/parked.dvparked", "true")
	a := newTestApp(t)
	a.Update(tea.PasteMsg{Content: "me/parked"})
	finishAction(t, a, press(a, keys.Key(keymap.HomeRemove)))
	if entry := lastAction(t, a); entry.Kind != pool.ActionRemove || !entry.Parked {
		t.Fatalf("entry = %+v, want the remove of a parked branch", entry)
	}

	press(a, keys.Key(keymap.HomeLog))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	if a.toast == nil || !strings.HasSuffix(a.toast.text, ", and parked it") {
		t.Fatalf("toast = %+v, want it to say the branch is parked again", a.toast)
	}
	a.replaceSnapshot(mustSnapshot(t, a))
	press(a, keys.Key(keymap.ListBack), "esc")
	rows := homeOf(a).rows(a)
	if !slices.ContainsFunc(rows, func(listed row) bool { return listed.name == "me/parked" && listed.kind == rowParked }) {
		t.Fatalf("home lists %+v, want the restored branch among the parked", rows)
	}
}

// An undo stopped at the stash, because the worktree it checked the branch
// out into is not clean, and pressed again while that is so, logs nothing
// more: the restore happened once. Once the worktree is clean, the undo
// logs that it applied the stash, and the remove is undone.
func TestARetriedUndoLogsOnlyWhatItChanged(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)
	press(a, keys.Key(keymap.HomeRemove))
	finishAction(t, a, press(a, keys.Key(keymap.ModalStash)))
	writeHook(t, r, "post-checkout", "#!/bin/sh\ngit symbolic-ref -q HEAD >/dev/null && echo made > hook-made.txt\nexit 0\n")

	press(a, keys.Key(keymap.HomeLog))
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	for range 2 {
		finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
		if a.toast == nil || strings.Contains(a.toast.text, "dv restored") {
			t.Fatalf("toast = %+v, want the failure alone, naming nothing put back", a.toast)
		}
	}
	actions, _ := a.repo.Actions()
	if len(actions) != 2 || actions[0].Kind != pool.ActionRestore {
		t.Fatalf("action log = %+v, want the remove and one restore", actions)
	}

	if err := os.Remove(filepath.Join(r.Slot(1), "hook-made.txt")); err != nil {
		t.Fatal(err)
	}
	finishAction(t, a, press(a, keys.Key(keymap.LogUndo)))
	applied := lastAction(t, a)
	if applied.Kind != pool.ActionApplyStash || applied.Worktree != r.Slot(1) || applied.Undoes.IsZero() {
		t.Fatalf("entry = %+v, want the stash applied, undoing the remove", applied)
	}
	if out := resize(t, a, 132, 36); !strings.Contains(out, "applied     me/work  stash "+pool.ShortCommit(applied.Stash)+" in dev-1") {
		t.Fatalf("the log does not show the stash applied:\n%s", out)
	}
}

// The log wraps keymap warnings and sync issues rather than cutting them
// short, so an upgrader reads where every old action went.
func TestTheLogWrapsWarningsAndIssues(t *testing.T) {
	testrepo.New(t, 1)
	a := newTestApp(t)
	warning := "overrides.conf: home.run is home.exec now, on X; dv read your binding of home.run as home.exec, so change the line to home.exec to keep it"
	issue := pool.SyncIssue{Worktree: "dev-1", Kind: "env", Severity: pool.SeverityWarn,
		Message: ".env was edited after the shared source and the env suffix; force sync to overwrite"}
	before := keys.Warnings
	keys.Warnings = []string{warning}
	t.Cleanup(func() { keys.Warnings = before })
	a.issues = []pool.SyncIssue{issue}

	press(a, keys.Key(keymap.HomeLog))
	out := resize(t, a, 80, 30)
	flat := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{warning, issue.String()} {
		if !strings.Contains(flat, want) {
			t.Errorf("the log does not show %q whole:\n%s", want, out)
		}
	}
	if _, footer, _ := strings.Cut(out, "sync issues"); strings.Contains(footer, "…") {
		t.Errorf("the log cut a warning or an issue short:\n%s", out)
	}
}
