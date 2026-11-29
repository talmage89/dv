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
	// leaver screens have more to do than closing when the person leaves
	// them, such as cancelling work they started.
	leaver interface{ leave(a *App) }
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
//
// A prompt opens on one key, so typing that runs on past that key must never
// answer it: its guard ignores the answers until it listens, and a prompt
// that discards hands any other key, with what was typed since it opened, to
// the screen under it when that screen takes typing.
type modal struct {
	title   string
	body    promptBody
	yesText string
	onYes   func() tea.Cmd
	// stashText and onStash are the s choice; a prompt without onStash
	// offers none.
	stashText string
	onStash   func() tea.Cmd
	guard     keyGuard
	// typing takes the keys typed into a prompt that discards, when the
	// screen it opened over takes typing; typed is that text, starting with
	// the key that opened the prompt.
	typing func(typed string) tea.Cmd
	typed  string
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

// prompt opens m, which takes its answers once its guard listens.
func (a *App) prompt(m *modal) {
	m.guard.start(a.now())
	a.modal = m
}

func (a *App) confirm(title string, lines []string, danger bool, yesText string, onYes func() tea.Cmd) {
	a.prompt(&modal{title: title, body: fixedBody{text: lines, dangerous: danger}, yesText: yesText, onYes: onYes})
}

// takeTyping hands the keys typed into the prompt, starting with opener,
// the text of the key that opened it, to typing should the prompt discard.
func (m *modal) takeTyping(opener string, typing func(typed string) tea.Cmd) {
	m.typed, m.typing = opener, typing
}

func (m *modal) update(a *App, msg tea.KeyPressMsg) tea.Cmd {
	pressed := msg.String()
	if pressed == "ctrl+c" {
		a.modal = nil
		return nil
	}
	listening, redraw := m.guard.press(a.now())
	m.typed += msg.Text
	switch {
	case !m.answers(pressed):
		return tea.Batch(redraw, m.typedPast(a))
	case !listening:
		return redraw
	case m.goesAhead(pressed):
		a.modal = nil
		if m.onYes != nil {
			return m.onYes()
		}
	case keys.Is(pressed, keymap.ModalStash):
		a.modal = nil
		return m.onStash()
	case keys.Is(pressed, keymap.ModalNo):
		a.modal = nil
	default:
		a.notify(levelNote, "Press "+keys.Key(keymap.ModalYes)+" to "+m.yesLabel()+", or "+keys.Key(keymap.ModalNo)+" to cancel")
	}
	return nil
}

// answers reports whether pressed is bound to one of the prompt's answers,
// whether or not it goes ahead here.
func (m *modal) answers(pressed string) bool {
	stash := m.onStash != nil && keys.Is(pressed, keymap.ModalStash)
	return keys.Is(pressed, keymap.ModalYes) || stash || keys.Is(pressed, keymap.ModalNo)
}

// typedPast takes a key that answers nothing. A prompt that discards was
// opened by typing that went on, so it closes, and what was typed goes to
// the screen under it, as if it had never opened. Any other prompt ignores
// the key.
func (m *modal) typedPast(a *App) tea.Cmd {
	if !m.body.danger() || m.typing == nil {
		return nil
	}
	a.modal = nil
	a.notify(levelNote, "Did not "+m.yesLabel()+": what you typed went to the search")
	return m.typing(m.typed)
}

// goesAhead reports whether pressed answers yes: any key bound to yes, or
// only the one the hint names when going ahead cannot be undone.
func (m *modal) goesAhead(pressed string) bool {
	if m.body.danger() {
		return keys.IsHinted(pressed, keymap.ModalYes)
	}
	return keys.Is(pressed, keymap.ModalYes)
}

// yesLabel names going ahead.
func (m *modal) yesLabel() string {
	if m.yesText == "" {
		return "confirm"
	}
	return m.yesText
}

// listenDelay is how long a prompt or screen opened by one key ignores the
// keys that answer it, and how long more after each key pressed meanwhile.
// Fast typing presses keys 100 to 200 ms apart and slow typing rarely more
// than 400, so a word typed past the opening key never reaches an answer;
// reading a prompt and deciding takes well over half a second, so a person
// who means to answer never meets the guard.
const listenDelay = 500 * time.Millisecond

// keyGuard keeps the keys that answer a prompt or screen opened by one key
// from acting until listenDelay has passed with no key pressed.
type keyGuard struct {
	until   time.Time // when it starts listening
	refused bool      // a key came while it was not listening
}

func (g *keyGuard) start(now time.Time) { *g = keyGuard{until: now.Add(listenDelay)} }

// press takes a key pressed at now and reports whether the keys that answer
// may act on it. A key pressed before then makes it wait listenDelay more,
// and redraw redraws the screen once that wait is over, so it stops saying
// it is not listening.
func (g *keyGuard) press(now time.Time) (listening bool, redraw tea.Cmd) {
	if !now.Before(g.until) {
		return true, nil
	}
	g.until, g.refused = now.Add(listenDelay), true
	return false, tea.Tick(listenDelay, func(time.Time) tea.Msg { return listeningMsg{} })
}

// deaf reports whether, at now, a key has come while the guard was not
// listening and the wait it started is not over, so the screen says so.
func (g *keyGuard) deaf(now time.Time) bool { return g.refused && now.Before(g.until) }

// listeningMsg redraws a screen whose guard may have started listening.
type listeningMsg struct{}

// typedOpen is a screen that one lowercase key opened from home's list, so
// typing that ran on past that key may have opened it. Until its guard
// listens, a key that types closes it and goes, with that key, to the
// search, as if the search had been focused first; any other key waits.
type typedOpen struct {
	screen screen
	guard  keyGuard
	// typed is what was typed since the screen opened, starting with the
	// key that opened it, which typing takes.
	typed  string
	typing func(typed string) tea.Cmd
}

// guardTyping guards the screen on top, which the key whose text is opener
// just opened, handing what is typed into it to typing.
func (a *App) guardTyping(opener string, typing func(typed string) tea.Cmd) {
	opened := &typedOpen{screen: a.top(), typed: opener, typing: typing}
	opened.guard.start(a.now())
	a.typedOpen = opened
}

// typedPast takes msg for the screen typing opened while its guard is up,
// reporting whether it did. Once the guard listens, or that screen is no
// longer on top, keys go on to the screens as usual.
func (a *App) typedPast(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	opened := a.typedOpen
	if opened == nil {
		return nil, false
	}
	if a.top() != opened.screen {
		a.typedOpen = nil
		return nil, false
	}
	listening, redraw := opened.guard.press(a.now())
	if listening {
		a.typedOpen = nil
		return nil, false
	}
	if msg.Text == "" {
		return redraw, true
	}
	a.typedOpen = nil
	if leaving, ok := opened.screen.(leaver); ok {
		leaving.leave(a)
	} else {
		a.pop()
	}
	closed := "that screen"
	if named, ok := opened.screen.(titled); ok {
		closed = named.title()
	}
	a.notify(levelNote, "Closed "+closed+": what you typed went to the search")
	return opened.typing(opened.typed + msg.Text), true
}

// typingHolds reports whether typing may have opened the screen open and
// its guard does not listen yet, and how long until it does.
func (a *App) typingHolds(open screen) (wait time.Duration, held bool) {
	opened := a.typedOpen
	if opened == nil || opened.screen != open {
		return 0, false
	}
	wait = opened.guard.until.Sub(a.now())
	return wait, wait > 0
}

// typingWaits reports whether the screen typing opened ignored a key and
// is not listening yet, so its hints say so.
func (a *App) typingWaits() bool {
	return a.typedOpen != nil && a.top() == a.typedOpen.screen && a.typedOpen.guard.deaf(a.now())
}

// notListening is the hint row of a prompt or screen that ignored a key
// because it was not listening yet.
var notListening = hint{"", "not listening yet…"}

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

// hints are the prompt's answers fitted to w cells, or, while it ignores
// keys at now, that it is not listening. Yes and cancel always stay; the
// stash answer shortens to its key's verb, then drops.
func (m *modal) hints(now time.Time, w int) []hint {
	if m.guard.deaf(now) {
		return []hint{notListening}
	}
	yes := m.yesLabel()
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
	// on is the screen on top when the message came, which alone shows it:
	// opening another screen, or leaving that one, hides it.
	on screen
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
	_ initializer    = (*configScreen)(nil)
	_ initializer    = (*pickerScreen)(nil)
	_ initializer    = (*setupScreen)(nil)
	_ statusProvider = (*configScreen)(nil)
	_ interrupter    = (*execScreen)(nil)
	_ interrupter    = (*helpScreen)(nil)
	_ interrupter    = (*noticeScreen)(nil)
)
