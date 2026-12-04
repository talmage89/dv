package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/talmage89/dv/internal/config"
)

// locate finds where dv works, from --ctx, $DEV_REPO or the working
// directory, and carries an older dv's setup into the settings directory on
// the way: [dev] the first time this version runs, before it looks, so a
// repository the older dv managed is a context by then, and an older pool
// wherever dv stands in a clone that has one. It returns the notice saying
// what that wrote, to take as it is shown, and warns at once about any
// context it had to leave out.
func (s *session) locate() (notice *pendingNotice, location config.Location, basis config.Basis, err error) {
	notice, err = s.upgrade()
	if err != nil {
		return notice, nil, 0, err
	}
	// Every command that locates reads the shared settings next. Reading them
	// now runs their git alongside locating's, and an unchanged file runs
	// none when it is read again.
	var reading sync.WaitGroup
	reading.Go(func() { _, _ = config.LoadShared(s.ctx) })
	location, basis, unreadable, err := config.Resolve(s.ctx, s.selector)
	reading.Wait()
	warnUnreadable(unreadable)
	if err != nil {
		if basis == config.FromSelector {
			err = fmt.Errorf("--ctx: %w", err)
		}
		return notice, nil, 0, err
	}

	if clone, inClone := location.(config.InRepository); inClone {
		registered, err := notice.registerOlderPool(s.ctx, clone.Main)
		if err != nil {
			return notice, nil, 0, err
		}
		if registered != nil {
			location = config.InContext{Context: registered.Context}
		}
	}
	return notice, location, basis, nil
}

// upgrade carries [dev] into the settings directory the first time this
// version runs, for a command that needs no context, and returns the notice
// saying what that wrote, to take as it is shown.
func (s *session) upgrade() (*pendingNotice, error) {
	notice := &pendingNotice{}
	if _, _, err := config.Upgrade(s.ctx); err != nil {
		return notice, fmt.Errorf("carry over an older dv's settings: %w", err)
	}
	return notice, nil
}

// registerOlderPool registers the clone whose main worktree is main as a
// context when an older dv pooled its worktrees, and adds that to the
// notice. It returns the context, or nil when the clone has no older pool.
func (n *pendingNotice) registerOlderPool(ctx context.Context, main string) (*config.RepositoryAsContext, error) {
	found, hasPool, err := config.RegisterOlderPool(ctx, main)
	if err != nil {
		return nil, fmt.Errorf("carry over an older dv's pool: %w", err)
	}
	if hasPool {
		n.pool = found
	}
	if registered, ok := found.(config.RepositoryAsContext); ok {
		return &registered, nil
	}
	return nil, nil
}

// pendingNotice is the notice saying what carrying an older dv's setup
// wrote, until a front end is about to show it. Only then does it take the
// copy of [dev]'s report, so a run killed sooner leaves that to the next run,
// and no two runs show it.
type pendingNotice struct {
	pool  config.UpgradedRepository // the older pool found where dv stands, or nil
	lines []string
	taken bool
}

