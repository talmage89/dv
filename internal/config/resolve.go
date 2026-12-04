package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/talmage89/dv/internal/gitx"
)

// Location is where dv stands: InContext, InRepository or Elsewhere.
type Location interface{ location() }

// InContext is a place inside a registered context: in any worktree of its
// repository or of a submodule in one, or under its pool directory, unless a
// git repository deeper than the pool directory holds the place (see
// Locate).
type InContext struct {
	Context Context
}

// InRepository is a place inside a git repository that is not a context yet,
// even under another context's pool directory, when the repository is the
// deeper of the two.
type InRepository struct {
	// Main is the repository's main worktree: the clone set-up would register.
	Main string
}

// Elsewhere is a place in no context and in no git repository.
type Elsewhere struct{}

func (InContext) location()    {}
func (InRepository) location() {}
func (Elsewhere) location()    {}

// SelectorEnvVar names the environment variable that selects a context for
// one shell, as --ctx does for one command.
const SelectorEnvVar = "DEV_REPO"

// Basis says what decided a location.
type Basis int

const (
	FromWorkingDirectory Basis = iota
	FromEnvironment            // the SelectorEnvVar variable
	FromSelector               // an explicit selector, such as --ctx
)

// Resolve finds where dv works: from the selector when one is given (empty
// means none), else from $DEV_REPO, else from the working directory. A
// selector or $DEV_REPO that names nothing is an error; a working directory
// that cannot be read counts as Elsewhere. Like Locate, it reports the
// contexts it left out because their settings files cannot be read.
func Resolve(ctx context.Context, selector string) (Location, Basis, []UnreadableContext, error) {
	selector, basis := selection(selector)
	switch basis {
	case FromWorkingDirectory:
		dir, err := os.Getwd()
		if err == nil {
			// Where Linux fails on a deleted working directory, macOS returns
			// the path it had.
			_, err = os.Stat(dir)
		}
		if err != nil {
			// A deleted working directory is in no context, which the caller
			// explains better than this error.
			return Elsewhere{}, basis, nil, nil //nolint:nilerr
		}
		location, unreadable, err := Locate(ctx, dir)
		return location, basis, unreadable, err
	case FromEnvironment:
		location, unreadable, err := Select(ctx, selector)
		if err != nil {
			err = fmt.Errorf("$%s: %w", SelectorEnvVar, err)
		}
		return location, basis, unreadable, err
	default:
		location, unreadable, err := Select(ctx, selector)
		return location, basis, unreadable, err
	}
}

// selection is what decides where dv stands: the selector when one is given,
// else $DEV_REPO, else, with both empty, the working directory.
func selection(selector string) (string, Basis) {
	if selector != "" {
		return selector, FromSelector
	}
	if fromEnvironment := os.Getenv(SelectorEnvVar); fromEnvironment != "" {
		return fromEnvironment, FromEnvironment
	}
	return "", FromWorkingDirectory
}

// Select resolves a selector: a registered context's name, else a path,
// which resolves as Locate does from that path (or from a file's directory).
// A selector that is neither is an error. A name picks its context without
// matching any, so it leaves none out.
func Select(ctx context.Context, selector string) (Location, []UnreadableContext, error) {
	named, found, err := Lookup(selector)
	if err != nil {
		return nil, nil, err
	}
	if found {
		return InContext{Context: named}, nil, nil
	}
	dir, err := selectedDir(selector)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("no context is named %s, and no such path exists", selector)
	}
	if err != nil {
		return nil, nil, err
	}
	return Locate(ctx, dir)
}

// selectedDir is the directory a selector names as a path: the path itself,
// or a file's directory.
func selectedDir(selector string) (string, error) {
	path := ExpandHome(selector)
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return filepath.Dir(path), nil
	}
	return path, nil
}

