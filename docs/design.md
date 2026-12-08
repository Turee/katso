# katso design

katso ("look" in Finnish) is a CLI that blocks until something happens on
GitHub items, so an agent can wait for reviews, comments, CI and notifications
instead of polling by hand.

## Command

```
katso wait <item>... --user <login> [flags]
katso version
katso help
```

Flags may appear before or after the items.

| Flag | Default | Meaning |
|---|---|---|
| `--user <login>` | required | The `gh` account whose token is used (`gh auth token --user <login> --hostname <host>`). Also the login for `--exclude-self` and `--mentions-only`. |
| `--host <host>` | `github.com` | GitHub host. API base is `https://api.github.com` for github.com, else `https://<host>/api/v3`. |
| `--repo <owner/repo>` | origin remote of the cwd git repo | Repo for short refs (`#12`, `12`, `@sha`). When given explicitly, it also scopes `--notifications` to that repo. |
| `--notifications` | off | Also watch the authenticated user's notification inbox (participating only). |
| `--all-notifications` | off | With `--notifications`: include non-participating threads. |
| `--events <list>` | all | Comma list of event filters: `comment,review,review_comment,commit,state,label,assign,review_request,check,checks_done,notification`. `check` covers both `check` and `checks_done`; `checks_done` alone waits for the overall CI result. |
| `--exclude-self` | off | Drop events whose `actor` equals `--user` (case-insensitive). |
| `--mentions-only` | off | Keep only events that mention `@<user>` in their body, request a review from / assign `<user>`, or notifications with reason `mention`, `team_mention`, `review_requested` or `assign`. |
| `--interval <dur>` | `30s` | Poll interval. |
| `--timeout <dur>` | `0` (forever) | Give up after this long. |
| `--max-body <n>` | `1000` | Truncate event bodies to n runes (append `…`); `0` = no limit. |
| `--no-labels` | off | Do not label the Herdr Core terminal. |

At least one item or `--notifications` is required.

### Items

- `https://github.com/o/r/pull/12` (any suffix such as `/files`), `https://github.com/o/r/issues/12`, `https://github.com/o/r/commit/<sha>`
- `o/r#12`, `o/r@<sha>`
- `#12`, `12`, `@<sha>` (need `--repo` or a git origin remote)

`o/r#12` may be an issue or a PR: resolve with `GET /repos/o/r/issues/12` and check for the `pull_request` key.

### Semantics

1. Baseline: on start, fetch a snapshot of every source. Errors here other than a rate limit are fatal (exit 1).
2. Every `--interval`, fetch a new snapshot of every source, diff against the previous one, apply filters.
3. As soon as one poll round yields ≥1 event after filtering, print all of that round's events as JSON lines to stdout and exit 0.
4. Timeout: print nothing on stdout, exit 2. Errors: message on stderr, exit 1. Usage errors: exit 1 with usage on stderr. SIGINT, SIGTERM or SIGHUP: exit 130.
5. Transient errors during polling (5xx, network) are written to stderr as warnings and retried. On a rate limit, in the baseline or later, the rest of the round is skipped and katso sleeps until the retry time (still bounded by the timeout). Rounds are spaced by the largest of `--interval`, the notifications `X-Poll-Interval`, and the pace that makes the core budget (less a 5% reserve, split between all katso processes on the token) last until its reset. Processes share budget, retry time and their pids in `internal/ratestate`'s lock-guarded file `~/.katso/ratelimit/<host>/<login>.json`. 401/403 (non rate limit)/404 are fatal.

Events between two `katso wait` calls are not seen: the baseline is always "now".

## Event JSON (one per line)

