package page

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const (
	ID               = "wakeups"
	PluginID         = "io.cwrau.wakeup"
	Path             = "/plugins/" + PluginID + "/" + ID
	Version          = 3
	DecisionsBudget  = 16 << 10
	WakeupsBudget    = 40 << 10
	Cap              = 60 << 10
	SectionDecisions = "decisions"
	SectionWakeups   = "wakeups"
)

type Host interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

type part struct {
	raw json.RawMessage
	cmp string
}

type Hub struct {
	host   Host
	log    *slog.Logger
	mu     sync.Mutex
	parts  map[string]part
	pushed string
}

func New(host Host, log *slog.Logger) *Hub {
	if log == nil {
		log = slog.Default()
	}
	return &Hub{host: host, log: log, parts: map[string]part{}}
}

func (h *Hub) Set(ctx context.Context, section string, payload any, cmp string) {
	raw, err := json.Marshal(payload)
	if err != nil {
		h.log.Warn("cannot encode a page section", "section", section, "error", err)
		return
	}
	if cmp == "" {
		cmp = string(raw)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.parts[section] = part{raw: raw, cmp: cmp}
	body, key := h.combined()
	if key == h.pushed {
		return
	}
	params := map[string]any{"slot": "page", "id": ID, "payload": json.RawMessage(body)}
	if _, err := h.host.Call(ctx, "ui.state.set", params); err != nil {
		h.log.Warn("pushing the page failed", "error", err)
		return
	}
	h.pushed = key
}

func (h *Hub) combined() ([]byte, string) {
	doc := map[string]any{"version": Version}
	var key strings.Builder
	for _, name := range []string{SectionDecisions, SectionWakeups} {
		if p, ok := h.parts[name]; ok {
			doc[name] = p.raw
			key.WriteString(name + "=" + p.cmp + "\n")
		}
	}
	body, _ := json.Marshal(doc)
	if len(body) > Cap {
		delete(doc, SectionWakeups)
		doc["truncated"] = SectionWakeups
		body, _ = json.Marshal(doc)
		key.WriteString("truncated")
	}
	return body, key.String()
}

const LinkPrefix = "session."

func SessionLink(session string) string {
	if !model.ValidSessionID(session) {
		return Path
	}
	return Path + "?link=" + LinkPrefix + session
}
