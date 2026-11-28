package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/talmage89/dv/internal/gitx"
)

// An older dv kept its settings under [dev] in the global git config and
// managed one repository at a time: the one dev.repo named, else the clone
// it ran in, with its pool at the root and prefix [dev] held or their
// defaults, which are today's beside layout. These are the settings it read.
// Every one but repo and envLine keeps its name in the settings directory.
const (
	olderRepo    = "repo"
	olderEnvLine = "envLine"
)

var (
	// olderRepositorySettings applied to the repository the older dv managed.
	olderRepositorySettings = []string{"root", "prefix", "base", "syncEnv", "envSource", olderEnvLine, "syncClaude"}
	// olderSharedSettings applied to every repository alike.
	olderSharedSettings = []Key{KeyUser, KeyEmails, KeyPalette, KeyParallelism}
	// olderPalettes are the palettes the older dv drew; it drew tide for any
	// other value.
	olderPalettes = []string{"tide", "ember", "orchid", "mono"}
)

// Upgraded is what Upgrade wrote into the settings directory.
type Upgraded struct {
	// FromGitConfig is true when [dev] held an older dv's settings, and false
	// when dv found only an older pool, kept with the older defaults.
	FromGitConfig bool
	// Repository is what became of the repository the older dv managed.
	Repository UpgradedRepository
	// Shared lists the settings for all contexts written to the shared file,
	// in the order Specs lists them.
	Shared []Key
}

// UpgradedRepository is what became of the repository an older dv managed:
// RepositoryAsContext, RepositoryRefused or NoRepository.
type UpgradedRepository interface{ upgradedRepository() }

// RepositoryAsContext is the repository registered as a context, with every
// repository setting written explicitly. A context that already held the
// repository is kept as it was.
type RepositoryAsContext struct {
	Context Context
	Main    string // its main worktree
	Root    string // its pool directory
	// EnvSuffix is true when the context has an env suffix file, which is
	// where envLine went.
	EnvSuffix bool
}

// RepositoryRefused is a repository that could not become a context. Its
// settings stay in [dev] only.
type RepositoryRefused struct {
	Path   string // what dev.repo named, or the clone dv stood in
	Reason error
}

// NoRepository means [dev] named no repository and dv stood in no clone with
// an older pool, so the repository settings [dev] holds apply to no context.
type NoRepository struct {
	Uncarried []string // their names under [dev], empty when it holds none
}

func (RepositoryAsContext) upgradedRepository() {}
func (RepositoryRefused) upgradedRepository()   {}
func (NoRepository) upgradedRepository()        {}

// Upgrade carries an older dv's settings into the settings directory, once:
// it does nothing once the shared settings file exists, and it reports false
// when there was nothing to carry.
//
// An older setup is [dev] in the global git config, or, before this version
// has opened a context, a clone whose worktrees follow the older layout where
// dv stands. Upgrade registers the older dv's repository
// as a context named after its clone, the one dev.repo names or else that
// clone, and writes its root, prefix and every other repository setting
// explicitly, so no worktree or pool directory moves. envLine becomes the
// context's env suffix file and the older exec history becomes its own; user,
// emails, palette and runJobs go to the shared file. A setting the older dv
// derived by a rule this version keeps, envSource from the root and base from
// origin's default branch, stays a default, so it keeps following the same
// things, $DEV_ROOT included.
//
// selector picks where dv stands as it does for Resolve. Writing the shared
// file is the last step, under the settings lock, so a run killed midway is
// completed by the next, and racing runs upgrade once. [dev] stays as it was,
// so an older dv keeps working, and dv ignores it from then on.
func Upgrade(ctx context.Context, selector string) (Upgraded, bool, error) {
	shared, err := SharedFile()
	if err != nil {
		return Upgraded{}, false, err
	}
	if exists(shared.Path) {
		return Upgraded{}, false, nil
	}
	older, err := readOlderSettings(ctx)
	if err != nil {
		return Upgraded{}, false, err
	}
	recent, err := recentPath()
	if err != nil {
		return Upgraded{}, false, err
	}
	fromGitConfig := len(older) > 0
	// Without [dev], only an older pool shows an older setup, and only until
	// this version first opens a context: after that, a forgotten context
	// stays forgotten.
	neverOpened := !exists(recent)
	if !fromGitConfig && !neverOpened {
		return Upgraded{}, false, nil
	}
	repository, found := older.repository(ctx, standingDir(selector))
	if !fromGitConfig && !found {
		return Upgraded{}, false, nil
	}

	unlock, err := lockSettings()
	if err != nil {
		return Upgraded{}, false, err
	}
	defer unlock()
	if exists(shared.Path) {
		return Upgraded{}, false, nil
	}
	upgraded := Upgraded{FromGitConfig: fromGitConfig, Repository: older.uncarried()}
	if found {
		carried, err := older.carry(ctx, repository)
		var refused refusal
		switch {
		case errors.As(err, &refused):
			upgraded.Repository = RepositoryRefused{Path: repository, Reason: refused.reason}
		case err != nil:
			return Upgraded{}, false, err
		default:
			upgraded.Repository = carried
		}
	}
	upgraded.Shared, err = older.writeShared(ctx, shared)
	if err != nil {
		return Upgraded{}, false, err
	}
	return upgraded, true, nil
}

