package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/approvals"
	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

var base = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

type fakeSched struct {
	records   map[string]model.Record
	calls     []string
	onceArgs  []engine.NewOnce
	prechecks []string
	recArgs   []engine.NewRecurring
	editSpec  engine.EditSpec
	err       error
	race      func()
}

func (f *fakeSched) raced() {
	if f.race != nil {
		f.race()
	}
}

func (f *fakeSched) PrecheckOnce(n engine.NewOnce) error {
	f.prechecks = append(f.prechecks, fmt.Sprintf("once:syntaxonly=%v", n.SyntaxOnly))
	if !n.At.After(base) {
		return errors.New("WHEN is in the past")
	}
	return f.err
}
func (f *fakeSched) PrecheckRecurring(n engine.NewRecurring) error {
	if n.Calendar == "nonsense" {
		return errors.New("invalid or never-matching OnCalendar spec")
	}
	return f.err
}
func (f *fakeSched) PrecheckEdit(s engine.EditSpec) error {
	f.prechecks = append(f.prechecks, fmt.Sprintf("edit:syntaxonly=%v", s.SyntaxOnly))
	return f.err
}
func (f *fakeSched) AddOnce(_ context.Context, n engine.NewOnce) (model.Record, error) {
	f.calls = append(f.calls, "addonce")
	f.onceArgs = append(f.onceArgs, n)
	if f.err != nil {
		return model.Record{}, f.err
	}
	r := model.Record{ID: "w-new", Session: n.Session, Message: n.Message, When: n.At.Unix(), Creator: n.Creator}
	f.records[r.ID] = r
	return r, nil
}
func (f *fakeSched) AddRecurring(_ context.Context, n engine.NewRecurring) (model.Record, error) {
	f.calls = append(f.calls, "addrec")
	f.recArgs = append(f.recArgs, n)
	if f.err != nil {
		return model.Record{}, f.err
	}
	r := model.Record{ID: "w-rec", Session: n.Session, Message: n.Message, Calendar: n.Calendar, NextDue: base.Add(time.Hour).Unix(), Creator: n.Creator}
	f.records[r.ID] = r
	return r, nil
}
func (f *fakeSched) Edit(_ context.Context, id string, s engine.EditSpec) (model.Record, error) {
	f.raced()
	if s.Check != nil {
		if err := s.Check(f.records[id]); err != nil {
			return model.Record{}, err
		}
	}
	f.calls = append(f.calls, "edit:"+id)
	f.editSpec = s
	return f.records[id], f.err
}
func (f *fakeSched) CancelIf(_ context.Context, id string, check engine.Check) error {
	f.raced()
	if err := check(f.records[id]); err != nil {
		return err
	}
	f.calls = append(f.calls, "cancel:"+id)
	delete(f.records, id)
	return f.err
}
func (f *fakeSched) FireNowIf(_ context.Context, id string, check engine.Check) error {
	f.raced()
	if err := check(f.records[id]); err != nil {
		return err
	}
	f.calls = append(f.calls, "fire:"+id)
	return f.err
}
func (f *fakeSched) Get(id string) (model.Record, bool, error) {
	r, ok := f.records[id]
	return r, ok, nil
}
func (f *fakeSched) List() ([]model.Record, error) {
	var out []model.Record
	for _, r := range f.records {
		out = append(out, r)
	}
	return out, nil
}

type fakeApprovals struct {
	submitted []approvals.Request
	callIDs   []string
	text      string
	isErr     bool
}

func (a *fakeApprovals) Ask(_ context.Context, callID string, r approvals.Request) (string, bool) {
	a.submitted = append(a.submitted, r)
	a.callIDs = append(a.callIDs, callID)
	return a.text, a.isErr
}

type fakeSessions struct {
	byTitle map[string][]string
	live    map[string]engine.State
}

func (s *fakeSessions) Resolve(_ context.Context, ref string) (string, error) {
	if st, ok := s.live[ref]; ok {
		if st != engine.StateLive {
			return "", errors.New("session " + ref + " is " + st.String())
		}
		return ref, nil
	}
	ids := s.byTitle[ref]
	switch len(ids) {
	case 0:
		return "", errors.New("no live session matches " + ref)
	case 1:
		return ids[0], nil
	}
	return "", errors.New("ambiguous: " + strings.Join(ids, ", "))
}

type fakeDates struct{}

