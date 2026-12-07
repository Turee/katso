package watch

import (
	"fmt"
	"sort"
	"strings"
)

// eventFilterNames are the names accepted by --events. "check" also covers
// checks_done.
var eventFilterNames = []string{
	TypeComment, TypeReview, TypeReviewComment, TypeCommit, TypeState, TypeLabel,
	TypeAssign, TypeReviewRequest, TypeCheck, TypeChecksDone, TypeNotification,
}

// mentionReasons are notification reasons kept by --mentions-only.
var mentionReasons = map[string]bool{
	"mention":          true,
	"team_mention":     true,
	"review_requested": true,
	"assign":           true,
}

// Filter selects and trims events.
type Filter struct {
	User         string
	Events       map[string]bool // nil = all
	ExcludeSelf  bool
	MentionsOnly bool
	MaxBody      int // runes; 0 = no limit
}

// ParseEventList parses a comma list of event filter names. An empty list
// returns nil (all events).
func ParseEventList(s string) (map[string]bool, error) {
	valid := map[string]bool{}
	for _, n := range eventFilterNames {
		valid[n] = true
	}
	var m map[string]bool
	for _, part := range strings.Split(s, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if !valid[name] {
			names := append([]string(nil), eventFilterNames...)
			sort.Strings(names)
			return nil, fmt.Errorf("unknown event %q (valid: %s)", name, strings.Join(names, ","))
		}
		if m == nil {
			m = map[string]bool{}
		}
		m[name] = true
	}
	return m, nil
}

// Apply returns the events that pass the filter, with bodies truncated. The
// input slice is not modified.
func (f Filter) Apply(evs []Event) []Event {
	var out []Event
	for _, ev := range evs {
		if !f.keep(ev) {
			continue
		}
		ev.Body = truncateRunes(ev.Body, f.MaxBody)
		out = append(out, ev)
	}
	return out
}

func (f Filter) keep(ev Event) bool {
	if f.Events != nil {
		ok := f.Events[ev.Type]
		if ev.Type == TypeChecksDone && f.Events[TypeCheck] {
			ok = true
		}
		if !ok {
			return false
		}
	}
	if f.ExcludeSelf && ev.Actor != "" && strings.EqualFold(ev.Actor, f.User) {
		return false
	}
	if f.MentionsOnly && !f.mentionsUser(ev) {
		return false
	}
	return true
}

func (f Filter) mentionsUser(ev Event) bool {
	switch ev.Type {
	case TypeAssign, TypeReviewRequest:
		if ev.Target != "" && strings.EqualFold(ev.Target, f.User) {
			return true
		}
	case TypeNotification:
		if mentionReasons[ev.Reason] {
			return true
		}
	}
	return Mentions(ev.Body, f.User)
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
