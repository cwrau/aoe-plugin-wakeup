package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
)

type Caller interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

type Pusher interface {
	Push(ctx context.Context, session, title, body string)
}

type Host struct {
	rpc  Caller
	push Pusher
}

func New(rpc Caller, push Pusher) *Host { return &Host{rpc: rpc, push: push} }

type listedSession struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Trashed  bool   `json:"trashed"`
	Archived bool   `json:"archived"`
}

func (h *Host) sessions(ctx context.Context) ([]listedSession, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := h.rpc.Call(ctx, "sessions.list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var res struct {
		Sessions []listedSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("sessions.list: unreadable reply")
	}
	return res.Sessions, nil
}

func (h *Host) SessionState(ctx context.Context, id string) (engine.State, error) {
	list, err := h.sessions(ctx)
	if err != nil {
		return engine.StateLive, err
	}
	for _, s := range list {
		if s.ID != id {
			continue
		}
		switch {
		case s.Trashed:
			return engine.StateTrashed, nil
		case s.Archived:
			return engine.StateArchived, nil
		}
		return engine.StateLive, nil
	}
	return engine.StateMissing, nil
}

func (h *Host) Send(ctx context.Context, id, message string) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	_, err := h.rpc.Call(ctx, "sessions.message.send", map[string]any{"session_id": id, "message": message})
	if err == nil {
		return nil
	}
	var re *jsonrpc.RPCError
	if !errors.As(err, &re) {
		return err
	}
	var data struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(re.Data, &data)
	switch data.Kind {
	case "":
		return err
	case "sandbox_login_required", "before_start_hook_failed":
		slog.Warn("message queued by the host", "session", id, "kind", data.Kind)
		return nil
	}
	return &engine.SendError{Kind: data.Kind}
}

func (h *Host) Resolve(ctx context.Context, ref string) (string, error) {
	if ref == "" {
		return "", errors.New("empty session reference")
	}
	list, err := h.sessions(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot read the session list: %w", err)
	}
	var live []string
	for _, s := range list {
		if s.Trashed || (s.ID != ref && s.Title != ref) {
			continue
		}
		if s.Archived {
			continue
		}
		live = append(live, s.ID)
	}
	if len(live) == 1 {
		return live[0], nil
	}
	return "", fmt.Errorf("session %q does not match exactly one live session", ref)
}

func (h *Host) Notify(ctx context.Context, session, title, body string) {
	if _, err := h.rpc.Call(ctx, "ui.notify", map[string]any{"title": title, "body": body, "tone": "warn", "session_id": session}); err != nil {
		slog.Warn("toast failed", "error", err)
	}
	if h.push != nil {
		h.push.Push(ctx, session, title, body)
	}
}

type CommandPusher struct {
	Bin          string
	ArtifactBase string
}

var sessionDir = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)

func (p CommandPusher) Push(ctx context.Context, session, title, body string) {
	if p.Bin == "" || !sessionDir.MatchString(session) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if strings.HasPrefix(body, "-") {
		body = " " + body
	}
	cmd := exec.CommandContext(ctx, p.Bin, "-t", title, body)
	cmd.Env = append(os.Environ(), "AOE_ARTIFACT_DIR="+filepath.Join(p.ArtifactBase, session))
	if out, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("push notification failed", "error", err, "output", strings.TrimSpace(string(out)))
	}
}
