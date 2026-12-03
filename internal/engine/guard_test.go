package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

func (v *env) once(extra func(*NewOnce)) NewOnce {
	n := NewOnce{Session: "s1", Message: "hi", At: v.now.Add(time.Hour), Creator: "s1"}
	if extra != nil {
		extra(&n)
	}
	return n
}

func TestMessageWithHiddenCharactersIsRefused(t *testing.T) {
	v := newEnv(t)
	for _, m := range []string{"rm -rf ‮/", "a​b", "a\U000e0041b"} {
		if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Message = m })); err == nil {
			t.Errorf("%q accepted", m)
		}
		edit := m
		if _, err := v.e.Edit(context.Background(), "t1", EditSpec{Message: &edit}); err == nil {
			t.Errorf("edit to %q accepted", m)
		}
	}
}

func TestRecurringFasterThanTheMinimumIsRefused(t *testing.T) {
	v := newEnv(t)
	for _, spec := range []string{"every-second", "every-4-min"} {
		_, err := v.e.AddRecurring(context.Background(), NewRecurring{Session: "s1", Message: "m", Calendar: spec, Creator: "s1"})
		if err == nil || !strings.Contains(err.Error(), "shortest allowed interval") {
			t.Errorf("%s: %v", spec, err)
		}
	}
	if _, err := v.e.AddRecurring(context.Background(), NewRecurring{Session: "s1", Message: "m", Calendar: "every-5-min", Creator: "s1"}); err != nil {
		t.Fatal(err)
	}
	v.oneShot(nil)
	spec := "every-second"
	if _, err := v.e.Edit(context.Background(), "t1", EditSpec{Calendar: &spec}); err == nil {
		t.Fatal("edit to every second accepted")
	}
	if err := v.e.PrecheckEdit(EditSpec{Calendar: &spec}); err == nil {
		t.Fatal("edit precheck accepted every second")
	}
}

func TestCalendarMustBeOneVisibleLineOfBoundedSize(t *testing.T) {
	v := newEnv(t)
	for _, spec := range []string{"daily\nevil", "daily‮", strings.Repeat("d", 200)} {
		if err := v.e.PrecheckRecurring(NewRecurring{Session: "s1", Message: "m", Calendar: spec}); err == nil {
			t.Errorf("%q accepted", spec)
		}
	}
}

func TestConditionAndLimitListsAreBoundedAndDeduplicated(t *testing.T) {
	v := newEnv(t)
	many := func(n int, f func(int) string) []string {
		var out []string
		for i := range n {
			out = append(out, f(i))
		}
		return out
	}
	units := many(MaxConditions+1, func(i int) string { return fmt.Sprintf("u%d.target", i) })
	if err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Active, n.SyntaxOnly = units, true })); err == nil {
		t.Fatal("too many units accepted")
	}
	lims := many(MaxLimits+1, func(i int) string { return fmt.Sprintf("weekly>%d", 10+i) })
	if err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Limits = lims })); err == nil {
		t.Fatal("too many limits accepted")
	}
	long := strings.Repeat("x", MaxEntryBytes) + ".target"
	if err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Active, n.SyntaxOnly = []string{long}, true })); err == nil {
		t.Fatal("long unit accepted")
	}
	same := many(100, func(int) string { return "weekly>90" })
	r, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Limits = same }))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Limits()) != 1 {
		t.Fatalf("duplicates kept: %v", r.Limits())
	}
}

