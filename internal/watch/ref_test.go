package watch

import (
	"strings"
	"testing"
)

func TestParseRef(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	tests := []struct {
		in, def string
		want    Ref
		str     string
	}{
		{"https://github.com/o/r/pull/12", "", Ref{Owner: "o", Repo: "r", Number: 12, Kind: "pr"}, "o/r#12"},
		{"https://github.com/o/r/pull/12/files", "", Ref{Owner: "o", Repo: "r", Number: 12, Kind: "pr"}, "o/r#12"},
		{"https://github.com/o/r/pull/12/commits/abc1234", "", Ref{Owner: "o", Repo: "r", Number: 12, Kind: "pr"}, "o/r#12"},
		{"https://github.com/o/r/pull/12#issuecomment-1", "", Ref{Owner: "o", Repo: "r", Number: 12, Kind: "pr"}, "o/r#12"},
		{"https://github.com/o/r/issues/7", "", Ref{Owner: "o", Repo: "r", Number: 7}, "o/r#7"},
		{"https://ghe.example.com/o/r.go/issues/7?x=1", "", Ref{Owner: "o", Repo: "r.go", Number: 7}, "o/r.go#7"},
		{"https://github.com/o/r/commit/" + sha, "", Ref{Owner: "o", Repo: "r", SHA: sha, Kind: "commit"}, "o/r@" + sha},
		{"https://github.com/o/r/commit/" + strings.ToUpper(sha[:10]) + "/", "", Ref{Owner: "o", Repo: "r", SHA: sha[:10], Kind: "commit"}, "o/r@" + sha[:10]},
		{"o/r#12", "", Ref{Owner: "o", Repo: "r", Number: 12}, "o/r#12"},
		{"o/r@" + sha, "x/y", Ref{Owner: "o", Repo: "r", SHA: sha, Kind: "commit"}, "o/r@" + sha},
		{"#12", "x/y", Ref{Owner: "x", Repo: "y", Number: 12}, "x/y#12"},
		{"12", "x/y", Ref{Owner: "x", Repo: "y", Number: 12}, "x/y#12"},
		{" 12 ", "x/y", Ref{Owner: "x", Repo: "y", Number: 12}, "x/y#12"},
		{"@abc1234", "x/y", Ref{Owner: "x", Repo: "y", SHA: "abc1234", Kind: "commit"}, "x/y@abc1234"},
	}
	for _, tt := range tests {
		got, err := ParseRef(tt.in, tt.def)
		if err != nil {
			t.Errorf("ParseRef(%q, %q): %v", tt.in, tt.def, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseRef(%q, %q) = %+v, want %+v", tt.in, tt.def, got, tt.want)
		}
		if got.String() != tt.str {
			t.Errorf("ParseRef(%q).String() = %q, want %q", tt.in, got.String(), tt.str)
		}
	}
}

func TestParseRefErrors(t *testing.T) {
	tests := []struct{ in, def string }{
		{"", "x/y"},
		{"#12", ""},
		{"12", ""},
		{"@abc1234", ""},
		{"o/r", ""},
		{"o/r#", ""},
		{"o/r#0", ""},
		{"o/r#-1", ""},
		{"o/r#abc", ""},
		{"o/r@xyz", ""},
		{"o/r@abc", ""}, // too short
		{"o#12", ""},
		{"o/r/x#12", ""},
		{"abc", "x/y"},
		{"#12", "noslash"},
		{"https://github.com/o/r", ""},
		{"https://github.com/o/r/tree/main/x", ""},
		{"https://github.com/o/r/pull/abc", ""},
		{"https://github.com/o/r/commit/zzz", ""},
		{"https:///o/r/pull/1", ""},
	}
	for _, tt := range tests {
		if got, err := ParseRef(tt.in, tt.def); err == nil {
			t.Errorf("ParseRef(%q, %q) = %+v, want error", tt.in, tt.def, got)
		}
	}
}
