package config_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/testrepo"
)

// hiddenClone clones a fresh repository's origin into dir/.dotfiles with
// slots worktrees beside it, as an older dv pooled it, and returns the clone.
func hiddenClone(t *testing.T, dir string, slots int) string {
	t.Helper()
	r := testrepo.Build(t, filepath.Join(dir, "source"), testrepo.Beside, 0)
	clone := filepath.Join(dir, ".dotfiles")
	r.Git(dir, "clone", "-q", filepath.Join(r.Dir, "origin.git"), clone)
	for i := 1; i <= slots; i++ {
		r.Git(clone, "worktree", "add", "-q", "--detach", filepath.Join(clone+"-worktrees", "dev-"+strconv.Itoa(i)), "origin/main")
	}
	return clone
}

func TestAHiddenCloneNamesItsContextWithoutTheDots(t *testing.T) {
	home := testrepo.Isolate(t)
	clone := hiddenClone(t, home, 0)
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
	clone := hiddenClone(t, home, 2)
	setOlder(t, "repo", "~/.dotfiles", "syncEnv", "true")
	repository := asContext(t, mustUpgrade(t))
	if repository.Context.Name() != "dotfiles" || repository.Main != clone || repository.Root != clone+"-worktrees" {
		t.Fatalf("repository = %+v", repository)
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
