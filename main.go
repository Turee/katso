// Command katso blocks until something happens on GitHub pull requests,
// issues, commits or notifications, then prints the events as JSON lines.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Turee/katso/internal/github"
	"github.com/Turee/katso/internal/hc"
	"github.com/Turee/katso/internal/ratestate"
	"github.com/Turee/katso/internal/watch"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	exitOK        = 0
	exitError     = 1
	exitTimeout   = 2
	exitInterrupt = 130
)

const usageText = `katso - block until something happens on GitHub items

Usage:
  katso wait <item>... --user <login> [flags]
  katso version
  katso help

katso wait records a baseline of every watched item, then polls. As soon as one
poll round finds at least one event that passes the filters, it prints all of
that round's events as JSON lines on stdout and exits 0. Flags may appear
before or after the items.

Items:
  https://github.com/o/r/pull/12   (any suffix such as /files)
  https://github.com/o/r/issues/12
  https://github.com/o/r/commit/<sha>
  o/r#12, o/r@<sha>
  #12, 12, @<sha>                  (need --repo or a git origin remote)

Flags:
  --user <login>        gh account whose token is used; also the login for
                        --exclude-self and --mentions-only (required)
  --host <host>         GitHub host (default github.com)
  --repo <owner/repo>   repo for short refs (default: origin remote of the
                        current git repo); when given, also scopes
                        --notifications to that repo
  --notifications       also watch your notification inbox (participating)
  --all-notifications   with --notifications: include non-participating threads
  --events <list>       comma list of: comment,review,review_comment,commit,
                        state,label,assign,review_request,check,checks_done,
                        notification (check covers check and checks_done;
                        checks_done alone waits for all checks; default all)
  --exclude-self        drop events whose actor is --user
  --mentions-only       keep only events that mention @<user>, request a review
                        from or assign <user>, or notifications with reason
                        mention, team_mention, review_requested or assign
  --interval <dur>      poll interval (default 30s)
  --timeout <dur>       give up after this long (default 0 = forever)
  --max-body <n>        truncate event bodies to n characters (default 1000,
                        0 = no limit)
  --no-labels           do not label the Herdr Core terminal (see below)

At least one item or --notifications is required.

Herdr Core: when run inside an hc terminal (HC_TERMINAL_ID set, its socket
present, hc on PATH), katso labels that terminal with one key per watch,
grouped by type: katso.pr.o/r#12, katso.issue.o/r#40, katso.commit.o/r@sha,
katso.notifications.all (or .o/r). The value is JSON listing the katso
processes watching it: {"watchers":[{"pid":..,"since":..,"user":..}]}. On
exit katso takes itself out; the label goes when its last watcher exits.

Exit codes:
  0    events printed on stdout (one JSON object per line)
  1    error or usage error (message on stderr)
  2    --timeout reached; nothing printed
  130  interrupted (SIGINT, SIGTERM or SIGHUP)
`

// usageError is an invalid command line; usage is printed with it.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if ctx.Err() != nil && code != exitOK {
		code = exitInterrupt
	}
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return exitError
	}
	switch args[0] {
	case "version", "--version", "-version":
		fmt.Fprintln(stdout, "katso", version)
		return exitOK
	case "help", "--help", "-help", "-h":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "wait":
		return runWait(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "katso: unknown command %q\n\n%s", args[0], usageText)
		return exitError
	}
}

type waitConfig struct {
	user, host, repo, events string
	notifications, allNotif  bool
	excludeSelf, mentions    bool
	noLabels                 bool
	interval, timeout        time.Duration
	maxBody                  int
	items                    []string
}

