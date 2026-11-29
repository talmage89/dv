package tui

import (
	"context"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// Jump mode offers the places config lists, each a worktree that meets a
// condition: the main worktree, or a free one detached at a ref. One key goes
// there, in either case.

// jumpKey answers a key in jump mode: a place's key goes there, the keys
// that escape, quit or jump leave jump mode, and help leaves it for help.
func (h *homeScreen) jumpKey(a *App, pressed string) tea.Cmd {
	for _, place := range a.cfg.JumpPlaces() {
		if keymap.IsPlace(pressed, place.Key) {
			h.jumping = false
			return jumpTo(a, place)
		}
	}
	for _, action := range keys.Bound(pressed, keymap.ScopeHome) {
		switch action {
		case keymap.HomeEscape, keymap.HomeQuit, keymap.HomeJump:
			h.jumping = false
			return nil
		case keymap.HomeHelp:
			h.jumping = false
			a.openHelp()
			return nil
		}
	}
	return nil
}

// jumpTo goes to place: dv exits into the main worktree at once, or into a
// free worktree once git has detached it at the place's ref.
func jumpTo(a *App, place config.JumpPlace) tea.Cmd {
	if place.Target == config.JumpToMain {
		return a.open(a.snap.Main.Path)
	}
	if a.refuseWithoutShellIntegration() {
		return nil
	}
	ref, repo := placeRef(a, place), a.repo
	nearness := a.nearnessToRef(ref)
	if _, free := a.snap.NextFreeSlot(a.statuses, a.sessions, nearness); !free {
		a.notify(levelError, friendly(pool.ErrNoFreeSlot).Error())
		return nil
	}
	open := step{
		verb: "opening",
		work: func(ctx context.Context) opResult {
			path, err := repo.Fresh(ctx, ref, nearness)
			if err != nil {
				return opResult{err: friendly(err)}
			}
			return opResult{cd: path, touched: []string{path}, toast: "Opened " + filepath.Base(path) + ", detached at " + ref}
		},
	}
	return a.runOp(action{label: "opening a free worktree at " + ref, steps: []step{open}})
}

// placeRef is the ref a free worktree is detached at for place.
func placeRef(a *App, place config.JumpPlace) string {
	if place.Target == config.JumpToBase {
		return a.repo.Base
	}
	return string(place.Target)
}

// placeLanding says where place would land: the main worktree, or the free
// worktree the next jump to a ref takes.
func placeLanding(a *App, place config.JumpPlace) string {
	if place.Target == config.JumpToMain {
		return "the main worktree, " + tildify(a.snap.Main.Path, a.home)
	}
	ref := placeRef(a, place)
	if slot, free := a.snap.NextFreeSlot(a.statuses, a.sessions, a.nearnessToRef(ref)); free {
		return slot.Name + ", a free worktree, detached at " + ref
	}
	return "no free worktree for " + ref
}

// rankPlace is every jump place's hint rank: places drop before the way out
// does, which never drops.
const rankPlace = 1

// jumpHints list the places.
func (h *homeScreen) jumpHints(a *App) []rankedHint {
	ranked := []rankedHint{{hint{"", "jump to"}, rankNever}}
	for _, place := range a.cfg.JumpPlaces() {
		ranked = append(ranked, rankedHint{hint{place.Key, place.Label}, rankPlace})
	}
	return append(ranked, rankedHint{hint{keys.Key(keymap.HomeEscape), "cancel"}, rankNever})
}

// placeLabelColumn is the narrowest the jump preview's column of labels gets.
const placeLabelColumn = 9

// jumpPreview shows where each place would land.
func jumpPreview(a *App) []string {
	places := a.cfg.JumpPlaces()
	labelW := placeLabelColumn
	for _, place := range places {
		labelW = max(labelW, width(place.Label)+1)
	}
	lines := []string{stBold.Render("jump to")}
	for _, place := range places {
		lines = append(lines, "  "+stBold.Render(place.Key)+"  "+pad(place.Label, labelW)+stMuted.Render(placeLanding(a, place)))
	}
	return append(lines, "", stMuted.Render("press a key to go there; "+keys.Key(keymap.HomeEscape)+" goes back"))
}

// placesList names each place by its key and label, as "e empty, m main".
func placesList(places []config.JumpPlace) string {
	named := make([]string, len(places))
	for i, place := range places {
		named[i] = place.Key + " " + place.Label
	}
	return strings.Join(named, ", ")
}
