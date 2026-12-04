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

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

var idPattern = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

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
	Refresh   time.Duration
	Page      *page.Hub
}

type persisted struct {
	Pending []Request  `json:"pending"`
	History []Decision `json:"history"`
}

type queued struct {
	method string
	params json.RawMessage
	done   chan struct{}
}

type Service struct {
	cfg Config

	mu      sync.Mutex
	pending map[string]Request
	history []Decision
	armed   map[string]time.Time
	refusal *Refusal
	denied  map[string]time.Time
	submits map[string][]time.Time
	whole   map[string]bool
	pushed  map[string]string
	badged  map[string]bool

	queue chan queued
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
	if cfg.Refresh == 0 {
		cfg.Refresh = time.Minute
	}
	return &Service{
		cfg: cfg, pending: map[string]Request{}, armed: map[string]time.Time{}, whole: map[string]bool{},
		pushed: map[string]string{}, badged: map[string]bool{}, denied: map[string]time.Time{}, submits: map[string][]time.Time{}, queue: make(chan queued, 64),
	}
}

func (s *Service) Load() error {
	data, err := os.ReadFile(s.cfg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p persisted
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("approvals state: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range p.Pending {
		if !idPattern.MatchString(r.ID) {
			continue
		}
		if raw, _ := json.Marshal(r.Payload); len(raw) > MaxPayloadBytes || validateText(r.Payload.Message) != nil {
			s.cfg.Log.Warn("dropped a stored approval request that breaks the payload rules", "id", r.ID)
			continue
		}
		s.pending[r.ID] = r
	}
	s.history = p.History
	return nil
}

func (s *Service) saveLocked() {
	p := persisted{Pending: s.sortedLocked(), History: s.history}
	if err := store.WriteJSON(s.cfg.Path, p); err != nil {
		s.cfg.Log.Error("cannot persist approvals", "error", err)
	}
}

func (s *Service) sortedLocked() []Request {
	out := make([]Request, 0, len(s.pending))
	for _, r := range s.pending {
		out = append(out, r)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j].RequestedAt.Before(out[j-1].RequestedAt) || (out[j].RequestedAt.Equal(out[j-1].RequestedAt) && out[j].ID < out[j-1].ID)); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (s *Service) Pending() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedLocked()
}

func (s *Service) History() []Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Decision(nil), s.history...)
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

func (s *Service) Submit(ctx context.Context, r Request) (Request, error) {
	if r.Requester == "" || r.Target == "" {
		return Request{}, errors.New("approval request needs a requester and a target")
	}
	switch r.Op {
	case OpAdd, OpEdit, OpCancel, OpFire:
	default:
		return Request{}, fmt.Errorf("unknown operation %q", r.Op)
	}
	if err := validateText(r.Payload.Message); err != nil {
		return Request{}, err
	}
	if raw, _ := json.Marshal(r.Payload); len(raw) > MaxPayloadBytes {
		return Request{}, fmt.Errorf("the request is larger than %d bytes", MaxPayloadBytes)
	}
	id, err := newID()
	if err != nil {
		return Request{}, err
	}
	now := s.cfg.Now()
	r.ID, r.RequestedAt, r.ExpiresAt = id, now, now.Add(RequestTTL)

	s.mu.Lock()
	if err := s.throttleLocked(r.Requester, now); err != nil {
		s.mu.Unlock()
		return Request{}, err
	}
	if len(s.pending) >= MaxPending {
		s.mu.Unlock()
		return Request{}, ErrTooManyPending
	}
	mine := 0
	for _, p := range s.pending {
		if p.Requester == r.Requester {
			mine++
		}
	}
	if mine >= MaxPerRequester {
		s.mu.Unlock()
		return Request{}, ErrTooManyPending
	}
	s.pending[r.ID] = r
	s.saveLocked()
	s.mu.Unlock()

	if _, err := s.cfg.Host.Call(ctx, "ui.notify", Toast(r, s.sessionTitles(ctx)[r.Requester])); err != nil {
		s.cfg.Log.Warn("toast failed", "error", err)
	}
	s.publish(ctx)
	return r, nil
}

func (s *Service) sessionTitles(ctx context.Context) map[string]string {
	titles, _ := s.listSessions(ctx)
	return titles
}

func (s *Service) listSessions(ctx context.Context) (map[string]string, map[string]bool) {
	out := map[string]string{}
	live := map[string]bool{}
	raw, err := s.cfg.Host.Call(ctx, "sessions.list", map[string]any{})
	if err != nil {
		return out, live
	}
	var res struct {
		Sessions []struct {
			ID, Title string
			Trashed   bool
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return out, live
	}
	for _, se := range res.Sessions {
		out[se.ID] = se.Title
		live[se.ID] = !se.Trashed && model.ValidSessionID(se.ID)
	}
	return out, live
}

func (s *Service) Enqueue(method string, params json.RawMessage) {
	select {
	case s.queue <- queued{method: method, params: params}:
	default:
		s.cfg.Log.Warn("dropped an approval action: too many are waiting", "method", method)
	}
}

func (s *Service) Flush() {
	done := make(chan struct{})
	s.queue <- queued{done: done}
	<-done
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.cfg.Refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-s.queue:
			if m.done != nil {
				close(m.done)
				continue
			}
			s.HandleAction(ctx, m.method, m.params)
		case <-t.C:
			s.ExpireDue(ctx)
			s.mu.Lock()
			n := len(s.pending)
			s.mu.Unlock()
			if n > 0 {
				s.publish(ctx)
			}
		}
	}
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

