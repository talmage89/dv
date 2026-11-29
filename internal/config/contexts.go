package config

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/talmage89/dv/internal/gitx"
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
	return File{Path: filepath.Join(c.dir, "config"), ownedByContext: true}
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

// EnvSuffixPath is the file holding the context's env suffix, for an editor
// to open. It may not exist.
func (c Context) EnvSuffixPath() string { return filepath.Join(c.dir, "env") }

// EnvSuffix reads the context's env suffix: the lines sync appends to every
// worktree's .env, and when they last changed, which sync weighs against
// each .env. A context without the file has an empty suffix that never
// changed. A suffix Upgrade made from an older dv's envLine is dated at the
// Unix epoch, so it never counts as newer than a .env.
func (c Context) EnvSuffix() (text string, changed time.Time, err error) {
	path := c.EnvSuffixPath()
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	data, err := os.ReadFile(path)
	return string(data), info.ModTime(), err
}

// EnvSuffixEdit is a change to the env suffix in progress, from
// BeginEnvSuffixEdit: the suffix as it stood before, which the sync after
// the change compares each .env against.
type EnvSuffixEdit struct {
	dvContext Context
	// Before is the suffix's text before the edit.
	Before string
}

// BeginEnvSuffixEdit records the env suffix as it stands, before it is
// changed.
func (c Context) BeginEnvSuffixEdit() (EnvSuffixEdit, error) {
	before, _, err := c.EnvSuffix()
	if err != nil {
		return EnvSuffixEdit{}, err
	}
	return EnvSuffixEdit{dvContext: c, Before: before}, nil
}

// Save makes text the env suffix, reporting whether that changed it. Text
// equal to the suffix before writes nothing, so the suffix keeps its date
// and sync, which weighs that date against each .env, never takes saving
// for a change.
func (edit EnvSuffixEdit) Save(text string) (changed bool, err error) {
	if text == edit.Before {
		return false, nil
	}
	return true, edit.dvContext.SetEnvSuffix(text)
}

// EnvSuffixDraft is a copy of the env suffix for an editor to open. The
// suffix itself changes only when Finish saves the draft, once the editor
// has closed, so no sync that runs while the editor is open reads a suffix
// newer than a .env edited by hand and overwrites it.
type EnvSuffixDraft struct {
	EnvSuffixEdit
	// dir holds the draft alone, and goes when the draft is finished.
	dir  string
	path string
}

// Draft copies the env suffix as it stood before the edit into a file of
// its own, named after the context, for an editor to open.
func (edit EnvSuffixEdit) Draft() (EnvSuffixDraft, error) {
	dir, err := os.MkdirTemp("", "dv-env-*")
	if err != nil {
		return EnvSuffixDraft{}, err
	}
	path := filepath.Join(dir, edit.dvContext.Name()+".env")
	if err := os.WriteFile(path, []byte(edit.Before), 0o600); err != nil {
		os.RemoveAll(dir)
		return EnvSuffixDraft{}, err
	}
	return EnvSuffixDraft{EnvSuffixEdit: edit, dir: dir, path: path}, nil
}

// Editor is the command that opens the draft in the user's editor: $EDITOR,
// else $VISUAL, else vi, run by the shell so an editor with its own
// arguments, such as "code --wait", works. It returns the editor's name
// too, for messages.
func (draft EnvSuffixDraft) Editor(ctx context.Context) (edit *exec.Cmd, editor string) {
	editor = cmp.Or(os.Getenv("EDITOR"), os.Getenv("VISUAL"), "vi")
	return exec.CommandContext(ctx, "sh", "-c", editor+` "$1"`, "dv", draft.path), editor
}

// Finish saves the draft as the env suffix once the editor has closed, as
// Save does, and removes it.
func (draft EnvSuffixDraft) Finish() (after string, changed bool, err error) {
	defer os.RemoveAll(draft.dir)
	data, err := os.ReadFile(draft.path)
	if err != nil {
		return "", false, err
	}
	after = string(data)
	changed, err = draft.Save(after)
	return after, changed, err
}

// SetEnvSuffix replaces the env suffix with text in one rename. An empty text
// leaves an empty file rather than none, so the next sync sees the change and
// takes the old lines out of every .env. An env file linked from elsewhere
// stays a link. It never creates the context's directory, so a context
// forgotten meanwhile stays forgotten.
func (c Context) SetEnvSuffix(text string) error {
	return replaceFile(c.EnvSuffixPath(), []byte(text))
}

