package cli

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

func setOlder(t *testing.T, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if out, err := exec.Command("git", "config", "--global", "dev."+pairs[i], pairs[i+1]).CombinedOutput(); err != nil {
			t.Fatalf("git config dev.%s: %v\n%s", pairs[i], err, out)
		}
	}
}

func TestUpgradePrintsItsNoticeOnce(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "code"), testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "envLine", "PORT={name}", "palette", "ember")
	t.Chdir(r.Main)
	ctx := context.Background()

	var code int
	notice := captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	want := strings.Join([]string{
		"dv: copied [dev] from your global git config into ~/config/dv: the context app (~/code/app, pool ~/code/app-worktrees, envLine in contexts/app/env); palette for all contexts.",
		"dv ignores [dev] from now on; once no older dv needs it, remove it with git config --global --remove-section dev.",
	}, "\n") + "\n"
	if code != 0 || notice != want {
		t.Fatalf("first run: exit %d, stderr\n%s\nwant\n%s", code, notice, want)
	}

	notice = captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	if code != 0 || notice != "" {
		t.Fatalf("second run: exit %d, stderr %q", code, notice)
	}
}

// A run killed after it copied [dev], before it showed the notice, leaves the
// notice to the next run, which shows it once.
func TestAKilledRunLeavesTheUpgradeNoticeToTheNext(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "code"), testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "envLine", "PORT={name}", "palette", "ember")
	t.Chdir(r.Main)
	ctx := context.Background()
	// The run that copies [dev] dies here, before its notice.
	if _, done, err := config.Upgrade(ctx); err != nil || !done {
		t.Fatalf("Upgrade = %v, %v", done, err)
	}

	var code int
	notice := captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	want := strings.Join([]string{
		"dv: copied [dev] from your global git config into ~/config/dv: the context app (~/code/app, pool ~/code/app-worktrees, envLine in contexts/app/env); palette for all contexts.",
		"dv ignores [dev] from now on; once no older dv needs it, remove it with git config --global --remove-section dev.",
	}, "\n") + "\n"
	if code != 0 || notice != want {
		t.Fatalf("the next run: exit %d, stderr\n%s\nwant\n%s", code, notice, want)
	}
	notice = captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	if code != 0 || notice != "" {
		t.Fatalf("the run after: exit %d, stderr %q", code, notice)
	}
}

// The upgrade runs before dv resolves where it stands, so a stored
// repository is a context by the time the command looks for one.
func TestUpgradeRunsBeforeTheCommandResolves(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main)
	t.Chdir(r.Slot(1))
	cdPath := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"main"}, "test"); code != 0 || readCD(t, cdPath) != r.Main {
		t.Fatalf("dv main: exit %d, cd %q", code, readCD(t, cdPath))
	}
}

func TestUpgradeNoticeNamesWhatStayedBehind(t *testing.T) {
	home := testrepo.Isolate(t)
	settingsDir, _ := config.Dir()
	if !strings.HasPrefix(settingsDir, home) {
		t.Fatalf("the settings directory %s is outside the isolated home", settingsDir)
	}
	const copied = "dv ignores [dev] from now on; once no older dv needs it, remove it with git config --global --remove-section dev."
	refusedPool := config.RepositoryRefused{Path: filepath.Join(home, "other", "app"), Reason: errors.New("a context named app already exists; choose another name")}
	for _, example := range []struct {
		upgraded      config.Upgraded
		fromGitConfig bool
		pool          config.UpgradedRepository
		want          []string
	}{
		{
			config.Upgraded{
				Repository:         config.RepositoryRefused{Path: filepath.Join(home, "gone"), Reason: errors.New("stat ~/gone: no such file or directory")},
				Shared:             []config.Key{config.KeyUser},
				RepositorySettings: []string{"root", "envLine"},
			},
			true, nil,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv: user for all contexts.",
				copied,
				"dv: ~/gone cannot become a context: stat ~/gone: no such file or directory; root and envLine stay in [dev].",
			},
		},
		{
			config.Upgraded{Repository: config.NoRepository{}, RepositorySettings: []string{"prefix", "envLine"}},
			true, nil,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv.",
				copied,
				"dv: prefix and envLine from [dev] go to each clone with an older pool when dv first runs in it.",
			},
		},
		{
			config.Upgraded{
				Repository:         config.RepositoryRefused{Path: filepath.Join(home, "gone"), Reason: errors.New("stat ~/gone: no such file or directory")},
				RepositorySettings: []string{"envLine"},
			},
			true, nil,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv.",
				copied,
				"dv: ~/gone cannot become a context: stat ~/gone: no such file or directory; envLine stays in [dev].",
			},
		},
		{
			config.Upgraded{Repository: config.NoRepository{}, RepositorySettings: []string{"envLine"}},
			true, nil,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv.",
				copied,
				"dv: envLine from [dev] goes to each clone with an older pool when dv first runs in it.",
			},
		},
		{
			config.Upgraded{Repository: config.NoRepository{}, RepositorySettings: []string{"root", "syncEnv", "envLine"}},
			true, nil,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv.",
				copied,
				"dv: root, syncEnv, and envLine from [dev] go to each clone with an older pool when dv first runs in it.",
			},
		},
		{
			config.Upgraded{Repository: config.NoRepository{}, Shared: []config.Key{config.KeyPalette}, RepositorySettings: []string{"envLine"}},
			true, refusedPool,
			[]string{
				"dv: copied [dev] from your global git config into ~/config/dv: palette for all contexts.",
				copied,
				"dv: found an older pool, but ~/other/app cannot become a context: a context named app already exists; choose another name.",
			},
		},
		{
			config.Upgraded{}, false, refusedPool,
			[]string{"dv: found an older pool, but ~/other/app cannot become a context: a context named app already exists; choose another name."},
		},
		{config.Upgraded{}, false, nil, nil},
	} {
		got := upgradeNotice(example.upgraded, example.fromGitConfig, example.pool)
		if strings.Join(got, "\n") != strings.Join(example.want, "\n") {
			t.Errorf("notice for %+v, %v, %+v:\n%s\nwant\n%s", example.upgraded, example.fromGitConfig, example.pool, strings.Join(got, "\n"), strings.Join(example.want, "\n"))
		}
	}
}

