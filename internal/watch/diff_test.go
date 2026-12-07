package watch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const testNowS = "2026-12-07T12:00:00Z"

func loadJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func loadPR(t *testing.T, dir string) *Snapshot {
	t.Helper()
	var (
		p        rawPull
		comments []rawComment
		reviews  []rawReview
		rcs      []rawReviewComment
		checks   rawCheckRunList
	)
	loadJSON(t, dir+"/pull.json", &p)
	loadJSON(t, dir+"/comments.json", &comments)
	loadJSON(t, dir+"/reviews.json", &reviews)
	loadJSON(t, dir+"/review_comments.json", &rcs)
	loadJSON(t, dir+"/check_runs.json", &checks)
	ref, _ := ParseRef("octo/hello#12", "")
	return pullSnapshot(ref, p, comments, reviews, rcs, checks.CheckRuns)
}

func TestPullSnapshotFromFixtures(t *testing.T) {
	s := loadPR(t, "pr_before")
	if s.Item != "octo/hello#12" || s.Kind != "pr" || s.State != "open" || !s.Draft || s.HeadSHA != strings.Repeat("1", 40) {
		t.Fatalf("bad snapshot %+v", s)
	}
	if !reflect.DeepEqual(s.Labels, []string{"enhancement", "needs-review"}) || !reflect.DeepEqual(s.RequestedReviewers, []string{"bob"}) {
		t.Fatalf("labels/reviewers %v %v", s.Labels, s.RequestedReviewers)
	}
	if len(s.Checks) != 2 || s.Checks[1].Conclusion != "" || s.Checks[1].Status != "in_progress" {
		t.Fatalf("checks %+v", s.Checks)
	}
	a := loadPR(t, "pr_after")
	if a.State != "merged" || a.MergedBy != "bob" || a.ReviewComments[1].Line != 42 {
		t.Fatalf("after %+v", a)
	}
}

