package pool

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Cache persists the slow-to-compute parts of the pool's state between runs
// so the first frame can show last-known values while fresh ones load.
type Cache struct {
	Statuses map[string]Status
	Sessions map[string][]Session
}

// cacheFile is the cache as it is stored.
type cacheFile struct {
	Statuses map[string]cachedStatus    `json:"statuses"`
	Sessions map[string][]cachedSession `json:"sessions"`
}

// cachedStatus is a status as the cache stores it, under the keys it was
// first written with.
type cachedStatus struct {
	Dirty     bool      `json:"Dirty"`
	Files     int       `json:"Files"`
	Untracked int       `json:"Untracked"`
	Err       string    `json:"Err"`
	CheckedAt time.Time `json:"CheckedAt"`
}

// cachedSession is a session as the cache stores it. Sessions cached before
// sessions named their runtime have none, and are left out.
type cachedSession struct {
	Runtime    string   `json:"runtime,omitempty"`
	Dir        string   `json:"dir,omitempty"`
	Name       string   `json:"name,omitempty"`
	Background bool     `json:"background,omitempty"`
	Activity   Activity `json:"activity,omitempty"`
	WaitingFor string   `json:"waitingFor,omitempty"`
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
		c.Statuses[worktree] = Status(status)
	}
	for worktree, sessions := range stored.Sessions {
		for _, session := range sessions {
			if session.Runtime != "" {
				c.Sessions[worktree] = append(c.Sessions[worktree], Session(session))
			}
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
	stored := cacheFile{Statuses: map[string]cachedStatus{}, Sessions: map[string][]cachedSession{}}
	for worktree, status := range c.Statuses {
		stored.Statuses[worktree] = cachedStatus(status)
	}
	for worktree, sessions := range c.Sessions {
		for _, session := range sessions {
			stored.Sessions[worktree] = append(stored.Sessions[worktree], cachedSession(session))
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
