package watch

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Turee/katso/internal/github"
)

type rawThread struct {
	ID        string `json:"id"`
	Unread    bool   `json:"unread"`
	Reason    string `json:"reason"`
	UpdatedAt string `json:"updated_at"`
	Subject   struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"`
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

// notificationSource polls the authenticated user's notification inbox.
type notificationSource struct {
	c        *github.Client
	htmlBase string
	repo     string
	all      bool
	since    time.Time
	seen     map[string]bool // id + "\x00" + updated_at
	started  bool
}

// NewNotificationSource returns a Source for the notification inbox. repo
// ("o/r", "" = all repos) scopes the inbox; all includes non-participating
// threads.
func NewNotificationSource(c *github.Client, htmlBase string, repo string, all bool, since time.Time) Source {
	return &notificationSource{c: c, htmlBase: strings.TrimRight(htmlBase, "/"), repo: repo, all: all, since: since, seen: map[string]bool{}}
}

func (s *notificationSource) Name() string {
	if s.repo != "" {
		return "notifications:" + s.repo
	}
	return "notifications"
}

// Describe returns "notifications" and the repo scope, or "all".
func (s *notificationSource) Describe() (string, string) {
	if s.repo != "" {
		return "notifications", s.repo
	}
	return "notifications", "all"
}

func (s *notificationSource) path() string {
	p := "/notifications"
	if s.repo != "" {
		p = "/repos/" + s.repo + "/notifications"
	}
	q := url.Values{}
	if s.all {
		q.Set("all", "true")
	} else {
		q.Set("participating", "true")
	}
	if !s.since.IsZero() {
		q.Set("since", s.since.UTC().Format(time.RFC3339))
	}
	return p + "?" + q.Encode()
}

// MinInterval returns the X-Poll-Interval GitHub last sent for the inbox.
func (s *notificationSource) MinInterval() time.Duration {
	return s.c.PollInterval(s.path())
}

func (s *notificationSource) Poll(ctx context.Context) ([]Event, error) {
	threads, err := github.List[rawThread](ctx, s.c, s.path())
	if err != nil {
		return nil, err
	}
	evs := newThreadEvents(s.seen, threads, s.htmlBase)
	if !s.started {
		s.started = true
		return nil, nil
	}
	return evs, nil
}

// newThreadEvents returns an event for each thread whose (id, updated_at)
// pair is not in seen, and records it in seen.
func newThreadEvents(seen map[string]bool, threads []rawThread, htmlBase string) []Event {
	var evs []Event
	for _, t := range threads {
		key := t.ID + "\x00" + t.UpdatedAt
		if seen[key] {
			continue
		}
		seen[key] = true
		item, html := mapSubject(t.Subject.URL, htmlBase)
		if html == "" {
			html = t.Repository.HTMLURL
		}
		evs = append(evs, Event{
			Type:    TypeNotification,
			Item:    item,
			Kind:    t.Subject.Type,
			Title:   t.Subject.Title,
			URL:     html,
			At:      t.UpdatedAt,
			Reason:  t.Reason,
			Summary: notificationSummary(t),
		})
	}
	return evs
}

func notificationSummary(t rawThread) string {
	where := t.Repository.FullName
	if where == "" {
		where = "notification"
	}
	s := fmt.Sprintf("%s: %s %s", where, t.Reason, t.Subject.Type)
	if t.Subject.Title != "" {
		s += ": " + oneLine(t.Subject.Title)
	}
	return s
}

// mapSubject maps a notification subject API url
// (https://api.github.com/repos/o/r/pulls/12) to an item ("o/r#12") and an
// html url (<htmlBase>/o/r/pull/12). Unknown shapes return "", "".
func mapSubject(apiURL, htmlBase string) (item, html string) {
	if apiURL == "" {
		return "", ""
	}
	u, err := url.Parse(apiURL)
	if err != nil {
		return "", ""
	}
	_, rest, ok := strings.Cut(u.Path, "/repos/")
	if !ok {
		return "", ""
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 4 {
		return "", ""
	}
	o, r, kind, id := parts[0], parts[1], parts[2], parts[3]
	base := strings.TrimRight(htmlBase, "/")
	switch kind {
	case "pulls":
		return fmt.Sprintf("%s/%s#%s", o, r, id), fmt.Sprintf("%s/%s/%s/pull/%s", base, o, r, id)
	case "issues":
		return fmt.Sprintf("%s/%s#%s", o, r, id), fmt.Sprintf("%s/%s/%s/issues/%s", base, o, r, id)
	case "commits":
		return fmt.Sprintf("%s/%s@%s", o, r, id), fmt.Sprintf("%s/%s/%s/commit/%s", base, o, r, id)
	case "discussions":
		return "", fmt.Sprintf("%s/%s/%s/discussions/%s", base, o, r, id)
	case "releases":
		return "", fmt.Sprintf("%s/%s/%s/releases", base, o, r)
	}
	return "", ""
}
