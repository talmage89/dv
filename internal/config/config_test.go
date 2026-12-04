package config

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// isolate points HOME, the settings directory and git's global config into a
// temporary directory. These tests cannot use testrepo, which imports this
// package.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{SelectorEnvVar, "DEV_ROOT", "DEV_USER"} {
		t.Setenv(name, "")
	}
	t.Setenv("USER", "fallback")
	return dir
}

// unregisteredContext makes a context's directory without registering a
// repository, for tests of settings alone.
func unregisteredContext(t *testing.T, name string) Context {
	t.Helper()
	dir, err := settingsPath("contexts", name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return Context{name: name, dir: dir}
}

func sharedFile(t *testing.T) File {
	t.Helper()
	file, err := SharedFile()
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func load(t *testing.T, dvContext Context) *Config {
	t.Helper()
	settings, err := Load(context.Background(), dvContext)
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestDirFollowsXDGElseHome(t *testing.T) {
	home := isolate(t)
	t.Setenv("XDG_CONFIG_HOME", "/somewhere/else")
	if dir, _ := Dir(); dir != "/somewhere/else/dv" {
		t.Errorf("with XDG_CONFIG_HOME, Dir = %q", dir)
	}
	// The XDG spec says to ignore a relative path.
	t.Setenv("XDG_CONFIG_HOME", "relative")
	if dir, _ := Dir(); dir != filepath.Join(home, ".config", "dv") {
		t.Errorf("with a relative XDG_CONFIG_HOME, Dir = %q", dir)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if dir, _ := Dir(); dir != filepath.Join(home, ".config", "dv") {
		t.Errorf("without XDG_CONFIG_HOME, Dir = %q", dir)
	}
}

func TestPrecedence(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	app := unregisteredContext(t, "app")
	if settings := load(t, app); settings.Get(KeyUser) != (Value{Value: "fallback", Source: SourceDefault}) || settings.Shared(KeyUser) != settings.Get(KeyUser) {
		t.Fatalf("default user = %+v, for all contexts %+v", settings.Get(KeyUser), settings.Shared(KeyUser))
	}
	if err := Set(ctx, sharedFile(t), KeyUser, "shared"); err != nil {
		t.Fatal(err)
	}
	if user := load(t, app).Get(KeyUser); user.Value != "shared" || user.Source != SourceShared {
		t.Fatalf("shared user = %+v", user)
	}
	if err := Set(ctx, app.File(), KeyUser, "own"); err != nil {
		t.Fatal(err)
	}
	if user := load(t, app).Get(KeyUser); user.Value != "own" || user.Source != SourceContext {
		t.Fatalf("overridden user = %+v", user)
	}
	if user := load(t, unregisteredContext(t, "other")).Get(KeyUser); user.Value != "shared" {
		t.Fatalf("an override leaked into another context: %+v", user)
	}
	t.Setenv("DEV_USER", "fromenv")
	if user := load(t, app).Get(KeyUser); user.Value != "fromenv" || user.Source != SourceEnv {
		t.Fatalf("env user = %+v", user)
	}
	// Under the environment variable, the override and the value for all
	// contexts are still known.
	if settings := load(t, app); !settings.Overridden(KeyUser) || settings.Shared(KeyUser) != (Value{Value: "shared", Source: SourceShared}) {
		t.Fatalf("overridden %v, shared %+v", settings.Overridden(KeyUser), settings.Shared(KeyUser))
	}
	t.Setenv("DEV_USER", "")
	if err := Unset(ctx, app.File(), KeyUser); err != nil {
		t.Fatal(err)
	}
	if settings := load(t, app); settings.Get(KeyUser).Value != "shared" || settings.Overridden(KeyUser) {
		t.Fatalf("after unsetting the override, user = %+v, overridden %v", settings.Get(KeyUser), settings.Overridden(KeyUser))
	}
	if err := Unset(ctx, app.File(), KeyUser); err != nil {
		t.Fatalf("unsetting twice: %v", err)
	}
	shared, err := LoadShared(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if user := shared.Get(KeyUser); user.Value != "shared" || user.Source != SourceShared {
		t.Fatalf("outside a context, user = %+v", user)
	}
}

func TestContextSettingsNeverComeFromTheSharedFile(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	if err := Set(ctx, sharedFile(t), KeyRoot, "/shared/pool"); err == nil {
		t.Fatal("wrote a per-context setting to the shared file")
	}
	// A hand-edited shared file can still hold one; it must not apply.
	app := unregisteredContext(t, "app")
	if err := writeValues(ctx, sharedFile(t).Path, KeyRoot, []string{"/shared/pool"}); err != nil {
		t.Fatal(err)
	}
	if err := writeValues(ctx, sharedFile(t).Path, KeySyncEnv, []string{"true"}); err != nil {
		t.Fatal(err)
	}
	if err := Set(ctx, app.File(), KeyMain, t.TempDir()); err == nil {
		t.Fatal("accepted a main clone that is not a git worktree")
	}
	if err := writeValues(ctx, app.File().Path, KeyMain, []string{"/work/app"}); err != nil {
		t.Fatal(err)
	}
	settings := load(t, app)
	if root := settings.Get(KeyRoot); root.Value != "/work/app-worktrees" || root.Source != SourceDefault {
		t.Errorf("root = %+v, want the default beside the main clone", root)
	}
	if settings.Bool(KeySyncEnv) {
		t.Error("syncEnv came from the shared file")
	}
}

func TestDefaultsDeriveFromTheMainClone(t *testing.T) {
	isolate(t)
	app := unregisteredContext(t, "app")
	if err := writeValues(context.Background(), app.File().Path, KeyMain, []string{"/work/app"}); err != nil {
		t.Fatal(err)
	}
	settings := load(t, app)
	if got := settings.String(KeyRoot); got != "/work/app-worktrees" {
		t.Errorf("root = %q", got)
	}
	if got := settings.String(KeyEnvSource); got != "/work/app-worktrees/.env" {
		t.Errorf("env source = %q", got)
	}
	if got := settings.String(KeyPrefix); got != "dev-" {
		t.Errorf("prefix = %q", got)
	}
	if got := settings.List(KeyPreviewSections); !slices.Equal(got, PreviewSections) {
		t.Errorf("preview sections = %q", got)
	}
	want := []JumpPlace{{"e", "empty", JumpToBase}, {"m", "main", JumpToMain}}
	if got := settings.JumpPlaces(); !slices.Equal(got, want) {
		t.Errorf("jump places = %+v", got)
	}
}

// A screen reads its settings on every redraw, so a default that runs git
// is worked out once per load, not on every read.
func TestADefaultIsWorkedOutOncePerLoad(t *testing.T) {
	dir := isolate(t)
	app := unregisteredContext(t, "app")
	if err := writeValues(context.Background(), app.File().Path, KeyMain, []string{dir}); err != nil {
		t.Fatal(err)
	}
	setEmail := func(email string) {
		t.Helper()
		if out, err := exec.Command("git", "config", "--global", "user.email", email).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, out)
		}
	}
	setEmail("alex@example.com")
	settings := load(t, app)
	if got := settings.String(KeyEmails); got != "alex@example.com" {
		t.Fatalf("emails = %q", got)
	}

	setEmail("sam@example.com")
	if got := settings.String(KeyEmails); got != "alex@example.com" {
		t.Errorf("emails read again = %q, want the value worked out when first read", got)
	}
	if got := load(t, app).String(KeyEmails); got != "sam@example.com" {
		t.Errorf("emails after loading again = %q", got)
	}
}

// Locating dv reads a context's settings file and opening the context reads
// it again, so git lists the file again only once what it holds changes,
// even when it changes in place at the same size.
func TestASettingsFileIsListedAgainOnlyOnceItChanges(t *testing.T) {
	isolate(t)
	app := unregisteredContext(t, "app")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(app.File().Path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	listings := func() int {
		logged, _ := os.ReadFile(calls)
		return strings.Count(string(logged), "--file "+app.File().Path+" --null --list")
	}

	write("[dv]\n\tprefix = aa-\n")
	for range 2 {
		if got := load(t, app).String(KeyPrefix); got != "aa-" {
			t.Fatalf("prefix = %q", got)
		}
	}
	if got := listings(); got != 1 {
		t.Errorf("git listed the unchanged file %d times", got)
	}
	write("[dv]\n\tprefix = bb-\n")
	if got := load(t, app).String(KeyPrefix); got != "bb-" {
		t.Errorf("prefix after the file changed = %q", got)
	}
	if got := listings(); got != 2 {
		t.Errorf("git listed the file %d times by the time it changed once", got)
	}
}

func TestSetValidates(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	app := unregisteredContext(t, "app")
	shared := sharedFile(t)
	rejected := []struct {
		file  File
		key   Key
		value string
	}{
		{app.File(), KeySyncEnv, "maybe"},
		{shared, KeyRunJobs, "0"},
		{shared, KeyPalette, "plaid"},
		{shared, KeyPreviewLayout, "sideways"},
		{shared, KeyPreviewSections, "status, weather"},
		{shared, KeyPreviewSections, " , "},
		{app.File(), KeyJump, "e empty"},
		{app.File(), KeyJump, "ee empty base"},
		{app.File(), KeyJump, "e empty base\nE other main"},
		{app.File(), KeyPrefix, "dev/"},
		{app.File(), KeyBase, "  "},
		{shared, "nope", "x"},
	}
	for _, rejection := range rejected {
		if err := Set(ctx, rejection.file, rejection.key, rejection.value); err == nil {
			t.Errorf("Set(%s, %q) accepted", rejection.key, rejection.value)
		}
	}
	if err := Set(ctx, app.File(), KeySyncEnv, "FALSE"); err != nil {
		t.Fatal(err)
	}
	if load(t, app).Bool(KeySyncEnv) {
		t.Error("syncEnv should be off")
	}
	if err := Set(ctx, shared, KeyPalette, "silver"); err != nil {
		t.Errorf("silver: %v", err)
	}
}

func TestJumpPlacesAreOneLinePerPlace(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	app := unregisteredContext(t, "app")
	if err := Set(ctx, app.File(), KeyJump, "e  empty base\n\nm main main\nr release origin/release\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(app.File().Path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\tjump = "); got != 3 {
		t.Fatalf("file holds %d jump lines, want 3:\n%s", got, data)
	}
	want := []JumpPlace{{"e", "empty", JumpToBase}, {"m", "main", JumpToMain}, {"r", "release", "origin/release"}}
	if got := load(t, app).JumpPlaces(); !slices.Equal(got, want) {
		t.Fatalf("jump places = %+v", got)
	}
	// Setting them again replaces every line rather than adding to them.
	if err := Set(ctx, app.File(), KeyJump, "x exit main"); err != nil {
		t.Fatal(err)
	}
	if got := load(t, app).JumpPlaces(); len(got) != 1 || got[0].Key != "x" {
		t.Fatalf("after replacing, jump places = %+v", got)
	}
	// A hand-edited line that does not parse cannot leave jump mode empty.
	if err := writeValues(ctx, app.File().Path, KeyJump, []string{"nonsense"}); err != nil {
		t.Fatal(err)
	}
	if got := load(t, app).JumpPlaces(); len(got) != 2 || got[0].Target != JumpToBase {
		t.Fatalf("with a broken line, jump places = %+v, want the defaults", got)
	}
}

func TestPreviewSectionsStoreInTheirOwnOrder(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	shared := sharedFile(t)
	if err := Set(ctx, shared, KeyPreviewSections, "files status,files"); err != nil {
		t.Fatal(err)
	}
	settings, err := LoadShared(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.String(KeyPreviewSections); got != "status, files" {
		t.Errorf("stored %q", got)
	}
	if got := settings.List(KeyPreviewSections); !slices.Equal(got, []string{"status", "files"}) {
		t.Errorf("list = %q", got)
	}
}

func TestPathsExpandHome(t *testing.T) {
	home := isolate(t)
	ctx := context.Background()
	app := unregisteredContext(t, "app")
	if err := Set(ctx, app.File(), KeyEnvSource, "~/shared.env"); err != nil {
		t.Fatal(err)
	}
	if got := load(t, app).String(KeyEnvSource); got != filepath.Join(home, "shared.env") {
		t.Errorf("stored env source = %q", got)
	}
	// A hand-edited ~ expands when read.
	if err := writeValues(ctx, app.File().Path, KeyRoot, []string{"~/pool"}); err != nil {
		t.Fatal(err)
	}
	if got := load(t, app).String(KeyRoot); got != filepath.Join(home, "pool") {
		t.Errorf("hand-edited root = %q", got)
	}
}

func TestRecentListsMostRecentlyOpenedFirst(t *testing.T) {
	isolate(t)
	unregisteredContext(t, "first")
	second := unregisteredContext(t, "second")
	unregisteredContext(t, "never")
	path, _ := recentPath()
	earlier := "2001-02-03T04:05:06Z first\n2001-01-01T00:00:00Z forgotten\n"
	if err := os.WriteFile(path, []byte(earlier), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := second.MarkOpened(); err != nil {
		t.Fatal(err)
	}
	registered, _, err := Contexts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, listed := range registered {
		names = append(names, listed.Name())
	}
	if want := []string{"second", "first", "never"}; !slices.Equal(names, want) {
		t.Fatalf("contexts = %q, want %q", names, want)
	}
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	keptFirst := len(lines) == 2 && strings.HasSuffix(lines[0], " second") && lines[1] == "2001-02-03T04:05:06Z first"
	if !keptFirst {
		t.Fatalf("recent file, which should list second, then first, and drop the unregistered forgotten:\n%s", data)
	}
	opened, err := LastOpened()
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(opened["second"]) > time.Minute {
		t.Errorf("second was opened at %v", opened["second"])
	}
}

func TestValidName(t *testing.T) {
	for _, name := range []string{"app", "my-project", "docs.site", "My Project"} {
		if !validName(name) {
			t.Errorf("%q should name a context", name)
		}
	}
	for _, name := range []string{"", ".", "..", ".hidden", "a/b", "tab\there"} {
		if validName(name) {
			t.Errorf("%q should not name a context", name)
		}
	}
}

// A dv with nothing to upgrade writes the shared file without the settings
// lock, so an upgrade never replaces one that appeared while it ran.
func TestUpgradeKeepsASharedFileWrittenMeanwhile(t *testing.T) {
	isolate(t)
	shared := sharedFile(t)
	if err := os.MkdirAll(filepath.Dir(shared.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared.Path, []byte("[dv]\n\tuser = sam\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staged, written, err := olderSettings{"user": "alex"}.stageShared(context.Background(), shared)
	defer os.Remove(staged)
	if err != nil || !slices.Equal(written, []Key{KeyUser}) {
		t.Fatalf("stageShared = %v, %v", written, err)
	}
	if linked, err := linkShared(staged, shared); err != nil || linked {
		t.Fatalf("linkShared = %v, %v; want the shared file kept", linked, err)
	}
	if data, _ := os.ReadFile(shared.Path); string(data) != "[dv]\n\tuser = sam\n" {
		t.Fatalf("shared file = %q", data)
	}
}

// A setting [dev] set is carried over even when it equals the default, so
// it keeps its value if the default changes.
func TestUpgradeCarriesASettingAtItsDefault(t *testing.T) {
	isolate(t)
	shared := sharedFile(t)
	if err := os.MkdirAll(filepath.Dir(shared.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	staged, written, err := olderSettings{"palette": "tide"}.stageShared(context.Background(), shared)
	defer os.Remove(staged)
	if err != nil || !slices.Equal(written, []Key{KeyPalette}) {
		t.Fatalf("stageShared = %v, %v; want palette written", written, err)
	}
	if data, _ := os.ReadFile(staged); !strings.Contains(string(data), "palette = tide") {
		t.Fatalf("staged shared file = %q", data)
	}
}

// Resolve counts a working directory deleted under dv as outside every
// context, and $DEV_REPO still picks one there, so reading and writing
// settings must not depend on it.
func TestSettingsWorkFromADeletedWorkingDirectory(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	app := unregisteredContext(t, "app")
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}

	if err := Set(ctx, app.File(), KeyPrefix, "wt-"); err != nil {
		t.Fatal(err)
	}
	if got := load(t, app).String(KeyPrefix); got != "wt-" {
		t.Fatalf("prefix = %q", got)
	}
	if err := Unset(ctx, app.File(), KeyPrefix); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
}

// A run killed while it held the settings lock leaves its staging behind.
// The next run to take the lock clears it, and no run clears staging while
// another holds the lock and may still be using it.
func TestTakingTheSettingsLockClearsAbandonedStaging(t *testing.T) {
	isolate(t)
	settings, _ := Dir()
	contexts, _ := contextsDir()
	stage := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[dv]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	abandoned := []string{
		filepath.Dir(stage(filepath.Join(contexts, ".new-123", "config"))),
		filepath.Dir(stage(filepath.Join(contexts, ".forget-app", "config"))),
		stage(filepath.Join(settings, "config.new")),
	}
	kept := filepath.Dir(stage(filepath.Join(contexts, "app", "config")))
	app := unregisteredContext(t, "app")
	if err := app.MarkOpened(); err != nil {
		t.Fatal(err)
	}
	for _, path := range abandoned {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("the abandoned %s remains: %v", path, err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("clearing staging removed a context: %v", err)
	}

	unlock, err := lockSettings()
	if err != nil {
		t.Fatal(err)
	}
	inUse := filepath.Dir(stage(filepath.Join(contexts, ".new-456", "config")))
	waiting := make(chan error)
	go func() { waiting <- app.MarkOpened() }()
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(inUse); err != nil {
		t.Fatalf("staging was cleared while another run held the lock: %v", err)
	}
	unlock()
	if err := <-waiting; err != nil {
		t.Fatal(err)
	}
}

// TildifyWithin writes the home directory itself and every path under it
// with ~, and never a longer name that merely starts the same.
func TestTildifyWithinShortensTheHomeDirectoryAndPathsUnderIt(t *testing.T) {
	home := "/home/alex"
	for text, want := range map[string]string{
		home + " is not inside a git clone.":       "~ is not inside a git clone.",
		home + "/code/services already exists.":    "~/code/services already exists.",
		"from " + home + ", or " + home + "/code.": "from ~, or ~/code.",
		"the git working tree " + home + ", so":    "the git working tree ~, so",
		home + "-other/code is elsewhere":          home + "-other/code is elsewhere",
		home + ".d/x":                              home + ".d/x",
		home + "x":                                 home + "x",
	} {
		if got := TildifyWithin(text, home); got != want {
			t.Errorf("TildifyWithin(%q) = %q, want %q", text, got, want)
		}
	}
	if got := TildifyWithin(home+"/code", ""); got != home+"/code" {
		t.Errorf("with no home, TildifyWithin changed the text to %q", got)
	}
}
