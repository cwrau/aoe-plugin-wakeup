package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/limits"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const maxMessageBytes = 8192

type Engine struct {
	cfg   Config
	log   *slog.Logger
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	ctx   context.Context
	wg    sync.WaitGroup
	addMu sync.Mutex
	sent  map[string][]time.Time
}

func New(cfg Config) *Engine {
	if cfg.NotifyAfter == 0 {
		cfg.NotifyAfter = 2 * time.Hour
	}
	if len(cfg.RetryDelays) == 0 {
		cfg.RetryDelays = []time.Duration{15 * time.Minute, time.Hour}
	}
	if cfg.SendAttempts == 0 {
		cfg.SendAttempts = 20
	}
	if cfg.SendPause == 0 {
		cfg.SendPause = 30 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Engine{cfg: cfg, log: cfg.Log, locks: map[string]*sync.Mutex{}, ctx: context.Background()}
}

func (e *Engine) Wait() { e.wg.Wait() }

func (e *Engine) lock(id string) func() {
	e.mu.Lock()
	l := e.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		e.locks[id] = l
	}
	e.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (e *Engine) iso() string { return e.cfg.Now().Format(time.RFC3339) }

func newID(now time.Time) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(b[:]), nil
}

func (e *Engine) arm(r model.Record) {
	if r.Recurring() {
		e.cfg.Timers.Set("run-"+r.ID, time.Unix(r.NextDue, 0), func() { e.Fire(e.ctx, r.ID, false) })
		return
	}
	if r.Deferred {
		return
	}
	e.cfg.Timers.Set("run-"+r.ID, time.Unix(r.When, 0), func() { e.Fire(e.ctx, r.ID, false) })
}

func (e *Engine) disarm(id string) {
	e.cfg.Timers.Cancel("run-" + id)
	e.cfg.Timers.Cancel("retry-" + id)
}

func (e *Engine) armRetry(r *model.Record) {
	n := r.Retries
	delays := e.cfg.RetryDelays
	delay := delays[min(n, len(delays)-1)]
	r.Retries++
	id := r.ID
	e.cfg.Timers.Set("retry-"+id, e.cfg.Now().Add(delay), func() { e.Fire(e.ctx, id, true) })
}

func (e *Engine) retire(id, status string) error {
	err := e.cfg.Store.Retire(id, status, e.iso())
	e.disarm(id)
	return err
}

func (e *Engine) Start(ctx context.Context) error {
	e.ctx = ctx
	records, err := e.cfg.Store.List()
	if err != nil {
		e.log.Warn("some wakeup records are unreadable", "error", err)
	}
	now := e.cfg.Now()
	for _, r := range records {
		switch {
		case r.Deferred:
			if r.Recurring() {
				e.arm(r)
			}
			if e.unitsActive(r) {
				e.async(func() { e.Fire(ctx, r.ID, true) })
			}
		case !r.Due().After(now):
			r.Deferred, r.DeferredSince = true, r.Due().Format(time.RFC3339)
			if r.Recurring() {
				next, nerr := e.cfg.Calendar.Next(r.Calendar, now)
				if nerr != nil {
					e.log.Warn("cannot compute next run", "id", r.ID, "error", nerr)
					continue
				}
				r.NextDue = next.Unix()
			}
			if perr := e.cfg.Store.Put(r); perr != nil {
				e.log.Warn("cannot persist overdue wakeup", "id", r.ID, "error", perr)
				continue
			}
			e.arm(r)
			e.async(func() { e.Fire(ctx, r.ID, true) })
		default:
			e.arm(r)
		}
	}
	return nil
}

func (e *Engine) async(f func()) {
	e.wg.Go(f)
}

func (e *Engine) unitsActive(r model.Record) bool {
	for _, u := range r.Units() {
		if !e.cfg.Units.Active(u) {
			return false
		}
	}
	return true
}

func (e *Engine) OnUnitActive(ctx context.Context, unit string) {
	records, _ := e.cfg.Store.List()
	for _, r := range records {
		if !r.Deferred {
			continue
		}
		if slices.Contains(r.Units(), unit) {
			e.Fire(ctx, r.ID, true)
		}
	}
}

