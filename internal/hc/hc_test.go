package hc

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Turee/katso/internal/proc"
)

// fakeHC keeps one terminal's labels and records label calls.
type fakeHC struct {
	mu       sync.Mutex
	labels   map[string]string
	calls    int
	failGet  bool
	getDelay time.Duration // widens the read-modify-write window
}

func noLock(context.Context) (func(), error) { return func() {}, nil }

func (f *fakeHC) run(_ context.Context, args ...string) ([]byte, error) {
	if args[0] == "get" && f.getDelay > 0 {
		time.Sleep(f.getDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch args[0] {
	case "get":
		if f.failGet {
			return nil, errors.New("hc get: down")
		}
		return json.Marshal(map[string]any{"address": args[1], "labels": f.labels})
	case "label":
		f.calls++
		for _, kv := range args[2:] {
			k, v, _ := strings.Cut(kv, "=")
			if v == "" {
				delete(f.labels, k)
			} else {
				f.labels[k] = v
			}
		}
		return []byte("{}"), nil
	}
	return nil, errors.New("unexpected hc " + args[0])
}

func watcher(pid int) Watcher {
	return Watcher{PID: pid, Since: "2026-12-07T10:00:00Z", User: "alice"}
}

func label(pids ...int) string {
	var v Value
	for _, p := range pids {
		v.Watchers = append(v.Watchers, watcher(p))
	}
	return encode(v)
}

// pids returns the watcher pids in a label, or nil when it is absent.
func pids(t *testing.T, f *fakeHC, key string) []int {
	t.Helper()
	raw, ok := f.labels[key]
	if !ok {
		return nil
	}
	v, ok := parse(raw)
	if !ok {
		t.Fatalf("label %s = %q: not a katso value", key, raw)
	}
	var out []int
	for _, w := range v.Watchers {
		out = append(out, w.PID)
	}
	return out
}

func TestDetect(t *testing.T) {
	env := map[string]string{"HC_TERMINAL_ID": "t7", "HC_TERMINAL_SOCKET": "/s.sock"}
	getenv := func(k string) string { return env[k] }
	ok := func(string) error { return nil }
	missing := func(string) error { return errors.New("missing") }
	found := func(string) (string, error) { return "/bin/hc", nil }
	notFound := func(string) (string, error) { return "", errors.New("not found") }

	if got, yes := detect(getenv, ok, found); !yes || got != "t7" {
		t.Fatalf("detect = %q, %v; want t7, true", got, yes)
	}
	if _, yes := detect(getenv, missing, found); yes {
		t.Error("detected with a missing socket")
	}
	if _, yes := detect(getenv, ok, notFound); yes {
		t.Error("detected without hc on PATH")
	}
	if _, yes := detect(func(string) string { return "" }, ok, found); yes {
		t.Error("detected without HC_TERMINAL_ID")
	}
}

func TestWatchKey(t *testing.T) {
	cases := map[Watch]string{
		{"pr", "acme/api#12"}:          "katso.pr.acme/api#12",
		{"issue", "acme/web#40"}:       "katso.issue.acme/web#40",
		{"commit", "acme/api@3f2c1ab"}: "katso.commit.acme/api@3f2c1ab",
		{"notifications", "all"}:       "katso.notifications.all",
		{"notifications", "acme/api"}:  "katso.notifications.acme/api",
	}
	for w, want := range cases {
		if got := w.Key(); got != want {
			t.Errorf("%v.Key() = %q, want %q", w, got, want)
		}
	}
}

func TestLastWatcherRemovesLabel(t *testing.T) {
	f := &fakeHC{labels: map[string]string{}}
	alive := func(int) bool { return true }
	a := &Labeler{Terminal: "t7", Run: f.run, Alive: alive, Lock: noLock}
	b := &Labeler{Terminal: "t7", Run: f.run, Alive: alive, Lock: noLock}
	key := "katso.pr.acme/api#12"
	ctx := context.Background()

	if err := a.Add(ctx, []Watch{{"pr", "acme/api#12"}}, watcher(100)); err != nil {
		t.Fatal(err)
	}
	if err := b.Add(ctx, []Watch{{"pr", "acme/api#12"}, {"notifications", "all"}}, watcher(200)); err != nil {
		t.Fatal(err)
	}
	if got := pids(t, f, key); !reflect.DeepEqual(got, []int{100, 200}) {
		t.Fatalf("watchers = %v, want [100 200]", got)
	}

	if err := a.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pids(t, f, key); !reflect.DeepEqual(got, []int{200}) {
		t.Fatalf("after first exit watchers = %v, want [200]", got)
	}

	if err := b.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.labels) != 0 {
		t.Fatalf("after last exit labels = %v, want none", f.labels)
	}

	n := f.calls
	if err := b.Remove(ctx); err != nil || f.calls != n {
		t.Error("second Remove should do nothing")
	}
}

func TestAddDropsDeadWatchers(t *testing.T) {
	f := &fakeHC{labels: map[string]string{
		"where":                   "api / 1",
		"katso.pr.acme/api#12":    label(111, 222), // 111 dead
		"katso.pr.acme/api#1":     label(111),      // only dead: removed
		"katso.pr.acme/api#2":     label(222),      // alive: unchanged
		"katso.issue.acme/web#3":  "not json",      // unknown format: left alone
		"katso.commit.acme/api@1": label(333, 111), // 111 dead
	}}
	l := &Labeler{Terminal: "t7", Run: f.run, Alive: func(pid int) bool { return pid != 111 }, Lock: noLock}
	if err := l.Add(context.Background(), []Watch{{"pr", "acme/api#12"}}, watcher(999)); err != nil {
		t.Fatal(err)
	}
	if got := pids(t, f, "katso.pr.acme/api#12"); !reflect.DeepEqual(got, []int{222, 999}) {
		t.Errorf("joined label watchers = %v, want [222 999]", got)
	}
	if _, ok := f.labels["katso.pr.acme/api#1"]; ok {
		t.Error("label with only dead watchers was kept")
	}
	if got := pids(t, f, "katso.pr.acme/api#2"); !reflect.DeepEqual(got, []int{222}) {
		t.Errorf("live label watchers = %v, want [222]", got)
	}
	if got := pids(t, f, "katso.commit.acme/api@1"); !reflect.DeepEqual(got, []int{333}) {
		t.Errorf("commit label watchers = %v, want [333]", got)
	}
	if f.labels["katso.issue.acme/web#3"] != "not json" || f.labels["where"] != "api / 1" {
		t.Error("Add changed a label that is not a katso value")
	}
	if f.calls != 1 {
		t.Errorf("Add made %d label calls, want 1", f.calls)
	}
}

func TestRemoveDropsDeadWatchers(t *testing.T) {
	f := &fakeHC{labels: map[string]string{}}
	dead := map[int]bool{}
	alive := func(pid int) bool { return !dead[pid] }
	a := &Labeler{Terminal: "t7", Run: f.run, Alive: alive, Lock: noLock}
	b := &Labeler{Terminal: "t7", Run: f.run, Alive: alive, Lock: noLock}
	ctx := context.Background()
	_ = a.Add(ctx, []Watch{{"pr", "acme/api#12"}}, watcher(100))
	_ = b.Add(ctx, []Watch{{"pr", "acme/api#12"}}, watcher(200))

	dead[100] = true // killed without cleanup
	if err := b.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.labels) != 0 {
		t.Errorf("labels = %v, want none once no live watcher is left", f.labels)
	}
}

