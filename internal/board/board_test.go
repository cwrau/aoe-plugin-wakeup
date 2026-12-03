package board

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

var now = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func rec(id, session string, due time.Time, msg string) model.Record {
	return model.Record{ID: id, Session: session, Message: msg, Created: "c", When: due.Unix()}
}

func TestBuildSortsBySoonestAndResolvesTitles(t *testing.T) {
	recs := []model.Record{
		rec("late", "s1", now.Add(5*time.Hour), "later"),
		rec("soon", "s2", now.Add(time.Hour), "soon"),
		{ID: "rec", Session: "s1", Message: "weekly", Created: "c", Calendar: "Mon 09:00", NextDue: now.Add(2 * time.Hour).Unix(), Runs: 3,
			Condition: &model.Conditions{Active: []string{"work.target"}, Limits: []string{"weekly>90"}}, Deferred: true, DeferredSince: "x"},
	}
	st := Build(recs, map[string]string{"s1": "Alpha"}, now, 60<<10)
	ids := []string{}
	for _, it := range st.Items {
		ids = append(ids, it.ID)
	}
	if strings.Join(ids, ",") != "soon,rec,late" {
		t.Fatalf("order %v", ids)
	}
	var recurring Item
	for _, it := range st.Items {
		if it.ID == "rec" {
			recurring = it
		}
	}
	if recurring.Title != "Alpha" || recurring.Kind != "recurring" || recurring.Spec != "Mon 09:00" || recurring.Runs != 3 ||
		recurring.Conditions[0] != "work.target" || recurring.Limits[0] != "weekly>90" || recurring.DeferredSince != "x" {
		t.Fatalf("%+v", recurring)
	}
}

func TestBuildClipsLongMessagesAndFlagsThem(t *testing.T) {
	st := Build([]model.Record{rec("a", "s", now.Add(time.Hour), strings.Repeat("x", 2000))}, nil, now, 60<<10)
	it := st.Items[0]
	if len([]rune(it.Message)) > MessageRunes || !it.Cut || !strings.HasSuffix(it.Message, "…") {
		t.Fatalf("cut=%v len=%d", it.Cut, len([]rune(it.Message)))
	}
}

func TestBuildCountsWhatDoesNotFit(t *testing.T) {
	var recs []model.Record
	for i := range 50 {
		recs = append(recs, rec(string(rune('a'+i%26))+string(rune('a'+i/26)), "s", now.Add(time.Duration(i+1)*time.Minute), strings.Repeat("y", 400)))
	}
	st := Build(recs, nil, now, 6000)
	raw, _ := json.Marshal(st)
	if len(raw) > 6000 || st.More == 0 || len(st.Items)+st.More != 50 {
		t.Fatalf("size=%d items=%d more=%d", len(raw), len(st.Items), st.More)
	}
}

type fakeHost struct {
	mu    sync.Mutex
	calls []string
}

func (h *fakeHost) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := json.Marshal(params)
	h.calls = append(h.calls, method+" "+string(raw))
	if method == "sessions.list" {
		return json.RawMessage(`{"sessions":[{"id":"s1","title":"Alpha"}]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *fakeHost) count(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type fakeCanceller struct {
	mu        sync.Mutex
	cancelled []string
	err       error
}

func (c *fakeCanceller) Cancel(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.cancelled = append(c.cancelled, id)
	return nil
}

func newSvc(h *fakeHost, c *fakeCanceller, recs *[]model.Record) *Service {
	return NewService(Config{
		Host: h, Canceller: c, Now: func() time.Time { return now },
		Records: func() ([]model.Record, error) { return *recs, nil },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func TestPublishPushesPageAndSkipsIdenticalState(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m")}
	s := newSvc(h, c, &recs)
	s.Publish(context.Background())
	s.Publish(context.Background())
	if h.pageSets() != 1 {
		t.Fatalf("pushed %d times", h.pageSets())
	}
	if all := strings.Join(h.calls, "\n"); !strings.Contains(all, `"slot":"page"`) || !strings.Contains(all, `"id":"wakeups"`) || !strings.Contains(all, "Alpha") {
		t.Fatalf("%v", h.calls)
	}
	recs = append(recs, rec("b", "s1", now.Add(2*time.Hour), "m2"))
	s.Publish(context.Background())
	if h.pageSets() != 2 {
		t.Fatal("change not pushed")
	}
}

func TestCancelActionNeedsDashboardOrigin(t *testing.T) {
	for _, origin := range []string{"socket", "token", "", "Dashboard"} {
		h, c := &fakeHost{}, &fakeCanceller{}
		recs := []model.Record{}
		s := newSvc(h, c, &recs)
		raw, _ := json.Marshal(map[string]any{"id": "a", "origin": origin})
		s.HandleAction(context.Background(), MethodCancel, raw)
		if len(c.cancelled) != 0 {
			t.Errorf("origin %q cancelled", origin)
		}
	}
}

func TestCancelActionFromDashboardCancelsAndValidatesID(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{}
	s := newSvc(h, c, &recs)
	for _, id := range []string{"../x", "", "a b", strings.Repeat("a", 100)} {
		raw, _ := json.Marshal(map[string]any{"id": id, "origin": "dashboard"})
		s.HandleAction(context.Background(), MethodCancel, raw)
	}
	if len(c.cancelled) != 0 {
		t.Fatalf("bad ids cancelled %v", c.cancelled)
	}
	raw, _ := json.Marshal(map[string]any{"id": "20261029-100000-abcd", "origin": "dashboard"})
	s.HandleAction(context.Background(), MethodCancel, raw)
	if len(c.cancelled) != 1 || c.cancelled[0] != "20261029-100000-abcd" {
		t.Fatalf("%v", c.cancelled)
	}
}

func TestCancelFailureToastsDanger(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{err: errors.New("no pending wakeup")}
	recs := []model.Record{}
	s := newSvc(h, c, &recs)
	raw, _ := json.Marshal(map[string]any{"id": "a", "origin": "dashboard"})
	s.HandleAction(context.Background(), MethodCancel, raw)
	if h.count("ui.notify") != 1 {
		t.Fatalf("calls %v", h.calls)
	}
}

func TestPokeIsCoalesced(t *testing.T) {
	h, c := &fakeHost{}, &fakeCanceller{}
	recs := []model.Record{rec("a", "s1", now.Add(time.Hour), "m")}
	s := newSvc(h, c, &recs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for range 100 {
		s.Poke()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && h.pageSets() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if h.pageSets() != 1 {
		t.Fatalf("pushed %d", h.pageSets())
	}
	cancel()
	<-done
}

func (h *fakeHost) pageSets() int { return len(callsWith(h, "ui.state.set", `"slot":"page"`)) }