func (e *Engine) Resync(ctx context.Context) {
	records, _ := e.cfg.Store.List()
	for _, r := range records {
		if r.Deferred && len(r.Units()) > 0 && e.unitsActive(r) {
			e.Fire(ctx, r.ID, true)
		}
	}
}

func joinPlus(items []string) string { return strings.Join(items, "+") }

func (e *Engine) prefix(r model.Record, note string) string {
	var head string
	if r.Recurring() {
		head = fmt.Sprintf("Recurring wakeup %s (%s)", r.ID, r.Calendar)
	} else {
		head = fmt.Sprintf("Scheduled wakeup %s, set %s", r.ID, r.Created)
	}
	if r.Deferred {
		head += ", delayed since " + r.DeferredSince
		if u := r.Units(); len(u) > 0 {
			head += " until " + joinPlus(u) + " was active"
		}
		if note == "" {
			if l := r.Limits(); len(l) > 0 {
				head += ", limit filter " + strings.Join(l, " and ") + " held"
			}
		}
	}
	if note != "" {
		head += ", " + note
	}
	if r.Creator != "" && r.Creator != r.Session {
		head += fmt.Sprintf(", requested by session %s and approved by the user in the aoe UI", r.Creator)
	}
	if r.EditedBy != "" && r.EditedBy != r.Session {
		head += fmt.Sprintf(", message changed by session %s and approved by the user in the aoe UI", r.EditedBy)
	}
	return "[" + head + "] " + r.Message
}

func (e *Engine) firstInactive(r model.Record) (string, bool) {
	for _, u := range r.Units() {
		if !e.cfg.Units.Active(u) {
			return u, true
		}
	}
	return "", false
}

func (e *Engine) notifyIfStale(r *model.Record, reason string) {
	if r.Notified || r.DeferredSince == "" {
		return
	}
	since, err := time.Parse(time.RFC3339, r.DeferredSince)
	if err != nil || e.cfg.Now().Sub(since) < e.cfg.NotifyAfter {
		return
	}
	r.Notified = true
	e.cfg.Host.Notify(e.ctx, r.Session, "aoe-wakeup delayed",
		fmt.Sprintf("Wakeup %s undelivered since %s (%s). It stays pending and is delivered when possible, or fire it from the wakeup tools.", r.ID, r.DeferredSince, reason))
}

func (e *Engine) cancelIfGone(r model.Record, state State) bool {
	if state != StateTrashed && state != StateMissing {
		return false
	}
	if err := e.retire(r.ID, "cancelled: session "+state.String()); err != nil {
		e.log.Warn("cannot retire wakeup of a gone session", "id", r.ID, "error", err)
	}
	e.cfg.Host.Notify(e.ctx, r.Session, "aoe-wakeup cancelled",
		fmt.Sprintf("Session %s is %s; cancelled wakeup %s: %s", r.Session, state, r.ID, r.Message))
	return true
}

func (e *Engine) put(r model.Record) {
	if err := e.cfg.Store.Put(r); err != nil {
		e.log.Error("cannot persist wakeup", "id", r.ID, "error", err)
	}
}

func (e *Engine) markDeferred(r *model.Record) {
	if !r.Deferred {
		r.Deferred = true
		r.DeferredSince = e.iso()
	}
}

func (e *Engine) FireNow(ctx context.Context, id string) error { return e.FireNowIf(ctx, id, nil) }

func (e *Engine) FireNowIf(ctx context.Context, id string, check Check) error {
	if _, ok, err := e.cfg.Store.Get(id); err != nil || !ok {
		return fmt.Errorf("no pending wakeup %s", id)
	}
	if err := e.fireIf(ctx, id, false, check); err != nil {
		return err
	}
	e.changed()
	return nil
}

func (e *Engine) changed() {
	if e.cfg.OnChange != nil {
		e.cfg.OnChange()
	}
}

func (e *Engine) Fire(ctx context.Context, id string, catchup bool) {
	e.fireIf(ctx, id, catchup, nil)
	e.changed()
}

