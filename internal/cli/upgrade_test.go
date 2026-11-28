package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
		"dv: copied your settings from [dev] in your global git config into ~/config/dv:",
		"  context app   ~/code/app, pool ~/code/app-worktrees, env file contexts/app/env (was envLine)",
		"  all contexts  palette",
		"dv ignores [dev] from now on. Once no older dv needs it, remove it with:",
		"  git config --global --remove-section dev",
	}, "\n") + "\n"
	if code != 0 || notice != want {
		t.Fatalf("first run: exit %d, stderr\n%s\nwant\n%s", code, notice, want)
	}

	notice = captureStderr(t, func() { code = Main(ctx, []string{"ls"}, "test") })
	if code != 0 || notice != "" {
		t.Fatalf("second run: exit %d, stderr %q", code, notice)
	}
}

// The upgrade runs before dv resolves where it stands, so a stored
// repository is a context by the time the command looks for one.
func TestUpgradeRunsBeforeTheCommandResolves(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main)
	t.Chdir(r.Slot(1))
	f := cdFile(t)
	silence(t)
	if code := Main(context.Background(), []string{"main"}, "test"); code != 0 || readCD(t, f) != r.Main {
		t.Fatalf("dv main: exit %d, cd %q", code, readCD(t, f))
	}
}

func TestUpgradeNoticeNamesWhatStayedBehind(t *testing.T) {
	home := testrepo.Isolate(t)
	settingsDir, _ := config.Dir()
	for _, c := range []struct {
		upgraded config.Upgraded
		want     []string
	}{
		{
			config.Upgraded{FromGitConfig: true, Repository: config.RepositoryRefused{Path: filepath.Join(home, "gone"), Reason: errors.New("stat ~/gone: no such file or directory")}, Shared: []config.Key{config.KeyUser}},
			[]string{
				"dv: copied your settings from [dev] in your global git config into ~/config/dv:",
				"  no context    ~/gone cannot become one: stat ~/gone: no such file or directory. Run dv inside it to set it up, then copy its settings from [dev] with dv config.",
				"  all contexts  user",
				"dv ignores [dev] from now on. Once no older dv needs it, remove it with:",
				"  git config --global --remove-section dev",
			},
		},
		{
			config.Upgraded{FromGitConfig: true, Repository: config.NoRepository{Uncarried: []string{"prefix", "envLine"}}},
			[]string{
				"dv: copied your settings from [dev] in your global git config into ~/config/dv:",
				"  no context  prefix, envLine stay in [dev]: it names no repository. Run dv inside your clone to set it up, then set them with dv config.",
				"dv ignores [dev] from now on. Once no older dv needs it, remove it with:",
				"  git config --global --remove-section dev",
			},
		},
		{
			config.Upgraded{Repository: config.RepositoryRefused{Path: filepath.Join(home, ".app"), Reason: errors.New(`".app" cannot name a context`)}},
			[]string{`dv: found an older pool, but ~/.app cannot become a context: ".app" cannot name a context.`},
		},
	} {
		if got := upgradeNotice(c.upgraded); strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("notice for %+v:\n%s\nwant\n%s", c.upgraded, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
	if !strings.HasPrefix(settingsDir, home) {
		t.Fatalf("the settings directory %s is outside the isolated home", settingsDir)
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

func TestConfigRepoExplainsContexts(t *testing.T) {
	testrepo.New(t, 1)
	for _, args := range [][]string{{"config", "repo"}, {"config", "repo", "/somewhere"}, {"repo"}} {
		var code int
		out := captureStderr(t, func() { code = Main(context.Background(), args, "test") })
		if code != 2 || !strings.Contains(out, "dv finds the repository from where you stand") || !strings.Contains(out, "Run dv inside a clone") {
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
	if _, err := os.Stat(suffix); !os.IsNotExist(err) {
		t.Fatalf("the suffix remains: %v", err)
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
