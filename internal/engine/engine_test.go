package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

var thursday = time.Date(2026, 10, 29, 12, 0, 0, 0, time.Local)

type fakeHost struct {
	mu       sync.Mutex
	state    State
	stateErr error
	sendErr  []error
	sent     []string
	notes    []string
	statesAt []State
}

func (h *fakeHost) SessionState(context.Context, string) (State, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.statesAt) > 0 {
		s := h.statesAt[0]
		h.statesAt = h.statesAt[1:]
		h.state = s
	}
	return h.state, h.stateErr
}

func (h *fakeHost) Send(_ context.Context, id, msg string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sendErr) > 0 {
		err := h.sendErr[0]
		h.sendErr = h.sendErr[1:]
		if err != nil {
			return err
		}
	}
	h.sent = append(h.sent, id+"|"+msg)
	return nil
}

func (h *fakeHost) Notify(_ context.Context, session, title, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notes = append(h.notes, session+"|"+title+"|"+body)
}

type fakeUnits struct {
	mu     sync.Mutex
	active map[string]bool
	loaded map[string]bool
}

func (u *fakeUnits) Active(n string) bool { u.mu.Lock(); defer u.mu.Unlock(); return u.active[n] }
func (u *fakeUnits) Loaded(n string) bool { u.mu.Lock(); defer u.mu.Unlock(); return u.loaded[n] }
func (u *fakeUnits) set(n string, v bool) { u.mu.Lock(); defer u.mu.Unlock(); u.active[n] = v }

type fakeCal struct{}

func (fakeCal) Next(spec string, after time.Time) (time.Time, error) {
	switch spec {
	case "Mon..Fri 10:00":
		t := time.Date(after.Year(), after.Month(), after.Day(), 10, 0, 0, 0, after.Location())
		for !t.After(after) || t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			t = t.AddDate(0, 0, 1)
		}
		return t, nil
	case "every-second", "every-4-min", "every-5-min":
		return after.Add(time.Second), nil
	case "daily":
		t := time.Date(after.Year(), after.Month(), after.Day(), 10, 0, 0, 0, after.Location())
		for !t.After(after) {
			t = t.AddDate(0, 0, 1)
		}
		return t, nil
	}
	return time.Time{}, errors.New("invalid calendar")
}

func (fakeCal) Interval(spec string) (time.Duration, error) {
	switch spec {
	case "every-second":
		return time.Second, nil
	case "every-4-min":
		return 4 * time.Minute, nil
	case "every-5-min":
		return 5 * time.Minute, nil
	}
	if spec == "Mon..Fri 10:00" || spec == "daily" {
		return 24 * time.Hour, nil
	}
	return 0, errors.New("invalid calendar")
}

type fakeTimers struct {
	mu sync.Mutex
	at map[string]time.Time
	fn map[string]func()
}

func (t *fakeTimers) Set(k string, at time.Time, fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.at[k], t.fn[k] = at, fn
}

func (t *fakeTimers) Cancel(k string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.at, k)
	delete(t.fn, k)
}

func (t *fakeTimers) has(k string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.at[k]
	return ok
}