func TestUpgradeNoticeForAnOlderPoolWithoutDev(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "code"), testrepo.Beside, 1)
	t.Chdir(r.Main)
	var code int
	notice := captureStderr(t, func() { code = Main(context.Background(), []string{"ls"}, "test") })
	want := "dv: found an older pool, so ~/code/app is now the context app, with its pool at ~/code/app-worktrees and its settings in ~/config/dv.\n"
	if code != 0 || notice != want {
		t.Fatalf("exit %d, stderr %q, want %q", code, notice, want)
	}
}

// An older dv's user without dev.repo, who first runs the new dv outside
// their clone, is told the repository settings wait for each older pool.
// Following that registers the pool with them, carried as the upgrade carries
// them, and the .env edited by hand is flagged, never overwritten.
func TestFollowingTheUpgradeNoticeNeverOverwritesAHandEditedEnv(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, filepath.Join(home, "code"), testrepo.Beside, 2)
	setOlder(t, "syncEnv", "true", "envLine", "DB=app_{name}")
	// The older dv wrote every .env after the source last changed; dev-1's
	// was edited by hand since.
	worktrees := []string{r.Main, r.Slot(1), r.Slot(2)}
	writeDated(t, filepath.Join(r.Root, ".env"), "A=1\n", time.Now().Add(-2*time.Hour))
	for _, worktree := range worktrees {
		writeDated(t, filepath.Join(worktree, ".env"), "A=1\nDB=app_"+filepath.Base(worktree)+"\n", time.Now().Add(-time.Hour))
	}
	writeDated(t, filepath.Join(r.Slot(1), ".env"), "A=1\nDB=app_dev-1\nMINE=keep\n", time.Now().Add(-30*time.Minute))
	before := map[string]string{}
	for _, worktree := range worktrees {
		data, _ := os.ReadFile(filepath.Join(worktree, ".env"))
		before[worktree] = string(data)
	}
	ctx := context.Background()

	t.Chdir(home)
	var code int
	notice := captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	if want := "\ndv: syncEnv and envLine from [dev] go to each clone with an older pool when dv first runs in it.\n"; code != 1 || !strings.Contains(notice, want) {
		t.Fatalf("the first run, from home: exit %d, stderr\n%s", code, notice)
	}

	t.Chdir(r.Slot(2))
	notice = captureStderr(t, func() {
		captureStdout(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	})
	if want := "dv: found an older pool, so ~/code/app is now the context app, with its pool at ~/code/app-worktrees and its settings in ~/config/dv.\n"; code != 0 || notice != want {
		t.Fatalf("the run inside the pool: exit %d, stderr %q, want %q", code, notice, want)
	}
	var changes string
	warnings := captureStderr(t, func() {
		changes = captureStdout(t, func() { code = Main(ctx, []string{"sync", "env"}, "test") })
	})
	if code != 1 || changes != "" || strings.Count(warnings, "warning:") != 1 || !strings.Contains(warnings, "dev-1") {
		t.Fatalf("dv sync env: exit %d, stdout %q, stderr %q; want only dev-1 flagged", code, changes, warnings)
	}
	for _, worktree := range worktrees {
		if data, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(data) != before[worktree] {
			t.Fatalf("%s/.env = %q, want %q", filepath.Base(worktree), data, before[worktree])
		}
	}
}

