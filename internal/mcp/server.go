package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/approvals"
	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const (
	ServerName = "wakeup"
)

var (
	wakeupID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)
)

type Scheduler interface {
	PrecheckOnce(engine.NewOnce) error
	PrecheckRecurring(engine.NewRecurring) error
	PrecheckEdit(engine.EditSpec) error
	AddOnce(context.Context, engine.NewOnce) (model.Record, error)
	AddRecurring(context.Context, engine.NewRecurring) (model.Record, error)
	Edit(context.Context, string, engine.EditSpec) (model.Record, error)
	Cancel(context.Context, string) error
	CancelIf(context.Context, string, engine.Check) error
	FireNow(context.Context, string) error
	FireNowIf(context.Context, string, engine.Check) error
	Get(string) (model.Record, bool, error)
	List() ([]model.Record, error)
}

type Approver interface {
	Submit(context.Context, approvals.Request) (approvals.Request, error)
	Pending() []approvals.Request
}

type Sessions interface {
	Resolve(ctx context.Context, ref string) (string, error)
}

type Dates interface {
	Parse(string) (time.Time, error)
}

type Deps struct {
	Sched     Scheduler
	Approvals Approver
	Sessions  Sessions
	Dates     Dates
	Now       func() time.Time
	WorkBase  string
}

type Server struct {
	d      Deps
	mu     sync.Mutex
	misses map[string][]time.Time
}

const maxMissesPerHour = 20

func New(d Deps) *Server {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Server{d: d, misses: map[string][]time.Time{}}
}

type ServerEntry struct {
	Name   string `json:"name"`
	Prefix *bool  `json:"prefix,omitempty"`
}

