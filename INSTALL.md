# Install katso with your coding agent

Paste this prompt into your coding agent (Claude Code or similar):

```text
Install the katso CLI and its agent skill.

1. Install katso: run `nix profile install github:Turee/katso`. If Nix is not
   available or that fails, run `go install github.com/Turee/katso@latest` and
   make sure the Go bin directory (`go env GOPATH`/bin) is on PATH.
2. Verify: `katso version` prints a version, and `gh auth status` shows at
   least one logged-in account. If gh is missing or logged out, stop and tell
   me to install it / run `gh auth login`.
3. Install the skill: download
   https://raw.githubusercontent.com/Turee/katso/main/skills/katso/SKILL.md
   to ~/.claude/skills/katso/SKILL.md (create the directory). If you are not
   Claude Code, put it in your own user-level skills directory instead.
4. Report the katso version, the gh account(s) found, and where the skill was
   installed.
```
