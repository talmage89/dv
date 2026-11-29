package config_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

func TestAHiddenCloneNamesItsContextWithoutTheDots(t *testing.T) {
	home := testrepo.Isolate(t)
	clone := testrepo.BuildClone(t, home, ".dotfiles", 0).Main
	registered, err := config.Register(context.Background(), config.Beside(clone))
	if err != nil {
		t.Fatal(err)
	}
	if registered.Name() != "dotfiles" {
		t.Fatalf("the context is named %q", registered.Name())
	}
	locateIn(t, clone, "dotfiles")
}

// Upgrading names the context after the clone the same way, so an older
// pool kept for a hidden clone carries over rather than being refused.
func TestUpgradeCarriesAHiddenClone(t *testing.T) {
	home := testrepo.Isolate(t)
	clone := testrepo.BuildClone(t, home, ".dotfiles", 2).Main
	setOlder(t, "repo", "~/.dotfiles", "syncEnv", "true")
	repository := asContext(t, mustUpgrade(t))
	if repository.Context.Name() != "dotfiles" || repository.Main != clone || repository.Root != clone+"-worktrees" {
		t.Fatalf("repository = %+v", repository)
	}
}

// dv config main and root follow Register's rule: no two contexts share a
// repository or a pool directory, since dv could not tell them apart.
func TestSetRefusesAPlaceAnotherContextHas(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.Build(t, filepath.Join(home, "a"), testrepo.Beside, 1)
	held := app.Register("app")
	docs := testrepo.Build(t, filepath.Join(home, "d"), testrepo.Beside, 1)
	docs.Register("docs")
	ctx := context.Background()
	before := settingsIn(t, held.File().Path)

	for key, value := range map[config.Key]string{config.KeyRoot: docs.Root, config.KeyMain: docs.Slot(1)} {
		if err := config.Set(ctx, held.File(), key, value); err == nil || !strings.Contains(err.Error(), "context docs") {
			t.Errorf("dv config %s %s: %v", key, value, err)
		}
	}
	if after := settingsIn(t, held.File().Path); !slices.Equal(before, after) {
		t.Fatalf("a refused value was written: %v", after)
	}
	locateIn(t, docs.Root, "docs")

	// Its own repository, through any worktree, and a free pool directory
	// are its to take.
	for key, value := range map[config.Key]string{config.KeyMain: app.Slot(1), config.KeyRoot: filepath.Join(home, "pool")} {
		if err := config.Set(ctx, held.File(), key, value); err != nil {
			t.Errorf("dv config %s %s: %v", key, value, err)
		}
	}
}

// Set-up, dv init and dv clone check a plan by Register's rules before they
// move or clone anything, with paths that do not exist yet, and the check
// changes nothing on disk.
func TestCheckAppliesRegistersRulesBeforeAnythingChanges(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.Build(t, filepath.Join(home, "a"), testrepo.Beside, 1)
	app.Register("app")
	clone := testrepo.Build(t, filepath.Join(home, "b"), testrepo.Beside, 0).Main
	ctx := context.Background()
	pool := filepath.Join(home, "project")
	plan := config.Registration{Name: "project", Main: filepath.Join(pool, "project"), Root: pool, Prefix: "dev-"}
	settingsBefore := tree(t, settingsDir(t))

	if err := plan.Check(ctx, clone); err != nil {
		t.Fatalf("Check of a clone that moves into a new pool: %v", err)
	}
	if err := plan.CheckNew(ctx); err != nil {
		t.Fatalf("CheckNew of a clone yet to be made: %v", err)
	}
	if _, err := os.Stat(pool); !os.IsNotExist(err) {
		t.Fatalf("checking made the pool directory: %v", err)
	}
	if after := tree(t, settingsDir(t)); !maps.Equal(settingsBefore, after) {
		t.Fatalf("checking changed the settings directory:\nbefore %v\nafter  %v", settingsBefore, after)
	}

	with := func(change func(*config.Registration)) config.Registration {
		changed := plan
		change(&changed)
		return changed
	}
	refusedEither := map[string]config.Registration{
		"a taken name":                  with(func(r *config.Registration) { r.Name = "app" }),
		"a name that could be a path":   with(func(r *config.Registration) { r.Name = "../project" }),
		"a pool directory in use":       with(func(r *config.Registration) { r.Root = app.Root }),
		"a prefix that names a subpath": with(func(r *config.Registration) { r.Prefix = "a/b" }),
	}
	for what, refused := range refusedEither {
		if err := refused.Check(ctx, clone); err == nil {
			t.Errorf("Check passed %s", what)
		}
		if err := refused.CheckNew(ctx); err == nil {
			t.Errorf("CheckNew passed %s", what)
		}
	}
	refusedClones := map[string]string{
		"a registered repository":     app.Main,
		"one of its linked worktrees": app.Slot(1),
		"a directory outside git":     mkdir(t, filepath.Join(home, "plain")),
	}
	for what, refused := range refusedClones {
		if err := plan.Check(ctx, refused); err == nil {
			t.Errorf("Check passed %s", what)
		}
	}
}