func (e *Engine) fireIf(ctx context.Context, id string, catchup bool, check Check) (checkErr error) {
	defer e.lock(id)()
	r, ok, err := e.cfg.Store.Get(id)
	if err != nil || !ok {
		return
	}
	if check != nil {
		if cerr := check(r); cerr != nil {
			return cerr
		}
	}
	now := e.cfg.Now()

	if !catchup && r.Recurring() && r.NextDue <= now.Unix() {
		if next, nerr := e.cfg.Calendar.Next(r.Calendar, now); nerr == nil {
			r.NextDue = next.Unix()
			e.put(r)
			e.arm(r)
		}
	}

	state, known := StateLive, true
	if s, serr := e.cfg.Host.SessionState(ctx, r.Session); serr != nil {
		known = false
	} else {
		state = s
	}
	if known && e.cancelIfGone(r, state) {
		return
	}
	if known && state == StateArchived {
		e.deferRetry(&r, fmt.Sprintf("session %s is archived", r.Session))
		return
	}

	if catchup && !r.Deferred {
		return
	}

	if !catchup && r.Recurring() && r.LastCatchupEpoch > 0 {
		if iv, ierr := e.cfg.Calendar.Interval(r.Calendar); ierr == nil && now.Unix()-r.LastCatchupEpoch < int64(iv/time.Second)/2 {
			r.LastCatchupEpoch = 0
			r.Absorbed++
			e.put(r)
			return
		}
	}

	if _, bad := e.firstInactive(r); bad {
		if r.Deferred {
			if !catchup {
				r.Coalesced++
			}
		} else {
			r.Deferred, r.DeferredSince = true, e.iso()
		}
		if inactive2, still := e.firstInactive(r); still {
			e.notifyIfStale(&r, "waiting for "+inactive2)
			e.put(r)
			return
		}
		e.put(r)
	}

	outcome, note := limits.Evaluate(r.Limits(), e.cfg.UsagePath, now)
	if outcome == limits.NotMet {
		if r.Recurring() {
			r.LimitSkipped++
			r.Deferred, r.DeferredSince, r.Retries, r.Notified = false, "", 0, false
			e.cfg.Timers.Cancel("retry-" + r.ID)
			e.put(r)
			return
		}
		e.markDeferred(&r)
		e.armRetry(&r)
		e.put(r)
		return
	}
	if outcome == limits.Holds {
		note = ""
	}

	wasDeferred := r.Deferred
	message := e.prefix(r, note)
	if !e.allowSend(r.Session, now) {
		e.deferRetry(&r, fmt.Sprintf("more than %d wakeups were delivered to session %s within the last hour", maxSendsPerHour, r.Session))
		return
	}

	for attempt := 1; attempt <= e.cfg.SendAttempts; attempt++ {
		if attempt > 1 || !known {
			s, serr := e.cfg.Host.SessionState(ctx, r.Session)
			known = serr == nil
			if known {
				state = s
				if e.cancelIfGone(r, state) {
					return
				}
			}
		}
		if known {
			serr := e.cfg.Host.Send(ctx, r.Session, message)
			if serr == nil {
				e.delivered(&r, wasDeferred, now)
				return
			}
			if se, isSend := errors.AsType[*SendError](serr); isSend {
				switch se.Kind {
				case "session_trashed":
					e.cancelIfGone(r, StateTrashed)
					return
				case "session_not_found":
					e.cancelIfGone(r, StateMissing)
					return
				case "session_archived", "ignored", "rate_limited":
					e.deferRetry(&r, fmt.Sprintf("delivery to session %s refused: %s", r.Session, se.Kind))
					return
				}
			}
			e.log.Warn("delivery failed", "id", r.ID, "attempt", attempt, "error", serr)
		}
		if attempt < e.cfg.SendAttempts {
			e.cfg.Sleep(ctx, e.cfg.SendPause)
		}
	}
	e.deferRetry(&r, fmt.Sprintf("delivery to session %s keeps failing", r.Session))
	return nil
}

func (e *Engine) deferRetry(r *model.Record, reason string) {
	if !r.Deferred {
		r.Deferred, r.DeferredSince = true, e.iso()
	}
	e.armRetry(r)
	e.notifyIfStale(r, reason)
	e.put(*r)
}

