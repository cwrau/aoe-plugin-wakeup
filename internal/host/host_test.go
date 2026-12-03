package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
)

type fakeRPC struct {
	mu       sync.Mutex
	sessions string
	listErr  error
	sendErr  error
	calls    []string
	last     map[string]any
}

func (f *fakeRPC) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := json.Marshal(params)
	f.calls = append(f.calls, method+" "+string(raw))
	switch method {
	case "sessions.list":
		return json.RawMessage(f.sessions), f.listErr
	case "sessions.message.send":
		_ = json.Unmarshal(raw, &f.last)
		return json.RawMessage(`{"disposition":"sent","revived":false}`), f.sendErr
	}
	return json.RawMessage(`{}`), nil
}

const sessions = `{"sessions":[
 {"id":"live1","title":"Alpha","trashed":false,"archived":false},
 {"id":"live2","title":"Twin","trashed":false,"archived":false},
 {"id":"live3","title":"Twin","trashed":false,"archived":false},
 {"id":"trash1","title":"Gone","trashed":true,"archived":false},
 {"id":"arch1","title":"Old","trashed":false,"archived":true}
]}`

func rpcErr(kind string) error {
	return &jsonrpc.RPCError{Code: -32000, Message: "failed", Data: json.RawMessage(`{"kind":"` + kind + `"}`)}
}

func TestSessionState(t *testing.T) {
	f := &fakeRPC{sessions: sessions}
	h := New(f, nil)
	want := map[string]engine.State{"live1": engine.StateLive, "trash1": engine.StateTrashed, "arch1": engine.StateArchived, "nope": engine.StateMissing}
	for id, w := range want {
		got, err := h.SessionState(context.Background(), id)
		if err != nil || got != w {
			t.Errorf("%s: %v %v want %v", id, got, err, w)
		}
	}
}

func TestSessionStateUnreadableIsAnError(t *testing.T) {
	f := &fakeRPC{sessions: sessions, listErr: errors.New("host down")}
	if _, err := New(f, nil).SessionState(context.Background(), "live1"); err == nil {
		t.Fatal("unreadable state must be an error, never 'missing' (that would cancel the wakeup)")
	}
	f = &fakeRPC{sessions: `not json`}
	if _, err := New(f, nil).SessionState(context.Background(), "live1"); err == nil {
		t.Fatal("garbage must be an error")
	}
}

func TestSendDeliversTheMessageVerbatim(t *testing.T) {
	f := &fakeRPC{sessions: sessions}
	if err := New(f, nil).Send(context.Background(), "live1", "[Scheduled wakeup x] hi"); err != nil {
		t.Fatal(err)
	}
	if f.last["session_id"] != "live1" || f.last["message"] != "[Scheduled wakeup x] hi" {
		t.Fatalf("%v", f.last)
	}
}

func TestSendMapsErrorKinds(t *testing.T) {
	for _, kind := range []string{"session_trashed", "session_not_found", "session_archived", "ignored", "rate_limited", "worker_not_ready", "delivery_timeout"} {
		f := &fakeRPC{sendErr: rpcErr(kind)}
		err := New(f, nil).Send(context.Background(), "s", "m")
		var se *engine.SendError
		if !errors.As(err, &se) || se.Kind != kind {
			t.Errorf("%s -> %v", kind, err)
		}
	}
}

func TestQueuedKindsCountAsDelivered(t *testing.T) {
	for _, kind := range []string{"sandbox_login_required", "before_start_hook_failed"} {
		f := &fakeRPC{sendErr: rpcErr(kind)}
		if err := New(f, nil).Send(context.Background(), "s", "m"); err != nil {
			t.Errorf("%s: %v (the host queued the message)", kind, err)
		}
	}
}

func TestSendPlainErrorHasNoKind(t *testing.T) {
	f := &fakeRPC{sendErr: errors.New("pipe closed")}
	err := New(f, nil).Send(context.Background(), "s", "m")
	var se *engine.SendError
	if err == nil || (errors.As(err, &se) && se.Kind != "") {
		t.Fatalf("%v", err)
	}
}

