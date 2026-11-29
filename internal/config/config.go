// Package config resolves dv's settings and the contexts they belong to.
//
// A context is a repository dv manages. Every setting lives in the settings
// directory (see Dir), in git's config syntax under [dv], read and written
// with `git config --file`: the shared file holds the settings for all
// contexts, and each context's own file holds its per-context settings and
// can override any shared one. A setting comes from, in order: its
// environment variable (when it has one), the context's file, the shared file
// (shared settings only), or a built-in default.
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
	"sync"
)

// Source says where a resolved value came from.
type Source int

const (
	SourceDefault Source = iota
	SourceShared         // the shared settings file
	SourceContext        // the context's own settings file
	SourceEnv
)

// Value is a resolved setting. A setting written on several lines, such as
// jump, resolves to its lines joined by newlines.
type Value struct {
	Value  string
	Source Source
	EnvVar string // set when Source == SourceEnv
}

// SourceLabel is a short human description of where the value came from.
func (v Value) SourceLabel() string {
	switch v.Source {
	case SourceEnv:
		return "$" + v.EnvVar
	case SourceContext:
		return "this context"
	case SourceShared:
		return "all contexts"
	default:
		return "default"
	}
}

// Config is every setting as it applies in one place: inside a context, or
// outside every context, where only shared settings have stored values.
type Config struct {
	values     map[Key]Value // each setting's value from its environment variable or a file
	shared     map[Key]Value // the shared file's values
	overridden map[Key]bool  // shared settings the context's own file sets
	defaults   *defaults     // each default worked out once, since some run git
}

// defaults remembers each setting's default once it is worked out. A
// screen redraws many times a second, and the defaults of base and emails
// run git, so working them out on every read would make each keypress wait
// on git. The settings are loaded again whenever they change.
type defaults struct {
	mutex  sync.Mutex
	values map[Key]string
}

// Load resolves every setting as it applies inside the context. Environment
// overrides apply, since they are meant for the context dv works in; where
// another context lives comes from Context.Registration.
func Load(ctx context.Context, dvContext Context) (*Config, error) {
	shared, err := readShared(ctx)
	if err != nil {
		return nil, err
	}
	own, err := readFile(ctx, dvContext.File().Path)
	if err != nil {
		return nil, err
	}
	return stored(shared, own).withEnvironment(), nil
}

// LoadShared resolves the settings for all contexts, as they apply outside
// any context, where no file supplies per-context settings.
func LoadShared(ctx context.Context) (*Config, error) {
	shared, err := readShared(ctx)
	if err != nil {
		return nil, err
	}
	return stored(shared, nil).withEnvironment(), nil
}

func readShared(ctx context.Context) (map[string][]string, error) {
	file, err := SharedFile()
	if err != nil {
		return nil, err
	}
	return readFile(ctx, file.Path)
}

// stored resolves each setting from the files alone: a context's own file,
// else, for a shared setting, the shared file.
func stored(shared, own map[string][]string) *Config {
	settings := &Config{
		values:     map[Key]Value{},
		shared:     map[Key]Value{},
		overridden: map[Key]bool{},
		defaults:   &defaults{values: map[Key]string{}},
	}
	for _, spec := range Specs {
		name := strings.ToLower(string(spec.Key))
		isShared := spec.Scope == ScopeShared
		ownValue, inOwn := storedValue(spec, own[name])
		// A per-context setting written into the shared file by hand never
		// applies.
		sharedValue, inShared := storedValue(spec, shared[name])
		inShared = inShared && isShared

		if inShared {
			settings.shared[spec.Key] = Value{Value: sharedValue, Source: SourceShared}
		}
		switch {
		case inOwn:
			settings.values[spec.Key] = Value{Value: ownValue, Source: SourceContext}
			settings.overridden[spec.Key] = isShared
		case inShared:
			settings.values[spec.Key] = settings.shared[spec.Key]
		}
	}
	return settings
}

