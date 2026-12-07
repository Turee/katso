package main

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseWaitArgsInterleaved(t *testing.T) {
	cfg, err := parseWaitArgs([]string{"#1", "--user", "me", "o/r#2", "--timeout", "5s", "--exclude-self", "@abcdef1", "--", "--weird"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#1", "o/r#2", "@abcdef1", "--weird"}; !reflect.DeepEqual(cfg.items, want) {
		t.Fatalf("items = %q", cfg.items)
	}
	if cfg.user != "me" || cfg.timeout != 5*time.Second || !cfg.excludeSelf || cfg.interval != 30*time.Second || cfg.maxBody != 1000 || cfg.host != "github.com" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseWaitArgsErrors(t *testing.T) {
	for _, args := range [][]string{
		{"#1"},           // no --user
		{"--user", "me"}, // nothing to watch
		{"#1", "--user", "me", "--bogus"},
		{"#1", "--user", "me", "--interval", "0s"},
		{"#1", "--user", "me", "--timeout", "-1s"},
		{"#1", "--user", "me", "--max-body", "-1"},
		{"--user", "me", "--all-notifications"},
	} {
		if _, err := parseWaitArgs(args); err == nil {
			t.Errorf("%q: expected error", args)
		}
	}
	if _, err := parseWaitArgs([]string{"--user", "me", "--notifications"}); err != nil {
		t.Errorf("notifications only: %v", err)
	}
}

func TestParseRemote(t *testing.T) {
	cases := []struct {
		remote, host, want string
		ok                 bool
	}{
		{"git@github.com:cli/cli.git", "github.com", "cli/cli", true},
		{"git@github.com:cli/cli", "github.com", "cli/cli", true},
		{"https://github.com/cli/cli.git", "github.com", "cli/cli", true},
		{"https://github.com/cli/cli", "GitHub.com", "cli/cli", true},
		{"https://user@github.com/cli/cli/", "github.com", "cli/cli", true},
		{"ssh://git@github.com/cli/cli.git", "github.com", "cli/cli", true},
		{"ssh://git@ghe.example.com:2222/a/b.git", "ghe.example.com", "a/b", true},
		{"git@gitlab.com:cli/cli.git", "github.com", "", false},
		{"https://github.com/cli", "github.com", "", false},
		{"/local/path", "github.com", "", false},
	}
	for _, c := range cases {
		got, ok := parseRemote(c.remote, c.host)
		if got != c.want || ok != c.ok {
			t.Errorf("parseRemote(%q, %q) = %q, %v", c.remote, c.host, got, ok)
		}
	}
}

func TestRunUsageAndVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"version"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "katso ") {
		t.Fatalf("version: %d %q", code, out.String())
	}
	out.Reset()
	if code := run(context.Background(), []string{"help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "--mentions-only") {
		t.Fatalf("help: %d", code)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"wait", "--user", "me"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "Usage:") {
		t.Fatalf("bad wait: %d %q", code, errb.String())
	}
	if code := run(context.Background(), []string{"nope"}, &out, &errb); code != 1 {
		t.Fatalf("unknown: %d", code)
	}
	errb.Reset()
	if code := run(context.Background(), []string{"wait", "--user", "me", "--repo", "o/r", "https://ghe.example.com/o/r/pull/1"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "not on --host") {
		t.Fatalf("host mismatch: %d %q", code, errb.String())
	}
}
