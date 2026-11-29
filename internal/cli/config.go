package cli

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

// config shows and changes settings. Inside a context it shows the settings
// for the context and for all contexts; outside one, only those for all
// contexts. A write goes to the file the setting's scope names, or with
// --local to this context's own file, overriding a shared setting here.
func (s *session) config(args []string) int {
	notice, location, _, err := s.locate()
	printNotice(notice.take())
	if err != nil {
		return fail(err)
	}
	local, args := takeLocal(args)

	in, inContext := location.(config.InContext)
	var cfg *config.Config
	if inContext {
		cfg, err = config.Load(s.ctx, in.Context)
	} else {
		cfg, err = config.LoadShared(s.ctx)
	}
	if err != nil {
		return fail(err)
	}
	if local && !inContext {
		return fail(errors.New("--local overrides a setting for one context: run dv config inside a context, or pass --ctx"))
	}
	if len(args) == 0 {
		return listConfig(cfg, location)
	}

	switch args[0] {
	case "repo":
		fmt.Fprintf(os.Stderr, "dv: repo is no longer a setting: %s.\n", repoRetired)
		return 2
	case "envLine":
		return s.envLine(location, args[1:])
	case "env":
		if len(args) > 1 {
			fmt.Fprintln(os.Stderr, "usage: dv config env")
			return 2
		}
		return s.editEnvSuffix(location)
	}
	key := config.Key(args[0])
	spec, ok := config.SpecFor(key)
	if !ok {
		keys := make([]string, len(config.Specs))
		for i, known := range config.Specs {
			keys[i] = string(known.Key)
		}
		sort.Strings(keys)
		fmt.Fprintf(os.Stderr, "dv: unknown setting %q (known: %s)\n", key, strings.Join(keys, ", "))
		return 2
	}
	if len(args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: dv config [--local] [<key> [<value> | --unset]] (quote a value that has spaces)")
		return 2
	}
	if spec.Scope == config.ScopeContext && !inContext {
		return fail(fmt.Errorf("%s is a per-context setting: run dv config inside a context, or pass --ctx", key))
	}
	var file config.File
	switch {
	case local:
		file = in.Context.File()
	case inContext:
		file, err = in.Context.FileFor(key)
	default:
		file, err = config.SharedFile()
	}
	if err != nil {
		return fail(err)
	}
	overriddenElsewhere := spec.Scope == config.ScopeShared && !local && cfg.Overridden(key)

	switch {
	case len(args) == 1:
		value := cfg.Get(key)
		fmt.Printf("%s  (%s)\n", value.Value, value.SourceLabel())
	case args[1] == "--unset":
		if err := config.Unset(s.ctx, file, key); err != nil {
			return fail(err)
		}
		fmt.Printf("unset %s in %s\n", key, file.Path)
		if overriddenElsewhere {
			fmt.Fprintf(os.Stderr, "note: %s overrides %s in %s, so its own value still applies there\n", in.Context.Name(), key, in.Context.File().Path)
		}
	default:
		if err := config.Set(s.ctx, file, key, args[1]); err != nil {
			return fail(err)
		}
		fmt.Printf("set %s in %s\n", key, file.Path)
		if overriddenElsewhere {
			fmt.Fprintf(os.Stderr, "note: %s overrides %s in %s, so this value does not apply there; dv config --local %s changes it there\n",
				in.Context.Name(), key, in.Context.File().Path, key)
		}
		if spec.EnvVar != "" && os.Getenv(spec.EnvVar) != "" {
			fmt.Fprintf(os.Stderr, "note: $%s is set in your environment and overrides this\n", spec.EnvVar)
		}
	}
	return 0
}

// takeLocal takes --local out of args, and reports whether it was there.
func takeLocal(args []string) (bool, []string) {
	local := false
	var rest []string
	for _, arg := range args {
		if arg == "--local" {
			local = true
		} else {
			rest = append(rest, arg)
		}
	}
	return local, rest
}

// envSuffixName names the env suffix's line in dv config's listing.
const envSuffixName = "env suffix"

