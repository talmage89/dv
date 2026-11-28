package config_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// setOlder writes an older dv's settings under [dev] in the isolated global
// git config, as `dv config` once did, in name-value pairs.
func setOlder(t *testing.T, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if out, err := exec.Command("git", "config", "--global", "dev."+pairs[i], pairs[i+1]).CombinedOutput(); err != nil {
			t.Fatalf("git config dev.%s: %v\n%s", pairs[i], err, out)
		}
	}
}

func upgrade(t *testing.T) (config.Upgraded, bool) {
	t.Helper()
	upgraded, done, err := config.Upgrade(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return upgraded, done
}

func mustUpgrade(t *testing.T) config.Upgraded {
	t.Helper()
	upgraded, done := upgrade(t)
	if !done {
		t.Fatal("nothing was upgraded")
	}
	return upgraded
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// settingsIn lists every setting in the settings file at path, as git prints
// them, so a test sees exactly what was written.
func settingsIn(t *testing.T, path string) []string {
	t.Helper()
	out, err := exec.Command("git", "config", "--file", path, "--list").Output()
	if err != nil {
		t.Fatalf("list %s: %v", path, err)
	}
	return strings.Fields(strings.TrimSpace(string(out)))
}

// tree records every file under dir with its content and modification time,
// so a test can tell that nothing in it changed.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = info.ModTime().String() + "\n" + string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func settingsDir(t *testing.T) string {
	t.Helper()
	dir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func asContext(t *testing.T, upgraded config.Upgraded) config.RepositoryAsContext {
	t.Helper()
	return registeredAs(t, upgraded.Repository)
}

func registeredAs(t *testing.T, repository config.UpgradedRepository) config.RepositoryAsContext {
	t.Helper()
	registered, ok := repository.(config.RepositoryAsContext)
	if !ok {
		t.Fatalf("the repository became %#v, not a context", repository)
	}
	return registered
}

// registerOlderPool runs RegisterOlderPool for the clone at main and returns
// what became of it, failing the test unless dv found an older pool there.
func registerOlderPool(t *testing.T, main string) config.UpgradedRepository {
	t.Helper()
	repository, found, err := config.RegisterOlderPool(context.Background(), main)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("found no older pool for %s", main)
	}
	return repository
}

func noOlderPool(t *testing.T, main string) {
	t.Helper()
	repository, found, err := config.RegisterOlderPool(context.Background(), main)
	if err != nil || found {
		t.Fatalf("RegisterOlderPool(%s) = %#v, %v, %v; want no older pool", main, repository, found, err)
	}
}

func TestUpgradeCarriesTheStoredRepository(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "code"), testrepo.Beside, 2)
	// Any worktree of the repository was a valid dev.repo.
	setOlder(t, "repo", r.Slot(2), "syncEnv", "true", "envLine", "DATABASE_URL=postgres://localhost/app-{name}",
		"user", "alex", "emails", "alex@example.com", "palette", "ember", "runJobs", "6")
	history := filepath.Join(home, "state", "dv", "run_history")
	writeFile(t, history, "make test\ngit status\n")
	gitconfig := readFile(t, filepath.Join(home, "gitconfig"))

	upgraded, done := upgrade(t)
	if !done || !slices.Equal(upgraded.RepositorySettings, []string{"syncEnv", "envLine"}) {
		t.Fatalf("Upgrade = %+v, %v", upgraded, done)
	}
	repository := asContext(t, upgraded)
	app := repository.Context
	if app.Name() != "app" || repository.Main != r.Main || repository.Root != r.Root || !repository.EnvSuffix {
		t.Fatalf("repository = %+v", repository)
	}
	if !slices.Equal(upgraded.Shared, []config.Key{config.KeyUser, config.KeyEmails, config.KeyPalette, config.KeyRunJobs}) {
		t.Fatalf("shared = %v", upgraded.Shared)
	}

	// The root and prefix were only defaults, and are written all the same,
	// with the switches; envSource and base keep following their rules.
	wantContext := []string{"dv.main=" + r.Main, "dv.root=" + r.Root, "dv.prefix=dev-", "dv.syncenv=true", "dv.syncclaude=true"}
	if got := settingsIn(t, app.File().Path); !slices.Equal(got, wantContext) {
		t.Fatalf("context settings = %v, want %v", got, wantContext)
	}
	shared, _ := config.SharedFile()
	wantShared := []string{"dv.user=alex", "dv.emails=alex@example.com", "dv.palette=ember", "dv.runjobs=6"}
	if got := settingsIn(t, shared.Path); !slices.Equal(got, wantShared) {
		t.Fatalf("shared settings = %v, want %v", got, wantShared)
	}
	if got := readFile(t, app.EnvSuffixPath()); got != "DATABASE_URL=postgres://localhost/app-{name}\n" {
		t.Fatalf("env suffix = %q", got)
	}
	if got := readFile(t, app.ExecHistoryPath()); got != "make test\ngit status\n" {
		t.Fatalf("exec history = %q", got)
	}

	// Nothing older is touched, so an older dv still works.
	if got := readFile(t, filepath.Join(home, "gitconfig")); got != gitconfig {
		t.Fatalf("the global git config changed:\n%s", got)
	}
	if got := readFile(t, history); got != "make test\ngit status\n" {
		t.Fatalf("the older history changed: %q", got)
	}

	// The context resolves from the clone and from its pool.
	locateIn(t, r.Main, "app")
	locateIn(t, r.Root, "app")
}