type env struct {
	e      *Engine
	host   *fakeHost
	units  *fakeUnits
	timers *fakeTimers
	st     *store.Store
	dir    string
	now    time.Time
	sleeps int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	v := &env{
		host:   &fakeHost{},
		units:  &fakeUnits{active: map[string]bool{}, loaded: map[string]bool{"work.target": true}},
		timers: &fakeTimers{at: map[string]time.Time{}, fn: map[string]func(){}},
		st:     store.New(filepath.Join(dir, "records")),
		dir:    dir,
		now:    thursday,
	}
	v.e = New(Config{
		Store: v.st, Host: v.host, Units: v.units, Calendar: fakeCal{}, Timers: v.timers,
		Now:       func() time.Time { return v.now },
		Sleep:     func(context.Context, time.Duration) { v.sleeps++ },
		UsagePath: filepath.Join(dir, "usage.json"),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return v
}

func (v *env) oneShot(extra func(*model.Record)) model.Record {
	r := model.Record{ID: "t1", Session: "s1", Message: "hi", Created: "2026-10-29T11:00:00+01:00", When: v.now.Add(-time.Minute).Unix()}
	if extra != nil {
		extra(&r)
	}
	if err := v.st.Put(r); err != nil {
		panic(err)
	}
	return r
}

func (v *env) recurring(extra func(*model.Record)) model.Record {
	next, _ := fakeCal{}.Next("Mon..Fri 10:00", v.now)
	r := model.Record{ID: "t1", Session: "s1", Message: "hi", Created: "2026-10-29T11:00:00+01:00", Calendar: "Mon..Fri 10:00", NextDue: next.Unix()}
	if extra != nil {
		extra(&r)
	}
	if err := v.st.Put(r); err != nil {
		panic(err)
	}
	return r
}

func (v *env) rec(t *testing.T) model.Record {
	t.Helper()
	r, ok, err := v.st.Get("t1")
	if err != nil || !ok {
		t.Fatalf("record t1 missing: ok=%v err=%v", ok, err)
	}
	return r
}

func (v *env) done(t *testing.T) model.Record {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(v.st.Dir(), "done", "t1.json"))
	if err != nil {
		t.Fatalf("no done record: %v", err)
	}
	var r model.Record
	if err := jsonUnmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (v *env) fire(catchup bool) {
	v.e.Fire(context.Background(), "t1", catchup)
}

func limitsFile(t *testing.T, v *env, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(v.dir, "usage.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(v.dir, "usage.json"), v.now, v.now); err != nil {
		t.Fatal(err)
	}
}

func TestOneShotIsDeliveredAndFinished(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.fire(false)
	want := "s1|[Scheduled wakeup t1, set 2026-10-29T11:00:00+01:00] hi"
	if len(v.host.sent) != 1 || v.host.sent[0] != want {
		t.Fatalf("sent %q, want %q", v.host.sent, want)
	}
	if got := v.done(t); got.Status != "fired" || got.Finished == "" {
		t.Fatalf("done record: %+v", got)
	}
	if _, ok, _ := v.st.Get("t1"); ok {
		t.Fatal("one-shot still pending")
	}
}

func TestRecurringIsDeliveredStaysPendingAndRearms(t *testing.T) {
	v := newEnv(t)
	r := v.recurring(nil)
	v.now = time.Unix(r.NextDue, 0)
	v.fire(false)
	want := "s1|[Recurring wakeup t1 (Mon..Fri 10:00)] hi"
	if len(v.host.sent) != 1 || v.host.sent[0] != want {
		t.Fatalf("sent %q, want %q", v.host.sent, want)
	}
	got := v.rec(t)
	if got.Runs != 1 || got.LastFired == "" || got.LastCatchupEpoch != 0 {
		t.Fatalf("record: %+v", got)
	}
	next, _ := fakeCal{}.Next("Mon..Fri 10:00", v.now)
	if got.NextDue != next.Unix() {
		t.Fatalf("next_due %d, want %d", got.NextDue, next.Unix())
	}
	if !v.timers.has("run-t1") {
		t.Fatal("next run not armed")
	}
}

func TestTrashedAndMissingSessionsCancelAndNotify(t *testing.T) {
	for _, st := range []State{StateTrashed, StateMissing} {
		t.Run(st.String(), func(t *testing.T) {
			v := newEnv(t)
			v.oneShot(nil)
			v.host.state = st
			v.fire(false)
			if len(v.host.sent) != 0 {
				t.Fatalf("sent to a gone session: %v", v.host.sent)
			}
			if got := v.done(t); got.Status != "cancelled: session "+st.String() {
				t.Fatalf("status %q", got.Status)
			}
			if len(v.host.notes) != 1 || !strings.Contains(v.host.notes[0], "s1|aoe-wakeup cancelled|Session s1 is "+st.String()+"; cancelled wakeup t1: hi") {
				t.Fatalf("notes %q", v.host.notes)
			}
		})
	}
}

func TestSendTrashedErrorCancelsInsteadOfRetrying(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.host.sendErr = []error{&SendError{Kind: "session_trashed"}}
	v.fire(false)
	if got := v.done(t); got.Status != "cancelled: session trashed" {
		t.Fatalf("status %q", got.Status)
	}
	if len(v.host.sent) != 0 || v.sleeps != 0 {
		t.Fatalf("sent=%v sleeps=%d", v.host.sent, v.sleeps)
	}
}

func TestTrashedDuringDeliveryRetriesStopsSending(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.host.sendErr = []error{errors.New("boom")}
	v.host.statesAt = []State{StateLive, StateTrashed}
	v.fire(false)
	if len(v.host.sent) != 0 {
		t.Fatalf("sent after trash: %v", v.host.sent)
	}
	if got := v.done(t); got.Status != "cancelled: session trashed" {
		t.Fatalf("status %q", got.Status)
	}
}

func TestStateUnreadableNeverSendsUncheckedAndDefers(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.host.stateErr = errors.New("list failed")
	v.fire(false)
	if len(v.host.sent) != 0 {
		t.Fatalf("sent with unknown state: %v", v.host.sent)
	}
	got := v.rec(t)
	if !got.Deferred || got.DeferredSince == "" {
		t.Fatalf("not deferred: %+v", got)
	}
	if !v.timers.has("retry-t1") {
		t.Fatal("no retry armed")
	}
	if v.sleeps != 19 && v.sleeps != 20 {
		t.Fatalf("sleeps %d, want 19 or 20 pauses over 20 attempts", v.sleeps)
	}
}

func TestDeliveryFailsTwentyTimesThenDefersWithBackoff(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	errs := make([]error, 20)
	for i := range errs {
		errs[i] = errors.New("worker not ready")
	}
	v.host.sendErr = errs
	v.fire(false)
	got := v.rec(t)
	if !got.Deferred || got.Retries != 1 || !v.timers.has("retry-t1") {
		t.Fatalf("record %+v retry=%v", got, v.timers.has("retry-t1"))
	}
	if len(v.host.sent) != 0 {
		t.Fatal("sent despite failures")
	}
}

func TestArchivedSessionIsKeptNotCancelled(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.host.state = StateArchived
	v.fire(false)
	if _, ok, _ := v.st.Get("t1"); !ok {
		t.Fatal("archived session cancelled the wakeup")
	}
	if len(v.host.sent) != 0 || !v.rec(t).Deferred {
		t.Fatalf("sent=%v rec=%+v", v.host.sent, v.rec(t))
	}
}

func TestUnitInactiveDefersWithoutPollingThenCatchesUpWithNote(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Active: []string{"work.target"}} })
	v.fire(false)
	got := v.rec(t)
	if !got.Deferred || len(v.host.sent) != 0 {
		t.Fatalf("rec %+v sent %v", got, v.host.sent)
	}
	if v.timers.has("retry-t1") {
		t.Fatal("unit condition must be event driven, no polling retry")
	}
	since := got.DeferredSince
	v.now = v.now.Add(3 * time.Hour)
	v.units.set("work.target", true)
	v.e.OnUnitActive(context.Background(), "work.target")
	want := fmt.Sprintf("s1|[Recurring wakeup t1 (Mon..Fri 10:00), delayed since %s until work.target was active] hi", since)
	if len(v.host.sent) != 1 || v.host.sent[0] != want {
		t.Fatalf("sent %q want %q", v.host.sent, want)
	}
	got = v.rec(t)
	if got.Deferred || got.LastCatchupEpoch != v.now.Unix() || got.Runs != 1 {
		t.Fatalf("after catch-up: %+v", got)
	}
}

