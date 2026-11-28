package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Context is a repository dv manages. Everything dv keeps for it lives in its
// directory, contexts/<name> in the settings directory, and nothing in the
// repository itself. Contexts come from the registry: Contexts, Lookup and
// Register.
type Context struct {
	name string
	dir  string
}

// Name is the context's name, usually its clone's directory name. It is how
// --ctx, DEV_REPO and the picker refer to it.
func (c Context) Name() string { return c.name }

// Dir is the context's directory in the settings directory.
func (c Context) Dir() string { return c.dir }

// File is the context's own settings file.
func (c Context) File() File {
	return File{Path: filepath.Join(c.dir, "config"), context: true}
}

// FileFor is the file a write of key belongs in from inside this context:
// the context's own file for a per-context setting, the shared file for a
// shared one. Writing a shared setting to File instead overrides it for this
// context only.
func (c Context) FileFor(key Key) (File, error) {
	spec, ok := SpecFor(key)
	if !ok {
		return File{}, fmt.Errorf("unknown setting %q", key)
	}
	if spec.Scope == ScopeContext {
		return c.File(), nil
	}
	return SharedFile()
}

// EnvSuffixPath is the file dv appends to every worktree's .env, with {name}
// replaced by the worktree's directory name. It may not exist.
func (c Context) EnvSuffixPath() string { return filepath.Join(c.dir, "env") }

// ActionLogPath is the context's action log, one JSON line per action.
func (c Context) ActionLogPath() string { return filepath.Join(c.dir, "actions.log") }

// ExecHistoryPath holds the commands exec ran in this context, oldest first.
func (c Context) ExecHistoryPath() string { return filepath.Join(c.dir, "exec-history") }

func contextsDir() (string, error) { return settingsPath("contexts") }

// Contexts lists every registered context, most recently opened first.
// Contexts never opened follow, by name.
func Contexts() ([]Context, error) {
	dir, err := contextsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var registered []Context
	for _, entry := range entries {
		if entry.IsDir() && validName(entry.Name()) == nil {
			registered = append(registered, Context{name: entry.Name(), dir: filepath.Join(dir, entry.Name())})
		}
	}
	opened, err := LastOpened()
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(registered, func(a, b Context) int {
		return opened[b.name].Compare(opened[a.name])
	})
	return registered, nil
}

// Lookup returns the context registered under name, and false when there is
// none.
func Lookup(name string) (Context, bool, error) {
	if validName(name) != nil {
		return Context{}, false, nil
	}
	dir, err := contextsDir()
	if err != nil {
		return Context{}, false, err
	}
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Context{}, false, nil
	}
	if err != nil {
		return Context{}, false, err
	}
	return Context{name: name, dir: path}, info.IsDir(), nil
}

// Registration is what registering a context takes: its name and its first
// settings, which a template or today's beside layout supplies.
type Registration struct {
	Name   string
	Main   string // any worktree of the repository; its main worktree is stored
	Root   string // the pool directory; it need not exist yet
	Prefix string // the pooled worktrees' directory prefix
}

// Beside is today's layout as a registration for the clone whose main
// worktree is main: the clone stays where it is and names the context, and
// its pool sits beside it at <clone>-worktrees.
func Beside(main string) Registration {
	return Registration{Name: filepath.Base(main), Main: main, Root: besideRoot(main), Prefix: defaultPrefix}
}