// The older dv judged a diverged .env by the shared source's time alone, so
// the suffix made from envLine must never count as newer than a .env.
func TestUpgradeDatesTheEnvSuffixBeforeEveryEnv(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 0)
	setOlder(t, "repo", r.Main, "envLine", "PORT={name}")
	app := asContext(t, mustUpgrade(t)).Context
	info, err := os.Stat(app.EnvSuffixPath())
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Before(time.Now().Add(-24 * time.Hour)) {
		t.Fatalf("the env suffix is dated %v", info.ModTime())
	}
}

// What Upgrade carried waits until a run takes it to report, and of runs
// taking it at once, exactly one gets it, as Upgrade carried it.
func TestTheUpgradeIsReportedOnce(t *testing.T) {
	for what, setUp := range map[string]func(t *testing.T, home string){
		"a repository carried": func(t *testing.T, home string) {
			r := testrepo.Build(t, home, testrepo.Beside, 1)
			setOlder(t, "repo", r.Main, "envLine", "PORT={name}", "palette", "ember")
		},
		"a repository refused": func(t *testing.T, home string) {
			setOlder(t, "repo", filepath.Join(home, "gone"), "syncEnv", "true", "user", "alex")
		},
	} {
		t.Run(what, func(t *testing.T) {
			home := testrepo.Isolate(t)
			setUp(t, home)
			upgraded := mustUpgrade(t)

			const runs = 8
			taken := make(chan config.Upgraded, runs)
			var takers sync.WaitGroup
			for range runs {
				takers.Go(func() {
					report, found, err := config.TakeUnreportedUpgrade()
					if err != nil {
						t.Errorf("TakeUnreportedUpgrade: %v", err)
					}
					if found {
						taken <- report
					}
				})
			}
			takers.Wait()
			close(taken)
			if len(taken) != 1 {
				t.Fatalf("%d runs took the report", len(taken))
			}
			if report := <-taken; fmt.Sprint(report) != fmt.Sprint(upgraded) {
				t.Fatalf("the report = %+v, want %+v", report, upgraded)
			}
			if report, found, err := config.TakeUnreportedUpgrade(); found || err != nil {
				t.Fatalf("a later run took %+v, %v", report, err)
			}
		})
	}
}

func TestUpgradeRunsOnce(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "palette", "mono")
	mustUpgrade(t)
	before := tree(t, settingsDir(t))

	if upgraded, done := upgrade(t); done {
		t.Fatalf("a second run upgraded again: %+v", upgraded)
	}
	// [dev] is ignored from now on, even when it changes.
	setOlder(t, "palette", "orchid", "prefix", "wt-")
	if upgraded, done := upgrade(t); done {
		t.Fatalf("a changed [dev] upgraded again: %+v", upgraded)
	}
	if after := tree(t, settingsDir(t)); !maps.Equal(before, after) {
		t.Fatalf("a later run changed the settings directory:\nbefore %v\nafter  %v", before, after)
	}
}

