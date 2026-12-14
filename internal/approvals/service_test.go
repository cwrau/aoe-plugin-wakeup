package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
)

type fakeHost struct {
	mu       sync.Mutex
	calls    []call
	sessions string
	outcome  string
	rpcErr   *jsonrpc.RPCError
	failOn   string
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
	switch method {
	case "sessions.list":
		if h.sessions != "" {
			return json.RawMessage(h.sessions), nil
		}
		return json.RawMessage(`{"sessions":[{"id":"req","title":"Requester title"},{"id":"tgt","title":"Target title"}]}`), nil
	case ConfirmMethod:
		if h.rpcErr != nil {
			return nil, fmt.Errorf("%s: %w", method, h.rpcErr)
		}
		return json.RawMessage(fmt.Sprintf(`{"prompt_id":"17","outcome":%q}`, h.outcome)), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *fakeHost) all(method string) []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []call
	for _, c := range h.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

type fakeApplier struct {
	mu      sync.Mutex
	applied []Request
	err     error
}

func (a *fakeApplier) Apply(_ context.Context, r Request) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = append(a.applied, r)
	if a.err != nil {
		return "", a.err
	}
	return "scheduled w1", nil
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
	path string
}

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{host: &fakeHost{outcome: "accepted"}, app: &fakeApplier{}, msg: &fakeMessenger{}, path: filepath.Join(t.TempDir(), "approvals.json")}
	f.svc = NewService(Config{
		Host: f.host, Applier: f.app, Messenger: f.msg, Path: f.path,
		Now: func() time.Time { return t0 },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := f.svc.Load(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fx) decisionsPage(t *testing.T) map[string]any {
	t.Helper()
	sets := f.host.all("ui.state.set")
	for _, set := range slices.Backward(sets) {
		if set.Params["slot"] == "page" {
			p, _ := set.Params["payload"].(map[string]any)
			sec, _ := p["decisions"].(map[string]any)
			return sec
		}
	}
	t.Fatal("no page state pushed")
	return nil
}

func TestAcceptedAsksOnceInTheCallersCallAndAppliesExactlyTheRequest(t *testing.T) {
	f := newFx(t)
	r := addRequest("check the deploy")
	text, isErr := f.svc.Ask(context.Background(), "h-42", r)
	if isErr || !strings.Contains(text, "Approved by the user") || !strings.Contains(text, "scheduled w1") {
		t.Fatalf("%v %q", isErr, text)
	}
	asks := f.host.all(ConfirmMethod)
	if len(asks) != 1 || asks[0].Params["request_id"] != "h-42" {
		t.Fatalf("%v", asks)
	}
	if _, has := asks[0].Params["session_id"]; has {
		t.Fatal("the prompt names a session: the host must take it from the call")
	}
	if len(f.app.applied) != 1 || f.app.applied[0].Payload.Message != "check the deploy" || f.app.applied[0].Requester != "req" {
		t.Fatalf("%+v", f.app.applied)
	}
	h := f.svc.History()
	if len(h) != 1 || h[0].Outcome != "approved" {
		t.Fatalf("%+v", h)
	}
	if len(f.msg.sent) != 0 {
		t.Fatalf("the decision goes back in the tool result, not as a message: %v", f.msg.sent)
	}
}

func TestEveryOtherOutcomeAppliesNothing(t *testing.T) {
	for outcome, want := range map[string]string{
		"denied":      "Denied by the user",
		"timed_out":   "No answer within 5 minutes",
		"cancelled":   "withdrawn",
		"unavailable": "no longer available",
		"something":   "unexpected answer",
	} {
		t.Run(outcome, func(t *testing.T) {
			f := newFx(t)
			f.host.outcome = outcome
			text, isErr := f.svc.Ask(context.Background(), "h-1", addRequest("m"))
			if !isErr || !strings.Contains(text, want) || !strings.Contains(text, "nothing was done") {
				t.Fatalf("%v %q", isErr, text)
			}
			if len(f.app.applied) != 0 {
				t.Fatal("applied without an Allow")
			}
		})
	}
}

func TestApplyFailureAfterAllowIsAnError(t *testing.T) {
	f := newFx(t)
	f.app.err = errors.New("wakeup w1 changed after the approval was requested")
	text, isErr := f.svc.Ask(context.Background(), "h-1", addRequest("m"))
	if !isErr || !strings.Contains(text, "Approved by the user, but it failed") || !strings.Contains(text, "changed after") {
		t.Fatalf("%v %q", isErr, text)
	}
	if h := f.svc.History(); h[0].Outcome != "failed" {
		t.Fatalf("%+v", h)
	}
}

func TestHostRefusalsAreExplainedAndNothingIsApplied(t *testing.T) {
	for kind, want := range map[string]string{
		"rate_limited":        "try again in 90 s",
		"too_many_pending":    "already waits",
		"capability_missing":  "mcp.confirm",
		"no_session":          "AoE session",
		"session_unavailable": "no longer available",
		"weird":               "weird",
	} {
		t.Run(kind, func(t *testing.T) {
			f := newFx(t)
			data, _ := json.Marshal(map[string]any{"kind": kind, "retry_after_s": 90})
			f.host.rpcErr = &jsonrpc.RPCError{Code: -32000, Message: "refused", Data: data}
			text, isErr := f.svc.Ask(context.Background(), "h-1", addRequest("m"))
			if !isErr || !strings.Contains(text, want) || !strings.Contains(text, "nothing was done") {
				t.Fatalf("%v %q", isErr, text)
			}
			if len(f.app.applied) != 0 || len(f.svc.History()) != 0 {
				t.Fatal("a refused prompt left a trace or applied")
			}
		})
	}
}

func TestBadRequestsAreRefusedBeforeAsking(t *testing.T) {
	f := newFx(t)
	for name, r := range map[string]Request{
		"hidden":     addRequest("a‮b"),
		"too long":   addRequest(strings.Repeat("x", MaxMessageBytes+1)),
		"no target":  {Op: OpAdd, Requester: "req", Payload: Payload{Message: "m"}},
		"unknown op": {Op: "drop", Requester: "req", Target: "tgt"},
	} {
		if _, isErr := f.svc.Ask(context.Background(), "h-1", r); !isErr {
			t.Errorf("%s accepted", name)
		}
	}
	if _, isErr := f.svc.Ask(context.Background(), "", addRequest("m")); !isErr {
		t.Error("asked without a call id")
	}
	if n := len(f.host.all(ConfirmMethod)); n != 0 {
		t.Fatalf("asked %d times", n)
	}
}

func TestTrashedTargetIsShownAsTextNotAsALink(t *testing.T) {
	f := newFx(t)
	f.host.sessions = `{"sessions":[{"id":"req"},{"id":"tgt","trashed":true}]}`
	f.svc.Ask(context.Background(), "h-1", addRequest("m"))
	p := f.host.all(ConfirmMethod)[0].Params
	if p["sessions"] != nil {
		t.Fatalf("%v", p["sessions"])
	}
}

func TestSessionListFailureStillAsksWithoutLinks(t *testing.T) {
	f := newFx(t)
	f.host.failOn = "sessions.list"
	if _, isErr := f.svc.Ask(context.Background(), "h-1", addRequest("m")); isErr {
		t.Fatal("refused")
	}
	if p := f.host.all(ConfirmMethod)[0].Params; p["sessions"] != nil {
		t.Fatalf("%v", p["sessions"])
	}
}

func TestStoredRequestsFromTheOldQueueAreDroppedWithOneMessageEach(t *testing.T) {
	f := newFx(t)
	old := map[string]any{
		"pending": []Request{
			{ID: "aa11", Op: OpAdd, Requester: "req", Target: "tgt", Payload: Payload{Message: "old ask"}},
			{ID: "bb22", Op: OpCancel, Requester: "other", Target: "tgt", Payload: Payload{WakeupID: "w1"}},
		},
		"history": []Decision{{ID: "cc33", Outcome: "approved", Summary: "earlier"}},
	}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(f.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	g := newFx(t)
	g.svc.cfg.Path = f.path
	if err := g.svc.Load(); err != nil {
		t.Fatal(err)
	}
	g.svc.Start(context.Background())
	if len(g.msg.sent) != 2 || !strings.HasPrefix(g.msg.sent[0], "req|") || !strings.Contains(g.msg.sent[0], "aa11") || !strings.Contains(g.msg.sent[0], "ask again") {
		t.Fatalf("%v", g.msg.sent)
	}
	h := g.svc.History()
	if len(h) != 3 || h[0].Outcome != "dropped" || h[2].ID != "cc33" {
		t.Fatalf("%+v", h)
	}
	data, _ := os.ReadFile(f.path)
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if _, kept := stored["pending"]; kept {
		t.Fatalf("old queue kept: %s", data)
	}
	again := newFx(t)
	again.svc.cfg.Path = f.path
	if err := again.svc.Load(); err != nil {
		t.Fatal(err)
	}
	again.svc.Start(context.Background())
	if len(again.msg.sent) != 0 {
		t.Fatalf("told twice: %v", again.msg.sent)
	}
}

func TestPublishShowsDecisionsAndNoApprovalUI(t *testing.T) {
	f := newFx(t)
	f.svc.Start(context.Background())
	f.host.outcome = "denied"
	f.svc.Ask(context.Background(), "h-1", addRequest("m"))
	hist, _ := f.decisionsPage(t)["history"].([]any)
	if len(hist) != 1 || hist[0].(map[string]any)["outcome"] != "denied" {
		t.Fatalf("%v", f.decisionsPage(t))
	}
	for _, c := range f.host.all("ui.state.set") {
		if c.Params["slot"] != "page" {
			t.Fatalf("approval UI pushed: %v", c.Params)
		}
	}
	if n := len(f.host.all("ui.notify")); n != 0 {
		t.Fatalf("%d toasts", n)
	}
}

func TestHistoryIsKeptAcrossRestarts(t *testing.T) {
	f := newFx(t)
	f.svc.Ask(context.Background(), "h-1", addRequest("m"))
	g := newFx(t)
	g.svc.cfg.Path = f.path
	if err := g.svc.Load(); err != nil {
		t.Fatal(err)
	}
	if h := g.svc.History(); len(h) != 1 || h[0].Outcome != "approved" {
		t.Fatalf("%+v", h)
	}
}