// parseWaitArgs parses flags interleaved with positional items.
func parseWaitArgs(args []string) (*waitConfig, error) {
	cfg := &waitConfig{}
	fs := flag.NewFlagSet("katso wait", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.user, "user", "", "")
	fs.StringVar(&cfg.host, "host", "github.com", "")
	fs.StringVar(&cfg.repo, "repo", "", "")
	fs.StringVar(&cfg.events, "events", "", "")
	fs.BoolVar(&cfg.notifications, "notifications", false, "")
	fs.BoolVar(&cfg.allNotif, "all-notifications", false, "")
	fs.BoolVar(&cfg.excludeSelf, "exclude-self", false, "")
	fs.BoolVar(&cfg.mentions, "mentions-only", false, "")
	fs.DurationVar(&cfg.interval, "interval", watch.DefaultInterval, "")
	fs.DurationVar(&cfg.timeout, "timeout", 0, "")
	fs.IntVar(&cfg.maxBody, "max-body", 1000, "")
	fs.BoolVar(&cfg.noLabels, "no-labels", false, "")

	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usagef("%v", err)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		// After "--" everything is an item.
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" {
			cfg.items = append(cfg.items, rest...)
			break
		}
		cfg.items = append(cfg.items, rest[0])
		args = rest[1:]
	}

	switch {
	case cfg.user == "":
		return nil, usagef("--user is required")
	case len(cfg.items) == 0 && !cfg.notifications:
		return nil, usagef("give at least one item or --notifications")
	case cfg.allNotif && !cfg.notifications:
		return nil, usagef("--all-notifications needs --notifications")
	case cfg.interval <= 0:
		return nil, usagef("--interval must be positive")
	case cfg.timeout < 0:
		return nil, usagef("--timeout must not be negative")
	case cfg.maxBody < 0:
		return nil, usagef("--max-body must not be negative")
	case strings.TrimSpace(cfg.host) == "":
		return nil, usagef("--host must not be empty")
	}
	return cfg, nil
}

func runWait(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := parseWaitArgs(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usageText)
			return exitOK
		}
		return fail(stderr, err)
	}
	evFilter, err := watch.ParseEventList(cfg.events)
	if err != nil {
		return fail(stderr, usagef("--events: %v", err))
	}
	if cfg.repo != "" {
		if _, err := watch.ParseRef(cfg.repo+"#1", ""); err != nil {
			return fail(stderr, usagef("--repo %q: want owner/repo", cfg.repo))
		}
	}

	refs, err := resolveRefs(ctx, cfg)
	if err != nil {
		return fail(stderr, err)
	}

	token, err := github.TokenFor(ctx, cfg.host, cfg.user)
	if err != nil {
		return fail(stderr, err)
	}
	client := github.New(github.APIBase(cfg.host), token)
	client.UserAgent = "katso/" + version

	var sources []watch.Source
	for _, r := range refs {
		sources = append(sources, watch.NewItemSource(client, r))
	}
	if cfg.notifications {
		sources = append(sources, watch.NewNotificationSource(client, "https://"+cfg.host, cfg.repo, cfg.allNotif, time.Now()))
	}

	var onBaseline func(context.Context)
	removeLabels := func() {}
	if !cfg.noLabels {
		if term, ok := hc.Detect(); ok {
			l := &hc.Labeler{Terminal: term}
			// Labels are a display aid: each hc step gets a short deadline so a
			// stuck hc cannot hold up the wait or its exit.
			onBaseline = func(ctx context.Context) {
				actx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := l.Add(actx, watches(sources), labelWatcher(cfg)); err != nil {
					fmt.Fprintf(stderr, "katso: warning: hc labels: %v\n", err)
				}
			}
			var once sync.Once
			removeLabels = func() {
				once.Do(func() {
					// ctx may be cancelled by now; cleanup gets its own deadline.
					rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := l.Remove(rctx); err != nil {
						fmt.Fprintf(stderr, "katso: warning: hc labels: %v\n", err)
					}
				})
			}
			defer removeLabels()
		}
	}

	var shared watch.Shared
	if f, err := ratestate.Open(cfg.host, cfg.user); err != nil {
		fmt.Fprintf(stderr, "katso: warning: shared rate-limit state: %v (pacing alone)\n", err)
	} else {
		shared = f
	}

	evs, err := watch.Wait(ctx, sources, watch.Options{
		Interval: cfg.interval,
		Timeout:  cfg.timeout,
		Filter: watch.Filter{
			User:         cfg.user,
			Events:       evFilter,
			ExcludeSelf:  cfg.excludeSelf,
			MentionsOnly: cfg.mentions,
			MaxBody:      cfg.maxBody,
		},
		Warn:       stderr,
		OnBaseline: onBaseline,
		Budget:     client.Budget,
		Shared:     shared,
	})
	switch {
	case errors.Is(err, watch.ErrTimeout):
		return exitTimeout
	case err != nil && ctx.Err() != nil:
		return exitInterrupt
	case err != nil:
		return fail(stderr, err)
	}

	// Before printing: a closed stdout pipe kills katso with SIGPIPE on write.
	removeLabels()

	w := bufio.NewWriter(stdout)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, ev := range evs {
		if err := enc.Encode(ev); err != nil {
			return fail(stderr, err)
		}
	}
	if err := w.Flush(); err != nil {
		return fail(stderr, err)
	}
	return exitOK
}

