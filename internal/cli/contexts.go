package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/talmage89/dv/internal/config"
	"github.com/talmage89/dv/internal/pool"
)

const contextsUsage = "usage: dv contexts [forget <name>]"

// contexts lists the contexts or forgets one: dv contexts.
func (s *session) contexts(args []string) int {
	notice, err := s.upgrade()
	printNotice(notice.take())
	if err != nil {
		return fail(err)
	}
	switch {
	case len(args) == 0:
		return s.listContexts()
	case len(args) == 2 && args[0] == "forget":
		return s.forgetContext(args[1])
	}
	fmt.Fprintln(os.Stderr, contextsUsage)
	return 2
}

// listContexts prints every context, most recently opened first, with its
// pool directory, its counts and when it was last opened. A context whose
// settings file cannot be read is listed last, saying why, so it can still
// be forgotten.
func (s *session) listContexts() int {
	registered, unreadable, err := config.Contexts(s.ctx)
	if err != nil {
		return fail(err)
	}
	if len(registered) == 0 && len(unreadable) == 0 {
		fmt.Println("dv manages no contexts yet. Run dv init inside a clone, or dv clone <url>, to set one up.")
		return 0
	}
	opened, err := config.LastOpened()
	if err != nil {
		return fail(err)
	}

	rows := make([][]string, len(registered))
	var reads sync.WaitGroup
	for i, listed := range registered {
		reads.Go(func() {
			rows[i] = contextRow(s.ctx, listed, ago(opened[listed.Name()]))
		})
	}
	reads.Wait()
	for _, broken := range unreadable {
		rows = append(rows, []string{broken.Context.Name(), broken.Err.Error()})
	}
	printTable(rows, 3)
	return 0
}

// contextRow is one context's row of the list: its name, its pool
// directory, its counts, free worktrees by the rule the home screen counts
// by, and when it was last opened.
func contextRow(ctx context.Context, listed config.Context, lastOpened string) []string {
	if lastOpened == "" {
		lastOpened = "never opened"
	}
	registration, err := listed.Registration(ctx)
	if err != nil {
		return []string{listed.Name(), err.Error()}
	}
	counted, err := pool.CountWorktrees(ctx, registration)
	counts := fmt.Sprintf("%d checked out · %d free", counted.CheckedOut, pool.CountFree(ctx, counted.Detached))
	switch {
	case errors.Is(err, pool.ErrCloneMissing):
		counts = "main clone missing at " + tildify(registration.Main)
	case err != nil:
		counts = err.Error()
	}
	return []string{listed.Name(), tildify(registration.Root), counts, lastOpened}
}

// forgetContext forgets the context named name: its settings go, and its
// directories stay.
func (s *session) forgetContext(name string) int {
	forgotten, found, err := config.Lookup(name)
	if err != nil {
		return fail(err)
	}
	if !found {
		return fail(fmt.Errorf("no context is named %s; dv contexts lists them", name))
	}
	if err := forgotten.Forget(s.ctx); err != nil {
		return fail(err)
	}
	fmt.Printf("Forgot %s: dv deleted its settings, its env suffix, its action log and its exec history in %s. Its clone, worktrees and pool directory are as they were.\n",
		name, tildify(forgotten.Dir()))
	return 0
}