// ActionLogPath is the context's action log, one JSON line per action.
func (c Context) ActionLogPath() string { return filepath.Join(c.dir, "actions.log") }

// ExecHistoryPath holds the commands exec ran in this context, oldest first.
func (c Context) ExecHistoryPath() string { return filepath.Join(c.dir, "exec-history") }

func contextsDir() (string, error) { return settingsPath("contexts") }

// Contexts lists every registered context, most recently opened first.
// Contexts never opened follow, by name. A context whose settings file cannot
// be read is left out of the list and reported among the unreadable.
func Contexts(ctx context.Context) ([]Context, []UnreadableContext, error) {
	read, err := readRegistrations(ctx)
	if err != nil {
		return nil, nil, err
	}
	listed := make([]Context, len(read.readable))
	for i, registered := range read.readable {
		listed[i] = registered.context
	}
	opened, err := LastOpened()
	if err != nil {
		return nil, nil, err
	}
	slices.SortStableFunc(listed, func(a, b Context) int {
		return opened[b.name].Compare(opened[a.name])
	})
	return listed, read.unreadable, nil
}

// UnreadableContext is a registered context whose settings file dv cannot
// read. dv leaves it out of listing until the file is fixed, so one broken
// file never stops dv elsewhere, and it can still be forgotten. Until then dv
// registers no context and changes no context's main or root, since it
// cannot tell what this one holds, and it refuses to work where a repository
// whose clone has this context's name decides (see Locate).
type UnreadableContext struct {
	Context Context
	Err     error // what is wrong, naming the file
}

// registeredContexts lists every context's directory in the settings
// directory, by name.
func registeredContexts() ([]Context, error) {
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
		if entry.IsDir() && validName(entry.Name()) {
			registered = append(registered, Context{name: entry.Name(), dir: filepath.Join(dir, entry.Name())})
		}
	}
	return registered, nil
}

