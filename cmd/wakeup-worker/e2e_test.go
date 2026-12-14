package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
)

type seenCall struct {
	Method string
	Params map[string]any
}

type hostSim struct {
	t        *testing.T
	toWorker *io.PipeWriter
	nextID   atomic.Int64

	mu       sync.Mutex
	seen     []seenCall
	pending  map[string]chan json.RawMessage
	sessions string
	sendErr  string
	outcome  string
	confErr  string
	cancel   context.CancelFunc
	done     chan struct{}
	stateDir string
	readErr  error
}

func (h *hostSim) record(method string, params map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, seenCall{method, params})
}

func (h *hostSim) calls(method string) []seenCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []seenCall
	for _, c := range h.seen {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (h *hostSim) messagesTo(session string) []string {
	var out []string
	for _, c := range h.calls("sessions.message.send") {
		if c.Params["session_id"] == session {
			out = append(out, c.Params["message"].(string))
		}
	}
	return out
}

func (h *hostSim) setOutcome(o string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.outcome = o
}

func (h *hostSim) setConfirmError(kind string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.confErr = kind
}

func (h *hostSim) answer(env map[string]json.RawMessage) (any, map[string]any) {
	var params map[string]any
	_ = json.Unmarshal(env["params"], &params)
	var method string
	_ = json.Unmarshal(env["method"], &method)
	h.record(method, params)
	switch method {
	case "config.get":
		if params["key"] == "notify_command" {
			return map[string]any{"value": ""}, nil
		}
		return map[string]any{"value": nil}, nil
	case "sessions.list":
		h.mu.Lock()
		defer h.mu.Unlock()
		return json.RawMessage(h.sessions), nil
	case "sessions.message.send":
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.sendErr != "" {
			return nil, map[string]any{"code": -32000, "message": "failed", "data": map[string]any{"kind": h.sendErr}}
		}
		return map[string]any{"disposition": "sent", "revived": false}, nil
	case "mcp.call.confirm":
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.confErr != "" {
			return nil, map[string]any{"code": -32000, "message": "refused", "data": map[string]any{"kind": h.confErr}}
		}
		outcome := h.outcome
		if outcome == "" {
			outcome = "accepted"
		}
		return map[string]any{"prompt_id": "1", "outcome": outcome}, nil
	}
	return map[string]any{}, nil
}

const sessionsJSON = `{"sessions":[
 {"id":"me","title":"Me","trashed":false,"archived":false},
 {"id":"other","title":"Other","trashed":false,"archived":false},
 {"id":"gone","title":"Gone","trashed":true,"archived":false}]}`

func startWorker(t *testing.T, stateDir string, sessions string) *hostSim {
	t.Helper()
	workerOutR, workerOutW := io.Pipe()
	hostOutR, hostOutW := io.Pipe()
	h := &hostSim{t: t, toWorker: hostOutW, pending: map[string]chan json.RawMessage{}, sessions: sessions, done: make(chan struct{}), stateDir: stateDir}

	conn := jsonrpc.NewConn(workerOutW)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	getenv := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return stateDir
		case "XDG_CONFIG_HOME":
			return filepath.Join(stateDir, "config")
		case "HOME":
			return stateDir
		}
		return ""
	}
	app := wire(conn, Options{Getenv: getenv, Logger: logger, NoUnitWatch: true})
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { _ = conn.Serve(ctx, hostOutR); close(h.done) }()
	go app.Run(ctx)

	go func() {
		sc := bufio.NewScanner(workerOutR)
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		for sc.Scan() {
			var env map[string]json.RawMessage
			if json.Unmarshal(sc.Bytes(), &env) != nil {
				continue
			}
			if _, isReq := env["method"]; isReq {
				result, rpcErr := h.answer(env)
				msg := map[string]any{"jsonrpc": "2.0", "id": env["id"]}
				if rpcErr != nil {
					msg["error"] = rpcErr
				} else {
					msg["result"] = result
				}
				line, _ := json.Marshal(msg)
				_, _ = hostOutW.Write(append(line, '\n'))
				continue
			}
			var id string
			_ = json.Unmarshal(env["id"], &id)
			h.mu.Lock()
			ch := h.pending[id]
			h.mu.Unlock()
			if ch != nil {
				if e, bad := env["error"]; bad && string(e) != "null" {
					ch <- json.RawMessage(`{"__error":` + string(e) + `}`)
				} else {
					ch <- env["result"]
				}
			}
		}
		if err := sc.Err(); err != nil {
			h.mu.Lock()
			h.readErr = err
			h.mu.Unlock()
		}
	}()
	t.Cleanup(h.stop)
	return h
}

