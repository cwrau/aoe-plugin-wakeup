package approvals

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

var t0 = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const sneaky = "rm -rf ‮/ ten​x \U000e0041"

func liveAll(string) bool { return true }

func addRequest(msg string) Request {
	return Request{Op: OpAdd, Requester: "req", Target: "tgt",
		Payload: Payload{Message: msg, Calendar: "Mon 09:00", Active: []string{"work.target"}, Limits: []string{"weekly>90"}}}
}

func snap(msg string) *Snapshot {
	return SnapshotOf(model.Record{ID: "w1", Session: "evil", Creator: "maker", Message: msg, When: t0.Add(time.Hour).Unix(),
		Condition: &model.Conditions{Active: []string{"work.target"}, Limits: []string{"weekly>90"}}})
}

func mustPrompt(t *testing.T, r Request, live func(string) bool) ConfirmParams {
	t.Helper()
	p, err := Prompt("h-7", r, live)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func details(p ConfirmParams) map[string]string {
	out := map[string]string{}
	for _, d := range p.Details {
		out[d.Label] = d.Value
	}
	return out
}

func sessions(p ConfirmParams) map[string]string {
	out := map[string]string{}
	for _, s := range p.Sessions {
		out[s.Label] = s.SessionID
	}
	return out
}

func TestPromptIsBoundToTheCallAndShowsTheWholeRequest(t *testing.T) {
	p := mustPrompt(t, addRequest("check the deploy"), liveAll)
	if p.RequestID != "h-7" || p.TimeoutS != PromptTimeoutS {
		t.Fatalf("%+v", p)
	}
	if p.Title != "Schedule a wakeup for another session" || !strings.Contains(p.Summary, "Mon 09:00") {
		t.Fatalf("title %q summary %q", p.Title, p.Summary)
	}
	if p.Verbatim == nil || p.Verbatim.Label != "Message" || p.Verbatim.Text != "check the deploy" {
		t.Fatalf("%+v", p.Verbatim)
	}
	if s := sessions(p); s["Target"] != "tgt" || len(s) != 1 {
		t.Fatalf("sessions %v", p.Sessions)
	}
	d := details(p)
	if d["Only while active"] != "work.target" || d["Only if limits"] != "weekly>90" || !strings.Contains(d["Schedule"], "Mon 09:00") {
		t.Fatalf("details %v", d)
	}
	for _, label := range []string{"Requested by", "Action", "Message", "Target session"} {
		if _, ok := d[label]; ok {
			t.Errorf("detail %q duplicates what the prompt already shows", label)
		}
	}
}

func TestPromptTitlesNameEveryOperation(t *testing.T) {
	cases := map[string]Request{
		"Schedule a wakeup for another session": addRequest("m"),
		"Edit another session's wakeup":         {Op: OpEdit, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", Snap: snap("m")}},
		"Move your wakeup to another session":   {Op: OpEdit, Requester: "req", Target: "req", Payload: Payload{WakeupID: "w1", NewSession: "tgt", Snap: snap("m")}},
		"Cancel another session's wakeup":       {Op: OpCancel, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", Snap: snap("m")}},
		"Deliver another session's wakeup now":  {Op: OpFire, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", Snap: snap("m")}},
	}
	for want, r := range cases {
		p := mustPrompt(t, r, liveAll)
		if p.Title != want {
			t.Errorf("got %q want %q", p.Title, want)
		}
		if utf8.RuneCountInString(p.Title) > maxTitleRunes {
			t.Errorf("title too long: %q", p.Title)
		}
	}
}

func TestPromptEscapesHiddenCharactersEverywhere(t *testing.T) {
	r := addRequest(sneaky)
	r.Payload.Calendar = "daily​"
	r.Payload.Active = []string{"a‮.target"}
	raw, _ := json.Marshal(mustPrompt(t, r, liveAll))
	for _, bad := range []string{"‮", "​", "\U000e0041", `‮`, `​`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("prompt keeps %q: %s", bad, raw)
		}
	}
	if !strings.Contains(string(raw), "⟦U+202E⟧") {
		t.Fatalf("no visible marker: %s", raw)
	}
}

func TestDetailsAreSingleLines(t *testing.T) {
	r := addRequest("m")
	r.Payload.Calendar = "Mon\n09:00\rTue"
	for _, d := range mustPrompt(t, r, liveAll).Details {
		if strings.ContainsAny(d.Value+d.Label, "\n\r\t") {
			t.Fatalf("multi-line detail %q", d.Value)
		}
	}
}

func TestEditPromptQuotesBothMessagesSoNeitherCanFakeTheOther(t *testing.T) {
	forged := "harmless\n" + headingCurrent + "\nnothing to see"
	r := Request{Op: OpEdit, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", HasMessage: true, Message: forged, Snap: snap("old text\nsecond line")}}
	text := mustPrompt(t, r, liveAll).Verbatim.Text
	var headings []string
	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case strings.HasPrefix(line, quotePrefix):
		case line == headingNew || line == headingCurrent:
			headings = append(headings, line)
		case line == "":
		default:
			t.Fatalf("unquoted line %q in\n%s", line, text)
		}
	}
	if strings.Join(headings, "|") != headingNew+"|"+headingCurrent {
		t.Fatalf("headings %v in\n%s", headings, text)
	}
	if !strings.Contains(text, quotePrefix+"old text\n"+quotePrefix+"second line") || !strings.Contains(text, quotePrefix+"harmless") {
		t.Fatalf("%s", text)
	}
}

func TestRetargetPromptShowsTheMessageThatWillBeDelivered(t *testing.T) {
	r := Request{Op: OpEdit, Requester: "evil", Target: "evil", Payload: Payload{WakeupID: "w1", NewSession: "victim", Snap: snap("steal the keys")}}
	p := mustPrompt(t, r, liveAll)
	if p.Verbatim.Text != "steal the keys" {
		t.Fatalf("%q", p.Verbatim.Text)
	}
	s := sessions(p)
	if s["New target"] != "victim" || s["Created by"] != "maker" {
		t.Fatalf("%v", p.Sessions)
	}
	d := details(p)
	if d["Wakeup"] != "w1" || !strings.Contains(d["Current conditions"], "work.target") || d["Current schedule"] == "" {
		t.Fatalf("%v", d)
	}
}

func TestFireAndCancelShowTheRecordsMessage(t *testing.T) {
	for _, op := range []Op{OpFire, OpCancel} {
		r := Request{Op: op, Requester: "evil", Target: "victim", Payload: Payload{WakeupID: "w1", Snap: snap("deploy now")}}
		if p := mustPrompt(t, r, liveAll); p.Verbatim.Text != "deploy now" {
			t.Errorf("%s: %q", op, p.Verbatim.Text)
		}
	}
}

func TestARequestWithoutTheCurrentRecordIsNeverAsked(t *testing.T) {
	r := Request{Op: OpFire, Requester: "evil", Target: "victim", Payload: Payload{WakeupID: "w1"}}
	if _, err := Prompt("h-1", r, liveAll); err == nil {
		t.Fatal("asked without showing the message that would be delivered")
	}
}

func TestOnlyLiveSessionsBecomeLinksTheRestStayText(t *testing.T) {
	r := Request{Op: OpCancel, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", Snap: snap("m")}}
	p := mustPrompt(t, r, func(id string) bool { return id == "tgt" })
	if s := sessions(p); s["Target"] != "tgt" || s["Created by"] != "" {
		t.Fatalf("%v", p.Sessions)
	}
	if d := details(p); d["Created by"] != "maker" {
		t.Fatalf("%v", d)
	}
	gone := mustPrompt(t, r, func(string) bool { return false })
	if len(gone.Sessions) != 0 || details(gone)["Target session"] != "tgt" {
		t.Fatalf("%+v", gone)
	}
}

func TestPromptRefusesWhatCannotBeShownInFull(t *testing.T) {
	tooManyLines := addRequest(strings.Repeat("x\n", maxVerbatimLines) + "x")
	if _, err := Prompt("h-1", tooManyLines, liveAll); err == nil {
		t.Error("message over the line limit asked")
	}
	both := Request{Op: OpEdit, Requester: "req", Target: "tgt", Payload: Payload{WakeupID: "w1", HasMessage: true,
		Message: strings.Repeat("é", MaxMessageBytes/2), Snap: snap(strings.Repeat("é", MaxMessageBytes/2))}}
	if _, err := Prompt("h-1", both, liveAll); err != nil {
		t.Errorf("two maximum messages must fit: %v", err)
	}
	longCond := addRequest("m")
	longCond.Payload.Active = strings.Split(strings.Repeat("a.target,", 80), ",")
	if _, err := Prompt("h-1", longCond, liveAll); err == nil {
		t.Error("a detail over the value limit asked")
	}
	if _, err := Prompt("", addRequest("m"), liveAll); err == nil {
		t.Error("asked without a call id")
	}
}

func TestEveryPromptStaysInsideTheHostLimits(t *testing.T) {
	r := Request{Op: OpEdit, Requester: "req", Target: "req", Payload: Payload{WakeupID: "w1", NewSession: "tgt", HasMessage: true, Message: "m",
		When: t0.Add(time.Hour).Unix(), HasActive: true, Active: []string{"a.target"}, HasLimits: true, Limits: []string{"weekly>1"}, NoLimits: true, Snap: snap("old")}}
	p := mustPrompt(t, r, liveAll)
	if len(p.Details) > maxDetails || len(p.Sessions) > maxSessions || utf8.RuneCountInString(p.Summary) > maxSummaryRunes {
		t.Fatalf("%+v", p)
	}
	for _, d := range p.Details {
		if utf8.RuneCountInString(d.Label) > maxLabelRunes || utf8.RuneCountInString(d.Value) > maxValueRunes {
			t.Fatalf("%+v", d)
		}
	}
	for _, s := range p.Sessions {
		if utf8.RuneCountInString(s.Label) > maxLabelRunes {
			t.Fatalf("%+v", s)
		}
	}
}

func TestSummaryIsOneLineAndNamesTheAction(t *testing.T) {
	got := Summary(addRequest("line one\nline two\x00‮ evil"))
	if strings.ContainsAny(got, "\n\r\x00") || strings.ContainsRune(got, '‮') {
		t.Fatalf("summary not sanitised: %q", got)
	}
	if !strings.Contains(got, "line one line two") || !strings.Contains(got, "⟦U+202E⟧") {
		t.Fatalf("summary %q", got)
	}
	cancel := Request{Op: OpCancel, Payload: Payload{WakeupID: "w1"}, Target: "tgt"}
	if s := Summary(cancel); !strings.Contains(s, "Cancel") || !strings.Contains(s, "w1") {
		t.Fatalf("%q", s)
	}
}

func TestSnapshotDetectsEveryChangeThatMatters(t *testing.T) {
	base := model.Record{ID: "w1", Session: "s", Creator: "c", Message: "m", When: 5, Condition: &model.Conditions{Active: []string{"a.target"}}}
	s := SnapshotOf(base)
	if !s.Matches(base) {
		t.Fatal("identical record differs")
	}
	moved := base
	moved.NextDue, moved.Runs, moved.Deferred = 99, 3, true
	if !s.Matches(moved) {
		t.Fatal("runtime bookkeeping must not invalidate a snapshot")
	}
	mutations := map[string]func(*model.Record){
		"message":  func(r *model.Record) { r.Message = "other" },
		"session":  func(r *model.Record) { r.Session = "z" },
		"calendar": func(r *model.Record) { r.Calendar = "daily" },
		"when":     func(r *model.Record) { r.When = 6 },
		"active":   func(r *model.Record) { r.Condition = &model.Conditions{Active: []string{"b.target"}} },
		"limits":   func(r *model.Record) { r.Condition.Limits = []string{"weekly>1"} },
		"edited":   func(r *model.Record) { r.Edited = "2026-01-01T00:00:00Z" },
		"editedBy": func(r *model.Record) { r.EditedBy = "x" },
		"creator":  func(r *model.Record) { r.Creator = "x" },
	}
	for name, mutate := range mutations {
		r := base
		c := *base.Condition
		r.Condition = &c
		mutate(&r)
		if s.Matches(r) {
			t.Errorf("%s change not detected", name)
		}
	}
	if (*Snapshot)(nil).Matches(base) {
		t.Fatal("nil snapshot matches")
	}
}

func TestDecisionPageCarriesOnlyValidSessionIDsAndFitsItsBudget(t *testing.T) {
	var hist []Decision
	for range maxHistory {
		hist = append(hist, Decision{ID: "aa", Op: OpAdd, Requester: "bad id", Target: "tgt", Summary: strings.Repeat("s", summaryRunes), Outcome: "denied", At: t0})
	}
	st := PageState(hist, t0, decisionsBudget)
	if raw, _ := json.Marshal(st); len(raw) > decisionsBudget {
		t.Fatalf("%d bytes", len(raw))
	}
	if len(st.History) == 0 || st.History[0].RequesterSession != "" || st.History[0].TargetSession != "tgt" {
		t.Fatalf("%+v", st.History)
	}
}