func TestRegisterOlderPoolUsesTheRootDevKept(t *testing.T) {
	home := testrepo.Isolate(t)
	// A nested pool: the root [dev] holds is the directory holding the clone.
	r := testrepo.Build(t, home, testrepo.Nested, 2)
	setOlder(t, "root", r.Root, "envLine", "PORT={name}")
	t.Chdir(r.Slot(1))
	if _, isNone := mustUpgrade(t).Repository.(config.NoRepository); !isNone {
		t.Fatal("[dev] names no repository, yet Upgrade carried one")
	}

	repository := registeredAs(t, registerOlderPool(t, r.Main))
	if repository.Context.Name() != "app" || repository.Main != r.Main || repository.Root != r.Root || !repository.EnvSuffix {
		t.Fatalf("repository = %+v", repository)
	}
	locateIn(t, r.Root, "app")
}

func TestUpgradeWithNoRepositoryCarriesTheSharedSettings(t *testing.T) {
	home := testrepo.Isolate(t)
	testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "prefix", "wt-", "envLine", "PORT={name}", "user", "alex")
	t.Chdir(home)

	upgraded := mustUpgrade(t)
	if _, ok := upgraded.Repository.(config.NoRepository); !ok || !slices.Equal(upgraded.RepositorySettings, []string{"prefix", "envLine"}) {
		t.Fatalf("Upgrade = %#v", upgraded)
	}
	if !slices.Equal(upgraded.Shared, []config.Key{config.KeyUser}) {
		t.Fatalf("shared = %v", upgraded.Shared)
	}
	if registered, _, _ := config.Contexts(context.Background()); len(registered) != 0 {
		t.Fatalf("contexts = %v", registered)
	}
}

// A clone whose worktrees sit elsewhere, or under other names, is not an
// older pool, so dv does not register it without asking.
func TestRegisterOlderPoolIgnoresAClonePooledOtherwise(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 0)
	r.Git(r.Main, "worktree", "add", "-q", "--detach", filepath.Join(r.Root, "feature"), "origin/main")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", filepath.Join(home, "elsewhere", "dev-1"), "origin/main")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", filepath.Join(r.Root, "dev-01"), "origin/main")
	setOlder(t, "user", "alex")
	mustUpgrade(t)
	noOlderPool(t, r.Main)
}

// A user who never changed a setting has no [dev], only a pool, and nothing
// for Upgrade to carry.
func TestRegisterOlderPoolWithoutDev(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 2)
	writeFile(t, filepath.Join(home, "state", "dv", "run_history"), "make lint\n")
	t.Chdir(r.Main)
	if _, done := upgrade(t); done {
		t.Fatal("upgraded with no [dev]")
	}
	if _, err := os.Stat(settingsDir(t)); !os.IsNotExist(err) {
		t.Fatalf("the settings directory was created with nothing to carry: %v", err)
	}

	repository := registeredAs(t, registerOlderPool(t, r.Main))
	if repository.Root != r.Root || repository.EnvSuffix {
		t.Fatalf("repository = %+v", repository)
	}
	want := []string{"dv.main=" + r.Main, "dv.root=" + r.Root, "dv.prefix=dev-", "dv.syncenv=false", "dv.syncclaude=true"}
	if got := settingsIn(t, repository.Context.File().Path); !slices.Equal(got, want) {
		t.Fatalf("context settings = %v, want %v", got, want)
	}
	if got := readFile(t, repository.Context.ExecHistoryPath()); got != "make lint\n" {
		t.Fatalf("exec history = %q", got)
	}
}

