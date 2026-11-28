package config_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// locateIn fails the test unless dir resolves into the context named want.
func locateIn(t *testing.T, dir, want string) {
	t.Helper()
	location, _, err := config.Locate(context.Background(), dir)
	if err != nil {
		t.Fatalf("Locate(%s): %v", dir, err)
	}
	in, ok := location.(config.InContext)
	if !ok {
		t.Fatalf("Locate(%s) = %#v, want the context %s", dir, location, want)
	}
	if in.Context.Name() != want {
		t.Fatalf("Locate(%s) = context %s, want %s", dir, in.Context.Name(), want)
	}
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLocateNested(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Nested, 2)
	r.Register("app")
	for _, dir := range []string{
		r.Main,
		mkdir(t, filepath.Join(r.Main, "src", "deep")),
		r.Slot(2),
		r.Root,                                   // the pool directory itself
		mkdir(t, filepath.Join(r.Root, "notes")), // under it, outside any worktree
	} {
		locateIn(t, dir, "app")
	}
}

func TestLocateBeside(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 2)
	r.Register("app")
	for _, dir := range []string{r.Main, mkdir(t, filepath.Join(r.Main, "src")), r.Slot(1), r.Root} {
		locateIn(t, dir, "app")
	}
	// The directory holding both the clone and its pool is in neither.
	if location, _, _ := config.Locate(context.Background(), home); location != (config.Elsewhere{}) {
		t.Fatalf("the clone's parent resolves to %#v", location)
	}
}

func TestLocateWorktreeOutsideThePool(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	r.Register("app")
	outside := filepath.Join(home, "elsewhere", "hotfix")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", outside, "origin/main")
	locateIn(t, outside, "app")
}

func TestLocateSubmoduleInsideAWorktree(t *testing.T) {
	home := testrepo.Isolate(t)
	library := testrepo.Build(t, filepath.Join(home, "library"), testrepo.Beside, 0)
	r := testrepo.Build(t, filepath.Join(home, "project"), testrepo.Beside, 1)
	r.Register("project")
	r.Git(r.Main, "submodule", "add", "-q", library.Main, "vendor/library")
	r.Git(r.Main, "commit", "-qm", "add the library")
	locateIn(t, filepath.Join(r.Main, "vendor", "library"), "project")
}

