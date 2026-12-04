package approvals

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func paneRows(p map[string]any) []map[string]any {
	var rows []map[string]any
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["kind"] == "row" {
				rows = append(rows, x)
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	raw, _ := json.Marshal(p)
	var generic any
	_ = json.Unmarshal(raw, &generic)
	walk(generic)
	return rows
}

func rowFor(t *testing.T, p map[string]any, label string) map[string]any {
	t.Helper()
	for _, r := range paneRows(p) {
		if r["label"] == label {
			return r
		}
	}
	t.Fatalf("no row %q", label)
	return nil
}

func linkAll(string) bool { return true }

func TestPaneLinksRequesterAndTargetToTheirSessions(t *testing.T) {
	p := SessionPane([]Request{req("a1", "m")}, func(string) bool { return false }, t0, linkAll)
	for label, href := range map[string]string{"requested by": "/session/req", "target session": "/session/tgt"} {
		r := rowFor(t, p, label)
		if r["href"] != href {
			t.Errorf("%s href %v", label, r["href"])
		}
		if r["method"] != nil || r["params"] != nil {
			t.Errorf("%s link carries an action: %v", label, r)
		}
	}
	if rowFor(t, p, "action")["href"] != nil || rowFor(t, p, "schedule")["href"] != nil {
		t.Error("a non-session row is linked")
	}
}

func TestPaneLinkOnlyForValidLiveSessions(t *testing.T) {
	r := req("a1", "m")
	r.Requester = "../evil?x=1"
	r.Target = "gone"
	p := SessionPane([]Request{r}, func(string) bool { return false }, t0, func(id string) bool { return id != "gone" })
	for _, label := range []string{"requested by", "target session"} {
		if h := rowFor(t, p, label)["href"]; h != nil {
			t.Errorf("%s linked to %v", label, h)
		}
	}
	none := SessionPane([]Request{req("a1", "m")}, func(string) bool { return false }, t0, nil)
	if rowFor(t, none, "requested by")["href"] != nil {
		t.Error("linked without a liveness check")
	}
}

func TestTitlesAndMessagesNeverBecomeLinks(t *testing.T) {
	r := req("a1", "see /session/x and [click](/session/y)")
	r.Payload.NewSession = "tgt2"
	raw, _ := json.Marshal(SessionPane([]Request{r}, func(string) bool { return false }, t0, linkAll))
	if strings.Count(string(raw), `"href"`) != 3 {
		t.Fatalf("unexpected hrefs: %s", raw)
	}
	if !strings.Contains(string(raw), `"/session/tgt2"`) {
		t.Fatalf("new target not linked: %s", raw)
	}
}

func TestPageFactsMarkValidSessionIDsOnly(t *testing.T) {
	r := req("a1", "m")
	r.Target = "bad id"
	item := pageItem(r)
	got := map[string]string{}
	for _, f := range item.Facts {
		got[f.Key] = f.Session
	}
	if got["requested by"] != "req" || got["target session"] != "" || got["action"] != "" || got["schedule"] != "" {
		t.Fatalf("%v", got)
	}
}

func TestPageDecisionsCarryOnlyValidSessionIDs(t *testing.T) {
	st := PageState(nil, []Decision{{ID: "d1", Requester: "req", Target: "bad id", Summary: "s", Outcome: "approved"}}, t0, 1<<16)
	d := st.History[0]
	if d.RequesterSession != "req" || d.TargetSession != "" {
		t.Fatalf("%+v", d)
	}
}

func TestPublishedPaneLinksOnlySessionsThatAreListedAndNotTrashed(t *testing.T) {
	f := newFx(t)
	f.host.sessions = `{"sessions":[{"id":"req","title":"R"},{"id":"tgt","title":"T","trashed":true}]}`
	f.submit(t, "m")
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	for _, c := range f.host.calls {
		if c.Method == "ui.state.set" && c.Params["slot"] == "pane" {
			raw, _ := json.Marshal(c.Params["payload"])
			if !strings.Contains(string(raw), `"/session/req"`) || strings.Contains(string(raw), `"/session/tgt"`) {
				t.Fatalf("%s", raw)
			}
			return
		}
	}
	t.Fatal("no pane pushed")
}

var _ = context.Background

func TestSessionBadgeOpensThePageFilteredToItsSessionAndTheChipDoesNot(t *testing.T) {
	b := SessionBadge([]Request{req("a", "m")})
	if b["href"] != PagePath+"?link=session.req" {
		t.Fatalf("%v", b["href"])
	}
	bad := req("a", "m")
	bad.Requester = "x&y"
	if SessionBadge([]Request{bad})["href"] != PagePath {
		t.Fatal("unvalidated id in a badge link")
	}
	chip, _ := HeaderBadge(2)
	if chip["href"] != PagePath {
		t.Fatalf("%v", chip["href"])
	}
}
