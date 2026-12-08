package ratestate

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Turee/katso/internal/github"
)

func TestSyncMergesAcrossProcesses(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.json")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	me := At(path, os.Getpid())
	other := At(path, os.Getppid()) // a live pid that is not ours

	if _, err := other.Sync(ctx, github.Budget{Limit: 5000, Remaining: 1200, Reset: reset}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A higher remaining for the same window is stale: the lower one wins.
	st, err := me.Sync(ctx, github.Budget{Limit: 5000, Remaining: 3000, Reset: reset}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Remaining != 1200 || !st.Reset.Equal(reset) || len(st.Watchers) != 2 {
		t.Fatalf("state = %+v", st)
	}
	// A later window replaces the old one.
	st, _ = me.Sync(ctx, github.Budget{Limit: 5000, Remaining: 4900, Reset: reset.Add(time.Hour)}, time.Time{})
	if st.Remaining != 4900 {
		t.Fatalf("state = %+v", st)
	}

	// A rate limit one process hit blocks the others.
	blocked := time.Now().Add(time.Minute).Truncate(time.Second)
	if _, err := other.Sync(ctx, github.Budget{}, blocked); err != nil {
		t.Fatal(err)
	}
	st, _ = me.Sync(ctx, github.Budget{}, time.Time{})
	if !st.BlockedUntil.Equal(blocked) {
		t.Fatalf("BlockedUntil = %v, want %v", st.BlockedUntil, blocked)
	}

	if err := other.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ = me.Sync(ctx, github.Budget{}, time.Time{})
	if len(st.Watchers) != 1 {
		t.Fatalf("watchers = %v", st.Watchers)
	}
}

func TestSyncDropsDeadAndStaleWatchers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Now()
	dead := At(path, 1<<30) // no such pid
	if _, err := dead.Sync(context.Background(), github.Budget{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	stale := At(path, os.Getppid())
	stale.now = func() time.Time { return now.Add(-3 * time.Hour) }
	if _, err := stale.Sync(context.Background(), github.Budget{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	st, err := At(path, os.Getpid()).Sync(context.Background(), github.Budget{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Watchers[strconv.Itoa(os.Getpid())]; !ok || len(st.Watchers) != 1 {
		t.Fatalf("watchers = %v", st.Watchers)
	}
}

func TestSyncReplacesCorruptFileAndExpiresBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	st, err := At(path, os.Getpid()).Sync(context.Background(), github.Budget{Limit: 60, Remaining: 1, Reset: past}, past)
	if err != nil {
		t.Fatal(err)
	}
	if b := st.Budget(time.Now()); b.Limit != 0 {
		t.Fatalf("expired budget still reported: %+v", b)
	}
	if !st.BlockedUntil.IsZero() {
		t.Fatalf("past BlockedUntil kept: %v", st.BlockedUntil)
	}
}

func TestOpenPathPerAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	f, err := Open("GitHub.com", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".katso", "ratelimit", "github.com", "alice.json"); f.path != want {
		t.Fatalf("path = %q, want %q", f.path, want)
	}
	for _, login := range []string{"", "..", "a/b"} {
		if _, err := Open("github.com", login); err == nil {
			t.Errorf("Open(%q) accepted", login)
		}
	}
}