// olderSettings are the settings an older dv read from [dev], by lowercased
// name: only the names it knew, with non-empty values.
type olderSettings map[string]string

// readOlderSettings reads [dev] from the global git config exactly as an
// older dv did, so a value means here what it meant there.
func readOlderSettings(ctx context.Context) (olderSettings, error) {
	out, err := gitx.Run(ctx, configCommandDir, "config", "--global", "--get-regexp", `^dev\.`)
	const noMatch = 1
	if gitx.ExitCode(err) == noMatch {
		return olderSettings{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read [dev] in your global git config: %s", gitx.Message(err))
	}
	known := map[string]bool{strings.ToLower(olderRepo): true}
	for _, name := range olderRepositorySettings {
		known[strings.ToLower(name)] = true
	}
	for _, key := range olderSharedSettings {
		known[strings.ToLower(string(key))] = true
	}
	older := olderSettings{}
	for _, line := range strings.Split(out, "\n") {
		name, value, _ := strings.Cut(line, " ")
		name = strings.ToLower(strings.TrimPrefix(name, "dev."))
		if known[name] {
			older[name] = value
		}
	}
	// The last value of a name decides, and an empty one meant the default.
	for name, value := range older {
		if value == "" {
			delete(older, name)
		}
	}
	return older, nil
}

func (o olderSettings) value(name string) (string, bool) {
	value, ok := o[strings.ToLower(name)]
	return value, ok
}

// flag resolves a boolean setting as the older dv did: a value strconv
// cannot parse counts as the default.
func (o olderSettings) flag(key Key, fallback bool) string {
	value, _ := o.value(string(key))
	if parsed, err := strconv.ParseBool(value); err == nil {
		return strconv.FormatBool(parsed)
	}
	return strconv.FormatBool(fallback)
}

// registration is the context the older dv's repository becomes: named after
// its clone, with the pool it used.
func (o olderSettings) registration(main string) Registration {
	registration := Beside(main)
	if root, ok := o.value("root"); ok {
		registration.Root = root
	}
	if prefix, ok := o.value("prefix"); ok {
		registration.Prefix = prefix
	}
	return registration
}

// repository finds the repository the older dv managed: the path dev.repo
// names, else the main worktree of the clone holding standing when its
// worktrees follow the older layout.
func (o olderSettings) repository(ctx context.Context, standing string) (string, bool) {
	if stored, ok := o.value(olderRepo); ok {
		return expandHome(stored), true
	}
	return o.pooledCloneAt(ctx, standing)
}

// pooledCloneAt returns the main worktree of the clone holding dir when at
// least one of its worktrees sits in the older pool directory under the older
// pool name.
func (o olderSettings) pooledCloneAt(ctx context.Context, dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	toplevel, err := gitx.Run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	out, err := gitx.Run(ctx, toplevel, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false
	}
	worktrees := gitx.ParseWorktrees(out)
	if len(worktrees) == 0 || worktrees[0].Bare {
		return "", false
	}
	main := worktrees[0].Path
	registration := o.registration(main)
	poolDir := expandHome(registration.Root)
	// The older dv took the pool directory from DEV_ROOT first, as this
	// version still does, so the pool it used may be there.
	rootSpec, _ := SpecFor(KeyRoot)
	if overridden := os.Getenv(rootSpec.EnvVar); overridden != "" {
		poolDir = overridden
	}
	root, err := os.Stat(poolDir)
	if err != nil {
		return "", false
	}
	for _, worktree := range worktrees[1:] {
		pooled := olderPoolName(filepath.Base(worktree.Path), registration.Prefix)
		parent, err := os.Stat(filepath.Dir(worktree.Path))
		if pooled && err == nil && os.SameFile(parent, root) {
			return main, true
		}
	}
	return "", false
}

// olderPoolName reports whether name is a pooled worktree's name as the older
// dv named them: the prefix, then a number with no leading zero.
func olderPoolName(name, prefix string) bool {
	number, ok := strings.CutPrefix(name, prefix)
	if !ok || number == "" || (len(number) > 1 && number[0] == '0') {
		return false
	}
	return strings.Trim(number, "0123456789") == ""
}

// standingDir is where Upgrade looks for an older pool: the path the selector
// or $DEV_REPO names, as an older dv's DEV_REPO did, else the working
// directory. A selector that names no path, such as a context's name, gives
// none.
func standingDir(selector string) string {
	if selector == "" {
		selector = os.Getenv(SelectorEnvVar)
	}
	if selector == "" {
		dir, _ := os.Getwd()
		return dir
	}
	path := expandHome(selector)
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		return filepath.Dir(path)
	}
	return path
}

