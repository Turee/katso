package watch

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Diff returns the events that turn old into new. It is pure: now is used as
// the event time when the API does not give one. A nil old returns nil.
func Diff(old, new *Snapshot, now time.Time) []Event {
	if old == nil || new == nil {
		return nil
	}
	nowS := now.UTC().Format(time.RFC3339)
	base := Event{Item: new.Item, Kind: new.Kind, Title: new.Title, URL: new.URL, At: nowS}
	var evs []Event
	add := func(ev Event) { evs = append(evs, ev) }

	// state
	if old.State != new.State && new.State != "" {
		ev := base
		ev.Type, ev.State = TypeState, new.State
		switch new.State {
		case "merged":
			ev.Actor = new.MergedBy
			ev.At = orDefault(new.MergedAt, nowS)
		case "closed":
			ev.Actor = new.ClosedBy
			ev.At = orDefault(new.ClosedAt, nowS)
		}
		verb := new.State
		if new.State == "open" && old.State != "" {
			verb = "reopened"
		}
		ev.Summary = withActor(ev.Actor, verb)
		add(ev)
	}
	if old.Draft != new.Draft {
		ev := base
		ev.Type = TypeState
		if new.Draft {
			ev.State, ev.Summary = "converted_to_draft", "converted to draft"
		} else {
			ev.State, ev.Summary = "ready_for_review", "ready for review"
		}
		add(ev)
	}

	// commit
	shaChanged := old.HeadSHA != new.HeadSHA
	if shaChanged && new.HeadSHA != "" && old.HeadSHA != "" {
		ev := base
		ev.Type, ev.SHA = TypeCommit, new.HeadSHA
		ev.Summary = "new head commit " + shortSHA(new.HeadSHA)
		add(ev)
	}

	// labels
	for _, l := range added(old.Labels, new.Labels) {
		ev := base
		ev.Type, ev.Name, ev.State = TypeLabel, l, "added"
		ev.Summary = fmt.Sprintf("label %s added", l)
		add(ev)
	}
	for _, l := range added(new.Labels, old.Labels) {
		ev := base
		ev.Type, ev.Name, ev.State = TypeLabel, l, "removed"
		ev.Summary = fmt.Sprintf("label %s removed", l)
		add(ev)
	}

	// assign, review_request
	for _, u := range added(old.Assignees, new.Assignees) {
		ev := base
		ev.Type, ev.Target = TypeAssign, u
		ev.Summary = fmt.Sprintf("%s assigned", u)
		add(ev)
	}
	for _, u := range added(old.RequestedReviewers, new.RequestedReviewers) {
		ev := base
		ev.Type, ev.Target = TypeReviewRequest, u
		ev.Summary = fmt.Sprintf("review requested from %s", u)
		add(ev)
	}

	// comments
	seen := map[int64]bool{}
	for _, c := range old.Comments {
		seen[c.ID] = true
	}
	for _, c := range new.Comments {
		if seen[c.ID] {
			continue
		}
		ev := base
		ev.Type, ev.Actor, ev.Body, ev.URL = TypeComment, c.Author, c.Body, orDefault(c.URL, base.URL)
		ev.At = orDefault(c.CreatedAt, nowS)
		ev.Summary = withActor(c.Author, "commented")
		add(ev)
	}

	// reviews (pending ones are neither seen nor emitted)
	seen = map[int64]bool{}
	for _, r := range old.Reviews {
		if r.State != "PENDING" {
			seen[r.ID] = true
		}
	}
	for _, r := range new.Reviews {
		if r.State == "PENDING" || seen[r.ID] {
			continue
		}
		ev := base
		ev.Type, ev.Actor, ev.Body, ev.State = TypeReview, r.Author, r.Body, r.State
		ev.URL, ev.SHA = orDefault(r.URL, base.URL), r.CommitID
		ev.At = orDefault(r.SubmittedAt, nowS)
		ev.Summary = withActor(r.Author, reviewVerb(r.State))
		add(ev)
	}

	// review comments
	seen = map[int64]bool{}
	for _, c := range old.ReviewComments {
		seen[c.ID] = true
	}
	for _, c := range new.ReviewComments {
		if seen[c.ID] {
			continue
		}
		ev := base
		ev.Type, ev.Actor, ev.Body, ev.URL = TypeReviewComment, c.Author, c.Body, orDefault(c.URL, base.URL)
		ev.Path, ev.Line, ev.SHA = c.Path, c.Line, c.CommitID
		ev.At = orDefault(c.CreatedAt, nowS)
		where := c.Path
		if c.Line > 0 {
			where = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		ev.Summary = withActor(c.Author, "commented on "+where)
		add(ev)
	}

	// checks: a new head sha starts from an empty baseline
	oldChecks := old.Checks
	if shaChanged {
		oldChecks = nil
	}
	wasDone := map[int64]bool{}
	for _, c := range oldChecks {
		if c.Status == "completed" {
			wasDone[c.ID] = true
		}
	}
	for _, c := range new.Checks {
		if c.Status != "completed" || wasDone[c.ID] {
			continue
		}
		ev := base
		ev.Type, ev.Name, ev.Conclusion, ev.SHA = TypeCheck, c.Name, c.Conclusion, new.HeadSHA
		ev.URL = orDefault(c.URL, base.URL)
		ev.At = orDefault(c.CompletedAt, nowS)
		ev.Summary = fmt.Sprintf("check %s: %s", c.Name, orDefault(c.Conclusion, "completed"))
		add(ev)
	}
	if allCompleted(new.Checks) && !allCompleted(oldChecks) {
		ev := base
		ev.Type, ev.SHA = TypeChecksDone, new.HeadSHA
		ev.Summary, ev.Conclusion = checksSummary(new.Checks)
		add(ev)
	}
	return evs
}

func allCompleted(cs []CheckRun) bool {
	if len(cs) == 0 {
		return false
	}
	for _, c := range cs {
		if c.Status != "completed" {
			return false
		}
	}
	return true
}

var failingConclusions = map[string]bool{
	"failure": true, "timed_out": true, "cancelled": true, "action_required": true, "startup_failure": true,
}

// checksSummary returns e.g. "all 6 checks completed: 5 success, 1 failure"
// and the overall conclusion (failure or success).
func checksSummary(cs []CheckRun) (string, string) {
	counts := map[string]int{}
	conclusion := "success"
	for _, c := range cs {
		k := orDefault(c.Conclusion, "none")
		counts[k]++
		if failingConclusions[c.Conclusion] {
			conclusion = "failure"
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", counts[k], k)
	}
	head := fmt.Sprintf("all %d checks completed", len(cs))
	if len(cs) == 1 {
		head = "1 check completed"
	}
	return head + ": " + strings.Join(parts, ", "), conclusion
}

func reviewVerb(state string) string {
	switch state {
	case "APPROVED":
		return "approved"
	case "CHANGES_REQUESTED":
		return "requested changes"
	case "COMMENTED":
		return "reviewed"
	case "DISMISSED":
		return "review dismissed"
	}
	return "reviewed (" + strings.ToLower(state) + ")"
}

// added returns the elements of b not in a, in b's order.
func added(a, b []string) []string {
	in := map[string]bool{}
	for _, s := range a {
		in[s] = true
	}
	var out []string
	for _, s := range b {
		if !in[s] {
			out = append(out, s)
			in[s] = true
		}
	}
	return out
}

func withActor(actor, verb string) string {
	if actor == "" {
		return verb
	}
	return actor + " " + verb
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
