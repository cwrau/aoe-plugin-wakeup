package approvals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

var idPattern = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

const confirmCeiling = 590 * time.Second

type Host interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

type Applier interface {
	Apply(ctx context.Context, r Request) (string, error)
}

type Messenger interface {
	Send(ctx context.Context, session, text string) error
}

type Config struct {
	Host      Host
	Applier   Applier
	Messenger Messenger
	Path      string
	Now       func() time.Time
	Log       *slog.Logger
	Page      *page.Hub
}

type persisted struct {
	History []Decision `json:"history"`
}

type legacyState struct {
	Pending []Request  `json:"pending"`
	History []Decision `json:"history"`
}

type Service struct {
	cfg Config

	mu      sync.Mutex
	history []Decision
	dropped []Request
}

func NewService(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Page == nil {
		cfg.Page = page.New(cfg.Host, cfg.Log)
	}
	return &Service{cfg: cfg}
}

func (s *Service) Load() error {
	data, err := os.ReadFile(s.cfg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p legacyState
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("approvals state: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = p.History
	s.dropped = nil
	for _, r := range p.Pending {
		if idPattern.MatchString(r.ID) && model.ValidSessionID(r.Requester) {
			s.dropped = append(s.dropped, r)
		}
	}
	return nil
}

func (s *Service) History() []Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Decision(nil), s.history...)
}

func (s *Service) saveLocked() {
	if err := store.WriteJSON(s.cfg.Path, persisted{History: s.history}); err != nil {
		s.cfg.Log.Error("cannot persist approval decisions", "error", err)
	}
}

func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	dropped := s.dropped
	s.dropped = nil
	s.mu.Unlock()
	for _, r := range dropped {
		text := fmt.Sprintf("[aoe-wakeup approval %s] Dropped by a plugin update: requests for other sessions now ask the user in your transcript and wait for the answer. Nothing was done; ask again if it is still needed: %s", r.ID, Summary(r))
		if err := s.cfg.Messenger.Send(ctx, r.Requester, text); err != nil {
			s.cfg.Log.Warn("could not tell a session that its queued request was dropped", "id", r.ID, "error", err)
		}
		s.note(r, "dropped", "plugin update")
	}
	if len(dropped) > 0 {
		s.mu.Lock()
		s.saveLocked()
		s.mu.Unlock()
	}
	s.publish(ctx)
}

