package tui

import (
	"fmt"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"

	"github.com/talmage89/dv/internal/pool"
)

// The agent sessions in a worktree, as several screens describe them.

// activityRank orders session activities by how much they want attention.
var activityRank = map[pool.Activity]int{
	pool.ActivityWaiting: 0,
	pool.ActivityBusy:    1,
	pool.ActivityFailed:  2,
	pool.ActivityRunning: 3,
	pool.ActivityIdle:    4,
	pool.ActivityDone:    5,
	pool.ActivityStopped: 6,
}

// sessionSummary describes a worktree's sessions in a few cells: the session
// that most wants attention, then a count of the others.
func sessionSummary(sessions []pool.Session) (foremost pool.Session, others string) {
	if len(sessions) == 0 {
		return pool.Session{}, ""
	}
	foremost = sessions[0]
	for _, session := range sessions[1:] {
		if activityRank[session.Activity] < activityRank[foremost.Activity] {
			foremost = session
		}
	}
	if len(sessions) > 1 {
		others = fmt.Sprintf(" +%d", len(sessions)-1)
	}
	return foremost, others
}

func activityStyle(activity pool.Activity) lipgloss.Style {
	switch activity {
	case pool.ActivityWaiting:
		return stWarn
	case pool.ActivityFailed:
		return stErr
	case pool.ActivityBusy:
		return plain
	}
	return stMuted
}

// runtimeName is the name of a session's runtime as a sentence shows it.
func runtimeName(session pool.Session) string {
	first, size := utf8.DecodeRuneInString(session.Runtime)
	if first == utf8.RuneError {
		return "agent"
	}
	return string(unicode.ToUpper(first)) + session.Runtime[size:]
}
