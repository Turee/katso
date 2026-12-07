package github

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// TokenFor returns the token of the gh account user on host by running
// `gh auth token --hostname host --user user`. gh's stderr is included in
// the error on failure.
func TokenFor(ctx context.Context, host, user string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", host, "--user", user)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("gh auth token --hostname %s --user %s: %w: %s", host, user, err, msg)
		}
		return "", fmt.Errorf("gh auth token --hostname %s --user %s: %w", host, user, err)
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return "", fmt.Errorf("gh auth token --hostname %s --user %s: empty token", host, user)
	}
	return tok, nil
}

// APIBase returns the REST API base URL for host.
func APIBase(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "github.com" || h == "api.github.com" {
		return "https://api.github.com"
	}
	return "https://" + host + "/api/v3"
}
