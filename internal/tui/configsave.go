package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

// placeLines are the jump places as the jump setting's lines hold them.
func placeLines(places []config.JumpPlace) []string {
	lines := make([]string, len(places))
	for i, place := range places {
		lines[i] = place.String()
	}
	return lines
}

// saveJumpPlaces writes the jump places, one per line, to the context's
// file. With none left, jump offers its default places again.
func (s *configScreen) saveJumpPlaces(a *App, lines []string, toast string) tea.Cmd {
	lines = slices.DeleteFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" })
	file := a.repo.Context.File()
	if len(lines) == 0 {
		return s.write(a, toast+"; jump offers its default places again", func(ctx context.Context) error {
			return config.Unset(ctx, file, config.KeyJump)
		})
	}
	value := strings.Join(lines, "\n")
	return s.write(a, toast, func(ctx context.Context) error { return config.Set(ctx, file, config.KeyJump, value) })
}

// toggleSection turns a preview section on or off. The preview keeps one
// at least.
func (s *configScreen) toggleSection(a *App, row configRow) tea.Cmd {
	if s.setByEnvironment(a, config.KeyPreviewSections) {
		return nil
	}
	sections := a.cfg.List(config.KeyPreviewSections)
	if slices.Contains(sections, row.section) {
		sections = slices.DeleteFunc(sections, func(section string) bool { return section == row.section })
	} else {
		sections = append(sections, row.section)
	}
	if len(sections) == 0 {
		a.notify(levelWarn, "The preview keeps one section at least; set its layout to off to hide it.")
		return nil
	}
	return s.save(a, config.KeyPreviewSections, strings.Join(sections, ","))
}

// reset removes a row's value from the file it came from, so the value for
// all contexts or the default applies again; on a jump place, it removes
// that place.
func (s *configScreen) reset(a *App, row configRow) tea.Cmd {
	key := row.key
	switch row.kind {
	case rowJumpPlace:
		places := placeLines(a.cfg.JumpPlaces())
		return s.saveJumpPlaces(a, slices.Delete(places, row.place, row.place+1), "Removed the jump place")
	case rowPreviewSection:
		if row.editsCommand() {
			key = config.KeyPreviewCommand
		}
	case rowSetting:
		if key == config.KeyMain {
			return nil
		}
	default:
		return nil
	}
	file, stored, err := s.storedIn(a, a.cfg.Get(key).Source)
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	if !stored {
		return nil
	}
	spec, _ := config.SpecFor(key)
	return s.write(a, "Reset "+spec.Label, func(ctx context.Context) error { return config.Unset(ctx, file, key) })
}

// setByEnvironment says so when key's value comes from an environment
// variable, which no file can change.
func (s *configScreen) setByEnvironment(a *App, key config.Key) bool {
	value := a.cfg.Get(key)
	if value.Source != config.SourceEnv {
		return false
	}
	a.notify(levelWarn, "Set by $"+value.EnvVar+" in your environment; change it there.")
	return true
}

// save writes key to the file its shown value came from, so editing a
// context's override changes the override; a value no file holds goes to
// the file the setting's scope names.
func (s *configScreen) save(a *App, key config.Key, value string) tea.Cmd {
	file, stored, err := s.storedIn(a, a.cfg.Get(key).Source)
	if err == nil && !stored {
		file, err = a.repo.Context.FileFor(key)
	}
	if err != nil {
		a.notify(levelError, err.Error())
		return nil
	}
	spec, _ := config.SpecFor(key)
	return s.write(a, "Saved "+spec.Label, func(ctx context.Context) error { return config.Set(ctx, file, key, value) })
}

// storedIn returns the settings file a value with this source was read
// from, and false for a value no file holds.
func (s *configScreen) storedIn(a *App, source config.Source) (config.File, bool, error) {
	switch source {
	case config.SourceContext:
		return a.repo.Context.File(), true, nil
	case config.SourceShared:
		file, err := config.SharedFile()
		return file, err == nil, err
	default:
		return config.File{}, false, nil
	}
}

// configSavedMsg is a settings change written for a context, with the
// context opened again so it takes effect.
type configSavedMsg struct {
	context config.Context
	repo    *pool.Repo
	snap    *pool.Snapshot
	toast   string
	err     error
}

// write changes a settings file in the background, then opens the context
// again so the change takes effect at once.
func (s *configScreen) write(a *App, toast string, change func(ctx context.Context) error) tea.Cmd {
	ctx, dvContext := a.ctx, a.repo.Context
	return func() tea.Msg {
		if err := change(ctx); err != nil {
			return configSavedMsg{context: dvContext, err: err}
		}
		repo, err := pool.Open(ctx, dvContext)
		if err != nil {
			return configSavedMsg{context: dvContext, err: fmt.Errorf("saved, but the context no longer opens: %w", err)}
		}
		snap, err := repo.Snapshot(ctx)
		return configSavedMsg{context: dvContext, repo: repo, snap: snap, toast: toast, err: err}
	}
}

// takeSettings applies a settings change written in the background,
// whichever screen is open by then. Once its context has closed, the change
// is written all the same, and only said.
func (a *App) takeSettings(msg configSavedMsg) tea.Cmd {
	if msg.err != nil {
		a.notify(levelError, msg.err.Error())
		return nil
	}
	if !a.inContext() || a.repo.Name() != msg.context.Name() {
		a.notify(levelInfo, msg.toast)
		return nil
	}
	a.cfg, a.repo, a.refsResolved = msg.repo.Config, msg.repo, false
	a.replaceSnapshot(msg.snap)
	a.notify(levelInfo, msg.toast)
	return tea.Batch(a.loadSessions(), a.refreshStatuses(nil), a.startAnimation(), a.measureNearness())
}