// git lists a submodule's main worktree as its git directory inside the
// superproject's .git, so the clone dv offers to set up, and would register,
// must come from the submodule's working tree instead.
func TestLocateUnregisteredSubmoduleOffersItsWorkingTree(t *testing.T) {
	home := testrepo.Isolate(t)
	library := testrepo.Build(t, filepath.Join(home, "library"), testrepo.Beside, 0)
	r := testrepo.Build(t, filepath.Join(home, "project"), testrepo.Beside, 0)
	r.Git(r.Main, "submodule", "add", "-q", library.Main, "vendor/library")
	submodule := filepath.Join(r.Main, "vendor", "library")
	for _, dir := range []string{submodule, mkdir(t, filepath.Join(submodule, "docs"))} {
		location, _, err := config.Locate(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if location != (config.InRepository{Main: submodule}) {
			t.Fatalf("Locate(%s) = %#v, want the submodule's working tree %s", dir, location, submodule)
		}
	}
	registered, err := config.Register(context.Background(), config.Beside(submodule))
	if err != nil {
		t.Fatal(err)
	}
	if registration, _ := registered.Registration(context.Background()); registration.Main != submodule {
		t.Fatalf("registered main %s, want %s", registration.Main, submodule)
	}
}

// git lists a clone made with --separate-git-dir by its git directory, which
// has no working tree. dv finds the clone itself from inside it; from a
// linked worktree, where git gives no way to find it, the git directory
// stands in, and Locate still succeeds.
func TestLocateACloneWithASeparateGitDirectory(t *testing.T) {
	home := testrepo.Isolate(t)
	gitDirectory := filepath.Join(home, "git", "app")
	r := testrepo.BuildSeparateGitDir(t, filepath.Join(home, "code"), "app", gitDirectory, 1)
	for dir, want := range map[string]string{
		r.Main:                                  r.Main,
		mkdir(t, filepath.Join(r.Main, "docs")): r.Main,
		r.Slot(1):                               gitDirectory,
	} {
		location, _, err := config.Locate(context.Background(), dir)
		if err != nil {
			t.Fatalf("Locate(%s): %v", dir, err)
		}
		if location != (config.InRepository{Main: want}) {
			t.Fatalf("Locate(%s) = %#v, want the clone at %s", dir, location, want)
		}
	}

	registered, err := config.Register(context.Background(), config.Beside(r.Main))
	if err != nil {
		t.Fatal(err)
	}
	if registration, _ := registered.Registration(context.Background()); registration.Main != r.Main {
		t.Fatalf("registered main %s, want %s", registration.Main, r.Main)
	}
	for _, dir := range []string{r.Main, r.Slot(1)} {
		locateIn(t, dir, "app")
	}
}

func TestLocateUnregisteredRepository(t *testing.T) {
	home := testrepo.Isolate(t)
	registered := testrepo.Build(t, filepath.Join(home, "registered"), testrepo.Beside, 0)
	registered.Register("registered")
	r := testrepo.Build(t, filepath.Join(home, "other"), testrepo.Beside, 1)
	for _, dir := range []string{r.Main, r.Slot(1)} {
		location, _, err := config.Locate(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if location != (config.InRepository{Main: r.Main}) {
			t.Fatalf("Locate(%s) = %#v, want the unregistered repository at %s", dir, location, r.Main)
		}
	}
	location, _, err := config.Locate(context.Background(), mkdir(t, filepath.Join(home, "plain")))
	if err != nil {
		t.Fatal(err)
	}
	if location != (config.Elsewhere{}) {
		t.Fatalf("a plain directory resolves to %#v", location)
	}
}

// The contexts' names run against their depth, so only depth can decide.
func TestLocateDeepestMatchWins(t *testing.T) {
	home := testrepo.Isolate(t)
	outer := testrepo.Build(t, home, testrepo.Nested, 1)
	outer.Register("aa-outer")
	between := mkdir(t, filepath.Join(outer.Root, "inner"))
	inner := testrepo.Build(t, between, testrepo.Nested, 1)
	inner.Register("zz-inner")

	locateIn(t, inner.Slot(1), "zz-inner")
	locateIn(t, inner.Root, "zz-inner") // a pool match deeper than the outer pool
	locateIn(t, between, "aa-outer")
	locateIn(t, outer.Slot(1), "aa-outer")
}

// The deeper of a repository and a pool directory decides: a pool directory
// inside another context's clone is the pool's, while the clone around it
// and the worktrees in it are their own repository's.
func TestAPoolDirectoryBeatsARepositoryAroundIt(t *testing.T) {
	home := testrepo.Isolate(t)
	clone := testrepo.Build(t, home, testrepo.Beside, 0)
	clone.Register("aa-clone")
	pool := mkdir(t, filepath.Join(clone.Main, "pools", "other"))
	other := testrepo.Build(t, filepath.Join(home, "other"), testrepo.Beside, 0)
	if _, err := config.Register(context.Background(), config.Registration{Name: "zz-other", Main: other.Main, Root: pool, Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	pooled := filepath.Join(pool, "dev-1")
	other.Git(other.Main, "worktree", "add", "-q", "--detach", pooled, "origin/main")

	locateIn(t, pool, "zz-other")
	locateIn(t, mkdir(t, filepath.Join(pool, "notes")), "zz-other")
	locateIn(t, filepath.Join(clone.Main, "pools"), "aa-clone")
	locateIn(t, pooled, "zz-other")
}

// A pool directory inside a repository no context holds, such as a home
// directory kept as a git repository, opens its context from the pool
// directory and the plain directories in it, while a clone in that pool
// stays a clone that is not a context, and the context's own clone, should
// its settings file break, refuses there.
func TestAPoolDirectoryInsideAnEnclosingRepositoryOpensItsContext(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, filepath.Join(home, "code"), "app", 1)
	broken := app.Register("app")
	app.Git(home, "init", "-q")
	app.Git(home, "commit", "-q", "--allow-empty", "-m", "dotfiles")
	stray := testrepo.BuildClone(t, app.Root, "docs", 0)

	for _, dir := range []string{app.Root, mkdir(t, filepath.Join(app.Root, "notes")), app.Main, app.Slot(1)} {
		locateIn(t, dir, "app")
	}
	for dir, want := range map[string]string{stray.Main: stray.Main, filepath.Join(home, "code"): home} {
		location, _, err := config.Locate(context.Background(), dir)
		if err != nil || location != (config.InRepository{Main: want}) {
			t.Fatalf("Locate(%s) = %#v, %v; want the clone %s, which no context holds", dir, location, err, want)
		}
	}

	writeFile(t, broken.File().Path, "[dv\n")
	for _, dir := range []string{app.Main, app.Slot(1)} {
		refusesNamingTheBrokenFile(t, dir, app.Main, broken)
	}
}

// A clone no context holds is in no context, even under a context's pool
// directory, so nothing typed there acts on the pool's repository. The pool
// directory and the plain directories in it still open the pool's context.
func TestAnUnregisteredCloneInAPoolIsInNoContext(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Nested, 1)
	r.Register("app")
	stray := testrepo.BuildClone(t, r.Root, "docs", 1)
	for _, dir := range []string{stray.Main, mkdir(t, filepath.Join(stray.Main, "src")), stray.Slot(1)} {
		location, _, err := config.Locate(context.Background(), dir)
		if err != nil {
			t.Fatalf("Locate(%s): %v", dir, err)
		}
		if location != (config.InRepository{Main: stray.Main}) {
			t.Fatalf("Locate(%s) = %#v, want the clone %s, which no context holds", dir, location, stray.Main)
		}
	}
	for _, dir := range []string{r.Root, mkdir(t, filepath.Join(r.Root, "notes")), stray.Root} {
		locateIn(t, dir, "app")
	}
}

// refusesNamingTheBrokenFile fails the test unless Locate refuses dir as the
// clone at main of the context broken, whose settings file cannot be read,
// naming that file.
func refusesNamingTheBrokenFile(t *testing.T, dir, main string, broken config.Context) {
	t.Helper()
	location, _, err := config.Locate(context.Background(), dir)
	want := main + " is the clone of the context " + broken.Name() + ", whose settings file cannot be read: read " + broken.File().Path
	if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "; fix that file or forget the context "+broken.Name()) {
		t.Fatalf("Locate(%s) = %#v, %v; want a refusal starting %q", dir, location, err, want)
	}
}

// A context whose settings file cannot be read still decides where its own
// clone stands: dv refuses there, naming the file, rather than fall through
// to the context whose pool directory holds the clone.
func TestAnUnreadableContextsCloneFallsToNoOuterPool(t *testing.T) {
	home := testrepo.Isolate(t)
	code := filepath.Join(home, "code")
	app := testrepo.BuildClone(t, code, "app", 1)
	broken := app.Register("app")
	mono := testrepo.BuildClone(t, home, "mono", 0)
	if _, err := config.Register(context.Background(), config.Registration{Name: "mono", Main: mono.Main, Root: code, Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	monoWorktree := filepath.Join(code, "dev-1")
	mono.Git(mono.Main, "worktree", "add", "-q", "-b", "mono-feature", monoWorktree, "origin/main")
	locateIn(t, app.Slot(1), "app")

	writeFile(t, broken.File().Path, "[dv\n")
	for _, dir := range []string{app.Main, mkdir(t, filepath.Join(app.Main, "src")), app.Slot(1)} {
		refusesNamingTheBrokenFile(t, dir, app.Main, broken)
	}
	locateIn(t, monoWorktree, "mono")
	locateIn(t, mkdir(t, filepath.Join(code, "notes")), "mono")
}

// A submodule registered as its own context is that context, not its
// superproject's, and stays so once its settings file cannot be read: dv
// refuses there instead of working in the superproject.
func TestAnUnreadableSubmoduleContextFallsToNoSuperproject(t *testing.T) {
	home := testrepo.Isolate(t)
	library := testrepo.BuildClone(t, filepath.Join(home, "upstream"), "library", 0)
	r := testrepo.Build(t, filepath.Join(home, "project"), testrepo.Beside, 1)
	r.Register("project")
	r.Git(r.Main, "submodule", "add", "-q", library.Main, "vendor/library")
	r.Git(r.Main, "commit", "-qm", "add the library")
	submodule := filepath.Join(r.Main, "vendor", "library")
	own, err := config.Register(context.Background(), config.Beside(submodule))
	if err != nil {
		t.Fatal(err)
	}
	locateIn(t, submodule, "library")

	writeFile(t, own.File().Path, "[dv\n")
	refusesNamingTheBrokenFile(t, submodule, submodule, own)
	locateIn(t, r.Main, "project")
	locateIn(t, r.Slot(1), "project")
}

// dv cannot read which repository an unreadable context holds, so it knows
// that context's clone only by the name the clone gives a context: a clone
// whose name the context does not have counts as no context's.
func TestAnUnreadableContextIsKnownByItsClonesName(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	broken, err := config.Register(context.Background(), config.Registration{Name: "my-project", Main: r.Main, Root: r.Root, Prefix: "dev-"})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, broken.File().Path, "[dv\n")
	location, unreadable, err := config.Locate(context.Background(), r.Slot(1))
	if err != nil || location != (config.InRepository{Main: r.Main}) || len(unreadable) != 1 {
		t.Fatalf("Locate = %#v, unreadable %v, %v; want the clone %s with my-project reported", location, unreadable, err, r.Main)
	}
}

func TestRepositoryMatchBeatsPoolMatchAtTheSameDepth(t *testing.T) {
	home := testrepo.Isolate(t)
	clone := testrepo.Build(t, filepath.Join(home, "clone"), testrepo.Beside, 0)
	clone.Register("clone")
	// Another context whose pool directory is exactly the first one's clone.
	other := testrepo.Build(t, filepath.Join(home, "other"), testrepo.Beside, 0)
	if _, err := config.Register(context.Background(), config.Registration{Name: "other", Main: other.Main, Root: clone.Main, Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	locateIn(t, clone.Main, "clone")
}

func TestLocateThroughSymlinks(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "real"), testrepo.Beside, 1)
	poolAlias := filepath.Join(home, "pool-alias")
	if err := os.Symlink(r.Root, poolAlias); err != nil {
		t.Fatal(err)
	}
	// The pool directory is registered through a symlink and located through
	// its real path, and the other way around.
	if _, err := config.Register(context.Background(), config.Registration{Name: "app", Main: r.Main, Root: poolAlias, Prefix: "dev-"}); err != nil {
		t.Fatal(err)
	}
	locateIn(t, r.Root, "app")
	slotAlias := filepath.Join(home, "slot-alias")
	if err := os.Symlink(r.Slot(1), slotAlias); err != nil {
		t.Fatal(err)
	}
	locateIn(t, slotAlias, "app")
	locateIn(t, filepath.Join(poolAlias, "dev-1"), "app")
	// A symlink into the pool, outside any worktree, still resolves to the
	// pool above its target.
	notesAlias := filepath.Join(home, "notes-alias")
	if err := os.Symlink(mkdir(t, filepath.Join(r.Root, "notes")), notesAlias); err != nil {
		t.Fatal(err)
	}
	locateIn(t, notesAlias, "app")
}

func TestSelectByNameOrPath(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	r.Register("app")
	ctx := context.Background()
	for _, selector := range []string{"app", r.Slot(1), filepath.Join(r.Main, "README.md")} {
		location, _, err := config.Select(ctx, selector)
		if err != nil {
			t.Fatalf("Select(%s): %v", selector, err)
		}
		if in, ok := location.(config.InContext); !ok || in.Context.Name() != "app" {
			t.Fatalf("Select(%s) = %#v", selector, location)
		}
	}
	if _, _, err := config.Select(ctx, "no-such-context"); err == nil || !strings.Contains(err.Error(), "no context is named no-such-context") {
		t.Fatalf("an unknown name gave %v", err)
	}
}

func TestResolvePrecedence(t *testing.T) {
	home := testrepo.Isolate(t)
	first := testrepo.Build(t, filepath.Join(home, "first"), testrepo.Beside, 0)
	first.Register("first")
	second := testrepo.Build(t, filepath.Join(home, "second"), testrepo.Beside, 0)
	second.Register("second")
	t.Chdir(first.Main)
	ctx := context.Background()

	resolved := func(selector string) (string, config.Basis) {
		t.Helper()
		location, basis, _, err := config.Resolve(ctx, selector)
		if err != nil {
			t.Fatal(err)
		}
		in, ok := location.(config.InContext)
		if !ok {
			t.Fatalf("Resolve(%q) = %#v", selector, location)
		}
		return in.Context.Name(), basis
	}
	if name, basis := resolved(""); name != "first" || basis != config.FromWorkingDirectory {
		t.Errorf("from the working directory: %s, %v", name, basis)
	}
	t.Setenv(config.SelectorEnvVar, second.Main)
	if name, basis := resolved(""); name != "second" || basis != config.FromEnvironment {
		t.Errorf("with DEV_REPO: %s, %v", name, basis)
	}
	if name, basis := resolved("first"); name != "first" || basis != config.FromSelector {
		t.Errorf("with a selector and DEV_REPO: %s, %v", name, basis)
	}
	t.Setenv(config.SelectorEnvVar, "nowhere")
	if _, _, _, err := config.Resolve(ctx, ""); err == nil || !strings.Contains(err.Error(), "$DEV_REPO") {
		t.Errorf("a DEV_REPO that names nothing gave %v", err)
	}
}

// A working directory deleted under dv, even inside a context's pool, is in
// no context, on macOS too, where the process still reports the path it had.
func TestResolveFromADeletedWorkingDirectory(t *testing.T) {
	r := testrepo.New(t, 1)
	gone := mkdir(t, filepath.Join(r.Root, "gone"))
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	location, basis, _, err := config.Resolve(context.Background(), "")
	if err != nil || location != (config.Elsewhere{}) || basis != config.FromWorkingDirectory {
		t.Fatalf("Resolve = %#v, %v, %v; want Elsewhere from the working directory", location, basis, err)
	}
}

func TestRegisterStoresTheMainWorktree(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	registered, err := config.Register(context.Background(), config.Beside(r.Main))
	if err != nil {
		t.Fatal(err)
	}
	if registered.Name() != "app" {
		t.Errorf("name = %s", registered.Name())
	}
	settings, err := config.Load(context.Background(), registered)
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.Get(config.KeyMain); got.Value != r.Main || got.Source != config.SourceContext {
		t.Errorf("main = %+v", got)
	}
	if got := settings.Get(config.KeyRoot); got.Value != r.Root || got.Source != config.SourceContext {
		t.Errorf("root = %+v, want it written explicitly", got)
	}
	if got := settings.Get(config.KeyPrefix); got.Value != "dev-" || got.Source != config.SourceContext {
		t.Errorf("prefix = %+v, want it written explicitly", got)
	}
}

func TestRegisterRefusesWhatAnotherContextClaims(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "one"), testrepo.Beside, 1)
	r.Register("app")
	other := testrepo.Build(t, filepath.Join(home, "two"), testrepo.Beside, 0)
	ctx := context.Background()
	refused := map[string]config.Registration{
		"a taken name":                  {Name: "app", Main: other.Main, Root: other.Root, Prefix: "dev-"},
		"a registered repository":       {Name: "again", Main: r.Main, Root: other.Root, Prefix: "dev-"},
		"one of its linked worktrees":   {Name: "again", Main: r.Slot(1), Root: other.Root, Prefix: "dev-"},
		"a pool directory in use":       {Name: "two", Main: other.Main, Root: r.Root, Prefix: "dev-"},
		"a name that could be a path":   {Name: "../two", Main: other.Main, Root: other.Root, Prefix: "dev-"},
		"a prefix that names a subpath": {Name: "two", Main: other.Main, Root: other.Root, Prefix: "a/b"},
		"a directory outside git":       {Name: "two", Main: mkdir(t, filepath.Join(home, "plain")), Root: other.Root, Prefix: "dev-"},
	}
	for what, registration := range refused {
		if _, err := config.Register(ctx, registration); err == nil {
			t.Errorf("registered %s", what)
		}
	}
	registered, _, err := config.Contexts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(registered) != 1 {
		t.Fatalf("contexts after refusals = %v", registered)
	}
}

