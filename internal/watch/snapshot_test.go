package watch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Turee/katso/internal/github"
)

// fixtureServer serves testdata files for GitHub REST paths. dir selects the
// pr_before / pr_after fixture set.
type fixtureServer struct {
	mu    sync.Mutex
	dir   string
	notif string
	hits  map[string]int
}

func (f *fixtureServer) set(dir, notif string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dir, f.notif = dir, notif
}

func (f *fixtureServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	dir, notif := f.dir, f.notif
	f.hits[r.URL.Path]++
	f.mu.Unlock()
	routes := map[string]string{
		"/repos/octo/hello/issues/12":          "issue_pr.json",
		"/repos/octo/hello/issues/7":           "issue.json",
		"/repos/octo/hello/issues/7/comments":  "pr_before/comments.json",
		"/repos/octo/hello/pulls/12":           dir + "/pull.json",
		"/repos/octo/hello/issues/12/comments": dir + "/comments.json",
		"/repos/octo/hello/pulls/12/reviews":   dir + "/reviews.json",
		"/repos/octo/hello/pulls/12/comments":  dir + "/review_comments.json",
		"/notifications":                       notif,
	}
	name, ok := routes[r.URL.Path]
	if strings.HasSuffix(r.URL.Path, "/check-runs") {
		name, ok = dir+"/check_runs.json", true
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

func TestItemSourcePollPR(t *testing.T) {
	fs := &fixtureServer{dir: "pr_before", hits: map[string]int{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	ref, _ := ParseRef("octo/hello#12", "")
	src := NewItemSource(github.New(srv.URL, "t"), ref)
	if src.Name() != "octo/hello#12" {
		t.Fatalf("name %s", src.Name())
	}
	ctx := context.Background()
	evs, err := src.Poll(ctx)
	if err != nil || evs != nil {
		t.Fatalf("baseline: %v %v", evs, err)
	}
	if evs, err := src.Poll(ctx); err != nil || len(evs) != 0 {
		t.Fatalf("unchanged: %v %v", evs, err)
	}
	fs.set("pr_after", "")
	evs, err = src.Poll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 14 || evs[0].Summary != "bob merged" || evs[len(evs)-1].Type != "checks_done" {
		t.Fatalf("got %v", types(evs))
	}
	if fs.hits["/repos/octo/hello/issues/12"] != 1 {
		t.Errorf("kind must be resolved once, got %d", fs.hits["/repos/octo/hello/issues/12"])
	}
	if fs.hits["/repos/octo/hello/commits/"+strings.Repeat("2", 40)+"/check-runs"] != 1 {
		t.Errorf("check runs of the new head sha not fetched: %v", fs.hits)
	}
}

func TestItemSourcePollIssueAndCommit(t *testing.T) {
	fs := &fixtureServer{dir: "pr_after", hits: map[string]int{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c := github.New(srv.URL, "t")
	ctx := context.Background()

	ref, _ := ParseRef("https://github.com/octo/hello/issues/7", "")
	src := NewItemSource(c, ref).(*itemSource)
	if _, err := src.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if src.prev.Kind != "issue" || src.prev.State != "closed" || src.prev.ClosedBy != "alice" || len(src.prev.Comments) != 1 {
		t.Fatalf("issue snapshot %+v", src.prev)
	}
	if _, err := src.Poll(ctx); err != nil || fs.hits["/repos/octo/hello/issues/7"] != 2 {
		t.Fatalf("issue refetch: %v hits=%d", err, fs.hits["/repos/octo/hello/issues/7"])
	}

	ref, _ = ParseRef("octo/hello@"+strings.Repeat("2", 40), "")
	csrc := NewItemSource(c, ref).(*itemSource)
	if _, err := csrc.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if csrc.prev.Kind != "commit" || len(csrc.prev.Checks) != 2 || !strings.HasPrefix(csrc.prev.URL, srv.URL+"/octo/hello/commit/") {
		t.Fatalf("commit snapshot %+v", csrc.prev)
	}

	ref, _ = ParseRef("octo/hello#404", "")
	if _, err := NewItemSource(c, ref).Poll(ctx); err == nil {
		t.Fatal("want error for missing item")
	}
}

func TestNotificationSourcePoll(t *testing.T) {
	fs := &fixtureServer{notif: "notifications.json", hits: map[string]int{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := NewNotificationSource(github.New(srv.URL, "t"), "https://github.com", "", false, time.Now())
	ctx := context.Background()
	if evs, err := src.Poll(ctx); err != nil || evs != nil {
		t.Fatalf("baseline: %v %v", evs, err)
	}
	if evs, err := src.Poll(ctx); err != nil || len(evs) != 0 {
		t.Fatalf("repeat: %v %v", evs, err)
	}
}

func TestDescribe(t *testing.T) {
	cases := []struct {
		src       Source
		group, id string
	}{
		{NewItemSource(nil, Ref{Owner: "acme", Repo: "api", Number: 12}), "item", "acme/api#12"},
		{NewItemSource(nil, Ref{Owner: "acme", Repo: "api", Number: 12, Kind: "pr"}), "pr", "acme/api#12"},
		{NewItemSource(nil, Ref{Owner: "acme", Repo: "web", Number: 40, Kind: "issue"}), "issue", "acme/web#40"},
		{NewItemSource(nil, Ref{Owner: "acme", Repo: "api", SHA: "3f2c1ab", Kind: "commit"}), "commit", "acme/api@3f2c1ab"},
		{NewNotificationSource(nil, "https://github.com", "", false, time.Time{}), "notifications", "all"},
		{NewNotificationSource(nil, "https://github.com", "acme/api", false, time.Time{}), "notifications", "acme/api"},
	}
	for _, c := range cases {
		g, id := c.src.(Describer).Describe()
		if g != c.group || id != c.id {
			t.Errorf("%s: Describe() = %q, %q; want %q, %q", c.src.Name(), g, id, c.group, c.id)
		}
	}
}