```go
type Event struct {
    Type       string `json:"type"`                 // comment, review, review_comment, commit, state, label, assign, review_request, check, checks_done, notification
    Item       string `json:"item,omitempty"`       // "o/r#12" or "o/r@<sha>"
    Kind       string `json:"kind,omitempty"`       // pr, issue, commit; for notifications the subject type (PullRequest, Issue, ...)
    Title      string `json:"title,omitempty"`
    URL        string `json:"url,omitempty"`        // html url of the comment/review/check/item
    Actor      string `json:"actor,omitempty"`
    At         string `json:"at,omitempty"`         // RFC3339; event time if known, else observation time
    Summary    string `json:"summary"`              // one line, e.g. "bob approved", "check build: failure", "label bug added"
    Body       string `json:"body,omitempty"`       // truncated per --max-body
    State      string `json:"state,omitempty"`      // review state (APPROVED...), item state (open/closed/merged), draft transitions
    Name       string `json:"name,omitempty"`       // check name or label name
    Conclusion string `json:"conclusion,omitempty"` // check conclusion
    SHA        string `json:"sha,omitempty"`
    Path       string `json:"path,omitempty"`       // review comment file
    Line       int    `json:"line,omitempty"`
    Target     string `json:"target,omitempty"`     // assignee / requested reviewer login
    Reason     string `json:"reason,omitempty"`     // notification reason
}
```

## Packages

### `internal/github` — HTTP client

```go
func TokenFor(ctx context.Context, host, user string) (string, error) // runs gh auth token --hostname host --user user
func APIBase(host string) string
type Client struct { BaseURL, Token, UserAgent string; HTTP *http.Client; /* etag cache */ }
func New(baseURL, token string) *Client
func (c *Client) GetJSON(ctx context.Context, path string, v any) error            // path relative to BaseURL ("/repos/o/r/issues/1") or absolute URL
func (c *Client) Pages(ctx context.Context, path string, fn func(body []byte) error) error // follows Link rel="next"
func List[T any](ctx context.Context, c *Client, path string) ([]T, error)         // Pages + json decode of []T
type HTTPError struct { Status int; URL, Message string; RateLimited bool; RetryAt time.Time }
func (e *HTTPError) Error() string
func IsTemporary(err error) bool // network errors, 5xx, rate limited
```

- Headers: `Authorization: Bearer`, `Accept: application/vnd.github+json`, `X-GitHub-Api-Version: 2022-11-28`, `User-Agent: katso`.
- ETag cache keyed by full URL: send `If-None-Match` (and `If-Modified-Since` from `Last-Modified`); on 304 return the cached body and cached next link. 304s do not count against the rate limit. A full last page (per_page items, no next link) is followed by a probe of the page after it, so a list that grows past it is still seen while the full page keeps answering 304. `GetJSONChanged` reports whether a body came from a 304.
- Rate limit: 429, or 403 with `X-RateLimit-Remaining: 0` or `Retry-After` → `RateLimited`, `RetryAt` from `Retry-After` seconds or `X-RateLimit-Reset`.
- List calls use `per_page=100`.
- Standard library only. Tests with `httptest`.

### `internal/watch` — refs, snapshots, diff, filter, wait loop

```go
type Ref struct { Owner, Repo string; Number int; SHA string; Kind string } // Kind: pr, issue, commit, "" = unresolved
func ParseRef(s, defaultRepo string) (Ref, error)
func (r Ref) String() string // o/r#12 or o/r@sha

type Source interface {
    Name() string
    Poll(ctx context.Context) ([]Event, error) // first call records the baseline and returns nil events
}
func NewItemSource(c *github.Client, ref Ref) Source
func NewNotificationSource(c *github.Client, htmlBase string, repo string /* "" = all */, all bool, since time.Time) Source

type Snapshot struct { /* item state: kind, title, url, state(open/closed/merged), draft, labels, assignees,
   requested reviewers, head sha, comments, reviews, review comments, check runs of head sha, closed_by, merged_by */ }
func Diff(old, new *Snapshot, now time.Time) []Event // pure, unit tested with fixtures

type Filter struct { User string; Events map[string]bool /* nil = all */; ExcludeSelf, MentionsOnly bool; MaxBody int }
func ParseEventList(s string) (map[string]bool, error)
func (f Filter) Apply(evs []Event) []Event

type Options struct { Interval, Timeout time.Duration; Filter Filter; Warn io.Writer }
var ErrTimeout = errors.New("timeout")
func Wait(ctx context.Context, sources []Source, opt Options) ([]Event, error)
```