// Every clone with an older pool is found, whenever dv stands in it, however
// many contexts dv has opened or settings it has written before.
func TestEveryOlderPoolIsFound(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, home, "app", 1).Main
	docs := testrepo.BuildClone(t, home, "docs", 2).Main
	if _, err := config.Register(context.Background(), config.Beside(testrepo.BuildClone(t, home, "site", 0).Main)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(settingsDir(t), "config"), "[dv]\n\tpalette = ember\n")
	if _, done := upgrade(t); done {
		t.Fatal("upgraded with no [dev]")
	}

	for _, clone := range []string{app, docs} {
		repository := registeredAs(t, registerOlderPool(t, clone))
		if repository.Main != clone || repository.Root != clone+"-worktrees" {
			t.Fatalf("repository = %+v", repository)
		}
		locateIn(t, clone+"-worktrees", filepath.Base(clone))
	}
}

// The repository settings [dev] held without naming a repository applied to
// every clone the older dv ran in, so each older pool takes them, as the
// upgrade carries them, even after [dev] is removed as the notice suggests.
func TestOlderPoolsTakeTheRepositorySettingsDevKept(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, home, "app", 1).Main
	docs := testrepo.BuildClone(t, home, "docs", 1).Main
	setOlder(t, "syncEnv", "true", "envLine", "DB=app_{name}", "user", "alex")
	t.Chdir(home)
	mustUpgrade(t)
	if out, err := exec.Command("git", "config", "--global", "--remove-section", "dev").CombinedOutput(); err != nil {
		t.Fatalf("remove [dev]: %v\n%s", err, out)
	}

	for _, clone := range []string{app, docs} {
		repository := registeredAs(t, registerOlderPool(t, clone))
		settings := settingsIn(t, repository.Context.File().Path)
		if !slices.Contains(settings, "dv.syncenv=true") || !repository.EnvSuffix {
			t.Fatalf("%s: settings %v, env suffix %v", filepath.Base(clone), settings, repository.EnvSuffix)
		}
		if got := readFile(t, repository.Context.EnvSuffixPath()); got != "DB=app_{name}\n" {
			t.Fatalf("%s: env suffix = %q", filepath.Base(clone), got)
		}
		if _, changed, _ := repository.Context.EnvSuffix(); !changed.Equal(time.Unix(0, 0)) {
			t.Fatalf("%s: the env suffix is dated %v, not before every .env", filepath.Base(clone), changed)
		}
	}
}

// The older dv applied [dev]'s repository settings to any clone DEV_REPO
// picked, as it did to the one dev.repo named, so another clone's older pool,
// laid out with [dev]'s prefix, is found and takes every one of them.
func TestAClonePickedThroughDevRepoTakesDevsSettings(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, home, "app", 0)
	docs := testrepo.BuildClone(t, home, "docs", 0)
	docs.Git(docs.Main, "worktree", "add", "-q", "--detach", filepath.Join(docs.Root, "wt-1"), "origin/main")
	setOlder(t, "repo", app.Main, "prefix", "wt-", "syncEnv", "true", "envLine", "DB=app_{name}", "syncClaude", "false")
	if repository := asContext(t, mustUpgrade(t)); repository.Main != app.Main {
		t.Fatalf("repository = %+v", repository)
	}

	repository := registeredAs(t, registerOlderPool(t, docs.Main))
	want := []string{"dv.main=" + docs.Main, "dv.root=" + docs.Root, "dv.prefix=wt-", "dv.syncenv=true", "dv.syncclaude=false"}
	if got := settingsIn(t, repository.Context.File().Path); !slices.Equal(got, want) {
		t.Fatalf("docs: settings %v, want %v", got, want)
	}
	if got := readFile(t, repository.Context.EnvSuffixPath()); got != "DB=app_{name}\n" {
		t.Fatalf("docs: env suffix = %q", got)
	}
	if _, changed, _ := repository.Context.EnvSuffix(); !changed.Equal(time.Unix(0, 0)) {
		t.Fatalf("docs: the env suffix is dated %v, not before every .env", changed)
	}
}