// listConfig prints the settings that apply where dv stands, in two
// sections with their files: this context's, then those for all contexts.
// Each value says where it comes from, and a setting for all contexts says
// when this context overrides it. Paths start with ~ under the home
// directory; dv config <key> prints a value exactly. A setting written on
// several lines continues under its first.
func listConfig(cfg *config.Config, location config.Location) int {
	in, inContext := location.(config.InContext)
	shared, err := config.SharedFile()
	if err != nil {
		return fail(err)
	}
	width := len(envSuffixName)
	for _, spec := range config.Specs {
		width = max(width, len(spec.Key))
	}
	printSetting := func(name, value, source string) {
		lines := strings.Split(value, "\n")
		fmt.Printf("  %-*s  %s  (%s)\n", width, name, lines[0], source)
		for _, line := range lines[1:] {
			fmt.Printf("  %-*s  %s\n", width, "", line)
		}
	}

	if inContext {
		fmt.Printf("%s: %s\n", in.Context.Name(), tildify(in.Context.File().Path))
		for _, spec := range config.Specs {
			value := cfg.Get(spec.Key)
			if spec.Kind == config.KindPath {
				value.Value = tildify(value.Value)
			}
			switch {
			case spec.Scope == config.ScopeContext:
				printSetting(string(spec.Key), value.Value, value.SourceLabel())
			case cfg.Overridden(spec.Key):
				printSetting(string(spec.Key), value.Value, value.SourceLabel()+", over all contexts' "+firstLine(cfg.Shared(spec.Key).Value))
			}
		}
		suffix, _, err := in.Context.EnvSuffix()
		if err != nil {
			return fail(err)
		}
		lines := 0
		if text := strings.TrimRight(suffix, "\n"); strings.TrimSpace(text) != "" {
			lines = strings.Count(text, "\n") + 1
		}
		printSetting(envSuffixName, counted(lines, "line", "lines"), "dv config env edits "+tildify(in.Context.EnvSuffixPath()))
		fmt.Println()
	}

	fmt.Printf("all contexts: %s\n", tildify(shared.Path))
	for _, spec := range config.Specs {
		if spec.Scope != config.ScopeShared {
			continue
		}
		value := cfg.Shared(spec.Key)
		source := value.SourceLabel()
		if inContext && cfg.Overridden(spec.Key) {
			source += "; " + in.Context.Name() + " overrides it"
		}
		if spec.EnvVar != "" && os.Getenv(spec.EnvVar) != "" {
			source += "; $" + spec.EnvVar + " applies instead"
		}
		printSetting(string(spec.Key), value.Value, source)
	}
	if !inContext {
		fmt.Fprintln(os.Stderr, "Not in a context, so dv lists only the settings for all contexts.")
	}
	return 0
}

// firstLine is text up to its first line break.
func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// editEnvSuffix opens a draft of the context's env suffix in $EDITOR and,
// once the editor closes having changed it, saves it and rewrites every
// worktree's .env that holds what dv wrote with the suffix before,
// reporting any other.
func (s *session) editEnvSuffix(location config.Location) int {
	in, ok := location.(config.InContext)
	if !ok {
		return fail(errors.New("the env suffix belongs to a context: run dv config env inside one, or pass --ctx"))
	}
	suffixEdit, err := in.Context.BeginEnvSuffixEdit()
	if err != nil {
		return fail(err)
	}
	draft, err := suffixEdit.Draft()
	if err != nil {
		return fail(err)
	}
	path := in.Context.EnvSuffixPath()
	edit, editor := draft.Editor(s.ctx)
	edit.Stdin, edit.Stdout, edit.Stderr = os.Stdin, os.Stdout, os.Stderr
	editorErr := edit.Run()
	_, changed, err := draft.Finish()
	switch {
	case err != nil:
		return fail(err)
	case editorErr != nil && !changed:
		return fail(fmt.Errorf("%s did not finish (%w), so dv synced nothing; the env suffix is %s", editor, editorErr, path))
	case editorErr != nil:
		fmt.Fprintf(os.Stderr, "warning: %s did not finish (%v), but it saved the env suffix, so dv syncs with what it saved\n", editor, editorErr)
	case !changed:
		fmt.Println("The env suffix is unchanged.")
		return 0
	}

	report, synced, err := s.syncAfterSuffixEdit(in.Context, suffixEdit.Before)
	switch {
	case err != nil:
		return fail(err)
	case !synced:
		fmt.Printf("Saved the env suffix. syncEnv is off for %s, so no .env changed; dv config syncEnv true turns it on.\n", in.Context.Name())
		return 0
	}
	return printSyncReport(report)
}

// syncAfterSuffixEdit brings every worktree's .env in line with the env
// suffix just changed from before, when syncEnv is on: it rewrites only a
// .env that holds what dv wrote with the suffix before, and dates every
// other after the change, so no later automatic sync overwrites it. It
// reports false, syncing nothing, when syncEnv is off.
func (s *session) syncAfterSuffixEdit(dvContext config.Context, before string) (report pool.SyncReport, synced bool, err error) {
	repo, err := s.open(dvContext)
	if err != nil {
		return pool.SyncReport{}, false, err
	}
	if !repo.Config.Bool(config.KeySyncEnv) {
		return pool.SyncReport{}, false, nil
	}
	paths, err := s.syncTargets(repo)
	if err != nil {
		return pool.SyncReport{}, false, err
	}
	return repo.SyncEnvAfterSuffixEdit(paths, before), true, nil
}