// One context's broken settings file leaves that context out of listing,
// reported with its file, and stops dv only in that context's own clone,
// where it names the file; the context can still be forgotten.
func TestAnUnreadableContextIsLeftOut(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.Build(t, filepath.Join(home, "a"), testrepo.Beside, 1)
	app.Register("app")
	docs := testrepo.BuildClone(t, filepath.Join(home, "d"), "docs", 1)
	broken := docs.Register("docs")
	writeFile(t, broken.File().Path, "[dv\n\tmain = "+docs.Main+"\n")
	ctx := context.Background()
	reportsDocs := func(unreadable []config.UnreadableContext) bool {
		return len(unreadable) == 1 && unreadable[0].Context.Name() == "docs" &&
			strings.Contains(unreadable[0].Err.Error(), broken.File().Path)
	}

	location, unreadable, err := config.Locate(ctx, app.Slot(1))
	if err != nil {
		t.Fatalf("a broken docs file stops dv in app: %v", err)
	}
	if in, ok := location.(config.InContext); !ok || in.Context.Name() != "app" || !reportsDocs(unreadable) {
		t.Fatalf("Locate in app = %#v, unreadable %v", location, unreadable)
	}
	refusesNamingTheBrokenFile(t, docs.Slot(1), docs.Main, broken)
	listed, unreadable, err := config.Contexts(ctx)
	if err != nil || len(listed) != 1 || listed[0].Name() != "app" || !reportsDocs(unreadable) {
		t.Fatalf("Contexts = %v, unreadable %v, %v", listed, unreadable, err)
	}

	held, found, err := config.Lookup("docs")
	if err != nil || !found {
		t.Fatalf("Lookup(docs) = %v, %v", found, err)
	}
	if err := held.Forget(ctx); err != nil {
		t.Fatalf("forgetting the unreadable context: %v", err)
	}
	if listed, unreadable, err := config.Contexts(ctx); err != nil || len(listed) != 1 || len(unreadable) != 0 {
		t.Fatalf("after forgetting it, Contexts = %v, unreadable %v, %v", listed, unreadable, err)
	}
}