func TestForgetLeavesTheRepositoryAlone(t *testing.T) {
	r := testrepo.New(t, 1)
	if err := r.Context.MarkOpened(); err != nil {
		t.Fatal(err)
	}
	if err := r.Context.Forget(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := config.Lookup("app"); found {
		t.Fatal("the context is still registered")
	}
	if _, err := os.Stat(r.Context.Dir()); !os.IsNotExist(err) {
		t.Fatalf("its directory remains: %v", err)
	}
	opened, _ := config.LastOpened()
	if _, ok := opened["app"]; ok {
		t.Fatal("its recent entry remains")
	}
	for _, dir := range []string{r.Main, r.Slot(1), r.Root} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("forgetting touched %s: %v", dir, err)
		}
	}
	location, _, err := config.Locate(context.Background(), r.Main)
	if err != nil {
		t.Fatal(err)
	}
	if location != (config.InRepository{Main: r.Main}) {
		t.Fatalf("after forgetting, the clone resolves to %#v", location)
	}
	// A screen still holding the context cannot bring it back.
	if err := r.Context.SetEnvSuffix("PORT={name}\n"); err == nil {
		t.Fatal("wrote the env suffix of a forgotten context")
	}
	if _, found, _ := config.Lookup("app"); found {
		t.Fatal("writing the env suffix registered the context again")
	}
	// Saving its own setting or an override of a shared one, as the config
	// screen does, cannot either.
	for key, value := range map[config.Key]string{config.KeySyncEnv: "true", config.KeyPalette: "ember"} {
		err := config.Set(context.Background(), r.Context.File(), key, value)
		if err == nil || !strings.Contains(err.Error(), "app is no longer a context") {
			t.Fatalf("saving %s in a forgotten context: %v", key, err)
		}
	}
	if _, found, _ := config.Lookup("app"); found {
		t.Fatal("saving a setting registered the context again")
	}
}

