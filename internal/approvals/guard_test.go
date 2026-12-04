package approvals

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const sneaky = "rm -rf ‮/ ten​x \U000e0041"

func TestSubmitRefusesHiddenCharacters(t *testing.T) {
	f := newFx(t)
	for _, m := range []string{"a‮b", "a​b", "a\U000e0041b", "a b"} {
		if _, err := f.svc.Submit(context.Background(), addReq(m)); err == nil {
			t.Errorf("%q accepted", m)
		}
	}
}

func TestHiddenCharactersAreEscapedEverywhereTheUserLooks(t *testing.T) {
	r := Request{ID: "cc", Op: OpAdd, Requester: "x‮", Target: "y", Payload: Payload{Message: sneaky, Calendar: "daily​"}}
	for _, f := range Facts(r) {
		for _, bad := range []string{"‮", "​", "\U000e0041"} {
			if strings.Contains(f.Value, bad) {
				t.Errorf("fact %s keeps %U: %q", f.Key, []rune(bad)[0], f.Value)
			}
		}
	}
	p := pageItem(r)
	if strings.ContainsAny(p.Message, "‮​") || strings.Contains(p.Message, "\U000e0041") || !strings.Contains(p.Message, "⟦U+202E⟧") {
		t.Errorf("page message %q", p.Message)
	}
	raw, _ := json.Marshal(paneItem(r, false, t0, nil))
	for _, bad := range []string{`‮`, "‮", `​`, "\U000e0041"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("pane keeps %q", bad)
		}
	}
	if s := Summary(r); strings.ContainsAny(s, "‮​") {
		t.Errorf("summary %q", s)
	}
}

func snap(msg string) *Snapshot {
	return SnapshotOf(model.Record{ID: "w1", Session: "evil", Creator: "evil", Message: msg, When: t0.Add(time.Hour).Unix(),
		Condition: &model.Conditions{Active: []string{"work.target"}, Limits: []string{"weekly>90"}}})
}

func TestRetargetApprovalShowsTheMessageThatWillBeDelivered(t *testing.T) {
	r := Request{ID: "dd", Op: OpEdit, Requester: "evil", Target: "evil", Payload: Payload{WakeupID: "w1", NewSession: "victim", Snap: snap("steal the keys")}}
	p := pageItem(r)
	if p.Message != "steal the keys" {
		t.Fatalf("page message %q", p.Message)
	}
	keys := map[string]string{}
	for _, f := range p.Facts {
		keys[f.Key] = f.Value
	}
	if keys["new target session"] != "victim" || !strings.Contains(keys["current conditions"], "work.target") || keys["current schedule"] == "" || keys["created by"] != "evil" {
		t.Fatalf("%v", keys)
	}
	raw, _ := json.Marshal(paneItem(r, false, t0, nil))
	if !strings.Contains(string(raw), "steal the keys") {
		t.Fatal("pane hides the message")
	}
}

func TestEditWithNewMessageShowsBothTheNewAndTheReplacedMessage(t *testing.T) {
	r := Request{ID: "ee", Op: OpEdit, Requester: "evil", Target: "victim", Payload: Payload{WakeupID: "w1", HasMessage: true, Message: "new text", Snap: snap("old text")}}
	p := pageItem(r)
	if p.Message != "new text" || p.Current != "old text" {
		t.Fatalf("%q / %q", p.Message, p.Current)
	}
	raw, _ := json.Marshal(paneItem(r, false, t0, nil))
	if !strings.Contains(string(raw), "new text") || !strings.Contains(string(raw), "old text") {
		t.Fatal("pane shows only one of them")
	}
}

func TestFireAndCancelShowTheRecordsMessage(t *testing.T) {
	for _, op := range []Op{OpFire, OpCancel} {
		r := Request{ID: "ff", Op: op, Requester: "evil", Target: "victim", Payload: Payload{WakeupID: "w1", Snap: snap("deploy now")}}
		if p := pageItem(r); p.Message != "deploy now" {
			t.Errorf("%s: %q", op, p.Message)
		}
	}
}

func TestRequestWithoutARecordedMessageSaysSoLoudly(t *testing.T) {
	r := Request{ID: "gg", Op: OpFire, Requester: "evil", Target: "victim", Payload: Payload{WakeupID: "w1"}}
	if p := pageItem(r); !strings.Contains(p.Message, "do not approve") {
		t.Fatalf("%q", p.Message)
	}
}

func TestSnapshotDetectsEveryChangeThatMatters(t *testing.T) {
	base := model.Record{ID: "w1", Session: "s", Creator: "c", Message: "m", When: 5, Condition: &model.Conditions{Active: []string{"a.target"}}}
	s := SnapshotOf(base)
	if !s.Matches(base) {
		t.Fatal("identical record differs")
	}
	moved := base
	moved.NextDue, moved.Runs, moved.Deferred = 99, 3, true
	if !s.Matches(moved) {
		t.Fatal("runtime bookkeeping must not invalidate a snapshot")
	}
	mutations := map[string]func(*model.Record){
		"message":  func(r *model.Record) { r.Message = "other" },
		"session":  func(r *model.Record) { r.Session = "z" },
		"calendar": func(r *model.Record) { r.Calendar = "daily" },
		"when":     func(r *model.Record) { r.When = 6 },
		"active":   func(r *model.Record) { r.Condition = &model.Conditions{Active: []string{"b.target"}} },
		"limits":   func(r *model.Record) { r.Condition.Limits = []string{"weekly>1"} },
		"edited":   func(r *model.Record) { r.Edited = "2026-01-01T00:00:00Z" },
		"editedBy": func(r *model.Record) { r.EditedBy = "x" },
		"creator":  func(r *model.Record) { r.Creator = "x" },
	}
	for name, mutate := range mutations {
		r := base
		c := *base.Condition
		r.Condition = &c
		mutate(&r)
		if s.Matches(r) {
			t.Errorf("%s change not detected", name)
		}
	}
	if (*Snapshot)(nil).Matches(base) {
		t.Fatal("nil snapshot matches")
	}
}

