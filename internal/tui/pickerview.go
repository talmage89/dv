package tui

import (
	"errors"
	"fmt"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
	"github.com/talmage89/dv/keymap"
)

// The picker's columns, in cells.
const (
	pickerRowLead     = 3  // the marker and the two spaces after it
	pickerNameWidth   = 12 // the narrowest the names get
	pickerColumnGap   = 3  // after the name and after the pool directory
	pickerCountsWidth = 26 // as wide as the longest counts the list usually shows
	pickerAgeWidth    = 4  // when it was last opened, right-aligned; "never" takes one more
)

func (p *pickerScreen) view(a *App, w, h int) string {
	inner := w - 4
	settings := tildify(p.settingsIn, a.home)
	body := []string{spreadOrLeft(stMuted.Render("contexts, most recently opened first"), stMuted.Render(settings), inner), ""}
	if p.loadErr != nil {
		body = append(body, wrap(stErr.Render(p.loadErr.Error()), inner)...)
		body = append(body, "")
	}

	rows := p.rows()
	row := p.selected()
	nameWidth, poolWidth := pickerNameWidth, 0
	for _, listed := range rows {
		if listed.kind == rowContext || listed.kind == rowSettingUp {
			nameWidth = max(nameWidth, width(listed.name()))
			poolWidth = max(poolWidth, width(p.poolOf(a, listed)))
		}
	}
	nameWidth += pickerColumnGap
	poolWidth += pickerColumnGap
	showPool := inner >= pickerRowLead+nameWidth+poolWidth+pickerCountsWidth+width("never")

	for i, listed := range rows {
		if i > 0 && listed.group() != rows[i-1].group() {
			body = append(body, "")
		}
		marker := " "
		if i == p.cursor {
			marker = selMarker()
		}
		body = append(body, truncate(marker+"  "+p.rowText(a, listed, i == p.cursor, nameWidth, poolWidth, showPool, inner-pickerRowLead), inner))
	}

	body = append(body, "")
	for _, detail := range p.detail(a, row, inner-4) {
		body = append(body, "    "+detail)
	}
	if p.setUpFailure != "" {
		body = append(body, "")
		for _, line := range wrap("Set-up failed: "+config.TildifyWithin(p.setUpFailure, a.home), inner-4) {
			body = append(body, "    "+stErr.Render(line))
		}
	}
	return panel("", body, w, h, true)
}

// rowText is a row after its marker, w cells at most.
func (p *pickerScreen) rowText(a *App, row pickerRow, selected bool, nameWidth, poolWidth int, showPool bool, w int) string {
	emphasize := func(text string) string { return text }
	if selected {
		emphasize = rainbow
	}
	switch row.kind {
	case rowSetUpHere:
		offer := stMuted.Render("+ ") + emphasize("set up "+tildify(p.unregistered, a.home)+" as a context")
		// The note goes whole or not at all.
		if note := stMuted.Render("   not a context yet"); width(offer)+width(note) <= w {
			offer += note
		}
		return offer
	case rowCloneURL:
		return stMuted.Render("+ ") + emphasize("clone a repository from a URL")
	case rowSetUpOnDisk:
		return stMuted.Render("+ ") + emphasize("set up a clone already on disk")
	}

	text := emphasize(pad(row.name(), nameWidth))
	if row.kind == rowContext && row.listed.err != nil {
		return text + stErr.Render(row.listed.err.Error())
	}
	if showPool {
		text += stMuted.Render(pad(p.poolOf(a, row), poolWidth))
	}
	if verb, busy := a.rowVerb(row.name()); busy {
		return text + a.spinner.View() + " " + stMuted.Render(verb)
	}
	opened := ""
	if row.kind == rowContext {
		opened = ago(row.listed.opened)
		if opened == "" {
			opened = "never"
		}
	}
	age := stMuted.Render(fmt.Sprintf("%*s", pickerAgeWidth, opened))
	room := w - width(text) - width(age)
	return text + pad(p.countsOf(row, room), max(min(pickerCountsWidth, room), 0)) + age
}

// poolOf is the pool directory a context or set-up row shows.
func (p *pickerScreen) poolOf(a *App, row pickerRow) string {
	if row.kind == rowSettingUp {
		return tildify(row.planned.Root, a.home)
	}
	if row.listed.err != nil {
		return ""
	}
	return tildify(row.listed.registration.Root, a.home)
}

