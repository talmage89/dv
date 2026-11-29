package tui

import tea "charm.land/bubbletea/v2"

// noticeScreen shows, as the interface opens, what carrying over an older
// dv's settings wrote, until a key closes it.
type noticeScreen struct {
	overScreen
	lines []string
}

func (s *noticeScreen) update(a *App, msg tea.Msg) tea.Cmd {
	if _, ok := msg.(tea.KeyPressMsg); !ok {
		return s.under(a).update(a, msg)
	}
	a.pop()
	return nil
}

func (s *noticeScreen) view(_ *App, w, h int) string {
	var body []string
	for _, line := range s.lines {
		body = append(body, wrap(line, w-4)...)
	}
	return panel("", body, w, h, true)
}

func (s *noticeScreen) hints(*App) []hint { return []hint{{"any key", "close"}} }

func (s *noticeScreen) help() []helpSection { return nil }

func (s *noticeScreen) title() string { return "upgrade" }
