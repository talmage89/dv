package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Template places a new context's clone and pool directory relative to the
// directory the clone sits in, and names its pooled worktrees. Its lines use
// two placeholders: {pool}, the name set-up asks for, and {repo}, the
// clone's directory name. A template only fills a new context's first
// settings: main, root and prefix.
type Template struct {
	Name   string
	Main   string // where the clone goes
	Root   string // the pool directory
	Prefix string // the pooled worktrees' directory prefix
	// File is the file one of your templates was read from. A built-in
	// template has none.
	File string
}

// The placeholders a template's lines may use.
const (
	PoolPlaceholder = "{pool}"
	RepoPlaceholder = "{repo}"
)

// The built-in templates' names. DefaultTemplate is the one set-up offers
// first unless the template setting names another.
const (
	TemplateNested  = "nested"
	TemplateBeside  = "beside"
	TemplateMain    = "main"
	DefaultTemplate = TemplateNested
)

// builtinTemplates are the templates every user has, in the order set-up
// offers them.
var builtinTemplates = []Template{
	{Name: TemplateNested, Main: "{pool}/{repo}", Root: "{pool}", Prefix: defaultPrefix},
	{Name: TemplateBeside, Main: "{repo}", Root: "{pool}", Prefix: defaultPrefix},
	{Name: TemplateMain, Main: "{pool}/main", Root: "{pool}", Prefix: defaultPrefix},
}

// builtinDescriptions say in a few words what each built-in template does.
var builtinDescriptions = map[string]string{
	TemplateNested: "one pool directory holds the clone and its worktrees",
	TemplateBeside: "today's layout: the clone stays put, the pool sits beside it",
	TemplateMain:   "nested, with the clone named main",
}

// Description says in a few words what the template does, for set-up to
// show beside its name.
func (t Template) Description() string {
	if t.File != "" {
		return "yours, from " + t.File
	}
	return builtinDescriptions[t.Name]
}

// UsesPool reports whether the template places anything by the pool name,
// so set-up needs one.
func (t Template) UsesPool() bool {
	return slices.ContainsFunc([]string{t.Main, t.Root, t.Prefix}, func(line string) bool {
		return strings.Contains(line, PoolPlaceholder)
	})
}

// Filled is the template with its placeholders replaced: main and root as
// paths relative to the directory the clone sits in, and the prefix.
func (t Template) Filled(pool, repo string) (main, root, prefix string) {
	fill := strings.NewReplacer(PoolPlaceholder, pool, RepoPlaceholder, repo)
	return filepath.FromSlash(fill.Replace(t.Main)), filepath.FromSlash(fill.Replace(t.Root)), fill.Replace(t.Prefix)
}

// Matches reports whether the context laid out as registration, whose clone
// was first named repo, is where the template puts things for some pool
// name.
func (t Template) Matches(registration Registration, repo string) bool {
	quotedPool, quotedRepo := regexp.QuoteMeta(PoolPlaceholder), regexp.QuoteMeta(RepoPlaceholder)
	pattern := strings.NewReplacer(quotedPool, `([^`+regexp.QuoteMeta(string(filepath.Separator))+`]+)`, quotedRepo, regexp.QuoteMeta(repo)).
		Replace(regexp.QuoteMeta(filepath.FromSlash(t.Root)))
	rootPattern, err := regexp.Compile("^" + pattern + "$")
	if err != nil {
		return false
	}
	for base := filepath.Dir(registration.Root); ; base = filepath.Dir(base) {
		relative, err := filepath.Rel(base, registration.Root)
		if match := rootPattern.FindStringSubmatch(relative); err == nil && match != nil {
			pool := ""
			if len(match) > 1 {
				pool = match[1]
			}
			main, root, prefix := t.Filled(pool, repo)
			if filepath.Join(base, main) == registration.Main && filepath.Join(base, root) == registration.Root && prefix == registration.Prefix {
				return true
			}
		}
		if filepath.Dir(base) == base {
			return false
		}
	}
}

// templatesDir holds your own templates, one file per template, named after
// it.
func templatesDir() (string, error) { return settingsPath("templates") }

// Templates lists every template set-up offers: the built-in ones, then
// yours by name. A file of yours that is not a valid template is left out
// and reported among the errors, naming its file and line, so one bad file
// never hides the others.
func Templates() ([]Template, []error, error) {
	all := slices.Clone(builtinTemplates)
	dir, err := templatesDir()
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var invalid []error
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		template, err := readTemplate(filepath.Join(dir, entry.Name()))
		if err != nil {
			invalid = append(invalid, err)
			continue
		}
		all = append(all, template)
	}
	return all, invalid, nil
}

