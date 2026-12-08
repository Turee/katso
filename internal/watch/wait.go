package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Turee/katso/internal/github"
	"github.com/Turee/katso/internal/ratestate"
)

// Source is one watched thing: an item or the notification inbox.
type Source interface {
	Name() string
	// Poll fetches the current state and returns the events since the
	// previous successful call. The first call records the baseline and
	// returns nil events.
	Poll(ctx context.Context) ([]Event, error)
}

// Describer is implemented by sources that can say what they watch.
// Group is pr, issue, commit or notifications; id is "o/r#12", "o/r@sha",
// or for notifications the repo "o/r" or "all". An item given as o/r#12
// reports pr or issue only after its first Poll.
type Describer interface {
	Describe() (group, id string)
}

// Pacer is implemented by sources whose server asks for a minimum gap
// between polls (GitHub's X-Poll-Interval on notifications).
type Pacer interface {
	MinInterval() time.Duration
}

// Shared is rate-limit state shared with the other katso processes that
// use the same token (see ratestate.File).
type Shared interface {
	Sync(ctx context.Context, b github.Budget, retryAt time.Time) (ratestate.State, error)
	Leave(ctx context.Context) error
}

// Options configures Wait.
type Options struct {
	Interval time.Duration // poll interval; <= 0 means 30s
	Timeout  time.Duration // overall limit; 0 = forever
	Filter   Filter
	Warn     io.Writer // transient-error warnings; nil = discard
	// OnBaseline, if set, runs once after every source has recorded its
	// baseline, before the first wait. Its ctx carries the timeout.
	OnBaseline func(ctx context.Context)
	// Budget, if set, reports the rate-limit budget of the client the
	// sources share. When the requests a round costs would spend it before
	// the reset, Wait polls less often so that it lasts.
	Budget func() github.Budget
	// Shared, if set, is synced after every round: Wait then also waits out
	// a rate limit another process hit, and paces for its share of the
	// budget among all the processes watching.
	Shared Shared
}

// ErrTimeout is returned by Wait when Options.Timeout elapses.
var ErrTimeout = errors.New("timeout")

// DefaultInterval is the poll interval used when Options.Interval is unset.
const DefaultInterval = 30 * time.Second

// Wait records a baseline of every source, then polls them every interval
// and returns the filtered events of the first round that has any.
//
// A rate limit never ends the wait: Wait stops sending requests, sleeps
// until GitHub's retry time and carries on, in the baseline too. Other
// baseline errors are fatal. Other transient errors while polling (see
// github.IsTemporary) are written to Warn and retried; the rest are
// returned. Rounds are spaced at least interval apart, further when a
// source asks for it (Pacer) or the rate-limit budget is running low.
// When the timeout elapses Wait returns ErrTimeout; when ctx is cancelled it
// returns ctx's error.
func Wait(ctx context.Context, sources []Source, opt Options) ([]Event, error) {
	if len(sources) == 0 {
		return nil, errors.New("nothing to watch")
	}
	interval := opt.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	warn := opt.Warn
	if warn == nil {
		warn = io.Discard
	}
	if opt.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, opt.Timeout, ErrTimeout)
		defer cancel()
	}
	stopErr := func() error {
		if c := context.Cause(ctx); errors.Is(c, ErrTimeout) {
			return ErrTimeout
		}
		return ctx.Err()
	}
	p := &pacer{opt: opt, warn: warn, interval: interval}
	if opt.Shared != nil {
		defer func() {
			// ctx may be done by now; leaving gets its own deadline.
			lctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := opt.Shared.Leave(lctx); err != nil {
				p.sharedFailed(err)
			}
		}()
	}

	// Wait out a rate limit another process already hit before sending
	// anything.
	if _, blocked, _ := p.sync(ctx, time.Time{}); time.Until(blocked) > 0 {
		fmt.Fprintf(warn, "katso: warning: rate limited, sleeping until %s\n", blocked.Format(time.RFC3339))
		if err := sleep(ctx, time.Until(blocked)); err != nil {
			return nil, stopErr()
		}
	}
	pending := sources
	for {
		var retryAt time.Time
		var later []Source
		for i, s := range pending {
			if _, err := s.Poll(ctx); err != nil {
				if ctx.Err() != nil {
					return nil, stopErr()
				}
				if at, ok := rateLimited(err); ok {
					fmt.Fprintf(warn, "katso: warning: %s: %v (retrying)\n", s.Name(), err)
					retryAt = at
					later = pending[i:]
					break
				}
				return nil, fmt.Errorf("%s: %w", s.Name(), err)
			}
		}
		if len(later) == 0 {
			break
		}
		pending = later
		if err := sleep(ctx, p.next(ctx, retryAt, nil)); err != nil {
			return nil, stopErr()
		}
	}
	if opt.OnBaseline != nil {
		opt.OnBaseline(ctx)
	}

	p.startRound()
	for {
		var retryAt time.Time
		var evs []Event
		for _, s := range sources {
			got, err := s.Poll(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return nil, stopErr()
				}
				if !github.IsTemporary(err) {
					return nil, fmt.Errorf("%s: %w", s.Name(), err)
				}
				fmt.Fprintf(warn, "katso: warning: %s: %v (retrying)\n", s.Name(), err)
				if at, ok := rateLimited(err); ok {
					// The rest of the round would be refused too.
					retryAt = at
					break
				}
				continue
			}
			evs = append(evs, got...)
		}
		if out := opt.Filter.Apply(evs); len(out) > 0 {
			return out, nil
		}
		if err := sleep(ctx, p.next(ctx, retryAt, sources)); err != nil {
			return nil, stopErr()
		}
		p.startRound()
	}
}