// The older dv took a clone's main worktree as git lists it, so for a clone
// made with --separate-git-dir it derived the pool beside the git directory.
// Upgrade and older pools keep that pool, with the clone itself as main.
func TestTheOlderPoolOfACloneWithASeparateGitDirectory(t *testing.T) {
	home := testrepo.Isolate(t)
	gitDirectory := filepath.Join(home, "git", "app")
	app := testrepo.BuildSeparateGitDir(t, filepath.Join(home, "code"), "app", gitDirectory, 0)
	olderPool := gitDirectory + "-worktrees"
	app.Git(app.Main, "worktree", "add", "-q", "--detach", filepath.Join(olderPool, "dev-1"), "origin/main")
	setOlder(t, "envLine", "PORT={name}")
	mustUpgrade(t)

	repository := registeredAs(t, registerOlderPool(t, app.Main))
	if repository.Main != app.Main || repository.Root != olderPool || !repository.EnvSuffix {
		t.Fatalf("repository = %+v, want main %s and pool %s", repository, app.Main, olderPool)
	}
	if err := repository.Context.Forget(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The same clone named by dev.repo, on a fresh upgrade.
	if err := os.RemoveAll(settingsDir(t)); err != nil {
		t.Fatal(err)
	}
	setOlder(t, "repo", app.Main)
	if repository := asContext(t, mustUpgrade(t)); repository.Main != app.Main || repository.Root != olderPool {
		t.Fatalf("dev.repo's repository = %+v, want main %s and pool %s", repository, app.Main, olderPool)
	}
}

// [dev]'s root held the pool of a clone the older dv managed with it; a clone
// whose worktrees sit beside it had its pool there, so it keeps the beside
// root rather than one another pool is in.
func TestAnOlderPoolKeepsDevsRootOnlyWhenItIsThere(t *testing.T) {
	home := testrepo.Isolate(t)
	pools := filepath.Join(home, "pools")
	app := testrepo.BuildClone(t, home, "app", 0)
	app.Git(app.Main, "worktree", "add", "-q", "--detach", filepath.Join(pools, "dev-1"), "origin/main")
	docs := testrepo.BuildClone(t, home, "docs", 1)
	setOlder(t, "root", pools, "envLine", "PORT={name}")
	mustUpgrade(t)

	if repository := registeredAs(t, registerOlderPool(t, app.Main)); repository.Root != pools {
		t.Fatalf("app: repository = %+v, want its pool at %s", repository, pools)
	}
	if repository := registeredAs(t, registerOlderPool(t, docs.Main)); repository.Root != docs.Root || !repository.EnvSuffix {
		t.Fatalf("docs: repository = %+v, want its pool at %s", repository, docs.Root)
	}
}

// A context the user forgets stays forgotten: its older pool is never
// registered again, unless set-up is asked to, after which forgetting it
// again is remembered again.
func TestAForgottenOlderPoolStaysForgotten(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, home, "app", 1).Main
	ctx := context.Background()
	repository := registeredAs(t, registerOlderPool(t, app))
	if err := repository.Context.Forget(ctx); err != nil {
		t.Fatal(err)
	}
	noOlderPool(t, app)
	if forgotten := readFile(t, filepath.Join(settingsDir(t), "forgotten")); forgotten != filepath.Join(app, ".git")+"\n" {
		t.Fatalf("forgotten = %q", forgotten)
	}

	registered, err := config.Register(ctx, config.Beside(app))
	if err != nil {
		t.Fatalf("set-up of a forgotten clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(settingsDir(t), "forgotten")); !os.IsNotExist(err) {
		t.Fatalf("set-up left the repository forgotten: %v", err)
	}
	if err := registered.Forget(ctx); err != nil {
		t.Fatal(err)
	}
	noOlderPool(t, app)
}

// The carry checks the forgotten repositories under the settings lock, so the
// repository dev.repo names stays forgotten when an upgrade killed before its
// shared file is completed after the context was forgotten.
func TestUpgradeNeverRegistersAForgottenRepositoryAgain(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "user", "alex")
	if err := asContext(t, mustUpgrade(t)).Context.Forget(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared, _ := config.SharedFile()
	if err := os.Remove(shared.Path); err != nil {
		t.Fatal(err)
	}

	upgraded := mustUpgrade(t)
	if refused, ok := upgraded.Repository.(config.RepositoryRefused); !ok || !strings.Contains(refused.Reason.Error(), "forgotten") {
		t.Fatalf("repository = %#v, want it refused as forgotten", upgraded.Repository)
	}
	if registered, _, _ := config.Contexts(context.Background()); len(registered) != 0 {
		t.Fatalf("contexts = %v", registered)
	}
}

// A context forgotten after RegisterOlderPool found its older pool, but
// before it took the settings lock, stays forgotten: the carry checks again
// once it holds the lock.
func TestAForgetBeforeTheLockKeepsAnOlderPoolForgotten(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	lockPath := filepath.Join(settingsDir(t), ".lock")
	writeFile(t, lockPath, "")
	lock, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	type registered struct {
		repository config.UpgradedRepository
		err        error
	}
	result := make(chan registered)
	go func() {
		repository, _, err := config.RegisterOlderPool(context.Background(), r.Main)
		result <- registered{repository, err}
	}()

	// Long past its first check, it waits for the lock while dv forgets the
	// context, recording the repository as Forget does under the lock.
	time.Sleep(time.Second)
	writeFile(t, filepath.Join(settingsDir(t), "forgotten"), filepath.Join(r.Main, ".git")+"\n")
	lock.Close()

	got := <-result
	if _, isContext := got.repository.(config.RepositoryAsContext); isContext || got.err != nil {
		t.Fatalf("RegisterOlderPool = %#v, %v; want the forgotten repository left alone", got.repository, got.err)
	}
	if listed, _, _ := config.Contexts(context.Background()); len(listed) != 0 {
		t.Fatalf("contexts = %v", listed)
	}
}

// A run killed while registering an older pool leaves staging and a lock
// file behind, and two runs can race to register one; neither stops the pool
// becoming one context.
func TestRegisterOlderPoolSurvivesKillsAndRaces(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	writeFile(t, filepath.Join(settingsDir(t), ".lock"), "")
	writeFile(t, filepath.Join(settingsDir(t), "contexts", ".new-123", "config"), "[dv]\n")
	if repository := registeredAs(t, registerOlderPool(t, r.Main)); repository.Context.Name() != "app" {
		t.Fatalf("repository = %+v", repository)
	}
	// The run that lost the race finds the context the winner made.
	if repository := registeredAs(t, registerOlderPool(t, r.Main)); repository.Context.Name() != "app" {
		t.Fatalf("the second run's repository = %+v", repository)
	}
	if registered, _, _ := config.Contexts(context.Background()); len(registered) != 1 {
		t.Fatalf("contexts = %v", registered)
	}
}

// The older dv took the pool directory from DEV_ROOT before [dev], so a pool
// there is an older pool too. DEV_ROOT stays an override, not a setting.
func TestRegisterOlderPoolFindsItWhereDevRootPutsIt(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 0)
	pool := filepath.Join(home, "pool")
	r.Git(r.Main, "worktree", "add", "-q", "--detach", filepath.Join(pool, "dev-1"), "origin/main")
	setOlder(t, "syncEnv", "true", "envLine", "PORT={name}")
	t.Setenv("DEV_ROOT", pool)
	t.Chdir(r.Main)
	mustUpgrade(t)

	repository := registeredAs(t, registerOlderPool(t, r.Main))
	if repository.Main != r.Main || repository.Root != r.Root || !repository.EnvSuffix {
		t.Fatalf("repository = %+v", repository)
	}
}

