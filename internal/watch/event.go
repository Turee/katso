package watch

import (
	"regexp"
	"strings"
)

// Event is one thing that happened on a watched source. It is printed as one
// JSON line.
type Event struct {
	Type       string `json:"type"`           // comment, review, review_comment, commit, state, label, assign, review_request, check, checks_done, notification
	Item       string `json:"item,omitempty"` // "o/r#12" or "o/r@<sha>"
	Kind       string `json:"kind,omitempty"` // pr, issue, commit; for notifications the subject type (PullRequest, Issue, ...)
	Title      string `json:"title,omitempty"`
	URL        string `json:"url,omitempty"` // html url of the comment/review/check/item
	Actor      string `json:"actor,omitempty"`
	At         string `json:"at,omitempty"`         // RFC3339; event time if known, else observation time
	Summary    string `json:"summary"`              // one line, e.g. "bob approved", "check build: failure", "label bug added"
	Body       string `json:"body,omitempty"`       // truncated per --max-body
	State      string `json:"state,omitempty"`      // review state (APPROVED...), item state (open/closed/merged), draft transitions
	Name       string `json:"name,omitempty"`       // check name or label name
	Conclusion string `json:"conclusion,omitempty"` // check conclusion
	SHA        string `json:"sha,omitempty"`
	Path       string `json:"path,omitempty"` // review comment file
	Line       int    `json:"line,omitempty"`
	Target     string `json:"target,omitempty"` // assignee / requested reviewer login
	Reason     string `json:"reason,omitempty"` // notification reason
}

// Event types.
const (
	TypeComment       = "comment"
	TypeReview        = "review"
	TypeReviewComment = "review_comment"
	TypeCommit        = "commit"
	TypeState         = "state"
	TypeLabel         = "label"
	TypeAssign        = "assign"
	TypeReviewRequest = "review_request"
	TypeCheck         = "check"
	TypeChecksDone    = "checks_done"
	TypeNotification  = "notification"
)

// Mentions reports whether body mentions @user, using the rule
// (?i)(^|[^\w@/])@<user>([^\w-]|$). "@Turee" does not match "@Turee-bot",
// "a@Turee" or "o/@Turee".
func Mentions(body, user string) bool {
	if user == "" || body == "" {
		return false
	}
	re := regexp.MustCompile(`(?i)(^|[^\w@/])@` + regexp.QuoteMeta(user) + `([^\w-]|$)`)
	return re.MatchString(body)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return s
}
