package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Turee/katso/internal/github"
)

// Snapshot is the observed state of one item at one poll.
type Snapshot struct {
	Item               string // "o/r#12" or "o/r@sha"
	Kind               string // pr, issue, commit
	Title              string
	URL                string
	State              string // open, closed, merged
	Draft              bool
	Labels             []string
	Assignees          []string
	RequestedReviewers []string
	HeadSHA            string
	Comments           []Comment
	Reviews            []Review
	ReviewComments     []ReviewComment
	Checks             []CheckRun // check runs of HeadSHA
	ClosedBy           string
	MergedBy           string
	ClosedAt           string
	MergedAt           string
}

// Comment is an issue/PR conversation comment.
type Comment struct {
	ID        int64
	Author    string
	Body      string
	URL       string
	CreatedAt string
}

// Review is a submitted (or pending) PR review.
type Review struct {
	ID          int64
	Author      string
	State       string // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	Body        string
	URL         string
	SubmittedAt string
	CommitID    string
}

// ReviewComment is an inline PR review comment.
type ReviewComment struct {
	ID        int64
	Author    string
	Body      string
	URL       string
	Path      string
	Line      int
	CreatedAt string
	CommitID  string
}

// CheckRun is one check run on a commit.
type CheckRun struct {
	ID          int64
	Name        string
	Status      string // queued, in_progress, completed, ...
	Conclusion  string
	URL         string
	CompletedAt string
}

// Raw GitHub REST shapes (only the fields katso uses).

type rawUser struct {
	Login string `json:"login"`
}

type rawLabel struct {
	Name string `json:"name"`
}

type rawIssue struct {
	Number      int             `json:"number"`
	Title       string          `json:"title"`
	State       string          `json:"state"`
	HTMLURL     string          `json:"html_url"`
	Labels      []rawLabel      `json:"labels"`
	Assignees   []rawUser       `json:"assignees"`
	ClosedBy    *rawUser        `json:"closed_by"`
	ClosedAt    string          `json:"closed_at"`
	PullRequest json.RawMessage `json:"pull_request"`
}

func (i rawIssue) isPR() bool {
	return len(i.PullRequest) > 0 && string(i.PullRequest) != "null"
}

type rawPull struct {
	Number             int        `json:"number"`
	Title              string     `json:"title"`
	State              string     `json:"state"`
	HTMLURL            string     `json:"html_url"`
	Draft              bool       `json:"draft"`
	Merged             bool       `json:"merged"`
	MergedAt           string     `json:"merged_at"`
	MergedBy           *rawUser   `json:"merged_by"`
	ClosedAt           string     `json:"closed_at"`
	Labels             []rawLabel `json:"labels"`
	Assignees          []rawUser  `json:"assignees"`
	RequestedReviewers []rawUser  `json:"requested_reviewers"`
	Head               struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

type rawComment struct {
	ID        int64   `json:"id"`
	User      rawUser `json:"user"`
	Body      string  `json:"body"`
	HTMLURL   string  `json:"html_url"`
	CreatedAt string  `json:"created_at"`
}

type rawReview struct {
	ID          int64   `json:"id"`
	User        rawUser `json:"user"`
	State       string  `json:"state"`
	Body        string  `json:"body"`
	HTMLURL     string  `json:"html_url"`
	SubmittedAt string  `json:"submitted_at"`
	CommitID    string  `json:"commit_id"`
}

type rawReviewComment struct {
	ID           int64   `json:"id"`
	User         rawUser `json:"user"`
	Body         string  `json:"body"`
	HTMLURL      string  `json:"html_url"`
	Path         string  `json:"path"`
	Line         *int    `json:"line"`
	OriginalLine *int    `json:"original_line"`
	CreatedAt    string  `json:"created_at"`
	CommitID     string  `json:"commit_id"`
}

type rawCheckRun struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	HTMLURL     string `json:"html_url"`
	CompletedAt string `json:"completed_at"`
}

type rawCheckRunList struct {
	TotalCount int           `json:"total_count"`
	CheckRuns  []rawCheckRun `json:"check_runs"`
}

func logins(us []rawUser) []string {
	var out []string
	for _, u := range us {
		if u.Login != "" {
			out = append(out, u.Login)
		}
	}
	return out
}

func labelNames(ls []rawLabel) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return out
}

func login(u *rawUser) string {
	if u == nil {
		return ""
	}
	return u.Login
}

func convertComments(rs []rawComment) []Comment {
	out := make([]Comment, 0, len(rs))
	for _, r := range rs {
		out = append(out, Comment{ID: r.ID, Author: r.User.Login, Body: r.Body, URL: r.HTMLURL, CreatedAt: r.CreatedAt})
	}
	return out
}

func convertReviews(rs []rawReview) []Review {
	out := make([]Review, 0, len(rs))
	for _, r := range rs {
		out = append(out, Review{ID: r.ID, Author: r.User.Login, State: r.State, Body: r.Body, URL: r.HTMLURL, SubmittedAt: r.SubmittedAt, CommitID: r.CommitID})
	}
	return out
}