func TestUpgradeIgnoresKeysTheOlderDvNeverRead(t *testing.T) {
	home := testrepo.Isolate(t)
	t.Chdir(home)
	setOlder(t, "editor", "vim", "repo", "")
	if upgraded, done := upgrade(t); done {
		t.Fatalf("upgraded from keys the older dv ignored: %+v", upgraded)
	}
}

func TestUpgradeReadsValuesAsTheOlderDvDid(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 0)
	// The older dv parsed booleans with strconv, so git's "yes" was its
	// default; an unknown palette drew tide, and runJobs below 1 meant 4.
	setOlder(t, "repo", r.Main, "syncEnv", "yes", "syncClaude", "0", "palette", "neon", "runJobs", "0",
		"base", "origin/release", "envSource", "~/shared/.env")
	// The last of several values decided, and an empty one meant the default.
	for _, value := range []string{filepath.Join(home, "elsewhere"), ""} {
		if out, err := exec.Command("git", "config", "--global", "--add", "dev.root", value).CombinedOutput(); err != nil {
			t.Fatalf("git config --add dev.root: %v\n%s", err, out)
		}
	}
	// A history it could not read was an empty one.
	if err := os.MkdirAll(filepath.Join(home, "state", "dv", "run_history"), 0o755); err != nil {
		t.Fatal(err)
	}
	upgraded := mustUpgrade(t)
	want := []string{"dv.main=" + r.Main, "dv.root=" + r.Root, "dv.prefix=dev-", "dv.base=origin/release",
		"dv.syncenv=false", "dv.envsource=" + filepath.Join(home, "shared", ".env"), "dv.syncclaude=false"}
	app := asContext(t, upgraded).Context
	if got := settingsIn(t, app.File().Path); !slices.Equal(got, want) {
		t.Fatalf("context settings = %v, want %v", got, want)
	}
	if len(upgraded.Shared) != 0 {
		t.Fatalf("shared = %v", upgraded.Shared)
	}
	if _, err := os.Stat(app.ExecHistoryPath()); !os.IsNotExist(err) {
		t.Fatalf("an unreadable history was carried: %v", err)
	}
}

