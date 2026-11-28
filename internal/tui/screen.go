package tui

import (
	"fmt"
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

// modal is a dialog: a prompt drawn over the dimmed screen, which y answers
// and n cancels, or a page any key closes. A prompt about what an action
// puts at stake can offer s, stashing uncommitted changes before going
// ahead.
type modal struct {
	title   string
	lines   []string
	confirm bool
	danger  bool
	yesText string
	onYes   func() tea.Cmd
	// stake, when set, says what the prompt puts at stake, in place of
	// lines and danger, so it can change while the prompt is open.
	stake *stakePrompt
	// stashText and onStash are the s choice; a prompt without onStash
	// offers none.
	stashText string
	onStash   func() tea.Cmd
	hang      int // continuation indent for wrapped lines (help sheets)
}

func (a *App) confirm(title string, lines []string, danger bool, yesText string, onYes func() tea.Cmd) {
	a.modal = &modal{title: title, lines: lines, confirm: true, danger: danger, yesText: yesText, onYes: onYes}
}

func (m *modal) update(a *App, msg tea.KeyPressMsg) tea.Cmd {
	if !m.confirm {
		a.modal = nil
		return nil
	}
	switch k := msg.String(); {
	case keys.Is(k, keymap.ModalYes):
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

// promptWidth is the widest a prompt's box grows.
const promptWidth = 62

// overlay draws the prompt's box over frame, the screen's rows above the
// message line, dimming them so the prompt stands out.
func (m *modal) overlay(frame []string, w int) {
	boxW := min(promptWidth, w-6)
	box := m.box(boxW)
	top := max(1, (len(frame)+2-len(box))/2-1)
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

// box is the prompt in a rounded box w cells wide, its title set into the
// top border.
func (m *modal) box(w int) []string {
	inner := w - 2
	lines, _ := m.content(inner - 4)
	title := " " + truncate(m.title, max(inner-4, 0)) + " "
	side := func(line string) string {
		return stMuted.Render("│") + pad(line, inner) + stMuted.Render("│")
	}
	out := []string{
		stMuted.Render("╭─") + stBold.Render(title) + stMuted.Render(strings.Repeat("─", max(inner-1-width(title), 0))+"╮"),
		side(""),
	}
	for _, line := range lines {
		out = append(out, side("  "+line))
	}
	return append(out, side(""), stMuted.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

// content is the prompt's lines wrapped to w cells, and whether going ahead
// loses something no undo brings back.
func (m *modal) content(w int) ([]string, bool) {
	lines, danger := m.lines, m.danger
	if m.stake != nil {
		lines, danger = m.stake.lines(), m.stake.danger()
	}
	var wrapped []string
	for _, line := range lines {
		wrapped = append(wrapped, wrap(line, w)...)
	}
	return wrapped, danger
}

// sheet renders a help sheet as a plain page, like every other screen.
func (m *modal) sheet(w, h int) string {
	avail := w - 4
	var body []string
	for _, l := range m.lines {
		if width(l) <= avail || m.hang >= avail {
			body = append(body, truncate(l, avail))
			continue
		}
		head := ansi.Cut(l, 0, m.hang)
		for i, part := range wrap(ansi.Cut(l, m.hang, width(l)), avail-m.hang) {
			if i == 0 {
				body = append(body, head+part)
			} else {
				body = append(body, strings.Repeat(" ", m.hang)+part)
			}
		}
	}
	return panel("", body, w, h, true)
}

func (m *modal) hints() []hint {
	if !m.confirm {
		return []hint{{"any key", "close"}}
	}
	yes := m.yesText
	if yes == "" {
		yes = "confirm"
	}
	if _, danger := m.content(promptWidth); danger {
		yes = stErr.Render(yes)
	}
	hints := []hint{{keys.Key(keymap.ModalYes), yes}}
	if m.onStash != nil {
		hints = append(hints, hint{keys.Key(keymap.ModalStash), m.stashText})
	}
	return append(hints, hint{keys.Key(keymap.ModalNo), "cancel"})
}

// --- toast & log -----------------------------------------------------------------

type level int

const (
	levelInfo level = iota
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
	default:
		return t.text
	}
}

type logEntry struct {
	at    time.Time
	level level
	text  string
}

const maxLog = 500

func (a *App) logf(lvl level, format string, args ...any) {
	a.log = append(a.log, logEntry{at: time.Now(), level: lvl, text: fmt.Sprintf(format, args...)})
	if len(a.log) > maxLog {
		a.log = a.log[len(a.log)-maxLog:]
	}
}

var (
	_ statusProvider = (*homeScreen)(nil)
	_ statusProvider = (*sweepScreen)(nil)
	_ statusProvider = (*runScreen)(nil)
	_ initializer    = (*sweepScreen)(nil)
	_ initializer    = (*scaleScreen)(nil)
	_ interrupter    = (*runScreen)(nil)
	_ interrupter    = (*helpScreen)(nil)
)