func convertReviewComments(rs []rawReviewComment) []ReviewComment {
	out := make([]ReviewComment, 0, len(rs))
	for _, r := range rs {
		line := 0
		if r.Line != nil {
			line = *r.Line
		} else if r.OriginalLine != nil {
			line = *r.OriginalLine
		}
		out = append(out, ReviewComment{ID: r.ID, Author: r.User.Login, Body: r.Body, URL: r.HTMLURL, Path: r.Path, Line: line, CreatedAt: r.CreatedAt, CommitID: r.CommitID})
	}
	return out
}

func convertCheckRuns(rs []rawCheckRun) []CheckRun {
	out := make([]CheckRun, 0, len(rs))
	for _, r := range rs {
		out = append(out, CheckRun{ID: r.ID, Name: r.Name, Status: r.Status, Conclusion: r.Conclusion, URL: r.HTMLURL, CompletedAt: r.CompletedAt})
	}
	return out
}

// pullSnapshot builds a PR snapshot from raw API responses.
func pullSnapshot(ref Ref, p rawPull, comments []rawComment, reviews []rawReview, rcs []rawReviewComment, checks []rawCheckRun) *Snapshot {
	state := p.State
	if p.Merged || p.MergedAt != "" {
		state = "merged"
	}
	return &Snapshot{
		Item:               ref.String(),
		Kind:               "pr",
		Title:              p.Title,
		URL:                p.HTMLURL,
		State:              state,
		Draft:              p.Draft,
		Labels:             labelNames(p.Labels),
		Assignees:          logins(p.Assignees),
		RequestedReviewers: logins(p.RequestedReviewers),
		HeadSHA:            p.Head.SHA,
		Comments:           convertComments(comments),
		Reviews:            convertReviews(reviews),
		ReviewComments:     convertReviewComments(rcs),
		Checks:             convertCheckRuns(checks),
		MergedBy:           login(p.MergedBy),
		MergedAt:           p.MergedAt,
		ClosedAt:           p.ClosedAt,
	}
}

// issueSnapshot builds an issue snapshot from raw API responses.
func issueSnapshot(ref Ref, i rawIssue, comments []rawComment) *Snapshot {
	return &Snapshot{
		Item:      ref.String(),
		Kind:      "issue",
		Title:     i.Title,
		URL:       i.HTMLURL,
		State:     i.State,
		Labels:    labelNames(i.Labels),
		Assignees: logins(i.Assignees),
		Comments:  convertComments(comments),
		ClosedBy:  login(i.ClosedBy),
		ClosedAt:  i.ClosedAt,
	}
}

// commitSnapshot builds a commit snapshot (check runs only).
func commitSnapshot(ref Ref, htmlURL string, checks []rawCheckRun) *Snapshot {
	return &Snapshot{
		Item:    ref.String(),
		Kind:    "commit",
		Title:   "commit " + shortSHA(ref.SHA),
		URL:     htmlURL,
		HeadSHA: ref.SHA,
		Checks:  convertCheckRuns(checks),
	}
}

// fullRefresh is how often an item is fetched in full even when it looks
// unchanged. Between full fetches, an item whose issue or pull request GET
// answers 304 reuses its last comments, reviews and review comments, and a
// head commit whose check runs have all completed reuses them; a full fetch
// catches what those shortcuts would miss, such as a re-run check.
const fullRefresh = 2 * time.Minute

// itemSource polls one issue, PR or commit.
type itemSource struct {
	c        *github.Client
	ref      Ref
	prev     *Snapshot
	now      func() time.Time
	lastFull time.Time // when the last full fetch succeeded
	failed   bool      // a fetch failed since then: its cached pages may be newer than prev
}

// NewItemSource returns a Source that watches one item.
func NewItemSource(c *github.Client, ref Ref) Source {
	return &itemSource{c: c, ref: ref, now: time.Now}
}

func (s *itemSource) Name() string { return s.ref.String() }

// Describe returns the item's kind (pr, issue or commit; "item" before the
// first Poll resolves o/r#N) and "o/r#N" or "o/r@sha".
func (s *itemSource) Describe() (string, string) {
	kind := s.ref.Kind
	if kind == "" {
		kind = "item"
	}
	return kind, s.ref.String()
}

func (s *itemSource) Poll(ctx context.Context) ([]Event, error) {
	now := s.now()
	full := s.prev == nil || s.failed || now.Sub(s.lastFull) >= fullRefresh
	snap, err := s.fetch(ctx, full)
	if err != nil {
		s.failed = true
		return nil, err
	}
	if full {
		s.lastFull, s.failed = now, false
	}
	prev := s.prev
	s.prev = snap
	if prev == nil {
		return nil, nil
	}
	return Diff(prev, snap, s.now()), nil
}

func (s *itemSource) repoPath() string {
	return fmt.Sprintf("/repos/%s/%s", s.ref.Owner, s.ref.Repo)
}