func TestUnitStartingIgnoresRecordsWithoutThatCondition(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) {
		r.Deferred, r.DeferredSince = true, "x"
		r.Condition = &model.Conditions{Active: []string{"other.target"}}
	})
	v.units.set("other.target", false)
	v.e.OnUnitActive(context.Background(), "work.target")
	if len(v.host.sent) != 0 {
		t.Fatalf("delivered for the wrong unit: %v", v.host.sent)
	}
}

func TestMissedRunsWhileDeferredCoalesce(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Active: []string{"work.target"}} })
	v.fire(false)
	v.fire(false)
	v.fire(false)
	if got := v.rec(t); got.Coalesced != 2 {
		t.Fatalf("coalesced %d, want 2", got.Coalesced)
	}
	v.fire(true)
	if got := v.rec(t); got.Coalesced != 2 {
		t.Fatalf("a catch-up run is not a folded run: %d", got.Coalesced)
	}
}

func TestRunShortlyAfterCatchupIsAbsorbed(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.LastCatchupEpoch = v.now.Add(-time.Hour).Unix() })
	v.fire(false)
	if len(v.host.sent) != 0 {
		t.Fatalf("delivered twice: %v", v.host.sent)
	}
	got := v.rec(t)
	if got.Absorbed != 1 || got.LastCatchupEpoch != 0 {
		t.Fatalf("rec %+v", got)
	}
}