func TestSyntaxOnlyDoesNotTouchUnits(t *testing.T) {
	v := newEnv(t)
	calls := &countingUnits{fakeUnits: v.units}
	v.e.cfg.Units = calls
	err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Active, n.SyntaxOnly = []string{"nowhere.target"}, true }))
	if err != nil || calls.loaded != 0 {
		t.Fatalf("err=%v loaded=%d", err, calls.loaded)
	}
	if err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Active = []string{"nowhere.target"} })); err == nil || calls.loaded != 1 {
		t.Fatalf("full check skipped: err=%v loaded=%d", err, calls.loaded)
	}
	if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Active, n.SyntaxOnly = []string{"nowhere.target"}, true })); err == nil {
		t.Fatal("AddOnce honoured SyntaxOnly")
	}
	for _, bad := range []string{"-x.service", "--now", "work"} {
		if err := v.e.PrecheckOnce(v.once(func(n *NewOnce) { n.Active, n.SyntaxOnly = []string{bad}, true })); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

type countingUnits struct {
	*fakeUnits
	loaded int
}

func (c *countingUnits) Loaded(n string) bool { c.loaded++; return c.fakeUnits.Loaded(n) }

func TestPerCreatorCapCountsWhatASessionCreatedNotWhatItReceived(t *testing.T) {
	v := newEnv(t)
	for i := range MaxPerCreator {
		if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Session = "victim"; n.Creator = "evil"; n.Message = fmt.Sprint("m", i) })); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Session = "victim"; n.Creator = "evil" })); err == nil {
		t.Fatal("cap not enforced for the creator")
	}
	if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Session = "victim"; n.Creator = "victim" })); err != nil {
		t.Fatalf("victim's own quota eaten by wakeups it received: %v", err)
	}
}

