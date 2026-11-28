package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/talmage89/dv/internal/gitx"
)

// Location is where dv stands: InContext, InRepository or Elsewhere.
type Location interface{ location() }

// InContext is a place inside a registered context: in any worktree of its
// repository, or anywhere under its pool directory.
type InContext struct {
	Context Context
}

// InRepository is a place inside a git repository that is not a context yet.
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
	path := expandHome(selector)
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return filepath.Dir(path), nil
	}
	return path, nil
}

// Locate finds where dir stands. dir is in a context when it is inside any
// worktree of the context's repository (matched by their shared .git
// directory, through any submodules between) or anywhere under the context's
// pool directory. When several contexts match, the one matched at the deepest
// directory wins; at equal depth a repository match beats a pool match, and
// then names decide in order. Paths compare as the directories they are, so
// symlinks and letter case cannot hide a match. A context whose settings file
// cannot be read is left out and reported, so it never stops dv elsewhere.
func Locate(ctx context.Context, dir string) (Location, []UnreadableContext, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	physical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, nil, fmt.Errorf("locate %s: %w", dir, err)
	}
	ancestors := ancestorsOf(physical)
	repositories, err := repositoriesAt(ctx, physical)
	if err != nil {
		return nil, nil, err
	}
	existing, err := readRegistrations(ctx)
	if err != nil {
		return nil, nil, err
	}

	var best match
	for _, candidate := range existing.readable {
		for _, found := range []match{
			matchRepository(ctx, candidate, repositories, ancestors),
			matchPool(candidate, ancestors),
		} {
			if found.beats(best) {
				best = found
			}
		}
	}

	switch {
	case best.kind != noMatch:
		return InContext{Context: best.context}, existing.unreadable, nil
	case len(repositories) > 0:
		main, err := mainWorktree(ctx, repositories[0].toplevel)
		if err != nil {
			return nil, nil, err
		}
		return InRepository{Main: main}, existing.unreadable, nil
	default:
		return Elsewhere{}, existing.unreadable, nil
	}
}

// matchKind ranks how a context matched, weakest first.
type matchKind int

const (
	noMatch matchKind = iota
	poolMatch
	repositoryMatch
)

// match is a context matched at an ancestor of the located directory, depth
// components below the filesystem root.
type match struct {
	context Context
	kind    matchKind
	depth   int
}

func (m match) beats(other match) bool {
	switch {
	case m.kind == noMatch:
		return false
	case other.kind == noMatch:
		return true
	case m.depth != other.depth:
		return m.depth > other.depth
	case m.kind != other.kind:
		return m.kind > other.kind
	default:
		return m.context.name < other.context.name
	}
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

func matchPool(candidate registeredContext, ancestors []directory) match {
	if candidate.Root == "" {
		return match{}
	}
	depth, found := depthOf(candidate.Root, ancestors)
	if !found {
		return match{}
	}
	return match{context: candidate.context, kind: poolMatch, depth: depth}
}

// matchRepository matches when one of the repositories around the located
// directory shares the context's .git directory. The innermost such
// repository is the deepest, so it decides the depth.
func matchRepository(ctx context.Context, candidate registeredContext, repositories []repository, ancestors []directory) match {
	if candidate.Main == "" || len(repositories) == 0 {
		return match{}
	}
	contextRepository, err := commonDirInfo(ctx, candidate.Main)
	if err != nil {
		return match{}
	}
	for _, around := range repositories {
		if !os.SameFile(around.commonDir, contextRepository) {
			continue
		}
		depth, found := depthOf(around.toplevel, ancestors)
		if found {
			return match{context: candidate.context, kind: repositoryMatch, depth: depth}
		}
	}
	return match{}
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
// repository at path shares. A main worktree's own .git directory is that
// directory, so the common case needs no git.
func commonDirPath(ctx context.Context, path string) (string, error) {
	own := filepath.Join(path, ".git")
	if info, err := os.Stat(own); err == nil && info.IsDir() {
		return own, nil
	}
	commonDir, err := gitx.Run(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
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