// LookupTemplate returns the template named name: a built-in one, or yours
// in templates/<name>. A file of yours that is not a valid template is an
// error naming its file and line.
func LookupTemplate(name string) (Template, error) {
	for _, builtin := range builtinTemplates {
		if builtin.Name == name {
			return builtin, nil
		}
	}
	dir, err := templatesDir()
	if err != nil {
		return Template{}, err
	}
	path := filepath.Join(dir, name)
	validName := name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsRune(name, filepath.Separator)
	if info, err := os.Stat(path); validName && err == nil && !info.IsDir() {
		return readTemplate(path)
	}
	known, _, err := Templates()
	if err != nil {
		return Template{}, err
	}
	names := make([]string, len(known))
	for i, template := range known {
		names[i] = template.Name
	}
	return Template{}, fmt.Errorf("no template is named %q; the templates are %s, and yours go in %s", name, strings.Join(names, ", "), dir)
}

// TemplateError is what is wrong with a template file, at a line of it, or
// with the file as a whole when Line is 0.
type TemplateError struct {
	File string
	Line int
	Err  error
}

func (e *TemplateError) Error() string {
	if e.Line == 0 {
		return fmt.Sprintf("%s: %v", e.File, e.Err)
	}
	return fmt.Sprintf("%s:%d: %v", e.File, e.Line, e.Err)
}

func (e *TemplateError) Unwrap() error { return e.Err }

// The keys a template file sets, one per line: the key, then its value.
//
//	# the clone and its worktrees in one directory, the worktrees in wt/
//	main    {pool}/{repo}
//	root    {pool}/wt
//	prefix  w
//
// Blank lines and lines starting with # are ignored. main and root are
// required; prefix defaults to dev-.
const (
	templateMain   = "main"
	templateRoot   = "root"
	templatePrefix = "prefix"
)

// readTemplate reads and checks the template file at path.
func readTemplate(path string) (Template, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Template{}, &TemplateError{File: path, Err: err}
	}
	template := Template{Name: filepath.Base(path), File: path}
	if slices.ContainsFunc(builtinTemplates, func(builtin Template) bool { return builtin.Name == template.Name }) {
		return Template{}, &TemplateError{File: path, Err: fmt.Errorf("%s is a built-in template's name; rename the file", template.Name)}
	}
	setAt := map[string]int{}
	lines := bufio.NewScanner(bytes.NewReader(data))
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key := strings.Fields(line)[0]
		value := strings.TrimSpace(line[len(key):])
		atLine := func(err error) error { return &TemplateError{File: path, Line: number, Err: err} }
		if earlier, set := setAt[key]; set {
			return Template{}, atLine(fmt.Errorf("%s is set again; line %d set it first", key, earlier))
		}
		if value == "" {
			return Template{}, atLine(fmt.Errorf("%s needs a value", key))
		}
		if err := checkPlaceholders(value); err != nil {
			return Template{}, atLine(err)
		}
		switch key {
		case templateMain, templateRoot:
			if err := checkTemplatePath(value); err != nil {
				return Template{}, atLine(fmt.Errorf("%s %w", key, err))
			}
		case templatePrefix:
			if strings.Contains(value, "/") {
				return Template{}, atLine(errors.New("prefix names directories inside the root, so it cannot contain /"))
			}
		default:
			return Template{}, atLine(fmt.Errorf("unknown key %q; a template has main, root and prefix lines", key))
		}
		setAt[key] = number
		switch key {
		case templateMain:
			template.Main = value
		case templateRoot:
			template.Root = value
		case templatePrefix:
			template.Prefix = value
		}
	}
	if err := lines.Err(); err != nil {
		return Template{}, &TemplateError{File: path, Err: err}
	}

	for _, required := range []string{templateMain, templateRoot} {
		if _, set := setAt[required]; !set {
			return Template{}, &TemplateError{File: path, Err: fmt.Errorf("it has no %s line", required)}
		}
	}
	if template.Prefix == "" {
		template.Prefix = defaultPrefix
	}
	if err := CheckLayout(template.Main, template.Root); err != nil {
		return Template{}, &TemplateError{File: path, Line: setAt[templateRoot], Err: err}
	}
	return template, nil
}

// checkPlaceholders refuses a value with braces that are not {pool} or
// {repo}.
func checkPlaceholders(value string) error {
	rest := strings.NewReplacer(PoolPlaceholder, "", RepoPlaceholder, "").Replace(value)
	if strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("%q uses a placeholder dv does not know; a template uses %s and %s", value, PoolPlaceholder, RepoPlaceholder)
	}
	return nil
}

// checkTemplatePath refuses a main or root value that is not a path inside
// the directory the clone sits in.
func checkTemplatePath(value string) error {
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "~") {
		return fmt.Errorf("%q must be relative to the directory the clone is in", value)
	}
	for segment := range strings.SplitSeq(value, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("%q must name directories inside the one the clone is in, without empty, . or .. parts", value)
		}
	}
	return nil
}

// CheckLayout refuses a layout whose pool directory is the clone or inside
// it, where the clone's working tree would hold its own worktrees. It
// applies to a template's lines, and to them filled in for one clone, where
// a pool name equal to the clone's name can make them meet.
func CheckLayout(main, root string) error {
	main, root = filepath.ToSlash(main), filepath.ToSlash(root)
	if root == main || strings.HasPrefix(root, main+"/") {
		return fmt.Errorf("the pool directory %s would be the clone %s or inside it", root, main)
	}
	return nil
}