// Locate finds where dir stands. Where dir is inside a git repository and
// under a context's pool directory, the deeper of the two decides: a pool
// directory inside the repository's top level decides over it, and a
// repository whose top level is inside the pool directory, or is the pool
// directory, decides over the pool. The repository compared is the innermost
// one; when it decides, its superprojects decide with it.
//
// A pool directory decides by its context: dir is in the context whose pool
// directory is the deepest above it, names deciding between contexts that
// share one. A repository decides by the context whose repository it is
// (matched by the shared .git directory, so in any of its worktrees), else,
// when that repository is a submodule, by the context of its superproject,
// and so on outward; in a repository no context holds, dir is InRepository.
// Paths compare as the directories they are, so symlinks and letter case
// cannot hide a match.
//
// A context whose settings file cannot be read is left out and reported, so
// it never stops dv elsewhere. dv cannot read which repository such a
// context holds, so it takes a repository to be that context's when the
// context has the name the repository's clone gives it (see ContextName).
// Where that repository decides, Locate fails, naming the file, rather than
// move on to another context or call the clone unregistered.
func Locate(ctx context.Context, dir string) (Location, []UnreadableContext, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	physical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, nil, fmt.Errorf("locate %s: %w", dir, err)
	}
	// Each read runs git, and neither waits on the other.
	var (
		repositories                      []repository
		existing                          registrations
		repositoriesErr, registrationsErr error
		reads                             sync.WaitGroup
	)
	reads.Go(func() { repositories, repositoriesErr = repositoriesAt(ctx, physical) })
	reads.Go(func() { existing, registrationsErr = readRegistrations(ctx) })
	reads.Wait()
	if repositoriesErr != nil {
		return nil, nil, repositoriesErr
	}
	if registrationsErr != nil {
		return nil, nil, registrationsErr
	}

	ancestors := ancestorsOf(physical)
	pool, poolDepth := existing.locateInPool(ancestors)
	if poolDecides(poolDepth, repositories, ancestors) {
		return pool, existing.unreadable, nil
	}
	location, err := existing.locateInRepositories(ctx, repositories)
	if err != nil {
		return nil, nil, err
	}
	return location, existing.unreadable, nil
}

// locateInRepositories finds the context of the repositories around a
// located directory, innermost first: the first one a context holds decides.
// It fails at one that may be the clone of a context whose settings file
// cannot be read. When no context holds any, the place is InRepository, in
// the innermost.
func (existing registrations) locateInRepositories(ctx context.Context, repositories []repository) (Location, error) {
	for _, around := range repositories {
		if holder, held := existing.holder(ctx, around.commonDir); held {
			return InContext{Context: holder}, nil
		}
		if err := existing.refuseUnreadableHolder(ctx, around); err != nil {
			return nil, err
		}
	}
	main, err := mainWorktree(ctx, repositories[0].toplevel)
	if err != nil {
		return nil, err
	}
	return InRepository{Main: main}, nil
}

// refuseUnreadableHolder refuses the repository around when the context its
// clone names has a settings file dv cannot read, since that context may
// hold it, naming the file.
func (existing registrations) refuseUnreadableHolder(ctx context.Context, around repository) error {
	// Finding the clone runs git, which no unreadable context is worth.
	if len(existing.unreadable) == 0 {
		return nil
	}
	main, err := mainWorktree(ctx, around.toplevel)
	if err != nil {
		return err
	}
	broken, named := existing.unreadableNamed(ContextName(main))
	if !named {
		return nil
	}
	return fmt.Errorf("%s is the clone of the context %s, whose settings file cannot be read: %w; fix that file or forget the context %s",
		main, broken.Context.Name(), broken.Err, broken.Context.Name())
}

// holder returns the context holding the repository whose shared .git
// directory is repository. Names decide in order should two hold it.
func (existing registrations) holder(ctx context.Context, repository os.FileInfo) (Context, bool) {
	for _, candidate := range existing.readable {
		if candidate.Main != "" && candidate.holdsRepository(ctx, repository) {
			return candidate.context, true
		}
	}
	return Context{}, false
}

// unreadableNamed returns the context named name when its settings file
// cannot be read.
func (existing registrations) unreadableNamed(name string) (UnreadableContext, bool) {
	for _, broken := range existing.unreadable {
		if broken.Context.Name() == name {
			return broken, true
		}
	}
	return UnreadableContext{}, false
}

// locateInPool finds the context whose pool directory holds the directory
// whose ancestors are given, and that pool directory's depth: the context
// with the deepest such pool directory, names deciding in order between
// contexts that share one. Holding none, it is Elsewhere, at depth -1.
func (existing registrations) locateInPool(ancestors []directory) (Location, int) {
	var found Location = Elsewhere{}
	deepest := -1
	for _, candidate := range existing.readable {
		if candidate.Root == "" {
			continue
		}
		depth, under := depthOf(candidate.Root, ancestors)
		if under && depth > deepest {
			found, deepest = InContext{Context: candidate.context}, depth
		}
	}
	return found, deepest
}

// poolDecides reports whether the pool directory at poolDepth (-1 for none)
// decides where a located directory stands, given the repositories around it,
// innermost first, and its ancestors: when there are no repositories, or when
// the pool directory lies inside the innermost one's top level. A repository
// at the pool directory's depth or deeper decides instead, and its
// superprojects with it, however shallow.
func poolDecides(poolDepth int, repositories []repository, ancestors []directory) bool {
	if len(repositories) == 0 {
		return true
	}
	toplevel, found := depthOf(repositories[0].toplevel, ancestors)
	return found && poolDepth > toplevel
}

// directory is one ancestor of a located directory, depth components below
// the filesystem root.
type directory struct {
	info  os.FileInfo
	depth int
}