func TestWeekdayRunLongAfterCatchupIsNotAbsorbed(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.LastCatchupEpoch = v.now.Add(-23 * time.Hour).Unix() })
	v.fire(false)
	if len(v.host.sent) != 1 {
		t.Fatalf("sent %v", v.host.sent)
	}
}

func TestCatchupRunWithoutDeferralDoesNothing(t *testing.T) {
	v := newEnv(t)
	v.recurring(nil)
	v.fire(true)
	if len(v.host.sent) != 0 {
		t.Fatalf("sent %v", v.host.sent)
	}
}

func TestStaleDeferralNotifiesOnce(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Active: []string{"work.target"}} })
	v.fire(false)
	if len(v.host.notes) != 0 {
		t.Fatalf("notified immediately: %v", v.host.notes)
	}
	v.now = v.now.Add(2*time.Hour + time.Minute)
	v.fire(false)
	v.fire(false)
	if len(v.host.notes) != 1 || !strings.HasPrefix(v.host.notes[0], "s1|aoe-wakeup delayed|Wakeup t1 undelivered since ") {
		t.Fatalf("notes %q", v.host.notes)
	}
	if !strings.Contains(v.host.notes[0], "waiting for work.target") {
		t.Fatalf("reason missing: %q", v.host.notes[0])
	}
}

const usageHigh = `{"limitUsed": 40, "weeklyLimitUsed": 95}`

func TestLimitNotMetSkipsRecurringRun(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Limits: []string{"weekly<90"}} })
	limitsFile(t, v, usageHigh)
	v.fire(false)
	got := v.rec(t)
	if len(v.host.sent) != 0 || got.LimitSkipped != 1 || got.Deferred || v.timers.has("retry-t1") {
		t.Fatalf("sent=%v rec=%+v", v.host.sent, got)
	}
}

func TestLimitNotMetDefersOneShotWithRetryThenDelivers(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.Condition = &model.Conditions{Limits: []string{"weekly<90"}} })
	limitsFile(t, v, usageHigh)
	v.fire(false)
	got := v.rec(t)
	if len(v.host.sent) != 0 || !got.Deferred || !v.timers.has("retry-t1") || len(v.host.notes) != 0 {
		t.Fatalf("sent=%v rec=%+v notes=%v", v.host.sent, got, v.host.notes)
	}
	limitsFile(t, v, `{"limitUsed": 40, "weeklyLimitUsed": 50}`)
	v.fire(true)
	if len(v.host.sent) != 1 || !strings.Contains(v.host.sent[0], ", limit filter weekly<90 held]") {
		t.Fatalf("sent %q", v.host.sent)
	}
	if v.done(t).Status != "fired" {
		t.Fatal("not finished")
	}
}

func TestLimitNotMetDropsRecurringCatchupAndClearsDeferral(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) {
		r.Deferred, r.DeferredSince, r.Retries, r.Notified = true, "x", 2, true
		r.Condition = &model.Conditions{Limits: []string{"weekly<90"}}
	})
	limitsFile(t, v, usageHigh)
	v.fire(true)
	got := v.rec(t)
	if got.Deferred || got.Retries != 0 || got.Notified || got.LimitSkipped != 1 || len(v.host.sent) != 0 {
		t.Fatalf("rec %+v sent %v", got, v.host.sent)
	}
}

func TestUncheckedLimitDeliversWithNoteInPrefix(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Limits: []string{"weekly>90"}} })
	v.fire(false)
	want := "s1|[Recurring wakeup t1 (Mon..Fri 10:00), limit filter unchecked: usage data missing] hi"
	if len(v.host.sent) != 1 || v.host.sent[0] != want {
		t.Fatalf("sent %q want %q", v.host.sent, want)
	}
}

