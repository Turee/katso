// Package ratestate shares GitHub rate-limit state between a user's katso
// processes that use the same host and account, through a small JSON file guarded by a
// lock file. Every process records the budget it last saw, the time any of
// them was told to retry after, and that it is watching, so that all of
// them back off together and split the budget between them.
package ratestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Turee/katso/internal/github"
	"github.com/Turee/katso/internal/proc"
)

// State is the shared view.
type State struct {
	Limit     int       `json:"limit,omitempty"`
	Remaining int       `json:"remaining,omitempty"`
	Reset     time.Time `json:"reset,omitzero"`
	// BlockedUntil is the latest retry time GitHub gave any process; no
	// process polls before it.
	BlockedUntil time.Time `json:"blocked_until,omitzero"`
	// Watchers maps the pid of each katso process waiting with this token
	// to when it last synced.
	Watchers map[string]time.Time `json:"watchers,omitempty"`
}

// Budget returns the shared budget, or a zero Budget once its reset has
// passed (GitHub has refilled it by then).
func (s State) Budget(now time.Time) github.Budget {
	if s.Limit <= 0 || !s.Reset.After(now) {
		return github.Budget{}
	}
	return github.Budget{Limit: s.Limit, Remaining: s.Remaining, Reset: s.Reset}
}

// staleAfter drops a watcher that has not synced for this long even if its
// pid looks alive (pids are reused; on some platforms liveness is unknown).
// A paced or blocked process sleeps at most until a reset, an hour away.
const staleAfter = 2 * time.Hour

// File is one process's handle on the shared state.
type File struct {
	path string
	pid  string
	now  func() time.Time
}

// Open returns the state file for login on host:
// ~/.katso/ratelimit/<host>/<login>.json. GitHub's primary rate limit is
// per account, shared by all of its tokens, so the file is keyed by login.
func Open(host, login string) (*File, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	host, login = strings.ToLower(host), strings.ToLower(login)
	if !safeName(host) || !safeName(login) {
		return nil, fmt.Errorf("unusable host or login %q/%q for a file name", host, login)
	}
	return At(filepath.Join(home, ".katso", "ratelimit", host, login+".json"), os.Getpid()), nil
}

// safeName reports whether s can be a single path element.
func safeName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`+"\x00")
}

// At returns a handle on the state file at path for process pid.
func At(path string, pid int) *File {
	return &File{path: path, pid: strconv.Itoa(pid), now: time.Now}
}

// Sync merges this process's latest budget and retry time (zero when none)
// into the shared state, marks this process as watching, and returns the
// merged state.
func (f *File) Sync(ctx context.Context, b github.Budget, retryAt time.Time) (State, error) {
	return f.update(ctx, func(s *State) {
		now := f.now()
		merge(s, b, retryAt)
		if s.Watchers == nil {
			s.Watchers = map[string]time.Time{}
		}
		s.Watchers[f.pid] = now
		for pid, seen := range s.Watchers {
			n, err := strconv.Atoi(pid)
			if pid != f.pid && (err != nil || !proc.Alive(n) || now.Sub(seen) > staleAfter) {
				delete(s.Watchers, pid)
			}
		}
		if !s.BlockedUntil.After(now) {
			s.BlockedUntil = time.Time{}
		}
	})
}

// Leave removes this process from the watchers.
func (f *File) Leave(ctx context.Context) error {
	_, err := f.update(ctx, func(s *State) { delete(s.Watchers, f.pid) })
	return err
}

// merge folds an observation into s. Within one reset window the budget
// only goes down, so the later reset wins and, for the same reset, the
// lower remaining count.
func merge(s *State, b github.Budget, retryAt time.Time) {
	if b.Limit > 0 && !b.Reset.IsZero() {
		switch {
		case b.Reset.After(s.Reset), b.Reset.Equal(s.Reset) && b.Remaining < s.Remaining, s.Limit <= 0:
			s.Limit, s.Remaining, s.Reset = b.Limit, b.Remaining, b.Reset
		}
	}
	if retryAt.After(s.BlockedUntil) {
		s.BlockedUntil = retryAt
	}
}

func (f *File) update(ctx context.Context, fn func(*State)) (State, error) {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return State{}, err
	}
	unlock, err := proc.LockFile(ctx, f.path+".lock")
	if err != nil {
		return State{}, err
	}
	defer unlock()

	var s State
	raw, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return State{}, err
	default:
		// A corrupt file is replaced: the state is only a hint.
		if json.Unmarshal(raw, &s) != nil {
			s = State{}
		}
	}
	fn(&s)
	out, err := json.Marshal(s)
	if err != nil {
		return State{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".ratelimit-*")
	if err != nil {
		return State{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return State{}, err
	}
	if err := tmp.Close(); err != nil {
		return State{}, err
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return State{}, err
	}
	return s, nil
}