// withEnvironment puts each setting's environment variable, when it is set,
// over the value the files give.
func (c *Config) withEnvironment() *Config {
	for _, spec := range Specs {
		if spec.EnvVar == "" {
			continue
		}
		if value := os.Getenv(spec.EnvVar); value != "" {
			c.values[spec.Key] = Value{Value: value, Source: SourceEnv, EnvVar: spec.EnvVar}
		}
	}
	return c
}

// storedValue turns the lines a file holds for a setting into its value. A
// single-valued setting written twice takes the last line, as git does. An
// empty value counts as unset.
func storedValue(spec Spec, lines []string) (string, bool) {
	var nonEmpty []string
	for _, line := range lines {
		if line != "" {
			nonEmpty = append(nonEmpty, line)
		}
	}
	switch {
	case len(nonEmpty) == 0:
		return "", false
	case spec.Kind == KindPlaces:
		return strings.Join(nonEmpty, "\n"), true
	case spec.Kind == KindPath:
		return ExpandHome(nonEmpty[len(nonEmpty)-1]), true
	default:
		return nonEmpty[len(nonEmpty)-1], true
	}
}

// Get resolves key as it applies here, falling back to its default.
func (c *Config) Get(key Key) Value {
	if value, ok := c.values[key]; ok {
		return value
	}
	return c.defaultValue(key)
}

// Shared resolves key as it applies to every context: the shared file's
// value, else its default. Neither this context's override nor an
// environment variable applies. A per-context setting has no shared value, so
// it resolves to its default.
func (c *Config) Shared(key Key) Value {
	if value, ok := c.shared[key]; ok {
		return value
	}
	return c.defaultValue(key)
}

// Overridden reports whether this context's own file sets the shared setting
// key, so the value for all contexts does not apply here.
func (c *Config) Overridden(key Key) bool { return c.overridden[key] }

func (c *Config) defaultValue(key Key) Value {
	spec, _ := SpecFor(key)
	if spec.Default == nil {
		return Value{Source: SourceDefault}
	}
	c.defaults.mutex.Lock()
	value, known := c.defaults.values[key]
	c.defaults.mutex.Unlock()
	if !known {
		// Worked out unlocked, since one default may read another.
		value = spec.Default(c)
		c.defaults.mutex.Lock()
		c.defaults.values[key] = value
		c.defaults.mutex.Unlock()
	}
	return Value{Value: value, Source: SourceDefault}
}

// String is shorthand for Get(key).Value.
func (c *Config) String(key Key) string { return c.Get(key).Value }

// Bool parses a boolean setting; unparseable values count as the default.
func (c *Config) Bool(key Key) bool {
	b, err := strconv.ParseBool(c.String(key))
	if err != nil {
		spec, _ := SpecFor(key)
		b, _ = strconv.ParseBool(spec.Default(c))
	}
	return b
}

// Int parses an integer setting, clamped to at least 1.
func (c *Config) Int(key Key) int {
	n, err := strconv.Atoi(c.String(key))
	if err != nil || n < 1 {
		spec, _ := SpecFor(key)
		n, _ = strconv.Atoi(spec.Default(c))
	}
	return max(n, 1)
}

// List returns the options a KindChoiceList setting turns on, in the order
// the spec lists them. A value naming none of them counts as the default.
func (c *Config) List(key Key) []string {
	spec, _ := SpecFor(key)
	if chosen, unknown := parseList(spec, c.String(key)); len(chosen) > 0 && len(unknown) == 0 {
		return chosen
	}
	chosen, _ := parseList(spec, spec.Default(c))
	return chosen
}

// JumpPlaces returns the places jump mode offers. A stored value that does
// not parse counts as the default, so a hand-edited mistake cannot leave jump
// mode empty.
func (c *Config) JumpPlaces() []JumpPlace {
	if places, err := parseJumpPlaces(c.String(KeyJump)); err == nil && len(places) > 0 {
		return places
	}
	spec, _ := SpecFor(KeyJump)
	places, _ := parseJumpPlaces(spec.Default(c))
	return places
}