// take returns the notice's lines, taking the copy of [dev]'s report the
// first time; later calls return the same lines.
func (n *pendingNotice) take() []string {
	if n.taken {
		return n.lines
	}
	n.taken = true
	upgraded, fromGitConfig, err := config.TakeUnreportedUpgrade()
	n.lines = upgradeNotice(upgraded, fromGitConfig, n.pool)
	if err != nil {
		n.lines = append(n.lines, "dv: cannot say what copying [dev] wrote: "+err.Error())
	}
	return n.lines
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

// upgradeNotice says what carrying an older dv's setup wrote. From [dev], it
// is one line for what went where, one for the command that removes [dev],
// and at most one more for repository settings left behind. An older pool
// found where dv stands is one line of its own, or part of the first when
// [dev] was carried in the same run. pool is nil when dv found none.
func upgradeNotice(upgraded config.Upgraded, fromGitConfig bool, pool config.UpgradedRepository) []string {
	settingsDir, _ := config.Dir()

	if !fromGitConfig {
		switch found := pool.(type) {
		case config.RepositoryAsContext:
			return []string{fmt.Sprintf("dv: found an older pool, so %s is now the context %s, with its pool at %s and its settings in %s.",
				tildify(found.Main), found.Context.Name(), tildify(found.Root), tildify(settingsDir))}
		case config.RepositoryRefused:
			return []string{olderPoolRefused(found)}
		}
		return nil
	}

	var written []string
	for _, repository := range []config.UpgradedRepository{upgraded.Repository, pool} {
		if registered, ok := repository.(config.RepositoryAsContext); ok {
			what := fmt.Sprintf("the context %s (%s, pool %s", registered.Context.Name(), tildify(registered.Main), tildify(registered.Root))
			if registered.EnvSuffix {
				envFile, _ := filepath.Rel(settingsDir, registered.Context.EnvSuffixPath())
				what += ", envLine in " + envFile
			}
			written = append(written, what+")")
		}
	}
	if len(upgraded.Shared) > 0 {
		names := make([]string, len(upgraded.Shared))
		for i, key := range upgraded.Shared {
			names[i] = string(key)
		}
		written = append(written, strings.Join(names, ", ")+" for all contexts")
	}
	copied := "dv: copied [dev] from your global git config into " + tildify(settingsDir)
	if len(written) > 0 {
		copied += ": " + strings.Join(written, "; ")
	}
	notice := []string{
		copied + ".",
		"dv ignores [dev] from now on; once no older dv needs it, remove it with git config --global --remove-section dev.",
	}
	if behind, ok := leftBehind(upgraded, pool); ok {
		notice = append(notice, behind)
	}
	return notice
}

// leftBehind is the notice's line for what carrying [dev] could not place:
// the repository dev.repo named when it cannot become a context, else an
// older pool found where dv stands that cannot, else repository settings no
// context took, which wait for each older pool.
func leftBehind(upgraded config.Upgraded, pool config.UpgradedRepository) (string, bool) {
	settings := upgraded.RepositorySettings
	if refused, ok := upgraded.Repository.(config.RepositoryRefused); ok {
		line := fmt.Sprintf("dv: %s cannot become a context: %v", tildify(refused.Path), refused.Reason)
		if len(settings) > 0 {
			line += "; " + listed(settings) + " " + agreeing(settings, "stays", "stay") + " in [dev]"
		}
		return line + ".", true
	}
	if refused, ok := pool.(config.RepositoryRefused); ok {
		return olderPoolRefused(refused), true
	}
	_, namedNone := upgraded.Repository.(config.NoRepository)
	_, poolTookThem := pool.(config.RepositoryAsContext)
	if namedNone && len(settings) > 0 && !poolTookThem {
		return "dv: " + listed(settings) + " from [dev] " + agreeing(settings, "goes", "go") + " to each clone with an older pool when dv first runs in it.", true
	}
	return "", false
}

// listed joins names as a sentence lists them: "envLine", "syncEnv and
// envLine", "root, syncEnv, and envLine".
func listed(names []string) string {
	switch len(names) {
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
}

// agreeing is the form of a verb whose subject is names: singular for one
// name, plural for several.
func agreeing(names []string, singular, plural string) string {
	if len(names) == 1 {
		return singular
	}
	return plural
}

func olderPoolRefused(refused config.RepositoryRefused) string {
	return fmt.Sprintf("dv: found an older pool, but %s cannot become a context: %v.", tildify(refused.Path), refused.Reason)
}

// repoRetired explains what replaced the stored repository, for `dv repo`
// and `dv config repo`.
const repoRetired = "dv finds the context from where you stand: the git repository you are in or the pool directory you are under, whichever is deeper. " +
	"Run dv init inside a clone to set it up as a context. --ctx picks a context by its name or a path inside it, and " + config.SelectorEnvVar + " does the same for a shell"

// envLine shows or replaces a context's env suffix as one line, the way the
// envLine setting did before the suffix became a file. A change syncs as an
// edit of the suffix in dv config env does.
func (s *session) envLine(location config.Location, args []string) int {
	in, ok := location.(config.InContext)
	if !ok {
		return fail(errors.New("envLine is a context's env suffix: run dv config inside a context, or pass --ctx"))
	}
	path := in.Context.EnvSuffixPath()
	suffixEdit, err := in.Context.BeginEnvSuffixEdit()
	if err != nil {
		return fail(err)
	}
	lines := strings.TrimRight(suffixEdit.Before, "\n")

	var replacement, saved string
	switch {
	case len(args) > 1:
		fmt.Fprintln(os.Stderr, "usage: dv config envLine [<line> | --unset] (quote a line that has spaces)")
		return 2
	case len(args) == 0 && lines == "":
		fmt.Fprintf(os.Stderr, "The env suffix is empty. Set it with dv config envLine <line>, or write %s.\n", path)
		return 0
	case len(args) == 0:
		fmt.Println(lines)
		return 0
	case args[0] == "--unset":
		replacement, saved = "", "emptied the env suffix "+path
	default:
		line := strings.TrimSpace(args[0])
		if line == "" {
			return fail(errors.New("envLine needs a value; empty the env suffix with --unset"))
		}
		replacement, saved = line+"\n", "set the env suffix in "+path
	}

	changed, err := suffixEdit.Save(replacement)
	switch {
	case err != nil:
		return fail(err)
	case !changed:
		fmt.Println("The env suffix is unchanged.")
		return 0
	}
	fmt.Println(saved)
	if replaced := strings.Count(lines, "\n") + 1; replacement != "" && replaced > 1 {
		fmt.Fprintf(os.Stderr, "note: this replaced a suffix of %d lines; the file holds as many as you need, so edit it to keep several\n", replaced)
	}
	report, synced, err := s.syncAfterSuffixEdit(in.Context, suffixEdit.Before)
	switch {
	case err != nil:
		return fail(err)
	case !synced:
		return 0
	}
	return printSyncReport(report)
}
