package config

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The forgotten file lists the repositories whose contexts were forgotten,
// one per line: the .git directory every worktree of the repository shares.
// dv never registers one of them again unless set-up or dv init is asked to,
// which takes it off the list.
//
//	/home/alex/code/app/.git

func forgottenPath() (string, error) { return settingsPath("forgotten") }

// readForgotten lists the forgotten repositories. A missing file lists none.
func readForgotten() ([]string, error) {
	path, err := forgottenPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var forgotten []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			forgotten = append(forgotten, line)
		}
	}
	return forgotten, nil
}

// isForgotten reports whether the repository holding path was forgotten.
func isForgotten(ctx context.Context, path string) (bool, error) {
	forgotten, err := readForgotten()
	if err != nil || len(forgotten) == 0 {
		return false, err
	}
	repository, err := commonDirPath(ctx, path)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(forgotten, func(recorded string) bool { return sameDirectory(recorded, repository) }), nil
}

// rememberForgotten adds the repository whose shared .git directory is
// repository to the forgotten. The caller holds the settings lock.
func rememberForgotten(repository string) error {
	return rewriteForgotten(func(forgotten []string) []string {
		if slices.ContainsFunc(forgotten, func(recorded string) bool { return sameDirectory(recorded, repository) }) {
			return forgotten
		}
		return append(forgotten, repository)
	})
}

// unforget takes the repository holding path off the forgotten. The caller
// holds the settings lock.
func unforget(ctx context.Context, path string) error {
	forgotten, err := readForgotten()
	if err != nil || len(forgotten) == 0 {
		return err
	}
	repository, err := commonDirPath(ctx, path)
	if err != nil {
		return err
	}
	return rewriteForgotten(func(forgotten []string) []string {
		return slices.DeleteFunc(forgotten, func(recorded string) bool { return sameDirectory(recorded, repository) })
	})
}

// rewriteForgotten applies change to the forgotten repositories and writes
// them back in one rename. Its caller holds the settings lock, so writers
// never lose each other's entries.
func rewriteForgotten(change func([]string) []string) error {
	forgotten, err := readForgotten()
	if err != nil {
		return err
	}
	forgotten = change(forgotten)
	path, err := forgottenPath()
	if err != nil {
		return err
	}
	if len(forgotten) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return replaceFile(path, []byte(strings.Join(forgotten, "\n")+"\n"))
}

// sameDirectory reports whether two paths name one directory. Paths that
// cannot be read compare as paths.
func sameDirectory(one, other string) bool {
	oneInfo, oneErr := os.Stat(one)
	otherInfo, otherErr := os.Stat(other)
	if oneErr != nil || otherErr != nil {
		return filepath.Clean(one) == filepath.Clean(other)
	}
	return os.SameFile(oneInfo, otherInfo)
}
