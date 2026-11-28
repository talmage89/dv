package pool

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Cache persists the slow-to-compute parts of the pool's state between runs
// so the first frame can show last-known values while fresh ones load.
type Cache struct {
	Statuses map[string]Status
	Sessions map[string][]Session
}

// cacheFile is the cache as it is stored.
type cacheFile struct {
	Statuses map[string]Status          `json:"statuses"`
	Sessions map[string][]cachedSession `json:"sessions"`
}

// cachedSession is a session as the cache stores it. Caches written before
// sessions named their runtime hold Claude Code sessions with Claude Code's
// own status and state in place of a runtime and an activity.
type cachedSession struct {
	Runtime      string   `json:"runtime,omitempty"`
	Name         string   `json:"name,omitempty"`
	Background   bool     `json:"background,omitempty"`
	Activity     Activity `json:"activity,omitempty"`
	WaitingFor   string   `json:"waitingFor,omitempty"`
	ClaudeStatus string   `json:"status,omitempty"`
	ClaudeState  string   `json:"state,omitempty"`
}

func cacheSession(s Session) cachedSession {
	return cachedSession{Runtime: s.Runtime, Name: s.Name, Background: s.Background, Activity: s.Activity, WaitingFor: s.WaitingFor}
}

// session reads a cached session, upgrading one from an older cache.
func (c cachedSession) session() Session {
	s := Session{Runtime: c.Runtime, Name: c.Name, Background: c.Background, Activity: c.Activity, WaitingFor: c.WaitingFor}
	if s.Runtime == "" {
		s.Runtime = claudeRuntimeName
	}
	if s.Activity == "" {
		s.Activity = claudeAgentActivity(c.ClaudeStatus, c.ClaudeState)
	}
	return s
}

func (r *Repo) cachePath() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	sum := sha1.Sum([]byte(r.Main))
	return filepath.Join(dir, "dv", "state-"+hex.EncodeToString(sum[:6])+".json")
}

// LoadCache returns the persisted state, or an empty cache.
func (r *Repo) LoadCache() Cache {
	c := Cache{Statuses: map[string]Status{}, Sessions: map[string][]Session{}}
	path := r.cachePath()
	if path == "" {
		return c
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var stored cacheFile
	if json.Unmarshal(data, &stored) != nil {
		return c
	}
	for worktree, status := range stored.Statuses {
		c.Statuses[worktree] = status
	}
	for worktree, sessions := range stored.Sessions {
		for _, session := range sessions {
			c.Sessions[worktree] = append(c.Sessions[worktree], session.session())
		}
	}
	return c
}

// SaveCache persists c. Failures are ignored: the cache is an optimization.
func (r *Repo) SaveCache(c Cache) {
	path := r.cachePath()
	if path == "" {
		return
	}
	stored := cacheFile{Statuses: c.Statuses, Sessions: map[string][]cachedSession{}}
	for worktree, sessions := range c.Sessions {
		for _, session := range sessions {
			stored.Sessions[worktree] = append(stored.Sessions[worktree], cacheSession(session))
		}
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = writeFileAtomic(path, data, 0o644)
}