func (e *Engine) delivered(r *model.Record, wasDeferred bool, now time.Time) {
	if !r.Recurring() {
		if err := e.retire(r.ID, "fired"); err != nil {
			e.log.Error("cannot retire fired wakeup", "id", r.ID, "error", err)
		}
		return
	}
	r.LastFired = e.iso()
	r.Runs++
	r.Deferred, r.DeferredSince, r.Retries, r.Notified = false, "", 0, false
	if wasDeferred {
		r.LastCatchupEpoch = now.Unix()
	} else {
		r.LastCatchupEpoch = 0
	}
	e.cfg.Timers.Cancel("retry-" + r.ID)
	e.put(*r)
}

func validateMessage(m string) (string, error) {
	m = strings.TrimSpace(m)
	if m == "" {
		return "", errors.New("message is empty")
	}
	if len(m) > maxMessageBytes {
		return "", fmt.Errorf("message is longer than %d bytes; put long instructions in a file and message the path", maxMessageBytes)
	}
	if err := model.ValidMessageText(m); err != nil {
		return "", err
	}
	return m, nil
}

func conditionsOf(active, lim []string) *model.Conditions {
	c := &model.Conditions{Active: active, Limits: lim}
	if c.Empty() {
		return nil
	}
	return c
}

func (e *Engine) PrecheckOnce(n NewOnce) error {
	if _, err := validateMessage(n.Message); err != nil {
		return err
	}
	if !n.At.After(e.cfg.Now()) {
		return fmt.Errorf("WHEN is in the past: %s", n.At.Format("2006-01-02 15:04:05 MST"))
	}
	_, _, err := e.vet(n.Active, n.Limits, n.SyntaxOnly)
	return err
}

func (e *Engine) PrecheckRecurring(n NewRecurring) error {
	if _, err := validateMessage(n.Message); err != nil {
		return err
	}
	if _, err := e.vetCalendar(n.Calendar); err != nil {
		return err
	}
	_, _, err := e.vet(n.Active, n.Limits, n.SyntaxOnly)
	return err
}

func (e *Engine) PrecheckEdit(s EditSpec) error {
	if s.When != nil && s.Calendar != nil {
		return errors.New("when and calendar are mutually exclusive")
	}
	if s.When != nil && !s.When.After(e.cfg.Now()) {
		return fmt.Errorf("WHEN is in the past: %s", s.When.Format("2006-01-02 15:04:05 MST"))
	}
	if s.Calendar != nil {
		if _, err := e.vetCalendar(*s.Calendar); err != nil {
			return err
		}
	}
	var active, lim []string
	if s.Active != nil {
		active = *s.Active
	}
	if s.Limits != nil {
		lim = *s.Limits
	}
	if _, _, err := e.vet(active, lim, s.SyntaxOnly); err != nil {
		return err
	}
	if s.Message != nil {
		if _, err := validateMessage(*s.Message); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) AddOnce(ctx context.Context, n NewOnce) (model.Record, error) {
	n.SyntaxOnly = false
	if err := e.PrecheckOnce(n); err != nil {
		return model.Record{}, err
	}
	msg, _ := validateMessage(n.Message)
	active, lim, _ := e.vet(n.Active, n.Limits, false)
	now := e.cfg.Now()
	id, err := newID(now)
	if err != nil {
		return model.Record{}, err
	}
	r := model.Record{ID: id, Session: n.Session, Message: msg, Created: now.Format(time.RFC3339), Creator: n.Creator,
		When: n.At.Unix(), Condition: conditionsOf(active, lim)}
	e.addMu.Lock()
	defer e.addMu.Unlock()
	if err := e.checkCaps(n.Creator); err != nil {
		return model.Record{}, err
	}
	return e.persistAndArm(r)
}

func (e *Engine) AddRecurring(ctx context.Context, n NewRecurring) (model.Record, error) {
	n.SyntaxOnly = false
	if err := e.PrecheckRecurring(n); err != nil {
		return model.Record{}, err
	}
	msg, _ := validateMessage(n.Message)
	active, lim, _ := e.vet(n.Active, n.Limits, false)
	now := e.cfg.Now()
	next, _ := e.cfg.Calendar.Next(n.Calendar, now)
	id, err := newID(now)
	if err != nil {
		return model.Record{}, err
	}
	r := model.Record{ID: id, Session: n.Session, Message: msg, Created: now.Format(time.RFC3339), Creator: n.Creator,
		Calendar: n.Calendar, NextDue: next.Unix(), Condition: conditionsOf(active, lim)}
	e.addMu.Lock()
	defer e.addMu.Unlock()
	if err := e.checkCaps(n.Creator); err != nil {
		return model.Record{}, err
	}
	return e.persistAndArm(r)
}

func (e *Engine) persistAndArm(r model.Record) (model.Record, error) {
	if err := e.cfg.Store.Put(r); err != nil {
		return model.Record{}, err
	}
	e.arm(r)
	e.changed()
	return r, nil
}

func (e *Engine) Cancel(ctx context.Context, id string) error { return e.CancelIf(ctx, id, nil) }

func (e *Engine) CancelIf(ctx context.Context, id string, check Check) error {
	err := e.cancel(id, check)
	if err == nil {
		e.changed()
	}
	return err
}

func (e *Engine) cancel(id string, check Check) error {
	defer e.lock(id)()
	r, ok, err := e.cfg.Store.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no pending wakeup %s", id)
	}
	if check != nil {
		if err := check(r); err != nil {
			return err
		}
	}
	return e.retire(id, "cancelled")
}

