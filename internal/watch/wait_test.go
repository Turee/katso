package watch

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Turee/katso/internal/github"
	"github.com/Turee/katso/internal/ratestate"
)

// fakeSource returns scripted results, one per Poll call. After the script
// runs out it returns no events.
type fakeSource struct {
	name  string
	mu    sync.Mutex
	steps []fakeStep
	calls int
}

type fakeStep struct {
	evs []Event
	err error
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Poll(ctx context.Context) ([]Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls
	f.calls++
	if i < len(f.steps) {
		return f.steps[i].evs, f.steps[i].err
	}
	return nil, nil
}

func (f *fakeSource) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

const tick = 5 * time.Millisecond

func TestWaitReturnsFirstRoundWithEvents(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{}, // baseline
		{},
		{evs: []Event{{Type: TypeComment, Summary: "a1"}}},
	}}
	b := &fakeSource{name: "b", steps: []fakeStep{
		{},
		{},
		{evs: []Event{{Type: TypeReview, Summary: "b1"}}},
	}}
	evs, err := Wait(context.Background(), []Source{a, b}, Options{Interval: tick})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Summary != "a1" || evs[1].Summary != "b1" {
		t.Fatalf("events = %+v", evs)
	}
	if a.Calls() != 3 || b.Calls() != 3 {
		t.Fatalf("calls = %d, %d", a.Calls(), b.Calls())
	}
}

func TestWaitIgnoresBaselineEvents(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{evs: []Event{{Type: TypeComment, Summary: "baseline"}}},
		{evs: []Event{{Type: TypeComment, Summary: "real"}}},
	}}
	evs, err := Wait(context.Background(), []Source{a}, Options{Interval: tick})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Summary != "real" {
		t.Fatalf("events = %+v", evs)
	}
}

func TestWaitAppliesFilter(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{evs: []Event{{Type: TypeComment, Actor: "me", Summary: "mine"}}},
		{evs: []Event{{Type: TypeComment, Actor: "bob", Summary: "bob's"}, {Type: TypeComment, Actor: "ME"}}},
	}}
	evs, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Filter: Filter{User: "me", ExcludeSelf: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Summary != "bob's" {
		t.Fatalf("events = %+v", evs)
	}
}

func TestWaitBaselineErrorIsFatal(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{{err: &github.HTTPError{Status: 502}}}}
	_, err := Wait(context.Background(), []Source{a}, Options{Interval: tick})
	if err == nil || !strings.Contains(err.Error(), "a:") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitTransientErrorWarnsAndRetries(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{err: &github.HTTPError{Status: 503, URL: "u"}},
		{evs: []Event{{Type: TypeCommit, Summary: "x"}}},
	}}
	var warn bytes.Buffer
	evs, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Warn: &warn})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if !strings.Contains(warn.String(), "warning: a:") {
		t.Fatalf("warn = %q", warn.String())
	}
}

func TestWaitFatalErrorDuringPoll(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{{}, {err: &github.HTTPError{Status: 404}}}}
	_, err := Wait(context.Background(), []Source{a}, Options{Interval: tick})
	var he *github.HTTPError
	if !errors.As(err, &he) || he.Status != 404 {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitRateLimitSleepsUntilRetryAt(t *testing.T) {
	retry := time.Now().Add(80 * time.Millisecond)
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{err: &github.HTTPError{Status: 403, RateLimited: true, RetryAt: retry}},
		{evs: []Event{{Type: TypeLabel, Summary: "x"}}},
	}}
	var warn bytes.Buffer
	evs, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Warn: &warn})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if time.Now().Before(retry) {
		t.Fatalf("returned before RetryAt")
	}
	if !strings.Contains(warn.String(), "rate limited") {
		t.Fatalf("warn = %q", warn.String())
	}
}

func TestWaitRateLimitBoundedByTimeout(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{err: &github.HTTPError{Status: 429, RateLimited: true, RetryAt: time.Now().Add(time.Hour)}},
	}}
	start := time.Now()
	_, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Timeout: 50 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

func TestWaitTimeout(t *testing.T) {
	a := &fakeSource{name: "a"}
	_, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Timeout: 30 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if a.Calls() < 2 {
		t.Fatalf("calls = %d", a.Calls())
	}
}

// ctxSource fails with the context's error once it is done, like an HTTP
// call cut short.
type ctxSource struct{ polls int }