// File is one settings file: the shared one, or a context's own.
type File struct {
	Path string
	// ownedByContext is true for a context's own file, which holds
	// per-context settings as well as overrides of shared ones.
	ownedByContext bool
}

// SharedFile is the file holding the settings for all contexts.
func SharedFile() (File, error) {
	path, err := settingsPath("config")
	if err != nil {
		return File{}, err
	}
	return File{Path: path}, nil
}

// Set validates value for key and writes it to file. Writing a shared setting
// to a context's file overrides it for that context only. A per-context
// setting can only be written to a context's file.
func Set(ctx context.Context, file File, key Key, value string) error {
	spec, err := writableSpec(file, key)
	if err != nil {
		return err
	}
	values, err := spec.normalize(ctx, value)
	if err != nil {
		return err
	}
	if err := file.ready(key); err != nil {
		return err
	}
	placesContext := key == KeyMain || key == KeyRoot
	if file.ownedByContext && placesContext {
		return setPlacement(ctx, file, key, values[0])
	}
	return writeValues(ctx, file.Path, key, values)
}

// setPlacement writes where a context lives, its main clone or its pool
// directory, after refusing a value another context already has, by the rule
// Register applies: dv could not tell two such contexts apart. Like Register,
// it refuses any value while a context's settings file cannot be read, since
// that context may hold it. It holds the settings lock, so no registration
// claims the value meanwhile.
func setPlacement(ctx context.Context, file File, key Key, value string) error {
	unlock, err := lockSettings()
	if err != nil {
		return err
	}
	defer unlock()
	existing, err := readRegistrations(ctx)
	if err != nil {
		return err
	}
	if err := existing.refuseUnreadable("dv changes no context's " + string(key)); err != nil {
		return err
	}
	others := existing.except(filepath.Dir(file.Path))
	switch key {
	case KeyMain:
		err = others.refuseRepository(ctx, value)
	case KeyRoot:
		err = others.refuseRoot(value)
	}
	if err != nil {
		return err
	}
	return writeValues(ctx, file.Path, key, []string{value})
}

// ready makes sure a write of key can go into the file. The shared file's
// directory is created as needed. A context's directory is not, so a context
// forgotten while a screen still held it stays forgotten.
func (f File) ready(key Key) error {
	dir := filepath.Dir(f.Path)
	if !f.ownedByContext {
		return os.MkdirAll(dir, 0o755)
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is no longer a context, so dv did not save %s; set it up again to keep settings for it", filepath.Base(dir), key)
	}
	return nil
}

// Unset removes key from file, so the next file in its precedence decides.
// Unsetting a key that is not set is not an error.
func Unset(ctx context.Context, file File, key Key) error {
	if _, err := writableSpec(file, key); err != nil {
		return err
	}
	return removeKey(ctx, file.Path, key)
}

func writableSpec(file File, key Key) (Spec, error) {
	spec, ok := SpecFor(key)
	if !ok {
		return Spec{}, fmt.Errorf("unknown setting %q", key)
	}
	if spec.Scope == ScopeContext && !file.ownedByContext {
		return Spec{}, fmt.Errorf("%s is a per-context setting, so it belongs in a context's settings, not in %s", key, file.Path)
	}
	return spec, nil
}

// setting is one setting's lines, checked and normalized as Set stores them.
type setting struct {
	key   Key
	lines []string
}

// normalizeSetting checks value for key as Set does.
func normalizeSetting(ctx context.Context, key Key, value string) (setting, error) {
	spec, ok := SpecFor(key)
	if !ok {
		return setting{}, fmt.Errorf("unknown setting %q", key)
	}
	lines, err := spec.normalize(ctx, value)
	return setting{key: key, lines: lines}, err
}