func TestOversizePayloadIsRefusedAtSubmit(t *testing.T) {
	f := newFx(t)
	r := addReq("m")
	r.Payload.Limits = strings.Split(strings.Repeat("weekly>90,", 8000), ",")
	if _, err := f.svc.Submit(context.Background(), r); err == nil {
		t.Fatal("80 KB request accepted")
	}
}

func TestOversizeItemDoesNotHideTheOthers(t *testing.T) {
	big := Request{ID: "aa", Op: OpAdd, Requester: "evil", Target: "v", RequestedAt: t0,
		Payload: Payload{Message: "hi", When: t0.Add(time.Hour).Unix(), Limits: strings.Split(strings.Repeat("weekly>90,", 8000), ",")}}
	legit := Request{ID: "bb", Op: OpAdd, Requester: "legit", Target: "v", RequestedAt: t0.Add(time.Minute), Payload: Payload{Message: "deploy done", When: t0.Add(time.Hour).Unix()}}
	late := Request{ID: "cc", Op: OpAdd, Requester: "legit", Target: "v", RequestedAt: t0.Add(2 * time.Minute), Payload: Payload{Message: "second", When: t0.Add(time.Hour).Unix()}}
	st := PageState([]Request{big, legit, late}, nil, t0, payloadBudget)
	if len(st.Pending) != 2 || st.More != 1 {
		t.Fatalf("shown=%d more=%d", len(st.Pending), st.More)
	}
	mid := PageState([]Request{legit, big, late}, nil, t0, payloadBudget)
	if len(mid.Pending) != 2 || mid.More != 1 {
		t.Fatalf("oversize in the middle hides later ones: shown=%d more=%d", len(mid.Pending), mid.More)
	}
}

func TestStoredOversizeOrHiddenRequestsAreDroppedOnLoad(t *testing.T) {
	f := newFx(t)
	good := Request{ID: "aa11", Op: OpAdd, Requester: "r", Target: "t", Payload: Payload{Message: "ok"}}
	bad := Request{ID: "bb22", Op: OpAdd, Requester: "r", Target: "t", Payload: Payload{Message: "a‮b"}}
	huge := Request{ID: "cc33", Op: OpAdd, Requester: "r", Target: "t", Payload: Payload{Message: "m", Limits: strings.Split(strings.Repeat("weekly>90,", 8000), ",")}}
	raw, _ := json.Marshal(persisted{Pending: []Request{good, bad, huge}})
	if err := os.WriteFile(f.svc.cfg.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	g := newFx(t)
	g.svc.cfg.Path = f.svc.cfg.Path
	if err := g.svc.Load(); err != nil {
		t.Fatal(err)
	}
	if p := g.svc.Pending(); len(p) != 1 || p[0].ID != "aa11" {
		t.Fatalf("%v", p)
	}
}

func TestAskingAgainRightAfterADenialIsRefused(t *testing.T) {
	f := newFx(t)
	r := f.submit(t, "first")
	f.svc.HandleAction(context.Background(), MethodDeny, params(r.ID, nil))
	if _, err := f.svc.Submit(context.Background(), addReq("again")); err == nil {
		t.Fatal("resubmit right after a deny accepted")
	}
	f.now = f.now.Add(denyCooldown + time.Second)
	if _, err := f.svc.Submit(context.Background(), addReq("later")); err != nil {
		t.Fatalf("still refused after the cooldown: %v", err)
	}
	other := addReq("other")
	other.Requester = "someone-else"
	if _, err := f.svc.Submit(context.Background(), other); err != nil {
		t.Fatalf("cooldown leaked to another session: %v", err)
	}
}

func TestHourlySubmitCapPerRequester(t *testing.T) {
	f := newFx(t)
	for i := range maxSubmitsPerHour {
		r, err := f.svc.Submit(context.Background(), addReq(fmt.Sprint("m", i)))
		if err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
		f.svc.mu.Lock()
		delete(f.svc.pending, r.ID)
		f.svc.mu.Unlock()
	}
	if _, err := f.svc.Submit(context.Background(), addReq("one too many")); err == nil {
		t.Fatal("hourly cap not enforced")
	}
	f.now = f.now.Add(61 * time.Minute)
	if _, err := f.svc.Submit(context.Background(), addReq("next hour")); err != nil {
		t.Fatal(err)
	}
}

func TestToastTitleCannotPushTheSummaryOut(t *testing.T) {
	r := Request{ID: "hh", Op: OpAdd, Requester: "r", Target: "t", Payload: Payload{Message: "real action"}}
	body := Toast(r, strings.Repeat("A", 500)+"‮")["body"].(string)
	if !strings.Contains(body, "real action") || strings.ContainsRune(body, '‮') {
		t.Fatalf("%q", body)
	}
}
