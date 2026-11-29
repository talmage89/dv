package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// Drawing the preview: its sections, shortened to fit the room the layout
// gives it.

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
	if h.displacedFrom != "" {
		return limitLines(h.displacedNote("", w), ht)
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
func (h *homeScreen) sections(a *App, selected row, w int, caps previewCaps) previewSections {
	if selected.kind == rowRemote {
		target := "a free worktree"
		// A branch only on origin has no commit to measure yet.
		if slot, free := a.snap.NextFreeSlot(a.statuses, a.sessions, nil); free {
			target = slot.Name
		}
		return previewSections{
			head: []string{stBold.Render(selected.name)},
			status: []string{
				stMuted.Render("not a local branch"),
				stMuted.Render(keys.Key(keymap.HomeOpen)+" fetches it from origin and checks it out into ") + target + stMuted.Render("."),
			},
		}
	}
	shown := shownSectionsOf(a.cfg)
	var data *previewData
	if key, ok := h.wantedPreview(a); ok {
		data = h.preview.cache[key]
	}
	branch := selected.branch
	parts := previewSections{head: []string{stBold.Render(branch.Name)}}
	if shown.status {
		parts.status = statusSection(a, selected)
	}
	if shown.sessions && branch.Worktree != "" {
		parts.sessions = sessionsSection(a.sessions[branch.Worktree])
	}
	if shown.commits {
		parts.commits = commitsSection(a, branch, data, w, caps.commits)
	}
	if shown.files {
		parts.files = filesSection(a, branch, data, w, caps.files)
	}
	if shown.command {
		parts.command = commandSection(a, data, w, caps.command)
	}
	return parts
}

// statusSection says where the branch is, whether it has changes, how it
// stands with origin and the base, and when it was last active.
func statusSection(a *App, selected row) []string {
	branch := selected.branch
	var where []string
	switch selected.kind {
	case rowCheckedOut:
		where = append(where, filepath.Base(branch.Worktree), worktreeState(a, branch.Worktree))
	case rowParked:
		where = append(where, stMuted.Render("parked, not checked out"))
	default:
		where = append(where, stMuted.Render("not checked out"))
	}
	where = append(where, upstreamState(branch))
	lines := []string{strings.Join(where, stMuted.Render(" · "))}

	var standing []string
	if branch.HasBase {
		standing = append(standing, aheadCount(branch.BaseAhead)+stMuted.Render(fmt.Sprintf(" ahead, %d behind %s", branch.BaseBehind, shortRef(a.repo.Base))))
	}
	if active := clock(branch.LastActive); active != "" {
		standing = append(standing, stMuted.Render("active "+active))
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

// The columns the sessions section lines its sessions up in, unless a
// longer runtime or name pushes them out.
const (
	sessionRuntimeColumn = 8
	sessionNameColumn    = 15
)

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
		line := "  " + stMuted.Render(pad(session.Runtime, max(sessionRuntimeColumn, width(session.Runtime)+1))) +
			pad(name, max(sessionNameColumn, width(name)+1)) + activityStyle(session.Activity).Render(string(session.Activity))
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

// historyOf is the history part of a preview's data, nil while it is read.
func historyOf(data *previewData) *previewHistory {
	if data == nil {
		return nil
	}
	return data.history
}

// outputOf is the command part of a preview's data, nil while it runs.
func outputOf(data *previewData) *previewOutput {
	if data == nil {
		return nil
	}
	return data.output
}

// aheadOfBase is how many commits branch has that the base does not: as the
// snapshot measured it, or, for a branch it did not measure, as the
// preview's history counted it. pending is set while that is still read,
// and failed says why it could not be counted.
func aheadOfBase(branch *pool.Branch, history *previewHistory) (ahead int, pending bool, failed error) {
	switch {
	case branch.HasBase:
		return branch.BaseAhead, false, nil
	case history == nil:
		return 0, true, nil
	}
	return history.ahead, false, history.aheadErr
}

// commitsSection lists the commits the branch has that the base does not,
// newest first, each with its hash and age.
func commitsSection(a *App, branch *pool.Branch, data *previewData, w, limit int) []string {
	base := shortRef(a.repo.Base)
	history := historyOf(data)
	ahead, pending, failed := aheadOfBase(branch, history)
	switch {
	case pending:
		return []string{stMuted.Render("commits"), pendingLine}
	case failed != nil:
		return []string{stMuted.Render("commits · " + firstLine(failed.Error()))}
	}
	lines := []string{stMuted.Render("commits · ") + aheadCount(ahead) + stMuted.Render(" ahead of "+base)}
	switch {
	case ahead == 0:
		return append(lines, stMuted.Render("  none; every commit is in "+base))
	case history == nil:
		return append(lines, pendingLine)
	case history.commitsErr != nil:
		return append(lines, stWarn.Render("  "+firstLine(history.commitsErr.Error())))
	}
	shown := history.commits[:min(len(history.commits), limit)]
	for _, commit := range shown {
		lines = append(lines, edges("  "+stHash.Render(commit.Hash)+" "+commit.Subject, stMuted.Render(ago(commit.Time)), w))
	}
	if more := ahead - len(shown); more > 0 {
		lines = append(lines, stMuted.Render(fmt.Sprintf("  %d more", more)))
	}
	return lines
}

// filesSection lists the files the branch changes against its merge base
// with the base, each with its line counts and a git-style bar.
func filesSection(a *App, branch *pool.Branch, data *previewData, w, limit int) []string {
	base := shortRef(a.repo.Base)
	history := historyOf(data)
	ahead, pending, failed := aheadOfBase(branch, history)
	switch {
	case pending:
		return []string{stMuted.Render("files"), pendingLine}
	case failed != nil:
		return []string{stMuted.Render("files · " + firstLine(failed.Error()))}
	case ahead == 0:
		return []string{stMuted.Render("files · none changed against " + base)}
	case history == nil:
		return []string{stMuted.Render("files"), pendingLine}
	case history.filesErr != nil:
		return []string{stMuted.Render("files"), stWarn.Render("  " + firstLine(history.filesErr.Error()))}
	case len(history.files) == 0:
		return []string{stMuted.Render("files · none changed against " + base)}
	}
	added, removed, peak := 0, 0, 1
	addedW, removedW := 0, 0
	for _, file := range history.files {
		added += file.Added
		removed += file.Removed
		peak = max(peak, file.Added+file.Removed)
		addedW = max(addedW, len(fmt.Sprintf("+%d", file.Added)))
		removedW = max(removedW, width(fmt.Sprintf("−%d", file.Removed)))
	}
	lines := []string{stMuted.Render(fmt.Sprintf("files · %d changed against %s  ", len(history.files), base)) +
		stAdd.Render(fmt.Sprintf("+%d", added)) + stDel.Render(fmt.Sprintf(" −%d", removed))}
	barW := 0
	switch {
	case w >= wideBarFrom:
		barW = wideBar
	case w >= narrowBarFrom:
		barW = narrowBar
	}
	shown := history.files[:min(len(history.files), limit)]
	for _, file := range shown {
		stat := lineCounts(file, addedW, removedW) + changeBar(file, peak, barW)
		path := tailTruncate(file.Path, w-width(stat)-3)
		lines = append(lines, edges("  "+path, stat, w))
	}
	if more := len(history.files) - len(shown); more > 0 {
		lines = append(lines, stMuted.Render(fmt.Sprintf("  %d more", more)))
	}
	return lines
}

// How wide the files section draws git's bar of pluses and minuses: wide
// from one width, narrow from a smaller one, and not at all below that.
const (
	wideBarFrom   = 64
	wideBar       = 10
	narrowBarFrom = 46
	narrowBar     = 6
)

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
	output := outputOf(data)
	if output == nil {
		return append(lines, pendingLine)
	}
	for _, line := range output.lines[:min(len(output.lines), limit)] {
		lines = append(lines, "  "+truncate(line, w-2))
	}
	switch {
	case output.err != nil:
		lines = append(lines, stWarn.Render("  "+firstLine(output.err.Error())))
	case len(output.lines) == 0:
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