func (e *Engine) Edit(ctx context.Context, id string, s EditSpec) (model.Record, error) {
	if s.When != nil && s.Calendar != nil {
		return model.Record{}, errors.New("when and calendar are mutually exclusive")
	}
	now := e.cfg.Now()
	if s.When != nil && !s.When.After(now) {
		return model.Record{}, fmt.Errorf("WHEN is in the past: %s", s.When.Format("2006-01-02 15:04:05 MST"))
	}
	var next time.Time
	if s.Calendar != nil {
		n, err := e.vetCalendar(*s.Calendar)
		if err != nil {
			return model.Record{}, err
		}
		next = n
	}
	var active, lim []string
	if s.Active != nil {
		active = *s.Active
	}
	if s.Limits != nil {
		lim = *s.Limits
	}
	active, lim, err := e.vet(active, lim, false)
	if err != nil {
		return model.Record{}, err
	}
	if s.Message != nil {
		m, err := validateMessage(*s.Message)
		if err != nil {
			return model.Record{}, err
		}
		s.Message = &m
	}

	defer e.lock(id)()
	r, ok, err := e.cfg.Store.Get(id)
	if err != nil {
		return model.Record{}, err
	}
	if !ok {
		return model.Record{}, fmt.Errorf("no pending wakeup %s", id)
	}
	if s.Check != nil {
		if err := s.Check(r); err != nil {
			return model.Record{}, err
		}
	}

	reschedule := s.When != nil || s.Calendar != nil || s.Active != nil || s.Limits != nil || s.NoLimits || s.NoConditions
	if s.Message != nil {
		r.Message = *s.Message
		r.EditedBy = ""
		if s.By != "" {
			r.EditedBy = s.By
		}
	}
	if s.Session != nil {
		r.Session = *s.Session
	}
	if s.When != nil {
		r.Calendar, r.Runs, r.Absorbed, r.LastFired, r.NextDue = "", 0, 0, "", 0
		r.When = s.When.Unix()
	}
	if s.Calendar != nil {
		r.When = 0
		r.Calendar = *s.Calendar
		r.NextDue = next.Unix()
	}
	cond := model.Conditions{}
	if r.Condition != nil {
		cond = *r.Condition
	}
	if s.Active != nil {
		cond.Active = active
	}
	if s.Limits != nil {
		cond.Limits = lim
	}
	if s.NoLimits {
		cond.Limits = nil
	}
	r.Condition = &cond
	if s.NoConditions {
		r.Condition = nil
	}
	if r.Condition.Empty() {
		r.Condition = nil
	}
	if reschedule {
		r.Deferred, r.DeferredSince, r.Coalesced, r.LastCatchupEpoch, r.Retries, r.Notified, r.LimitSkipped = false, "", 0, 0, 0, false, 0
		e.disarm(id)
	} else {
		e.cfg.Timers.Cancel("run-" + id)
	}
	r.Edited = e.iso()
	if err := e.cfg.Store.Put(r); err != nil {
		return model.Record{}, err
	}
	e.arm(r)
	e.changed()
	return r, nil
}