// uncarried lists the repository settings [dev] holds, for when no context
// can take them.
func (o olderSettings) uncarried() NoRepository {
	var names []string
	for _, name := range olderRepositorySettings {
		if _, ok := o.value(name); ok {
			names = append(names, name)
		}
	}
	return NoRepository{Uncarried: names}
}

// refusal is why the older dv's repository cannot become a context. Upgrade
// reports it and finishes; any other error stops the upgrade, and the next
// run tries again.
type refusal struct{ reason error }

func (r refusal) Error() string { return r.reason.Error() }
func (r refusal) Unwrap() error { return r.reason }

// carry registers the repository holding path as a context with the older
// dv's repository settings. A repository that is a context already keeps it
// untouched. The caller holds the settings lock.
func (o olderSettings) carry(ctx context.Context, path string) (RepositoryAsContext, error) {
	main, err := mainWorktree(ctx, path)
	if err != nil {
		return RepositoryAsContext{}, refusal{err}
	}
	existing, found, err := contextOf(ctx, main)
	if err != nil {
		return RepositoryAsContext{}, err
	}
	if found {
		return asContext(ctx, existing)
	}

	registration, err := o.registration(main).normalized(ctx)
	if err != nil {
		return RepositoryAsContext{}, refusal{err}
	}
	if err := checkUnclaimed(ctx, registration); err != nil {
		return RepositoryAsContext{}, refusal{err}
	}
	settings, err := o.contextSettings(ctx)
	if err != nil {
		return RepositoryAsContext{}, refusal{err}
	}
	history := readOlderExecHistory()
	envLine, hasEnvLine := o.value(olderEnvLine)

	registered, err := create(registration.Name, func(staged Context) error {
		if err := writeSettings(ctx, staged.File(), append(registration.settings(), settings...)); err != nil {
			return err
		}
		if hasEnvLine {
			if err := carryEnvLine(staged, envLine); err != nil {
				return err
			}
		}
		if len(history) == 0 {
			return nil
		}
		return os.WriteFile(staged.ExecHistoryPath(), history, 0o644)
	})
	if err != nil {
		return RepositoryAsContext{}, err
	}
	return asContext(ctx, registered)
}