func TestDiffFixtures(t *testing.T) {
	old, cur := loadPR(t, "pr_before"), loadPR(t, "pr_after")
	evs := Diff(old, cur, testNow)
	var got []string
	for _, e := range evs {
		got = append(got, e.Type+"|"+e.Summary)
	}
	want := []string{
		"state|bob merged",
		"state|ready for review",
		"commit|new head commit 2222222",
		"label|label bug added",
		"label|label needs-review removed",
		"assign|Turee assigned",
		"review_request|review requested from dave",
		"comment|bob commented",
		"review|Turee reviewed",
		"review|bob approved",
		"review_comment|bob commented on retry.go:42",
		"check|check build: success",
		"check|check test: failure",
		"checks_done|all 2 checks completed: 1 failure, 1 success",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range evs {
		if e.Item != "octo/hello#12" || e.Kind != "pr" || e.Title != "Add retry to fetcher" || e.URL == "" || e.At == "" {
			t.Errorf("missing base fields: %+v", e)
		}
	}
	byType := func(typ string, i int) Event {
		n := 0
		for _, e := range evs {
			if e.Type == typ {
				if n == i {
					return e
				}
				n++
			}
		}
		t.Fatalf("no %s #%d", typ, i)
		return Event{}
	}
	if e := byType("state", 0); e.State != "merged" || e.Actor != "bob" || e.At != "2026-12-01T12:00:00Z" {
		t.Errorf("merged %+v", e)
	}
	if e := byType("state", 1); e.State != "ready_for_review" || e.At != testNowS {
		t.Errorf("draft %+v", e)
	}
	if e := byType("commit", 0); e.SHA != strings.Repeat("2", 40) {
		t.Errorf("commit %+v", e)
	}
	if e := byType("label", 0); e.Name != "bug" {
		t.Errorf("label %+v", e)
	}
	if e := byType("assign", 0); e.Target != "Turee" {
		t.Errorf("assign %+v", e)
	}
	if e := byType("review_request", 0); e.Target != "dave" {
		t.Errorf("review_request %+v", e)
	}
	if e := byType("comment", 0); e.Actor != "bob" || e.Body != "@Turee can you take a look?" ||
		e.URL != "https://github.com/octo/hello/pull/12#issuecomment-5002" || e.At != "2026-12-01T11:00:00Z" {
		t.Errorf("comment %+v", e)
	}
	if e := byType("review", 1); e.State != "APPROVED" || e.Body != "LGTM" || e.Actor != "bob" ||
		e.URL != "https://github.com/octo/hello/pull/12#pullrequestreview-7003" {
		t.Errorf("review %+v", e)
	}
	if e := byType("review_comment", 0); e.Path != "retry.go" || e.Line != 42 || e.Actor != "bob" || e.Body != "Consider jitter here." {
		t.Errorf("review_comment %+v", e)
	}
	if e := byType("check", 1); e.Name != "test" || e.Conclusion != "failure" || e.SHA != strings.Repeat("2", 40) ||
		e.URL != "https://github.com/octo/hello/runs/4002" || e.At != "2026-12-01T11:06:00Z" {
		t.Errorf("check %+v", e)
	}
	if e := byType("checks_done", 0); e.Conclusion != "failure" || e.SHA != strings.Repeat("2", 40) {
		t.Errorf("checks_done %+v", e)
	}
	if Diff(cur, cur, testNow) != nil {
		t.Error("identical snapshots must yield no events")
	}
	if Diff(nil, cur, testNow) != nil {
		t.Error("nil old must yield no events")
	}
}

func TestDiffIssueFixture(t *testing.T) {
	var i rawIssue
	loadJSON(t, "issue.json", &i)
	if i.isPR() {
		t.Fatal("issue.json is not a PR")
	}
	var pr rawIssue
	loadJSON(t, "issue_pr.json", &pr)
	if !pr.isPR() {
		t.Fatal("issue_pr.json is a PR")
	}
	ref, _ := ParseRef("octo/hello#7", "")
	cur := issueSnapshot(ref, i, nil)
	old := *cur
	old.State, old.ClosedBy, old.ClosedAt = "open", "", ""
	evs := Diff(&old, cur, testNow)
	if len(evs) != 1 || evs[0].Type != "state" || evs[0].State != "closed" || evs[0].Actor != "alice" ||
		evs[0].Summary != "alice closed" || evs[0].Kind != "issue" || evs[0].At != "2026-12-02T09:00:00Z" {
		t.Fatalf("got %+v", evs)
	}
	evs = Diff(cur, &old, testNow)
	if len(evs) != 1 || evs[0].State != "open" || evs[0].Summary != "reopened" || evs[0].At != testNowS {
		t.Fatalf("reopen got %+v", evs)
	}
}

func TestDiffDraftAndClose(t *testing.T) {
	old := &Snapshot{Kind: "pr", State: "open"}
	cur := &Snapshot{Kind: "pr", State: "closed", Draft: true}
	evs := Diff(old, cur, testNow)
	if len(evs) != 2 || evs[0].State != "closed" || evs[0].Summary != "closed" || evs[1].State != "converted_to_draft" {
		t.Fatalf("got %+v", evs)
	}
}

func TestDiffAssignAndRequestOnlyNew(t *testing.T) {
	old := &Snapshot{Assignees: []string{"a"}, RequestedReviewers: []string{"b", "c"}}
	cur := &Snapshot{Assignees: []string{"a", "x"}, RequestedReviewers: []string{"c"}}
	evs := Diff(old, cur, testNow)
	if len(evs) != 1 || evs[0].Type != "assign" || evs[0].Target != "x" {
		t.Fatalf("got %+v", evs)
	}
}

func TestDiffPendingReview(t *testing.T) {
	old := &Snapshot{Reviews: []Review{{ID: 1, State: "PENDING", Author: "me"}}}
	still := &Snapshot{Reviews: []Review{{ID: 1, State: "PENDING", Author: "me"}, {ID: 2, State: "PENDING", Author: "x"}}}
	if evs := Diff(old, still, testNow); len(evs) != 0 {
		t.Fatalf("pending reviews must be skipped, got %+v", evs)
	}
	submitted := &Snapshot{Reviews: []Review{{ID: 1, State: "CHANGES_REQUESTED", Author: "me"}}}
	evs := Diff(still, submitted, testNow)
	if len(evs) != 1 || evs[0].Type != "review" || evs[0].Summary != "me requested changes" || evs[0].State != "CHANGES_REQUESTED" {
		t.Fatalf("submitted pending review must be emitted, got %+v", evs)
	}
}

func run(id int64, name, status, conclusion string) CheckRun {
	return CheckRun{ID: id, Name: name, Status: status, Conclusion: conclusion}
}

func TestDiffChecks(t *testing.T) {
	s0 := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "queued", ""), run(2, "test", "in_progress", "")}}
	s1 := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "completed", "success"), run(2, "test", "in_progress", "")}}
	evs := Diff(s0, s1, testNow)
	if !reflect.DeepEqual(types(evs), []string{"check"}) || evs[0].Name != "build" || evs[0].Summary != "check build: success" || evs[0].At != testNowS {
		t.Fatalf("s0->s1 %+v", evs)
	}
	s2 := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "completed", "success"), run(2, "test", "completed", "timed_out"), run(3, "lint", "completed", "success")}}
	evs = Diff(s1, s2, testNow)
	if !reflect.DeepEqual(types(evs), []string{"check", "check", "checks_done"}) {
		t.Fatalf("s1->s2 %v", types(evs))
	}
	if d := evs[2]; d.Summary != "all 3 checks completed: 2 success, 1 timed_out" || d.Conclusion != "failure" || d.SHA != "aaa" {
		t.Fatalf("checks_done %+v", d)
	}
	// still all done for the same sha: no repeat
	if evs := Diff(s2, s2, testNow); len(evs) != 0 {
		t.Fatalf("repeat %+v", evs)
	}
	// re-run: a check goes back to queued, then completes again -> emitted again
	s3 := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "completed", "success"), run(2, "test", "completed", "timed_out"), run(3, "lint", "completed", "success"), run(4, "test", "queued", "")}}
	if evs := Diff(s2, s3, testNow); len(evs) != 0 {
		t.Fatalf("s2->s3 %+v", evs)
	}
	s4 := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "completed", "success"), run(2, "test", "completed", "timed_out"), run(3, "lint", "completed", "success"), run(4, "test", "completed", "success")}}
	if evs := Diff(s3, s4, testNow); !reflect.DeepEqual(types(evs), []string{"check", "checks_done"}) {
		t.Fatalf("s3->s4 %v", types(evs))
	}
	// no runs: no checks_done
	if evs := Diff(&Snapshot{HeadSHA: "aaa"}, &Snapshot{HeadSHA: "aaa"}, testNow); len(evs) != 0 {
		t.Fatalf("empty %+v", evs)
	}
}

