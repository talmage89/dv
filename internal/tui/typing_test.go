package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// In list focus a lowercase letter runs a command, so a word typed there
// without / first opens what its first letter runs. The rest of the word
// must never answer it.

// slowTypingPause is a slow typist's time between two keys: past the
// guard's delay from the key that opened a prompt, though not from the key
// before.
const slowTypingPause = 300 * time.Millisecond

// typeWord presses each letter of word pause apart.
func typeWord(a *App, pause time.Duration, word string) {
	pressPaced(a, pause, strings.Split(word, "")...)
}

// A word whose first letter opens a prompt that discards: a later letter
// that answers nothing closes the prompt, and the whole word goes to the
// search, as if / had come first, at any pace.
func TestTypingAWordInListFocusNeverAnswersAPromptThatDiscards(t *testing.T) {
	for _, word := range []string{"ready", "dirty", "party", "retry", "deploy"} {
		for pace, pause := range map[string]time.Duration{"fast": typingPause, "slow": readingPause} {
			t.Run(word+"/"+pace, func(t *testing.T) {
				r := testrepo.New(t, 1)
				dirtyBranch(r)
				a := newTestApp(t)

				press(a, "esc")
				typeWord(a, pause, word)
				if a.modal != nil {
					t.Fatalf("the prompt is still open: %q", promptText(t, a))
				}
				if len(a.actions) != 0 {
					t.Fatalf("typing %q started %s", word, a.workingLabel())
				}
				if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
					t.Fatalf("typing %q discarded a change", word)
				}
				if home := homeOf(a); home.focus != focusSearch || home.query() != word {
					t.Fatalf("search focused %v holding %q, want %q", home.focus == focusSearch, home.query(), word)
				}
			})
		}
	}
}

// In "py" the y comes right after the p that opened the prompt, before it
// listens: it is ignored, and the prompt says it is not listening yet.
// Typing on sends the word to the search; a key pressed once the prompt has
// listened answers it.
func TestAnAnswerTypedRightAfterThePromptOpensIsIgnored(t *testing.T) {
	r := testrepo.New(t, 1)
	dirtyBranch(r)
	a := newTestApp(t)

	press(a, "esc")
	typeWord(a, typingPause, "py")
	if a.modal == nil || len(a.actions) != 0 {
		t.Fatalf("the y of py answered the park prompt; toast %+v", a.toast)
	}
	if out := assertFrame(t, a); !strings.Contains(out, "not listening yet…") {
		t.Fatalf("the prompt does not say it is not listening:\n%s", out)
	}
	stopClock(a, a.now().Add(listenDelay))
	if out := assertFrame(t, a); strings.Contains(out, "not listening yet…") || !strings.Contains(out, "y park") {
		t.Fatalf("once it listens, the prompt does not offer its answers:\n%s", out)
	}
	typeWord(a, typingPause, "t")
	if home := homeOf(a); a.modal != nil || home.query() != "pyt" {
		t.Fatalf("prompt open %v, search %q; want the word in the search", a.modal != nil, home.query())
	}
	if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
		t.Fatal("typing py discarded a change")
	}

	press(a, "esc", "p")
	press(a, "n")
	if a.modal != nil || len(a.actions) != 0 {
		t.Fatal("n, pressed once the prompt listened, did not cancel it")
	}
}

// A prompt that discards nothing, such as removing a branch with an
// unpushed commit, ignores the letters of a word, and goes on not listening
// while they come: the y of "ready", typed slowly, still comes too soon.
// Once the typing stops long enough, y answers.
func TestAPromptListensOnlyOnceTypingStops(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	r.Write(r.Slot(1), "work.txt", "work\n")
	r.Git(r.Slot(1), "add", "work.txt")
	r.Git(r.Slot(1), "commit", "-qm", "unpushed work")
	a := newTestApp(t)

	press(a, "esc")
	typeWord(a, slowTypingPause, "ready")
	if a.modal == nil || len(a.actions) != 0 {
		t.Fatalf("typing ready answered the remove prompt; toast %+v", a.toast)
	}
	if got := a.hints(); !slices.Equal(got, []hint{notListening}) {
		t.Fatalf("hints = %v, want only that the prompt is not listening", got)
	}
	finishAction(t, a, press(a, "y"))
	if entry := lastAction(t, a); entry.Kind != pool.ActionRemove || entry.Branch != "me/work" {
		t.Fatalf("entry = %+v, want the remove y confirmed", entry)
	}
}

