package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/talmage89/dv/keymap"
)

// screen is one full-body view.
type screen interface {
	update(a *App, msg tea.Msg) tea.Cmd
	view(a *App, w, h int) string
	hints(a *App) []hint
	help() []helpSection
}

// Optional screen capabilities.
type (
	// initializer screens start work when pushed.
	initializer interface{ init(a *App) tea.Cmd }
	// statusProvider screens fill the status line.
	statusProvider interface{ status(a *App) string }
	// interrupter screens handle ctrl+c themselves.
	interrupter interface{ interrupt(a *App) tea.Cmd }
	// titled screens name themselves in the header breadcrumb.
	titled interface{ title() string }
)

type helpSection struct {
	title string
	keys  []hint
}

// --- modal ---------------------------------------------------------------------

// modal is a prompt drawn over the dimmed screen: y goes ahead and n
// cancels. A prompt about what an action puts at stake can offer s, stashing
// uncommitted changes before going ahead. Where going ahead loses something
// no undo brings back, only the key its hint names goes ahead, never another
// key bound to yes such as enter, which is easy to press out of habit.
type modal struct {
	title   string
	body    promptBody
	yesText string
	onYes   func() tea.Cmd
	// stashText and onStash are the s choice; a prompt without onStash
	// offers none.
	stashText string
	onStash   func() tea.Cmd
}

// promptBody is what a prompt says, which may change while it is open.
type promptBody interface {
	lines() []string
	// danger reports whether going ahead loses something no undo brings
	// back.
	danger() bool
}

// fixedBody is a prompt body that never changes.
type fixedBody struct {
	text      []string
	dangerous bool
}

func (body fixedBody) lines() []string { return body.text }

func (body fixedBody) danger() bool { return body.dangerous }

func (a *App) confirm(title string, lines []string, danger bool, yesText string, onYes func() tea.Cmd) {
	a.modal = &modal{title: title, body: fixedBody{text: lines, dangerous: danger}, yesText: yesText, onYes: onYes}
}

func (m *modal) update(a *App, msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); {
	case m.goesAhead(k):
		a.modal = nil
		if m.onYes != nil {
			return m.onYes()
		}
	case m.onStash != nil && keys.Is(k, keymap.ModalStash):
		a.modal = nil
		return m.onStash()
	case k == "ctrl+c", keys.Is(k, keymap.ModalNo):
		a.modal = nil
	}
	return nil
}

// goesAhead reports whether pressed answers yes: any key bound to yes, or
// only the one the hint names when going ahead cannot be undone.
func (m *modal) goesAhead(pressed string) bool {
	if m.body.danger() {
		return keys.IsHinted(pressed, keymap.ModalYes)
	}
	return keys.Is(pressed, keymap.ModalYes)
}

const (
	// promptWidth is the widest a prompt's box grows.
	promptWidth = 62
	// rankStashAnswer drops the stash answer from a narrow hint row before
	// yes and cancel, which never drop.
	rankStashAnswer = 1
)

// promptLayout is how a prompt's box is laid out: the least room left on
// either side of it, the room between its sides and its lines, whether a
// blank row pads its top and bottom, and whether a blank row separates its
// paragraphs.
type promptLayout struct {
	margin, indent int
	padded, spaced bool
}

// promptLayouts are the layouts a prompt tries, roomiest first, taking the
// first whose box fits above the message line. On the smallest terminal dv
// draws, the last keeps every sentence, wrapped, by giving up the space
// around them.
var promptLayouts = []promptLayout{
	{margin: 3, indent: 2, padded: true, spaced: true},
	{margin: 3, indent: 2, padded: false, spaced: true},
	{margin: 1, indent: 1, padded: false, spaced: true},
	{margin: 1, indent: 1, padded: false, spaced: false},
}