func TestHeldLimitKeepsPrefixClean(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Condition = &model.Conditions{Limits: []string{"weekly>90"}} })
	limitsFile(t, v, usageHigh)
	v.fire(false)
	if want := "s1|[Recurring wakeup t1 (Mon..Fri 10:00)] hi"; len(v.host.sent) != 1 || v.host.sent[0] != want {
		t.Fatalf("sent %q want %q", v.host.sent, want)
	}
}

func TestConcurrentFiresDeliverOnce(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { v.fire(false) })
	}
	wg.Wait()
	if len(v.host.sent) != 1 {
		t.Fatalf("delivered %d times", len(v.host.sent))
	}
}

func TestStartArmsFutureAndDeliversOverdueAndDeferred(t *testing.T) {
	v := newEnv(t)
	v.st.Put(model.Record{ID: "future", Session: "s1", Message: "later", Created: "c", When: v.now.Add(time.Hour).Unix()})
	v.st.Put(model.Record{ID: "overdue", Session: "s2", Message: "late", Created: "c", When: v.now.Add(-time.Hour).Unix()})
	v.st.Put(model.Record{ID: "held", Session: "s3", Message: "held", Created: "c", When: v.now.Add(-time.Hour).Unix(), Deferred: true, DeferredSince: "2026-10-29T10:00:00+01:00"})
	if err := v.e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	v.e.Wait()
	if !v.timers.has("run-future") {
		t.Fatal("future one-shot not armed")
	}
	got := strings.Join(v.host.sent, "\n")
	if !strings.Contains(got, "s2|[Scheduled wakeup overdue, set c, delayed since ") || !strings.Contains(got, "s3|[Scheduled wakeup held, set c, delayed since 2026-10-29T10:00:00+01:00] held") {
		t.Fatalf("sent:\n%s", got)
	}
	if strings.Contains(got, "later") {
		t.Fatal("future wakeup delivered early")
	}
}

func TestStartDefersOverdueRecurringIntoOneCatchupAndRearms(t *testing.T) {
	v := newEnv(t)
	past := v.now.Add(-5 * 24 * time.Hour)
	v.recurring(func(r *model.Record) { r.NextDue = past.Unix() })
	if err := v.e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	v.e.Wait()
	if len(v.host.sent) != 1 || !strings.Contains(v.host.sent[0], "[Recurring wakeup t1 (Mon..Fri 10:00), delayed since ") {
		t.Fatalf("sent %q", v.host.sent)
	}
	got := v.rec(t)
	if got.NextDue <= v.now.Unix() || !v.timers.has("run-t1") || got.LastCatchupEpoch != v.now.Unix() {
		t.Fatalf("rec %+v", got)
	}
}

func TestStartLeavesUnitDeferredOneShotWithoutTimerUntilUnitStarts(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) {
		r.Condition = &model.Conditions{Active: []string{"work.target"}}
		r.Deferred, r.DeferredSince = true, "x"
	})
	if err := v.e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	v.e.Wait()
	if len(v.host.sent) != 0 || v.timers.has("run-t1") {
		t.Fatalf("sent=%v timer=%v", v.host.sent, v.timers.has("run-t1"))
	}
}