// In list focus s opens the sweep, so a word such as "sales" typed there
// sends a and then enter to it. Neither chooses nor sweeps a branch whose
// changes would be discarded, whether the candidates appear as the screen
// opens or after a slow fetch. Once the screen has listened, a chooses.
func TestTypingPastTheSweepKeyChoosesAndSweepsNothing(t *testing.T) {
	for name, fetch := range map[string]time.Duration{"quick fetch": 0, "slow fetch": 2 * time.Second} {
		t.Run(name, func(t *testing.T) {
			r := testrepo.New(t, 1)
			mergedBranch(r, 1, "me/merged")
			r.Write(r.Slot(1), "untracked.txt", "untracked\n")
			r.Git(r.Main, "fetch", "-q", "--prune")
			a := newTestApp(t)

			press(a, "esc")
			fetched := mustFind[sweepFetchMsg](t, pressPaced(a, typingPause, "s"))
			_, listing := a.Update(fetched)
			stopClock(a, a.now().Add(fetch))
			a.Update(mustFind[sweepListMsg](t, listing))
			pressPaced(a, typingPause, "a", "enter")
			if a.working() != 0 || a.sweep.anyChosen() {
				t.Fatalf("typing past s chose or swept a branch: working %d", a.working())
			}
			if out := assertFrame(t, a); !strings.Contains(out, "not listening yet…") {
				t.Fatalf("the sweep does not say it is not listening:\n%s", out)
			}
			if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
				t.Fatal("typing past s discarded a change")
			}

			press(a, keys.Key(keymap.ListToggleAll))
			if !a.sweep.anyChosen() {
				t.Fatal("once the sweep listened, a chose nothing")
			}
		})
	}
}

// A sweep left while it works comes back on s, and a word typed past that s
// chooses nothing either.
func TestTypingPastTheSweepKeyIntoASweepUnderWayChoosesNothing(t *testing.T) {
	r := testrepo.New(t, 2)
	mergedBranch(r, 1, "me/merged")
	r.Write(r.Slot(1), "untracked.txt", "untracked\n")
	mergedBranch(r, 2, "me/landed")
	r.Git(r.Main, "fetch", "-q", "--prune")
	writeHook(t, r, "reference-transaction", `#!/bin/sh
[ "$1" = prepared ] || exit 0
grep -q ' refs/heads/me/landed$' && sleep 1
exit 0
`)
	a := newTestApp(t)
	sweeping := openSweep(t, a)
	press(a, keys.Key(keymap.ListBack))
	if a.sweep == nil || a.top() == a.sweep {
		t.Fatal("leaving the sweep while it works did not keep it under way")
	}

	press(a, "esc")
	pressPaced(a, typingPause, "s", "a", "enter")
	if a.top() != a.sweep || a.sweep.anyChosen() || a.working() != 1 {
		t.Fatalf("typing past s into the sweep under way chose or swept a branch: working %d", a.working())
	}
	finishAction(t, a, sweeping)
	if _, err := os.Stat(filepath.Join(r.Slot(1), "untracked.txt")); err != nil {
		t.Fatal("typing past s discarded a change")
	}
}

// In list focus l opens the log, so a word such as "lunch" typed there
// must not undo the newest entry with its u.
func TestTypingPastTheLogKeyUndoesNothing(t *testing.T) {
	r := testrepo.New(t, 1)
	r.Checkout(1, "me/work")
	a := newTestApp(t)
	press(a, "esc")
	finishAction(t, a, press(a, "d"))

	typeWord(a, typingPause, "lunch")
	if a.working() != 0 {
		t.Fatalf("typing lunch started %s", a.workingLabel())
	}
	if actions, _ := a.repo.Actions(); len(actions) != 1 {
		t.Fatalf("action log = %+v, want the detach alone", actions)
	}
	if out := assertFrame(t, a); !strings.Contains(out, "not listening yet…") {
		t.Fatalf("the log does not say it is not listening:\n%s", out)
	}
}

// A guard listens once its delay has passed with no key pressed: a key
// pressed sooner restarts the wait, and until that is over the screen says
// it is not listening.
func TestAGuardListensOnceKeysStopForItsDelay(t *testing.T) {
	var guard keyGuard
	opened := time.Now()
	guard.start(opened)
	if guard.deaf(opened) {
		t.Fatal("a guard no key has met says it is not listening")
	}
	early := opened.Add(listenDelay - time.Millisecond)
	if listening, redraw := guard.press(early); listening || redraw == nil {
		t.Fatalf("a key before the delay was taken (redraw %v)", redraw != nil)
	}
	if !guard.deaf(opened.Add(listenDelay)) {
		t.Fatal("the guard does not say it is not listening after refusing a key")
	}
	again := early.Add(listenDelay - time.Millisecond)
	if listening, _ := guard.press(again); listening {
		t.Fatal("a key pressed before the restarted wait ended was taken")
	}
	if listening, _ := guard.press(again.Add(listenDelay)); !listening || guard.deaf(again.Add(listenDelay)) {
		t.Fatal("the guard does not listen once keys stopped for its delay")
	}
}
