// Package github is a minimal GitHub REST client with conditional-request
// caching, pagination and rate-limit detection.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client talks to the GitHub REST API.
type Client struct {
	BaseURL   string
	Token     string
	UserAgent string
	HTTP      *http.Client

	mu       sync.Mutex
	cache    map[string]cacheEntry
	budget   Budget
	pollWait map[string]time.Duration // X-Poll-Interval by URL path
}

// Budget is the primary ("core") rate-limit state from the latest response
// that carried it, plus how many requests this client has made that count
// against it.
type Budget struct {
	Limit     int // 0 when no response has carried the headers yet
	Remaining int
	Reset     time.Time
	// Charged counts this client's responses other than 304 Not Modified;
	// GitHub does not charge conditional requests that return 304.
	Charged int64
}

// Budget returns the latest rate-limit state.
func (c *Client) Budget() Budget {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.budget
}

// PollInterval returns the X-Poll-Interval GitHub last sent for path, or 0.
// GitHub sends it on the notifications endpoints to ask clients not to poll
// more often than that.
func (c *Client) PollInterval(path string) time.Duration {
	key := urlPath(c.resolve(path))
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pollWait[key]
}

func urlPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Path
}

// observe records the rate-limit and poll-interval headers of resp.
func (c *Client) observe(u string, resp *http.Response) {
	h := resp.Header
	c.mu.Lock()
	defer c.mu.Unlock()
	if resp.StatusCode != http.StatusNotModified {
		c.budget.Charged++
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(h.Get("X-Poll-Interval"))); err == nil && secs > 0 {
		if c.pollWait == nil {
			c.pollWait = map[string]time.Duration{}
		}
		c.pollWait[urlPath(u)] = time.Duration(secs) * time.Second
	}
	if r := strings.TrimSpace(h.Get("X-RateLimit-Resource")); r != "" && r != "core" {
		return
	}
	limit, err1 := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Limit")))
	remaining, err2 := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Remaining")))
	reset, err3 := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || limit <= 0 {
		return
	}
	c.budget.Limit, c.budget.Remaining, c.budget.Reset = limit, remaining, time.Unix(reset, 0)
}

type cacheEntry struct {
	etag         string
	lastModified string
	body         []byte
	next         string
	full         bool // body holds per_page items: see probeNext
}

// New returns a client for baseURL (see APIBase) authenticating with token.
func New(baseURL, token string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Token:     token,
		UserAgent: "katso",
		HTTP:      &http.Client{Timeout: 60 * time.Second},
		cache:     map[string]cacheEntry{},
	}
}

// HTTPError is a non-2xx/304 response.
type HTTPError struct {
	Status      int
	URL         string
	Message     string
	RateLimited bool
	RetryAt     time.Time
}

func (e *HTTPError) Error() string {
	s := fmt.Sprintf("GET %s: HTTP %d", e.URL, e.Status)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.RateLimited {
		s += " (rate limited"
		if !e.RetryAt.IsZero() {
			s += ", retry at " + e.RetryAt.Format(time.RFC3339)
		}
		s += ")"
	}
	return s
}

// IsTemporary reports whether err is worth retrying: network errors
// (including http.Client timeouts), 5xx responses and rate limiting.
// Cancellation is not temporary. A deadline error is treated as temporary
// because the client's own request timeout reports one; callers check their
// own ctx.Err() before IsTemporary to tell an expired outer deadline apart.
func IsTemporary(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.RateLimited || he.Status >= 500
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func (c *Client) resolve(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return strings.TrimRight(c.BaseURL, "/") + path
}

// GetJSON fetches path (relative to BaseURL or absolute) and decodes the
// JSON body into v.
func (c *Client) GetJSON(ctx context.Context, path string, v any) error {
	_, err := c.GetJSONChanged(ctx, path, v)
	return err
}

// GetJSONChanged is GetJSON that also reports whether the body changed
// since this client last fetched path: false when GitHub answered 304 Not
// Modified and v holds the cached body.
func (c *Client) GetJSONChanged(ctx context.Context, path string, v any) (bool, error) {
	u := c.resolve(path)
	body, _, notModified, err := c.get(ctx, u)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return false, fmt.Errorf("GET %s: decode: %w", u, err)
	}
	return !notModified, nil
}

// Pages fetches path and every following page (Link rel="next"), calling fn
// with each page body. per_page=100 is added when path lacks a per_page.
func (c *Client) Pages(ctx context.Context, path string, fn func(body []byte) error) error {
	u := withPerPage(c.resolve(path))
	for u != "" {
		body, next, _, err := c.get(ctx, u)
		if err != nil {
			return err
		}
		if err := fn(body); err != nil {
			return err
		}
		u = next
	}
	return nil
}

