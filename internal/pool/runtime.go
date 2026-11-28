package pool

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Runtime is anything that runs agent sessions in worktrees. Claude Code is
// registered from the start; RegisterRuntime adds others.
type Runtime interface {
	// Name identifies the runtime wherever its sessions show, such as "claude".
	Name() string
	// Installed reports whether the runtime is available on this machine.
	Installed() bool
	// Sessions lists the runtime's running sessions, each with the directory
	// it runs in.
	Sessions(ctx context.Context) ([]Session, error)
}

// Session is an agent session running in a worktree.
type Session struct {
	Runtime    string // name of the runtime running it
	Dir        string // working directory
	Name       string
	Background bool
	Activity   Activity
	WaitingFor string // what a waiting session needs
}

// Activity is one word for what a session is doing.
type Activity string

const (
	ActivityWaiting Activity = "waiting" // needs the user
	ActivityBusy    Activity = "busy"
	ActivityIdle    Activity = "idle"
	ActivityDone    Activity = "done" // a background session that finished
	ActivityFailed  Activity = "failed"
	ActivityStopped Activity = "stopped"
	ActivityRunning Activity = "running" // the runtime did not say what it is doing
)

var (
	runtimesLock sync.Mutex
	runtimes     = []Runtime{claudeCode{}}
)

// RegisterRuntime adds a runtime to the ones asked for sessions.
func RegisterRuntime(runtime Runtime) {
	runtimesLock.Lock()
	defer runtimesLock.Unlock()
	runtimes = append(runtimes, runtime)
}

// Runtimes returns the registered runtimes, Claude Code first.
func Runtimes() []Runtime {
	runtimesLock.Lock()
	defer runtimesLock.Unlock()
	return slices.Clone(runtimes)
}

// Sessions maps worktree path to the agent sessions running in it or in a
// directory beneath it that no other worktree holds. Every registered runtime
// is asked at once, and each session carries the name of the runtime that
// reported it. A runtime that fails to answer contributes no sessions.
func Sessions(ctx context.Context, worktrees []string) map[string][]Session {
	registered := Runtimes()
	reported := make([][]Session, len(registered))
	var asking sync.WaitGroup
	for i, runtime := range registered {
		asking.Add(1)
		go func() {
			defer asking.Done()
			sessions, err := runtime.Sessions(ctx)
			if err != nil {
				return
			}
			named := make([]Session, len(sessions))
			for j, session := range sessions {
				session.Runtime = runtime.Name()
				named[j] = session
			}
			reported[i] = named
		}()
	}
	asking.Wait()

	byWorktree := map[string][]Session{}
	for _, sessions := range reported {
		for _, session := range sessions {
			if worktree, ok := worktreeHolding(session.Dir, worktrees); ok {
				byWorktree[worktree] = append(byWorktree[worktree], session)
			}
		}
	}
	return byWorktree
}

// worktreeHolding returns the worktree that dir is, or is inside. A pool can
// sit inside the main worktree, so the deepest worktree holding dir wins.
func worktreeHolding(dir string, worktrees []string) (string, bool) {
	holding := ""
	for _, worktree := range worktrees {
		inside := dir == worktree || strings.HasPrefix(dir, worktree+string(filepath.Separator))
		if inside && len(worktree) > len(holding) {
			holding = worktree
		}
	}
	return holding, holding != ""
}