// The older dv managed any clone DEV_REPO picked with [dev]'s settings, even
// with dev.repo naming another, and wrote that clone's .env files from them.
// Once dv registers the clone's older pool, sync finds every .env as it
// should be: it neither rewrites nor flags any of them.
func TestAClonePickedThroughDevRepoKeepsEveryEnv(t *testing.T) {
	home := testrepo.Isolate(t)
	app := testrepo.BuildClone(t, filepath.Join(home, "code"), "app", 0)
	docs := testrepo.BuildClone(t, filepath.Join(home, "code"), "docs", 2)
	setOlder(t, "repo", app.Main, "syncEnv", "true", "envLine", "DB=docs_{name}")
	worktrees := []string{docs.Main, docs.Slot(1), docs.Slot(2)}
	writeDated(t, filepath.Join(docs.Root, ".env"), "TOKEN=2\n", time.Now().Add(-2*time.Hour))
	for _, worktree := range worktrees {
		writeDated(t, filepath.Join(worktree, ".env"), "TOKEN=2\nDB=docs_"+filepath.Base(worktree)+"\n", time.Now().Add(-time.Hour))
	}
	envFiles := func() map[string]string {
		files := map[string]string{}
		for _, worktree := range worktrees {
			path := filepath.Join(worktree, ".env")
			data, _ := os.ReadFile(path)
			info, _ := os.Stat(path)
			files[path] = info.ModTime().String() + "\n" + string(data)
		}
		return files
	}
	before := envFiles()
	ctx := context.Background()

	t.Chdir(docs.Slot(1))
	var code int
	captureStderr(t, func() {
		captureStdout(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	})
	if code != 0 {
		t.Fatalf("the first run in docs: exit %d", code)
	}
	var changes string
	warnings := captureStderr(t, func() {
		changes = captureStdout(t, func() { code = Main(ctx, []string{"sync", "env"}, "test") })
	})
	if code != 0 || changes != "Everything is in sync.\n" || warnings != "" {
		t.Fatalf("dv sync env: exit %d, stdout %q, stderr %q; want nothing to do", code, changes, warnings)
	}
	if after := envFiles(); !maps.Equal(before, after) {
		t.Fatalf("the .env files changed:\nbefore %v\nafter  %v", before, after)
	}
}

// Without [dev], every clone with an older pool becomes a context the first
// time dv runs in it, or points DEV_REPO into it, whatever ran before.
func TestEveryOlderPoolBecomesAContextWhereDvRuns(t *testing.T) {
	home := testrepo.Isolate(t)
	ctx := context.Background()
	silence(t)
	t.Chdir(home)
	if code := Main(ctx, []string{"config", "palette", "ember"}, "test"); code != 0 {
		t.Fatalf("dv config palette ember: exit %d", code)
	}
	for _, name := range []string{"app", "docs"} {
		clone := testrepo.BuildClone(t, filepath.Join(home, "code"), name, 2)
		t.Chdir(clone.Slot(1))
		if code := Main(ctx, []string{"ls"}, "test"); code != 0 {
			t.Fatalf("dv ls in %s: exit %d", name, code)
		}
	}
	site := testrepo.BuildClone(t, filepath.Join(home, "code"), "site", 1)
	t.Chdir(home)
	t.Setenv(config.SelectorEnvVar, site.Main)
	cdPath := cdFile(t)
	if code := Main(ctx, []string{"main"}, "test"); code != 0 || readCD(t, cdPath) != site.Main {
		t.Fatalf("dv main with DEV_REPO in site: exit %d, cd %q", code, readCD(t, cdPath))
	}
	registered, _, err := config.Contexts(ctx)
	if err != nil || len(registered) != 3 {
		t.Fatalf("contexts = %v, %v", registered, err)
	}
}

// Inside a clone made with --separate-git-dir, and inside its linked
// worktrees, every command runs as it does in any clone, and the older pool
// beside its git directory becomes its context.
func TestEveryCommandWorksInACloneWithASeparateGitDirectory(t *testing.T) {
	home := testrepo.Isolate(t)
	gitDirectory := filepath.Join(home, "git", "app")
	app := testrepo.BuildSeparateGitDir(t, filepath.Join(home, "code"), "app", gitDirectory, 0)
	linked := filepath.Join(home, "elsewhere", "hotfix")
	app.Git(app.Main, "worktree", "add", "-q", "--detach", linked, "origin/main")
	ctx := context.Background()
	run := func(dir string, args ...string) (int, string) {
		t.Helper()
		t.Chdir(dir)
		var code int
		stderr := captureStderr(t, func() {
			captureStdout(t, func() { code = Main(ctx, args, "test") })
		})
		return code, stderr
	}

	for _, dir := range []string{app.Main, linked} {
		if code, stderr := run(dir, "config", "palette"); code != 0 || stderr != "" {
			t.Fatalf("dv config palette in %s: exit %d, stderr %q", dir, code, stderr)
		}
	}
	if code, stderr := run(app.Main, "ls"); code != 1 || !strings.Contains(stderr, "not in a context: "+tildify(app.Main)+" is a clone dv does not manage yet") {
		t.Fatalf("dv ls in the clone: exit %d, stderr %q", code, stderr)
	}

	app.Git(app.Main, "worktree", "add", "-q", "--detach", filepath.Join(gitDirectory+"-worktrees", "dev-1"), "origin/main")
	if code, stderr := run(app.Main, "ls"); code != 0 || !strings.Contains(stderr, "is now the context app") {
		t.Fatalf("dv ls in the clone with an older pool: exit %d, stderr %q", code, stderr)
	}
	if code, stderr := run(linked, "ls"); code != 0 || stderr != "" {
		t.Fatalf("dv ls in the linked worktree: exit %d, stderr %q", code, stderr)
	}
}

func TestConfigRepoExplainsContexts(t *testing.T) {
	testrepo.New(t, 1)
	for _, args := range [][]string{{"config", "repo"}, {"config", "repo", "/somewhere"}, {"repo"}} {
		var code int
		out := captureStderr(t, func() { code = Main(context.Background(), args, "test") })
		if code != 2 || !strings.Contains(out, "dv finds the context from where you stand") || !strings.Contains(out, "Run dv init inside a clone") {
			t.Errorf("dv %s: exit %d, stderr %q", strings.Join(args, " "), code, out)
		}
	}
}

func TestConfigEnvLineWritesTheEnvSuffix(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	suffix := r.Context.EnvSuffixPath()
	run := func(args ...string) (code int, stdout, stderr string) {
		stderr = captureStderr(t, func() {
			stdout = captureStdout(t, func() { code = Main(ctx, append([]string{"config", "envLine"}, args...), "test") })
		})
		return code, stdout, stderr
	}

	if code, stdout, stderr := run(); code != 0 || stdout != "" || !strings.Contains(stderr, "The env suffix is empty") {
		t.Fatalf("with no suffix: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, _ := run(" DATABASE_URL=postgres://localhost/app-{name} "); code != 0 || stdout != "set the env suffix in "+suffix+"\n" {
		t.Fatalf("set: exit %d, stdout %q", code, stdout)
	}
	if data, _ := os.ReadFile(suffix); string(data) != "DATABASE_URL=postgres://localhost/app-{name}\n" {
		t.Fatalf("env suffix = %q", data)
	}
	if code, stdout, _ := run(); code != 0 || stdout != "DATABASE_URL=postgres://localhost/app-{name}\n" {
		t.Fatalf("show: exit %d, stdout %q", code, stdout)
	}

	// Replacing a suffix of several lines says so.
	if err := os.WriteFile(suffix, []byte("A={name}\nB=1\nC=2\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run("D=1"); code != 0 || !strings.Contains(stderr, "replaced a suffix of 3 lines") {
		t.Fatalf("replace: exit %d, stderr %q", code, stderr)
	}

	if code, _, _ := run("--unset"); code != 0 {
		t.Fatalf("unset: exit %d", code)
	}
	if data, err := os.ReadFile(suffix); err != nil || len(data) != 0 {
		t.Fatalf("after --unset the suffix holds %q, %v; want an empty file", data, err)
	}
	if code, _, _ := run("a", "b"); code != 2 {
		t.Fatalf("two values: exit %d", code)
	}
	if code, _, _ := run(""); code != 1 {
		t.Fatalf("an empty value: exit %d", code)
	}

	t.Chdir(r.Dir)
	if code, _, stderr := run("X=1"); code != 1 || !strings.Contains(stderr, "inside a context") {
		t.Fatalf("outside a context: exit %d, stderr %q", code, stderr)
	}
}

// Emptying the suffix is a change sync must carry into every .env, which it
// can only see while the file is there to be dated.
func TestEmptyingTheEnvSuffixReachesEveryEnv(t *testing.T) {
	r := testrepo.New(t, 1)
	ctx := context.Background()
	silence(t)
	twoHoursAgo, hourAgo := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	source := filepath.Join(r.Root, ".env")
	writeDated(t, source, "A=1\n", twoHoursAgo)
	if code := Main(ctx, []string{"config", "envLine", "PORT={name}"}, "test"); code != 0 {
		t.Fatalf("set envLine: exit %d", code)
	}
	for _, worktree := range []string{r.Main, r.Slot(1)} {
		writeDated(t, filepath.Join(worktree, ".env"), "A=1\nPORT="+filepath.Base(worktree)+"\n", hourAgo)
	}

	if code := Main(ctx, []string{"config", "envLine", "--unset"}, "test"); code != 0 {
		t.Fatalf("unset envLine: exit %d", code)
	}
	if code := Main(ctx, []string{"sync", "env"}, "test"); code != 0 {
		t.Fatalf("sync after emptying the suffix: exit %d, want every .env rewritten", code)
	}
	for _, worktree := range []string{r.Main, r.Slot(1)} {
		if data, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(data) != "A=1\n" {
			t.Fatalf("%s/.env = %q", filepath.Base(worktree), data)
		}
	}
}

// dv config envLine changes the env suffix as dv config env does: it
// rewrites only the .env files dv wrote, and leaves one edited by hand
// dated after the change, so no automatic sync later overwrites it.
func TestConfigEnvLineKeepsAHandEditedEnv(t *testing.T) {
	for _, change := range [][]string{{"PORT=30{name}"}, {"--unset"}} {
		t.Run(change[0], func(t *testing.T) {
			r := testrepo.New(t, 2)
			ctx := context.Background()
			if err := config.Set(ctx, r.Context.File(), config.KeySyncEnv, "true"); err != nil {
				t.Fatal(err)
			}
			if err := r.Context.SetEnvSuffix("DEBUG=1\n"); err != nil {
				t.Fatal(err)
			}
			twoHoursAgo, hourAgo := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
			writeDated(t, filepath.Join(r.Root, ".env"), "SHARED=1\n", twoHoursAgo)
			if err := os.Chtimes(r.Context.EnvSuffixPath(), twoHoursAgo, twoHoursAgo); err != nil {
				t.Fatal(err)
			}
			writeDated(t, filepath.Join(r.Slot(1), ".env"), "SHARED=1\nDEBUG=1\n", hourAgo)
			handEdited := filepath.Join(r.Slot(2), ".env")
			writeDated(t, handEdited, "SHARED=1\nDEBUG=1\nHAND=1\n", hourAgo)

			code, stdout, stderr := run(t, append([]string{"config", "envLine"}, change...)...)
			if code != 1 || !strings.Contains(stdout, "dev-1: wrote .env") || !strings.Contains(stderr, "dev-2 env: .env is not what dv wrote") {
				t.Fatalf("envLine: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			code, stdout, stderr = run(t, "sync", "env")
			if code != 1 || strings.Contains(stdout, "dev-2: wrote .env") || !strings.Contains(stderr, "dev-2 env: .env was edited after") {
				t.Fatalf("dv sync env after envLine: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if env, _ := os.ReadFile(handEdited); string(env) != "SHARED=1\nDEBUG=1\nHAND=1\n" {
				t.Fatalf("dev-2's .env = %q", env)
			}
		})
	}
}

// Setting envLine to the line it holds already changes nothing, so the env
// suffix keeps its date and no sync takes it for a change.
func TestConfigEnvLineSetUnchangedKeepsTheSuffixDate(t *testing.T) {
	r := testrepo.New(t, 1)
	if err := r.Context.SetEnvSuffix("PORT={name}\n"); err != nil {
		t.Fatal(err)
	}
	dayAgo := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(r.Context.EnvSuffixPath(), dayAgo, dayAgo); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := run(t, "config", "envLine", "PORT={name}"); code != 0 || stdout != "The env suffix is unchanged.\n" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	if info, err := os.Stat(r.Context.EnvSuffixPath()); err != nil || !info.ModTime().Equal(dayAgo) {
		t.Fatalf("the env suffix's date moved: %v, %v", info.ModTime(), err)
	}
}

func writeDated(t *testing.T, path, content string, modified time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}
