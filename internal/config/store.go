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
	"sync"
	"syscall"
	"time"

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
//	templates/<name>              your own templates for set-up
//	recent                        when each context was last opened
//	forgotten                     the repositories of contexts forgotten
//	older-pools                   [dev]'s repository settings, for older pools
//	upgrade-notice                what copying [dev] carried, until a run reports it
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
	out, err := listFile(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string][]string{}, nil
	}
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

// listings keeps git's last listing of each settings file with the contents
// it listed, so a file read again unchanged runs no git: resolving where dv
// stands reads a context's file, and opening the context reads it again.
var listings = struct {
	sync.Mutex
	byPath map[string]listing
}{byPath: map[string]listing{}}

// listing is git's listing of a settings file that held contents.
type listing struct{ contents, out []byte }

// listFile returns git's listing of the settings file at path, or
// fs.ErrNotExist when there is no file. Contents git listed before list as
// they did then, since git config --file reads nothing else. A file dv cannot
// read itself goes to git every time, to say why.
func listFile(ctx context.Context, path string) ([]byte, error) {
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	readable := err == nil
	listings.Lock()
	kept, known := listings.byPath[path]
	listings.Unlock()
	if readable && known && bytes.Equal(kept.contents, contents) {
		return kept.out, nil
	}
	out, err := gitx.RunRaw(ctx, configCommandDir, "config", "--file", path, "--null", "--list")
	if err != nil {
		return nil, err
	}
	// The file may change while git reads it, so the listing is kept only
	// when the file still holds what dv read before.
	if after, err := os.ReadFile(path); readable && err == nil && bytes.Equal(after, contents) {
		listings.Lock()
		listings.byPath[path] = listing{contents: contents, out: out}
		listings.Unlock()
	}
	return out, nil
}

// writeValues replaces key's values in the settings file at path, creating
// the file as needed but never its directory. Git locks the file for each
// write, so a concurrent write fails rather than corrupting it.
func writeValues(ctx context.Context, path string, key Key, values []string) error {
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

// abandonedAfter is how old a staged file must be before replaceFile takes it
// for one a writer killed before its rename left behind. Writing one takes
// moments.
const abandonedAfter = time.Minute

// replaceFile writes data to path under a temporary name of its own and
// renames it into place, so a reader sees the old file or the new one, never
// half of either, and concurrent writers never share a temporary file. When
// path is a symlink, the file it names is replaced and the link stays. A file
// that exists keeps its permissions, since it may hold secrets; a new one
// gets 0644. It never creates path's directory.
func replaceFile(path string, data []byte) error {
	target, err := linkTarget(path)
	if err != nil {
		return err
	}
	permissions := fs.FileMode(0o644)
	if existing, err := os.Stat(target); err == nil {
		permissions = existing.Mode().Perm()
	}
	removeAbandoned(target)
	staged, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+stagedSuffix+"-*")
	if err != nil {
		return err
	}
	_, err = staged.Write(data)
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(staged.Name(), permissions)
	}
	if err == nil {
		err = os.Rename(staged.Name(), target)
	}
	if err != nil {
		os.Remove(staged.Name())
	}
	return err
}

// linkTarget follows path through any symlinks to the file they finally
// name, which need not exist yet.
func linkTarget(path string) (string, error) {
	const maxLinks = 40
	for range maxLinks {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		link, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(path), link)
		}
		path = link
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}

// removeAbandoned deletes the staged copies of target that writers killed
// before their rename left behind. A copy younger than abandonedAfter may
// still be on its way into place, so it stays.
func removeAbandoned(target string) {
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		return
	}
	stagedPrefix := filepath.Base(target) + stagedSuffix + "-"
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), stagedPrefix) {
			continue
		}
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) > abandonedAfter {
			os.Remove(filepath.Join(filepath.Dir(target), entry.Name()))
		}
	}
}

// lockSettings takes dv's lock on the settings directory and returns its
// release. Registering, forgetting and recording when a context was opened
// hold it, so two dv processes never interleave those changes. The operating
// system drops the lock if the process dies holding it. Only a holder stages
// a context's directory or the shared file, so taking the lock also clears
// what a run killed while holding it left staged.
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
	clearStaging()
	return func() { file.Close() }, nil
}

// clearStaging removes what runs killed while holding the settings lock left
// staged: contexts being registered or forgotten, and settings files not yet
// renamed into place. Its caller holds the lock, so no live run is using any
// of it. What it cannot remove waits for the next run.
func clearStaging() {
	if dir, err := Dir(); err == nil {
		removeEach(dir, func(name string) bool {
			return strings.HasSuffix(name, stagedSuffix)
		})
	}
	if dir, err := contextsDir(); err == nil {
		removeEach(dir, func(name string) bool {
			return strings.HasPrefix(name, registeringPrefix) || strings.HasPrefix(name, forgettingPrefix)
		})
	}
}

// removeEach removes every entry of dir whose name staged picks.
func removeEach(dir string, staged func(name string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if staged(entry.Name()) {
			os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}
