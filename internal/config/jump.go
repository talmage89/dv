package config

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// JumpPlace is one place jump mode offers: a worktree that meets a condition,
// reached with one key. In a settings file it is one line of the jump setting:
// the key, the label, and the target, separated by spaces.
type JumpPlace struct {
	Key    string // one letter or digit, matched in either case
	Label  string // one word
	Target JumpTarget
}

// JumpTarget is where a jump place lands: JumpToMain, JumpToBase, or any
// other value, which names a ref a free worktree is detached at.
type JumpTarget string

const (
	// JumpToMain is the context's main worktree.
	JumpToMain JumpTarget = "main"
	// JumpToBase is a free worktree detached at the base setting's ref.
	JumpToBase JumpTarget = "base"
)

// String is the place as its line in the jump setting.
func (p JumpPlace) String() string {
	return p.Key + " " + p.Label + " " + string(p.Target)
}

// parseJumpPlaces reads the jump setting's lines. Blank lines are skipped.
func parseJumpPlaces(lines string) ([]JumpPlace, error) {
	var places []JumpPlace
	seen := map[string]bool{}
	for _, line := range strings.Split(lines, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		place, err := parseJumpPlace(line)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(place.Key)
		if seen[key] {
			return nil, fmt.Errorf("jump place %q: another place already uses the key %s", line, place.Key)
		}
		seen[key] = true
		places = append(places, place)
	}
	return places, nil
}

func parseJumpPlace(line string) (JumpPlace, error) {
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return JumpPlace{}, fmt.Errorf("jump place %q: write a key, a label, and main, base or a ref, separated by spaces", strings.TrimSpace(line))
	}
	key, keyWidth := utf8.DecodeRuneInString(fields[0])
	isOneLetterOrDigit := keyWidth == len(fields[0]) && (unicode.IsLetter(key) || unicode.IsDigit(key))
	if !isOneLetterOrDigit {
		return JumpPlace{}, fmt.Errorf("jump place %q: the key must be one letter or digit", strings.TrimSpace(line))
	}
	return JumpPlace{Key: fields[0], Label: fields[1], Target: JumpTarget(fields[2])}, nil
}
