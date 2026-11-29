package config

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTemplate(t *testing.T, name, content string) string {
	t.Helper()
	dir, err := templatesDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuiltinTemplatesFillIn(t *testing.T) {
	isolate(t)
	for _, test := range []struct{ name, main, root string }{
		{TemplateNested, "services/api", "services"},
		{TemplateBeside, "api", "services"},
		{TemplateMain, "services/main", "services"},
	} {
		template, err := LookupTemplate(test.name)
		if err != nil {
			t.Fatal(err)
		}
		main, root, prefix := template.Filled("services", "api")
		if main != filepath.FromSlash(test.main) || root != test.root || prefix != "dev-" || !template.UsesPool() || template.Description() == "" {
			t.Errorf("%s: main %q, root %q, prefix %q, description %q", test.name, main, root, prefix, template.Description())
		}
	}
}

func TestYourTemplateIsReadFromItsFile(t *testing.T) {
	isolate(t)
	path := writeTemplate(t, "short", "# worktrees in wt/\n\nmain    {pool}/{repo}\nroot\t{pool}/wt\nprefix  w\n")
	template, err := LookupTemplate("short")
	if err != nil {
		t.Fatal(err)
	}
	main, root, prefix := template.Filled("services", "api")
	if main != filepath.FromSlash("services/api") || root != filepath.FromSlash("services/wt") || prefix != "w" {
		t.Fatalf("main %q, root %q, prefix %q", main, root, prefix)
	}
	if template.Description() != "yours, from "+path {
		t.Fatalf("description %q", template.Description())
	}

	writeTemplate(t, "flat", "main {repo}\nroot {repo}-worktrees\n")
	flat, err := LookupTemplate("flat")
	if err != nil {
		t.Fatal(err)
	}
	if flat.Prefix != "dev-" || flat.UsesPool() {
		t.Fatalf("a template without a prefix line or {pool}: prefix %q, uses pool %v", flat.Prefix, flat.UsesPool())
	}

	all, invalid, err := Templates()
	if err != nil || len(invalid) != 0 {
		t.Fatal(err, invalid)
	}
	var names []string
	for _, listed := range all {
		names = append(names, listed.Name)
	}
	if got := strings.Join(names, " "); got != "nested beside main flat short" {
		t.Fatalf("templates %q", got)
	}
}

// A bad template is reported with its file and the line at fault, and it
// leaves the others listed.
func TestABadTemplateNamesItsFileAndLine(t *testing.T) {
	isolate(t)
	writeTemplate(t, "good", "main {pool}/{repo}\nroot {pool}\n")
	for _, test := range []struct{ name, content, want string }{
		{"typo", "main {pool}/{repo}\n\nmian x\n", ":3: unknown key \"mian\""},
		{"twice", "main a\nroot b\nmain c\n", ":3: main is set again; line 1 set it first"},
		{"empty", "main\n", ":1: main needs a value"},
		{"brace", "main {pool}/{name}\nroot {pool}\n", ":1: \"{pool}/{name}\" uses a placeholder"},
		{"absolute", "main {repo}\nroot /srv/{pool}\n", ":2: root \"/srv/{pool}\" must be relative"},
		{"parent", "main ../{repo}\nroot {pool}\n", ":1: main \"../{repo}\" must name directories inside"},
		{"slash", "main {repo}\nroot {pool}\nprefix a/b\n", ":3: prefix names directories inside the root"},
		{"inside", "main {repo}\nroot {repo}/pool\n", ":2: the pool directory {repo}/pool would be the clone {repo} or inside it"},
		{"noroot", "main {repo}\n", ": it has no root line"},
	} {
		path := writeTemplate(t, test.name, test.content)
		_, err := LookupTemplate(test.name)
		if err == nil || !strings.HasPrefix(err.Error(), path) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %s%s", test.name, err, path, test.want)
		}
	}

	// A file named like a built-in template is reported, and never shadows
	// the built-in one.
	shadow := writeTemplate(t, "nested", "main {repo}\nroot {pool}\n")
	all, invalid, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 || all[3].Name != "good" || len(invalid) != 10 {
		t.Fatalf("listed %d templates, %d invalid: %v", len(all), len(invalid), invalid)
	}
	want := shadow + ": nested is a built-in template's name; rename the file"
	if !slices.ContainsFunc(invalid, func(err error) bool { return err.Error() == want }) {
		t.Fatalf("invalid %v, want one to be %s", invalid, want)
	}
	if nested, err := LookupTemplate(TemplateNested); err != nil || nested.File != "" {
		t.Fatalf("nested: %+v, %v", nested, err)
	}
}

func TestAnUnknownTemplateListsTheKnownOnes(t *testing.T) {
	isolate(t)
	writeTemplate(t, "short", "main {pool}/{repo}\nroot {pool}\n")
	_, err := LookupTemplate("shrot")
	if err == nil || !strings.Contains(err.Error(), "the templates are nested, beside, main, short") {
		t.Fatalf("%v", err)
	}
}

// The template setting takes only a template that exists and reads.
func TestTheTemplateSettingNamesATemplate(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	shared := sharedFile(t)
	if err := Set(ctx, shared, KeyTemplate, "nowhere"); err == nil {
		t.Fatal("set the template to one that does not exist")
	}
	writeTemplate(t, "short", "main {pool}/{repo}\nroot {pool}\n")
	if err := Set(ctx, shared, KeyTemplate, "short"); err != nil {
		t.Fatal(err)
	}
	if got := load(t, unregisteredContext(t, "app")).String(KeyTemplate); got != "short" {
		t.Fatalf("template = %q", got)
	}
}

func TestATemplateMatchesTheLayoutItWouldMake(t *testing.T) {
	isolate(t)
	writeTemplate(t, "short", "main {pool}/{repo}\nroot {pool}/wt\nprefix w\n")
	templates, _, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	code := filepath.FromSlash("/home/me/code")
	for _, test := range []struct {
		layout Registration
		want   []string
	}{
		{Registration{Main: filepath.Join(code, "services", "api"), Root: filepath.Join(code, "services"), Prefix: "dev-"}, []string{TemplateNested}},
		{Registration{Main: filepath.Join(code, "api"), Root: filepath.Join(code, "api-worktrees"), Prefix: "dev-"}, []string{TemplateBeside}},
		{Registration{Main: filepath.Join(code, "services", "main"), Root: filepath.Join(code, "services"), Prefix: "dev-"}, []string{TemplateMain}},
		{Registration{Main: filepath.Join(code, "services", "api"), Root: filepath.Join(code, "services", "wt"), Prefix: "w"}, []string{"short"}},
		{Registration{Main: filepath.Join(code, "services", "api"), Root: filepath.Join(code, "services"), Prefix: "wt-"}, nil},
		{Registration{Main: filepath.Join(code, "api"), Root: filepath.Join(code, "elsewhere", "pool"), Prefix: "dev-"}, nil},
	} {
		var matched []string
		for _, template := range templates {
			if template.Matches(test.layout, "api") {
				matched = append(matched, template.Name)
			}
		}
		if !slices.Equal(matched, test.want) {
			t.Errorf("%+v matches %q, want %q", test.layout, matched, test.want)
		}
	}
}