// While a context's settings file cannot be read, dv cannot tell which
// repository and pool directory that context holds, so it registers nothing:
// not that context's clone under another name, and not any other clone. Each
// refusal names the broken file and says how to recover.
func TestNothingIsRegisteredWhileAContextIsUnreadable(t *testing.T) {
	home := testrepo.Isolate(t)
	ctx := context.Background()
	held := testrepo.Build(t, filepath.Join(home, "a"), testrepo.Beside, 1)
	broken, err := config.Register(ctx, config.Registration{Name: "my-project", Main: held.Main, Root: held.Root, Prefix: "dev-"})
	if err != nil {
		t.Fatal(err)
	}
	other := testrepo.BuildClone(t, filepath.Join(home, "o"), "docs", 1)
	writeFile(t, broken.File().Path, "[dv\n\tmain = "+held.Main+"\n")
	refusesNamingTheFile := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), broken.File().Path) || !strings.Contains(err.Error(), "fix that file or forget the context my-project") {
			t.Fatalf("%s: %v; want a refusal naming %s", what, err, broken.File().Path)
		}
	}

	for _, clone := range []*testrepo.Repo{held, other} {
		plan := config.Beside(clone.Main)
		refusesNamingTheFile("Check "+plan.Name, plan.Check(ctx, clone.Main))
		_, err := config.Register(ctx, plan)
		refusesNamingTheFile("Register "+plan.Name, err)
		repository, found, err := config.RegisterOlderPool(ctx, clone.Main)
		refused, isRefused := repository.(config.RepositoryRefused)
		if err != nil || !found || !isRefused {
			t.Fatalf("RegisterOlderPool %s = %#v, %v, %v; want it refused", plan.Name, repository, found, err)
		}
		refusesNamingTheFile("RegisterOlderPool "+plan.Name, refused.Reason)
	}
	site := filepath.Join(home, "site")
	refusesNamingTheFile("CheckNew", config.Registration{Name: "site", Main: site, Root: site + "-worktrees", Prefix: "dev-"}.CheckNew(ctx))
	if listed, _, _ := config.Contexts(ctx); len(listed) != 0 {
		t.Fatalf("contexts = %v", listed)
	}

	// Once the file is fixed, my-project has its clone and pool again, and
	// any other clone can be registered.
	writeFile(t, broken.File().Path, "[dv]\n\tmain = "+held.Main+"\n\troot = "+held.Root+"\n\tprefix = dev-\n")
	if _, err := config.Register(ctx, config.Beside(other.Main)); err != nil {
		t.Fatal(err)
	}
	locateIn(t, held.Slot(1), "my-project")
}

// dv config main and root place a context, so, like registration, they wait
// while any context's settings file cannot be read: that context may hold
// the repository or pool directory they would give away.
func TestNoContextIsPlacedWhileAContextIsUnreadable(t *testing.T) {
	home := testrepo.Isolate(t)
	ctx := context.Background()
	app := testrepo.BuildClone(t, filepath.Join(home, "a"), "app", 0)
	placed := app.Register("app")
	held := testrepo.BuildClone(t, filepath.Join(home, "h"), "docs", 0)
	broken := held.Register("docs")
	fixed := "[dv]\n\tmain = " + held.Main + "\n\troot = " + held.Root + "\n\tprefix = dev-\n"
	writeFile(t, broken.File().Path, "[dv\n")

	for key, value := range map[config.Key]string{config.KeyMain: held.Main, config.KeyRoot: held.Root} {
		err := config.Set(ctx, placed.File(), key, value)
		want := "dv changes no context's " + string(key) + " while a context's settings file cannot be read: read " + broken.File().Path
		if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "fix that file or forget the context docs") {
			t.Fatalf("Set %s while docs is unreadable: %v; want a refusal starting %q", key, err, want)
		}
	}
	if registration, err := placed.Registration(ctx); err != nil || registration.Main != app.Main || registration.Root != app.Root {
		t.Fatalf("app's registration = %+v, %v; want it unchanged", registration, err)
	}

	writeFile(t, broken.File().Path, fixed)
	elsewhere := filepath.Join(home, "pools", "app")
	if err := config.Set(ctx, placed.File(), config.KeyRoot, elsewhere); err != nil {
		t.Fatalf("Set root once docs is fixed: %v", err)
	}
}

// Writers of one env suffix each stage their own file, so none fails for
// another's rename and the suffix ends as one whole write.
func TestConcurrentEnvSuffixWritersNeverCollide(t *testing.T) {
	r := testrepo.New(t, 0)
	texts := []string{strings.Repeat("LONG={name}\n", 2000), "SHORT={name}\n"}
	failures := make(chan error, len(texts)*2)
	var writers sync.WaitGroup
	for _, text := range append(slices.Clone(texts), texts...) {
		writers.Go(func() {
			for range 150 {
				if err := r.Context.SetEnvSuffix(text); err != nil {
					failures <- err
					return
				}
			}
		})
	}
	writers.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("a writer failed: %v", err)
	}
	if got, _, _ := r.Context.EnvSuffix(); !slices.Contains(texts, got) {
		t.Fatalf("the env suffix is %d bytes that no writer wrote", len(got))
	}
}