// rateLimited reports whether err is a rate limit, and GitHub's retry time
// (zero when it gave none).
func rateLimited(err error) (time.Time, bool) {
	var he *github.HTTPError
	if errors.As(err, &he) && he.RateLimited {
		return he.RetryAt, true
	}
	return time.Time{}, false
}

// sync shares this process's budget and retry time (zero when none) and
// returns the budget to pace by, the time before which nobody may poll, and
// how many processes share the budget.
func (p *pacer) sync(ctx context.Context, retryAt time.Time) (github.Budget, time.Time, int) {
	var b github.Budget
	if p.opt.Budget != nil {
		b = p.opt.Budget()
	}
	blocked, watchers := retryAt, 1
	if p.opt.Shared == nil {
		return b, blocked, watchers
	}
	st, err := p.opt.Shared.Sync(ctx, b, retryAt)
	if err != nil {
		p.sharedFailed(err)
		return b, blocked, watchers
	}
	if sb := st.Budget(time.Now()); sb.Limit > 0 {
		sb.Charged = b.Charged
		b = sb
	}
	if st.BlockedUntil.After(blocked) {
		blocked = st.BlockedUntil
	}
	return b, blocked, max(1, len(st.Watchers))
}

// pacer decides how long Wait sleeps between rounds.
type pacer struct {
	opt      Options
	warn     io.Writer
	interval time.Duration

	charged    int64 // Budget().Charged when the round started
	pacing     bool  // a low budget stretched the last gap
	sharedWarn bool  // a shared-state error was reported
}

func (p *pacer) startRound() {
	if p.opt.Budget != nil {
		p.charged = p.opt.Budget().Charged
	}
}

func (p *pacer) sharedFailed(err error) {
	if !p.sharedWarn {
		p.sharedWarn = true
		fmt.Fprintf(p.warn, "katso: warning: shared rate-limit state: %v (pacing alone)\n", err)
	}
}

// next returns the gap before the next round, given the retry time of a
// rate limit hit in this one (zero when none) and the sources polled.
func (p *pacer) next(ctx context.Context, retryAt time.Time, sources []Source) time.Duration {
	wait := p.interval
	for _, s := range sources {
		if pc, ok := s.(Pacer); ok {
			wait = max(wait, pc.MinInterval())
		}
	}

	b, blocked, watchers := p.sync(ctx, retryAt)
	if sources != nil && p.opt.Budget != nil {
		d := paceWait(b, (b.Charged-p.charged)*int64(watchers), time.Now())
		if d > wait {
			wait = d
			if !p.pacing {
				share := ""
				if watchers > 1 {
					share = fmt.Sprintf(", shared by %d katso processes", watchers)
				}
				fmt.Fprintf(p.warn, "katso: warning: rate limit budget low (%d of %d left until %s%s), polling every %s\n",
					b.Remaining, b.Limit, b.Reset.Format(time.RFC3339), share, d.Round(time.Second))
			}
		}
		p.pacing = d > p.interval
	}

	if !blocked.IsZero() {
		if d := time.Until(blocked); d > wait {
			wait = d
			fmt.Fprintf(p.warn, "katso: warning: rate limited, sleeping until %s\n", blocked.Format(time.RFC3339))
		}
	}
	return wait
}

// budgetReserve is the share of the limit (1/budgetReserve) that pacing
// leaves for other users of the same token.
const budgetReserve = 20

// paceWait returns the gap between rounds that makes b last until its reset
// when each round costs perRound requests: 0 when there is no need to slow
// down, the time until just after the reset when the budget left (less a
// reserve) does not cover another round.
func paceWait(b github.Budget, perRound int64, now time.Time) time.Duration {
	if perRound <= 0 || b.Limit <= 0 || b.Reset.IsZero() {
		return 0
	}
	left := b.Reset.Sub(now)
	if left <= 0 {
		return 0
	}
	usable := int64(b.Remaining) - int64(b.Limit)/budgetReserve
	if usable < perRound {
		return left + time.Second // the reset time has whole-second precision
	}
	return time.Duration(int64(left) / usable * perRound)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