func TestUpgradeReportsARepositoryThatCannotBeAContext(t *testing.T) {
	for what, setUp := range map[string]func(t *testing.T, home string){
		"a missing clone": func(t *testing.T, home string) {
			setOlder(t, "repo", filepath.Join(home, "gone"))
		},
		"a directory outside git": func(t *testing.T, home string) {
			setOlder(t, "repo", mkdir(t, filepath.Join(home, "plain")))
		},
		"a prefix with a slash": func(t *testing.T, home string) {
			r := testrepo.Build(t, home, testrepo.Beside, 0)
			setOlder(t, "repo", r.Main, "prefix", "pool/dev-")
		},
	} {
		t.Run(what, func(t *testing.T) {
			home := testrepo.Isolate(t)
			setUp(t, home)
			setOlder(t, "user", "alex")
			upgraded := mustUpgrade(t)
			if refused, ok := upgraded.Repository.(config.RepositoryRefused); !ok || refused.Reason == nil {
				t.Fatalf("repository = %#v", upgraded.Repository)
			}
			if !slices.Equal(upgraded.Shared, []config.Key{config.KeyUser}) {
				t.Fatalf("shared = %v", upgraded.Shared)
			}
			if registered, _, _ := config.Contexts(context.Background()); len(registered) != 0 {
				t.Fatalf("contexts = %v", registered)
			}
		})
	}
}

// A run killed before writing the shared file leaves at most a context and
// staging litter, and the next run finishes the upgrade from there.
func TestUpgradeCompletesARunKilledMidway(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "envLine", "PORT={name}", "user", "alex")
	first := asContext(t, mustUpgrade(t))
	shared, _ := config.SharedFile()
	contextFiles := tree(t, first.Context.Dir())

	// Killed after the context appeared, before the shared file did, with a
	// staged shared file and a staged context left behind.
	if err := os.Remove(shared.Path); err != nil {
		t.Fatal(err)
	}
	writeFile(t, shared.Path+".new", "[dv]\n\tuser = half\n")
	writeFile(t, filepath.Join(filepath.Dir(first.Context.Dir()), ".new-123", "config"), "[dv]\n")

	upgraded := mustUpgrade(t)
	if again := asContext(t, upgraded); again.Context.Name() != "app" || !again.EnvSuffix {
		t.Fatalf("repository = %+v", again)
	}
	if got := settingsIn(t, shared.Path); !slices.Equal(got, []string{"dv.user=alex"}) {
		t.Fatalf("shared settings = %v", got)
	}
	if after := tree(t, first.Context.Dir()); !maps.Equal(contextFiles, after) {
		t.Fatalf("the context written before the kill changed:\nbefore %v\nafter  %v", contextFiles, after)
	}
	if registered, _, _ := config.Contexts(context.Background()); len(registered) != 1 {
		t.Fatalf("contexts = %v", registered)
	}
}

