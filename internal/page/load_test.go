package page_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/approvals"
	"github.com/cwrau/aoe-plugin-wakeup/internal/board"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
)

func TestFullDecisionLogAndAHugeWakeupListStayUnderTheCap(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	var hist []approvals.Decision
	for i := range 50 {
		hist = append(hist, approvals.Decision{ID: fmt.Sprintf("a%d", i), Op: approvals.OpAdd, Requester: "req", Target: "tgt", Summary: strings.Repeat("é", 240), Outcome: "approved", At: now})
	}
	var recs []model.Record
	for i := range 500 {
		recs = append(recs, model.Record{ID: fmt.Sprintf("w%03d", i), Session: "s", Message: strings.Repeat("x", 600), Created: "c", When: now.Add(time.Duration(i+1) * time.Hour).Unix()})
	}
	dv := approvals.PageState(hist, now, page.DecisionsBudget)
	wv := board.Build(recs, map[string]string{}, now, page.WakeupsBudget)
	if len(dv.History) < 20 {
		t.Fatalf("only %d decisions fit", len(dv.History))
	}
	if wv.More == 0 || len(wv.Items) < 30 {
		t.Fatalf("wakeups shown %d, more %d", len(wv.Items), wv.More)
	}
	h := &captured{}
	hub := page.New(h, nil)
	hub.Set(context.Background(), page.SectionDecisions, dv, "")
	hub.Set(context.Background(), page.SectionWakeups, wv, "")
	if h.size == 0 || h.size > 64<<10 {
		t.Fatalf("page %d bytes", h.size)
	}
	if strings.Contains(h.body, `"truncated"`) {
		t.Fatal("wakeups were truncated at the designed maximum")
	}
}