func TestAddValidatesAndArms(t *testing.T) {
	v := newEnv(t)
	ctx := context.Background()
	future := v.now.Add(time.Hour)
	if _, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "m", At: v.now.Add(-time.Minute)}); err == nil {
		t.Error("past one-shot accepted")
	}
	if _, err := v.e.AddRecurring(ctx, NewRecurring{Session: "s1", Message: "m", Calendar: "nonsense"}); err == nil {
		t.Error("bad calendar accepted")
	}
	if _, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "m", At: future, Active: []string{"nope.target"}}); err == nil {
		t.Error("unknown unit accepted")
	}
	if _, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "m", At: future, Limits: []string{"bad"}}); err == nil {
		t.Error("bad limit accepted")
	}
	if _, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "  ", At: future}); err == nil {
		t.Error("empty message accepted")
	}
	r, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "m", At: future, Creator: "s9", Active: []string{"work.target"}})
	if err != nil {
		t.Fatal(err)
	}
	if !v.timers.has("run-"+r.ID) || r.Creator != "s9" || r.Condition == nil || r.Condition.Active[0] != "work.target" {
		t.Fatalf("record %+v", r)
	}
	rr, err := v.e.AddRecurring(ctx, NewRecurring{Session: "s1", Message: "m", Calendar: "Mon..Fri 10:00"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.NextDue == 0 || !v.timers.has("run-"+rr.ID) {
		t.Fatalf("recurring %+v", rr)
	}
	if r.ID == rr.ID {
		t.Fatal("ids collide")
	}
}

func TestCancelRetiresAndStopsTimers(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	v.timers.Set("run-t1", v.now, func() {})
	v.timers.Set("retry-t1", v.now, func() {})
	if err := v.e.Cancel(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if v.done(t).Status != "cancelled" || v.timers.has("run-t1") || v.timers.has("retry-t1") {
		t.Fatal("not fully cancelled")
	}
	if err := v.e.Cancel(context.Background(), "t1"); err == nil {
		t.Fatal("cancelling twice must error")
	}
}

func TestEditMessageOnlyKeepsPendingDeferral(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Deferred, r.DeferredSince, r.Coalesced = true, "x", 3 })
	msg := "new"
	got, err := v.e.Edit(context.Background(), "t1", EditSpec{Message: &msg})
	if err != nil {
		t.Fatal(err)
	}
	if got.Message != "new" || !got.Deferred || got.Coalesced != 3 || got.Edited == "" {
		t.Fatalf("%+v", got)
	}
}

func TestEditScheduleOrConditionsResetsDeferral(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) {
		r.Deferred, r.DeferredSince, r.Coalesced, r.Retries, r.Notified, r.LimitSkipped, r.LastCatchupEpoch = true, "x", 3, 2, true, 1, 5
	})
	units := []string{"work.target"}
	got, err := v.e.Edit(context.Background(), "t1", EditSpec{Active: &units})
	if err != nil {
		t.Fatal(err)
	}
	if got.Deferred || got.Coalesced != 0 || got.Retries != 0 || got.Notified || got.LimitSkipped != 0 || got.LastCatchupEpoch != 0 {
		t.Fatalf("deferral state kept: %+v", got)
	}
	if got.Condition == nil || got.Condition.Active[0] != "work.target" {
		t.Fatalf("units %+v", got.Condition)
	}
}

func TestEditWhenTurnsRecurringIntoOneShot(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) { r.Runs, r.Absorbed, r.LastFired = 4, 1, "y" })
	at := v.now.Add(2 * time.Hour)
	got, err := v.e.Edit(context.Background(), "t1", EditSpec{When: &at})
	if err != nil {
		t.Fatal(err)
	}
	if got.Calendar != "" || got.Runs != 0 || got.Absorbed != 0 || got.LastFired != "" || got.When != at.Unix() || got.NextDue != 0 {
		t.Fatalf("%+v", got)
	}
	if !v.timers.has("run-t1") {
		t.Fatal("not re-armed")
	}
}

func TestEditCalendarTurnsOneShotIntoRecurring(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.When = v.now.Add(time.Hour).Unix() })
	cal := "daily"
	got, err := v.e.Edit(context.Background(), "t1", EditSpec{Calendar: &cal})
	if err != nil {
		t.Fatal(err)
	}
	if got.When != 0 || got.Calendar != "daily" || got.NextDue == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestEditLimitsAndConditionsVariants(t *testing.T) {
	v := newEnv(t)
	v.recurring(func(r *model.Record) {
		r.Condition = &model.Conditions{Active: []string{"work.target"}, Limits: []string{"weekly>90"}}
	})
	ctx := context.Background()
	lim := []string{"session>50"}
	got, err := v.e.Edit(ctx, "t1", EditSpec{Limits: &lim})
	if err != nil || got.Condition.Active[0] != "work.target" || got.Condition.Limits[0] != "session>50" {
		t.Fatalf("limits replace keeps units: %+v %v", got.Condition, err)
	}
	got, err = v.e.Edit(ctx, "t1", EditSpec{NoLimits: true})
	if err != nil || len(got.Condition.Limits) != 0 || got.Condition.Active[0] != "work.target" {
		t.Fatalf("no-limits: %+v %v", got.Condition, err)
	}
	got, err = v.e.Edit(ctx, "t1", EditSpec{NoConditions: true})
	if err != nil || got.Condition != nil {
		t.Fatalf("no-conditions: %+v %v", got.Condition, err)
	}
}