// Register adds a context and writes its first settings. It refuses a name
// already taken, a repository already registered, and a pool directory
// another context uses, since dv could not tell those contexts apart. The new
// context appears all at once: no reader sees it half written.
func Register(ctx context.Context, registration Registration) (Context, error) {
	if err := validName(registration.Name); err != nil {
		return Context{}, err
	}
	first := []struct {
		key   Key
		value string
	}{{KeyMain, registration.Main}, {KeyRoot, registration.Root}, {KeyPrefix, registration.Prefix}}
	normalized := map[Key]string{}
	for _, setting := range first {
		spec, _ := SpecFor(setting.key)
		lines, err := spec.normalize(ctx, setting.value)
		if err != nil {
			return Context{}, err
		}
		normalized[setting.key] = lines[0]
	}

	unlock, err := lockSettings()
	if err != nil {
		return Context{}, err
	}
	defer unlock()
	if err := checkUnclaimed(ctx, registration.Name, normalized[KeyMain], normalized[KeyRoot]); err != nil {
		return Context{}, err
	}

	dir, err := contextsDir()
	if err != nil {
		return Context{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Context{}, err
	}
	staging, err := os.MkdirTemp(dir, ".new-*")
	if err != nil {
		return Context{}, err
	}
	defer os.RemoveAll(staging)
	for _, setting := range first {
		if err := writeValues(ctx, filepath.Join(staging, "config"), setting.key, []string{normalized[setting.key]}); err != nil {
			return Context{}, err
		}
	}
	registered := Context{name: registration.Name, dir: filepath.Join(dir, registration.Name)}
	if err := os.Rename(staging, registered.dir); err != nil {
		return Context{}, fmt.Errorf("register %s: %w", registration.Name, err)
	}
	return registered, nil
}

// checkUnclaimed refuses a registration whose name, repository or pool
// directory an existing context already has.
func checkUnclaimed(ctx context.Context, name, main, root string) error {
	existing, err := Contexts()
	if err != nil {
		return err
	}
	newRepository, err := commonDirInfo(ctx, main)
	if err != nil {
		return err
	}
	newRoot, rootErr := os.Stat(root)
	for _, other := range existing {
		if other.name == name {
			return fmt.Errorf("a context named %s already exists; choose another name", name)
		}
		identity, err := other.identity(ctx)
		if err != nil {
			return err
		}
		if otherRepository, err := commonDirInfo(ctx, identity.main); err == nil && os.SameFile(newRepository, otherRepository) {
			return fmt.Errorf("%s is already registered as the context %s", main, other.name)
		}
		sameRoot := identity.root == root
		if otherRoot, err := os.Stat(identity.root); err == nil && rootErr == nil {
			sameRoot = os.SameFile(newRoot, otherRoot)
		}
		if sameRoot {
			return fmt.Errorf("the context %s already uses %s as its pool directory", other.name, root)
		}
	}
	return nil
}

// Forget deletes the context's directory in the settings directory, with its
// settings, env suffix, action log and history, and its recent entry. The
// repository, its worktrees and the pool directory stay as they are.
func (c Context) Forget() error {
	unlock, err := lockSettings()
	if err != nil {
		return err
	}
	defer unlock()
	// Moving the directory aside first makes the context vanish at once, even
	// if deleting its files is slow or fails partway.
	doomed := filepath.Join(filepath.Dir(c.dir), ".forget-"+c.name)
	if err := os.RemoveAll(doomed); err != nil {
		return err
	}
	if err := os.Rename(c.dir, doomed); err != nil {
		return fmt.Errorf("forget %s: %w", c.name, err)
	}
	if err := os.RemoveAll(doomed); err != nil {
		return fmt.Errorf("forget %s: the context is gone, but %s remains: %w", c.name, doomed, err)
	}
	return rewriteRecent(func(opened map[string]time.Time) {
		delete(opened, c.name)
	})
}

// contextIdentity is what tells contexts apart: their repository, by its
// main worktree, and their pool directory.
type contextIdentity struct {
	main string
	root string
}

// identity reads the context's main clone and pool directory from its own
// file alone: environment overrides such as DEV_ROOT apply to the context dv
// is in, never to deciding which context that is.
func (c Context) identity(ctx context.Context) (contextIdentity, error) {
	own, err := readFile(ctx, c.File().Path)
	if err != nil {
		return contextIdentity{}, err
	}
	settings := &Config{values: stored(nil, own)}
	return contextIdentity{main: settings.String(KeyMain), root: settings.String(KeyRoot)}, nil
}

// validName reports why name cannot be a context's name. A name is one
// directory name that --ctx cannot mistake for a path, and the recent file
// can store on one line.
func validName(name string) error {
	invalid := name == "" || name == "." || name == ".." ||
		strings.HasPrefix(name, ".") ||
		strings.ContainsRune(name, filepath.Separator) ||
		strings.ContainsFunc(name, unicode.IsControl)
	if invalid {
		return fmt.Errorf("%q cannot name a context: use a directory name that does not start with a dot", name)
	}
	return nil
}