func TestDiffNewHeadResetsChecks(t *testing.T) {
	// all done on old sha; new sha with the same run ids completed must still emit
	old := &Snapshot{HeadSHA: "aaa", Checks: []CheckRun{run(1, "build", "completed", "success")}}
	cur := &Snapshot{HeadSHA: "bbb", Checks: []CheckRun{run(1, "build", "completed", "success")}}
	evs := Diff(old, cur, testNow)
	if !reflect.DeepEqual(types(evs), []string{"commit", "check", "checks_done"}) {
		t.Fatalf("got %v", types(evs))
	}
	if evs[0].SHA != "bbb" || evs[2].Summary != "1 check completed: 1 success" || evs[2].Conclusion != "success" {
		t.Fatalf("got %+v", evs)
	}
	// new sha with nothing completed yet: only the commit event
	cur2 := &Snapshot{HeadSHA: "bbb", Checks: []CheckRun{run(9, "build", "queued", "")}}
	if evs := Diff(old, cur2, testNow); !reflect.DeepEqual(types(evs), []string{"commit"}) {
		t.Fatalf("got %v", types(evs))
	}
}

func TestChecksSummaryConclusion(t *testing.T) {
	for _, c := range []string{"failure", "timed_out", "cancelled", "action_required"} {
		_, got := checksSummary([]CheckRun{run(1, "a", "completed", "success"), run(2, "b", "completed", c)})
		if got != "failure" {
			t.Errorf("%s -> %s", c, got)
		}
	}
	for _, c := range []string{"success", "neutral", "skipped"} {
		if _, got := checksSummary([]CheckRun{run(1, "a", "completed", c)}); got != "success" {
			t.Errorf("%s -> %s", c, got)
		}
	}
	s, _ := checksSummary([]CheckRun{
		run(1, "a", "completed", "success"), run(2, "b", "completed", "success"), run(3, "c", "completed", "success"),
		run(4, "d", "completed", "success"), run(5, "e", "completed", "success"), run(6, "f", "completed", "failure"),
	})
	if s != "all 6 checks completed: 5 success, 1 failure" {
		t.Errorf("summary %q", s)
	}
}

func TestCommitSnapshot(t *testing.T) {
	var checks rawCheckRunList
	loadJSON(t, "pr_after/check_runs.json", &checks)
	ref, _ := ParseRef("octo/hello@"+strings.Repeat("2", 40), "")
	cur := commitSnapshot(ref, "https://github.com/octo/hello/commit/"+strings.Repeat("2", 40), checks.CheckRuns)
	old := commitSnapshot(ref, cur.URL, nil)
	evs := Diff(old, cur, testNow)
	if !reflect.DeepEqual(types(evs), []string{"check", "check", "checks_done"}) {
		t.Fatalf("got %v", types(evs))
	}
	if evs[0].Item != ref.String() || evs[0].Kind != "commit" {
		t.Fatalf("got %+v", evs[0])
	}
}

func TestHTMLBaseFromAPI(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.github.com":          "https://github.com",
		"https://ghe.example.com/api/v3":  "https://ghe.example.com",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com",
	} {
		if got := htmlBaseFromAPI(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}
