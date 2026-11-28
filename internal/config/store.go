package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/talmage89/dv/internal/gitx"
)

// section is the git config section every setting lives under, in the shared
// file and in each context's file alike, so overriding a shared setting is
// the same line in the context's file.
const section = "dv"

// Dir is dv's settings directory: $XDG_CONFIG_HOME/dv, else ~/.config/dv, on
// every OS. Everything dv keeps between runs lives in it:
//
//	config                        settings for all contexts
//	contexts/<name>/config        one context's settings, overriding shared ones
//	contexts/<name>/env           its env suffix
//	contexts/<name>/actions.log   its action log
//	contexts/<name>/exec-history  its exec history
//	recent                        when each context was last opened
func Dir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "dv"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the settings directory: %w", err)
	}
	return filepath.Join(home, ".config", "dv"), nil
}

// configCommandDir is where dv runs git config on a settings file or the
// global git config: the filesystem root, which needs no repository and
// always exists, so a working directory deleted under dv cannot make git
// refuse to start.
const configCommandDir = string(filepath.Separator)

// settingsPath joins path elements onto the settings directory.
func settingsPath(elements ...string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{dir}, elements...)...), nil
}

// readFile returns the values of every setting in the settings file at path,
// keyed by lowercased name because git lowercases names when it lists them. A
// setting written on several lines has several values, in file order. A
// missing file holds no settings.
func readFile(ctx context.Context, path string) (map[string][]string, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return map[string][]string{}, nil
	}
	out, err := gitx.RunRaw(ctx, configCommandDir, "config", "--file", path, "--null", "--list")
	if err != nil {
		return nil, fmt.Errorf("read %s: %s", path, gitx.Message(err))
	}
	values := map[string][]string{}
	for _, entry := range bytes.Split(out, []byte{0}) {
		name, value, _ := strings.Cut(string(entry), "\n")
		if name, ok := strings.CutPrefix(name, section+"."); ok {
			values[name] = append(values[name], value)
		}
	}
	return values, nil
}

// writeValues replaces key's values in the settings file at path, creating
// the file and its directory as needed. Git locks the file for each write, so
// a concurrent write fails rather than corrupting it.
func writeValues(ctx context.Context, path string, key Key, values []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	name := section + "." + string(key)
	if _, err := gitx.Run(ctx, configCommandDir, "config", "--file", path, "--replace-all", name, values[0]); err != nil {
		return fmt.Errorf("write %s: %s", path, gitx.Message(err))
	}
	for _, value := range values[1:] {
		if _, err := gitx.Run(ctx, configCommandDir, "config", "--file", path, "--add", name, value); err != nil {
			return fmt.Errorf("write %s: %s", path, gitx.Message(err))
		}
	}
	return nil
}

// writeSettings writes each setting into file, replacing what it held.
func writeSettings(ctx context.Context, file File, settings []setting) error {
	for _, setting := range settings {
		if err := writeValues(ctx, file.Path, setting.key, setting.lines); err != nil {
			return err
		}
	}
	return nil
}

// removeKey deletes every value of key from the settings file at path.
// Removing a key that is not there is not an error.
func removeKey(ctx context.Context, path string, key Key) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	_, err := gitx.Run(ctx, configCommandDir, "config", "--file", path, "--unset-all", section+"."+string(key))
	const keyNotSet = 5
	if err != nil && gitx.ExitCode(err) != keyNotSet {
		return fmt.Errorf("write %s: %s", path, gitx.Message(err))
	}
	return nil
}

// stagedSuffix marks a settings file being written under a temporary name
// before it moves into place.
const stagedSuffix = ".new"

// replaceFile writes data to path under a temporary name and renames it into
// place, so a reader sees the old file or the new one, never half of either.
// It never creates path's directory.
func replaceFile(path string, data []byte) error {
	staged := path + stagedSuffix
	if err := os.WriteFile(staged, data, 0o644); err != nil {
		return err
	}
	return os.Rename(staged, path)
}

// lockSettings takes dv's lock on the settings directory and returns its
// release. Registering, forgetting and recording when a context was opened
// hold it, so two dv processes never interleave those changes. The operating
// system drops the lock if the process dies holding it.
func lockSettings() (func(), error) {
	path, err := settingsPath(".lock")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { file.Close() }, nil
}