func (fakeDates) Parse(s string) (time.Time, error) {
	switch s {
	case "tomorrow 09:00":
		return base.Add(21 * time.Hour), nil
	case "yesterday":
		return base.Add(-24 * time.Hour), nil
	}
	return time.Time{}, errors.New("cannot understand WHEN " + s)
}

type rig struct {
	s     *Server
	sched *fakeSched
	appr  *fakeApprovals
	dir   string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		sched: &fakeSched{records: map[string]model.Record{}},
		appr:  &fakeApprovals{text: "Approved by the user: scheduled w-x"},
		dir:   t.TempDir(),
	}
	sess := &fakeSessions{
		byTitle: map[string][]string{"Child": {"child"}, "Twin": {"t1", "t2"}},
		live:    map[string]engine.State{"me": engine.StateLive, "other": engine.StateLive, "child": engine.StateLive, "dead": engine.StateTrashed},
	}
	r.s = New(Deps{Sched: r.sched, Approvals: r.appr, Sessions: sess, Dates: fakeDates{}, Now: func() time.Time { return base }, WorkBase: r.dir,
		CallID: func(context.Context) string { return "h-9" }})
	return r
}

func (r *rig) call(t *testing.T, caller *string, tool string, args any) (text string, isErr bool) {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := r.s.CallTool(context.Background(), CallParams{Server: ServerName, SessionID: caller, Name: tool, Arguments: raw})
	if err != nil {
		t.Fatalf("protocol error: %v", err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content %+v", res.Content)
	}
	return res.Content[0].Text, res.IsError
}

func TestListToolsHasStableNamesAndSchemas(t *testing.T) {
	r := newRig(t)
	got := r.s.ListTools()
	names := map[string]bool{}
	for _, tl := range got.Tools {
		names[tl.Name] = true
		if tl.Description == "" || tl.InputSchema["type"] != "object" {
			t.Errorf("tool %s lacks description or object schema", tl.Name)
		}
		if _, bad := tl.InputSchema["properties"].(map[string]any)["session_id"]; bad {
			t.Errorf("tool %s lets the agent pass a session_id", tl.Name)
		}
	}
	for _, want := range []string{"add", "list", "edit", "cancel", "fire", "workdir"} {
		if !names[want] {
			t.Errorf("tool %s missing", want)
		}
	}
	if len(got.Tools) != 6 {
		t.Errorf("%d tools", len(got.Tools))
	}
}

func TestServersOffersOneUnprefixedServer(t *testing.T) {
	got := Servers()
	if len(got) != 1 || got[0].Name != ServerName || got[0].Prefix == nil || *got[0].Prefix {
		t.Fatalf("%+v", got)
	}
}

func TestNoSessionIdentityRefusesEveryTool(t *testing.T) {
	r := newRig(t)
	for _, tool := range []string{"add", "list", "edit", "cancel", "fire", "workdir"} {
		text, isErr := r.call(t, nil, tool, map[string]any{"message": "x", "when": "tomorrow 09:00", "id": "w"})
		if !isErr || !strings.Contains(text, "no session identity") {
			t.Errorf("%s: %q err=%v", tool, text, isErr)
		}
	}
	if len(r.sched.calls) != 0 || len(r.appr.submitted) != 0 {
		t.Fatal("something ran without identity")
	}
}

func TestUnknownToolAndWrongServer(t *testing.T) {
	r := newRig(t)
	if text, isErr := r.call(t, new("me"), "nope", map[string]any{}); !isErr || !strings.Contains(text, "unknown tool") {
		t.Fatalf("%q", text)
	}
	if _, err := r.s.CallTool(context.Background(), CallParams{Server: "other", SessionID: new("me"), Name: "list"}); err == nil {
		t.Fatal("wrong server answered")
	}
}

func TestAddOwnOnceSchedulesImmediately(t *testing.T) {
	r := newRig(t)
	text, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "check MR", "conditions": []string{"work.target"}, "limits": []string{"weekly>90"}})
	if isErr {
		t.Fatalf("%q", text)
	}
	if len(r.sched.onceArgs) != 1 {
		t.Fatalf("calls %v", r.sched.calls)
	}
	a := r.sched.onceArgs[0]
	if a.Session != "me" || a.Creator != "me" || a.Message != "check MR" || a.Active[0] != "work.target" || a.Limits[0] != "weekly>90" || !a.At.Equal(base.Add(21*time.Hour)) {
		t.Fatalf("%+v", a)
	}
	if len(r.appr.submitted) != 0 || !strings.Contains(text, "w-new") {
		t.Fatalf("approvals=%v text=%q", r.appr.submitted, text)
	}
}

