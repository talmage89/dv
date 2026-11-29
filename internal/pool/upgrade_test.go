package pool

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/gitx"
	"github.com/talmage89/dv/internal/testrepo"
)

// These tests prove that upgrading from the dv before contexts (9d003f8)
// changes nothing a user sees. What that version resolved and wrote comes
// from its own code, kept below unchanged apart from names, not from a
// restatement of the new rules.

// olderReadGitConfig is that version's readGitConfig.
func olderReadGitConfig(ctx context.Context) (map[string]string, error) {
	out, err := gitx.Run(ctx, "", "config", "--global", "--get-regexp", `^dev\.`)
	if err != nil {
		if gitx.ExitCode(err) == 1 {
			return map[string]string{}, nil
		}
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(line, " ")
		if k = strings.TrimPrefix(k, "dev."); k != "" {
			m[strings.ToLower(k)] = v
		}
	}
	return m, nil
}

// olderExpectedEnv is that version's expectedEnv: the .env its sync wrote.
func olderExpectedEnv(src []byte, line, name string) []byte {
	var b bytes.Buffer
	b.Write(src)
	if line == "" {
		return b.Bytes()
	}
	if len(src) > 0 && src[len(src)-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString(strings.ReplaceAll(line, "{name}", name))
	b.WriteByte('\n')
	return b.Bytes()
}

// olderSetup is what that version's Load and Open resolved: the repository,
// its pool, and the settings its sync and sweep read.
type olderSetup struct {
	main, root, prefix, user, base, emails string
	syncEnv                                bool
	envSource, envLine                     string
}

// resolveOlder resolves settings as that version's Load and Open did, from
// the environment, [dev], and the repository in the working directory.
func resolveOlder(t *testing.T) olderSetup {
	t.Helper()
	ctx := context.Background()
	stored, err := olderReadGitConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	get := func(key, envVar string) string {
		if value := os.Getenv(envVar); envVar != "" && value != "" {
			return value
		}
		return stored[strings.ToLower(key)]
	}
	hint := get("repo", "DEV_REPO")
	if hint == "" {
		pwd, _ := os.Getwd()
		hint, _ = gitx.Run(ctx, pwd, "rev-parse", "--show-toplevel")
	}
	out, err := gitx.Run(ctx, hint, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	var setup olderSetup
	setup.main = gitx.ParseWorktrees(out)[0].Path
	or := func(value, fallback string) string {
		if value != "" {
			return value
		}
		return fallback
	}
	setup.root = filepath.Clean(or(get("root", "DEV_ROOT"), setup.main+"-worktrees"))
	setup.prefix = or(get("prefix", ""), "dev-")
	setup.user = or(get("user", "DEV_USER"), os.Getenv("USER"))
	originHead, err := gitx.Run(ctx, setup.main, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil || originHead == "" {
		originHead = "origin/main"
	}
	setup.base = or(get("base", ""), originHead)
	email, _ := gitx.Run(ctx, setup.main, "config", "user.email")
	setup.emails = or(get("emails", ""), email)
	setup.syncEnv, err = strconv.ParseBool(or(get("syncEnv", ""), "false"))
	if err != nil {
		setup.syncEnv = false
	}
	setup.envSource = or(get("envSource", ""), filepath.Join(or(get("root", "DEV_ROOT"), setup.main+"-worktrees"), ".env"))
	setup.envLine = get("envLine", "")
	return setup
}

func setOlder(t *testing.T, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if out, err := exec.Command("git", "config", "--global", "dev."+pairs[i], pairs[i+1]).CombinedOutput(); err != nil {
			t.Fatalf("git config dev.%s: %v\n%s", pairs[i], err, out)
		}
	}
}

func TestUpgradeChangesNothingAUserSees(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		layout testrepo.Layout
		// setUp writes [dev] and returns where the older dv was run.
		setUp  func(t *testing.T, r *testrepo.Repo) string
		source string
	}{
		{
			name:   "beside with a stored repository",
			layout: testrepo.Beside,
			setUp: func(t *testing.T, r *testrepo.Repo) string {
				setOlder(t, "repo", r.Slot(2), "syncEnv", "true", "user", "alex",
					"envLine", "DATABASE_URL=postgres://localhost:5432/app-{name}")
				return r.Dir
			},
			source: "SECRET=1\nMODE=dev", // no final newline, so the line needs one first
		},
		{
			name:   "nested with a stored repository",
			layout: testrepo.Nested,
			setUp: func(t *testing.T, r *testrepo.Repo) string {
				setOlder(t, "repo", r.Main, "root", r.Root, "syncEnv", "true", "emails", "alex@example.com",
					"envSource", filepath.Join(r.Root, "shared.env"), "envLine", "PORT_FILE=/tmp/{name}.port")
				return r.Dir
			},
			source: "SECRET=1\n",
		},
		{
			name:   "beside found where dv runs",
			layout: testrepo.Beside,
			setUp: func(t *testing.T, r *testrepo.Repo) string {
				setOlder(t, "syncEnv", "1", "envLine", "  INDENTED={name} # kept as it was")
				return r.Slot(1)
			},
			source: "",
		},
		{
			name:   "nested found where dv runs",
			layout: testrepo.Nested,
			setUp: func(t *testing.T, r *testrepo.Repo) string {
				setOlder(t, "root", r.Root, "prefix", "dev-", "syncEnv", "true", "envLine", "NAME={name}")
				return r.Main
			},
			source: "A=1\n\n",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			home := testrepo.Isolate(t)
			r := testrepo.Build(t, filepath.Join(home, "code"), scenario.layout, 3)
			t.Chdir(scenario.setUp(t, r))
			older := resolveOlder(t)
			if scenario.layout == testrepo.Nested && filepath.Dir(older.main) != older.root {
				t.Fatalf("the nested fixture's pool directory %s does not hold its clone %s", older.root, older.main)
			}

			// The older sync wrote every worktree's .env after the source last
			// changed; dev-2's was edited by hand after that.
			hourAgo, halfHourAgo := time.Now().Add(-time.Hour), time.Now().Add(-30*time.Minute)
			writeAt(t, older.envSource, []byte(scenario.source), hourAgo.Add(-time.Hour))
			worktrees := []string{r.Main, r.Slot(1), r.Slot(2), r.Slot(3)}
			wrote := map[string][]byte{}
			for _, worktree := range worktrees {
				wrote[worktree] = olderExpectedEnv([]byte(scenario.source), older.envLine, filepath.Base(worktree))
				writeAt(t, filepath.Join(worktree, ".env"), wrote[worktree], hourAgo)
			}
			wrote[r.Slot(2)] = []byte("SECRET=mine\n")
			writeAt(t, filepath.Join(r.Slot(2), ".env"), wrote[r.Slot(2)], halfHourAgo)

			upgraded, done, err := config.Upgrade(context.Background())
			if err != nil || !done {
				t.Fatalf("Upgrade = %+v, %v, %v", upgraded, done, err)
			}
			repository := upgraded.Repository
			if _, namedNone := repository.(config.NoRepository); namedNone {
				// Without dev.repo, dv registers the older pool where it stands.
				location, _, _, err := config.Resolve(context.Background(), "")
				clone, inClone := location.(config.InRepository)
				if err != nil || !inClone {
					t.Fatalf("where the older dv ran resolves to %#v, %v", location, err)
				}
				found, hasPool, err := config.RegisterOlderPool(context.Background(), clone.Main)
				if err != nil || !hasPool {
					t.Fatalf("RegisterOlderPool = %#v, %v, %v", found, hasPool, err)
				}
				repository = found
			}
			upgradedContext, ok := repository.(config.RepositoryAsContext)
			if !ok {
				t.Fatalf("the repository became %#v", repository)
			}
			repo, err := Open(context.Background(), upgradedContext.Context)
			if err != nil {
				t.Fatal(err)
			}

			// The pool resolves exactly as before.
			got := olderSetup{
				main: repo.Main, root: repo.Root, prefix: repo.Prefix, user: repo.User, base: repo.Base,
				emails: repo.Config.String(config.KeyEmails), syncEnv: repo.Config.Bool(config.KeySyncEnv),
				envSource: repo.Config.String(config.KeyEnvSource), envLine: older.envLine,
			}
			if got != older {
				t.Fatalf("after upgrading, the setup is\n%+v\nwhere the older dv had\n%+v", got, older)
			}
			if !slices.Equal(repo.Emails, splitEmails(older.emails)) {
				t.Fatalf("emails = %v, want %v", repo.Emails, splitEmails(older.emails))
			}
			snap, err := repo.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var slots []string
			for _, slot := range snap.Slots {
				if slot.Detached() {
					slots = append(slots, slot.Path)
				}
			}
			if want := []string{r.Slot(1), r.Slot(2), r.Slot(3)}; snap.Main.Path != r.Main || !slices.Equal(slots, want) {
				t.Fatalf("snapshot: main %s, free %v; want %s, %v", snap.Main.Path, slots, r.Main, want)
			}
			if free, err := freeSlot(context.Background(), snap, slotSessions(context.Background(), snap), nil); err != nil || free.Path != r.Slot(1) {
				t.Fatalf("the next free worktree is %s, %v", free.Path, err)
			}

			// Sync rewrites none of the .env files and flags only the one the
			// older dv flagged too: edited after the source.
			report := repo.SyncEnv(worktrees, SyncAuto)
			if len(report.Changes) != 0 || len(report.Issues) != 1 || report.Issues[0].Worktree != "dev-2" {
				t.Fatalf("sync after upgrading = %+v", report)
			}
			for _, worktree := range worktrees {
				if have, _ := os.ReadFile(filepath.Join(worktree, ".env")); !bytes.Equal(have, wrote[worktree]) {
					t.Fatalf("%s/.env = %q, want %q", filepath.Base(worktree), have, wrote[worktree])
				}
			}

			// What the new sync writes is byte for byte what the older one wrote.
			if err := os.Remove(filepath.Join(r.Slot(3), ".env")); err != nil {
				t.Fatal(err)
			}
			if report := repo.SyncEnv(worktrees, SyncAuto); len(report.Changes) != 1 {
				t.Fatalf("sync of a missing .env = %+v", report)
			}
			want := olderExpectedEnv([]byte(scenario.source), older.envLine, "dev-3")
			if have, _ := os.ReadFile(filepath.Join(r.Slot(3), ".env")); !bytes.Equal(have, want) {
				t.Fatalf("dev-3/.env = %q, want %q", have, want)
			}
		})
	}
}

