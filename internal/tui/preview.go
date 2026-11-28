package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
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

const (
	// previewDelay is how long the cursor rests before the preview reads git.
	previewDelay = 120 * time.Millisecond
	// previewGitTimeout and previewCommandTimeout bound one preview's reads.
	previewGitTimeout     = 10 * time.Second
	previewCommandTimeout = 5 * time.Second
	// previewCacheSize bounds the previews kept; past it they are all dropped.
	previewCacheSize = 256
)

// previewKey is what one preview's background data depends on: the branch at
// a commit, where it is checked out, how it stands against the base, and what
// the settings ask for.
type previewKey struct {
	branch, commit, worktree string
	baseAhead, baseBehind    int
	sections, command        string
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

// previewKey is the key of the selected branch's preview, when the preview
// shows one and it needs anything read in the background.
func (h *homeScreen) previewKey(a *App) (previewKey, bool) {
	layout := resolveLayout(a.cfg.String(config.KeyPreviewLayout), a.w)
	if h.jumping || layout == layoutOff || layout == layoutCompact {
		return previewKey{}, false
	}
	sections := a.cfg.List(config.KeyPreviewSections)
	readsGit := slices.Contains(sections, "commits") || slices.Contains(sections, "files") || slices.Contains(sections, "command")
	selected, ok := h.selected(a)
	if !ok || selected.b == nil || !readsGit {
		return previewKey{}, false
	}
	b := selected.b
	return previewKey{
		branch:     b.Name,
		commit:     b.Commit,
		worktree:   b.Worktree,
		baseAhead:  b.BaseAhead,
		baseBehind: b.BaseBehind,
		sections:   strings.Join(sections, ","),
		command:    a.cfg.String(config.KeyPreviewCommand),
	}, true
}

// followSelection starts a wait for the cursor to rest when the selection
// wants a preview that has not been read.
func (h *homeScreen) followSelection(a *App) tea.Cmd {
	key, ok := h.previewKey(a)
	if key == h.preview.wanted {
		return nil
	}
	h.preview.wanted = key
	if !ok || h.preview.cache[key] != nil {
		return nil
	}
	h.preview.due++
	due := h.preview.due
	return tea.Tick(previewDelay, func(time.Time) tea.Msg { return previewDueMsg{due: due} })
}

// previewDue reads the wanted preview once the cursor has rested on it.
func (h *homeScreen) previewDue(a *App, msg previewDueMsg) tea.Cmd {
	key := h.preview.wanted
	if msg.due != h.preview.due || h.preview.cache[key] != nil || h.preview.loading[key] {
		return nil
	}
	h.preview.loading[key] = true
	return loadPreview(a.ctx, a.repo, key)
}

// loaded keeps a preview the pool read.
func (state *previewState) loaded(msg previewLoadedMsg) {
	delete(state.loading, msg.key)
	if len(state.cache) >= previewCacheSize {
		clear(state.cache)
	}
	state.cache[msg.key] = msg.data
}

// loadPreview reads, in the background, what key's sections need.
func loadPreview(ctx context.Context, repo *pool.Repo, key previewKey) tea.Cmd {
	sections := strings.Split(key.sections, ",")
	return func() tea.Msg {
		gitCtx, cancel := context.WithTimeout(ctx, previewGitTimeout)
		defer cancel()
		data := &previewData{}
		var reads sync.WaitGroup
		if slices.Contains(sections, "commits") {
			reads.Go(func() {
				data.commits, data.commitsErr = repo.CommitsAhead(gitCtx, key.commit, previewCapSteps[0].commits)
			})
		}
		if slices.Contains(sections, "files") {
			reads.Go(func() { data.files, data.filesErr = repo.FilesChanged(gitCtx, key.commit) })
		}
		if slices.Contains(sections, "command") {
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

// --- drawing -------------------------------------------------------------------

// previewSections are the preview's parts, each a run of lines.
type previewSections struct {
	head, status, sessions, commits, files, command []string
}

// previewLines draws the preview in w×h cells, shortening its long sections
// until they fit. Two columns put the branch's state on the left and its
// commits, files and command output on the right.
func (h *homeScreen) previewLines(a *App, rows []row, w, ht int, twoColumns bool) []string {
	if h.jumping {
		return limitLines(jumpPreview(a), ht)
	}
	if h.cursor >= len(rows) {
		return nil
	}
	selected := rows[h.cursor]
	if twoColumns {
		const gap = 4
		leftW := (w - gap) / 2
		var left, right []string
		for _, caps := range previewCapSteps {
			parts := h.sections(a, selected, leftW, caps)
			left = stack(append(parts.head, parts.status...), parts.sessions)
			right = stack(parts.commits, parts.files, parts.command)
			if len(right) <= ht {
				break
			}
		}
		left, right = limitLines(left, ht), limitLines(right, ht)
		lines := make([]string, ht)
		for i := range lines {
			lines[i] = pad(at(left, i), leftW) + strings.Repeat(" ", gap) + pad(at(right, i), w-leftW-gap)
		}
		return lines
	}
	var lines []string
	for _, caps := range previewCapSteps {
		parts := h.sections(a, selected, w, caps)
		lines = stack(append(parts.head, parts.status...), parts.sessions, parts.commits, parts.files, parts.command)
		if len(lines) <= ht {
			break
		}
	}
	return limitLines(lines, ht)
}

// stack joins groups of lines with a blank line between each two, skipping
// empty groups.
func stack(groups ...[]string) []string {
	var lines []string
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, group...)
	}
	return lines
}

// limitLines keeps what fits in h lines, ending in an ellipsis when it cut.
func limitLines(lines []string, h int) []string {
	if len(lines) <= h {
		return lines
	}
	if h <= 0 {
		return nil
	}
	return append(slices.Clone(lines[:h-1]), stMuted.Render("  …"))
}

// sections draws each of the preview's sections w cells wide, the long ones
// shortened to caps.
func (h *homeScreen) sections(a *App, r row, w int, caps previewCaps) previewSections {
	if r.kind == rowRemote {
		target := "a free worktree"
		if slot, free := a.snap.NextFreeSlot(a.statuses, a.sessions); free {
			target = slot.Name
		}
		return previewSections{
			head: []string{stBold.Render(r.name)},
			status: []string{
				stMuted.Render("not a local branch"),
				stMuted.Render(keys.Key(keymap.HomeOpen)+" fetches it from origin and checks it out into ") + target + stMuted.Render("."),
			},
		}
	}
	on := a.cfg.List(config.KeyPreviewSections)
	var data *previewData
	if key, ok := h.previewKey(a); ok {
		data = h.preview.cache[key]
	}
	b := r.b
	parts := previewSections{head: []string{stBold.Render(b.Name)}}
	if slices.Contains(on, "status") {
		parts.status = statusSection(a, r)
	}
	if slices.Contains(on, "sessions") && b.Worktree != "" {
		parts.sessions = sessionsSection(a.sessions[b.Worktree])
	}
	if slices.Contains(on, "commits") {
		parts.commits = commitsSection(a, b, data, w, caps.commits)
	}
	if slices.Contains(on, "files") {
		parts.files = filesSection(a, b, data, w, caps.files)
	}
	if slices.Contains(on, "command") {
		parts.command = commandSection(a, data, w, caps.command)
	}
	return parts
}

// statusSection says where the branch is, whether it has changes, how it
// stands with origin and the base, and when it was last active.
func statusSection(a *App, r row) []string {
	b := r.b
	var where []string
	switch r.kind {
	case rowCheckedOut:
		where = append(where, filepath.Base(b.Worktree), worktreeState(a, b.Worktree))
	case rowParked:
		where = append(where, stMuted.Render("parked, not checked out"))
	default:
		where = append(where, stMuted.Render("not checked out"))
	}
	where = append(where, upstreamState(b))
	lines := []string{strings.Join(where, stMuted.Render(" · "))}

	var standing []string
	if b.HasBase {
		standing = append(standing, aheadCount(b.BaseAhead)+stMuted.Render(" ahead, "+fmt.Sprintf("%d behind %s", b.BaseBehind, shortRef(a.repo.Base))))
	}
	if t := clock(b.LastActive); t != "" {
		standing = append(standing, stMuted.Render("active "+t))
	}
	if len(standing) > 0 {
		lines = append(lines, strings.Join(standing, stMuted.Render(" · ")))
	}
	return lines
}

// aheadCount is how many commits a branch has that the base does not, green
// when it has any.
func aheadCount(ahead int) string {
	if ahead == 0 {
		return stMuted.Render("0")
	}
	return stAdd.Render(fmt.Sprint(ahead))
}

// sessionsSection lists the agent sessions in the branch's worktree.
func sessionsSection(sessions []pool.Session) []string {
	if len(sessions) == 0 {
		return nil
	}
	lines := []string{stMuted.Render("sessions")}
	for _, session := range sessions {
		name := stMuted.Render("unnamed")
		if session.Name != "" {
			name = session.Name
		}
		line := "  " + stMuted.Render(pad(session.Runtime, max(8, width(session.Runtime)+1))) +
			pad(name, max(15, width(name)+1)) + activityStyle(session.Activity).Render(string(session.Activity))
		if session.WaitingFor != "" && session.Activity == pool.ActivityWaiting {
			line += stMuted.Render(" for " + session.WaitingFor)
		}
		if session.Background {
			line += stMuted.Render("  background")
		}
		lines = append(lines, line)
	}
	return lines
}

// pendingLine stands in for a section's lines while the pool reads them.
var pendingLine = stMuted.Render("  …")

// commitsSection lists the commits the branch has that the base does not,
// newest first, each with its hash and age.
func commitsSection(a *App, b *pool.Branch, data *previewData, w, limit int) []string {
	base := shortRef(a.repo.Base)
	if !b.HasBase {
		return []string{stMuted.Render("commits · " + a.repo.Base + " not found")}
	}
	lines := []string{stMuted.Render("commits · ") + aheadCount(b.BaseAhead) + stMuted.Render(" ahead of "+base)}
	switch {
	case b.BaseAhead == 0:
		return append(lines, stMuted.Render("  none; every commit is in "+base))
	case data == nil:
		return append(lines, pendingLine)
	case data.commitsErr != nil:
		return append(lines, stWarn.Render("  "+firstLine(data.commitsErr.Error())))
	}
	shown := data.commits[:min(len(data.commits), limit)]
	for _, commit := range shown {
		lines = append(lines, edges("  "+stHash.Render(commit.Hash)+" "+commit.Subject, stMuted.Render(ago(commit.Time)), w))
	}
	if more := b.BaseAhead - len(shown); more > 0 {
		lines = append(lines, stMuted.Render(fmt.Sprintf("  %d more", more)))
	}
	return lines
}

// filesSection lists the files the branch changes against its merge base
// with the base, each with its line counts and a git-style bar.
func filesSection(a *App, b *pool.Branch, data *previewData, w, limit int) []string {
	base := shortRef(a.repo.Base)
	switch {
	case !b.HasBase:
		return []string{stMuted.Render("files · " + a.repo.Base + " not found")}
	case b.BaseAhead == 0:
		return []string{stMuted.Render("files · none changed against " + base)}
	case data == nil:
		return []string{stMuted.Render("files"), pendingLine}
	case data.filesErr != nil:
		return []string{stMuted.Render("files"), stWarn.Render("  " + firstLine(data.filesErr.Error()))}
	case len(data.files) == 0:
		return []string{stMuted.Render("files · none changed against " + base)}
	}
	added, removed, peak := 0, 0, 1
	addedW, removedW := 0, 0
	for _, file := range data.files {
		added += file.Added
		removed += file.Removed
		peak = max(peak, file.Added+file.Removed)
		addedW = max(addedW, len(fmt.Sprintf("+%d", file.Added)))
		removedW = max(removedW, width(fmt.Sprintf("−%d", file.Removed)))
	}
	lines := []string{stMuted.Render(fmt.Sprintf("files · %d changed against %s  ", len(data.files), base)) +
		stAdd.Render(fmt.Sprintf("+%d", added)) + stDel.Render(fmt.Sprintf(" −%d", removed))}
	barW := 0
	switch {
	case w >= 64:
		barW = 10
	case w >= 46:
		barW = 6
	}
	shown := data.files[:min(len(data.files), limit)]
	for _, file := range shown {
		stat := lineCounts(file, addedW, removedW) + changeBar(file, peak, barW)
		path := tailTruncate(file.Path, w-width(stat)-3)
		lines = append(lines, edges("  "+path, stat, w))
	}
	if more := len(data.files) - len(shown); more > 0 {
		lines = append(lines, stMuted.Render(fmt.Sprintf("  %d more", more)))
	}
	return lines
}

// lineCounts is a file's lines added and removed, right-aligned in columns
// addedW and removedW wide.
func lineCounts(file pool.FileChange, addedW, removedW int) string {
	if file.Binary {
		return stMuted.Render(fmt.Sprintf("%*s", addedW+1+removedW, "binary"))
	}
	addedText := fmt.Sprintf("+%d", file.Added)
	removedText := fmt.Sprintf("−%d", file.Removed)
	return stAdd.Render(strings.Repeat(" ", addedW-len(addedText))+addedText) + " " +
		stDel.Render(strings.Repeat(" ", removedW-width(removedText))+removedText)
}

// changeBar is git's bar of pluses and minuses for a file, scaled so the
// most changed file fills barW cells; none when barW is 0.
func changeBar(file pool.FileChange, peak, barW int) string {
	if barW == 0 {
		return ""
	}
	plus := rounded(file.Added*barW, peak)
	minus := rounded(file.Removed*barW, peak)
	if file.Added > 0 && plus == 0 {
		plus = 1
	}
	if file.Removed > 0 && minus == 0 {
		minus = 1
	}
	if plus+minus > barW {
		if plus >= minus {
			plus = barW - minus
		} else {
			minus = barW - plus
		}
	}
	return "  " + stAdd.Render(strings.Repeat("+", plus)) + stDel.Render(strings.Repeat("-", minus)) + strings.Repeat(" ", barW-plus-minus)
}

// rounded is numerator/denominator rounded to the nearest whole number.
func rounded(numerator, denominator int) int {
	return (2*numerator + denominator) / (2 * denominator)
}

// commandSection is the preview command and what it printed.
func commandSection(a *App, data *previewData, w, limit int) []string {
	lines := []string{stMuted.Render("$ " + a.cfg.String(config.KeyPreviewCommand))}
	if data == nil {
		return append(lines, pendingLine)
	}
	for _, line := range data.output[:min(len(data.output), limit)] {
		lines = append(lines, "  "+truncate(line, w-2))
	}
	switch {
	case data.outputErr != nil:
		lines = append(lines, stWarn.Render("  "+firstLine(data.outputErr.Error())))
	case len(data.output) == 0:
		lines = append(lines, stMuted.Render("  no output"))
	}
	return lines
}

// edges puts left at the start of a w-cell line and right at its end,
// cutting left to make room.
func edges(left, right string, w int) string {
	return pad(left, w-width(right)-1) + " " + right
}

// tailTruncate cuts a path to w cells from the left, keeping its end, which
// names the file.
func tailTruncate(path string, w int) string {
	if width(path) <= w {
		return path
	}
	if w <= 1 {
		return "…"
	}
	return ansi.TruncateLeft(path, width(path)-w+1, "…")
}