// List fetches all pages of path and decodes each as a JSON array of T.
func List[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var out []T
	err := c.Pages(ctx, path, func(body []byte) error {
		var page []T
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("GET %s: decode: %w", path, err)
		}
		out = append(out, page...)
		return nil
	})
	return out, err
}

func withPerPage(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if q.Has("per_page") {
		return raw
	}
	q.Set("per_page", "100")
	u.RawQuery = q.Encode()
	return u.String()
}

// get performs a conditional GET of the full URL u, returning the body, the
// next page to fetch (see probeNext) and whether it was served from the
// cache after a 304.
func (c *Client) get(ctx context.Context, u string) ([]byte, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", false, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	ua := c.UserAgent
	if ua == "" {
		ua = "katso"
	}
	req.Header.Set("User-Agent", ua)

	c.mu.Lock()
	cached, haveCached := c.cache[u]
	c.mu.Unlock()
	if haveCached {
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		if cached.lastModified != "" {
			req.Header.Set("If-Modified-Since", cached.lastModified)
		}
	}

	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()
	c.observe(u, resp)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", false, fmt.Errorf("GET %s: read body: %w", u, err)
	}

	if resp.StatusCode == http.StatusNotModified && haveCached {
		next := cached.next
		if l := resp.Header.Get("Link"); l != "" {
			next = nextLink(l)
		}
		return cached.body, probeNext(u, next, cached.full), true, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", false, newHTTPError(u, resp, body)
	}

	next := nextLink(resp.Header.Get("Link"))
	full := next == "" && pageFull(u, body)
	etag := resp.Header.Get("ETag")
	lm := resp.Header.Get("Last-Modified")
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]cacheEntry{}
	}
	if etag != "" || lm != "" {
		c.cache[u] = cacheEntry{etag: etag, lastModified: lm, body: body, next: next, full: full}
	} else {
		delete(c.cache, u)
	}
	c.mu.Unlock()
	return body, probeNext(u, next, full), false, nil
}

// probeNext returns next, or for a full page without a next link the URL of
// the page after it. When a list grows past a full last page, that page's
// body and ETag stay the same and its 304 replays the old, empty next link,
// so the new page would never be fetched. Probing the page after it costs a
// conditional request that GitHub answers with 304 until the list grows.
func probeNext(u, next string, full bool) string {
	if next != "" || !full {
		return next
	}
	pu, err := url.Parse(u)
	if err != nil {
		return ""
	}
	q := pu.Query()
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	q.Set("page", strconv.Itoa(page+1))
	pu.RawQuery = q.Encode()
	return pu.String()
}

// pageFull reports whether body holds as many items as the per_page query
// parameter of u asks for. The items are the top-level JSON array, or the
// any array-valued field of a top-level object (e.g. check_runs).
func pageFull(u string, body []byte) bool {
	pu, err := url.Parse(u)
	if err != nil {
		return false
	}
	perPage, err := strconv.Atoi(pu.Query().Get("per_page"))
	if err != nil || perPage <= 0 {
		return false
	}
	var arr []json.RawMessage
	if json.Unmarshal(body, &arr) == nil {
		return len(arr) >= perPage
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return false
	}
	for _, v := range obj {
		var a []json.RawMessage
		if json.Unmarshal(v, &a) == nil && len(a) >= perPage {
			return true
		}
	}
	return false
}

func newHTTPError(u string, resp *http.Response, body []byte) *HTTPError {
	e := &HTTPError{Status: resp.StatusCode, URL: u}
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		e.Message = m.Message
	} else {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200] + "…"
		}
		e.Message = msg
	}

	retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After"))
	remaining := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		e.RateLimited = true
	case resp.StatusCode == http.StatusForbidden && (remaining == "0" || retryAfter != ""):
		e.RateLimited = true
	}
	if e.RateLimited {
		if secs, err := strconv.Atoi(retryAfter); err == nil && secs >= 0 {
			e.RetryAt = time.Now().Add(time.Duration(secs) * time.Second)
		} else if t, err := http.ParseTime(retryAfter); retryAfter != "" && err == nil {
			e.RetryAt = t
		} else if reset, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && reset > 0 {
			e.RetryAt = time.Unix(reset, 0)
		}
	}
	return e
}

var linkRe = regexp.MustCompile(`<([^>]*)>\s*((?:;\s*[^;,]*)*)`)

// nextLink extracts the rel="next" URL from a Link header.
func nextLink(h string) string {
	if h == "" {
		return ""
	}
	for _, m := range linkRe.FindAllStringSubmatch(h, -1) {
		for _, p := range strings.Split(m[2], ";") {
			p = strings.TrimSpace(p)
			k, v, ok := strings.Cut(p, "=")
			if !ok || strings.TrimSpace(strings.ToLower(k)) != "rel" {
				continue
			}
			for _, r := range strings.Fields(strings.Trim(strings.TrimSpace(v), `"`)) {
				if r == "next" {
					return m[1]
				}
			}
		}
	}
	return ""
}
