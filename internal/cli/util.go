package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
)

// ago formats the time since t compactly: now, 12m, 3h, 5d, 3w, 4mo, 2y.
func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dw", int(d.Hours()/24/7))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	default:
		return fmt.Sprintf("%dy", int(d.Hours()/24/365))
	}
}

// tildify shortens a path under the home directory to start with ~.
func tildify(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home || strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
}

// tildifyWithin writes the home directory, and every path under it, in text
// with ~, as tildify does for a path alone. The home directory counts where
// a path or a word ends after it, so a longer name that starts the same
// stays as it is.
func tildifyWithin(text string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return text
	}
	var shortened strings.Builder
	for {
		before, after, found := strings.Cut(text, home)
		if !found {
			shortened.WriteString(text)
			return shortened.String()
		}
		shortened.WriteString(before)
		if endsPath(after) {
			shortened.WriteString("~")
		} else {
			shortened.WriteString(home)
		}
		text = after
	}
}

// endsPath reports whether rest, the text after a path, starts where that
// path ends: at a separator, a space, the end, or punctuation that ends a
// sentence or clause.
func endsPath(rest string) bool {
	if rest == "" || rest[0] == filepath.Separator || rest[0] == ' ' || rest[0] == '\n' {
		return true
	}
	if strings.ContainsRune(".,;:)", rune(rest[0])) {
		return len(rest) == 1 || rest[1] == ' ' || rest[1] == '\n'
	}
	return false
}

// printTable prints rows as columns separated by gap spaces, without
// trailing spaces where a row's last columns are empty.
func printTable(rows [][]string, gap int) {
	var aligned strings.Builder
	table := tabwriter.NewWriter(&aligned, 0, 0, gap, ' ', 0)
	for _, row := range rows {
		fmt.Fprintln(table, strings.Join(row, "\t"))
	}
	table.Flush()
	for line := range strings.Lines(aligned.String()) {
		fmt.Println(strings.TrimRight(line, " \n"))
	}
}

// removeLinks deletes every symlink under dir and returns how many it removed.
func removeLinks(dir string) (int, error) {
	n := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// counted is a count with the noun it counts: "1 worktree", "3 worktrees".
func counted(count int, singular, plural string) string {
	return fmt.Sprintf("%d %s", count, forCount(count, singular, plural))
}

// forCount is the form of a word that agrees with count: singular for one,
// plural otherwise.
func forCount(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}
