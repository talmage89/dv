package tui

import (
	"testing"

	"github.com/talmage89/dv/internal/testrepo"
	"github.com/talmage89/dv/keymap"
)

// A checkout from home lands in the worktree its prediction showed, before
// the background measure of nearness comes in, when both choose the
// lowest-numbered free worktree, and after, when both choose the one whose
// HEAD is nearest the branch.
func TestACheckoutLandsWhereItsPredictionShowedIt(t *testing.T) {
	for _, measured := range []bool{false, true} {
		r := testrepo.New(t, 2)
		r.Git(r.Main, "checkout", "-q", "-b", "me/x", "origin/main")
		r.Write(r.Main, "x.txt", "x\n")
		r.Git(r.Main, "add", ".")
		r.Git(r.Main, "commit", "-qm", "x")
		r.Git(r.Main, "checkout", "-q", "main")
		r.Git(r.Slot(2), "checkout", "-q", "--detach", "me/x")
		want := r.Slot(1)
		a := newTestApp(t)
		if measured {
			a.Update(mustFind[nearnessMeasuredMsg](t, a.measureNearness()))
			want = r.Slot(2)
		}

		typeText(a, "me/x")
		cmd := press(a, keys.Key(keymap.HomeOpen))
		if predicted := a.snap.Branches["me/x"].Worktree; predicted != want {
			t.Fatalf("measured %v: the prediction put me/x in %s, want %s", measured, predicted, want)
		}
		finishAction(t, a, cmd)
		if a.cdTarget != want {
			t.Fatalf("measured %v: git checked me/x out into %s; the prediction said %s", measured, a.cdTarget, want)
		}
	}
}