func (s *Service) HandleAction(ctx context.Context, method string, raw json.RawMessage) {
	var p struct {
		ID        string `json:"id"`
		Origin    string `json:"origin"`
		Confirmed bool   `json:"confirmed"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		s.cfg.Log.Warn("ignored an approval action with unreadable params", "method", method)
		return
	}
	switch method {
	case MethodRefresh:
		s.publish(ctx)
		return
	case MethodArm, MethodDisarm, MethodApprove, MethodDeny:
	default:
		s.cfg.Log.Warn("ignored an unknown approval action", "method", method)
		return
	}
	if p.Origin != OriginDashboard {
		s.cfg.Log.Warn("ignored an approval action that did not come from a dashboard login", "method", method, "origin", p.Origin)
		s.refuse(ctx, method, p.Origin)
		return
	}
	s.clearRefusal()
	if !idPattern.MatchString(p.ID) {
		s.cfg.Log.Warn("ignored an approval action without a usable id", "method", method)
		return
	}
	switch method {
	case MethodArm:
		if !s.shownInFull(p.ID) {
			s.refuseUnseen(ctx)
			return
		}
		s.mu.Lock()
		_, ok := s.pending[p.ID]
		if ok {
			s.armed[p.ID] = s.cfg.Now()
		}
		s.mu.Unlock()
		if ok {
			s.publish(ctx)
		}
	case MethodDisarm:
		s.mu.Lock()
		delete(s.armed, p.ID)
		s.mu.Unlock()
		s.publish(ctx)
	case MethodApprove:
		if !s.shownInFull(p.ID) {
			s.refuseUnseen(ctx)
			return
		}
		if !p.Confirmed && !s.isArmed(p.ID) {
			s.cfg.Log.Warn("ignored an approve that was not confirmed")
			s.publish(ctx)
			return
		}
		s.approve(ctx, p.ID)
	case MethodDeny:
		s.deny(ctx, p.ID, cleanReason(p.Reason))
	}
}

func (s *Service) isArmed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.armed[id]
	return ok && s.cfg.Now().Sub(at) < armTTL
}

func (s *Service) shownInFull(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.whole[id]
}

func (s *Service) refuseUnseen(ctx context.Context) {
	if _, err := s.cfg.Host.Call(ctx, "ui.notify", map[string]any{
		"title": "Not approved", "tone": "warn",
		"body": "This request is not shown in full on the Wakeups page right now. Deny it, or decide the other pending requests first.",
	}); err != nil {
		s.cfg.Log.Warn("toast failed", "error", err)
	}
}

func (s *Service) take(id string) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.pending[id]
	if !ok {
		return Request{}, false
	}
	delete(s.pending, id)
	delete(s.armed, id)
	return r, true
}

func (s *Service) record(r Request, outcome, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := Decision{ID: r.ID, Op: r.Op, Requester: r.Requester, Target: r.Target, Summary: Summary(r), Outcome: outcome, Reason: reason, At: s.cfg.Now()}
	s.history = append([]Decision{d}, s.history...)
	if len(s.history) > maxHistory {
		s.history = s.history[:maxHistory]
	}
	s.saveLocked()
}

func (s *Service) tell(ctx context.Context, r Request, text string) {
	if err := s.cfg.Messenger.Send(ctx, r.Requester, fmt.Sprintf("[aoe-wakeup approval %s] %s", r.ID, text)); err != nil {
		s.cfg.Log.Warn("could not tell the requesting session about the decision", "id", r.ID, "error", err)
	}
}

func (s *Service) approve(ctx context.Context, id string) {
	r, ok := s.take(id)
	if !ok {
		s.cfg.Log.Warn("ignored a decision for a request that is not pending")
		return
	}
	if !r.ExpiresAt.IsZero() && !s.cfg.Now().Before(r.ExpiresAt) {
		s.record(r, "expired", "")
		s.tell(ctx, r, fmt.Sprintf("Expired without a decision after %s; nothing was done.", RequestTTL))
		s.publish(ctx)
		return
	}
	result, err := s.cfg.Applier.Apply(ctx, r)
	if err != nil {
		s.record(r, "failed", cleanReason(err.Error()))
		s.tell(ctx, r, "Approved, but it failed: "+cleanReason(err.Error()))
	} else {
		s.record(r, "approved", "")
		s.tell(ctx, r, "Approved: "+result)
	}
	s.publish(ctx)
}

func (s *Service) deny(ctx context.Context, id, reason string) {
	r, ok := s.take(id)
	if !ok {
		s.cfg.Log.Warn("ignored a decision for a request that is not pending")
		return
	}
	s.mu.Lock()
	s.denied[r.Requester] = s.cfg.Now()
	s.mu.Unlock()
	s.record(r, "denied", reason)
	if reason == "" {
		s.tell(ctx, r, "Denied by the user.")
	} else {
		s.tell(ctx, r, "Denied by the user: "+reason)
	}
	s.publish(ctx)
}

func (s *Service) ExpireDue(ctx context.Context) {
	now := s.cfg.Now()
	s.mu.Lock()
	var due []string
	for id, r := range s.pending {
		if !r.ExpiresAt.IsZero() && !now.Before(r.ExpiresAt) {
			due = append(due, id)
		}
	}
	s.mu.Unlock()
	for _, id := range due {
		r, ok := s.take(id)
		if !ok {
			continue
		}
		s.record(r, "expired", "")
		s.tell(ctx, r, fmt.Sprintf("Expired without a decision after %s; nothing was done.", RequestTTL))
	}
	if len(due) > 0 {
		s.publish(ctx)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func key(slot, id, session string) string { return slot + "/" + id + "/" + session }

func (s *Service) set(ctx context.Context, slot, id, session string, payload any, cmp string) {
	if cmp == "" {
		cmp = mustJSON(payload)
	}
	k := key(slot, id, session)
	if s.pushed[k] == cmp {
		return
	}
	params := map[string]any{"slot": slot, "id": id, "payload": payload}
	if session != "" {
		params["session_id"] = session
	}
	if _, err := s.cfg.Host.Call(ctx, "ui.state.set", params); err != nil {
		s.cfg.Log.Warn("pushing UI state failed", "slot", slot, "error", err)
		return
	}
	s.pushed[k] = cmp
}

func (s *Service) remove(ctx context.Context, slot, id, session string) {
	k := key(slot, id, session)
	if _, ok := s.pushed[k]; !ok {
		return
	}
	params := map[string]any{"slot": slot, "id": id}
	if session != "" {
		params["session_id"] = session
	}
	if _, err := s.cfg.Host.Call(ctx, "ui.state.remove", params); err != nil {
		s.cfg.Log.Warn("clearing UI state failed", "slot", slot, "error", err)
		return
	}
	delete(s.pushed, k)
}

func (s *Service) publish(ctx context.Context) {
	_, live := s.listSessions(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	items := s.sortedLocked()
	by := map[string][]Request{}
	for _, it := range items {
		by[it.Requester] = append(by[it.Requester], it)
	}

	if p, ok := HeaderBadge(len(items)); ok {
		s.set(ctx, SlotHeader, HeaderID, "", p, "")
	} else {
		s.remove(ctx, SlotHeader, HeaderID, "")
	}
	for sess, its := range by {
		s.set(ctx, SlotBadge, BadgeID, sess, SessionBadge(its), "")
		s.set(ctx, SlotPane, PaneID, sess, SessionPane(its, func(id string) bool {
			at, ok := s.armed[id]
			return ok && now.Sub(at) < armTTL
		}, now, func(id string) bool { return live[id] }), "")
	}
	for sess := range s.badged {
		if _, still := by[sess]; !still {
			s.remove(ctx, SlotBadge, BadgeID, sess)
			s.remove(ctx, SlotPane, PaneID, sess)
		}
	}
	s.badged = map[string]bool{}
	for sess := range by {
		s.badged[sess] = true
	}

	view := PageState(items, s.history, now, payloadBudget)
	view.Refusal = s.refusal
	s.whole = make(map[string]bool, len(view.Pending))
	for _, p := range view.Pending {
		s.whole[p.ID] = true
	}
	same := view
	same.Now = ""
	s.cfg.Page.Set(ctx, page.SectionApproval, view, mustJSON(same))
}

func (s *Service) Start(ctx context.Context) {
	s.ExpireDue(ctx)
	s.publish(ctx)
}

func (s *Service) refuse(ctx context.Context, method, origin string) {
	s.mu.Lock()
	s.refusal = &Refusal{Method: method, Origin: origin, At: rfc(s.cfg.Now())}
	s.mu.Unlock()
	if _, err := s.cfg.Host.Call(ctx, "ui.notify", map[string]any{
		"title": "Not approved", "tone": "warn",
		"body": "Only a dashboard passphrase login can decide approvals. This login was refused.",
	}); err != nil {
		s.cfg.Log.Warn("toast failed", "error", err)
	}
	s.publish(ctx)
}

func (s *Service) clearRefusal() {
	s.mu.Lock()
	s.refusal = nil
	s.mu.Unlock()
}

func (s *Service) throttleLocked(requester string, now time.Time) error {
	if at, ok := s.denied[requester]; ok && now.Sub(at) < denyCooldown {
		return fmt.Errorf("the user denied a request from this session a moment ago; wait %s before asking again, and change what you ask for", denyCooldown.Round(time.Second))
	}
	recent := s.submits[requester][:0]
	for _, t := range s.submits[requester] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxSubmitsPerHour {
		s.submits[requester] = recent
		return fmt.Errorf("this session already filed %d approval requests in the last hour; wait", maxSubmitsPerHour)
	}
	s.submits[requester] = append(recent, now)
	return nil
}
