package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeHost struct {
	mu       sync.Mutex
	calls    []call
	failOn   string
	sessions string
}

type call struct {
	Method string
	Params map[string]any
}

func (h *fakeHost) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := json.Marshal(params)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	h.calls = append(h.calls, call{method, m})
	if h.failOn == method {
		return nil, errors.New("host failed")
	}
	if method == "sessions.list" {
		if h.sessions != "" {
			return json.RawMessage(h.sessions), nil
		}
		return json.RawMessage(`{"sessions":[{"id":"req","title":"Requester title"},{"id":"tgt","title":"Target title"}]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *fakeHost) count(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (h *fakeHost) last(method string) (call, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.calls) - 1; i >= 0; i-- {
		if h.calls[i].Method == method {
			return h.calls[i], true
		}
	}
	return call{}, false
}

type fakeApplier struct {
	mu      sync.Mutex
	applied []Request
	err     error
	result  string
}

func (a *fakeApplier) Apply(_ context.Context, r Request) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = append(a.applied, r)
	if a.err != nil {
		return "", a.err
	}
	return a.result, nil
}

type fakeMessenger struct {
	mu   sync.Mutex
	sent []string
}

func (m *fakeMessenger) Send(_ context.Context, session, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, session+"|"+text)
	return nil
}

type fx struct {
	svc  *Service
	host *fakeHost
	app  *fakeApplier
	msg  *fakeMessenger
	now  time.Time
	dir  string
}

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{host: &fakeHost{}, app: &fakeApplier{result: "scheduled w1"}, msg: &fakeMessenger{}, now: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC), dir: t.TempDir()}
	f.svc = NewService(Config{
		Host: f.host, Applier: f.app, Messenger: f.msg,
		Path: filepath.Join(f.dir, "approvals.json"),
		Now:  func() time.Time { return f.now },
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := f.svc.Load(); err != nil {
		t.Fatal(err)
	}
	return f
}

func addReq(msg string) Request {
	return Request{Op: OpAdd, Requester: "req", Target: "tgt", Payload: Payload{Message: msg, Calendar: "Mon 09:00"}}
}

func params(id string, extra map[string]any) json.RawMessage {
	m := map[string]any{"id": id, "origin": "dashboard"}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func (f *fx) submit(t *testing.T, msg string) Request {
	t.Helper()
	r, err := f.svc.Submit(context.Background(), addReq(msg))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSubmitReturnsImmediatelyAndAppliesNothing(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "do the thing")
	if r.ID == "" || r.ExpiresAt.IsZero() || r.Op != OpAdd {
		t.Fatalf("%+v", r)
	}
	if len(f.app.applied) != 0 || len(f.msg.sent) != 0 {
		t.Fatalf("applied=%v sent=%v", f.app.applied, f.msg.sent)
	}
	if f.host.count("ui.notify") != 1 {
		t.Fatalf("toast count %d", f.host.count("ui.notify"))
	}
	n, _ := f.host.last("ui.notify")
	if n.Params["session_id"] != "req" || !strings.Contains(n.Params["body"].(string), "do the thing") {
		t.Fatalf("toast %+v", n.Params)
	}
	link, _ := n.Params["link"].(map[string]any)
	if link["page"] != PageID || link["value"] != r.ID {
		t.Fatalf("toast link %+v", n.Params["link"])
	}
}

func TestOnlyDashboardOriginDecides(t *testing.T) {
	for _, origin := range []string{"socket", "token", "", "Dashboard", "dashboard "} {
		t.Run("origin="+origin, func(t *testing.T) {
			f := newFx(t)
			r := f.submit(t, "m")
			f.svc.HandleAction(context.Background(), MethodDeny, params(r.ID, map[string]any{"origin": origin}))
			f.svc.HandleAction(context.Background(), MethodArm, params(r.ID, map[string]any{"origin": origin}))
			f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"origin": origin, "confirmed": true}))
			if len(f.app.applied) != 0 || len(f.msg.sent) != 0 || len(f.svc.Pending()) != 1 {
				t.Fatalf("decided by origin %q: applied=%v sent=%v pending=%d", origin, f.app.applied, f.msg.sent, len(f.svc.Pending()))
			}
		})
	}
}

func TestMissingOriginFieldIsRefused(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	raw, _ := json.Marshal(map[string]any{"id": r.ID, "confirmed": true})
	f.svc.HandleAction(context.Background(), MethodApprove, raw)
	if len(f.app.applied) != 0 {
		t.Fatal("approved without an origin")
	}
}

func TestApproveNeedsArmFirstUnlessConfirmedFlag(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, nil))
	if len(f.app.applied) != 0 {
		t.Fatal("approved without arming")
	}
	f.svc.HandleAction(context.Background(), MethodArm, params(r.ID, nil))
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, nil))
	if len(f.app.applied) != 1 {
		t.Fatalf("applied %d", len(f.app.applied))
	}
}

func TestArmExpires(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodArm, params(r.ID, nil))
	f.now = f.now.Add(31 * time.Second)
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, nil))
	if len(f.app.applied) != 0 {
		t.Fatal("stale arm accepted")
	}
}

func TestApproveAppliesExactlyTheStoredRequestAndMessagesRequester(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "the exact message")
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"confirmed": true, "message": "evil override", "target": "other"}))
	if len(f.app.applied) != 1 {
		t.Fatalf("applied %d", len(f.app.applied))
	}
	got := f.app.applied[0]
	if got.Payload.Message != "the exact message" || got.Target != "tgt" || got.Requester != "req" {
		t.Fatalf("applied %+v: UI params must never change what is applied", got)
	}
	if len(f.msg.sent) != 1 || !strings.HasPrefix(f.msg.sent[0], "req|[aoe-wakeup approval "+r.ID+"] Approved: scheduled w1") {
		t.Fatalf("sent %q", f.msg.sent)
	}
	if len(f.svc.Pending()) != 0 || f.svc.History()[0].Outcome != "approved" {
		t.Fatalf("history %+v", f.svc.History())
	}
}

func TestApproveTwiceAppliesOnce(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	for range 3 {
		f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"confirmed": true}))
	}
	if len(f.app.applied) != 1 {
		t.Fatalf("applied %d times", len(f.app.applied))
	}
}

func TestApplyFailureIsReportedToRequester(t *testing.T) {
	f := newFx(t)
	f.app.err = errors.New("unit gone")
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"confirmed": true}))
	if len(f.msg.sent) != 1 || !strings.Contains(f.msg.sent[0], "Approved, but it failed: unit gone") {
		t.Fatalf("sent %q", f.msg.sent)
	}
	if f.svc.History()[0].Outcome != "failed" {
		t.Fatalf("history %+v", f.svc.History())
	}
}

func TestDenyMessagesRequesterWithCleanReason(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodDeny, params(r.ID, map[string]any{"reason": "no\x00thanks\nreally " + strings.Repeat("x", 300)}))
	if len(f.app.applied) != 0 || len(f.msg.sent) != 1 {
		t.Fatalf("applied=%v sent=%v", f.app.applied, f.msg.sent)
	}
	s := f.msg.sent[0]
	if !strings.HasPrefix(s, "req|[aoe-wakeup approval "+r.ID+"] Denied by the user: no thanks really ") || strings.ContainsAny(s, "\x00\n") {
		t.Fatalf("sent %q", s)
	}
	if len([]rune(strings.TrimPrefix(s, "req|[aoe-wakeup approval "+r.ID+"] Denied by the user: "))) > 200 {
		t.Fatal("reason not capped")
	}
}

func TestDenyWithoutReasonStillSaysDenied(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodDeny, params(r.ID, nil))
	if len(f.msg.sent) != 1 || !strings.HasSuffix(f.msg.sent[0], "Denied by the user.") {
		t.Fatalf("sent %q", f.msg.sent)
	}
}

func TestUnknownOrMalformedIDsAreIgnored(t *testing.T) {
	f := newFx(t)
	f.submit(t, "m")
	for _, id := range []string{"", "nope", "../x", strings.Repeat("a", 200)} {
		f.svc.HandleAction(context.Background(), MethodApprove, params(id, map[string]any{"confirmed": true}))
		f.svc.HandleAction(context.Background(), MethodDeny, params(id, nil))
	}
	f.svc.HandleAction(context.Background(), MethodApprove, json.RawMessage(`[1]`))
	f.svc.HandleAction(context.Background(), "approval.bogus", params("x", nil))
	if len(f.app.applied) != 0 || len(f.msg.sent) != 0 || len(f.svc.Pending()) != 1 {
		t.Fatal("something was decided")
	}
}

func TestExpiryDeniesAndMessagesRequester(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.now = r.ExpiresAt.Add(time.Second)
	f.svc.ExpireDue(context.Background())
	if len(f.svc.Pending()) != 0 || len(f.msg.sent) != 1 || !strings.Contains(f.msg.sent[0], "Expired without a decision") {
		t.Fatalf("pending=%d sent=%q", len(f.svc.Pending()), f.msg.sent)
	}
	if f.svc.History()[0].Outcome != "expired" {
		t.Fatalf("%+v", f.svc.History())
	}
	f.svc.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"confirmed": true}))
	if len(f.app.applied) != 0 {
		t.Fatal("expired request approved")
	}
}

func TestSubmitCapsPerRequesterAndGlobally(t *testing.T) {
	f := newFx(t)
	for i := range MaxPerRequester {
		if _, err := f.svc.Submit(context.Background(), addReq("m")); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := f.svc.Submit(context.Background(), addReq("m")); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("per-requester cap: %v", err)
	}
	for i := range MaxPending - MaxPerRequester {
		r := addReq("m")
		r.Requester = "other" + string(rune('a'+i))
		if _, err := f.svc.Submit(context.Background(), r); err != nil {
			t.Fatalf("other %d: %v", i, err)
		}
	}
	r := addReq("m")
	r.Requester = "someone-else"
	if _, err := f.svc.Submit(context.Background(), r); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("global cap: %v", err)
	}
}

func TestSubmitRejectsOversizedMessage(t *testing.T) {
	f := newFx(t)
	if _, err := f.svc.Submit(context.Background(), addReq(strings.Repeat("x", MaxMessageBytes+1))); err == nil {
		t.Fatal("oversized accepted")
	}
	if _, err := f.svc.Submit(context.Background(), addReq(strings.Repeat("x", MaxMessageBytes))); err != nil {
		t.Fatalf("max size rejected: %v", err)
	}
}

func TestPendingSurvivesRestartWithFullPayload(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "keep me")
	f.svc.HandleAction(context.Background(), MethodDeny, params(f.submit(t, "gone").ID, nil))

	again := NewService(Config{Host: f.host, Applier: f.app, Messenger: f.msg, Path: filepath.Join(f.dir, "approvals.json"),
		Now: func() time.Time { return f.now }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := again.Load(); err != nil {
		t.Fatal(err)
	}
	p := again.Pending()
	if len(p) != 1 || p[0].ID != r.ID || p[0].Payload.Message != "keep me" || p[0].Payload.Calendar != "Mon 09:00" {
		t.Fatalf("pending after restart: %+v", p)
	}
	if len(again.History()) != 1 {
		t.Fatalf("history after restart: %+v", again.History())
	}
	again.Start(context.Background())
	again.HandleAction(context.Background(), MethodApprove, params(r.ID, map[string]any{"confirmed": true}))
	if len(f.app.applied) != 1 {
		t.Fatal("restored request cannot be approved")
	}
}

func TestPublishPushesChipBadgePaneAndPage(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	set := map[string]bool{}
	f.host.mu.Lock()
	for _, c := range f.host.calls {
		if c.Method == "ui.state.set" {
			set[c.Params["slot"].(string)+"/"+c.Params["id"].(string)] = true
			if s, ok := c.Params["session_id"]; ok && s != "req" {
				t.Errorf("badge for session %v", s)
			}
		}
	}
	f.host.mu.Unlock()
	for _, want := range []string{"header-start/pending", "row-badge/approval", "pane/approvals", "page/wakeups"} {
		if !set[want] {
			t.Errorf("not pushed: %s (%v)", want, set)
		}
	}
	f.svc.HandleAction(context.Background(), MethodDeny, params(r.ID, nil))
	if f.host.count("ui.state.remove") < 3 {
		t.Fatalf("chip, badge and pane not cleared: %d removes", f.host.count("ui.state.remove"))
	}
}

func TestUnchangedStateIsNotPushedAgain(t *testing.T) {
	f := newFx(t)
	f.submit(t, "m")
	before := f.host.count("ui.state.set")
	f.svc.HandleAction(context.Background(), MethodRefresh, json.RawMessage(`{"origin":"dashboard"}`))
	if f.host.count("ui.state.set") != before {
		t.Fatal("re-pushed identical state")
	}
}

func TestActionsAreProcessedInOrderThroughTheQueue(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)
	f.svc.Enqueue(MethodArm, params(r.ID, nil))
	f.svc.Enqueue(MethodApprove, params(r.ID, nil))
	f.svc.Flush()
	if len(f.app.applied) != 1 {
		t.Fatalf("arm then approve in order must apply once, got %d", len(f.app.applied))
	}
}

func TestToastFailureDoesNotLoseTheRequest(t *testing.T) {
	f := newFx(t)
	f.host.failOn = "ui.notify"
	r := f.submit(t, "m")
	if len(f.svc.Pending()) != 1 || r.ID == "" {
		t.Fatal("request lost")
	}
}

func (f *fx) pageState(t *testing.T) map[string]any {
	t.Helper()
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	for i := len(f.host.calls) - 1; i >= 0; i-- {
		c := f.host.calls[i]
		if c.Method == "ui.state.set" && c.Params["slot"] == SlotPage {
			p, _ := c.Params["payload"].(map[string]any)
			sec, _ := p["approvals"].(map[string]any)
			return sec
		}
	}
	t.Fatal("no page state pushed")
	return nil
}

func TestRefusedOriginIsShownOnThePageAndToasted(t *testing.T) {
	for _, method := range []string{MethodArm, MethodApprove, MethodDeny} {
		for _, origin := range []string{"token", "socket", ""} {
			t.Run(method+"/"+origin, func(t *testing.T) {
				f := newFx(t)
				r := f.submit(t, "m")
				toasts := f.host.count("ui.notify")
				f.svc.HandleAction(context.Background(), method, params(r.ID, map[string]any{"origin": origin, "confirmed": true}))
				ref, _ := f.pageState(t)["refusal"].(map[string]any)
				if ref == nil || ref["origin"] != origin || ref["method"] != method {
					t.Fatalf("page shows no refusal: %v", f.pageState(t))
				}
				if f.host.count("ui.notify") != toasts+1 {
					t.Fatal("no toast for the refusal")
				}
				if len(f.app.applied) != 0 || len(f.svc.Pending()) != 1 {
					t.Fatal("refused action took effect")
				}
			})
		}
	}
}

func TestRefusalClearsAfterADashboardAction(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "m")
	f.svc.HandleAction(context.Background(), MethodArm, params(r.ID, map[string]any{"origin": "token"}))
	f.svc.HandleAction(context.Background(), MethodArm, params(r.ID, nil))
	if f.pageState(t)["refusal"] != nil {
		t.Fatalf("stale refusal: %v", f.pageState(t))
	}
}