func validateText(m string) error {
	if len(m) > MaxMessageBytes {
		return fmt.Errorf("message is longer than %d bytes", MaxMessageBytes)
	}
	return model.ValidMessageText(m)
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func validate(r Request) error {
	if r.Requester == "" || r.Target == "" {
		return errors.New("an approval request needs a requester and a target")
	}
	switch r.Op {
	case OpAdd, OpEdit, OpCancel, OpFire:
	default:
		return fmt.Errorf("unknown operation %q", r.Op)
	}
	if err := validateText(r.Payload.Message); err != nil {
		return err
	}
	if raw, _ := json.Marshal(r.Payload); len(raw) > MaxPayloadBytes {
		return fmt.Errorf("the request is larger than %d bytes", MaxPayloadBytes)
	}
	return nil
}

func (s *Service) live(ctx context.Context) func(string) bool {
	live := map[string]bool{}
	raw, err := s.cfg.Host.Call(ctx, "sessions.list", map[string]any{})
	if err == nil {
		var res struct {
			Sessions []struct {
				ID       string `json:"id"`
				Trashed  bool   `json:"trashed"`
				Archived bool   `json:"archived"`
			} `json:"sessions"`
		}
		if json.Unmarshal(raw, &res) == nil {
			for _, se := range res.Sessions {
				live[se.ID] = !se.Trashed && !se.Archived && model.ValidSessionID(se.ID)
			}
		}
	}
	return func(id string) bool { return live[id] }
}

const nothing = "nothing was done"

func (s *Service) Ask(ctx context.Context, callID string, r Request) (string, bool) {
	if err := validate(r); err != nil {
		return fmt.Sprintf("%v; %s", err, nothing), true
	}
	params, err := Prompt(callID, r, s.live(ctx))
	if err != nil {
		return fmt.Sprintf("%v; %s", err, nothing), true
	}
	if r.ID, err = newID(); err != nil {
		return fmt.Sprintf("%v; %s", err, nothing), true
	}
	ctx, cancel := context.WithTimeout(ctx, confirmCeiling)
	defer cancel()
	raw, err := s.cfg.Host.Call(ctx, ConfirmMethod, params)
	if err != nil {
		return refusal(err), true
	}
	var res struct {
		Outcome string `json:"outcome"`
	}
	_ = json.Unmarshal(raw, &res)
	defer s.publish(context.WithoutCancel(ctx))
	switch res.Outcome {
	case "accepted":
		result, err := s.cfg.Applier.Apply(context.WithoutCancel(ctx), r)
		if err != nil {
			reason := cleanReason(err.Error())
			s.record(r, "failed", reason)
			return "Approved by the user, but it failed: " + reason, true
		}
		s.record(r, "approved", "")
		return "Approved by the user: " + result, false
	case "denied":
		s.record(r, "denied", "")
		return "Denied by the user; " + nothing + ". Do not ask again for the same thing unless the user tells you to.", true
	case "timed_out":
		s.record(r, "timed out", "")
		return fmt.Sprintf("No answer within %d minutes; %s. Ask again when the user is around.", PromptTimeoutS/60, nothing), true
	case "cancelled":
		s.record(r, "cancelled", "")
		return "The question was withdrawn before the user answered (the call was dropped or the plugin restarted); " + nothing + ".", true
	case "unavailable":
		s.record(r, "unavailable", "")
		return "This session is no longer available to ask; " + nothing + ".", true
	}
	s.record(r, "unknown answer", "")
	return "AoE gave an unexpected answer to the question; " + nothing + ".", true
}

func refusal(err error) string {
	var re *jsonrpc.RPCError
	if !errors.As(err, &re) {
		return fmt.Sprintf("Could not ask the user: %v; %s.", err, nothing)
	}
	var data struct {
		Kind       string `json:"kind"`
		RetryAfter int    `json:"retry_after_s"`
		Field      string `json:"field"`
	}
	_ = json.Unmarshal(re.Data, &data)
	switch data.Kind {
	case "rate_limited":
		return fmt.Sprintf("The user was asked too often or just said no; try again in %d s at the earliest, and change what you ask for; %s.", data.RetryAfter, nothing)
	case "too_many_pending":
		return "A question from this plugin already waits for the user; wait for it to be answered; " + nothing + "."
	case "capability_missing":
		return "This AoE does not let the wakeup plugin ask the user (the mcp.confirm capability is missing or not granted), so actions on other sessions are not possible; " + nothing + "."
	case "no_session":
		return "Only an AoE session can ask the user; " + nothing + "."
	case "session_unavailable":
		return "This session is no longer available to ask; " + nothing + "."
	case "invalid_params":
		return fmt.Sprintf("AoE refused the question (field %s); %s.", oneLine(data.Field), nothing)
	case "":
		return fmt.Sprintf("Could not ask the user: %s; %s.", oneLine(re.Message), nothing)
	}
	return fmt.Sprintf("AoE refused the question (%s); %s.", oneLine(data.Kind), nothing)
}

func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxReasonRunes {
		s = strings.TrimSpace(string(r[:maxReasonRunes]))
	}
	return s
}

func (s *Service) note(r Request, outcome, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := Decision{ID: r.ID, Op: r.Op, Requester: r.Requester, Target: r.Target, Summary: Summary(r), Outcome: outcome, Reason: reason, At: s.cfg.Now()}
	s.history = append([]Decision{d}, s.history...)
	if len(s.history) > maxHistory {
		s.history = s.history[:maxHistory]
	}
}

func (s *Service) record(r Request, outcome, reason string) {
	s.note(r, outcome, reason)
	s.mu.Lock()
	s.saveLocked()
	s.mu.Unlock()
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *Service) publish(ctx context.Context) {
	s.mu.Lock()
	view := PageState(s.history, s.cfg.Now(), decisionsBudget)
	s.mu.Unlock()
	same := view
	same.Now = ""
	s.cfg.Page.Set(ctx, page.SectionDecisions, view, mustJSON(same))
}