// countsOf is a context's counts, in the longest form that leaves a gap
// before the age in room cells: the counts shorten as the home screen's do,
// and go whole or not at all. Until its free worktrees are counted, it
// shows the checked-out count alone.
func (p *pickerScreen) countsOf(row pickerRow, room int) string {
	const gap = 1
	details, counted := p.details[row.name()]
	var forms []string
	switch {
	case !counted:
		return ""
	case errors.Is(details.countErr, pool.ErrCloneMissing):
		forms = []string{stWarn.Render("main clone missing"), stWarn.Render("clone missing")}
	case details.countErr != nil:
		return stErr.Render(details.countErr.Error())
	default:
		checkedOut := details.counts.CheckedOut
		free, freeCounted := p.free[row.name()]
		forms = []string{stMuted.Render(fmt.Sprintf("%d checked out", checkedOut)), stMuted.Render(fmt.Sprintf("%d out", checkedOut))}
		if freeCounted {
			forms = []string{
				stMuted.Render(fmt.Sprintf("%d checked out · %d free", checkedOut, free)),
				stMuted.Render(fmt.Sprintf("%d out · %d free", checkedOut, free)),
				stMuted.Render(fmt.Sprintf("%d free", free)),
			}
		}
	}
	for _, form := range forms {
		if width(form)+gap <= room {
			return form
		}
	}
	return ""
}

// detail is what the lines under the list say about the selected row,
// wrapped without splitting a word or a path that fits on a line.
func (p *pickerScreen) detail(a *App, row pickerRow, w int) []string {
	var lines []string
	add := func(text string) { lines = append(lines, wrap(text, w)...) }
	switch row.kind {
	case rowSetUpHere:
		add(stMuted.Render("This directory is a git clone that dv does not manage yet."))
		add(stMuted.Render("Enter shows the directories as they will be before anything changes."))
	case rowCloneURL:
		add(stMuted.Render("Clones into " + tildify(p.cloneInto(), a.home) + ", then sets the repository up as a context."))
	case rowSetUpOnDisk:
		add(stMuted.Render("Sets up a clone from anywhere on disk. dv shows the directories as they will be first."))
	case rowSettingUp:
		add(stMuted.Render("dv is setting " + row.name() + " up; " + keys.Key(keymap.PickerOpen) + " opens it once set-up finishes."))
	case rowContext:
		if row.listed.err != nil {
			add(stErr.Render(row.listed.err.Error()))
			add(stMuted.Render(keys.Key(keymap.PickerForget) + " forgets it, leaving its directories as they are."))
			break
		}
		registration := row.listed.registration
		details := p.details[row.name()]
		if errors.Is(details.countErr, pool.ErrCloneMissing) {
			add(stWarn.Render(cloneMissing(row.name(), registration.Main, a.home)))
			break
		}
		// The template and the base each go whole or not at all.
		about := stMuted.Render("main clone ") + tildify(registration.Main, a.home)
		for _, part := range [][2]string{{"template", details.templateName}, {"base", details.base}} {
			name, value := part[0], part[1]
			if more := stMuted.Render("  ·  "+name+" ") + value; value != "" && width(about)+width(more) <= w {
				about += more
			}
		}
		add(about)
		add(stMuted.Render("dv opens " + row.name() + " " + opensFrom(registration.OpensFrom(), a.home) + "."))
	}
	return lines
}

// opensFrom says where dv opens a context from, given the places
// config.Registration.OpensFrom lists: "from anywhere under ~/code/services",
// or "from ~/code/api, or from anywhere under ~/code/api-worktrees".
func opensFrom(places []string, home string) string {
	underPool := "from anywhere under " + tildify(places[len(places)-1], home)
	if len(places) == 1 {
		return underPool
	}
	return "from " + tildify(places[0], home) + ", or " + underPool
}

// renderPickerHeader is the header outside every context and over a
// context's home screen while the picker is open: a breadcrumb of the
// picker and the screens over it, with how many contexts the picker lists
// on the right.
func (a *App) renderPickerHeader(w int) string {
	title := stBold.Render("dv")
	for _, open := range a.stack[max(a.pickerAt(), 0):] {
		if named, ok := open.(titled); ok && named.title() != "" {
			title += breadcrumbSeparator + named.title()
		}
	}
	return headerLine(title, func(maxWidth int) string {
		picker, onTop := a.top().(*pickerScreen)
		if !onTop {
			return ""
		}
		count := plural(len(picker.contexts), "context", "contexts")
		if width(count) > maxWidth {
			return ""
		}
		return stMuted.Render(count)
	}, w)
}

func (p *pickerScreen) hints(a *App) []hint {
	back := "quit"
	if _, ok := p.origin(); ok {
		back = "back"
	}
	hints := []hint{{keys.Pair(keymap.ListUp, keymap.ListDown), "move"}, {keys.Key(keymap.PickerOpen), "open"}}
	if p.selected().kind == rowContext {
		hints = append(hints, hint{keys.Key(keymap.PickerForget), "forget"})
	}
	return append(hints, hint{keys.Key(keymap.PickerBack), back})
}

func (p *pickerScreen) help() []helpSection {
	return []helpSection{{"Contexts", []hint{
		{keys.Keys(keymap.ListUp), "move up"},
		{keys.Keys(keymap.ListDown), "move down"},
		{keys.Keys(keymap.PickerOpen), "open the context, or set one up"},
		{keys.Keys(keymap.PickerForget), "forget the context: dv deletes its settings, env suffix, action log and exec history, and leaves its directories alone"},
		{keys.Keys(keymap.PickerBack), "back to the context you came from, or quit"},
	}}}
}

func (p *pickerScreen) title() string { return "contexts" }
