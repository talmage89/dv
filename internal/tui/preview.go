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

// readHistory reports whether the commits or files section is shown, which
// git's own reads fill, apart from the command's output.
func (shown shownSections) readHistory() bool { return shown.commits || shown.files }

// previewKey is what one preview's background data depends on: the branch at
// a commit, where it is checked out, how it stands against the base, and what
// the settings ask for. unmeasured is set for a branch the snapshot did not
// measure against the base, which the preview counts itself.
type previewKey struct {
	branch, commit, worktree string
	baseAhead, baseBehind    int
	unmeasured               bool
	sections                 shownSections
	command                  string
}

// previewData is what the pool read for one preview key, each part as it
// arrives: history from git, and the command's output, which never waits
// for the other. A part still being read, or one the settings turn off, is
// nil.
type previewData struct {
	history *previewHistory
	output  *previewOutput
}

// previewHistory is what git said of the branch's history against the base:
// how many commits it is ahead, for a branch the snapshot did not measure,
// and its commits and changed files, as far as the sections shown ask.
type previewHistory struct {
	ahead      int
	aheadErr   error
	commits    []pool.Commit
	commitsErr error
	files      []pool.FileChange
	filesErr   error
}

// previewOutput is what the preview command printed, and why it failed.
type previewOutput struct {
	lines []string
	err   error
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

// previewLoadedMsg carries one part of what the pool read for a preview:
// its history or its command's output.
type previewLoadedMsg struct {
	key     previewKey
	history *previewHistory
	output  *previewOutput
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
	if !ok || h.displacedFrom != "" || selected.branch == nil || !shown.readGit() {
		return previewKey{}, false
	}
	branch := selected.branch
	return previewKey{
		branch:     branch.Name,
		commit:     branch.Commit,
		worktree:   branch.Worktree,
		baseAhead:  branch.BaseAhead,
		baseBehind: branch.BaseBehind,
		unmeasured: !branch.HasBase,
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
	var reads []tea.Cmd
	for _, read := range loadPreview(a.background, a.repo, key) {
		reads = append(reads, a.bound(read))
	}
	return tea.Batch(reads...)
}

// loaded keeps a part of a preview the pool read. The preview stops loading
// once every part its sections ask for has come. A full cache is cleared,
// all but the wanted preview: once its key is wanted, nothing reads it again
// until the selection moves.
func (state *previewState) loaded(msg previewLoadedMsg) {
	data := state.cache[msg.key]
	if data == nil {
		if len(state.cache) >= previewCacheSize {
			wanted, read := state.cache[state.wanted]
			clear(state.cache)
			if read {
				state.cache[state.wanted] = wanted
			}
		}
		data = &previewData{}
		state.cache[msg.key] = data
	}
	if msg.history != nil {
		data.history = msg.history
	}
	if msg.output != nil {
		data.output = msg.output
	}
	historyRead := !msg.key.sections.readHistory() || data.history != nil
	outputRead := !msg.key.sections.command || data.output != nil
	if historyRead && outputRead {
		delete(state.loading, msg.key)
	}
}

// loadPreview is the background reads of what key's sections need: the
// history from git and the command's output each report on their own, so a
// slow command never holds back what git has answered.
func loadPreview(ctx context.Context, repo *pool.Repo, key previewKey) []tea.Cmd {
	var parts []tea.Cmd
	if key.sections.readHistory() {
		parts = append(parts, func() tea.Msg {
			return previewLoadedMsg{key: key, history: readHistory(ctx, repo, key)}
		})
	}
	if key.sections.command {
		parts = append(parts, func() tea.Msg {
			commandCtx, cancel := context.WithTimeout(ctx, previewCommandTimeout)
			defer cancel()
			output, err := repo.PreviewOutput(commandCtx, key.command, key.worktree, key.branch)
			return previewLoadedMsg{key: key, output: &previewOutput{lines: displayLines(output), err: err}}
		})
	}
	return parts
}

// readHistory reads what key's commits and files sections need, all at
// once.
func readHistory(ctx context.Context, repo *pool.Repo, key previewKey) *previewHistory {
	gitCtx, cancel := context.WithTimeout(ctx, previewGitTimeout)
	defer cancel()
	history := &previewHistory{ahead: key.baseAhead}
	var reads sync.WaitGroup
	if key.unmeasured {
		reads.Go(func() { history.ahead, history.aheadErr = repo.CommitsAheadOfBase(gitCtx, key.commit) })
	}
	if key.sections.commits {
		reads.Go(func() {
			history.commits, history.commitsErr = repo.CommitsAhead(gitCtx, key.commit, previewCommitsRead)
		})
	}
	if key.sections.files {
		reads.Go(func() { history.files, history.filesErr = repo.FilesChanged(gitCtx, key.commit) })
	}
	reads.Wait()
	return history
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
