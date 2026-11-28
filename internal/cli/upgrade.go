package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/talmage89/dv/internal/config"
)

// locate finds where dv works, from $DEV_REPO or the working directory. The
// first time this version runs, it carries an older dv's settings into the
// settings directory before it looks, so a repository the older dv managed
// is a context by then, and returns the notice saying what it wrote. It warns
// at once about any context it had to leave out.
func (s *session) locate() (notice []string, location config.Location, basis config.Basis, err error) {
	upgraded, done, err := config.Upgrade(s.ctx, "")
	if err != nil {
		return nil, nil, 0, fmt.Errorf("carry over an older dv's settings: %w", err)
	}
	if done {
		notice = upgradeNotice(upgraded)
	}
	location, basis, unreadable, err := config.Resolve(s.ctx, "")
	warnUnreadable(unreadable)
	return notice, location, basis, err
}

// warnUnreadable names each context dv left out because its settings file
// cannot be read, and says what brings it back.
func warnUnreadable(unreadable []config.UnreadableContext) {
	for _, left := range unreadable {
		fmt.Fprintf(os.Stderr, "dv: left out the context %s until its settings file is fixed: %v\n", left.Context.Name(), left.Err)
	}
}

func printNotice(notice []string) {
	for _, line := range notice {
		fmt.Fprintln(os.Stderr, line)
	}
}

// upgradeNotice says what an upgrade wrote and, when it came from [dev], how
// to remove [dev] once nothing needs it.
func upgradeNotice(upgraded config.Upgraded) []string {
	home, _ := os.UserHomeDir()
	settingsDir, _ := config.Dir()
	shorten := func(path string) string {
		if home != "" && (path == home || strings.HasPrefix(path, home+string(filepath.Separator))) {
			return "~" + path[len(home):]
		}
		return path
	}

	if !upgraded.FromGitConfig {
		switch repository := upgraded.Repository.(type) {
		case config.RepositoryAsContext:
			return []string{fmt.Sprintf("dv: found an older pool, so %s is now the context %s, with its pool at %s and its settings in %s.",
				shorten(repository.Main), repository.Context.Name(), shorten(repository.Root), shorten(settingsDir))}
		case config.RepositoryRefused:
			return []string{fmt.Sprintf("dv: found an older pool, but %s cannot become a context: %v.", shorten(repository.Path), repository.Reason)}
		}
		return nil
	}

	type noticeRow struct{ label, text string }
	var rows []noticeRow
	switch repository := upgraded.Repository.(type) {
	case config.RepositoryAsContext:
		text := shorten(repository.Main) + ", pool " + shorten(repository.Root)
		if repository.EnvSuffix {
			envFile, _ := filepath.Rel(settingsDir, repository.Context.EnvSuffixPath())
			text += ", env file " + envFile + " (was envLine)"
		}
		rows = append(rows, noticeRow{"context " + repository.Context.Name(), text})
	case config.RepositoryRefused:
		rows = append(rows, noticeRow{"no context", fmt.Sprintf("%s cannot become one: %v. Run dv inside it to set it up, then copy its settings from [dev] with dv config.", shorten(repository.Path), repository.Reason)})
	case config.NoRepository:
		if len(repository.Uncarried) > 0 {
			rows = append(rows, noticeRow{"no context", strings.Join(repository.Uncarried, ", ") + " stay in [dev]: it names no repository. Run dv inside your clone to set it up, then set them with dv config."})
		}
	}
	if len(upgraded.Shared) > 0 {
		names := make([]string, len(upgraded.Shared))
		for i, key := range upgraded.Shared {
			names[i] = string(key)
		}
		rows = append(rows, noticeRow{"all contexts", strings.Join(names, ", ")})
	}

	labelWidth := 0
	for _, row := range rows {
		labelWidth = max(labelWidth, len(row.label))
	}
	notice := []string{"dv: copied your settings from [dev] in your global git config into " + shorten(settingsDir) + ":"}
	for _, row := range rows {
		notice = append(notice, fmt.Sprintf("  %-*s  %s", labelWidth, row.label, row.text))
	}
	return append(notice,
		"dv ignores [dev] from now on. Once no older dv needs it, remove it with:",
		"  git config --global --remove-section dev")
}

// repoRetired explains what replaced the stored repository, for `dv repo`
// and `dv config repo`.
const repoRetired = "dv finds the repository from where you stand, in any worktree of a context's repository or anywhere under its pool directory. " +
	"Run dv inside a clone to set it up as a context, or set " + config.SelectorEnvVar + " to a context's name or path to pick one for a shell"

// envLine shows or replaces a context's env suffix as one line, the way the
// envLine setting did before the suffix became a file.
func envLine(location config.Location, args []string) int {
	in, ok := location.(config.InContext)
	if !ok {
		return fail(fmt.Errorf("envLine is a context's env suffix: run dv config inside a context, or set %s to one", config.SelectorEnvVar))
	}
	path := in.Context.EnvSuffixPath()
	suffix, _, err := in.Context.EnvSuffix()
	if err != nil {
		return fail(err)
	}
	lines := strings.TrimRight(suffix, "\n")

	switch {
	case len(args) > 1:
		fmt.Fprintln(os.Stderr, "usage: dv config envLine [<line> | --unset] (quote a line that has spaces)")
		return 2
	case len(args) == 0 && lines == "":
		fmt.Fprintf(os.Stderr, "The env suffix is empty. Set it with dv config envLine <line>, or write %s.\n", path)
	case len(args) == 0:
		fmt.Println(lines)
	case args[0] == "--unset":
		if err := in.Context.SetEnvSuffix(""); err != nil {
			return fail(err)
		}
		fmt.Printf("emptied the env suffix %s\n", path)
	default:
		line := strings.TrimSpace(args[0])
		if line == "" {
			return fail(errors.New("envLine needs a value; empty the env suffix with --unset"))
		}
		if err := in.Context.SetEnvSuffix(line + "\n"); err != nil {
			return fail(err)
		}
		fmt.Printf("set the env suffix in %s\n", path)
		if replaced := strings.Count(lines, "\n") + 1; replaced > 1 {
			fmt.Fprintf(os.Stderr, "note: this replaced a suffix of %d lines; the file holds as many as you need, so edit it to keep several\n", replaced)
		}
	}
	return 0
}