// An env suffix kept elsewhere, such as with dotfiles, and linked into the
// context stays linked when dv writes it.
func TestEnvSuffixWritesThroughASymlink(t *testing.T) {
	r := testrepo.New(t, 0)
	kept := filepath.Join(r.Dir, "dotfiles", "app.env")
	writeFile(t, kept, "OLD=1\n")
	relative, err := filepath.Rel(r.Context.Dir(), kept)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, r.Context.EnvSuffixPath()); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.Context.EnvSuffix(); got != "OLD=1\n" {
		t.Fatalf("the link does not reach the kept file: %q", got)
	}

	if err := r.Context.SetEnvSuffix("NEW={name}\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(r.Context.EnvSuffixPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the env suffix is no longer a link but a %v file", info.Mode())
	}
	if got := readFile(t, kept); got != "NEW={name}\n" {
		t.Fatalf("the kept file holds %q", got)
	}
}

// An env suffix often holds secrets, so writing it keeps the permissions of
// the file it replaces, through a link or not.
func TestEnvSuffixKeepsItsPermissions(t *testing.T) {
	r := testrepo.New(t, 0)
	kept := filepath.Join(r.Dir, "dotfiles", "app.env")
	writeFile(t, kept, "TOKEN=secret\n")
	if err := os.Chmod(kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(kept, r.Context.EnvSuffixPath()); err != nil {
		t.Fatal(err)
	}
	permissions := func(path string) os.FileMode {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}

	if err := r.Context.SetEnvSuffix("TOKEN=other\n"); err != nil {
		t.Fatal(err)
	}
	if got := permissions(kept); got != 0o600 {
		t.Fatalf("the linked env suffix became %v", got)
	}
	if err := os.Remove(r.Context.EnvSuffixPath()); err != nil {
		t.Fatal(err)
	}
	if err := r.Context.SetEnvSuffix("TOKEN=new\n"); err != nil {
		t.Fatal(err)
	}
	if got := permissions(r.Context.EnvSuffixPath()); got != 0o644 {
		t.Fatalf("a new env suffix is %v", got)
	}
	if err := os.Chmod(r.Context.EnvSuffixPath(), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := r.Context.SetEnvSuffix("TOKEN=again\n"); err != nil {
		t.Fatal(err)
	}
	if got := permissions(r.Context.EnvSuffixPath()); got != 0o640 {
		t.Fatalf("the env suffix became %v", got)
	}
}

// A writer killed before its rename leaves its staged file behind; the next
// write clears it, but never one that may still be on its way into place.
func TestEnvSuffixClearsAbandonedStagedFiles(t *testing.T) {
	r := testrepo.New(t, 0)
	abandoned := r.Context.EnvSuffixPath() + ".new-1234"
	inFlight := r.Context.EnvSuffixPath() + ".new-5678"
	writeFile(t, abandoned, "HALF")
	writeFile(t, inFlight, "SOON")
	longAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(abandoned, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	if err := r.Context.SetEnvSuffix("PORT={name}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("the abandoned staged file remains: %v", err)
	}
	if _, err := os.Stat(inFlight); err != nil {
		t.Fatalf("a staged file still on its way was removed: %v", err)
	}
}

// dv opens a context from anywhere under its pool directory, and from its
// clone as well when the pool directory does not hold it.
func TestARegistrationOpensFromItsClone(t *testing.T) {
	nested := config.Registration{Main: "/code/services/api", Root: "/code/services"}
	if got := nested.OpensFrom(); !slices.Equal(got, []string{"/code/services"}) {
		t.Errorf("nested opens from %q", got)
	}
	beside := config.Registration{Main: "/code/api", Root: "/code/api-worktrees"}
	if got := beside.OpensFrom(); !slices.Equal(got, []string{"/code/api", "/code/api-worktrees"}) {
		t.Errorf("beside opens from %q", got)
	}
}

// editorWriting is an $EDITOR that replaces the file it opens with text,
// by writing a new file and renaming it over the old, as many editors save.
func editorWriting(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	saved := filepath.Join(dir, "saved")
	if err := os.WriteFile(saved, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	editor := filepath.Join(dir, "editor")
	script := "#!/bin/sh\ncp '" + saved + "' \"$1.new\" && mv \"$1.new\" \"$1\"\n"
	if err := os.WriteFile(editor, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return editor
}

// Finishing a draft tells whether the env suffix changed. A draft saved
// unchanged writes nothing, so the suffix keeps its date, and a suffix that
// did not exist is not created empty.
func TestFinishingAnEnvSuffixDraftKeepsTheDateOfAnUnchangedSuffix(t *testing.T) {
	r := testrepo.New(t, 0)
	path := r.Context.EnvSuffixPath()
	dated := func() time.Time {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	edit := func(text string) (after string, changed bool) {
		t.Helper()
		started, err := r.Context.BeginEnvSuffixEdit()
		if err != nil {
			t.Fatal(err)
		}
		draft, err := started.Draft()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("EDITOR", editorWriting(t, text))
		editor, _ := draft.Editor(context.Background())
		if out, err := editor.CombinedOutput(); err != nil {
			t.Fatalf("editor: %v, %s", err, out)
		}
		after, changed, err = draft.Finish()
		if err != nil {
			t.Fatal(err)
		}
		return after, changed
	}

	if after, changed := edit(""); after != "" || changed {
		t.Fatalf("a missing suffix saved empty: %q, changed %v", after, changed)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("saving a missing suffix empty created it: %v", err)
	}
	if after, changed := edit("PORT={name}\n"); after != "PORT={name}\n" || !changed {
		t.Fatalf("a changed suffix: %q, changed %v", after, changed)
	}
	dayAgo := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, dayAgo, dayAgo); err != nil {
		t.Fatal(err)
	}
	if after, changed := edit("PORT={name}\n"); after != "PORT={name}\n" || changed || !dated().Equal(dayAgo) {
		t.Fatalf("a suffix saved unchanged: %q, changed %v, dated %v, want %v", after, changed, dated(), dayAgo)
	}
}

// While the editor has a draft open, the env suffix stays as it was, text
// and date, even once the editor saved the draft: a sync that runs then,
// from this dv or another, finds nothing newer than a .env edited by hand.
func TestAnEnvSuffixDraftLeavesTheSuffixUntilFinished(t *testing.T) {
	r := testrepo.New(t, 0)
	if err := r.Context.SetEnvSuffix("PORT={name}\n"); err != nil {
		t.Fatal(err)
	}
	dayAgo := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(r.Context.EnvSuffixPath(), dayAgo, dayAgo); err != nil {
		t.Fatal(err)
	}
	started, err := r.Context.BeginEnvSuffixEdit()
	if err != nil {
		t.Fatal(err)
	}
	draft, err := started.Draft()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editorWriting(t, "PORT={name}\nDEBUG=1\n"))
	editor, _ := draft.Editor(context.Background())
	if out, err := editor.CombinedOutput(); err != nil {
		t.Fatalf("editor: %v, %s", err, out)
	}

	text, changed, err := r.Context.EnvSuffix()
	if err != nil || text != "PORT={name}\n" || !changed.Equal(dayAgo) {
		t.Fatalf("with the draft saved but not finished, the suffix is %q dated %v (%v); want it as it was, dated %v", text, changed, err, dayAgo)
	}
	if after, changed, err := draft.Finish(); err != nil || !changed || after != "PORT={name}\nDEBUG=1\n" {
		t.Fatalf("finishing: %q, changed %v, %v", after, changed, err)
	}
	if text, _, _ := r.Context.EnvSuffix(); text != "PORT={name}\nDEBUG=1\n" {
		t.Fatalf("after finishing, the suffix is %q", text)
	}
}
