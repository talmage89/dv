package pool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// claudeCode is Claude Code as an agent runtime. `claude agents --json` says
// what each session is doing; versions without it are found as running
// claude processes, without that detail.
type claudeCode struct{}

func (claudeCode) Name() string { return "claude" }

func (claudeCode) Installed() bool {
	_, err := exec.LookPath("claude")
	return err == nil
}

func (claudeCode) Sessions(ctx context.Context) ([]Session, error) {
	if sessions, ok := claudeAgents(ctx); ok {
		return sessions, nil
	}
	return claudeProcesses(ctx), nil
}

// claudeAgents reads `claude agents --json`, which lists interactive and
// background sessions with their status. It reports false when Claude Code
// cannot answer, as versions without the command cannot.
func claudeAgents(ctx context.Context) ([]Session, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runtimeOutput(ctx, "claude", "agents", "--json")
	if err != nil {
		return nil, false
	}
	var agents []struct {
		Cwd        string `json:"cwd"`
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		WaitingFor string `json:"waitingFor"`
		State      string `json:"state"`
	}
	if json.Unmarshal(out, &agents) != nil {
		return nil, false
	}
	sessions := make([]Session, 0, len(agents))
	for _, agent := range agents {
		sessions = append(sessions, Session{
			Dir:        agent.Cwd,
			Name:       agent.Name,
			Background: agent.Kind == "background",
			Activity:   claudeAgentActivity(agent.Status, agent.State),
			WaitingFor: agent.WaitingFor,
		})
	}
	return sessions, true
}

// claudeAgentActivity reads Claude Code's status (busy, waiting, or idle) and
// a background session's state (working, blocked, done, failed, or stopped)
// as one activity. A finished background session reports idle as well, so
// its state decides.
func claudeAgentActivity(status, state string) Activity {
	switch {
	case state == "done" || state == "failed" || state == "stopped":
		return Activity(state)
	case status == "waiting" || state == "blocked":
		return ActivityWaiting
	case status == "busy" || state == "working":
		return ActivityBusy
	case status == "idle":
		return ActivityIdle
	}
	return ActivityRunning
}

// claudeProcesses finds running `claude` processes by their working
// directories, for Claude Code versions without `claude agents --json`.
func claudeProcesses(ctx context.Context) []Session {
	var sessions []Session
	for _, cwd := range claudeCwds(ctx) {
		sessions = append(sessions, Session{Dir: cwd, Activity: ActivityRunning})
	}
	return sessions
}

// claudeCwds lists the working directories of running `claude` processes.
func claudeCwds(ctx context.Context) []string {
	pidsOut, err := runtimeOutput(ctx, "pgrep", "-x", "claude")
	if err != nil {
		return nil // exit 1: no matching processes
	}
	pids := strings.Fields(string(pidsOut))
	if len(pids) == 0 {
		return nil
	}
	if runtime.GOOS == "linux" {
		var cwds []string
		for _, pid := range pids {
			if cwd, err := os.Readlink("/proc/" + pid + "/cwd"); err == nil {
				cwds = append(cwds, cwd)
			}
		}
		return cwds
	}
	out, _ := runtimeOutput(ctx, "lsof", "-a", "-p", strings.Join(pids, ","), "-d", "cwd", "-Fn")
	var cwds []string
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "n"); ok {
			cwds = append(cwds, p)
		}
	}
	return cwds
}

// runtimeOutput runs a command that asks after Claude Code's sessions and
// returns what it printed. As git is, a command whose context ends is sent
// SIGTERM and killed if it is still running after runtimeGrace, and a child
// it leaves holding its output, which would hold up the answer for as long as
// the child lives, is waited for no longer than that.
func runtimeOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = runtimeGrace
	out, err := cmd.Output()
	// ErrWaitDelay means the command succeeded and only a child it left
	// behind held its output open.
	if errors.Is(err, exec.ErrWaitDelay) {
		return out, nil
	}
	return out, err
}

// runtimeGrace is how long a command asking after sessions has to exit once
// asked to stop, and how long dv waits for output a child of it holds open:
// as long as git gets.
const runtimeGrace = 2 * time.Second