// Each goroutine opens the lock file itself, so they contend for the lock as
// two dv processes would.
func TestConcurrentWritersKeepEveryChange(t *testing.T) {
	home := testrepo.Isolate(t)
	ctx := context.Background()
	const count = 6
	repos := make([]*testrepo.Repo, count)
	for i := range repos {
		repos[i] = testrepo.Build(t, filepath.Join(home, "repo", string(rune('a'+i))), testrepo.Beside, 0)
	}

	// The same repository registered under several names at once: exactly
	// one registration may win.
	errs := make(chan error, count)
	for i := range count {
		go func() {
			_, err := config.Register(ctx, config.Registration{Name: "name-" + string(rune('a'+i)), Main: repos[0].Main, Root: repos[0].Root, Prefix: "dev-"})
			errs <- err
		}()
	}
	won := 0
	for range count {
		if <-errs == nil {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("%d registrations of one repository succeeded", won)
	}

	var contexts []config.Context
	for _, repo := range repos[1:] {
		contexts = append(contexts, repo.Register(filepath.Base(repo.Dir)))
	}
	done := make(chan error, len(contexts))
	for _, dvContext := range contexts {
		go func() { done <- dvContext.MarkOpened() }()
	}
	for range contexts {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	opened, err := config.LastOpened()
	if err != nil {
		t.Fatal(err)
	}
	for _, dvContext := range contexts {
		if _, ok := opened[dvContext.Name()]; !ok {
			t.Errorf("lost %s's recent entry: %v", dvContext.Name(), opened)
		}
	}
}

// DEV_ROOT overrides the pool directory of the context dv is in; it must not
// change which context that is, or where any context lives.
func TestEnvironmentOverridesNeverDecideTheContext(t *testing.T) {
	home := testrepo.Isolate(t)
	first := testrepo.Build(t, filepath.Join(home, "first"), testrepo.Beside, 1)
	first.Register("first")
	second := testrepo.Build(t, filepath.Join(home, "second"), testrepo.Beside, 1)
	registered := second.Register("second")
	t.Setenv("DEV_ROOT", first.Root)

	locateIn(t, second.Root, "second")
	locateIn(t, first.Root, "first")
	settings, err := config.Load(context.Background(), registered)
	if err != nil {
		t.Fatal(err)
	}
	if got := settings.Get(config.KeyRoot); got.Value != first.Root || got.Source != config.SourceEnv {
		t.Fatalf("inside second, root = %+v, want $DEV_ROOT", got)
	}
	// Where a context lives, as a list of contexts shows it, is its own.
	registration, err := registered.Registration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := (config.Registration{Name: "second", Main: second.Main, Root: second.Root, Prefix: "dev-"}); registration != want {
		t.Fatalf("second's registration = %+v, want %+v", registration, want)
	}
}

// Set-up offers to keep a clone where it is when its worktrees already sit
// where a layout puts them.
func TestLaidOutRecognizesWhereAClonesWorktreesAre(t *testing.T) {
	home := testrepo.Isolate(t)
	ctx := context.Background()
	beside := testrepo.Build(t, filepath.Join(home, "beside"), testrepo.Beside, 1)
	if !config.Beside(beside.Main).LaidOut(ctx) {
		t.Error("a beside pool is not laid out the beside way")
	}
	nested := testrepo.Build(t, filepath.Join(home, "nested"), testrepo.Nested, 1)
	if config.Beside(nested.Main).LaidOut(ctx) {
		t.Error("a nested pool is laid out the beside way")
	}
	if !(config.Registration{Name: "app", Main: nested.Slot(1), Root: nested.Root, Prefix: "dev-"}).LaidOut(ctx) {
		t.Error("a nested pool is not laid out where its own registration puts it")
	}
	if (config.Registration{Name: "app", Main: nested.Main, Root: nested.Root, Prefix: "wt-"}).LaidOut(ctx) {
		t.Error("worktrees under another prefix count")
	}
	empty := testrepo.Build(t, filepath.Join(home, "empty"), testrepo.Beside, 0)
	if config.Beside(empty.Main).LaidOut(ctx) {
		t.Error("a clone with no worktrees is laid out")
	}
}