func Servers() []ServerEntry {
	no := false
	return []ServerEntry{{Name: ServerName, Prefix: &no}}
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type ToolsList struct {
	Tools []Tool `json:"tools"`
}

type CallParams struct {
	Server    string          `json:"server"`
	SessionID *string         `json:"session_id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func ok(text string) Result { return Result{Content: []Content{{Type: "text", Text: text}}} }

func fail(format string, a ...any) Result {
	return Result{Content: []Content{{Type: "text", Text: fmt.Sprintf(format, a...)}}, IsError: true}
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func schema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func (s *Server) ListTools() ToolsList {
	session := prop("string", "Another session (id or exact title). Needs the user's approval in the AoE UI; returns at once with an approval id.")
	return ToolsList{Tools: []Tool{
		{Name: "add", Description: addDescription, InputSchema: schema(map[string]any{
			"message":    prop("string", "What the woken session should do; at most two sentences, no customer names."),
			"when":       prop("string", "One-shot time, anything GNU date -d accepts. Exclusive with calendar."),
			"calendar":   prop("string", "Recurring systemd OnCalendar= spec. Exclusive with when."),
			"session":    session,
			"conditions": strList("Units that must be active at delivery, e.g. work.target."),
			"limits":     strList("Claude usage limit filters, e.g. weekly>90@claude."),
		}, "message")},
		{Name: "list", Description: listDescription, InputSchema: schema(map[string]any{})},
		{Name: "edit", Description: editDescription, InputSchema: schema(map[string]any{
			"id":            prop("string", "Wakeup id."),
			"session":       prop("string", "Owner session of the wakeup when it is not yours (needs approval)."),
			"message":       prop("string", "New message."),
			"when":          prop("string", "New one-shot time; turns a recurring wakeup into a one-shot."),
			"calendar":      prop("string", "New OnCalendar spec; turns a one-shot into a recurring wakeup."),
			"conditions":    strList("Replacement unit conditions."),
			"limits":        strList("Replacement limit filters."),
			"no_limits":     prop("boolean", "Drop the limit filters."),
			"no_conditions": prop("boolean", "Drop units and limit filters."),
			"new_session":   prop("string", "Retarget to another session (needs approval)."),
		}, "id")},
		{Name: "cancel", Description: cancelDescription, InputSchema: schema(map[string]any{
			"id":      prop("string", "Wakeup id."),
			"ids":     strList("Wakeup ids."),
			"session": prop("string", "Owner session of the wakeup when it is not yours (needs approval, one id)."),
		})},
		{Name: "fire", Description: fireDescription, InputSchema: schema(map[string]any{
			"id":      prop("string", "Wakeup id."),
			"session": prop("string", "Owner session of the wakeup when it is not yours (needs approval)."),
		}, "id")},
		{Name: "workdir", Description: workdirDescription, InputSchema: schema(map[string]any{})},
	}}
}

func decode(raw json.RawMessage, into any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	if dec.More() {
		return errors.New("invalid arguments: trailing data")
	}
	return nil
}

func (s *Server) CallTool(ctx context.Context, p CallParams) (Result, error) {
	if p.Server != ServerName {
		return Result{}, fmt.Errorf("unknown server %q", p.Server)
	}
	if p.SessionID == nil || *p.SessionID == "" {
		return fail("no session identity: this tool only works for an AoE session, not for the daemon token"), nil
	}
	caller := *p.SessionID
	switch p.Name {
	case "add":
		return s.add(ctx, caller, p.Arguments), nil
	case "list":
		return s.list(caller, p.Arguments), nil
	case "edit":
		return s.edit(ctx, caller, p.Arguments), nil
	case "cancel":
		return s.cancel(ctx, caller, p.Arguments), nil
	case "fire":
		return s.fire(ctx, caller, p.Arguments), nil
	case "workdir":
		return s.workdir(caller, p.Arguments), nil
	}
	return fail("unknown tool %q", p.Name), nil
}

func (s *Server) target(ctx context.Context, caller, ref string) (string, error) {
	if ref == "" || ref == caller {
		return caller, nil
	}
	return s.d.Sessions.Resolve(ctx, ref)
}

func (s *Server) request(ctx context.Context, r approvals.Request) Result {
	q, err := s.d.Approvals.Submit(ctx, r)
	if err != nil {
		return fail("%v", err)
	}
	return ok(fmt.Sprintf("Needs the user's approval, requested (approval id %s): %s\nNothing happens until the user decides in the AoE UI. AoE will message you with the decision; do not wait or poll, continue other work. The request expires %s.",
		q.ID, approvals.Summary(q), q.ExpiresAt.Local().Format("2006-01-02 15:04 MST")))
}

type addArgs struct {
	Message    string   `json:"message"`
	When       string   `json:"when"`
	Calendar   string   `json:"calendar"`
	Session    string   `json:"session"`
	Conditions []string `json:"conditions"`
	Limits     []string `json:"limits"`
}

func (s *Server) add(ctx context.Context, caller string, raw json.RawMessage) Result {
	var a addArgs
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(a.Message) == "" {
		return fail("message is empty")
	}
	if (a.When == "") == (a.Calendar == "") {
		return fail("give exactly one of \"when\" (one-shot) or \"calendar\" (recurring)")
	}
	target, err := s.target(ctx, caller, a.Session)
	if err != nil {
		return fail("%v", err)
	}
	var at time.Time
	if a.When != "" {
		if at, err = s.d.Dates.Parse(a.When); err != nil {
			return fail("%v", err)
		}
	}
	foreign := target != caller
	once := engine.NewOnce{Session: target, Message: a.Message, At: at, Creator: caller, Active: a.Conditions, Limits: a.Limits, SyntaxOnly: foreign}
	rec := engine.NewRecurring{Session: target, Message: a.Message, Calendar: a.Calendar, Creator: caller, Active: a.Conditions, Limits: a.Limits, SyntaxOnly: foreign}
	if a.When != "" {
		err = s.d.Sched.PrecheckOnce(once)
	} else {
		err = s.d.Sched.PrecheckRecurring(rec)
	}
	if err != nil {
		return fail("%v", err)
	}
	if target != caller {
		if len(a.Message) > approvals.MaxMessageBytes {
			return fail("a message for another session may be at most %d bytes (it is shown in full for approval); got %d", approvals.MaxMessageBytes, len(a.Message))
		}
		p := approvals.Payload{Message: strings.TrimSpace(a.Message), Calendar: a.Calendar, Active: a.Conditions, Limits: a.Limits}
		if a.When != "" {
			p.When = at.Unix()
		}
		return s.request(ctx, approvals.Request{Op: approvals.OpAdd, Requester: caller, Target: target, Payload: p})
	}
	var r model.Record
	if a.When != "" {
		r, err = s.d.Sched.AddOnce(ctx, once)
	} else {
		r, err = s.d.Sched.AddRecurring(ctx, rec)
	}
	if err != nil {
		return fail("%v", err)
	}
	return ok(describe(r))
}

func describe(r model.Record) string {
	next := r.Due().Local().Format("2006-01-02 15:04:05 MST")
	return fmt.Sprintf("%s\nnext at %s", r.Describe(), next)
}

func (s *Server) list(caller string, raw json.RawMessage) Result {
	var a struct{}
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	all, err := s.d.Sched.List()
	if err != nil {
		return fail("%v", err)
	}
	type item struct {
		ID            string   `json:"id"`
		Kind          string   `json:"kind"`
		Next          string   `json:"next"`
		Spec          string   `json:"spec,omitempty"`
		Conditions    []string `json:"conditions,omitempty"`
		Limits        []string `json:"limits,omitempty"`
		DeferredSince string   `json:"deferred_since,omitempty"`
		Runs          int      `json:"runs,omitempty"`
		LastFired     string   `json:"last_fired,omitempty"`
		Message       string   `json:"message"`
		due           time.Time
	}
	var mine []item
	for _, r := range all {
		if r.Session != caller {
			continue
		}
		it := item{ID: r.ID, Kind: "once", Next: r.Due().Local().Format(time.RFC3339), Conditions: r.Units(), Limits: r.Limits(),
			DeferredSince: r.DeferredSince, Runs: r.Runs, LastFired: r.LastFired, Message: r.Message, due: r.Due()}
		if r.Recurring() {
			it.Kind, it.Spec = "recurring", r.Calendar
		}
		mine = append(mine, it)
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].due.Before(mine[j].due) })
	type pending struct {
		ID      string `json:"id"`
		Summary string `json:"summary"`
		Expires string `json:"expires"`
	}
	var waiting []pending
	for _, q := range s.d.Approvals.Pending() {
		if q.Requester == caller {
			waiting = append(waiting, pending{ID: q.ID, Summary: approvals.Summary(q), Expires: q.ExpiresAt.Local().Format(time.RFC3339)})
		}
	}
	out := map[string]any{"session": caller, "wakeups": nonNil(mine), "pending_approvals": nonNil(waiting)}
	b, _ := json.MarshalIndent(out, "", "  ")
	return ok(string(b))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s *Server) ownedBy(id, session string) (model.Record, error) {
	if !wakeupID.MatchString(id) {
		return model.Record{}, fmt.Errorf("invalid wakeup id %q", id)
	}
	r, found, err := s.d.Sched.Get(id)
	if err != nil {
		return model.Record{}, err
	}
	if !found || r.Session != session {
		return model.Record{}, fmt.Errorf("no pending wakeup %s", id)
	}
	return r, nil
}

func (s *Server) scoped(ctx context.Context, caller, ref, id string) (target string, rec model.Record, own bool, res *Result) {
	target, err := s.target(ctx, caller, ref)
	if err != nil {
		r := fail("%v", err)
		return "", model.Record{}, false, &r
	}
	if target != caller && s.missesExhausted(caller) {
		r := fail("too many lookups of other sessions' wakeups that did not exist; try again later")
		return "", model.Record{}, false, &r
	}
	rec, err = s.ownedBy(id, target)
	if err != nil {
		if target != caller {
			s.recordMiss(caller)
		}
		var r Result
		if target == caller {
			r = fail("%v for this session; to act on another session's wakeup pass \"session\" naming it (needs the user's approval)", err)
		} else {
			r = fail("%v for session %s", err, ref)
		}
		return "", model.Record{}, false, &r
	}
	return target, rec, target == caller, nil
}

type editArgs struct {
	ID           string    `json:"id"`
	Session      string    `json:"session"`
	Message      *string   `json:"message"`
	When         string    `json:"when"`
	Calendar     *string   `json:"calendar"`
	Conditions   *[]string `json:"conditions"`
	Limits       *[]string `json:"limits"`
	NoLimits     bool      `json:"no_limits"`
	NoConditions bool      `json:"no_conditions"`
	NewSession   string    `json:"new_session"`
}

func (s *Server) edit(ctx context.Context, caller string, raw json.RawMessage) Result {
	var a editArgs
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	target, rec, own, res := s.scoped(ctx, caller, a.Session, a.ID)
	if res != nil {
		return *res
	}
	spec := engine.EditSpec{Message: a.Message, Calendar: a.Calendar, Active: a.Conditions, Limits: a.Limits, NoLimits: a.NoLimits, NoConditions: a.NoConditions, By: caller}
	payload := approvals.Payload{WakeupID: a.ID, NoLimits: a.NoLimits, NoConditions: a.NoConditions, Snap: approvals.SnapshotOf(rec)}
	if a.Message != nil {
		payload.Message, payload.HasMessage = strings.TrimSpace(*a.Message), true
	}
	if a.When != "" {
		at, err := s.d.Dates.Parse(a.When)
		if err != nil {
			return fail("%v", err)
		}
		spec.When = &at
		payload.When = at.Unix()
	}
	if a.Calendar != nil {
		payload.Calendar = *a.Calendar
	}
	if a.Conditions != nil {
		payload.Active, payload.HasActive = *a.Conditions, true
	}
	if a.Limits != nil {
		payload.Limits, payload.HasLimits = *a.Limits, true
	}
	if a.NewSession != "" {
		ns, err := s.target(ctx, caller, a.NewSession)
		if err != nil {
			return fail("%v", err)
		}
		spec.Session = &ns
		payload.NewSession = ns
		if ns == target {
			spec.Session, payload.NewSession = nil, ""
		}
	}
	foreign := !own || (spec.Session != nil && *spec.Session != caller)
	spec.SyntaxOnly = foreign
	if err := s.d.Sched.PrecheckEdit(spec); err != nil {
		return fail("%v", err)
	}
	if foreign {
		if len(payload.Message) > approvals.MaxMessageBytes {
			return fail("a message for another session may be at most %d bytes", approvals.MaxMessageBytes)
		}
		return s.request(ctx, approvals.Request{Op: approvals.OpEdit, Requester: caller, Target: target, Payload: payload})
	}
	r, err := s.d.Sched.Edit(ctx, a.ID, spec)
	if err != nil {
		return fail("%v", err)
	}
	return ok(describe(r))
}

func (s *Server) cancel(ctx context.Context, caller string, raw json.RawMessage) Result {
	var a struct {
		ID      string   `json:"id"`
		IDs     []string `json:"ids"`
		Session string   `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	ids := a.IDs
	if a.ID != "" {
		ids = append([]string{a.ID}, ids...)
	}
	if len(ids) == 0 {
		return fail("give \"id\" or \"ids\"")
	}
	target, err := s.target(ctx, caller, a.Session)
	if err != nil {
		return fail("%v", err)
	}
	if target != caller {
		if len(ids) != 1 {
			return fail("cancelling another session's wakeups needs approval, one id at a time")
		}
		_, rec, _, res := s.scoped(ctx, caller, a.Session, ids[0])
		if res != nil {
			return *res
		}
		return s.request(ctx, approvals.Request{Op: approvals.OpCancel, Requester: caller, Target: target, Payload: approvals.Payload{WakeupID: ids[0], Snap: approvals.SnapshotOf(rec)}})
	}
	var lines []string
	failed := false
	for _, id := range ids {
		if _, err := s.ownedBy(id, caller); err != nil {
			lines = append(lines, fmt.Sprintf("no pending wakeup %s for this session", id))
			failed = true
			continue
		}
		if err := s.d.Sched.Cancel(ctx, id); err != nil {
			lines = append(lines, fmt.Sprintf("%s: %v", id, err))
			failed = true
			continue
		}
		lines = append(lines, "cancelled "+id)
	}
	res := ok(strings.Join(lines, "\n"))
	res.IsError = failed && !strings.Contains(strings.Join(lines, "\n"), "cancelled ")
	return res
}

func (s *Server) fire(ctx context.Context, caller string, raw json.RawMessage) Result {
	var a struct {
		ID      string `json:"id"`
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	target, rec, own, res := s.scoped(ctx, caller, a.Session, a.ID)
	if res != nil {
		return *res
	}
	if !own {
		return s.request(ctx, approvals.Request{Op: approvals.OpFire, Requester: caller, Target: target, Payload: approvals.Payload{WakeupID: a.ID, Snap: approvals.SnapshotOf(rec)}})
	}
	if err := s.d.Sched.FireNow(ctx, a.ID); err != nil {
		return fail("%v", err)
	}
	return ok("fired " + a.ID + " (conditions and limit filters still apply)")
}

func (s *Server) workdir(caller string, raw json.RawMessage) Result {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return fail("%v", err)
	}
	if a.Session != "" && a.Session != caller {
		return fail("a work directory is per session; you can only create your own")
	}
	if !sessionID.MatchString(caller) {
		return fail("invalid session id")
	}
	dir := filepath.Join(s.d.WorkBase, caller)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail("%v", err)
	}
	return ok(dir)
}