func TestAddOwnRecurring(t *testing.T) {
	r := newRig(t)
	text, isErr := r.call(t, new("me"), "add", map[string]any{"calendar": "Mon 09:00", "message": "weekly"})
	if isErr || len(r.sched.recArgs) != 1 || r.sched.recArgs[0].Session != "me" || !strings.Contains(text, "w-rec") {
		t.Fatalf("%q %v", text, r.sched.recArgs)
	}
}

func TestAddNamingYourOwnIDExplicitlyStillSchedulesDirectly(t *testing.T) {
	r := newRig(t)
	if _, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "x", "session": "me"}); isErr || len(r.appr.submitted) != 0 {
		t.Fatal("self target needed approval")
	}
}

func TestAddForAnotherSessionAsksTheUserInTheSameCall(t *testing.T) {
	r := newRig(t)
	text, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "full text of the message", "session": "other", "conditions": []string{"work.target"}})
	if isErr || text != "Approved by the user: scheduled w-x" {
		t.Fatalf("%v %q", isErr, text)
	}
	if len(r.sched.calls) != 0 {
		t.Fatalf("scheduled by the server itself instead of after the answer: %v", r.sched.calls)
	}
	if len(r.appr.submitted) != 1 || r.appr.callIDs[0] != "h-9" {
		t.Fatalf("%v %v", r.appr.submitted, r.appr.callIDs)
	}
	q := r.appr.submitted[0]
	if q.Op != approvals.OpAdd || q.Requester != "me" || q.Target != "other" || q.Payload.Message != "full text of the message" ||
		q.Payload.When != base.Add(21*time.Hour).Unix() || q.Payload.Active[0] != "work.target" {
		t.Fatalf("%+v", q)
	}
}

func TestAskRefusalSurfacesAsToolError(t *testing.T) {
	r := newRig(t)
	r.appr.text, r.appr.isErr = "Denied by the user; nothing was done.", true
	text, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "x", "session": "other"})
	if !isErr || text != "Denied by the user; nothing was done." {
		t.Fatalf("%v %q", isErr, text)
	}
}

func TestToolTextsNoLongerPromiseAQueue(t *testing.T) {
	r := newRig(t)
	raw, _ := json.Marshal(r.s.ListTools())
	for _, stale := range []string{"returns at once", "approval id", "messages you", "AoE UI", "do not wait or poll"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(stale)) {
			t.Errorf("tool texts still say %q", stale)
		}
	}
	if !strings.Contains(string(raw), "waits up to 5 minutes") {
		t.Error("tool texts do not say that the call waits for the answer")
	}
}

func TestDefaultCallIDIsTheHostRequestID(t *testing.T) {
	if New(Deps{}).d.CallID == nil {
		t.Fatal("no default call id source")
	}
}

func TestAddForAnotherSessionByTitleResolvesToID(t *testing.T) {
	r := newRig(t)
	if _, isErr := r.call(t, new("me"), "add", map[string]any{"calendar": "Mon 09:00", "message": "x", "session": "Child"}); isErr {
		t.Fatal("title not resolved")
	}
	if r.appr.submitted[0].Target != "child" {
		t.Fatalf("target %q must be the stable id", r.appr.submitted[0].Target)
	}
}

func TestAddTargetErrors(t *testing.T) {
	r := newRig(t)
	for _, target := range []string{"Twin", "nobody", "dead"} {
		text, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "x", "session": target})
		if !isErr {
			t.Errorf("target %s accepted: %q", target, text)
		}
	}
	if len(r.appr.submitted) != 0 {
		t.Fatal("approval requested for a bad target")
	}
}

func TestAddArgumentErrors(t *testing.T) {
	r := newRig(t)
	cases := map[string]map[string]any{
		"neither when nor calendar": {"message": "x"},
		"both":                      {"message": "x", "when": "tomorrow 09:00", "calendar": "Mon 09:00"},
		"no message":                {"when": "tomorrow 09:00"},
		"past":                      {"message": "x", "when": "yesterday"},
		"garbage when":              {"message": "x", "when": "whenever"},
		"bad calendar":              {"message": "x", "calendar": "nonsense"},
		"unknown field":             {"message": "x", "when": "tomorrow 09:00", "session_id": "other"},
	}
	for name, args := range cases {
		text, isErr := r.call(t, new("me"), "add", args)
		if !isErr {
			t.Errorf("%s accepted: %q", name, text)
		}
	}
	if len(r.sched.calls) != 0 || len(r.appr.submitted) != 0 {
		t.Fatalf("calls=%v submitted=%v", r.sched.calls, r.appr.submitted)
	}
}