func TestUpgradeKeepsAContextThatHasTheRepository(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "prefix", "wt-", "user", "alex")
	registered, err := config.Register(context.Background(), config.Registration{Name: "mine", Main: r.Main, Root: filepath.Join(home, "pool"), Prefix: "dev-"})
	if err != nil {
		t.Fatal(err)
	}
	before := tree(t, registered.Dir())

	repository := asContext(t, mustUpgrade(t))
	if repository.Context.Name() != "mine" || repository.Root != filepath.Join(home, "pool") {
		t.Fatalf("repository = %+v", repository)
	}
	if after := tree(t, registered.Dir()); !maps.Equal(before, after) {
		t.Fatalf("the existing context changed:\nbefore %v\nafter  %v", before, after)
	}
}

// An existing shared file means the upgrade is done, whatever [dev] holds.
func TestUpgradeNeverWritesOverASharedFile(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "user", "alex")
	shared, _ := config.SharedFile()
	writeFile(t, shared.Path, "[dv]\n\tuser = sam\n")
	before := tree(t, settingsDir(t))

	if upgraded, done := upgrade(t); done {
		t.Fatalf("upgraded over a shared file: %+v", upgraded)
	}
	if after := tree(t, settingsDir(t)); !maps.Equal(before, after) {
		t.Fatalf("the settings directory changed:\nbefore %v\nafter  %v", before, after)
	}
}

// TestUpgradeProcess is not a test of its own: TestRacingUpgradesWriteOnce
// runs the test binary with this test selected to get a separate dv process.
func TestUpgradeProcess(t *testing.T) {
	if os.Getenv("DV_TEST_UPGRADE_PROCESS") == "" {
		return
	}
	_, done, err := config.Upgrade(context.Background())
	switch {
	case err != nil:
		os.Stdout.WriteString("error: " + err.Error())
	case done:
		os.Stdout.WriteString("upgraded")
	default:
		os.Stdout.WriteString("unchanged")
	}
	os.Exit(0)
}

func TestRacingUpgradesWriteOnce(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "envLine", "PORT={name}", "user", "alex")
	writeFile(t, filepath.Join(home, "state", "dv", "run_history"), "make\n")

	const processes = 6
	commands := make([]*exec.Cmd, processes)
	outputs := make([]*strings.Builder, processes)
	for i := range commands {
		commands[i] = exec.Command(os.Args[0], "-test.run=^TestUpgradeProcess$")
		commands[i].Env = append(os.Environ(), "DV_TEST_UPGRADE_PROCESS=1")
		commands[i].Dir = r.Main
		outputs[i] = &strings.Builder{}
		commands[i].Stdout = outputs[i]
	}
	for _, command := range commands {
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
	}
	upgradedBy := 0
	for i, command := range commands {
		if err := command.Wait(); err != nil {
			t.Fatal(err)
		}
		switch output := outputs[i].String(); {
		case strings.HasPrefix(output, "upgraded"):
			upgradedBy++
		case !strings.HasPrefix(output, "unchanged"):
			t.Fatalf("process %d: %q", i, output)
		}
	}
	if upgradedBy != 1 {
		t.Fatalf("%d processes upgraded", upgradedBy)
	}
	registered, _, err := config.Contexts(context.Background())
	if err != nil || len(registered) != 1 {
		t.Fatalf("contexts = %v, %v", registered, err)
	}
	if got := readFile(t, registered[0].EnvSuffixPath()); got != "PORT={name}\n" {
		t.Fatalf("env suffix = %q", got)
	}
	shared, _ := config.SharedFile()
	if got := settingsIn(t, shared.Path); !slices.Equal(got, []string{"dv.user=alex"}) {
		t.Fatalf("shared settings = %v", got)
	}
}