func TestConcurrentAddsCannotExceedTheCap(t *testing.T) {
	v := newEnv(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount := 0
	for i := range MaxPerCreator * 3 {
		wg.Go(func() {
			if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Message = fmt.Sprint("m", i) })); err == nil {
				mu.Lock()
				okCount++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	all, _ := v.st.List()
	if okCount != MaxPerCreator || len(all) != MaxPerCreator {
		t.Fatalf("ok=%d stored=%d", okCount, len(all))
	}
}

func TestGlobalCap(t *testing.T) {
	v := newEnv(t)
	for i := range MaxTotal {
		if err := v.st.Put(model.Record{ID: fmt.Sprintf("g%d", i), Session: "s", Message: "m", When: v.now.Add(time.Hour).Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.e.AddOnce(context.Background(), v.once(func(n *NewOnce) { n.Creator = "" })); err == nil {
		t.Fatal("global cap not enforced")
	}
}

func TestIDsCarryAtLeast64BitsOfRandomness(t *testing.T) {
	v := newEnv(t)
	r, err := v.e.AddOnce(context.Background(), v.once(nil))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(r.ID, "-")
	if len(parts) != 3 || len(parts[2]) < 16 {
		t.Fatalf("id %q", r.ID)
	}
}

func TestPrefixSaysWhoRequestedAndWhoChangedTheMessage(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.Creator = "evil"; r.EditedBy = "other" })
	v.e.Fire(context.Background(), "t1", false)
	got := strings.Join(v.host.sent, "\n")
	for _, want := range []string{"requested by session evil and approved by the user in the aoe UI", "message changed by session other and approved by the user in the aoe UI"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}

func TestPrefixStaysPlainForOwnWakeups(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.Creator = "s1"; r.EditedBy = "s1" })
	v.e.Fire(context.Background(), "t1", false)
	if strings.Contains(strings.Join(v.host.sent, ""), "requested by") || strings.Contains(strings.Join(v.host.sent, ""), "changed by") {
		t.Fatalf("%v", v.host.sent)
	}
}

func TestEditRecordsWhoChangedTheMessageAndKeepsCreatorOnRetarget(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.Creator = "evil"; r.Session = "evil"; r.When = v.now.Add(time.Hour).Unix() })
	msg, to := "new text", "victim"
	r, err := v.e.Edit(context.Background(), "t1", EditSpec{Message: &msg, Session: &to, By: "evil"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Creator != "evil" || r.Session != "victim" || r.EditedBy != "evil" {
		t.Fatalf("%+v", r)
	}
	again := "owner text"
	r, err = v.e.Edit(context.Background(), "t1", EditSpec{Message: &again, By: "victim"})
	if err != nil || r.EditedBy != "victim" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSendRateLimitPerSessionDefersInsteadOfDropping(t *testing.T) {
	v := newEnv(t)
	for i := range maxSendsPerHour {
		v.st.Put(model.Record{ID: fmt.Sprintf("r%d", i), Session: "s1", Message: "m", When: v.now.Add(-time.Minute).Unix()})
		v.e.Fire(context.Background(), fmt.Sprintf("r%d", i), false)
	}
	if len(v.host.sent) != maxSendsPerHour {
		t.Fatalf("sent %d", len(v.host.sent))
	}
	v.st.Put(model.Record{ID: "over", Session: "s1", Message: "m", When: v.now.Add(-time.Minute).Unix()})
	v.e.Fire(context.Background(), "over", false)
	if len(v.host.sent) != maxSendsPerHour {
		t.Fatal("sent over the rate limit")
	}
	r, ok, _ := v.st.Get("over")
	if !ok || !r.Deferred || !v.timers.has("retry-over") {
		t.Fatalf("not deferred for retry: ok=%v %+v", ok, r)
	}
	v.now = v.now.Add(61 * time.Minute)
	v.e.Fire(context.Background(), "over", true)
	if len(v.host.sent) != maxSendsPerHour+1 {
		t.Fatal("not delivered after the window passed")
	}
	v.st.Put(model.Record{ID: "other", Session: "s2", Message: "m", When: v.now.Add(-time.Minute).Unix()})
	v.e.Fire(context.Background(), "other", false)
	if len(v.host.sent) != maxSendsPerHour+2 {
		t.Fatal("limit leaked to another session")
	}
}

func TestFailedCheckLeavesTheRecordUntouched(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.When = v.now.Add(time.Hour).Unix() })
	refuse := func(model.Record) error { return fmt.Errorf("changed") }
	msg := "new"
	if _, err := v.e.Edit(context.Background(), "t1", EditSpec{Message: &msg, Check: refuse}); err == nil {
		t.Fatal("edit ignored the check")
	}
	if err := v.e.CancelIf(context.Background(), "t1", refuse); err == nil {
		t.Fatal("cancel ignored the check")
	}
	if err := v.e.FireNowIf(context.Background(), "t1", refuse); err == nil || len(v.host.sent) != 0 {
		t.Fatalf("fire ignored the check: %v %v", err, v.host.sent)
	}
	if r := v.rec(t); r.Message != "hi" || r.Edited != "" {
		t.Fatalf("%+v", r)
	}
}

func TestCheckRunsUnderTheRecordLockSoTheOwnerCannotSlipAnEditInBetween(t *testing.T) {
	v := newEnv(t)
	v.oneShot(func(r *model.Record) { r.When = v.now.Add(time.Hour).Unix() })
	entered, release := make(chan struct{}), make(chan struct{})
	cancelled := make(chan error, 1)
	go func() {
		cancelled <- v.e.CancelIf(context.Background(), "t1", func(model.Record) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	edited := make(chan struct{})
	go func() {
		msg := "owner edit"
		v.e.Edit(context.Background(), "t1", EditSpec{Message: &msg})
		close(edited)
	}()
	select {
	case <-edited:
		t.Fatal("an edit got in while the check held the record")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	<-edited
}

func TestPassingCheckLetsCancelAndFireThrough(t *testing.T) {
	v := newEnv(t)
	v.oneShot(nil)
	ok := func(model.Record) error { return nil }
	if err := v.e.FireNowIf(context.Background(), "t1", ok); err != nil || len(v.host.sent) != 1 {
		t.Fatalf("%v %v", err, v.host.sent)
	}
	v.oneShot(func(r *model.Record) { r.When = v.now.Add(time.Hour).Unix() })
	if err := v.e.CancelIf(context.Background(), "t1", ok); err != nil {
		t.Fatal(err)
	}
}