type Applier struct {
	sched    Scheduler
	dates    Dates
	now      func() time.Time
	sessions Sessions
}

func NewApplier(sched Scheduler, dates Dates, now func() time.Time, sessions Sessions) *Applier {
	return &Applier{sched: sched, dates: dates, now: now, sessions: sessions}
}

func (a *Applier) check(r approvals.Request) engine.Check {
	return func(rec model.Record) error {
		if rec.Session != r.Target {
			return fmt.Errorf("no pending wakeup %s of session %s any more", r.Payload.WakeupID, r.Target)
		}
		if !r.Payload.Snap.Matches(rec) {
			return fmt.Errorf("wakeup %s changed after the approval was requested; nothing was done, ask again to get the current state approved", r.Payload.WakeupID)
		}
		return nil
	}
}

func (a *Applier) Apply(ctx context.Context, r approvals.Request) (string, error) {
	p := r.Payload
	if r.Op == approvals.OpAdd || p.NewSession != "" {
		for _, ref := range []string{r.Target, p.NewSession} {
			if ref == "" || (r.Op != approvals.OpAdd && ref == r.Target) {
				continue
			}
			if _, err := a.sessions.Resolve(ctx, ref); err != nil {
				return "", err
			}
		}
	}
	switch r.Op {
	case approvals.OpAdd:
		if p.Calendar != "" {
			rec, err := a.sched.AddRecurring(ctx, engine.NewRecurring{Session: r.Target, Message: p.Message, Calendar: p.Calendar, Creator: r.Requester, Active: p.Active, Limits: p.Limits})
			if err != nil {
				return "", err
			}
			return "scheduled " + describe(rec), nil
		}
		rec, err := a.sched.AddOnce(ctx, engine.NewOnce{Session: r.Target, Message: p.Message, At: time.Unix(p.When, 0), Creator: r.Requester, Active: p.Active, Limits: p.Limits})
		if err != nil {
			return "", err
		}
		return "scheduled " + describe(rec), nil
	case approvals.OpEdit:
		spec := engine.EditSpec{NoLimits: p.NoLimits, NoConditions: p.NoConditions, By: r.Requester, Check: a.check(r)}
		if p.HasMessage {
			spec.Message = &p.Message
		}
		if p.When != 0 {
			at := time.Unix(p.When, 0)
			spec.When = &at
		}
		if p.Calendar != "" {
			spec.Calendar = &p.Calendar
		}
		if p.HasActive {
			spec.Active = &p.Active
		}
		if p.HasLimits {
			spec.Limits = &p.Limits
		}
		if p.NewSession != "" {
			spec.Session = &p.NewSession
		}
		rec, err := a.sched.Edit(ctx, p.WakeupID, spec)
		if err != nil {
			return "", err
		}
		return "edited " + describe(rec), nil
	case approvals.OpCancel:
		if err := a.sched.CancelIf(ctx, p.WakeupID, a.check(r)); err != nil {
			return "", err
		}
		return "cancelled " + p.WakeupID, nil
	case approvals.OpFire:
		if err := a.sched.FireNowIf(ctx, p.WakeupID, a.check(r)); err != nil {
			return "", err
		}
		return "fired " + p.WakeupID, nil
	}
	return "", fmt.Errorf("unknown operation %q", r.Op)
}

func (s *Server) recentMissesLocked(caller string) []time.Time {
	now := s.d.Now()
	recent := s.misses[caller][:0]
	for _, t := range s.misses[caller] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	return recent
}

func (s *Server) missesExhausted(caller string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := s.recentMissesLocked(caller)
	s.misses[caller] = recent
	return len(recent) >= maxMissesPerHour
}

func (s *Server) recordMiss(caller string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.misses[caller] = append(s.recentMissesLocked(caller), s.d.Now())
}