// fetch builds the item's current snapshot. Unless full, it reuses parts of
// s.prev that look unchanged (see fullRefresh).
func (s *itemSource) fetch(ctx context.Context, full bool) (*Snapshot, error) {
	base := s.repoPath()
	var issue *rawIssue
	if s.ref.Kind == "" {
		var i rawIssue
		if err := s.c.GetJSON(ctx, fmt.Sprintf("%s/issues/%d", base, s.ref.Number), &i); err != nil {
			return nil, err
		}
		if i.isPR() {
			s.ref.Kind = "pr"
		} else {
			s.ref.Kind = "issue"
			issue = &i
		}
	}
	switch s.ref.Kind {
	case "commit":
		html := fmt.Sprintf("%s/%s/%s/commit/%s", htmlBaseFromAPI(s.c.BaseURL), s.ref.Owner, s.ref.Repo, s.ref.SHA)
		if s.checksSettled(full, s.ref.SHA) {
			snap := commitSnapshot(s.ref, html, nil)
			snap.Checks = s.prev.Checks
			return snap, nil
		}
		checks, err := s.checkRuns(ctx, s.ref.SHA)
		if err != nil {
			return nil, err
		}
		return commitSnapshot(s.ref, html, checks), nil
	case "issue":
		changed := true
		if issue == nil {
			var i rawIssue
			var err error
			if changed, err = s.c.GetJSONChanged(ctx, fmt.Sprintf("%s/issues/%d", base, s.ref.Number), &i); err != nil {
				return nil, err
			}
			issue = &i
		}
		if !changed && !full {
			snap := issueSnapshot(s.ref, *issue, nil)
			snap.Comments = s.prev.Comments
			return snap, nil
		}
		comments, err := github.List[rawComment](ctx, s.c, fmt.Sprintf("%s/issues/%d/comments", base, s.ref.Number))
		if err != nil {
			return nil, err
		}
		return issueSnapshot(s.ref, *issue, comments), nil
	default: // pr
		var p rawPull
		changed, err := s.c.GetJSONChanged(ctx, fmt.Sprintf("%s/pulls/%d", base, s.ref.Number), &p)
		if err != nil {
			return nil, err
		}
		snap := pullSnapshot(s.ref, p, nil, nil, nil, nil)
		if changed || full {
			comments, err := github.List[rawComment](ctx, s.c, fmt.Sprintf("%s/issues/%d/comments", base, s.ref.Number))
			if err != nil {
				return nil, err
			}
			reviews, err := github.List[rawReview](ctx, s.c, fmt.Sprintf("%s/pulls/%d/reviews", base, s.ref.Number))
			if err != nil {
				return nil, err
			}
			rcs, err := github.List[rawReviewComment](ctx, s.c, fmt.Sprintf("%s/pulls/%d/comments", base, s.ref.Number))
			if err != nil {
				return nil, err
			}
			snap.Comments, snap.Reviews, snap.ReviewComments = convertComments(comments), convertReviews(reviews), convertReviewComments(rcs)
		} else {
			snap.Comments, snap.Reviews, snap.ReviewComments = s.prev.Comments, s.prev.Reviews, s.prev.ReviewComments
		}
		switch {
		case s.checksSettled(full, p.Head.SHA):
			snap.Checks = s.prev.Checks
		case p.Head.SHA != "":
			checks, err := s.checkRuns(ctx, p.Head.SHA)
			if err != nil {
				return nil, err
			}
			snap.Checks = convertCheckRuns(checks)
		}
		return snap, nil
	}
}

// checksSettled reports whether the check runs of sha can be taken from
// s.prev: not a full fetch, the same head, and every run completed.
func (s *itemSource) checksSettled(full bool, sha string) bool {
	return !full && s.prev != nil && sha != "" && s.prev.HeadSHA == sha && allCompleted(s.prev.Checks)
}

func (s *itemSource) checkRuns(ctx context.Context, sha string) ([]rawCheckRun, error) {
	var out []rawCheckRun
	err := s.c.Pages(ctx, fmt.Sprintf("%s/commits/%s/check-runs", s.repoPath(), sha), func(body []byte) error {
		var l rawCheckRunList
		if err := json.Unmarshal(body, &l); err != nil {
			return fmt.Errorf("decode check runs: %w", err)
		}
		out = append(out, l.CheckRuns...)
		return nil
	})
	return out, err
}

// htmlBaseFromAPI maps an API base URL to the web base URL:
// https://api.github.com -> https://github.com, https://h/api/v3 -> https://h.
func htmlBaseFromAPI(api string) string {
	switch {
	case api == "" || api == "https://api.github.com" || api == "https://api.github.com/":
		return "https://github.com"
	}
	for _, suf := range []string{"/api/v3/", "/api/v3"} {
		if len(api) > len(suf) && api[len(api)-len(suf):] == suf {
			return api[:len(api)-len(suf)]
		}
	}
	return api
}