// watches lists what the sources watch, for hc labels.
func watches(sources []watch.Source) []hc.Watch {
	var ws []hc.Watch
	for _, s := range sources {
		if d, ok := s.(watch.Describer); ok {
			g, id := d.Describe()
			ws = append(ws, hc.Watch{Group: g, ID: id})
		}
	}
	return ws
}

// labelWatcher describes this process in an hc label value.
func labelWatcher(cfg *waitConfig) hc.Watcher {
	w := hc.Watcher{
		PID:    os.Getpid(),
		Since:  time.Now().UTC().Format(time.RFC3339),
		User:   cfg.user,
		Events: cfg.events,
	}
	if !strings.EqualFold(cfg.host, "github.com") {
		w.Host = cfg.host
	}
	return w
}

// resolveRefs parses the items, using --repo or the git origin remote for
// short refs, and drops duplicates.
func resolveRefs(ctx context.Context, cfg *waitConfig) ([]watch.Ref, error) {
	defaultRepo := cfg.repo
	var originErr error
	if defaultRepo == "" && len(cfg.items) > 0 {
		defaultRepo, originErr = originRepo(ctx, cfg.host)
	}
	seen := map[string]bool{}
	var refs []watch.Ref
	for _, it := range cfg.items {
		if strings.HasPrefix(it, "http://") || strings.HasPrefix(it, "https://") {
			if u, err := url.Parse(it); err == nil && !strings.EqualFold(u.Hostname(), cfg.host) {
				return nil, usagef("item %q is not on --host %s", it, cfg.host)
			}
		}
		r, err := watch.ParseRef(it, defaultRepo)
		if err != nil {
			if originErr != nil && defaultRepo == "" {
				return nil, usagef("%v (%v)", err, originErr)
			}
			return nil, usagef("%v", err)
		}
		if k := r.String(); !seen[k] {
			seen[k] = true
			refs = append(refs, r)
		}
	}
	return refs, nil
}

// originRepo returns "owner/repo" of the cwd git repo's origin remote when
// it points at host.
func originRepo(ctx context.Context, host string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		return "", fmt.Errorf("no git origin remote: %v", err)
	}
	remote := strings.TrimSpace(string(out))
	repo, ok := parseRemote(remote, host)
	if !ok {
		return "", fmt.Errorf("git origin %q is not a %s repo", remote, host)
	}
	return repo, nil
}

// parseRemote extracts "owner/repo" from a git remote URL on host. It
// accepts https://host/o/r(.git), ssh://git@host[:port]/o/r(.git) and
// git@host:o/r(.git).
func parseRemote(remote, host string) (string, bool) {
	var h, path string
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil {
			return "", false
		}
		h, path = u.Hostname(), u.Path
	} else {
		// scp-like: [user@]host:path
		hostPart, p, ok := strings.Cut(remote, ":")
		if !ok {
			return "", false
		}
		if i := strings.LastIndex(hostPart, "@"); i >= 0 {
			hostPart = hostPart[i+1:]
		}
		h, path = hostPart, p
	}
	if !strings.EqualFold(h, host) {
		return "", false
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "katso: %v\n", err)
	var ue *usageError
	if errors.As(err, &ue) {
		fmt.Fprint(stderr, "\n"+usageText)
	}
	return exitError
}