func TestEditRejectsBadInputAndBothWhenAndCalendar(t *testing.T) {
	v := newEnv(t)
	v.recurring(nil)
	ctx := context.Background()
	at := v.now.Add(time.Hour)
	cal := "daily"
	if _, err := v.e.Edit(ctx, "t1", EditSpec{When: &at, Calendar: &cal}); err == nil {
		t.Error("when+calendar accepted")
	}
	past := v.now.Add(-time.Hour)
	if _, err := v.e.Edit(ctx, "t1", EditSpec{When: &past}); err == nil {
		t.Error("past when accepted")
	}
	bad := "nonsense"
	if _, err := v.e.Edit(ctx, "t1", EditSpec{Calendar: &bad}); err == nil {
		t.Error("bad calendar accepted")
	}
	if _, err := v.e.Edit(ctx, "nope", EditSpec{}); err == nil {
		t.Error("unknown id accepted")
	}
	units := []string{"nope.target"}
	if _, err := v.e.Edit(ctx, "t1", EditSpec{Active: &units}); err == nil {
		t.Error("unknown unit accepted")
	}
}

func TestEditRetargetsSession(t *testing.T) {
	v := newEnv(t)
	v.recurring(nil)
	s := "s2"
	got, err := v.e.Edit(context.Background(), "t1", EditSpec{Session: &s})
	if err != nil || got.Session != "s2" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestFireNowDeliversRegardlessOfSchedule(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.When = v.now.Add(time.Hour).Unix() })
	if err := v.e.FireNow(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if len(v.host.sent) != 1 {
		t.Fatalf("sent %v", v.host.sent)
	}
}

func TestPrechecksValidateWithoutPersisting(t *testing.T) {
	v := newEnv(t)
	future := v.now.Add(time.Hour)
	if err := v.e.PrecheckOnce(NewOnce{Session: "s1", Message: "m", At: future}); err != nil {
		t.Fatal(err)
	}
	if err := v.e.PrecheckOnce(NewOnce{Session: "s1", Message: "m", At: v.now.Add(-time.Hour)}); err == nil {
		t.Error("past accepted")
	}
	if err := v.e.PrecheckRecurring(NewRecurring{Session: "s1", Message: "m", Calendar: "nonsense"}); err == nil {
		t.Error("bad calendar accepted")
	}
	if err := v.e.PrecheckRecurring(NewRecurring{Session: "s1", Message: "m", Calendar: "daily", Active: []string{"nope.target"}}); err == nil {
		t.Error("unknown unit accepted")
	}
	bad := "nonsense"
	if err := v.e.PrecheckEdit(EditSpec{Calendar: &bad}); err == nil {
		t.Error("bad edit calendar accepted")
	}
	if err := v.e.PrecheckEdit(EditSpec{}); err != nil {
		t.Errorf("empty edit rejected: %v", err)
	}
	if all, _ := v.st.List(); len(all) != 0 {
		t.Fatalf("prechecks persisted %d records", len(all))
	}
}

func TestOnChangeFiresForEveryMutation(t *testing.T) {
	v := newEnv(t)
	changes := 0
	v.e.cfg.OnChange = func() { changes++ }
	ctx := context.Background()
	r, err := v.e.AddOnce(ctx, NewOnce{Session: "s1", Message: "m", At: v.now.Add(time.Hour)})
	if err != nil || changes != 1 {
		t.Fatalf("add: changes=%d err=%v", changes, err)
	}
	msg := "x"
	if _, err := v.e.Edit(ctx, r.ID, EditSpec{Message: &msg}); err != nil || changes != 2 {
		t.Fatalf("edit: changes=%d err=%v", changes, err)
	}
	if err := v.e.Cancel(ctx, r.ID); err != nil || changes != 3 {
		t.Fatalf("cancel: changes=%d err=%v", changes, err)
	}
	v.oneShot(nil)
	v.fire(false)
	if changes != 4 {
		t.Fatalf("fire: changes=%d", changes)
	}
}
