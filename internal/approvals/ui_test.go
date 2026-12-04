package approvals

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func req(id, msg string) Request {
	return Request{ID: id, Op: OpAdd, Requester: "req", Target: "tgt", RequestedAt: t0, ExpiresAt: t0.Add(24 * time.Hour),
		Payload: Payload{Message: msg, Calendar: "Mon 09:00", Active: []string{"work.target"}, Limits: []string{"weekly>90"}}}
}

func TestSummaryIsOneLineAndNamesTheAction(t *testing.T) {
	got := Summary(req("a1", "line one\nline two\x00‮ evil"))
	if strings.ContainsAny(got, "\n\r\x00") || strings.ContainsRune(got, '‮') {
		t.Fatalf("summary not sanitised: %q", got)
	}
	if !strings.Contains(got, "line one line two") || !strings.Contains(got, "⟦U+202E⟧") {
		t.Fatalf("summary %q", got)
	}
	if n := len([]rune(got)); n > 240 {
		t.Fatalf("summary too long: %d", n)
	}
	cancel := Request{Op: OpCancel, Payload: Payload{WakeupID: "w1"}, Target: "tgt"}
	if s := Summary(cancel); !strings.Contains(s, "Cancel") || !strings.Contains(s, "w1") {
		t.Fatalf("%q", s)
	}
}

func TestFactsShowEverythingAboutTheRequest(t *testing.T) {
	facts := Facts(req("a1", "do it"))
	joined := ""
	for _, f := range facts {
		joined += f.Key + "=" + f.Value + ";"
	}
	for _, want := range []string{"action=", "requested by=req", "target session=tgt", "schedule=every \"Mon 09:00\"", "only while active=work.target", "only if limits=weekly>90", "message=do it"} {
		if !strings.Contains(joined, want) {
			t.Errorf("facts lack %q: %s", want, joined)
		}
	}
}

func TestFactsForEditAndCancelNameTheWakeup(t *testing.T) {
	msg := "new text"
	e := Request{Op: OpEdit, Requester: "r", Target: "t", Payload: Payload{WakeupID: "w9", Message: msg, HasMessage: true}}
	j := ""
	for _, f := range Facts(e) {
		j += f.Key + "=" + f.Value + ";"
	}
	if !strings.Contains(j, "wakeup=w9") || !strings.Contains(j, "new message=new text") {
		t.Fatalf("%s", j)
	}
}

func TestPaneShowsFullMessageInASafeFence(t *testing.T) {
	msg := "```\nbreak out ```` and more ``````````"
	p := SessionPane([]Request{req("a1", msg)}, func(string) bool { return false }, t0, nil)
	raw, _ := json.Marshal(p)
	if !strings.Contains(string(raw), "break out") {
		t.Fatal("message not shown")
	}
	var found bool
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["kind"] == "markdown" {
				txt := x["text"].(string)
				fenceLen := len(txt) - len(strings.TrimLeft(txt, "`"))
				if fenceLen < 11 {
					t.Errorf("fence of %d backticks cannot protect a run of 10: %q", fenceLen, txt)
				}
				found = true
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	var generic any
	_ = json.Unmarshal(raw, &generic)
	walk(generic)
	if !found {
		t.Fatal("no markdown block")
	}
}

func buttons(p map[string]any) []string {
	var labels []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["kind"] == "action" {
				labels = append(labels, x["label"].(string))
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		case []map[string]any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	raw, _ := json.Marshal(p)
	var g any
	_ = json.Unmarshal(raw, &g)
	walk(g)
	return labels
}

func TestPaneButtonsFollowArmedState(t *testing.T) {
	idle := buttons(SessionPane([]Request{req("a1", "m")}, func(string) bool { return false }, t0, nil))
	armed := buttons(SessionPane([]Request{req("a1", "m")}, func(string) bool { return true }, t0, nil))
	if strings.Join(idle, ",") != "Approve…,Deny" {
		t.Fatalf("idle %v", idle)
	}
	if strings.Join(armed, ",") != "Confirm approve,Cancel" {
		t.Fatalf("armed %v", armed)
	}
}

func TestPaneMethodsCarryOnlyTheID(t *testing.T) {
	p := SessionPane([]Request{req("a1", "m")}, func(string) bool { return false }, t0, nil)
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), `"origin"`) || strings.Contains(string(raw), `"confirmed":true`) {
		t.Fatalf("buttons must not carry origin or a pre-set confirmation: %s", raw)
	}
}

func TestPageStateFitsTheCapAtMaximumLoadAndShowsEveryMessageWhole(t *testing.T) {
	var items []Request
	for i := range MaxPending {
		items = append(items, req(string(rune('a'+i))+"1", strings.Repeat("é", MaxMessageBytes/2)))
	}
	st := PageState(items, nil, t0, 60<<10)
	raw, _ := json.Marshal(st)
	if len(raw) > 64<<10 {
		t.Fatalf("page state %d bytes exceeds the host cap", len(raw))
	}
	if len(st.Pending) != MaxPending || st.More != 0 {
		t.Fatalf("pending %d more %d: worst case must still be shown whole", len(st.Pending), st.More)
	}
	for _, p := range st.Pending {
		if len(p.Message) < MaxMessageBytes-4 {
			t.Fatalf("message cut to %d bytes", len(p.Message))
		}
	}
}

func TestPageStateBudgetOverflowCountsRemainderInsteadOfCutting(t *testing.T) {
	var items []Request
	for i := range 5 {
		items = append(items, req(string(rune('a'+i))+"1", strings.Repeat("x", 4000)))
	}
	st := PageState(items, nil, t0, 9000)
	if len(st.Pending) == 0 || st.More == 0 || len(st.Pending)+st.More != 5 {
		t.Fatalf("pending %d more %d", len(st.Pending), st.More)
	}
	for _, p := range st.Pending {
		if len(p.Message) != 4000 {
			t.Fatalf("a shown message was cut: %d", len(p.Message))
		}
	}
}

func TestToastAndBadges(t *testing.T) {
	if _, ok := HeaderBadge(0); ok {
		t.Fatal("badge for zero")
	}
	b, ok := HeaderBadge(2)
	if !ok || b["text"] != "2 approvals" || b["href"] != PagePath {
		t.Fatalf("%v", b)
	}
	if SessionBadge([]Request{req("a", "m")})["text"] != "approval" || SessionBadge([]Request{req("a", "m"), req("b", "m")})["text"] != "2 approvals" {
		t.Fatal("session badge text")
	}
	tt := Toast(req("a1", "m"), "Requester title")
	if tt["title"] != "Approval needed" || tt["session_id"] != "req" || !strings.Contains(tt["body"].(string), "Requester title") {
		t.Fatalf("%v", tt)
	}
}