func (h *hostSim) stop() {
	h.cancel()
	_ = h.toWorker.Close()
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
	}
	h.mu.Lock()
	err := h.readErr
	h.mu.Unlock()
	if err != nil {
		h.t.Errorf("reading the worker's output: %v", err)
	}
}

func (h *hostSim) request(method string, params any) json.RawMessage {
	h.t.Helper()
	id := fmt.Sprintf("h-%d", h.nextID.Add(1))
	ch := make(chan json.RawMessage, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if _, err := h.toWorker.Write(append(line, '\n')); err != nil {
		h.t.Fatal(err)
	}
	select {
	case res := <-ch:
		return res
	case <-time.After(10 * time.Second):
		h.t.Fatalf("no reply to %s", method)
	}
	return nil
}

func (h *hostSim) notify(method string, params any) {
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	_, _ = h.toWorker.Write(append(line, '\n'))
}

func (h *hostSim) tool(session *string, name string, args any) (string, bool) {
	h.t.Helper()
	raw := h.request("mcp.tools.call", map[string]any{"server": "wakeup", "session_id": session, "name": name, "arguments": args})
	var res struct {
		Content []struct{ Text string }
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || len(res.Content) == 0 {
		h.t.Fatalf("bad tool result %s: %v", raw, err)
	}
	return res.Content[0].Text, res.IsError
}

func eventually(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func sp(s string) *string { return &s }

func recordFiles(t *testing.T, stateDir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(stateDir, "aoe-plugin-wakeup", "records", "*.json"))
	return m
}

func TestServersAndToolsAreOffered(t *testing.T) {
	h := startWorker(t, t.TempDir(), sessionsJSON)
	var servers []map[string]any
	_ = json.Unmarshal(h.request("mcp.session.servers", map[string]any{"session_id": "me", "agent": "claude", "sandboxed": true}), &servers)
	if len(servers) != 1 || servers[0]["name"] != "wakeup" || servers[0]["prefix"] != false {
		t.Fatalf("%v", servers)
	}
	var tools struct{ Tools []struct{ Name string } }
	_ = json.Unmarshal(h.request("mcp.tools.list", map[string]any{"server": "wakeup", "session_id": "me"}), &tools)
	if len(tools.Tools) != 6 {
		t.Fatalf("%+v", tools)
	}
}

func TestServersListIsSideEffectFree(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	for name, params := range map[string]map[string]any{
		"no session": {"agent": "claude", "sandboxed": false, "profile": "default", "cwd": "/work"},
		"session":    {"agent": "claude", "sandboxed": true, "profile": "default", "cwd": "/work", "session_id": "me"},
	} {
		var servers []map[string]any
		if err := json.Unmarshal(h.request("mcp.servers.list", params), &servers); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(servers) != 1 || servers[0]["name"] != "wakeup" || servers[0]["prefix"] != false {
			t.Fatalf("%s: %v", name, servers)
		}
	}
	if n := len(recordFiles(t, dir)); n != 0 {
		t.Fatalf("records written: %d", n)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("state written: %v", entries)
	}
}

func TestDaemonTokenCallIsRefused(t *testing.T) {
	h := startWorker(t, t.TempDir(), sessionsJSON)
	text, isErr := h.tool(nil, "list", map[string]any{})
	if !isErr || !strings.Contains(text, "no session identity") {
		t.Fatalf("%q", text)
	}
}

func TestOwnWakeupFiresThroughTheRealTimerAndRetires(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	text, isErr := h.tool(sp("me"), "add", map[string]any{"when": "now + 2 seconds", "message": "ping me"})
	if isErr {
		t.Fatalf("%q", text)
	}
	if len(recordFiles(t, dir)) != 1 {
		t.Fatal("record not persisted")
	}
	eventually(t, "delivery", 10*time.Second, func() bool { return len(h.messagesTo("me")) == 1 })
	msg := h.messagesTo("me")[0]
	if !strings.HasPrefix(msg, "[Scheduled wakeup ") || !strings.HasSuffix(msg, "] ping me") {
		t.Fatalf("%q", msg)
	}
	eventually(t, "retire", 2*time.Second, func() bool { return len(recordFiles(t, dir)) == 0 })
	done, _ := filepath.Glob(filepath.Join(dir, "aoe-plugin-wakeup", "records", "done", "*.json"))
	if len(done) != 1 {
		t.Fatalf("done %v", done)
	}
}

func TestWakeupSurvivesWorkerRestartAndOverdueOnesFireAtStart(t *testing.T) {
	dir := t.TempDir()
	h1 := startWorker(t, dir, sessionsJSON)
	if _, isErr := h1.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "later"}); isErr {
		t.Fatal("add failed")
	}
	h1.stop()

	rec := map[string]any{"id": "overdue1", "session": "other", "message": "was due while down", "created": "c", "when": time.Now().Add(-time.Hour).Unix()}
	b, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, "aoe-plugin-wakeup", "records", "overdue1.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	h2 := startWorker(t, dir, sessionsJSON)
	eventually(t, "overdue delivery", 10*time.Second, func() bool { return len(h2.messagesTo("other")) == 1 })
	if m := h2.messagesTo("other")[0]; !strings.Contains(m, "Scheduled wakeup overdue1") || !strings.Contains(m, "delayed since") || !strings.HasSuffix(m, "was due while down") {
		t.Fatalf("%q", m)
	}
	text, _ := h2.tool(sp("me"), "list", map[string]any{})
	if !strings.Contains(text, "later") || strings.Contains(text, "was due while down") {
		t.Fatalf("%s", text)
	}
}