func TestRemoveWhenGetFailsKeepsLabels(t *testing.T) {
	f := &fakeHC{labels: map[string]string{}}
	l := &Labeler{Terminal: "t7", Run: f.run, Alive: func(int) bool { return true }, Lock: noLock}
	if err := l.Add(context.Background(), []Watch{{"pr", "acme/api#12"}}, watcher(999)); err != nil {
		t.Fatal(err)
	}
	f.failGet = true
	if err := l.Remove(context.Background()); err == nil {
		t.Fatal("Remove succeeded without reading the labels")
	}
	if _, ok := f.labels["katso.pr.acme/api#12"]; !ok {
		t.Error("Remove deleted a label it could not read")
	}
}

func TestAddWhenGetFailsSetsNothing(t *testing.T) {
	f := &fakeHC{labels: map[string]string{"katso.pr.acme/api#12": label(100)}, failGet: true}
	l := &Labeler{Terminal: "t7", Run: f.run, Alive: func(int) bool { return true }, Lock: noLock}
	if err := l.Add(context.Background(), []Watch{{"pr", "acme/api#12"}}, watcher(999)); err == nil {
		t.Fatal("Add succeeded without reading the labels")
	}
	if f.calls != 0 {
		t.Errorf("Add made %d label calls, want 0", f.calls)
	}
	if err := l.Remove(context.Background()); err != nil || f.calls != 0 {
		t.Error("Remove after a failed Add should do nothing")
	}
}

// TestConcurrentWatchersKeepAllEntries starts and stops watchers at the
// same time; the file lock must keep every read-modify-write whole.
func TestConcurrentWatchersKeepAllEntries(t *testing.T) {
	f := &fakeHC{labels: map[string]string{}, getDelay: 5 * time.Millisecond}
	path := filepath.Join(t.TempDir(), "t7.lock")
	lock := func(ctx context.Context) (func(), error) { return proc.LockFile(ctx, path) }
	const n = 8
	ls := make([]*Labeler, n)
	var wg sync.WaitGroup
	for i := range ls {
		ls[i] = &Labeler{Terminal: "t7", Run: f.run, Alive: func(int) bool { return true }, Lock: lock}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := ls[i].Add(context.Background(), []Watch{{"pr", "acme/api#12"}}, watcher(100+i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := pids(t, f, "katso.pr.acme/api#12"); len(got) != n {
		t.Fatalf("watchers = %v, want %d", got, n)
	}
	for i := range ls[:n-1] {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := ls[i].Remove(context.Background()); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got := pids(t, f, "katso.pr.acme/api#12"); !reflect.DeepEqual(got, []int{100 + n - 1}) {
		t.Fatalf("after %d exits watchers = %v, want [%d]", n-1, got, 100+n-1)
	}
}

func TestHungHCReturnsAtDeadline(t *testing.T) {
	hung := func(ctx context.Context, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	l := &Labeler{Terminal: "t7", Run: hung, Lock: noLock}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := l.Add(ctx, []Watch{{"pr", "acme/api#12"}}, watcher(999)); err == nil {
		t.Fatal("want an error from a hung hc")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Add took %v with a 50ms deadline", d)
	}
}

func TestLockPath(t *testing.T) {
	if got := filepath.Base(lockPath("vps/t1b")); got != "katso-hc-vps_t1b.lock" {
		t.Errorf("lockPath = %q", got)
	}
}
