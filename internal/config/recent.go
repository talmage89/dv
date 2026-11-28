package config

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

// The recent file records when each context was last opened, one line per
// context, most recent first: an RFC 3339 time in UTC, a space, and the
// context's name.
//
//	2026-11-28T17:41:07Z my-project
//	2026-11-28T15:02:44Z docs-site

func recentPath() (string, error) { return settingsPath("recent") }

// LastOpened returns when each context was last opened, by name. A context
// never opened has no entry.
func LastOpened() (map[string]time.Time, error) {
	path, err := recentPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]time.Time{}, nil
	}
	if err != nil {
		return nil, err
	}
	opened := map[string]time.Time{}
	for _, line := range strings.Split(string(data), "\n") {
		stamp, name, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil || name == "" {
			continue
		}
		if _, seen := opened[name]; !seen {
			opened[name] = at
		}
	}
	return opened, nil
}

// MarkOpened records that the context was opened now.
func (c Context) MarkOpened() error {
	unlock, err := lockSettings()
	if err != nil {
		return err
	}
	defer unlock()
	return rewriteRecent(func(opened map[string]time.Time) {
		opened[c.name] = time.Now()
	})
}

// rewriteRecent applies change to the recent entries and writes them back,
// most recent first, dropping entries of contexts no longer registered. Its
// caller holds the settings lock, so writers never lose each other's entries,
// and the new file replaces the old in one rename, so a reader never sees it
// half written.
func rewriteRecent(change func(map[string]time.Time)) error {
	opened, err := LastOpened()
	if err != nil {
		return err
	}
	change(opened)
	for name := range opened {
		if _, registered, err := Lookup(name); err == nil && !registered {
			delete(opened, name)
		}
	}

	names := make([]string, 0, len(opened))
	for name := range opened {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if byTime := opened[b].Compare(opened[a]); byTime != 0 {
			return byTime
		}
		return strings.Compare(a, b)
	})
	var lines strings.Builder
	for _, name := range names {
		lines.WriteString(opened[name].UTC().Format(time.RFC3339) + " " + name + "\n")
	}

	path, err := recentPath()
	if err != nil {
		return err
	}
	staged := path + ".new"
	if err := os.WriteFile(staged, []byte(lines.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(staged, path)
}
