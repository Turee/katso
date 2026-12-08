package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAPIBase(t *testing.T) {
	cases := map[string]string{
		"github.com":      "https://api.github.com",
		"":                "https://api.github.com",
		"ghe.example.com": "https://ghe.example.com/api/v3",
		"GitHub.com":      "https://api.github.com",
	}
	for in, want := range cases {
		if got := APIBase(in); got != want {
			t.Errorf("APIBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHeadersAndGetJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("api version = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "katso" {
			t.Errorf("User-Agent = %q", got)
		}
		if r.URL.Path != "/repos/o/r/issues/1" {
			t.Errorf("path = %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"number":1,"title":"hi"}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	var v struct {
		Number int
		Title  string
	}
	if err := c.GetJSON(context.Background(), "/repos/o/r/issues/1", &v); err != nil {
		t.Fatal(err)
	}
	if v.Number != 1 || v.Title != "hi" {
		t.Fatalf("got %+v", v)
	}
	// absolute URL works too
	if err := c.GetJSON(context.Background(), srv.URL+"/repos/o/r/issues/1", &v); err != nil {
		t.Fatal(err)
	}
}

func TestConditionalRequests(t *testing.T) {
	var calls, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			if r.Header.Get("If-Modified-Since") != "Mon, 01 Jan 2024 00:00:00 GMT" {
				t.Errorf("If-Modified-Since = %q", r.Header.Get("If-Modified-Since"))
			}
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
		fmt.Fprint(w, `{"n":7}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	for i := 0; i < 3; i++ {
		var v struct{ N int }
		if err := c.GetJSON(context.Background(), "/x", &v); err != nil {
			t.Fatal(err)
		}
		if v.N != 7 {
			t.Fatalf("round %d: n = %d", i, v.N)
		}
	}
	if calls.Load() != 3 || notModified.Load() != 2 {
		t.Fatalf("calls=%d notModified=%d", calls.Load(), notModified.Load())
	}
}

func TestPaginationAndCachedNext(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("missing per_page=100: %s", r.URL.String())
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		etag := fmt.Sprintf(`"p%d"`, page)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		if page < 3 {
			w.Header().Set("Link", fmt.Sprintf(`<%s/items?per_page=100&page=%d>; rel="next", <%s/items?per_page=100&page=3>; rel="last"`, srv.URL, page+1, srv.URL))
		}
		fmt.Fprintf(w, `[{"id":%d},{"id":%d}]`, page*10, page*10+1)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	type item struct{ ID int }
	for round := 0; round < 2; round++ {
		got, err := List[item](context.Background(), c, "/items")
		if err != nil {
			t.Fatal(err)
		}
		want := []int{10, 11, 20, 21, 30, 31}
		if len(got) != len(want) {
			t.Fatalf("round %d: got %v", round, got)
		}
		for i := range want {
			if got[i].ID != want[i] {
				t.Fatalf("round %d: got %v", round, got)
			}
		}
	}
}

func TestPerPageNotDuplicated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.URL.Query()["per_page"]; len(v) != 1 || v[0] != "50" {
			t.Errorf("per_page = %v", v)
		}
		if r.URL.Query().Get("state") != "all" {
			t.Errorf("lost query: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	if _, err := List[int](context.Background(), c, "/items?state=all&per_page=50"); err != nil {
		t.Fatal(err)
	}
}

func TestNextLink(t *testing.T) {
	cases := map[string]string{
		``: ``,
		`<https://a/x?page=2>; rel="next", <https://a/x?page=5>; rel="last"`: `https://a/x?page=2`,
		`<https://a/x?page=1>; rel="prev", <https://a/x?page=3>; rel="next"`: `https://a/x?page=3`,
		`<https://a/x?page=1>; rel="first"`:                                  ``,
	}
	for in, want := range cases {
		if got := nextLink(in); got != want {
			t.Errorf("nextLink(%q) = %q, want %q", in, got, want)
		}
	}
}

func errFrom(t *testing.T, h http.HandlerFunc) error {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	var v any
	err := New(srv.URL, "tok").GetJSON(context.Background(), "/x", &v)
	if err == nil {
		t.Fatal("expected error")
	}
	return err
}

func asHTTP(t *testing.T, err error) *HTTPError {
	t.Helper()
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("not an HTTPError: %v", err)
	}
	return he
}

func TestRateLimit403Reset(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).Unix()
	err := errFrom(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	})
	he := asHTTP(t, err)
	if !he.RateLimited || he.RetryAt.Unix() != reset || he.Message != "API rate limit exceeded" || he.Status != 403 {
		t.Fatalf("got %+v", he)
	}
	if !IsTemporary(err) {
		t.Fatal("rate limit should be temporary")
	}
}

func TestRateLimitRetryAfter(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		before := time.Now()
		err := errFrom(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"secondary rate limit"}`)
		})
		he := asHTTP(t, err)
		if !he.RateLimited {
			t.Fatalf("%d: not rate limited", status)
		}
		d := he.RetryAt.Sub(before)
		if d < 59*time.Second || d > 62*time.Second {
			t.Fatalf("%d: RetryAt in %v", status, d)
		}
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		status    int
		header    map[string]string
		temporary bool
	}{
		{401, nil, false},
		{403, map[string]string{"X-RateLimit-Remaining": "42"}, false},
		{404, nil, false},
		{422, nil, false},
		{500, nil, true},
		{502, nil, true},
		{429, nil, true},
	}
	for _, tc := range cases {
		err := errFrom(t, func(w http.ResponseWriter, r *http.Request) {
			for k, v := range tc.header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, `{"message":"boom"}`)
		})
		he := asHTTP(t, err)
		if he.Status != tc.status || he.Message != "boom" {
			t.Errorf("%d: got %+v", tc.status, he)
		}
		if IsTemporary(err) != tc.temporary {
			t.Errorf("%d: IsTemporary = %v", tc.status, !tc.temporary)
		}
		if he.RateLimited != (tc.status == 429) {
			t.Errorf("%d: RateLimited = %v", tc.status, he.RateLimited)
		}
	}
}

func TestNetworkErrorTemporary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	u := srv.URL
	srv.Close()
	var v any
	err := New(u, "tok").GetJSON(context.Background(), "/x", &v)
	if err == nil || !IsTemporary(err) {
		t.Fatalf("expected temporary network error, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = New(u, "tok").GetJSON(ctx, "/x", &v)
	if err == nil || IsTemporary(err) {
		t.Fatalf("canceled context should not be temporary: %v", err)
	}
	if IsTemporary(nil) {
		t.Fatal("nil is not temporary")
	}
}

func TestClientTimeoutTemporary(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(block)
	c := New(srv.URL, "tok")
	c.HTTP = &http.Client{Timeout: 50 * time.Millisecond}
	var v any
	err := c.GetJSON(context.Background(), "/x", &v)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !IsTemporary(err) {
		t.Fatalf("http.Client timeout should be temporary: %v", err)
	}
}

// A list of exactly per_page items that grows by one: page 1 is unchanged and
// answers 304, but page 2 must still be fetched.
func TestFullLastPageNotTrustedOn304(t *testing.T) {
	var srv *httptest.Server
	total := 100
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		etag := fmt.Sprintf(`"p%d-%d"`, page, min(total-(page-1)*100, 100))
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		if total > page*100 {
			w.Header().Set("Link", fmt.Sprintf(`<%s/items?per_page=100&page=%d>; rel="next"`, srv.URL, page+1))
		}
		var ids []string
		for i := (page-1)*100 + 1; i <= min(total, page*100); i++ {
			ids = append(ids, fmt.Sprintf(`{"id":%d}`, i))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(ids, ","))
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	type item struct{ ID int }
	got, err := List[item](context.Background(), c, "/items")
	if err != nil || len(got) != 100 {
		t.Fatalf("baseline: %d items, %v", len(got), err)
	}
	total = 101
	got, err = List[item](context.Background(), c, "/items")
	if err != nil || len(got) != 101 {
		t.Fatalf("after growth: %d items, %v", len(got), err)
	}
}

// A 304 carrying a Link header overrides the cached next link.
func Test304UsesItsOwnLink(t *testing.T) {
	var srv *httptest.Server
	grown := false
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page == "2" {
			fmt.Fprint(w, `[{"id":2}]`)
			return
		}
		if r.Header.Get("If-None-Match") == `"a"` {
			if grown {
				w.Header().Set("Link", fmt.Sprintf(`<%s/items?per_page=100&page=2>; rel="next"`, srv.URL))
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"a"`)
		fmt.Fprint(w, `[{"id":1}]`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	type item struct{ ID int }
	if got, _ := List[item](context.Background(), c, "/items"); len(got) != 1 {
		t.Fatalf("baseline: %v", got)
	}
	grown = true
	if got, _ := List[item](context.Background(), c, "/items"); len(got) != 2 {
		t.Fatalf("after 304 with Link: %v", got)
	}
}

func TestPageFull(t *testing.T) {
	two := `[{"id":1},{"id":2}]`
	cases := []struct {
		u, body string
		want    bool
	}{
		{"https://x/a?per_page=2", two, true},
		{"https://x/a?per_page=3", two, false},
		{"https://x/a", two, false},
		{"https://x/a?per_page=2", `{"total_count":2,"check_runs":` + two + `}`, true},
		{"https://x/a?per_page=3", `{"total_count":2,"check_runs":` + two + `}`, false},
		{"https://x/a?per_page=2", `{"id":1}`, false},
	}
	for _, tc := range cases {
		if got := pageFull(tc.u, []byte(tc.body)); got != tc.want {
			t.Errorf("pageFull(%s, %s) = %v", tc.u, tc.body, got)
		}
	}
}

func TestBudgetAndPollInterval(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Unix()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(4999-int(n.Load())))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-Poll-Interval", "60")
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		n.Add(1)
		w.Header().Set("ETag", `"v1"`)
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	if b := c.Budget(); b.Limit != 0 || b.Charged != 0 {
		t.Fatalf("initial budget = %+v", b)
	}
	for range 2 {
		if _, err := List[struct{}](context.Background(), c, "/notifications?participating=true"); err != nil {
			t.Fatal(err)
		}
	}
	b := c.Budget()
	if b.Limit != 5000 || b.Remaining != 4998 || b.Reset.Unix() != reset {
		t.Fatalf("budget = %+v", b)
	}
	if b.Charged != 1 {
		t.Fatalf("charged = %d, want 1 (the 304 is free)", b.Charged)
	}
	if got := c.PollInterval("/notifications?all=true"); got != time.Minute {
		t.Fatalf("PollInterval = %v", got)
	}
	if got := c.PollInterval("/repos/o/r/notifications"); got != 0 {
		t.Fatalf("PollInterval of another path = %v", got)
	}
}