// ancestorsOf lists path and every directory above it, deepest first.
// Directories that cannot be read are left out.
func ancestorsOf(path string) []directory {
	var ancestors []directory
	for depth := strings.Count(path, string(filepath.Separator)); ; depth-- {
		if info, err := os.Stat(path); err == nil {
			ancestors = append(ancestors, directory{info: info, depth: depth})
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ancestors
		}
		path = parent
	}
}

// depthOf returns the depth of the ancestor that is the same directory as
// path, or false when path is not among them.
func depthOf(path string, ancestors []directory) (int, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	for _, ancestor := range ancestors {
		if os.SameFile(ancestor.info, info) {
			return ancestor.depth, true
		}
	}
	return 0, false
}

// repository is a git repository whose worktree holds a located directory.
type repository struct {
	toplevel  string      // the worktree's top directory
	commonDir os.FileInfo // the .git directory every worktree of it shares
}

// repositoriesAt lists the repositories whose worktrees hold dir, innermost
// first: the worktree dir is in, then, when that is a submodule's, the
// superproject's worktree, and so on outward.
func repositoriesAt(ctx context.Context, dir string) ([]repository, error) {
	const (
		notInWorktree     = 128
		maxSubmoduleDepth = 16
	)
	var repositories []repository
	for range maxSubmoduleDepth {
		out, err := gitx.Run(ctx, dir, "rev-parse", "--path-format=absolute",
			"--show-toplevel", "--git-common-dir", "--show-superproject-working-tree")
		if gitx.ExitCode(err) == notInWorktree {
			return repositories, nil
		}
		if err != nil {
			return nil, fmt.Errorf("locate %s: %s", dir, gitx.Message(err))
		}
		lines := strings.Split(out, "\n")
		if len(lines) < 2 {
			return nil, fmt.Errorf("locate %s: unexpected output from git rev-parse: %q", dir, out)
		}
		toplevel, commonDirPath, superproject := lines[0], lines[1], ""
		if len(lines) > 2 {
			superproject = lines[2]
		}

		commonDir, err := os.Stat(commonDirPath)
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, repository{toplevel: toplevel, commonDir: commonDir})
		if superproject == "" {
			return repositories, nil
		}
		dir = superproject
	}
	return repositories, nil
}

// commonDirInfo returns the .git directory every worktree of the repository
// at path shares.
func commonDirInfo(ctx context.Context, path string) (os.FileInfo, error) {
	commonDir, err := commonDirPath(ctx, path)
	if err != nil {
		return nil, err
	}
	return os.Stat(commonDir)
}

// commonDirPath is the path of the .git directory every worktree of the
// repository at path shares (see gitx.CommonDir).
func commonDirPath(ctx context.Context, path string) (string, error) {
	commonDir, err := gitx.CommonDir(ctx, path)
	if err != nil {
		return "", fmt.Errorf("%s is not a git repository: %s", path, gitx.Message(err))
	}
	return commonDir, nil
}

// mainWorktree returns the main worktree of the repository holding path.
// dv does not manage bare repositories, so it refuses one.
func mainWorktree(ctx context.Context, path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	out, err := gitx.Run(ctx, path, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git worktree", path)
	}
	worktrees := gitx.ParseWorktrees(out)
	if len(worktrees) == 0 || worktrees[0].Bare {
		return "", fmt.Errorf("%s: bare repositories are not supported", path)
	}
	main := worktrees[0].Path
	// git lists the main worktree as the repository's git directory when the
	// working tree does not hold it: a submodule's, or one a clone made with
	// --separate-git-dir keeps elsewhere. That directory has no .git of its
	// own.
	listedGitDirectory := exists(main) && !exists(filepath.Join(main, ".git"))
	if !listedGitDirectory {
		return main, nil
	}
	return workingTreeOf(ctx, main, path), nil
}

// workingTreeOf finds the main working tree of the repository whose git
// directory is gitDirectory, for path inside one of its worktrees. A
// submodule's git directory names its working tree in core.worktree. A
// separate git directory names none, so only a path inside that working tree
// shows where it is; from anywhere else, such as a linked worktree, the git
// directory stands in for it, as git lists it.
func workingTreeOf(ctx context.Context, gitDirectory, path string) string {
	if named, err := gitx.Run(ctx, gitDirectory, "rev-parse", "--path-format=absolute", "--show-toplevel"); err == nil {
		return named
	}
	out, err := gitx.Run(ctx, path, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir")
	if err != nil {
		return gitDirectory
	}
	toplevel, ownGitDirectory, _ := strings.Cut(out, "\n")
	if sameDirectory(ownGitDirectory, gitDirectory) {
		return toplevel
	}
	return gitDirectory
}
