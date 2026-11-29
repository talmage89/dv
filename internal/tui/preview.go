package tui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

// The preview describes the selected branch beside or below the list. What
// the snapshot and the latest statuses say shows at once; the commits, files
// and command output come from the pool in the background, a beat after the
// cursor stops, and are kept by commit, so moving through the list never
// waits on git.

// previewLayout is where the preview sits.
type previewLayout int

const (
	layoutOff     previewLayout = iota
	layoutRight                 // right of the list
	layoutBelow                 // below the list
	layoutCompact               // three detail lines under the list
)

// Terminal widths, in columns, that decide the preview's layout.
const (
	rightFrom      = 110 // auto puts the preview right of the list
	belowFrom      = 72  // auto puts it below the list, and compact under this
	rightAtLeast   = 94  // the right layout needs this much, or goes below
	belowAtLeast   = 60  // the below layout needs this much, or goes compact
	twoColumnsFrom = 96  // the preview below the list splits into two columns
)

// resolveLayout is where the previewLayout setting puts the preview in a
// terminal width columns wide.
func resolveLayout(setting string, width int) previewLayout {
	layout := layoutRight
	switch setting {
	case "off":
		return layoutOff
	case "below":
		layout = layoutBelow
	case "right":
	default:
		switch {
		case width < belowFrom:
			layout = layoutCompact
		case width < rightFrom:
			layout = layoutBelow
		}
	}
	if layout == layoutRight && width < rightAtLeast {
		layout = layoutBelow
	}
	if layout == layoutBelow && width < belowAtLeast {
		layout = layoutCompact
	}
	return layout
}

// previewCaps cap how many lines the long sections list. The preview takes
// the first caps whose sections fit its height.
type previewCaps struct{ commits, files, command int }

var previewCapSteps = []previewCaps{{8, 8, 6}, {5, 4, 4}, {3, 3, 3}}

// previewCommitsRead is how many commits a preview reads: as many as the
// loosest caps show.
var previewCommitsRead = previewCapSteps[0].commits

const (
	// previewDelay is how long the cursor rests before the preview reads git.
	previewDelay = 120 * time.Millisecond
	// previewGitTimeout and previewCommandTimeout bound one preview's reads.
	previewGitTimeout     = 10 * time.Second
	previewCommandTimeout = 5 * time.Second
	// previewCacheSize bounds the previews kept; past it all but the wanted
	// one are dropped.
	previewCacheSize = 256
)

// shownSections are the preview's sections that the previewSections setting
// turns on.
type shownSections struct {
	status, sessions, commits, files, command bool
}

func shownSectionsOf(cfg *config.Config) shownSections {
	on := cfg.List(config.KeyPreviewSections)
	return shownSections{
		status:   slices.Contains(on, "status"),
		sessions: slices.Contains(on, "sessions"),
		commits:  slices.Contains(on, "commits"),
		files:    slices.Contains(on, "files"),
		command:  slices.Contains(on, "command"),
	}
}

// readGit reports whether any of the sections shown is read from git in the
// background.
func (shown shownSections) readGit() bool {
	return shown.commits || shown.files || shown.command
}

// previewKey is what one preview's background data depends on: the branch at
// a commit, where it is checked out, how it stands against the base, and what
// the settings ask for.
type previewKey struct {
	branch, commit, worktree string
	baseAhead, baseBehind    int
	sections                 shownSections
	command                  string
}

// previewData is what the pool read for one preview key. A section the
// settings turn off is left empty.
type previewData struct {
	commits    []pool.Commit
	commitsErr error
	files      []pool.FileChange
	filesErr   error
	output     []string
	outputErr  error
}

// previewState follows the selection: the preview it wants, the reads in
// flight, and the previews read so far.
type previewState struct {
	wanted  previewKey
	due     int // numbers the waits for the cursor to rest
	loading map[previewKey]bool
	cache   map[previewKey]*previewData
}

func newPreviewState() previewState {
	return previewState{loading: map[previewKey]bool{}, cache: map[previewKey]*previewData{}}
}

