package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/talmage89/dv/internal/gitx"
)

// An older dv kept its settings under [dev] in the global git config and
// managed one repository at a time: the one DEV_REPO picked, else the one
// dev.repo named, else the clone it ran in, with its pool at the root and
// prefix [dev] held or their defaults, which are today's beside layout. These
// are the settings it read. Every one but repo and envLine keeps its name in
// the settings directory.
const (
	olderRepo    = "repo"
	olderEnvLine = "envLine"
)

var (
	// olderRepositorySettings applied to the repository the older dv managed.
	olderRepositorySettings = []string{"root", "prefix", "base", "syncEnv", "envSource", olderEnvLine, "syncClaude"}
	// olderSharedSettings applied to every repository alike.
	olderSharedSettings = []Key{KeyUser, KeyEmails, KeyPalette, KeyRunJobs}
	// olderPalettes are the palettes the older dv drew; it drew tide for any
	// other value.
	olderPalettes = []string{"tide", "ember", "orchid", "mono"}
)

// Upgraded is what Upgrade carried from [dev] into the settings directory.
type Upgraded struct {
	// Repository is what became of the repository dev.repo named.
	Repository UpgradedRepository
	// Shared lists the settings for all contexts written to the shared file,
	// in the order Specs lists them.
	Shared []Key
	// RepositorySettings names the repository settings [dev] held, by their
	// names there. They went with the repository dev.repo named, and each
	// older pool dv finds takes them too.
	RepositorySettings []string
}

// UpgradedRepository is what became of a repository an older dv managed:
// RepositoryAsContext, RepositoryRefused or NoRepository.
type UpgradedRepository interface{ upgradedRepository() }

// RepositoryAsContext is the repository registered as a context with the
// older dv's repository settings. A context that already held the repository
// is kept as it was.
type RepositoryAsContext struct {
	Context Context
	Main    string // its main worktree
	Root    string // its pool directory
	// EnvSuffix is true when the context has an env suffix file, which is
	// where envLine went.
	EnvSuffix bool
}

// RepositoryRefused is a repository that could not become a context. Its
// settings stay in [dev].
type RepositoryRefused struct {
	Path   string // what dev.repo named, or the clone with an older pool
	Reason error
}

// NoRepository means [dev] named no repository.
type NoRepository struct{}

func (RepositoryAsContext) upgradedRepository() {}
func (RepositoryRefused) upgradedRepository()   {}
func (NoRepository) upgradedRepository()        {}

