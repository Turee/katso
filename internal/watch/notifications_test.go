package watch

import (
	"testing"
	"time"
)

func TestMapSubject(t *testing.T) {
	tests := []struct{ api, item, html string }{
		{"https://api.github.com/repos/o/r/pulls/12", "o/r#12", "https://github.com/o/r/pull/12"},
		{"https://api.github.com/repos/o/r/issues/7", "o/r#7", "https://github.com/o/r/issues/7"},
		{"https://api.github.com/repos/o/r/commits/abc1234", "o/r@abc1234", "https://github.com/o/r/commit/abc1234"},
		{"https://api.github.com/repos/o/r/releases/99", "", "https://github.com/o/r/releases"},
		{"https://ghe.example.com/api/v3/repos/o/r/pulls/3", "o/r#3", "https://github.com/o/r/pull/3"},
		{"", "", ""},
		{"https://api.github.com/user", "", ""},
	}
	for _, tt := range tests {
		item, html := mapSubject(tt.api, "https://github.com/")
		if item != tt.item || html != tt.html {
			t.Errorf("mapSubject(%q) = %q, %q; want %q, %q", tt.api, item, html, tt.item, tt.html)
		}
	}
}

func TestNotificationDedupe(t *testing.T) {
	var threads []rawThread
	loadJSON(t, "notifications.json", &threads)
	seen := map[string]bool{}
	evs := newThreadEvents(seen, threads, "https://github.com")
	if len(evs) != 3 {
		t.Fatalf("baseline got %d events", len(evs))
	}
	e := evs[0]
	if e.Type != "notification" || e.Item != "octo/hello#12" || e.Kind != "PullRequest" || e.Reason != "mention" ||
		e.URL != "https://github.com/octo/hello/pull/12" || e.Title != "Add retry to fetcher" || e.At != "2026-12-01T11:00:00Z" ||
		e.Summary != "octo/hello: mention PullRequest: Add retry to fetcher" {
		t.Fatalf("got %+v", e)
	}
	if evs[2].Item != "" || evs[2].URL != "https://github.com/octo/hello" || evs[2].Kind != "CheckSuite" {
		t.Fatalf("null subject url: %+v", evs[2])
	}
	// same pairs again: nothing
	if evs := newThreadEvents(seen, threads, "https://github.com"); len(evs) != 0 {
		t.Fatalf("repeat got %+v", evs)
	}
	// thread 101 updated: emitted once
	threads[1].UpdatedAt = "2026-12-01T11:30:00Z"
	evs = newThreadEvents(seen, threads, "https://github.com")
	if len(evs) != 1 || evs[0].Item != "octo/hello#7" || evs[0].URL != "https://github.com/octo/hello/issues/7" {
		t.Fatalf("update got %+v", evs)
	}
	if evs := newThreadEvents(seen, threads, "https://github.com"); len(evs) != 0 {
		t.Fatalf("repeat after update got %+v", evs)
	}
}

func TestNotificationPath(t *testing.T) {
	since := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	s := NewNotificationSource(nil, "https://github.com", "", false, since).(*notificationSource)
	if got := s.path(); got != "/notifications?participating=true&since=2026-12-07T10%3A00%3A00Z" {
		t.Errorf("path %s", got)
	}
	s = NewNotificationSource(nil, "https://github.com", "o/r", true, since).(*notificationSource)
	if got := s.path(); got != "/repos/o/r/notifications?all=true&since=2026-12-07T10%3A00%3A00Z" {
		t.Errorf("path %s", got)
	}
	if s.Name() != "notifications:o/r" {
		t.Errorf("name %s", s.Name())
	}
}