// previewDueMsg says the cursor may have rested: the wait numbered due ended.
type previewDueMsg struct{ due int }

// previewLoadedMsg carries what the pool read for a preview.
type previewLoadedMsg struct {
	key  previewKey
	data *previewData
}

// wantedPreview is the key of the selected branch's preview, when the
// preview shows one and it needs anything read in the background.
func (h *homeScreen) wantedPreview(a *App) (previewKey, bool) {
	layout := resolveLayout(a.cfg.String(config.KeyPreviewLayout), a.w)
	if h.jumping || layout == layoutOff || layout == layoutCompact {
		return previewKey{}, false
	}
	shown := shownSectionsOf(a.cfg)
	selected, ok := h.selected(a)
	if !ok || selected.branch == nil || !shown.readGit() {
		return previewKey{}, false
	}
	branch := selected.branch
	return previewKey{
		branch:     branch.Name,
		commit:     branch.Commit,
		worktree:   branch.Worktree,
		baseAhead:  branch.BaseAhead,
		baseBehind: branch.BaseBehind,
		sections:   shown,
		command:    a.cfg.String(config.KeyPreviewCommand),
	}, true
}

// followSelection starts a wait for the cursor to rest when the selection
// wants a preview that has not been read.
func (h *homeScreen) followSelection(a *App) tea.Cmd {
	key, ok := h.wantedPreview(a)
	if key == h.preview.wanted {
		return nil
	}
	h.preview.wanted = key
	if !ok || h.preview.cache[key] != nil {
		return nil
	}
	h.preview.due++
	due := h.preview.due
	return a.bound(tea.Tick(previewDelay, func(time.Time) tea.Msg { return previewDueMsg{due: due} }))
}

// previewDue reads the wanted preview once the cursor has rested on it.
func (h *homeScreen) previewDue(a *App, msg previewDueMsg) tea.Cmd {
	key := h.preview.wanted
	if msg.due != h.preview.due || h.preview.cache[key] != nil || h.preview.loading[key] {
		return nil
	}
	h.preview.loading[key] = true
	return a.bound(loadPreview(a.background, a.repo, key))
}

// loaded keeps a preview the pool read. A full cache is cleared, all but the
// wanted preview: once its key is wanted, nothing reads it again until the
// selection moves.
func (state *previewState) loaded(msg previewLoadedMsg) {
	delete(state.loading, msg.key)
	if len(state.cache) >= previewCacheSize {
		wanted, read := state.cache[state.wanted]
		clear(state.cache)
		if read {
			state.cache[state.wanted] = wanted
		}
	}
	state.cache[msg.key] = msg.data
}

// loadPreview reads, in the background, what key's sections need.
func loadPreview(ctx context.Context, repo *pool.Repo, key previewKey) tea.Cmd {
	return func() tea.Msg {
		gitCtx, cancel := context.WithTimeout(ctx, previewGitTimeout)
		defer cancel()
		data := &previewData{}
		var reads sync.WaitGroup
		if key.sections.commits {
			reads.Go(func() {
				data.commits, data.commitsErr = repo.CommitsAhead(gitCtx, key.commit, previewCommitsRead)
			})
		}
		if key.sections.files {
			reads.Go(func() { data.files, data.filesErr = repo.FilesChanged(gitCtx, key.commit) })
		}
		if key.sections.command {
			reads.Go(func() {
				commandCtx, cancel := context.WithTimeout(ctx, previewCommandTimeout)
				defer cancel()
				output, err := repo.PreviewOutput(commandCtx, key.command, key.worktree, key.branch)
				data.output, data.outputErr = displayLines(output), err
			})
		}
		reads.Wait()
		return previewLoadedMsg{key: key, data: data}
	}
}

// displayLines splits a command's output into lines to draw, keeping its
// colors and dropping every other control sequence.
func displayLines(output []byte) []string {
	var buffer outBuf
	buffer.write(output)
	lines := buffer.all()
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