func (c *ctxSource) Name() string { return "ctx" }
func (c *ctxSource) Poll(ctx context.Context) ([]Event, error) {
	c.polls++
	if c.polls == 1 {
		return nil, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestWaitTimeoutDuringPoll(t *testing.T) {
	_, err := Wait(context.Background(), []Source{&ctxSource{}}, Options{Interval: tick, Timeout: 30 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	_, err := Wait(ctx, []Source{&ctxSource{}}, Options{Interval: tick, Timeout: time.Hour})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitNoSources(t *testing.T) {
	if _, err := Wait(context.Background(), nil, Options{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestWaitCallsOnBaselineOnceAfterBaseline(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{evs: []Event{{Type: TypeComment, Summary: "a1"}}},
	}}
	var calls, pollsAtCall int
	_, err := Wait(context.Background(), []Source{a}, Options{
		Interval: tick,
		OnBaseline: func(context.Context) {
			calls++
			pollsAtCall = a.Calls()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || pollsAtCall != 1 {
		t.Errorf("OnBaseline calls = %d after %d polls; want 1 after 1", calls, pollsAtCall)
	}
}

func TestWaitSkipsOnBaselineWhenBaselineFails(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{{err: errors.New("boom")}}}
	called := false
	if _, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, OnBaseline: func(context.Context) { called = true }}); err == nil {
		t.Fatal("want baseline error")
	}
	if called {
		t.Error("OnBaseline ran after a failed baseline")
	}
}

func TestPaceWait(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	b := func(remaining int) github.Budget {
		return github.Budget{Limit: 5000, Remaining: remaining, Reset: reset}
	}
	cases := []struct {
		name     string
		b        github.Budget
		perRound int64
		want     time.Duration
	}{
		{"unknown budget", github.Budget{}, 5, 0},
		{"free round", b(300), 0, 0},
		{"reset passed", github.Budget{Limit: 5000, Remaining: 1, Reset: now.Add(-time.Second)}, 5, 0},
		// 3600 usable (3850 - 250 reserve) over an hour, 10 per round.
		{"spread", b(3850), 10, 10 * time.Second},
		{"exhausted", b(255), 10, time.Hour + time.Second},
	}
	for _, tc := range cases {
		if got := paceWait(tc.b, tc.perRound, now); got != tc.want {
			t.Errorf("%s: paceWait = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWaitPacesOnLowBudget(t *testing.T) {
	a := &fakeSource{name: "a", steps: []fakeStep{{}, {}, {evs: []Event{{Type: TypeLabel}}}}}
	var charged int64
	budget := func() github.Budget {
		charged++ // every call follows a round of one charged request
		return github.Budget{Limit: 100, Remaining: 6, Reset: time.Now().Add(80 * time.Millisecond), Charged: charged}
	}
	var warn bytes.Buffer
	start := time.Now()
	if _, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Warn: &warn, Budget: budget}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 80*time.Millisecond {
		t.Fatalf("returned after %v, want a wait until the reset", d)
	}
	if strings.Count(warn.String(), "budget low") != 1 {
		t.Fatalf("warn = %q", warn.String())
	}
}

type pacedSource struct {
	fakeSource
	min time.Duration
}

func (p *pacedSource) MinInterval() time.Duration { return p.min }

func TestWaitHonoursPacer(t *testing.T) {
	a := &pacedSource{min: 60 * time.Millisecond, fakeSource: fakeSource{name: "a", steps: []fakeStep{{}, {}, {evs: []Event{{Type: TypeLabel}}}}}}
	start := time.Now()
	if _, err := Wait(context.Background(), []Source{a}, Options{Interval: tick}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 60*time.Millisecond {
		t.Fatalf("returned after %v, want at least one 60ms gap", d)
	}
}

func TestWaitRetriesRateLimitedBaseline(t *testing.T) {
	retry := time.Now().Add(60 * time.Millisecond)
	a := &fakeSource{name: "a", steps: []fakeStep{
		{err: &github.HTTPError{Status: 429, RateLimited: true, RetryAt: retry}},
		{}, // baseline
		{evs: []Event{{Type: TypeLabel, Summary: "x"}}},
	}}
	b := &fakeSource{name: "b"}
	var warn bytes.Buffer
	evs, err := Wait(context.Background(), []Source{a, b}, Options{Interval: tick, Warn: &warn})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || time.Now().Before(retry) {
		t.Fatalf("events = %+v", evs)
	}
	// b was not polled into the rate limit: baseline once, then one round.
	if b.Calls() != 2 {
		t.Fatalf("b calls = %d", b.Calls())
	}
	if !strings.Contains(warn.String(), "rate limited, sleeping until") {
		t.Fatalf("warn = %q", warn.String())
	}
}

type fakeShared struct {
	mu     sync.Mutex
	st     ratestate.State
	synced []time.Time // retryAt of each Sync
	left   bool
}

func (f *fakeShared) Sync(_ context.Context, _ github.Budget, retryAt time.Time) (ratestate.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.synced = append(f.synced, retryAt)
	return f.st, nil
}

func (f *fakeShared) Leave(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.left = true
	return nil
}

func TestWaitHonoursSharedBlock(t *testing.T) {
	blocked := time.Now().Add(70 * time.Millisecond)
	sh := &fakeShared{st: ratestate.State{BlockedUntil: blocked}}
	a := &fakeSource{name: "a"}
	start := time.Now()
	_, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Timeout: 50 * time.Millisecond, Shared: sh})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if a.Calls() != 0 {
		t.Fatalf("polled %d times while another process was rate limited", a.Calls())
	}
	if time.Since(start) > time.Second || !sh.left {
		t.Fatalf("left = %v", sh.left)
	}
}

func TestWaitSharesRateLimitAndBudget(t *testing.T) {
	retry := time.Now().Add(20 * time.Millisecond)
	a := &fakeSource{name: "a", steps: []fakeStep{
		{},
		{err: &github.HTTPError{Status: 403, RateLimited: true, RetryAt: retry}},
		{evs: []Event{{Type: TypeLabel}}},
	}}
	// Three processes share a budget that, split three ways, forces a gap
	// of about 3 × 1 × 50ms / 1 ≈ 150ms (usable = 6 - 5 = 1).
	sh := &fakeShared{st: ratestate.State{
		Limit: 100, Remaining: 6, Reset: time.Now().Add(50 * time.Millisecond),
		Watchers: map[string]time.Time{"1": {}, "2": {}, "3": {}},
	}}
	var charged int64
	var warn bytes.Buffer
	if _, err := Wait(context.Background(), []Source{a}, Options{Interval: tick, Warn: &warn, Shared: sh,
		Budget: func() github.Budget { charged++; return github.Budget{Charged: charged} }}); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sh.synced, func(t time.Time) bool { return t.Equal(retry) }) {
		t.Fatalf("retry time not shared: %v", sh.synced)
	}
	if !strings.Contains(warn.String(), "shared by 3 katso processes") {
		t.Fatalf("warn = %q", warn.String())
	}
}