func TestAddOversizedCrossSessionMessageIsRejectedBeforeQueueing(t *testing.T) {
	r := newRig(t)
	text, isErr := r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": strings.Repeat("x", approvals.MaxMessageBytes+1), "session": "other"})
	if !isErr || !strings.Contains(text, "bytes") {
		t.Fatalf("%q", text)
	}
}

func seed(r *rig) {
	r.sched.records["mine1"] = model.Record{ID: "mine1", Session: "me", Message: "my secret plan", Created: "c", When: base.Add(time.Hour).Unix()}
	r.sched.records["mine2"] = model.Record{ID: "mine2", Session: "me", Message: "weekly", Calendar: "Mon 09:00", NextDue: base.Add(2 * time.Hour).Unix(), Runs: 3}
	r.sched.records["theirs"] = model.Record{ID: "theirs", Session: "other", Message: "SECRET OF OTHER", When: base.Add(time.Hour).Unix()}
}

func TestListShowsOnlyOwnWakeups(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "list", map[string]any{})
	if isErr {
		t.Fatalf("%q", text)
	}
	for _, want := range []string{"mine1", "mine2", "my secret plan"} {
		if !strings.Contains(text, want) {
			t.Errorf("list lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "pending_approvals") {
		t.Errorf("list still reports a queue:\n%s", text)
	}
	for _, leak := range []string{"theirs", "SECRET OF OTHER"} {
		if strings.Contains(text, leak) {
			t.Errorf("list leaks %q:\n%s", leak, text)
		}
	}
	var parsed struct {
		Wakeups []map[string]any `json:"wakeups"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil || len(parsed.Wakeups) != 2 {
		t.Fatalf("not json with 2 wakeups: %v\n%s", err, text)
	}
	if strings.Contains(text, "\"wakeups\":[{") {
		t.Fatal("must be pretty printed")
	}
}

func TestListWithSessionArgumentIsRefusedForOthers(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "list", map[string]any{"session": "other"})
	if !isErr || strings.Contains(text, "SECRET OF OTHER") {
		t.Fatalf("%q", text)
	}
}

func TestEditOwn(t *testing.T) {
	r := newRig(t)
	seed(r)
	_, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "mine2", "message": "changed", "no_limits": true, "limits": nil})
	if isErr {
		t.Fatal("own edit refused")
	}
	if len(r.sched.calls) != 1 || r.sched.calls[0] != "edit:mine2" || r.sched.editSpec.Message == nil || *r.sched.editSpec.Message != "changed" || !r.sched.editSpec.NoLimits {
		t.Fatalf("%v %+v", r.sched.calls, r.sched.editSpec)
	}
}

func TestEditMapsEveryField(t *testing.T) {
	r := newRig(t)
	seed(r)
	_, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "mine2", "when": "tomorrow 09:00", "conditions": []string{"work.target"}, "limits": []string{"session>50"}, "no_conditions": true})
	if isErr {
		t.Fatal("refused")
	}
	s := r.sched.editSpec
	if s.When == nil || !s.When.Equal(base.Add(21*time.Hour)) || s.Active == nil || (*s.Active)[0] != "work.target" || s.Limits == nil || (*s.Limits)[0] != "session>50" || !s.NoConditions {
		t.Fatalf("%+v", s)
	}
}

func TestEditAnotherSessionsWakeupWithoutScopeIsRefusedAndDoesNotLeak(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "theirs", "message": "hijack"})
	if !isErr || strings.Contains(text, "SECRET OF OTHER") || !strings.Contains(text, "no pending wakeup") {
		t.Fatalf("%q", text)
	}
	missing, _ := r.call(t, new("me"), "edit", map[string]any{"id": "does-not-exist", "message": "x"})
	if missing != text && strings.ReplaceAll(missing, "does-not-exist", "theirs") != text {
		t.Fatalf("existence leak: foreign %q vs missing %q", text, missing)
	}
	if len(r.sched.calls) != 0 || len(r.appr.submitted) != 0 {
		t.Fatal("acted without approval")
	}
}

func TestEditAnotherSessionsWakeupWithScopeNeedsApproval(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "theirs", "session": "other", "message": "new words"})
	if isErr || len(r.sched.calls) != 0 || len(r.appr.submitted) != 1 {
		t.Fatalf("%q calls=%v", text, r.sched.calls)
	}
	q := r.appr.submitted[0]
	if q.Op != approvals.OpEdit || q.Target != "other" || q.Payload.WakeupID != "theirs" || !q.Payload.HasMessage || q.Payload.Message != "new words" || q.Requester != "me" {
		t.Fatalf("%+v", q)
	}
}

func TestRetargetingOwnWakeupToAnotherSessionNeedsApproval(t *testing.T) {
	r := newRig(t)
	seed(r)
	_, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "new_session": "other"})
	if isErr || len(r.sched.calls) != 0 || len(r.appr.submitted) != 1 {
		t.Fatalf("calls=%v submitted=%d", r.sched.calls, len(r.appr.submitted))
	}
	q := r.appr.submitted[0]
	if q.Target != "me" || q.Payload.NewSession != "other" {
		t.Fatalf("%+v", q)
	}
}

func TestEditWithScopeNamingTheWrongOwnerIsRefused(t *testing.T) {
	r := newRig(t)
	seed(r)
	if _, isErr := r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "session": "other", "message": "x"}); !isErr || len(r.appr.submitted) != 0 || len(r.sched.calls) != 0 {
		t.Fatal("a scope naming a session that does not own the wakeup must be refused")
	}
}

func TestCancelOwnMultiple(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "cancel", map[string]any{"ids": []string{"mine1", "mine2", "ghost"}})
	if isErr {
		t.Fatalf("%q", text)
	}
	if strings.Join(r.sched.calls, ",") != "cancel:mine1,cancel:mine2" {
		t.Fatalf("calls %v", r.sched.calls)
	}
	if !strings.Contains(text, "cancelled mine1") || !strings.Contains(text, "no pending wakeup ghost") {
		t.Fatalf("%q", text)
	}
}

func TestOwnChangesRefuseAWakeupMovedToAnotherSessionMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"cancel", map[string]any{"id": "mine1"}},
		{"fire", map[string]any{"id": "mine1"}},
		{"edit", map[string]any{"id": "mine1", "message": "hijacked"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			r := newRig(t)
			seed(r)
			r.sched.race = func() {
				rec := r.sched.records["mine1"]
				rec.Session = "other"
				r.sched.records["mine1"] = rec
			}
			if _, isErr := r.call(t, new("me"), tc.tool, tc.args); !isErr {
				t.Fatal("must fail once the wakeup belongs to another session")
			}
			if len(r.sched.calls) != 0 || len(r.appr.submitted) != 0 {
				t.Fatalf("calls %v, asked %v", r.sched.calls, r.appr.submitted)
			}
			if _, ok := r.sched.records["mine1"]; !ok {
				t.Fatal("the moved wakeup was removed")
			}
		})
	}
}

func TestCancelForeignIDIsRefusedWithoutScope(t *testing.T) {
	r := newRig(t)
	seed(r)
	text, isErr := r.call(t, new("me"), "cancel", map[string]any{"ids": []string{"theirs"}})
	if len(r.sched.calls) != 0 || len(r.appr.submitted) != 0 {
		t.Fatalf("acted: %v", r.sched.calls)
	}
	if !strings.Contains(text, "no pending wakeup theirs") || strings.Contains(text, "SECRET") {
		t.Fatalf("%q err=%v", text, isErr)
	}
	if _, still := r.sched.records["theirs"]; !still {
		t.Fatal("foreign wakeup cancelled")
	}
}

func TestCancelForeignWithScopeNeedsApprovalOneIDOnly(t *testing.T) {
	r := newRig(t)
	seed(r)
	if text, isErr := r.call(t, new("me"), "cancel", map[string]any{"ids": []string{"theirs", "x"}, "session": "other"}); !isErr {
		t.Fatalf("multi foreign accepted: %q", text)
	}
	text, isErr := r.call(t, new("me"), "cancel", map[string]any{"ids": []string{"theirs"}, "session": "other"})
	if isErr || len(r.appr.submitted) != 1 || len(r.sched.calls) != 0 {
		t.Fatalf("%q", text)
	}
	if q := r.appr.submitted[0]; q.Op != approvals.OpCancel || q.Target != "other" || q.Payload.WakeupID != "theirs" {
		t.Fatalf("%+v", q)
	}
}

func TestCancelAcceptsSingleIDField(t *testing.T) {
	r := newRig(t)
	seed(r)
	if _, isErr := r.call(t, new("me"), "cancel", map[string]any{"id": "mine1"}); isErr || r.sched.calls[0] != "cancel:mine1" {
		t.Fatalf("%v", r.sched.calls)
	}
}

func TestFireOwnAndForeign(t *testing.T) {
	r := newRig(t)
	seed(r)
	if _, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "mine1"}); isErr || r.sched.calls[0] != "fire:mine1" {
		t.Fatalf("%v", r.sched.calls)
	}
	r.sched.calls = nil
	if _, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "theirs"}); !isErr || len(r.sched.calls) != 0 {
		t.Fatal("fired a foreign wakeup")
	}
	if _, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "theirs", "session": "other"}); isErr || len(r.appr.submitted) != 1 || r.appr.submitted[0].Op != approvals.OpFire {
		t.Fatal("scoped foreign fire must queue approval")
	}
}

func TestWorkdirIsPerCallerAndCreated(t *testing.T) {
	r := newRig(t)
	text, isErr := r.call(t, new("me"), "workdir", map[string]any{})
	want := filepath.Join(r.dir, "me")
	if isErr || !strings.Contains(text, want) {
		t.Fatalf("%q", text)
	}
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Fatalf("not created: %v", err)
	}
	if text, isErr := r.call(t, new("me"), "workdir", map[string]any{"session": "other"}); !isErr {
		t.Fatalf("foreign workdir allowed: %q", text)
	}
}

func TestWorkdirRejectsPathLikeSessionIDs(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"../x", "a/b", "", ".."} {
		if text, isErr := r.call(t, &id, "workdir", map[string]any{}); !isErr {
			t.Errorf("caller %q accepted: %q", id, text)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.dir), "x")); err == nil {
		t.Fatal("escaped the base dir")
	}
}

func TestMalformedArgumentsAreToolErrorsNotCrashes(t *testing.T) {
	r := newRig(t)
	for _, raw := range []string{`null`, `[]`, `"x"`, `{"message": 5}`, `{"conditions": "work.target"}`, ``} {
		res, err := r.s.CallTool(context.Background(), CallParams{Server: ServerName, SessionID: new("me"), Name: "add", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Errorf("%q: protocol error %v", raw, err)
			continue
		}
		if !res.IsError {
			t.Errorf("%q accepted", raw)
		}
	}
}

func applier(r *rig) *Applier {
	return NewApplier(r.sched, fakeDates{}, func() time.Time { return base }, &fakeSessions{live: map[string]engine.State{"other": engine.StateLive, "child": engine.StateLive, "me": engine.StateLive}})
}

func TestApplierAddOnceUsesTargetAndRequester(t *testing.T) {
	r := newRig(t)
	got, err := applier(r).Apply(context.Background(), approvals.Request{Op: approvals.OpAdd, Requester: "me", Target: "other",
		Payload: approvals.Payload{Message: "m", When: base.Add(time.Hour).Unix(), Active: []string{"work.target"}}})
	if err != nil || !strings.Contains(got, "w-new") {
		t.Fatalf("%q %v", got, err)
	}
	a := r.sched.onceArgs[0]
	if a.Session != "other" || a.Creator != "me" || a.Message != "m" || a.Active[0] != "work.target" {
		t.Fatalf("%+v", a)
	}
}

func TestApplierAddRecurring(t *testing.T) {
	r := newRig(t)
	if _, err := applier(r).Apply(context.Background(), approvals.Request{Op: approvals.OpAdd, Requester: "me", Target: "other",
		Payload: approvals.Payload{Message: "m", Calendar: "Mon 09:00"}}); err != nil {
		t.Fatal(err)
	}
	if r.sched.recArgs[0].Session != "other" || r.sched.recArgs[0].Calendar != "Mon 09:00" {
		t.Fatalf("%+v", r.sched.recArgs)
	}
}

func TestApplierRefusesWhenWakeupDoesNotBelongToTarget(t *testing.T) {
	r := newRig(t)
	seed(r)
	for _, op := range []approvals.Op{approvals.OpEdit, approvals.OpCancel, approvals.OpFire} {
		_, err := applier(r).Apply(context.Background(), approvals.Request{Op: op, Requester: "me", Target: "child", Payload: approvals.Payload{WakeupID: "theirs", Message: "x", HasMessage: true}})
		if err == nil {
			t.Errorf("%s applied to a wakeup of another session", op)
		}
	}
	if len(r.sched.calls) != 0 {
		t.Fatalf("calls %v", r.sched.calls)
	}
}

func TestApplierEditCancelFire(t *testing.T) {
	r := newRig(t)
	seed(r)
	snap := approvals.SnapshotOf(r.sched.records["theirs"])
	a := applier(r)
	ctx := context.Background()
	if _, err := a.Apply(ctx, approvals.Request{Op: approvals.OpEdit, Target: "other", Payload: approvals.Payload{WakeupID: "theirs", Message: "new", HasMessage: true, NewSession: "child", NoLimits: true, Snap: snap}}); err != nil {
		t.Fatal(err)
	}
	s := r.sched.editSpec
	if s.Message == nil || *s.Message != "new" || s.Session == nil || *s.Session != "child" || !s.NoLimits {
		t.Fatalf("%+v", s)
	}
	if _, err := a.Apply(ctx, approvals.Request{Op: approvals.OpFire, Target: "other", Payload: approvals.Payload{WakeupID: "theirs", Snap: snap}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Apply(ctx, approvals.Request{Op: approvals.OpCancel, Target: "other", Payload: approvals.Payload{WakeupID: "theirs", Snap: snap}}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.sched.calls, ",") != "edit:theirs,fire:theirs,cancel:theirs" {
		t.Fatalf("%v", r.sched.calls)
	}
}

func TestApplierRejectsUnknownOp(t *testing.T) {
	r := newRig(t)
	if _, err := applier(r).Apply(context.Background(), approvals.Request{Op: "format-disk"}); err == nil {
		t.Fatal("accepted")
	}
}

func TestApplierRevalidatesTargetIsStillLive(t *testing.T) {
	r := newRig(t)
	sess := &fakeSessions{live: map[string]engine.State{"dead": engine.StateTrashed, "other": engine.StateLive}}
	a := NewApplier(r.sched, fakeDates{}, func() time.Time { return base }, sess)
	_, err := a.Apply(context.Background(), approvals.Request{Op: approvals.OpAdd, Requester: "me", Target: "dead", Payload: approvals.Payload{Message: "m", Calendar: "Mon 09:00"}})
	if err == nil || len(r.sched.calls) != 0 {
		t.Fatalf("scheduled for a trashed session: %v %v", err, r.sched.calls)
	}
	seed(r)
	snapRec := approvals.SnapshotOf(r.sched.records["theirs"])
	_, err = a.Apply(context.Background(), approvals.Request{Op: approvals.OpEdit, Target: "other", Payload: approvals.Payload{WakeupID: "theirs", NewSession: "dead", Snap: snapRec}})
	if err == nil {
		t.Fatal("retargeted to a trashed session")
	}
}

func TestForeignRequestsAreCheckedBySyntaxOnlyAndOwnOnesInFull(t *testing.T) {
	r := newRig(t)
	r.call(t, new("me"), "add", map[string]any{"session": "other", "when": "tomorrow 09:00", "message": "m", "conditions": []string{"x.target"}})
	r.call(t, new("me"), "add", map[string]any{"when": "tomorrow 09:00", "message": "m"})
	if strings.Join(r.sched.prechecks, ",") != "once:syntaxonly=true,once:syntaxonly=false" {
		t.Fatalf("%v", r.sched.prechecks)
	}
}

func TestForeignEditPrecheckIsSyntaxOnlyAndRetargetOfOwnIsForeign(t *testing.T) {
	r := newRig(t)
	seed(r)
	r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "new_session": "other"})
	r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "message": "plain own edit"})
	if strings.Join(r.sched.prechecks, ",") != "edit:syntaxonly=true,edit:syntaxonly=false" {
		t.Fatalf("%v", r.sched.prechecks)
	}
}

func TestRetargetAndForeignOpsCarryTheCurrentRecordInTheRequest(t *testing.T) {
	r := newRig(t)
	seed(r)
	r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "new_session": "other"})
	r.call(t, new("me"), "fire", map[string]any{"id": "theirs", "session": "other"})
	r.call(t, new("me"), "cancel", map[string]any{"id": "theirs", "session": "other"})
	pending := r.appr.submitted
	if len(pending) != 3 {
		t.Fatalf("%d requests", len(pending))
	}
	for _, q := range pending {
		if q.Payload.Snap == nil || q.Payload.Snap.Message == "" {
			t.Errorf("%s request has no snapshot", q.Op)
		}
		if q.Op == approvals.OpEdit && q.Payload.Snap.Message != "my secret plan" {
			t.Errorf("retarget snapshot %q", q.Payload.Snap.Message)
		}
	}
}

func TestApplyRefusesWhenTheRecordChangedAfterTheRequest(t *testing.T) {
	r := newRig(t)
	seed(r)
	snap := approvals.SnapshotOf(r.sched.records["theirs"])
	rec := r.sched.records["theirs"]
	rec.Message = "SWAPPED AFTER APPROVAL WAS ASKED"
	r.sched.records["theirs"] = rec
	for _, op := range []approvals.Op{approvals.OpEdit, approvals.OpCancel, approvals.OpFire} {
		_, err := applier(r).Apply(context.Background(), approvals.Request{Op: op, Requester: "me", Target: "other", Payload: approvals.Payload{WakeupID: "theirs", Snap: snap}})
		if err == nil || !strings.Contains(err.Error(), "changed after") {
			t.Errorf("%s: %v", op, err)
		}
	}
	_, err := applier(r).Apply(context.Background(), approvals.Request{Op: approvals.OpFire, Requester: "me", Target: "other", Payload: approvals.Payload{WakeupID: "theirs"}})
	if err == nil {
		t.Fatal("a request without a snapshot was applied")
	}
	if len(r.sched.calls) != 0 {
		t.Fatalf("calls %v", r.sched.calls)
	}
}

func TestApplyEditPassesTheRequesterAsAuthorOfTheMessage(t *testing.T) {
	r := newRig(t)
	seed(r)
	snap := approvals.SnapshotOf(r.sched.records["theirs"])
	if _, err := applier(r).Apply(context.Background(), approvals.Request{Op: approvals.OpEdit, Requester: "me", Target: "other", Payload: approvals.Payload{WakeupID: "theirs", HasMessage: true, Message: "x", Snap: snap}}); err != nil {
		t.Fatal(err)
	}
	if r.sched.editSpec.By != "me" {
		t.Fatalf("%+v", r.sched.editSpec)
	}
}

func TestOwnEditPassesTheCallerAsAuthor(t *testing.T) {
	r := newRig(t)
	seed(r)
	r.call(t, new("me"), "edit", map[string]any{"id": "mine1", "message": "changed"})
	if r.sched.editSpec.By != "me" {
		t.Fatalf("%+v", r.sched.editSpec)
	}
}

func TestProbingForeignWakeupIdsIsThrottledPerCaller(t *testing.T) {
	r := newRig(t)
	seed(r)
	for i := range maxMissesPerHour {
		text, isErr := r.call(t, new("me"), "fire", map[string]any{"id": fmt.Sprint("guess", i), "session": "other"})
		if !isErr || strings.Contains(text, "too many lookups") {
			t.Fatalf("miss %d: %q", i, text)
		}
	}
	text, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "theirs", "session": "other"})
	if !isErr || !strings.Contains(text, "too many lookups") || len(r.appr.submitted) != 0 {
		t.Fatalf("not throttled: %q %v", text, r.appr.submitted)
	}
	if _, isErr := r.call(t, new("child"), "fire", map[string]any{"id": "theirs", "session": "other"}); isErr {
		t.Fatal("throttle leaked to another caller")
	}
}

func TestOwnMissesAndHitsDoNotCountTowardsTheProbeLimit(t *testing.T) {
	r := newRig(t)
	seed(r)
	for i := range maxMissesPerHour * 2 {
		r.call(t, new("me"), "cancel", map[string]any{"id": fmt.Sprint("own", i)})
	}
	if _, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "theirs", "session": "other"}); isErr {
		t.Fatal("own misses were counted")
	}
}

func TestProbeLimitExpiresAfterAnHour(t *testing.T) {
	r := newRig(t)
	seed(r)
	clock := base
	r.s.d.Now = func() time.Time { return clock }
	for i := range maxMissesPerHour {
		r.call(t, new("me"), "fire", map[string]any{"id": fmt.Sprint("guess", i), "session": "other"})
	}
	clock = clock.Add(61 * time.Minute)
	if text, isErr := r.call(t, new("me"), "fire", map[string]any{"id": "theirs", "session": "other"}); isErr {
		t.Fatalf("still throttled: %q", text)
	}
}
