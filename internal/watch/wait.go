package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Turee/katso/internal/github"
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

// Options configures Wait.
type Options struct {
	Interval time.Duration // poll interval; <= 0 means 30s
	Timeout  time.Duration // overall limit; 0 = forever
	Filter   Filter
	Warn     io.Writer // transient-error warnings; nil = discard
	// OnBaseline, if set, runs once after every source has recorded its
	// baseline, before the first wait. Its ctx carries the timeout.
	OnBaseline func(ctx context.Context)
}

// ErrTimeout is returned by Wait when Options.Timeout elapses.
var ErrTimeout = errors.New("timeout")

// DefaultInterval is the poll interval used when Options.Interval is unset.
const DefaultInterval = 30 * time.Second

// Wait records a baseline of every source, then polls them every interval
// and returns the filtered events of the first round that has any.
//
// Baseline errors are fatal. Transient errors while polling (see
// github.IsTemporary) are written to Warn and retried; when rate limited,
// the next round waits until the reset time. Other errors are returned.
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

	for _, s := range sources {
		if _, err := s.Poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil, stopErr()
			}
			return nil, fmt.Errorf("%s: %w", s.Name(), err)
		}
	}
	if opt.OnBaseline != nil {
		opt.OnBaseline(ctx)
	}

	for {
		wait := interval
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
				var he *github.HTTPError
				if errors.As(err, &he) && he.RateLimited && he.RetryAt.After(retryAt) {
					retryAt = he.RetryAt
				}
				continue
			}
			evs = append(evs, got...)
		}
		if out := opt.Filter.Apply(evs); len(out) > 0 {
			return out, nil
		}
		if !retryAt.IsZero() {
			if d := time.Until(retryAt); d > wait {
				wait = d
				fmt.Fprintf(warn, "katso: warning: rate limited, sleeping until %s\n", retryAt.Format(time.RFC3339))
			}
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, stopErr()
		}
	}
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