// Lookup returns the context registered under name, and false when there is
// none.
func Lookup(name string) (Context, bool, error) {
	if !validName(name) {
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

// Registration is a context's name and the settings that place it: its main
// clone, its pool directory, and the prefix of its pooled worktrees' names. A
// template or today's beside layout supplies one to Register, and
// Context.Registration reads a registered context's back.
type Registration struct {
	Name   string
	Main   string // any worktree of the repository; its main worktree is stored
	Root   string // the pool directory; it need not exist yet
	Prefix string // the pooled worktrees' directory prefix
}

// Beside is today's layout as a registration for the clone whose main
// worktree is main: the clone stays where it is and names the context (see
// ContextName), and its pool sits beside it at <clone>-worktrees. It is also
// where an older dv kept the pool of a clone holding its own git directory,
// when it got no root for it.
func Beside(main string) Registration {
	return Registration{Name: ContextName(main), Main: main, Root: besideRoot(main), Prefix: defaultPrefix}
}

// OpensFrom are the places dv opens the context from, as resolution finds
// it: the clone, unless its pool directory holds it, and then anywhere
// under the pool directory, always last.
func (r Registration) OpensFrom() []string {
	if strings.HasPrefix(r.Main, r.Root+string(filepath.Separator)) {
		return []string{r.Root}
	}
	return []string{r.Main, r.Root}
}

// ContextName is the name a context for the clone at clone takes: the
// clone's directory name without its leading dots, so a hidden clone such as
// ~/.dotfiles becomes the context dotfiles.
func ContextName(clone string) string {
	return strings.TrimLeft(filepath.Base(clone), ".")
}

// Register adds a context and writes its first settings. It refuses a name
// already taken, a repository already registered, and a pool directory
// another context uses, since dv could not tell those contexts apart, and
// anything at all while a context's settings file cannot be read, since that
// context may hold either. The new context appears all at once: no reader
// sees it half written.
func Register(ctx context.Context, registration Registration) (Context, error) {
	normalized, err := registration.normalized(ctx)
	if err != nil {
		return Context{}, err
	}

	unlock, err := lockSettings()
	if err != nil {
		return Context{}, err
	}
	defer unlock()
	if err := normalized.refuseClaimed(ctx, normalized.Main); err != nil {
		return Context{}, err
	}
	registered, err := create(normalized.Name, func(staged Context) error {
		return writeSettings(ctx, staged.File(), normalized.settings())
	})
	if err != nil {
		return Context{}, err
	}
	// Registering is asking for the repository, so it is forgotten no more.
	// Failing to note that costs nothing while it is a context.
	_ = unforget(ctx, normalized.Main)
	return registered, nil
}

// Check applies Register's rules to a registration before anything changes
// on disk, so set-up and dv init can refuse a plan before they move the clone
// that is at clone now. r.Main is where that clone will be, and neither it
// nor r.Root need exist yet. Register checks again once the clone is in
// place, since another dv may claim something meanwhile.
func (r Registration) Check(ctx context.Context, clone string) error {
	planned, err := r.planned(ctx)
	if err != nil {
		return err
	}
	main, err := normalizeSetting(ctx, KeyMain, clone)
	if err != nil {
		return err
	}
	return planned.refuseClaimed(ctx, main.lines[0])
}

// CheckNew is Check for a context whose clone dv clone has yet to make at
// r.Main: there is no repository yet for another context to have.
func (r Registration) CheckNew(ctx context.Context) error {
	planned, err := r.planned(ctx)
	if err != nil {
		return err
	}
	existing, err := readRegistrations(ctx)
	if err != nil {
		return err
	}
	if err := existing.refuseUnreadable(refusedRegistration); err != nil {
		return err
	}
	if err := refuseTakenName(planned.Name); err != nil {
		return err
	}
	return existing.refuseRoot(planned.Root)
}

// normalized checks the registration and returns it as Register stores it,
// with its settings normalized as Set stores them: Main becomes its clone's
// main worktree, so the clone must exist.
func (r Registration) normalized(ctx context.Context) (Registration, error) {
	planned, err := r.planned(ctx)
	if err != nil {
		return Registration{}, err
	}
	main, err := normalizeSetting(ctx, KeyMain, planned.Main)
	if err != nil {
		return Registration{}, err
	}
	planned.Main = main.lines[0]
	return planned, nil
}

// planned checks the parts of the registration that need nothing on disk,
// its name, root and prefix, and returns it with Main and Root absolute.
func (r Registration) planned(ctx context.Context) (Registration, error) {
	if !validName(r.Name) {
		return Registration{}, fmt.Errorf("%q cannot name a context: use a directory name that does not start with a dot", r.Name)
	}
	if strings.TrimSpace(r.Main) == "" {
		return Registration{}, fmt.Errorf("the context %s needs its main clone", r.Name)
	}
	main, err := filepath.Abs(ExpandHome(strings.TrimSpace(r.Main)))
	if err != nil {
		return Registration{}, err
	}
	root, err := normalizeSetting(ctx, KeyRoot, r.Root)
	if err != nil {
		return Registration{}, err
	}
	prefix, err := normalizeSetting(ctx, KeyPrefix, r.Prefix)
	if err != nil {
		return Registration{}, err
	}
	return Registration{Name: r.Name, Main: main, Root: root.lines[0], Prefix: prefix.lines[0]}, nil
}

// settings are the registration's settings as a context's file stores them.
func (r Registration) settings() []setting {
	return []setting{{KeyMain, []string{r.Main}}, {KeyRoot, []string{r.Root}}, {KeyPrefix, []string{r.Prefix}}}
}

// LaidOut reports whether the clone at r.Main already keeps worktrees where
// r puts them: at least one directly in r.Root, named r.Prefix and a number
// with no leading zero, as a pool names them. Set-up can then keep the clone
// where it is rather than move it.
func (r Registration) LaidOut(ctx context.Context) bool {
	out, err := gitx.Run(ctx, r.Main, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	return pooledIn(gitx.ParseWorktrees(out), r.Root, r.Prefix)
}

// pooledIn reports whether at least one of worktrees sits directly in root,
// named prefix and a number as a pool names them.
func pooledIn(worktrees []gitx.Worktree, root, prefix string) bool {
	rootInfo, err := os.Stat(ExpandHome(root))
	if err != nil {
		return false
	}
	for _, worktree := range worktrees {
		parent, err := os.Stat(filepath.Dir(worktree.Path))
		inRoot := err == nil && os.SameFile(parent, rootInfo)
		if inRoot && pooledName(filepath.Base(worktree.Path), prefix) {
			return true
		}
	}
	return false
}

// pooledName reports whether name is a pooled worktree's name: the prefix,
// then a number with no leading zero.
func pooledName(name, prefix string) bool {
	number, hasPrefix := strings.CutPrefix(name, prefix)
	allDigits := number != "" && strings.Trim(number, "0123456789") == ""
	leadingZero := len(number) > 1 && number[0] == '0'
	return hasPrefix && allDigits && !leadingZero
}

// Registration reads back where the context lives, from its own settings
// file alone: a setting the file lacks takes its default, and environment
// overrides such as DEV_ROOT do not apply. DEV_ROOT changes the pool of the
// context dv works in, so Load applies it; showing or comparing any context's
// directories reads them here instead.
func (c Context) Registration(ctx context.Context) (Registration, error) {
	own, err := readFile(ctx, c.File().Path)
	if err != nil {
		return Registration{}, err
	}
	settings := stored(nil, own)
	return Registration{
		Name:   c.name,
		Main:   settings.String(KeyMain),
		Root:   settings.String(KeyRoot),
		Prefix: settings.String(KeyPrefix),
	}, nil
}

// A context's directory sits under one of these names, among the contexts,
// while it is being registered or forgotten. No context's name starts with a
// dot, so none is mistaken for a context.
const (
	registeringPrefix = ".new-"
	forgettingPrefix  = ".forget-"
)

// create writes a new context's directory under a temporary name with fill,
// then renames it into place, so no reader sees the context half written.
// The caller holds the settings lock and has checked that the name is
// unclaimed.
func create(name string, fill func(staged Context) error) (Context, error) {
	dir, err := contextsDir()
	if err != nil {
		return Context{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Context{}, err
	}
	staging, err := os.MkdirTemp(dir, registeringPrefix+"*")
	if err != nil {
		return Context{}, err
	}
	defer os.RemoveAll(staging)
	if err := fill(Context{name: name, dir: staging}); err != nil {
		return Context{}, err
	}
	registered := Context{name: name, dir: filepath.Join(dir, name)}
	if err := os.Rename(staging, registered.dir); err != nil {
		return Context{}, fmt.Errorf("register %s: %w", name, err)
	}
	return registered, nil
}

// refuseClaimed refuses a registration whose name, repository or pool
// directory an existing context already has, or may have. main is the main
// worktree of the clone it registers, wherever that clone is now.
func (r Registration) refuseClaimed(ctx context.Context, main string) error {
	existing, err := readRegistrations(ctx)
	if err != nil {
		return err
	}
	if err := existing.refuseUnreadable(refusedRegistration); err != nil {
		return err
	}
	if err := refuseTakenName(r.Name); err != nil {
		return err
	}
	if err := existing.refuseRepository(ctx, main); err != nil {
		return err
	}
	return existing.refuseRoot(r.Root)
}

// refuseUnreadable refuses a change that places a context while a context's
// settings file cannot be read: dv cannot tell which repository and pool
// directory that context holds, so the change might give either to a second
// context. refused says what dv does not do, such as refusedRegistration.
func (existing registrations) refuseUnreadable(refused string) error {
	if len(existing.unreadable) == 0 {
		return nil
	}
	broken := existing.unreadable[0]
	return fmt.Errorf("%s while a context's settings file cannot be read: %w; fix that file or forget the context %s",
		refused, broken.Err, broken.Context.Name())
}

// refusedRegistration is how refuseUnreadable describes a registration it
// refuses.
const refusedRegistration = "dv registers no context"

// NameTakenError refuses a context a name another context already has.
type NameTakenError struct{ Name string }

func (taken *NameTakenError) Error() string {
	return fmt.Sprintf("a context named %s already exists; forget it first to use the name here", taken.Name)
}

// RootTakenError refuses a pool directory another context already uses.
type RootTakenError struct {
	Context string // the context that uses it
	Root    string
}

func (taken *RootTakenError) Error() string {
	return fmt.Sprintf("the context %s already uses %s as its pool directory; pick another directory, or forget %s first", taken.Context, taken.Root, taken.Context)
}

// refuseTakenName refuses a name some context already has, even one whose
// settings file cannot be read.
func refuseTakenName(name string) error {
	_, taken, err := Lookup(name)
	if err != nil {
		return err
	}
	if taken {
		return &NameTakenError{Name: name}
	}
	return nil
}

// refuseRepository refuses the repository whose main worktree is main when
// one of the contexts already has it.
func (existing registrations) refuseRepository(ctx context.Context, main string) error {
	repository, err := commonDirInfo(ctx, main)
	if err != nil {
		return err
	}
	for _, other := range existing.readable {
		if other.holdsRepository(ctx, repository) {
			return fmt.Errorf("%s is already registered as the context %s; open it as %s, or forget %s first", main, other.Name, other.Name, other.Name)
		}
	}
	return nil
}

// refuseRoot refuses a pool directory one of the contexts already uses. A
// directory that does not exist yet compares by its path.
func (existing registrations) refuseRoot(root string) error {
	for _, other := range existing.readable {
		if sameDirectory(other.Root, root) {
			return &RootTakenError{Context: other.Name, Root: root}
		}
	}
	return nil
}

// except leaves out the context whose directory is dir, so a context's own
// settings never count as another's claim.
func (existing registrations) except(dir string) registrations {
	others := registrations{unreadable: existing.unreadable}
	for _, registered := range existing.readable {
		if registered.context.dir != dir {
			others.readable = append(others.readable, registered)
		}
	}
	return others
}

// contextOf returns the context registered for the repository whose main
// worktree is main, and false when no context has that repository.
func contextOf(ctx context.Context, main string) (Context, bool, error) {
	existing, err := readRegistrations(ctx)
	if err != nil {
		return Context{}, false, err
	}
	repository, err := commonDirInfo(ctx, main)
	if err != nil {
		return Context{}, false, err
	}
	for _, candidate := range existing.readable {
		if candidate.holdsRepository(ctx, repository) {
			return candidate.context, true, nil
		}
	}
	return Context{}, false, nil
}

// holdsRepository reports whether the registration's main clone belongs to
// the repository whose shared .git directory is repository.
func (r Registration) holdsRepository(ctx context.Context, repository os.FileInfo) bool {
	own, err := commonDirInfo(ctx, r.Main)
	return err == nil && os.SameFile(repository, own)
}

// registeredContext is a context with its registration as read back.
type registeredContext struct {
	Registration
	context Context
}

// registrations is every registered context's registration as read back,
// apart from the contexts whose settings files could not be read.
type registrations struct {
	readable   []registeredContext
	unreadable []UnreadableContext
}

// readRegistrations reads back every registered context's registration. Each
// read is a git process and resolving where dv stands reads them all, so they
// run at once.
func readRegistrations(ctx context.Context) (registrations, error) {
	contexts, err := registeredContexts()
	if err != nil {
		return registrations{}, err
	}
	all := make([]registeredContext, len(contexts))
	failures := make([]error, len(contexts))
	var reads sync.WaitGroup
	for i, dvContext := range contexts {
		reads.Go(func() {
			all[i].context = dvContext
			all[i].Registration, failures[i] = dvContext.Registration(ctx)
		})
	}
	reads.Wait()

	var read registrations
	for i, registered := range all {
		if failures[i] != nil {
			read.unreadable = append(read.unreadable, UnreadableContext{Context: registered.context, Err: failures[i]})
			continue
		}
		read.readable = append(read.readable, registered)
	}
	return read, nil
}

// Forget deletes the context's directory in the settings directory, with its
// settings, env suffix, action log and history, and its recent entry. The
// repository, its worktrees and the pool directory stay as they are. dv
// remembers the repository, so it never registers it again unless set-up or
// dv init is asked to. A context whose settings cannot be read, or whose
// clone is gone, leaves no repository to remember.
func (c Context) Forget(ctx context.Context) error {
	unlock, err := lockSettings()
	if err != nil {
		return err
	}
	defer unlock()
	if repository, ok := c.repository(ctx); ok {
		if err := rememberForgotten(repository); err != nil {
			return fmt.Errorf("forget %s: %w", c.name, err)
		}
	}
	// Moving the directory aside first makes the context vanish at once, even
	// if deleting its files is slow or fails partway.
	doomed := filepath.Join(filepath.Dir(c.dir), forgettingPrefix+c.name)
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

// repository is the .git directory every worktree of the context's
// repository shares, and false when its settings cannot be read or name no
// clone that is there.
func (c Context) repository(ctx context.Context) (string, bool) {
	registration, err := c.Registration(ctx)
	if err != nil || registration.Main == "" {
		return "", false
	}
	repository, err := commonDirPath(ctx, registration.Main)
	return repository, err == nil
}

// validName reports whether name can be a context's name: one directory name
// that --ctx cannot mistake for a path, and the recent file can store on one
// line.
func validName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.HasPrefix(name, ".") &&
		!strings.ContainsRune(name, filepath.Separator) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}
