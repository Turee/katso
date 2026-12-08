# katso

katso ("look" in Finnish) is a CLI that blocks until something happens on
GitHub: a new comment or review on a pull request, CI finishing, a label or
assignee change, a new push, or a new notification. It prints what happened as
JSON lines and exits.

It is built for coding agents (and shell scripts) that need to wait for a
reviewer, a CI run or a reply without polling by hand.

## Install

katso uses your `gh` login for its token, so you need the
[GitHub CLI](https://cli.github.com/) installed and logged in (`gh auth login`).

With Nix:

```sh
nix profile install github:Turee/katso
# or run without installing
nix run github:Turee/katso -- wait '#12' --user <login>
```

With Go (1.24+):

```sh
go install github.com/Turee/katso@latest
```

Check it works:

```sh
katso version
gh auth status   # lists the accounts you can pass to --user
```

## Usage

```
katso wait <item>... --user <login> [flags]
katso version
katso help
```

`katso wait` records a baseline of every watched item, then polls. As soon as
one poll round finds at least one event that passes the filters, it prints all
of that round's events as JSON lines on stdout and exits 0. Flags may appear
before or after the items.

### Items

| Form | Example |
|---|---|
| Pull request, issue or commit URL (any suffix such as `/files`) | `https://github.com/o/r/pull/12`, `https://github.com/o/r/issues/12`, `https://github.com/o/r/commit/<sha>` |
| Full ref | `o/r#12`, `o/r@<sha>` |
| Short ref (needs `--repo` or a git `origin` remote in the current directory) | `#12`, `12`, `@<sha>` |

`o/r#12` can be an issue or a pull request; katso works out which.

### Examples

```sh
# Wait for anything on PR 12 of the current repo
katso wait '#12' --user alice

# Wait until all CI checks on my PR have completed (overall result)
katso wait '#12' --user alice --events checks_done

# Wake on each finished check run (first one, or all checks done)
katso wait '#12' --user alice --events check

# Wait for reviewer feedback, ignoring my own comments and pushes
katso wait https://github.com/acme/api/pull/12 --user alice \
  --events review,review_comment,comment --exclude-self

# Wait until someone mentions me or asks me for a review, anywhere
katso wait --notifications --user alice --mentions-only

# Wait on several items at once, give up after 30 minutes
katso wait acme/api#12 acme/web#40 --user alice --timeout 30m

# Wait for all checks on a commit to complete
katso wait acme/api@3f2c1ab --user alice --events checks_done

# GitHub Enterprise
katso wait 12 --host ghe.example.com --repo acme/api --user alice
```

### Flags

| Flag | Default | Meaning |
|---|---|---|
| `--user <login>` | required | The `gh` account whose token is used (`gh auth token --user <login> --hostname <host>`). Also the login for `--exclude-self` and `--mentions-only`. |
| `--host <host>` | `github.com` | GitHub host. API base is `https://api.github.com` for github.com, else `https://<host>/api/v3`. |
| `--repo <owner/repo>` | `origin` remote of the current git repo | Repo for short refs (`#12`, `12`, `@sha`). When given explicitly, it also scopes `--notifications` to that repo. |
| `--notifications` | off | Also watch your notification inbox (participating threads only). |
| `--all-notifications` | off | With `--notifications`: include non-participating threads. |
| `--events <list>` | all | Comma list of event filters: `comment,review,review_comment,commit,state,label,assign,review_request,check,checks_done,notification`. `check` covers both `check` and `checks_done`; `checks_done` alone waits for the overall CI result. |
| `--exclude-self` | off | Drop events whose `actor` is `--user` (case-insensitive). |
| `--mentions-only` | off | Keep only events that mention `@<user>` in their body, request a review from or assign `<user>`, or notifications with reason `mention`, `team_mention`, `review_requested` or `assign`. |
| `--interval <dur>` | `30s` | Poll interval. |
| `--timeout <dur>` | `0` (forever) | Give up after this long. |
| `--max-body <n>` | `1000` | Truncate event bodies to n characters (appends `…`); `0` = no limit. |
| `--no-labels` | off | Do not label the Herdr Core terminal (see [Herdr Core](#herdr-core)). |

At least one item or `--notifications` is required.

### Event types

| Type | When |
|---|---|
| `comment` | New issue / PR conversation comment |
| `review` | New submitted PR review (`APPROVED`, `CHANGES_REQUESTED`, `COMMENTED`, ...) |
| `review_comment` | New inline review comment on a diff line |
| `commit` | PR head moved to a new SHA |
| `state` | Opened / closed / merged, or `ready_for_review` / `converted_to_draft` |
| `label` | Label added or removed |
| `assign` | New assignee |
| `review_request` | New requested reviewer |
| `check` | A check run completed |
| `checks_done` | All check runs of the head SHA are completed (selected by `--events check` or `--events checks_done`). Fires only on the transition, so not if all runs were already completed when katso started |
| `notification` | New or updated notification thread |

### Output

One JSON object per line. Empty fields are omitted.

```json
{"type":"review","item":"acme/api#12","kind":"pr","title":"Add retry to client","url":"https://github.com/acme/api/pull/12#pullrequestreview-2012345678","actor":"bob","at":"2026-12-07T10:15:02Z","summary":"bob requested changes","body":"Please add a test for the 429 path.","state":"CHANGES_REQUESTED"}
{"type":"checks_done","item":"acme/api#12","kind":"pr","title":"Add retry to client","url":"https://github.com/acme/api/pull/12","at":"2026-12-07T10:15:30Z","summary":"all 6 checks completed: 5 success, 1 failure","conclusion":"failure","sha":"3f2c1ab9e0d4c6b7a8f1e2d3c4b5a69788776655"}
```

Fields: `type`, `item`, `kind`, `title`, `url`, `actor`, `at`, `summary`,
`body`, `state`, `name` (check or label name), `conclusion`, `sha`, `path`,
`line`, `target` (assignee / requested reviewer), `reason` (notification
reason).

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Events printed on stdout |
| `1` | Error or usage error (message on stderr) |
| `2` | `--timeout` reached; nothing printed |
| `130` | Interrupted (SIGINT, SIGTERM or SIGHUP) |

Transient errors while polling (5xx, network) are printed to stderr as warnings
and retried. A rate limit never ends a wait, not even during the baseline: katso
stops sending requests and sleeps until GitHub's `Retry-After` or reset time.
katso also polls no faster than the notifications endpoint's `X-Poll-Interval`,
and when the hourly budget would run out before its reset it spreads what is
left (keeping 5% for other tools) over the time until the reset.

A user's katso processes for the same host and `--user` share this through
`~/.katso/ratelimit/<host>/<login>.json` (GitHub's limit is per account, not
per token): when one is rate limited the others wait too, and each paces for
its share of the budget.
401, 403 and 404 are fatal.

### Caveat: the baseline is now

Each `katso wait` starts from a fresh snapshot, so anything that happens
between two calls is missed. If you loop, act on the output quickly and re-arm,
or check the item's current state yourself after each wake-up.

## Herdr Core

When katso runs inside a [Herdr Core](https://herdr.dev) terminal (`hc`), it
labels that terminal with what it is watching, so Herdr and other agents can
see who waits on what. It detects hc from `HC_TERMINAL_ID`, the socket in
`HC_TERMINAL_SOCKET` and an `hc` binary on `PATH`. Nothing to set up; turn it
off with `--no-labels`.

One label per watched thing, grouped by type:

| Watch | Label key |
|---|---|
| Pull request | `katso.pr.acme/api#12` |
| Issue | `katso.issue.acme/web#40` |
| Commit | `katso.commit.acme/api@3f2c1ab` |
| Notifications | `katso.notifications.all`, or `katso.notifications.acme/api` with `--repo` |

The value is JSON listing every katso process watching that key:

```json
{"watchers":[{"pid":4242,"since":"2026-12-07T10:00:00Z","user":"alice","events":"review,comment"}]}
```

`host` is added when it is not `github.com`, `events` when `--events` was
given. Labels appear once the baseline is recorded. On exit (events, timeout,
error, SIGINT, SIGTERM or SIGHUP) katso takes its own entry out and removes
the label when no other live watcher is left. On macOS and Linux, entries of
katso processes that died without cleaning up (SIGKILL) are dropped by the
next katso that labels the same terminal; an entry whose pid has been reused
by another process stays until that process ends. katso processes on one
machine take turns changing a terminal's labels (a lock file in the temp
dir). Each hc call has a 5 second limit; label errors are warnings on stderr
and never change the wait or its exit code.

```sh
hc get "$HC_TERMINAL_ID" --json | jq '.labels | with_entries(select(.key | startswith("katso.")))'
```

## Development

```sh
direnv allow      # or: nix develop
go test ./...
go build .
nix build         # builds and runs the tests
```

Standard library only; tests make no network calls.

## Agent skill

`skills/katso/SKILL.md` teaches a coding agent (Claude Code and others) when
and how to use katso. See [INSTALL.md](INSTALL.md) for a prompt that installs
katso and the skill for you.
