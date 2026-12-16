package board

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

func deferredRec(id, session string) model.Record {
	r := rec(id, session, now.Add(time.Hour), "m")
	r.Deferred, r.DeferredSince = true, "x"
	return r
}

func recurringRec(id, session string) model.Record {
	return model.Record{ID: id, Session: session, Message: "m", Created: "c", Calendar: "Mon 09:00", NextDue: now.Add(time.Hour).Unix()}
}

func callsWith(h *fakeHost, parts ...string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
nextCall:
	for _, c := range h.calls {
		for _, p := range parts {
			if !strings.Contains(c, p) {
				continue nextCall
			}
		}
		out = append(out, c)
	}
	return out
}

func TestActivityCountsPerSession(t *testing.T) {
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m"), deferredRec("b", "s1"), recurringRec("c", "s1"), rec("d", "s2", now.Add(time.Hour), "m")}
	got := Activity(recs)
	s1 := got["s1"]
	if s1.Total != 3 || s1.Deferred != 1 || s1.Recurring != 1 || s1.Once != 2 {
		t.Fatalf("%+v", s1)
	}
	if got["s2"].Total != 1 || len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestActivityTracksTheSoonestWakeupThatIsNotDeferred(t *testing.T) {
	recs := []model.Record{rec("a", "s1", now.Add(3*time.Hour), "m"), deferredRec("b", "s1"), recurringRec("c", "s1"), deferredRec("d", "s2")}
	recs[1].When = now.Add(-time.Hour).Unix()
	got := Activity(recs)
	if !got["s1"].Next.Equal(now.Add(time.Hour)) {
		t.Fatalf("s1 next %v", got["s1"].Next)
	}
	if !got["s2"].Next.IsZero() {
		t.Fatalf("s2 next %v", got["s2"].Next)
	}
}

func TestBadgeShowsTheNextTimeInTheWorkersZone(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	at := time.Date(2026, 10, 29, 12, 0, 0, 0, berlin)
	for _, c := range []struct {
		next time.Time
		want string
	}{
		{time.Date(2026, 10, 29, 14, 30, 0, 0, berlin), "14:30"},
		{time.Date(2026, 10, 29, 13, 30, 0, 0, time.UTC), "14:30"},
		{time.Date(2026, 10, 29, 9, 0, 0, 0, berlin), "09:00"},
		{time.Date(2026, 10, 30, 9, 0, 0, 0, berlin), "Fri 09:00"},
		{time.Date(2026, 11, 4, 23, 59, 0, 0, berlin), "Wed 23:59"},
		{time.Date(2026, 11, 5, 0, 0, 0, 0, berlin), "Nov 5"},
		{time.Date(2027, 1, 5, 9, 0, 0, 0, berlin), "2027-01-05"},
		{time.Date(2026, 10, 28, 9, 0, 0, 0, berlin), "Oct 28"},
	} {
		b := SessionActivity{Total: 1, Once: 1, Next: c.next}.Badge("s1", at)
		if b["text"] != c.want {
			t.Errorf("%v: text %v, want %s", c.next, b["text"], c.want)
		}
	}
}

func TestBadgeTooltipNamesTheFullNextTimeAndTheCounts(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	at := time.Date(2026, 10, 29, 12, 0, 0, 0, berlin)
	b := SessionActivity{Total: 3, Deferred: 1, Recurring: 1, Once: 2, Next: time.Date(2026, 10, 30, 9, 0, 0, 0, berlin)}.Badge("s1", at)
	if b["tooltip"] != "Next wakeup Fri 2026-10-30 09:00 CET; 3 pending wakeups, 1 deferred (waiting on conditions)" {
		t.Fatalf("%v", b["tooltip"])
	}
}

func TestBadgeSaysDeferredWhenEveryWakeupWaitsOnConditions(t *testing.T) {
	b := SessionActivity{Total: 2, Deferred: 2, Once: 2}.Badge("s1", now)
	if b["text"] != "deferred" || b["tooltip"] != "2 pending wakeups, 2 deferred (waiting on conditions)" {
		t.Fatalf("%v", b)
	}
}

func TestUntilMidnightReachesTheNextLocalDay(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if d := untilMidnight(time.Date(2026, 10, 29, 23, 30, 0, 0, berlin)); d != 30*time.Minute {
		t.Fatalf("%v", d)
	}
	if d := untilMidnight(time.Date(2026, 10, 25, 0, 30, 0, 0, berlin)); d != 24*time.Hour+30*time.Minute {
		t.Fatalf("dst day %v", d)
	}
}

func TestActivityBadgeAndValues(t *testing.T) {
	a := SessionActivity{Total: 3, Deferred: 1, Recurring: 1, Once: 2, Next: now.Add(time.Hour)}
	b := a.Badge("s1", now)
	if b["text"] != "13:00" || b["icon"] != "clock" || b["tone"] != "neutral" || b["href"] != PagePath+"?link=session.s1" || !strings.Contains(b["tooltip"].(string), "3 pending wakeups, 1 deferred") {
		t.Fatalf("%v", b)
	}
	one := SessionActivity{Total: 1, Once: 1, Next: now.Add(time.Hour)}.Badge("s1", now)
	if !strings.Contains(one["tooltip"].(string), "1 pending wakeup") || strings.Contains(one["tooltip"].(string), "deferred") {
		t.Fatalf("%v", one)
	}
	if strings.Join(a.Values(), ",") != "wakeups:any,wakeups:deferred,wakeups:recurring,wakeups:once" {
		t.Fatalf("%v", a.Values())
	}
	if strings.Join(SessionActivity{Total: 1, Once: 1}.Values(), ",") != "wakeups:any,wakeups:once" {
		t.Fatal("once only")
	}
}

func TestPublishPushesBadgeColumnAndFacet(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m"), deferredRec("b", "s1")}
	s := newSvc(h, c, &recs)
	s.Publish(context.Background())
	if len(callsWith(h, "ui.state.set", `"slot":"row-badge"`, `"id":"wakeups"`, `"session_id":"s1"`, `"text":"13:00"`, `2 pending wakeups`)) != 1 {
		t.Fatalf("badge: %v", h.calls)
	}
	if len(callsWith(h, "ui.state.set", `"slot":"row-column"`, `"id":"wakeups"`, `"session_id":"s1"`, `wakeups:any`, `wakeups:deferred`)) != 1 {
		t.Fatalf("column: %v", h.calls)
	}
	if len(callsWith(h, "ui.state.set", `"slot":"filter-facet"`, `"id":"wakeups"`, `"label":"Wakeups"`, `"column":"wakeups"`, `"label":"has wakeups"`, `"label":"deferred"`, `"label":"recurring"`, `"label":"one-shot"`)) != 1 {
		t.Fatalf("facet: %v", h.calls)
	}
	before := len(h.calls)
	s.Publish(context.Background())
	for _, c := range h.calls[before:] {
		if strings.HasPrefix(c, "ui.state.") {
			t.Fatalf("redundant push %s", c)
		}
	}
}

func TestPublishRemovesBadgeWhenCountDropsToZero(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m")}
	s := newSvc(h, c, &recs)
	s.Publish(context.Background())
	recs = nil
	s.Publish(context.Background())
	if len(callsWith(h, "ui.state.remove", `"slot":"row-badge"`, `"id":"wakeups"`, `"session_id":"s1"`)) < 1 || len(callsWith(h, "ui.state.remove", `"slot":"row-column"`, `"id":"wakeups"`, `"session_id":"s1"`)) < 1 {
		t.Fatalf("not removed: %v", h.calls)
	}
}

func TestFirstPublishClearsStaleChipsOfListedSessionsWithNothingPending(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{}
	s := newSvc(h, c, &recs)
	s.Publish(context.Background())
	if len(callsWith(h, "ui.state.remove", `"slot":"row-badge"`, `"session_id":"s1"`)) != 1 {
		t.Fatalf("stale chip kept: %v", h.calls)
	}
}

func TestChangeRepushesOnlyChangedSession(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m"), rec("b", "s2", now.Add(time.Hour), "m")}
	s := newSvc(h, c, &recs)
	s.Publish(context.Background())
	before := len(h.calls)
	recs = append(recs, rec("c", "s2", now.Add(2*time.Hour), "m"))
	s.Publish(context.Background())
	var sets []string
	for _, c := range h.calls[before:] {
		if strings.HasPrefix(c, "ui.state.set") && strings.Contains(c, `"row-badge"`) {
			sets = append(sets, c)
		}
	}
	if len(sets) != 1 || !strings.Contains(sets[0], `"session_id":"s2"`) || !strings.Contains(sets[0], `"text":"13:00"`) || !strings.Contains(sets[0], `2 pending wakeups`) {
		t.Fatalf("%v", sets)
	}
}

func TestActivityBadgeOpensTheFilteredPage(t *testing.T) {
	if h := (SessionActivity{Total: 1, Once: 1}).Badge("s1", now)["href"]; h != PagePath+"?link=session.s1" {
		t.Fatalf("%v", h)
	}
	if h := (SessionActivity{Total: 1, Once: 1}).Badge("bad id", now)["href"]; h != PagePath {
		t.Fatalf("%v", h)
	}
}
