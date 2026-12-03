package limits

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

const usage = `{
  "limitUsed": 40,
  "weeklyLimitUsed": 95,
  "accounts": [
    {"name": "claude", "limitUsed": 10, "weeklyLimitUsed": 20},
    {"name": "other", "limitUsed": 99}
  ]
}`

func write(t *testing.T, content string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "usage.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-age)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name    string
		exprs   []string
		content string
		age     time.Duration
		missing bool
		want    Outcome
		contain string
	}{
		{name: "no expressions", want: Holds},
		{name: "overall weekly above holds", exprs: []string{"weekly>90"}, content: usage, want: Holds},
		{name: "overall weekly below fails", exprs: []string{"weekly<90"}, content: usage, want: NotMet, contain: "weekly<90 (now 95%)"},
		{name: "session uses limitUsed", exprs: []string{"session>=40"}, content: usage, want: Holds},
		{name: "account figure", exprs: []string{"weekly>90@claude"}, content: usage, want: NotMet, contain: "weekly>90@claude (now 20%)"},
		{name: "two expressions all must hold", exprs: []string{"weekly>90", "session>80"}, content: usage, want: NotMet, contain: "session>80 (now 40%)"},
		{name: "stale data delivers with note", exprs: []string{"weekly>90"}, content: usage, age: 31 * time.Minute, want: Unchecked, contain: "limit filter unchecked: usage data older than 30 min"},
		{name: "fresh enough", exprs: []string{"weekly>90"}, content: usage, age: 29 * time.Minute, want: Holds},
		{name: "missing file", exprs: []string{"weekly>90"}, missing: true, want: Unchecked, contain: "limit filter unchecked: usage data missing"},
		{name: "unreadable file", exprs: []string{"weekly>90"}, content: "not json", want: Unchecked, contain: "limit filter unchecked: usage data unreadable"},
		{name: "non-object json", exprs: []string{"weekly>90"}, content: "[1]", want: Unchecked, contain: "usage data unreadable"},
		{name: "unknown account", exprs: []string{"weekly>90@nobody"}, content: usage, want: Unchecked, contain: "account nobody not in usage data"},
		{name: "account without that figure", exprs: []string{"weekly>10@other"}, content: usage, want: Unchecked, contain: "no weekly figure for other"},
		{name: "definite failure beats unknown", exprs: []string{"weekly>90@nobody", "session>80"}, content: usage, want: NotMet, contain: "session>80"},
		{name: "bad expression is unchecked", exprs: []string{"weekly~90"}, content: usage, want: Unchecked, contain: "bad expression weekly~90"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "absent.json")
			if !c.missing && c.content != "" {
				path = write(t, c.content, c.age)
			}
			got, note := Evaluate(c.exprs, path, now)
			if got != c.want {
				t.Fatalf("outcome %v (%q), want %v", got, note, c.want)
			}
			if !strings.Contains(note, c.contain) {
				t.Fatalf("note %q lacks %q", note, c.contain)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	good := write(t, usage, 0)
	for _, e := range []string{"weekly>90", "session<=95.5", "weekly>90@claude"} {
		if err := Validate(e, good); err != nil {
			t.Errorf("%s rejected: %v", e, err)
		}
	}
	for _, e := range []string{"weekly", "daily>90", "weekly>=", "weekly>90@", "weekly=90", "weekly>90@a b", ">90"} {
		if err := Validate(e, good); err == nil {
			t.Errorf("%q accepted", e)
		}
	}
	err := Validate("weekly>90@nobody", good)
	if err == nil || !strings.Contains(err.Error(), "claude, other") {
		t.Fatalf("unknown account must list known ones: %v", err)
	}
	if err := Validate("weekly>90@nobody", filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Fatalf("account check needs readable data, got %v", err)
	}
}

func TestValidateAccountCharset(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent")
	if err := Validate("session>1@a.b-c_d", absent); err != nil {
		t.Fatal(err)
	}
}