Snapshot fetch for a PR: `GET /repos/o/r/pulls/N`, `/issues/N/comments`, `/pulls/N/reviews`, `/pulls/N/comments`, `/commits/<head sha>/check-runs` (response is `{check_runs: [...]}`, paginate). Issue: `/issues/N`, `/issues/N/comments`. Commit: check runs only.
Between full fetches (at most `fullRefresh`, 2 min, apart; and always after a failed fetch) an item skips requests it does not need: when the PR or issue GET answers 304, the comment, review and review-comment lists are reused (new ones change the item's ETag); when every check run of an unchanged head has completed, the check runs are reused. The full fetch catches what this misses, such as a re-run check.

Diff rules:
- `state`: open/closed/merged changes (actor from closed_by/merged_by when known); draft → `ready_for_review` / `converted_to_draft`.
- `label`: added/removed (Name = label).
- `assign`, `review_request`: newly added logins (Target).
- `commit`: head sha changed (SHA = new sha). Checks for a new sha start from an empty baseline.
- `comment`, `review`, `review_comment`: ids not seen before. Skip reviews in `PENDING` state.
- `check`: a run that is `completed` now and was missing or not completed before.
- `checks_done`: all runs of the head sha are completed now, there is ≥1 run, and that was not already true for the same sha. Summary counts conclusions, e.g. "all 6 checks completed: 5 success, 1 failure"; Conclusion = "failure" if any failure/timed_out/cancelled/action_required, else "success".
- Mentions: body matches `(?i)(^|[^\w@/])@<user>([^\w-]|$)`.

Notifications: `GET /notifications?participating=true&since=<start>` (or `all=true`; or `/repos/o/r/notifications`). Emit a thread when its `(id, updated_at)` pair was not seen before. Map `subject.url` (`.../repos/o/r/pulls/12`) to item `o/r#12` and html url `https://<host>/o/r/pull/12`.

### `internal/hc` — Herdr Core terminal labels

```go
func Detect() (terminal string, ok bool) // HC_TERMINAL_ID set, HC_TERMINAL_SOCKET exists, hc on PATH
type Watch struct { Group, ID string }    // pr|issue|commit|notifications; o/r#12, o/r@sha, o/r or all
func (w Watch) Key() string               // katso.<group>.<id>
type Watcher struct { PID int; Since, User, Host, Events string }
type Value struct { Watchers []Watcher }  // label value (JSON)
type Labeler struct { Terminal string; Run func(ctx, args...) ([]byte, error); Alive func(pid int) bool }
func (l *Labeler) Add(ctx, ws []Watch, w Watcher) error // join; drop dead watchers from all katso.* labels
func (l *Labeler) Remove(ctx) error                     // leave; delete a label when no live watcher remains
```

- Talks to hc by running `hc get <t> --json` and `hc label <t> k=v... k=` (`k=` removes). Each change is one `hc label` call.
- Labels are read-modify-write, so `Add` and `Remove` hold an exclusive `flock` on `$TMPDIR/katso-hc-<terminal>.lock` around it; katso processes on one machine take turns.
- `Add` and `Remove` set nothing if they cannot read the current labels, so they never drop another process's entry.
- `watch.Wait` calls `Options.OnBaseline(ctx)` after the baseline, when `o/r#N` has resolved to pr or issue (sources implement `watch.Describer`). `main` gives `Add` a 5s deadline under the wait's context, so a stuck hc cannot hold up the wait.
- `main` removes labels with a fresh 5s deadline once `Wait` returns, before printing (a closed stdout pipe kills katso with SIGPIPE on write), and again in a defer for early returns; it runs after SIGINT/SIGTERM/SIGHUP too.
- Dead watchers are found with `kill(pid, 0)`; a reused pid keeps an entry until that process ends.
- Not unix: no liveness check and no lock, so stale entries stay until removed by hand and concurrent katso processes can lose an entry.

### `main.go`

Flag parsing (stdlib `flag`, interleaved with positional args), git origin detection, wiring, exit codes.

## Repo layout

```
main.go
internal/github/{client.go,token.go,client_test.go}
internal/hc/{hc.go,alive_unix.go,alive_other.go,hc_test.go}
internal/watch/{ref.go,event.go,filter.go,snapshot.go,diff.go,notifications.go,wait.go,*_test.go,testdata/}
flake.nix  .envrc  .gitignore  README.md  INSTALL.md  skills/katso/SKILL.md  docs/design.md
```
