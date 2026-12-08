// Package hc labels the Herdr Core (hc) terminal katso runs in with what it
// is watching, so Herdr and other agents can see it. Labels are a display
// aid: every failure here is reported to the caller and never stops a wait.
package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Turee/katso/internal/proc"
)

// Prefix starts every label key katso sets: katso.<group>.<id>.
const Prefix = "katso."

// Detect reports the hc terminal katso runs in. It needs HC_TERMINAL_ID,
// an existing HC_TERMINAL_SOCKET and an hc binary on PATH.
func Detect() (terminal string, ok bool) {
	return detect(os.Getenv, func(p string) error { _, err := os.Stat(p); return err }, exec.LookPath)
}

func detect(getenv func(string) string, stat func(string) error, lookPath func(string) (string, error)) (string, bool) {
	t, sock := getenv("HC_TERMINAL_ID"), getenv("HC_TERMINAL_SOCKET")
	if t == "" || sock == "" || stat(sock) != nil {
		return "", false
	}
	if _, err := lookPath("hc"); err != nil {
		return "", false
	}
	return t, true
}

// Watch is one watched thing: Group pr, issue, commit or notifications;
// ID "o/r#12", "o/r@sha", "o/r" or "all".
type Watch struct{ Group, ID string }

// Key returns the label key, e.g. "katso.pr.acme/api#12".
func (w Watch) Key() string { return Prefix + w.Group + "." + w.ID }

// Watcher is one katso process watching a key.
type Watcher struct {
	PID    int    `json:"pid"`
	Since  string `json:"since"`
	User   string `json:"user"`
	Host   string `json:"host,omitempty"`   // only when not github.com
	Events string `json:"events,omitempty"` // --events as given
}

// Value is a label's JSON value: every katso process watching that key.
// The label stays until the last of them exits.
type Value struct {
	Watchers []Watcher `json:"watchers"`
}

// Labeler sets and removes katso labels on one hc terminal.
type Labeler struct {
	Terminal string
	// Run runs hc with args and returns its stdout. Nil runs the hc binary.
	Run func(ctx context.Context, args ...string) ([]byte, error)
	// Alive reports whether a process exists. Nil uses the OS.
	Alive func(pid int) bool
	// Lock serializes label changes on the terminal between katso
	// processes and returns the unlock func. Nil uses a file lock.
	Lock func(ctx context.Context) (unlock func(), err error)

	pid  int
	keys []string // keys this process joined
}

// Add joins w to one label per watch, creating labels that do not exist.
// Watchers whose process is gone are dropped from every katso label on the
// terminal, and labels left with none are removed. If the current labels
// cannot be read, Add sets nothing, so it never drops other watchers.
func (l *Labeler) Add(ctx context.Context, ws []Watch, w Watcher) error {
	l.pid = w.PID
	unlock, err := l.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	labels, err := l.labels(ctx)
	if err != nil {
		return err
	}
	ours := map[string]bool{}
	for _, wt := range ws {
		if k := wt.Key(); !ours[k] {
			ours[k] = true
			l.keys = append(l.keys, k)
		}
	}
	changes := map[string]string{}
	for k := range ours {
		v, _ := parse(labels[k]) // unparsable: replace it
		v.Watchers = append(l.others(v.Watchers), w)
		changes[k] = encode(v)
	}
	for k, raw := range labels {
		if !strings.HasPrefix(k, Prefix) || ours[k] {
			continue
		}
		v, ok := parse(raw)
		if !ok {
			continue // not ours to judge
		}
		if kept := l.others(v.Watchers); len(kept) != len(v.Watchers) {
			v.Watchers = kept
			changes[k] = encode(v)
		}
	}
	return l.apply(ctx, changes)
}

// Remove takes this process out of the labels Add joined and deletes the
// labels it was the last live watcher of.
func (l *Labeler) Remove(ctx context.Context) error {
	if len(l.keys) == 0 {
		return nil
	}
	unlock, err := l.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	labels, err := l.labels(ctx)
	if err != nil {
		return err // without the current values we could drop other watchers
	}
	changes := map[string]string{}
	for _, k := range l.keys {
		raw, ok := labels[k]
		if !ok {
			continue
		}
		v, ok := parse(raw)
		if !ok {
			continue
		}
		v.Watchers = l.others(v.Watchers)
		changes[k] = encode(v)
	}
	l.keys = nil
	return l.apply(ctx, changes)
}

// others returns the watchers that are neither this process nor gone.
func (l *Labeler) others(ws []Watcher) []Watcher {
	alive := l.Alive
	if alive == nil {
		alive = proc.Alive
	}
	var out []Watcher
	for _, w := range ws {
		if w.PID > 0 && w.PID != l.pid && alive(w.PID) {
			out = append(out, w)
		}
	}
	return out
}

// apply sets changed labels in one hc call; "" removes a label.
func (l *Labeler) apply(ctx context.Context, changes map[string]string) error {
	if len(changes) == 0 {
		return nil
	}
	keys := make([]string, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := []string{"label", l.Terminal}
	for _, k := range keys {
		args = append(args, k+"="+changes[k])
	}
	_, err := l.run(ctx, args...)
	return err
}

func parse(raw string) (Value, bool) {
	var v Value
	if raw == "" || json.Unmarshal([]byte(raw), &v) != nil || v.Watchers == nil {
		return Value{}, false
	}
	return v, true
}

// encode returns v as JSON, or "" (remove the label) when nobody watches.
func encode(v Value) string {
	if len(v.Watchers) == 0 {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (l *Labeler) lock(ctx context.Context) (func(), error) {
	if l.Lock != nil {
		return l.Lock(ctx)
	}
	return proc.LockFile(ctx, lockPath(l.Terminal))
}

// lockPath is a per-terminal lock file in the temp dir.
func lockPath(terminal string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' {
			return r
		}
		return '_'
	}, terminal)
	return filepath.Join(os.TempDir(), "katso-hc-"+safe+".lock")
}

func (l *Labeler) labels(ctx context.Context) (map[string]string, error) {
	out, err := l.run(ctx, "get", l.Terminal, "--json")
	if err != nil {
		return nil, err
	}
	var t struct {
		Labels map[string]string `json:"labels"`
	}
	if err := json.Unmarshal(out, &t); err != nil {
		return nil, fmt.Errorf("hc get: %v", err)
	}
	return t.Labels, nil
}

func (l *Labeler) run(ctx context.Context, args ...string) ([]byte, error) {
	if l.Run != nil {
		return l.Run(ctx, args...)
	}
	return runHC(ctx, args...)
}

func runHC(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "hc", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("hc %s: %v: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("hc %s: %v", args[0], err)
	}
	return out, nil
}
