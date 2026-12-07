package watch

import (
	"reflect"
	"testing"
)

func TestMentions(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		{"@Turee", true},
		{"hi @Turee, look", true},
		{"hi @turee.", true},
		{"(@TUREE)", true},
		{"line1\n@Turee please", true},
		{"@Turee-bot", false},
		{"hi @Turee-bot please", false},
		{"@Tureex", false},
		{"@Turee_x", false},
		{"mail me at a@Turee", false},
		{"@@Turee", false},
		{"org/@Turee", false},
		{"Turee", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := Mentions(tt.body, "Turee"); got != tt.want {
			t.Errorf("Mentions(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
	if Mentions("@a.b", "a.b") != true || Mentions("@axb", "a.b") {
		t.Error("user must be matched literally")
	}
}

func TestParseEventList(t *testing.T) {
	m, err := ParseEventList("")
	if err != nil || m != nil {
		t.Fatalf("empty = %v, %v; want nil, nil", m, err)
	}
	m, err = ParseEventList(" comment, Review ,check,,")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"comment": true, "review": true, "check": true}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %v, want %v", m, want)
	}
	all := "comment,review,review_comment,commit,state,label,assign,review_request,check,checks_done,notification"
	if _, err := ParseEventList(all); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseEventList("comment,bogus"); err == nil {
		t.Fatal("want error for unknown event")
	}
}

func types(evs []Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func TestFilterEvents(t *testing.T) {
	evs := []Event{{Type: "comment"}, {Type: "check"}, {Type: "checks_done"}, {Type: "review"}, {Type: "notification"}}
	if got := (Filter{}).Apply(evs); len(got) != len(evs) {
		t.Fatalf("nil Events must keep all, got %v", types(got))
	}
	m, _ := ParseEventList("check,notification")
	got := types(Filter{Events: m}.Apply(evs))
	want := []string{"check", "checks_done", "notification"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	m, _ = ParseEventList("comment")
	if got := types(Filter{Events: m}.Apply(evs)); !reflect.DeepEqual(got, []string{"comment"}) {
		t.Fatalf("got %v", got)
	}
}

func TestFilterExcludeSelf(t *testing.T) {
	evs := []Event{
		{Type: "comment", Actor: "turee"},
		{Type: "comment", Actor: "bob"},
		{Type: "state"},
		{Type: "assign", Target: "Turee"},
	}
	got := Filter{User: "Turee", ExcludeSelf: true}.Apply(evs)
	if len(got) != 3 || got[0].Actor != "bob" {
		t.Fatalf("got %+v", got)
	}
	if got := (Filter{User: "Turee"}).Apply(evs); len(got) != 4 {
		t.Fatalf("ExcludeSelf off must keep all, got %d", len(got))
	}
}

func TestFilterMentionsOnly(t *testing.T) {
	evs := []Event{
		{Type: "comment", Body: "hey @turee"},                 // keep
		{Type: "comment", Body: "hey @Turee-bot"},             // drop
		{Type: "review", Body: "no mention"},                  // drop
		{Type: "review_comment", Body: "cc @Turee: fix"},      // keep
		{Type: "assign", Target: "TUREE"},                     // keep
		{Type: "assign", Target: "bob"},                       // drop
		{Type: "review_request", Target: "Turee"},             // keep
		{Type: "review_request", Target: "bob"},               // drop
		{Type: "notification", Reason: "mention"},             // keep
		{Type: "notification", Reason: "team_mention"},        // keep
		{Type: "notification", Reason: "review_requested"},    // keep
		{Type: "notification", Reason: "assign"},              // keep
		{Type: "notification", Reason: "subscribed"},          // drop
		{Type: "notification", Reason: "author"},              // drop
		{Type: "checks_done", Summary: "all 1 checks @Turee"}, // drop: summary is not body
	}
	got := Filter{User: "Turee", MentionsOnly: true}.Apply(evs)
	var idx []int
	for _, g := range got {
		for i, e := range evs {
			if reflect.DeepEqual(g, e) {
				idx = append(idx, i)
			}
		}
	}
	want := []int{0, 3, 4, 6, 8, 9, 10, 11}
	if !reflect.DeepEqual(idx, want) {
		t.Fatalf("kept %v, want %v", idx, want)
	}
}

func TestFilterMaxBody(t *testing.T) {
	evs := []Event{{Type: "comment", Body: "héllo wörld"}, {Type: "comment", Body: "short"}, {Type: "comment", Body: "exact"}}
	got := Filter{MaxBody: 5}.Apply(evs)
	if got[0].Body != "héllo…" || got[1].Body != "short" || got[2].Body != "exact" {
		t.Fatalf("got %q %q %q", got[0].Body, got[1].Body, got[2].Body)
	}
	if evs[0].Body != "héllo wörld" {
		t.Fatal("Apply must not modify its input")
	}
	if got := (Filter{}).Apply(evs); got[0].Body != "héllo wörld" {
		t.Fatal("MaxBody 0 must not truncate")
	}
	// mention check uses the full body, even past the truncation point
	long := []Event{{Type: "comment", Body: "xxxxxxxxxx @Turee"}}
	if got := (Filter{User: "Turee", MentionsOnly: true, MaxBody: 3}).Apply(long); len(got) != 1 || got[0].Body != "xxx…" {
		t.Fatalf("got %+v", got)
	}
}
