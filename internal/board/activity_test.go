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

func TestActivityBadgeAndValues(t *testing.T) {
	a := SessionActivity{Total: 3, Deferred: 1, Recurring: 1, Once: 2}
	b := a.Badge("s1")
	if b["text"] != "3" || b["icon"] != "clock" || b["tone"] != "neutral" || b["href"] != PagePath+"?link=session.s1" || !strings.Contains(b["tooltip"].(string), "3 pending wakeups, 1 deferred") {
		t.Fatalf("%v", b)
	}
	one := SessionActivity{Total: 1, Once: 1}.Badge("s1")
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
	if len(callsWith(h, "ui.state.set", `"slot":"row-badge"`, `"id":"wakeups"`, `"session_id":"s1"`, `"text":"2"`)) != 1 {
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
	if len(sets) != 1 || !strings.Contains(sets[0], `"session_id":"s2"`) || !strings.Contains(sets[0], `"text":"2"`) {
		t.Fatalf("%v", sets)
	}
}

func TestActivityBadgeOpensTheFilteredPage(t *testing.T) {
	if h := (SessionActivity{Total: 1, Once: 1}).Badge("s1")["href"]; h != PagePath+"?link=session.s1" {
		t.Fatalf("%v", h)
	}
	if h := (SessionActivity{Total: 1, Once: 1}).Badge("bad id")["href"]; h != PagePath {
		t.Fatalf("%v", h)
	}
}