// Upgrade carries an older dv's settings from [dev] in the global git config
// into the settings directory, once: it does nothing once the shared settings
// file exists, and it reports false when there was nothing to carry.
//
// It registers the repository dev.repo names as a context named after its
// clone. It writes the root and prefix explicitly, so no worktree or pool
// directory moves, and syncEnv and syncClaude as the older dv resolved them.
// envLine becomes the context's env suffix file and the older exec history
// becomes its own; user, emails, palette and runJobs go to the shared file. A
// setting the older dv derived by a rule this version keeps, envSource from
// the root and base from origin's default branch, stays a default, so it
// keeps following the same things, $DEV_ROOT included. It keeps the
// repository settings for RegisterOlderPool too, so dv never needs [dev]
// again.
//
// Writing the shared file is the last step, under the settings lock, so a run
// killed midway is completed by the next, and racing runs upgrade once. What
// it carried waits for TakeUnreportedUpgrade, so it is reported once even
// when this run dies first. [dev] stays as it was, so an older dv keeps
// working, and dv ignores it from then on.
func Upgrade(ctx context.Context) (Upgraded, bool, error) {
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
	if len(older) == 0 {
		// Older pools need nothing from [dev], so nothing is left to carry,
		// and an empty shared file marks the upgrade done: later runs skip
		// reading the global git config. Failing to write it, as before the
		// settings directory exists, only costs them that read.
		_ = createEmpty(shared.Path)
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
	if err := older.keepForPools(ctx); err != nil {
		return Upgraded{}, false, err
	}
	upgraded := Upgraded{Repository: NoRepository{}, RepositorySettings: older.repositorySettings()}
	if stored, ok := older.value(olderRepo); ok {
		upgraded.Repository, err = older.carryOrRefuse(ctx, ExpandHome(stored))
		if err != nil {
			return Upgraded{}, false, err
		}
	}
	staged, written, err := older.stageShared(ctx, shared)
	if err != nil {
		return Upgraded{}, false, err
	}
	defer os.Remove(staged)
	upgraded.Shared = written
	// The upgrade is kept to report before the shared file marks it done, so
	// a run killed before reporting it leaves it to the next.
	if err := keepUnreported(upgraded); err != nil {
		return Upgraded{}, false, err
	}
	linked, err := linkShared(staged, shared)
	if err != nil {
		return Upgraded{}, false, err
	}
	if !linked {
		upgraded.Shared = nil
		if err := keepUnreported(upgraded); err != nil {
			return Upgraded{}, false, err
		}
	}
	return upgraded, true, nil
}

// TakeUnreportedUpgrade returns what Upgrade carried from [dev] until a run
// reports it, and takes it, so exactly one run reports it: Upgrade keeps it
// from the moment the upgrade is done, and a run that dies before reporting
// it leaves it to the next. It reports false when there is nothing to report.
func TakeUnreportedUpgrade() (Upgraded, bool, error) {
	path, err := unreportedPath()
	if err != nil {
		return Upgraded{}, false, err
	}
	if !exists(path) {
		return Upgraded{}, false, nil
	}

	// Runs that find it at once take it in turn under the settings lock, so
	// only the first still finds it. Removing it is no such test: several
	// removals of one file can all succeed.
	unlock, err := lockSettings()
	if err != nil {
		return Upgraded{}, false, err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Upgraded{}, false, nil
	}
	if err != nil {
		return Upgraded{}, false, err
	}
	if err := os.Remove(path); err != nil {
		return Upgraded{}, false, err
	}

	var unreported unreportedUpgrade
	if err := json.Unmarshal(data, &unreported); err != nil {
		return Upgraded{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	upgraded, err := unreported.upgraded()
	if err != nil {
		return Upgraded{}, false, err
	}
	return upgraded, true, nil
}

// RegisterOlderPool registers the clone whose main worktree is main as a
// beside context when an older dv pooled its worktrees: when at least one of
// them is <root>/<prefix>N, with the root and prefix the older dv used for
// it. It carries the repository settings Upgrade kept from [dev], as the
// older dv applied them to this clone and as Upgrade carries them, and the
// older exec history. A repository whose context was forgotten is never
// registered this way again. It reports false when the clone has no older
// pool or was forgotten. Run Upgrade first, so the settings it keeps are
// there.
func RegisterOlderPool(ctx context.Context, main string) (UpgradedRepository, bool, error) {
	kept, err := readOlderPools(ctx)
	if err != nil {
		return nil, false, err
	}
	forgotten, err := isForgotten(ctx, main)
	if err != nil || forgotten {
		return nil, false, err
	}
	applied, pooled := kept.appliedTo(ctx, main)
	if !pooled {
		return nil, false, nil
	}

	unlock, err := lockSettings()
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	carried, err := applied.carryOrRefuse(ctx, main)
	if err != nil {
		return nil, false, err
	}
	return carried, true, nil
}

// olderSettings are the settings an older dv read from [dev], by lowercased
// name: only the names it knew, with non-empty values.
type olderSettings map[string]string

// readOlderSettings reads [dev] from the global git config exactly as an
// older dv did, so a value means here what it meant there.
func readOlderSettings(ctx context.Context) (olderSettings, error) {
	older, err := readDevSection(ctx, "--global")
	if err != nil {
		return nil, fmt.Errorf("read [dev] in your global git config: %w", err)
	}
	return older, nil
}

// readDevSection reads the [dev] section of the git config file the option
// where picks, as an older dv read it: only the names it knew, the last
// value of each, and an empty value as none.
func readDevSection(ctx context.Context, where string) (olderSettings, error) {
	out, err := gitx.Run(ctx, configCommandDir, "config", where, "--get-regexp", `^dev\.`)
	const noKeyMatched = 1
	if gitx.ExitCode(err) == noKeyMatched {
		return olderSettings{}, nil
	}
	if err != nil {
		return nil, errors.New(gitx.Message(err))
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
// its clone, with the pool it used: [dev]'s root, else the one beside the
// clone as git lists it (see olderBesideRoot).
func (o olderSettings) registration(ctx context.Context, main string) Registration {
	registration := Beside(main)
	if root, ok := o.value("root"); ok {
		registration.Root = root
	} else if out, err := gitx.Run(ctx, main, "worktree", "list", "--porcelain"); err == nil {
		registration.Root = olderBesideRoot(gitx.ParseWorktrees(out), main)
	}
	registration.Prefix = o.prefix()
	return registration
}

// olderBesideRoot is the pool directory the older dv derived for the clone at
// main, whose worktrees git lists, when [dev] held no root: beside the main
// worktree as git lists it. That is the clone itself, unless the clone keeps
// its git directory elsewhere, as a submodule or a clone made with
// --separate-git-dir does; then it is that git directory.
func olderBesideRoot(worktrees []gitx.Worktree, main string) string {
	if len(worktrees) == 0 {
		return besideRoot(main)
	}
	return besideRoot(worktrees[0].Path)
}

// prefix is the pooled worktrees' prefix the older dv used.
func (o olderSettings) prefix() string {
	if prefix, ok := o.value("prefix"); ok {
		return prefix
	}
	return defaultPrefix
}

// repositorySettings names the repository settings among o, by their older
// names.
func (o olderSettings) repositorySettings() []string {
	var names []string
	for _, name := range olderRepositorySettings {
		if _, ok := o.value(name); ok {
			names = append(names, name)
		}
	}
	return names
}

// olderPoolsPath is the file holding the repository settings Upgrade kept
// from [dev] for older pools, under [dev] and by their older names.
func olderPoolsPath() (string, error) { return settingsPath("older-pools") }

// keepForPools copies the repository settings among o into the older-pools
// file, where RegisterOlderPool finds them for each older pool, since dv
// reads [dev] only once. The caller holds the settings lock.
func (o olderSettings) keepForPools(ctx context.Context) error {
	path, err := olderPoolsPath()
	if err != nil {
		return err
	}
	staged := path + stagedSuffix
	if err := os.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	kept := false
	for _, name := range olderRepositorySettings {
		value, ok := o.value(name)
		if !ok {
			continue
		}
		if _, err := gitx.Run(ctx, configCommandDir, "config", "--file", staged, "dev."+name, value); err != nil {
			return fmt.Errorf("write %s: %s", staged, gitx.Message(err))
		}
		kept = true
	}
	if !kept {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.Rename(staged, path)
}

// readOlderPools reads the settings keepForPools kept, or none when it kept
// none.
func readOlderPools(ctx context.Context) (olderSettings, error) {
	path, err := olderPoolsPath()
	if err != nil {
		return nil, err
	}
	if !exists(path) {
		return olderSettings{}, nil
	}
	kept, err := readDevSection(ctx, "--file="+path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return kept, nil
}

// appliedTo returns the settings the older dv applied to the clone at main,
// and false when it kept none of the clone's worktrees where it put them. It
// applied every repository setting [dev] held to whichever clone it managed,
// the one dev.repo named or any other DEV_REPO picked, but the clone keeps
// [dev]'s root only when its worktrees are there; otherwise its pool sat
// beside it (see olderBesideRoot). The older dv took the pool directory from
// DEV_ROOT first, as this version still does, so a pool there counts too,
// with the beside root.
func (o olderSettings) appliedTo(ctx context.Context, main string) (olderSettings, bool) {
	out, err := gitx.Run(ctx, main, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, false
	}
	worktrees := gitx.ParseWorktrees(out)
	prefix := o.prefix()
	if root, ok := o.value("root"); ok && pooledIn(worktrees, root, prefix) {
		return o, true
	}

	besideClone := olderBesideRoot(worktrees, main)
	rootSpec, _ := SpecFor(KeyRoot)
	overridden := os.Getenv(rootSpec.EnvVar)
	pooledBeside := pooledIn(worktrees, besideClone, prefix)
	pooledWhereOverridden := overridden != "" && pooledIn(worktrees, overridden, prefix)
	if !pooledBeside && !pooledWhereOverridden {
		return nil, false
	}
	beside := maps.Clone(o)
	beside["root"] = besideClone
	return beside, true
}

// carryOrRefuse carries the repository holding path as carry does, and
// reports a refusal as the repository refused rather than an error. A
// repository whose context was forgotten is refused too: a dv forgetting it
// holds the settings lock to record it, as the caller does now.
func (o olderSettings) carryOrRefuse(ctx context.Context, path string) (UpgradedRepository, error) {
	forgotten, err := isForgotten(ctx, path)
	if err == nil && forgotten {
		return RepositoryRefused{Path: path, Reason: errors.New("its context was forgotten; set it up to register it again")}, nil
	}
	carried, err := o.carry(ctx, path)
	var refused refusal
	switch {
	case errors.As(err, &refused):
		return RepositoryRefused{Path: path, Reason: refused.reason}, nil
	case err != nil:
		return nil, err
	}
	return carried, nil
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

	registration, err := o.registration(ctx, main).normalized(ctx)
	if err != nil {
		return RepositoryAsContext{}, refusal{err}
	}
	if err := registration.refuseClaimed(ctx, registration.Main); err != nil {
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
// first auto sync overwrite every .env edited by hand. An env suffix an
// editor created empty is dated the same way.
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

// stageShared writes the older dv's settings for all contexts to the shared
// file under a temporary name, which it returns with the settings written,
// for linkShared to put in place. Settings the older dv would have ignored
// are left out; any other that [dev] set is written, even one equal to its
// default, so it keeps its value if the default changes. The caller removes
// the temporary file.
func (o olderSettings) stageShared(ctx context.Context, shared File) (string, []Key, error) {
	staged := shared.Path + stagedSuffix
	if err := os.WriteFile(staged, nil, 0o644); err != nil {
		return "", nil, err
	}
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
			return staged, nil, err
		}
		written = append(written, key)
	}
	return staged, written, nil
}

// linkShared puts the staged shared file in place, which marks the upgrade
// done, so it is the last step. The caller holds the settings lock, but a dv
// with nothing to upgrade, such as `dv config` run outside any older pool,
// writes the shared file without taking it, so a shared file that appears
// meanwhile is kept as it is, and linkShared reports false.
func linkShared(staged string, shared File) (bool, error) {
	err := os.Link(staged, shared.Path)
	switch {
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case err != nil:
		// A filesystem without hard links can only rename.
		if err := os.Rename(staged, shared.Path); err != nil {
			return false, err
		}
	}
	return true, nil
}

// unreportedPath is the file holding what Upgrade carried until a run
// reports it.
func unreportedPath() (string, error) { return settingsPath("upgrade-notice") }

// unreportedUpgrade is what Upgrade carried as the upgrade-notice file holds
// it, in JSON with keys of its own, so renaming a field never breaks a file
// already written. The repository is the context it became or why it could
// not, or neither when [dev] named none.
type unreportedUpgrade struct {
	Context            *unreportedContext `json:"context,omitempty"`
	Refused            *unreportedRefusal `json:"refused,omitempty"`
	Shared             []Key              `json:"shared,omitempty"`
	RepositorySettings []string           `json:"repositorySettings,omitempty"`
}

type unreportedContext struct {
	Name      string `json:"name"`
	Main      string `json:"main"`
	Root      string `json:"root"`
	EnvSuffix bool   `json:"envSuffix"`
}

type unreportedRefusal struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// keepUnreported keeps upgraded for TakeUnreportedUpgrade, replacing what was
// kept, in one rename under the staged name the settings lock clears. The
// caller holds the lock.
func keepUnreported(upgraded Upgraded) error {
	unreported := unreportedUpgrade{Shared: upgraded.Shared, RepositorySettings: upgraded.RepositorySettings}
	switch repository := upgraded.Repository.(type) {
	case RepositoryAsContext:
		unreported.Context = &unreportedContext{Name: repository.Context.Name(), Main: repository.Main, Root: repository.Root, EnvSuffix: repository.EnvSuffix}
	case RepositoryRefused:
		unreported.Refused = &unreportedRefusal{Path: repository.Path, Reason: repository.Reason.Error()}
	}
	data, err := json.Marshal(unreported)
	if err != nil {
		return err
	}

	path, err := unreportedPath()
	if err != nil {
		return err
	}
	staged := path + stagedSuffix
	if err := os.WriteFile(staged, data, 0o644); err != nil {
		return err
	}
	return os.Rename(staged, path)
}

// upgraded is what Upgrade carried, as it reported it.
func (u unreportedUpgrade) upgraded() (Upgraded, error) {
	upgraded := Upgraded{Repository: NoRepository{}, Shared: u.Shared, RepositorySettings: u.RepositorySettings}
	switch {
	case u.Context != nil:
		dir, err := contextsDir()
		if err != nil {
			return Upgraded{}, err
		}
		upgraded.Repository = RepositoryAsContext{
			Context:   Context{name: u.Context.Name, dir: filepath.Join(dir, u.Context.Name)},
			Main:      u.Context.Main,
			Root:      u.Context.Root,
			EnvSuffix: u.Context.EnvSuffix,
		}
	case u.Refused != nil:
		upgraded.Repository = RepositoryRefused{Path: u.Refused.Path, Reason: errors.New(u.Refused.Reason)}
	}
	return upgraded, nil
}

// olderUnderstood reports whether the older dv used value for key rather than
// falling back to the default.
func olderUnderstood(key Key, value string) bool {
	switch key {
	case KeyPalette:
		return slices.Contains(olderPalettes, value)
	case KeyRunJobs:
		jobs, err := strconv.Atoi(value)
		return err == nil && jobs >= 1
	default:
		return true
	}
}

// createEmpty creates an empty file at path unless one is there already.
func createEmpty(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