func TestGoneSessionCancelsAtFireTime(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	marker := filepath.Join(bin, "pushed")
	if err := os.WriteFile(filepath.Join(bin, "agent-notification"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Cleanup(func() {
		if _, err := os.Stat(marker); err == nil {
			t.Error("the test ran the real push command")
		}
	})
	h := startWorker(t, dir, sessionsJSON)
	_ = os.MkdirAll(filepath.Join(dir, "aoe-plugin-wakeup", "records"), 0o700)
	h.stop()
	rec := map[string]any{"id": "gone1", "session": "gone", "message": "m", "created": "c", "when": time.Now().Add(-time.Minute).Unix()}
	b, _ := json.Marshal(rec)
	_ = os.WriteFile(filepath.Join(dir, "aoe-plugin-wakeup", "records", "gone1.json"), b, 0o600)
	h2 := startWorker(t, dir, sessionsJSON)
	eventually(t, "cancel", 10*time.Second, func() bool { return len(h2.calls("ui.notify")) >= 1 })
	if len(h2.messagesTo("gone")) != 0 {
		t.Fatal("sent to a trashed session")
	}
	done, _ := os.ReadFile(filepath.Join(dir, "aoe-plugin-wakeup", "records", "done", "gone1.json"))
	if !strings.Contains(string(done), "cancelled: session trashed") {
		t.Fatalf("%s", done)
	}
}

func TestCrossSessionAddAsksTheUserInsideTheCallAndSchedulesOnAllow(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	text, isErr := h.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "please check the thing", "session": "other"})
	if isErr || !strings.HasPrefix(text, "Approved by the user: scheduled ") {
		t.Fatalf("%q", text)
	}
	asks := h.calls("mcp.call.confirm")
	if len(asks) != 1 {
		t.Fatalf("%d prompts", len(asks))
	}
	p := asks[0].Params
	if p["request_id"] != fmt.Sprintf("h-%d", h.nextID.Load()) || p["session_id"] != nil {
		t.Fatalf("prompt not bound to the tool call: %v", p)
	}
	if v, _ := p["verbatim"].(map[string]any); v["text"] != "please check the thing" {
		t.Fatalf("%v", p)
	}
	if s, _ := p["sessions"].([]any); len(s) != 1 || s[0].(map[string]any)["session_id"] != "other" {
		t.Fatalf("%v", p["sessions"])
	}
	if len(h.calls("ui.notify")) != 0 || len(h.messagesTo("me")) != 0 {
		t.Fatal("old toast or decision message still sent")
	}
	files := recordFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("records %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	if !strings.Contains(string(raw), `"session": "other"`) || !strings.Contains(string(raw), `"creator": "me"`) || !strings.Contains(string(raw), "please check the thing") {
		t.Fatalf("%s", raw)
	}
	mine, _ := h.tool(sp("me"), "list", map[string]any{})
	if strings.Contains(mine, "please check the thing") {
		t.Fatalf("requester sees the target's wakeup: %s", mine)
	}
	theirs, _ := h.tool(sp("other"), "list", map[string]any{})
	if !strings.Contains(theirs, "please check the thing") {
		t.Fatalf("target does not see its own wakeup: %s", theirs)
	}
}

func TestDenyAppliesNothingAndTellsTheCallerInTheResult(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	h.setOutcome("denied")
	text, isErr := h.tool(sp("me"), "add", map[string]any{"calendar": "Mon 09:00", "message": "weekly nag", "session": "other"})
	if !isErr || !strings.Contains(text, "Denied by the user") {
		t.Fatalf("%q", text)
	}
	if len(recordFiles(t, dir)) != 0 {
		t.Fatal("scheduled despite denial")
	}
	eventually(t, "decision on the page", 5*time.Second, func() bool {
		for _, c := range h.calls("ui.state.set") {
			if c.Params["slot"] == "page" && strings.Contains(fmt.Sprint(c.Params["payload"]), "denied") {
				return true
			}
		}
		return false
	})
}

