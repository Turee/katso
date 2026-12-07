package watch

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Ref identifies a watched GitHub item: an issue or pull request (Number) or a
// commit (SHA).
type Ref struct {
	Owner, Repo string
	Number      int
	SHA         string
	Kind        string // pr, issue, commit, "" = unresolved (issue or pr)
}

// String returns "o/r#12" or "o/r@sha".
func (r Ref) String() string {
	if r.SHA != "" {
		return fmt.Sprintf("%s/%s@%s", r.Owner, r.Repo, r.SHA)
	}
	return fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Number)
}

var (
	shaRe  = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	nameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// ParseRef parses an item argument. defaultRepo ("owner/repo") is used for
// the short forms "#12", "12" and "@sha".
func ParseRef(s, defaultRepo string) (Ref, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Ref{}, fmt.Errorf("empty item")
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return parseURLRef(s)
	}
	repo := ""
	rest := s
	if i := strings.IndexAny(s, "#@"); i > 0 {
		repo, rest = s[:i], s[i:]
	} else if i < 0 && strings.Contains(s, "/") {
		return Ref{}, fmt.Errorf("invalid item %q: want o/r#N or o/r@sha", s)
	}
	if repo == "" {
		if defaultRepo == "" {
			return Ref{}, fmt.Errorf("item %q needs --repo or a git origin remote", s)
		}
		repo = defaultRepo
	}
	owner, name, err := splitRepo(repo)
	if err != nil {
		return Ref{}, fmt.Errorf("invalid item %q: %w", s, err)
	}
	ref := Ref{Owner: owner, Repo: name}
	switch {
	case strings.HasPrefix(rest, "@"):
		sha := rest[1:]
		if !shaRe.MatchString(sha) {
			return Ref{}, fmt.Errorf("invalid item %q: bad commit sha %q", s, sha)
		}
		ref.SHA, ref.Kind = strings.ToLower(sha), "commit"
	default:
		n, err := parseNumber(strings.TrimPrefix(rest, "#"))
		if err != nil {
			return Ref{}, fmt.Errorf("invalid item %q: %w", s, err)
		}
		ref.Number = n
	}
	return ref, nil
}

func parseURLRef(s string) (Ref, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return Ref{}, fmt.Errorf("invalid item URL %q", s)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 {
		return Ref{}, fmt.Errorf("unsupported item URL %q: want .../o/r/pull/N, .../o/r/issues/N or .../o/r/commit/sha", s)
	}
	owner, name, err := splitRepo(parts[0] + "/" + parts[1])
	if err != nil {
		return Ref{}, fmt.Errorf("invalid item URL %q: %w", s, err)
	}
	ref := Ref{Owner: owner, Repo: name}
	switch parts[2] {
	case "pull", "pulls":
		ref.Kind = "pr"
	case "issues":
		ref.Kind = "" // may redirect to a PR; resolved by the item source
	case "commit", "commits":
		if !shaRe.MatchString(parts[3]) {
			return Ref{}, fmt.Errorf("invalid item URL %q: bad commit sha %q", s, parts[3])
		}
		ref.SHA, ref.Kind = strings.ToLower(parts[3]), "commit"
		return ref, nil
	default:
		return Ref{}, fmt.Errorf("unsupported item URL %q: want .../o/r/pull/N, .../o/r/issues/N or .../o/r/commit/sha", s)
	}
	n, err := parseNumber(parts[3])
	if err != nil {
		return Ref{}, fmt.Errorf("invalid item URL %q: %w", s, err)
	}
	ref.Number = n
	return ref, nil
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !nameRe.MatchString(owner) || !nameRe.MatchString(name) {
		return "", "", fmt.Errorf("bad repo %q: want owner/repo", repo)
	}
	return owner, name, nil
}

func parseNumber(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("bad number %q", s)
	}
	return n, nil
}
