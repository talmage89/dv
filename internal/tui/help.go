package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/talmage89/dv/keymap"
)

// helpScreen lists the keys of the screen it opened over, in sections, two
// columns side by side where there is room. Any key goes back, except those
// that scroll a sheet too long for the terminal. The screen under it goes on
// receiving everything but keys, so its background work carries on.
type helpScreen struct {
	sections []helpSection
	offset   int // first visible line
	lastPage int // the largest offset, as the last view found it
}

// openHelp opens the help sheet for the screen on top.
func (a *App) openHelp() {
	a.push(&helpScreen{sections: a.top().help()})
}

// helpTwoColumnsFrom is the width, in columns, from which the help sheet sets
// its sections in two columns.
const helpTwoColumnsFrom = 100

func (s *helpScreen) update(a *App, msg tea.Msg) tea.Cmd {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return s.under(a).update(a, msg)
	}
	switch k := press.String(); {
	case keys.Is(k, keymap.ListDown):
		s.offset = min(s.offset+1, s.lastPage)
	case keys.Is(k, keymap.ListUp):
		s.offset = max(s.offset-1, 0)
	case keys.Is(k, keymap.ListPageDown):
		s.offset = min(s.offset+10, s.lastPage)
	case keys.Is(k, keymap.ListPageUp):
		s.offset = max(s.offset-10, 0)
	default:
		a.pop()
	}
	return nil
}

// under is the screen the help sheet opened over.
func (s *helpScreen) under(a *App) screen { return a.stack[len(a.stack)-2] }

// interrupt closes the sheet and passes ctrl+c to the screen under it.
func (s *helpScreen) interrupt(a *App) tea.Cmd {
	a.pop()
	if under, ok := a.top().(interrupter); ok {
		return under.interrupt(a)
	}
	return tea.Quit
}

func (s *helpScreen) view(a *App, w, h int) string {
	inner := w - 4
	var lines []string
	if w >= helpTwoColumnsFrom {
		const gap = 6
		columnW := (inner - gap) / 2
		first, second := splitSections(s.sections, columnW)
		left, right := helpColumn(first, columnW), helpColumn(second, inner-columnW-gap)
		for i := range max(len(left), len(right)) {
			lines = append(lines, pad(at(left, i), columnW)+strings.Repeat(" ", gap)+at(right, i))
		}
	} else {
		lines = helpColumn(s.sections, inner)
	}
	s.lastPage = max(len(lines)-h, 0)
	s.offset = min(s.offset, s.lastPage)
	return gutter(lines[s.offset:], w, h)
}

// splitSections divides sections between two columns, keeping their order,
// where the taller column is shortest.
func splitSections(sections []helpSection, columnW int) (first, second []helpSection) {
	best, bestHeight := 0, -1
	for split := 0; split <= len(sections); split++ {
		height := max(len(helpColumn(sections[:split], columnW)), len(helpColumn(sections[split:], columnW)))
		if bestHeight < 0 || height < bestHeight {
			best, bestHeight = split, height
		}
	}
	return sections[:best], sections[best:]
}

// helpColumn sets sections in a column w cells wide: each title, then its
// keys, with descriptions wrapped under themselves.
func helpColumn(sections []helpSection, w int) []string {
	keyW := 12
	for _, section := range sections {
		for _, entry := range section.keys {
			keyW = max(keyW, width(entry.key)+1)
		}
	}
	indent := strings.Repeat(" ", 2+keyW)
	var lines []string
	for i, section := range sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, stMuted.Render(strings.ToLower(section.title)))
		for _, entry := range section.keys {
			for j, part := range wrap(entry.desc, max(w-len(indent), 1)) {
				lead := indent
				if j == 0 {
					lead = "  " + pad(entry.key, keyW)
				}
				lines = append(lines, truncate(lead+stMuted.Render(part), w))
			}
		}
	}
	return lines
}

func (s *helpScreen) hints(a *App) []hint {
	hints := []hint{{keys.Key(keymap.ListBack), "back"}}
	if s.lastPage > 0 {
		hints = append([]hint{{keys.Pair(keymap.ListUp, keymap.ListDown), "scroll"}}, hints...)
	}
	return hints
}

func (s *helpScreen) help() []helpSection { return s.sections }

func (s *helpScreen) title() string { return "help" }
