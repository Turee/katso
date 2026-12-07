---
name: katso
description: Block until something happens on GitHub, using the katso CLI. Use when waiting for a pull request review or reply, for CI checks to finish, for a reply on an issue, or for a mention or notification.
---

# katso

`katso wait` blocks until a GitHub item changes, prints the changes as JSON
lines and exits. Reach for it whenever the next step depends on someone or
something on GitHub — a reviewer, CI, an issue reply — instead of polling with
`gh` in a loop or asking the user to tell you when it is done.

Full flag and event reference: `katso help`.

## Steps

1. **Pick the account.** Run `gh auth status` and take the active login for the
   host (usually `github.com`). Pass it as `--user <login>`; `--exclude-self`
   and `--mentions-only` match against it. Done when you have one login.
2. **Pick the items.** A PR/issue/commit URL, `o/r#12`, `o/r@<sha>`, or a short
   ref `#12` / `@<sha>` inside a git checkout whose `origin` is the repo (else
   add `--repo o/r`). Quote `#12` so the shell keeps it.
3. **Pick a recipe** (below) and narrow `--events` to what unblocks you. A
   narrow filter keeps unrelated events from waking you.
4. **Run it.** katso can block for minutes or hours:
   - With a background-command facility (Claude Code `run_in_background`), run
     it there and carry on; you are notified when it exits.
   - Otherwise run it in the foreground with `--timeout` under your tool's
     command time limit (e.g. `--timeout 9m`) and re-run on exit 2.
5. **Read the result** by exit code (table below), then act on each JSON line.
6. **Re-arm** if the work is not finished: act, then start a new `katso wait`.

## Recipes

```sh
# CI on my PR: wakes once, when all checks have completed
katso wait '#12' --user <login> --events checks_done

# CI on my PR: wakes on each completed check (and on checks_done)
katso wait '#12' --user <login> --events check

# Reviewer feedback on my PR, without waking on my own activity
katso wait '#12' --user <login> --events review,review_comment,comment --exclude-self

# A reply on an issue
katso wait o/r#40 --user <login> --events comment --exclude-self

# Someone mentions me, requests my review or assigns me, anywhere
katso wait --notifications --user <login> --mentions-only

# All checks on a pushed commit
katso wait o/r@<sha> --user <login> --events checks_done
```

For the overall CI result, wait with `--events checks_done`. Do not use
`--events check` and re-arm until `checks_done` arrives: `check` exits on the
*first* completed run, and `checks_done` fires only when the last runs finish
while katso is watching. If they finish before you re-arm, no `checks_done`
ever comes and katso blocks forever. Before starting the wait, run
`gh pr checks <n>` once: if every check has already completed, read the result
there instead of waiting. A `checks_done` line's `conclusion` is `failure` if
any run failed, timed out, was cancelled or needs action, else `success`, and
`summary` counts the runs. Inspect failures with `gh run view` /
`gh pr checks`.

## Result

| Exit | Meaning | Next |
|---|---|---|
| `0` | Events on stdout, one JSON object per line | Act on them |
| `2` | `--timeout` reached, stdout empty | Re-run, or report that nothing happened |
| `1` | Error, message on stderr (bad ref, auth, 404) | Fix the command; do not loop on it |
| `130` | Interrupted | Stop |

Each line has `type`, `item` (`o/r#12`), `summary` (one readable line) and,
when relevant, `actor`, `url`, `body` (truncated to 1000 characters; raise with
`--max-body`), `state` (review state such as `APPROVED` or
`CHANGES_REQUESTED`, or item state), `name`, `conclusion`, `sha`, `path` and
`line` (inline review comments), `target`, `reason` (notifications). One wake-up
can carry several lines: handle all of them. Fetch full context with
`gh pr view`, `gh api` or the `url` when the body is cut off.

## Inside Herdr Core

In an `hc` terminal katso labels it while it waits (`katso.pr.o/r#12`,
`katso.issue.…`, `katso.commit.…`, `katso.notifications.…`) and removes the
label when the last katso watching it exits. Nothing to do; `--no-labels`
turns it off. Warnings starting `katso: warning: hc labels:` do not affect
the wait.

## Re-arming

The baseline is the moment katso starts, so anything that lands between two
calls is missed. In a loop:

1. Start `katso wait`.
2. On exit 0, handle every event.
3. Before re-arming, check current state once (`gh pr view <n> --comments`,
   `gh pr checks <n>`) to catch what arrived while you were busy.
4. Start `katso wait` again with the same filters, until the goal is met
   (PR approved, CI green, question answered).