// overlay draws the prompt's box over frame, the screen's rows above the
// message line, dimming them so the prompt stands out. A box too tall to sit
// below the header covers it.
func (m *modal) overlay(frame []string, w int) {
	var box []string
	var boxW int
	for _, layout := range promptLayouts {
		boxW = min(promptWidth, w-2*layout.margin)
		box = m.box(boxW, layout)
		if len(box) <= len(frame) {
			break
		}
	}
	top := max(1, (len(frame)+2-len(box))/2-1)
	if top+len(box) > len(frame) {
		top = max(len(frame)-len(box), 0)
	}
	left := (w - boxW) / 2
	for i, line := range frame {
		plainLine := pad(ansi.Strip(line), w)
		row := i - top
		if row < 0 || row >= len(box) {
			frame[i] = stMuted.Render(plainLine)
			continue
		}
		frame[i] = stMuted.Render(ansi.Cut(plainLine, 0, left)) + box[row] + stMuted.Render(ansi.Cut(plainLine, left+boxW, w))
	}
}

// box is the prompt in a rounded box w cells wide, laid out as layout says,
// its title set into the top border.
func (m *modal) box(w int, layout promptLayout) []string {
	inner := w - 2
	title := " " + truncate(m.title, max(inner-4, 0)) + " "
	side := func(line string) string {
		return stMuted.Render("│") + pad(line, inner) + stMuted.Render("│")
	}
	out := []string{stMuted.Render("╭─") + stBold.Render(title) + stMuted.Render(strings.Repeat("─", max(inner-1-width(title), 0))+"╮")}
	if layout.padded {
		out = append(out, side(""))
	}
	indent := strings.Repeat(" ", layout.indent)
	for _, line := range m.content(inner-2*layout.indent, layout.spaced) {
		out = append(out, side(indent+line))
	}
	if layout.padded {
		out = append(out, side(""))
	}
	return append(out, stMuted.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

// content is the prompt's lines wrapped to w cells, with the blank lines
// between its paragraphs unless spaced is false.
func (m *modal) content(w int, spaced bool) []string {
	var wrapped []string
	for _, line := range m.body.lines() {
		if line == "" && !spaced {
			continue
		}
		wrapped = append(wrapped, wrap(line, w)...)
	}
	return wrapped
}

// hints are the prompt's answers fitted to w cells. Yes and cancel always
// stay; the stash answer shortens to its key's verb, then drops.
func (m *modal) hints(w int) []hint {
	yes := m.yesText
	if yes == "" {
		yes = "confirm"
	}
	if m.body.danger() {
		yes = stErr.Render(yes)
	}
	answers := func(stash string) []rankedHint {
		ranked := []rankedHint{{hint{keys.Key(keymap.ModalYes), yes}, rankNever}}
		if m.onStash != nil {
			ranked = append(ranked, rankedHint{hint{keys.Key(keymap.ModalStash), stash}, rankStashAnswer})
		}
		return append(ranked, rankedHint{hint{keys.Key(keymap.ModalNo), "cancel"}, rankNever})
	}
	full := answers(m.stashText)
	if hintsWidth(full) <= w {
		return fitHints(full, w)
	}
	return fitHints(answers("stash"), w)
}

// --- screens over others ---------------------------------------------------

// overScreen is embedded in a screen that opens over another, such as the
// help sheet: the screen under it goes on receiving everything but keys, so
// its background work carries on, and ctrl+c closes it and reaches the
// screen under it.
type overScreen struct{}

// under is the screen this one opened over.
func (overScreen) under(a *App) screen { return a.stack[len(a.stack)-2] }

func (overScreen) interrupt(a *App) tea.Cmd {
	a.pop()
	if under, ok := a.top().(interrupter); ok {
		return under.interrupt(a)
	}
	return tea.Quit
}

// --- toast ---------------------------------------------------------------------

type level int

const (
	levelInfo level = iota
	// levelNote is a message that only says how things stand or where a
	// key went, with nothing done: drawn quieter than news of an action.
	levelNote
	levelWarn
	levelError
)

type toast struct {
	text  string
	level level
	until time.Time
}

func (t *toast) render() string {
	switch t.level {
	case levelError:
		return stErr.Render(t.text)
	case levelWarn:
		return stWarn.Render(t.text)
	case levelNote:
		return stMuted.Render(t.text)
	default:
		return t.text
	}
}

var (
	_ statusProvider = (*homeScreen)(nil)
	_ statusProvider = (*execScreen)(nil)
	_ initializer    = (*sweepScreen)(nil)
	_ initializer    = (*scaleScreen)(nil)
	_ interrupter    = (*execScreen)(nil)
	_ interrupter    = (*helpScreen)(nil)
	_ interrupter    = (*noticeScreen)(nil)
)