func TestResolve(t *testing.T) {
	f := &fakeRPC{sessions: sessions}
	h := New(f, nil)
	ctx := context.Background()
	if id, err := h.Resolve(ctx, "live1"); err != nil || id != "live1" {
		t.Fatalf("by id: %q %v", id, err)
	}
	if id, err := h.Resolve(ctx, "Alpha"); err != nil || id != "live1" {
		t.Fatalf("by title: %q %v", id, err)
	}
	if _, err := h.Resolve(ctx, "Twin"); err == nil || strings.Contains(err.Error(), "live2") || strings.Contains(err.Error(), "live3") {
		t.Fatalf("ambiguous: %v", err)
	}
	for _, ref := range []string{"trash1", "Gone", "nope", "arch1", ""} {
		if id, err := h.Resolve(ctx, ref); err == nil {
			t.Errorf("%q resolved to %q", ref, id)
		}
	}
}

type fakePush struct{ calls [][]string }

func (p *fakePush) Push(_ context.Context, session, title, body string) {
	p.calls = append(p.calls, []string{session, title, body})
}

func TestNotifyShowsToastAndPushes(t *testing.T) {
	f := &fakeRPC{sessions: sessions}
	p := &fakePush{}
	New(f, p).Notify(context.Background(), "live1", "aoe-wakeup cancelled", "body text")
	joined := strings.Join(f.calls, "\n")
	if !strings.Contains(joined, `ui.notify {"body":"body text"`) || !strings.Contains(joined, `"session_id":"live1"`) {
		t.Fatalf("no toast: %s", joined)
	}
	if len(p.calls) != 1 || p.calls[0][0] != "live1" || p.calls[0][1] != "aoe-wakeup cancelled" {
		t.Fatalf("push %v", p.calls)
	}
}

func TestNotifyToleratesFailures(t *testing.T) {
	f := &fakeRPC{}
	New(f, nil).Notify(context.Background(), "s", "t", "b")
}

func TestCommandPusherSetsArtifactDirAndSurvivesDashBody(t *testing.T) {
	dir := t.TempDir()
	out := dir + "/out"
	script := dir + "/notify"
	if err := os.WriteFile(script, []byte("#!/bin/bash\necho \"dir=$AOE_ARTIFACT_DIR title=$2 body=[$3] argc=$#\" > "+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	CommandPusher{Bin: script, ArtifactBase: "/base"}.Push(context.Background(), "sess1", "T", "-dangerous body")
	got, _ := os.ReadFile(out)
	if !strings.Contains(string(got), "dir=/base/sess1 title=T body=[ -dangerous body] argc=3") {
		t.Fatalf("%s", got)
	}
	CommandPusher{Bin: script, ArtifactBase: "/base"}.Push(context.Background(), "../escape", "T", "b")
	CommandPusher{}.Push(context.Background(), "sess1", "T", "b")
}

func TestResolveErrorsDoNotRevealArchivedSessionsOrIDs(t *testing.T) {
	f := &fakeRPC{sessions: `{"sessions":[
 {"id":"live2","title":"Twin","trashed":false,"archived":false},
 {"id":"live3","title":"Twin","trashed":false,"archived":false},
 {"id":"arch1","title":"Old","trashed":false,"archived":true}]}`}
	h := New(f, nil)
	_, archived := h.Resolve(context.Background(), "Old")
	_, unknown := h.Resolve(context.Background(), "Unknown")
	_, twin := h.Resolve(context.Background(), "Twin")
	if archived == nil || unknown == nil || twin == nil {
		t.Fatal("resolved")
	}
	if strings.Contains(archived.Error(), "archived") || strings.Contains(twin.Error(), "live2") {
		t.Fatalf("%v / %v", archived, twin)
	}
	strip := func(err error, ref string) string { return strings.ReplaceAll(err.Error(), ref, "REF") }
	if strip(archived, "Old") != strip(unknown, "Unknown") || strip(twin, "Twin") != strip(unknown, "Unknown") {
		t.Fatalf("%q %q %q", archived, unknown, twin)
	}
}