// normalize checks value against the spec's kind and returns the lines to
// store: one for every kind but KindPlaces, which stores one per place.
func (s Spec) normalize(ctx context.Context, value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, fmt.Errorf("%s needs a value; unset it to use the default", s.Key)
	}
	switch s.Kind {
	case KindBool:
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("%s must be true or false", s.Key)
		}
		return []string{strconv.FormatBool(parsed)}, nil
	case KindCount:
		count, err := strconv.Atoi(value)
		if err != nil || count < 1 {
			return nil, fmt.Errorf("%s must be a positive number", s.Key)
		}
		return []string{strconv.Itoa(count)}, nil
	case KindChoice:
		if !slices.Contains(s.Options, value) {
			return nil, fmt.Errorf("%s must be one of %s", s.Key, strings.Join(s.Options, ", "))
		}
		return []string{value}, nil
	case KindChoiceList:
		chosen, unknown := parseList(s, value)
		if len(unknown) > 0 || len(chosen) == 0 {
			return nil, fmt.Errorf("%s takes any of %s, comma-separated", s.Key, strings.Join(s.Options, ", "))
		}
		return []string{joinList(chosen)}, nil
	case KindPlaces:
		places, err := parseJumpPlaces(value)
		if err != nil {
			return nil, err
		}
		lines := make([]string, len(places))
		for i, place := range places {
			lines[i] = place.String()
		}
		return lines, nil
	case KindPath:
		return s.normalizePath(ctx, value)
	}
	if s.Key == KeyTemplate {
		if _, err := LookupTemplate(value); err != nil {
			return nil, err
		}
	}
	if s.Key == KeyPrefix && strings.ContainsRune(value, filepath.Separator) {
		return nil, fmt.Errorf("prefix names directories inside the root, so it cannot contain %c", filepath.Separator)
	}
	return []string{value}, nil
}

func (s Spec) normalizePath(ctx context.Context, value string) ([]string, error) {
	path, err := filepath.Abs(ExpandHome(value))
	if err != nil {
		return nil, err
	}
	if s.Key == KeyMain {
		main, err := mainWorktree(ctx, path)
		if err != nil {
			return nil, err
		}
		path = main
	}
	return []string{path}, nil
}

// parseList splits a comma- or space-separated list into the spec's options
// it names, in the spec's order, and the words that name none.
func parseList(spec Spec, value string) (chosen, unknown []string) {
	named := map[string]bool{}
	for _, word := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if slices.Contains(spec.Options, word) {
			named[word] = true
		} else {
			unknown = append(unknown, word)
		}
	}
	for _, option := range spec.Options {
		if named[option] {
			chosen = append(chosen, option)
		}
	}
	return chosen, unknown
}

func joinList(options []string) string { return strings.Join(options, ", ") }

// TildifyWithin writes home, and every path under it, in text with ~. home
// counts where a path or a word ends after it, so a longer name that starts
// the same stays as it is. An empty home leaves text as it is.
func TildifyWithin(text, home string) string {
	if home == "" {
		return text
	}
	var shortened strings.Builder
	for {
		before, after, found := strings.Cut(text, home)
		if !found {
			shortened.WriteString(text)
			return shortened.String()
		}
		shortened.WriteString(before)
		if endsPath(after) {
			shortened.WriteString("~")
		} else {
			shortened.WriteString(home)
		}
		text = after
	}
}

// endsPath reports whether rest, the text after a path, starts where that
// path ends: at a separator, a space, the end, or punctuation that ends a
// sentence or clause.
func endsPath(rest string) bool {
	if rest == "" || rest[0] == filepath.Separator || rest[0] == ' ' || rest[0] == '\n' {
		return true
	}
	if strings.ContainsRune(".,;:)", rune(rest[0])) {
		return len(rest) == 1 || rest[1] == ' ' || rest[1] == '\n'
	}
	return false
}

// ExpandHome expands a leading ~ in a path the user typed to their home
// directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