// contextSettings are the repository settings beyond the first three, in the
// order Specs lists them.
func (o olderSettings) contextSettings(ctx context.Context) ([]setting, error) {
	var settings []setting
	for _, key := range []Key{KeyBase, KeySyncEnv, KeyEnvSource, KeySyncClaude} {
		value, ok := o.carried(key)
		if !ok {
			continue
		}
		checked, err := normalizeSetting(ctx, key, value)
		if err != nil {
			return nil, err
		}
		settings = append(settings, checked)
	}
	return settings, nil
}

// carried is the value a repository setting is written with. The switches
// are written as the older dv resolved them, even at their defaults. base and
// envSource are written only when [dev] set them: their defaults are live
// rules this version keeps, origin's default branch and <root>/.env.
func (o olderSettings) carried(key Key) (string, bool) {
	switch key {
	case KeySyncEnv:
		return o.flag(key, false), true
	case KeySyncClaude:
		return o.flag(key, true), true
	default:
		return o.value(string(key))
	}
}

// olderEnvLineTime dates the env suffix made from envLine before every
// worktree .env, as if it had never changed. The older dv judged a diverged
// .env by the shared source's time alone; a suffix dated now would make the
// first auto sync overwrite every .env edited by hand.
var olderEnvLineTime = time.Unix(0, 0)

// carryEnvLine makes envLine the context's env suffix, one line long and
// dated olderEnvLineTime.
func carryEnvLine(dvContext Context, envLine string) error {
	if err := dvContext.SetEnvSuffix(envLine + "\n"); err != nil {
		return err
	}
	return os.Chtimes(dvContext.EnvSuffixPath(), olderEnvLineTime, olderEnvLineTime)
}

// olderExecHistoryPath is where an older dv kept the run screen's history,
// one file for every repository.
func olderExecHistoryPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "dv", "run_history")
}

// readOlderExecHistory returns the older dv's run history, or nothing when it
// kept none or cannot be read, which the older dv treated as none too. Its
// format is the exec history's, so it is copied as it is.
func readOlderExecHistory() []byte {
	path := olderExecHistoryPath()
	if path == "" {
		return nil
	}
	history, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(history)) == "" {
		return nil
	}
	return history
}

// asContext reports a context as the upgraded repository, from its own file.
func asContext(ctx context.Context, upgraded Context) (RepositoryAsContext, error) {
	registration, err := upgraded.Registration(ctx)
	if err != nil {
		return RepositoryAsContext{}, err
	}
	return RepositoryAsContext{
		Context:   upgraded,
		Main:      registration.Main,
		Root:      registration.Root,
		EnvSuffix: exists(upgraded.EnvSuffixPath()),
	}, nil
}

// writeShared writes the older dv's settings for all contexts to the shared
// file, which marks the upgrade done, so it is written last, under a
// temporary name linked into place. Settings the older dv would have
// ignored, and those at their defaults, are left out. The caller holds the
// settings lock, but a dv with nothing to upgrade, such as `dv config` run
// outside any older pool, writes the shared file without taking it, so a
// shared file that appears meanwhile is kept as it is and nothing is
// reported written.
func (o olderSettings) writeShared(ctx context.Context, shared File) ([]Key, error) {
	staged := shared.Path + ".new"
	if err := os.WriteFile(staged, nil, 0o644); err != nil {
		return nil, err
	}
	defer os.Remove(staged)
	var written []Key
	for _, key := range olderSharedSettings {
		value, ok := o.value(string(key))
		if !ok || !olderUnderstood(key, value) {
			continue
		}
		checked, err := normalizeSetting(ctx, key, value)
		if err != nil {
			continue
		}
		if err := writeValues(ctx, staged, key, checked.lines); err != nil {
			return nil, err
		}
		written = append(written, key)
	}
	err := os.Link(staged, shared.Path)
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil, nil
	case err != nil:
		// A filesystem without hard links can only rename.
		if err := os.Rename(staged, shared.Path); err != nil {
			return nil, err
		}
	}
	return written, nil
}

// olderUnderstood reports whether the older dv used value for key rather than
// falling back to the default.
func olderUnderstood(key Key, value string) bool {
	switch key {
	case KeyPalette:
		return slices.Contains(olderPalettes, value)
	case KeyParallelism:
		jobs, err := strconv.Atoi(value)
		return err == nil && jobs >= 1
	default:
		return true
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