// DEV_ROOT and DEV_USER override for one shell as they did, and the .env
// source keeps following the root they set.
func TestUpgradeKeepsEnvironmentOverrides(t *testing.T) {
	home := testrepo.Isolate(t)
	r := testrepo.Build(t, home, testrepo.Beside, 1)
	setOlder(t, "repo", r.Main, "user", "alex", "syncEnv", "true")
	t.Chdir(r.Main)
	upgraded, done, err := config.Upgrade(context.Background())
	if err != nil || !done {
		t.Fatalf("Upgrade = %+v, %v, %v", upgraded, done, err)
	}

	t.Setenv("DEV_ROOT", filepath.Join(home, "elsewhere"))
	t.Setenv("DEV_USER", "sam")
	older := resolveOlder(t)
	location, _, _, err := config.Resolve(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	in, ok := location.(config.InContext)
	if !ok {
		t.Fatalf("the clone resolves to %#v", location)
	}
	repo, err := Open(context.Background(), in.Context)
	if err != nil {
		t.Fatal(err)
	}
	if repo.Root != older.root || repo.User != older.user || repo.Config.String(config.KeyEnvSource) != older.envSource {
		t.Fatalf("root %s, user %s, env source %s; the older dv had %s, %s, %s",
			repo.Root, repo.User, repo.Config.String(config.KeyEnvSource), older.root, older.user, older.envSource)
	}
}

func writeAt(t *testing.T, path string, content []byte, modified time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}