func TestHostWithoutPromptsRefusesAndSchedulesNothing(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	h.setConfirmError("capability_missing")
	text, isErr := h.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "m", "session": "other"})
	if !isErr || !strings.Contains(text, "mcp.confirm") || len(recordFiles(t, dir)) != 0 {
		t.Fatalf("%v %q", isErr, text)
	}
}

func TestRequestsQueuedByTheOldVersionAreDroppedWithOneMessage(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "aoe-plugin-wakeup")
	_ = os.MkdirAll(root, 0o700)
	old := `{"pending":[{"id":"ab12","op":"add","requester":"me","target":"other","payload":{"message":"queued before the update","calendar":"Mon 09:00"}}],"history":[]}`
	if err := os.WriteFile(filepath.Join(root, "approvals.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	h := startWorker(t, dir, sessionsJSON)
	eventually(t, "drop message", 5*time.Second, func() bool { return len(h.messagesTo("me")) == 1 })
	if m := h.messagesTo("me")[0]; !strings.Contains(m, "ab12") || !strings.Contains(m, "ask again") {
		t.Fatalf("%q", m)
	}
	if len(recordFiles(t, dir)) != 0 {
		t.Fatal("an old request was applied")
	}
	h.stop()
	h2 := startWorker(t, dir, sessionsJSON)
	h2.tool(sp("me"), "list", map[string]any{})
	if len(h2.messagesTo("me")) != 0 {
		t.Fatal("told twice")
	}
}

func TestPageCancelNeedsDashboardOrigin(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	_, _ = h.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "cancel me via page"})
	files := recordFiles(t, dir)
	id := strings.TrimSuffix(filepath.Base(files[0]), ".json")
	h.notify("wakeup.cancel", map[string]any{"id": id, "origin": "socket"})
	time.Sleep(300 * time.Millisecond)
	if len(recordFiles(t, dir)) != 1 {
		t.Fatal("cancelled by a socket origin")
	}
	h.notify("wakeup.cancel", map[string]any{"id": id, "origin": "dashboard"})
	eventually(t, "cancel", 5*time.Second, func() bool { return len(recordFiles(t, dir)) == 0 })
}

func TestWakeupsPageListsEverythingForTheOperator(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	_, _ = h.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "visible on the board"})
	eventually(t, "board state", 5*time.Second, func() bool {
		for _, c := range h.calls("ui.state.set") {
			if c.Params["slot"] == "page" && c.Params["id"] == "wakeups" && strings.Contains(fmt.Sprint(c.Params["payload"]), "visible on the board") {
				return true
			}
		}
		return false
	})
}

func TestImportLegacyThroughProviderCall(t *testing.T) {
	dir := t.TempDir()
	legacyDir := filepath.Join(dir, "aoe-wakeup")
	_ = os.MkdirAll(legacyDir, 0o755)
	old := `{"id":"20261001-090000-0001","session":"me","message":"migrated weekly","created":"c","calendar":"Mon 09:00","runs":2}`
	_ = os.WriteFile(filepath.Join(legacyDir, "20261001-090000-0001.json"), []byte(old), 0o644)
	h := startWorker(t, dir, sessionsJSON)

	raw := h.request("provider.import_legacy", map[string]any{"move": true})
	var rep struct {
		Imported []string
		Failed   map[string]string
	}
	if err := json.Unmarshal(raw, &rep); err != nil || len(rep.Imported) != 1 || len(rep.Failed) != 0 {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "migrated", "20261001-090000-0001.json")); err != nil {
		t.Fatal("legacy record not moved")
	}
	text, _ := h.tool(sp("me"), "list", map[string]any{})
	if !strings.Contains(text, "migrated weekly") {
		t.Fatalf("%s", text)
	}
}

func TestProviderStatusRevealsNoContent(t *testing.T) {
	dir := t.TempDir()
	h := startWorker(t, dir, sessionsJSON)
	_, _ = h.tool(sp("me"), "add", map[string]any{"when": "now + 1 hour", "message": "TOP SECRET TEXT"})
	raw := h.request("provider.status", map[string]any{})
	if strings.Contains(string(raw), "TOP SECRET") || !strings.Contains(string(raw), `"pending_wakeups":1`) {
		t.Fatalf("%s", raw)
	}
}
