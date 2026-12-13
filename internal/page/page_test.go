package page

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type rec struct{ payloads []json.RawMessage }

func (r *rec) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	p := params.(map[string]any)
	if method != "ui.state.set" || p["slot"] != "page" || p["id"] != ID {
		panic("unexpected call")
	}
	r.payloads = append(r.payloads, p["payload"].(json.RawMessage))
	return nil, nil
}

func TestSectionsAreMergedIntoOnePayload(t *testing.T) {
	r := &rec{}
	h := New(r, nil)
	h.Set(context.Background(), SectionDecisions, map[string]any{"history": []int{1}}, "")
	h.Set(context.Background(), SectionWakeups, map[string]any{"items": []int{2}}, "")
	var got map[string]json.RawMessage
	if err := json.Unmarshal(r.payloads[len(r.payloads)-1], &got); err != nil {
		t.Fatal(err)
	}
	if string(got["decisions"]) != `{"history":[1]}` || string(got["wakeups"]) != `{"items":[2]}` || string(got["version"]) != "3" {
		t.Fatalf("%s", r.payloads[len(r.payloads)-1])
	}
	if _, old := got["approvals"]; old {
		t.Fatal("the old approvals section is still sent")
	}
}

func TestUnchangedSectionIsNotPushedAgain(t *testing.T) {
	r := &rec{}
	h := New(r, nil)
	h.Set(context.Background(), SectionDecisions, map[string]any{"now": "1", "n": 1}, "n1")
	h.Set(context.Background(), SectionDecisions, map[string]any{"now": "2", "n": 1}, "n1")
	if len(r.payloads) != 1 {
		t.Fatalf("pushed %d times", len(r.payloads))
	}
}

func TestOversizeWakeupsAreDroppedWithANotice(t *testing.T) {
	r := &rec{}
	h := New(r, nil)
	h.Set(context.Background(), SectionDecisions, map[string]any{"history": "decision-marker"}, "")
	h.Set(context.Background(), SectionWakeups, map[string]any{"items": strings.Repeat("x", Cap)}, "")
	last := string(r.payloads[len(r.payloads)-1])
	if len(last) > Cap || !strings.Contains(last, "decision-marker") || strings.Contains(last, "xxxx") || !strings.Contains(last, `"truncated":"wakeups"`) {
		t.Fatalf("%d bytes: %.200s", len(last), last)
	}
}

func TestBudgetsLeaveRoomForTheEnvelope(t *testing.T) {
	if DecisionsBudget+WakeupsBudget+1024 > Cap {
		t.Fatal("budgets exceed the cap")
	}
}

func TestSessionLinkFiltersToAValidSessionOnly(t *testing.T) {
	good := map[string]string{"abc": Path + "?link=session.abc", "a.b-c_1": Path + "?link=session.a.b-c_1"}
	for id, want := range good {
		if got := SessionLink(id); got != want {
			t.Errorf("%q -> %q", id, got)
		}
	}
	for _, id := range []string{"", "a b", "../x", "a?b=1", "a&link=x", "a#x", "é", "-a", strings.Repeat("a", 121)} {
		if got := SessionLink(id); got != Path {
			t.Errorf("%q -> %q", id, got)
		}
	}
	if n := len(SessionLink(strings.Repeat("a", 120))) - len(Path) - len("?link="); n > 128 {
		t.Errorf("link value %d chars", n)
	}
}