func TestBudgetIgnoresOtherResources(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "30")
		w.Header().Set("X-RateLimit-Remaining", "1")
		w.Header().Set("X-RateLimit-Reset", "1")
		w.Header().Set("X-RateLimit-Resource", "search")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	var v struct{}
	if err := c.GetJSON(context.Background(), "/search/issues", &v); err != nil {
		t.Fatal(err)
	}
	if b := c.Budget(); b.Limit != 0 || b.Charged != 1 {
		t.Fatalf("budget = %+v", b)
	}
}

// A full last page is cached like any other: an unchanged list of exactly
// per_page items costs only 304s, page 1 and the probe of page 2.
func TestFullLastPageIsCached(t *testing.T) {
	var hits [3]atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		hits[min(page, 2)].Add(1)
		etag := fmt.Sprintf(`"p%d"`, page)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		if page > 1 {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `[{"id":1},{"id":2}]`)
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	type item struct{ ID int }
	for range 3 {
		got, err := List[item](context.Background(), c, "/items?per_page=2")
		if err != nil || len(got) != 2 {
			t.Fatalf("%d items, %v", len(got), err)
		}
	}
	if hits[1].Load() != 3 || hits[2].Load() != 3 {
		t.Fatalf("hits page1=%d page2=%d", hits[1].Load(), hits[2].Load())
	}
	if b := c.Budget(); b.Charged != 2 {
		t.Fatalf("charged %d requests, want 2 (only the first round's)", b.Charged)
	}
}
