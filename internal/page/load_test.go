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

func TestMaximumApprovalsAndAHugeWakeupListStayUnderTheCapWithApprovalsWhole(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	var reqs []approvals.Request
	for i := range approvals.MaxPending {
		reqs = append(reqs, approvals.Request{
			ID: fmt.Sprintf("a%d", i), Op: approvals.OpAdd, Requester: "req", Target: "tgt", RequestedAt: now, ExpiresAt: now.Add(time.Hour),
			Payload: approvals.Payload{Message: strings.Repeat("é", approvals.MaxMessageBytes/2), Calendar: "Mon 09:00"},
		})
	}
	var recs []model.Record
	for i := range 500 {
		recs = append(recs, model.Record{ID: fmt.Sprintf("w%03d", i), Session: "s", Message: strings.Repeat("x", 600), Created: "c", When: now.Add(time.Duration(i+1) * time.Hour).Unix()})
	}
	av := approvals.PageState(reqs, nil, now, page.ApprovalsBudget)
	wv := board.Build(recs, map[string]string{}, now, page.WakeupsBudget)
	if len(av.Pending)+av.More != approvals.MaxPending || len(av.Pending) < 10 {
		t.Fatalf("approvals shown %d, more %d", len(av.Pending), av.More)
	}
	if wv.More == 0 || len(wv.Items) == 0 {
		t.Fatalf("wakeups shown %d, more %d", len(wv.Items), wv.More)
	}
	h := &captured{}
	hub := page.New(h, nil)
	hub.Set(context.Background(), page.SectionApproval, av, "")
	hub.Set(context.Background(), page.SectionWakeups, wv, "")
	if h.size == 0 || h.size > 64<<10 {
		t.Fatalf("page %d bytes", h.size)
	}
	if strings.Contains(h.body, `"truncated"`) {
		t.Fatal("wakeups were truncated at the designed maximum")
	}
}
