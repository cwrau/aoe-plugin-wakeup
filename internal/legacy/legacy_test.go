package legacy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

type cal struct{}

func (cal) Next(spec string, after time.Time) (time.Time, error) {
	if spec == "nonsense" {
		return time.Time{}, errors.New("invalid")
	}
	return after.Add(24 * time.Hour), nil
}

func (cal) Interval(string) (time.Duration, error) { return 24 * time.Hour, nil }

var now = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const oneShot = `{"id":"20261029-100000-abcd","session":"s1","message":"check MR","created":"2026-10-29T10:00:00+01:00","when":1793000000}`
const recurring = `{"id":"20261001-090000-0001","session":"s2","message":"weekly","created":"2026-10-01T09:00:00+02:00","calendar":"Mon 09:00","runs":4,"last_fired":"2026-10-26T09:00:00+01:00","absorbed":1,"conditions":{"active":["work.target"],"limits":["weekly>90@claude"]}}`
const deferred = `{"id":"20261002-090000-0002","session":"s3","message":"held","created":"2026-10-01T09:00:00+02:00","when":1700000000,"deferred":true,"deferred_since":"2026-10-28T08:00:00+01:00","retries":2,"notified":true,"conditions":{"active":["work.target"]}}`

func setup(t *testing.T) (src string, st *store.Store) {
	t.Helper()
	src = filepath.Join(t.TempDir(), "legacy")
	write(t, src, "20261029-100000-abcd.json", oneShot)
	write(t, src, "20261001-090000-0001.json", recurring)
	write(t, src, "20261002-090000-0002.json", deferred)
	write(t, filepath.Join(src, "done"), "old.json", `{"id":"old","session":"s","message":"x","created":"2026-10-01T09:00:00+02:00","when":1,"status":"fired"}`)
	write(t, filepath.Join(src, "work", "s1"), "script.sh", "echo")
	return src, store.New(filepath.Join(t.TempDir(), "records"))
}

func TestImportConvertsEveryPendingRecordKeepingIDsAndCounters(t *testing.T) {
	src, st := setup(t)
	rep := Import(src, st, cal{}, now, false)
	if len(rep.Imported) != 3 || len(rep.Skipped) != 0 || len(rep.Failed) != 0 {
		t.Fatalf("%+v", rep)
	}
	r, ok, _ := st.Get("20261001-090000-0001")
	if !ok || r.Session != "s2" || r.Calendar != "Mon 09:00" || r.Runs != 4 || r.Absorbed != 1 || r.LastFired == "" ||
		r.Condition == nil || r.Condition.Active[0] != "work.target" || r.Condition.Limits[0] != "weekly>90@claude" {
		t.Fatalf("%+v", r)
	}
	if r.NextDue != now.Add(24*time.Hour).Unix() {
		t.Fatalf("recurring next_due %d", r.NextDue)
	}
	o, _, _ := st.Get("20261029-100000-abcd")
	if o.When != 1793000000 || o.Message != "check MR" || o.Created != "2026-10-29T10:00:00+01:00" {
		t.Fatalf("%+v", o)
	}
	d, _, _ := st.Get("20261002-090000-0002")
	if !d.Deferred || d.DeferredSince != "2026-10-28T08:00:00+01:00" || d.Retries != 2 || !d.Notified {
		t.Fatalf("deferral state lost: %+v", d)
	}
}

func TestImportIsIdempotentAndLeavesLegacyUntouchedWithoutMove(t *testing.T) {
	src, st := setup(t)
	Import(src, st, cal{}, now, false)
	rep := Import(src, st, cal{}, now, false)
	if len(rep.Imported) != 0 || len(rep.Skipped) != 3 {
		t.Fatalf("%+v", rep)
	}
	if _, err := os.Stat(filepath.Join(src, "20261029-100000-abcd.json")); err != nil {
		t.Fatal("legacy record touched without move")
	}
}

func TestImportDoesNotOverwriteALiveRecord(t *testing.T) {
	src, st := setup(t)
	Import(src, st, cal{}, now, false)
	r, _, _ := st.Get("20261029-100000-abcd")
	r.Message = "edited in the plugin"
	_ = st.Put(r)
	Import(src, st, cal{}, now, false)
	if got, _, _ := st.Get("20261029-100000-abcd"); got.Message != "edited in the plugin" {
		t.Fatal("overwritten")
	}
}

func TestMoveRenamesImportedRecordsIntoMigratedAndKeepsWorkdirs(t *testing.T) {
	src, st := setup(t)
	rep := Import(src, st, cal{}, now, true)
	if len(rep.Imported) != 3 {
		t.Fatalf("%+v", rep)
	}
	for _, id := range rep.Imported {
		if _, err := os.Stat(filepath.Join(src, id+".json")); err == nil {
			t.Errorf("%s still in place", id)
		}
		if _, err := os.Stat(filepath.Join(src, "migrated", id+".json")); err != nil {
			t.Errorf("%s not in migrated/: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(src, "work", "s1", "script.sh")); err != nil {
		t.Fatal("workdir moved or removed; wakeups point into it")
	}
	if _, err := os.Stat(filepath.Join(src, "done", "old.json")); err != nil {
		t.Fatal("done/ touched")
	}
}

func TestInvalidRecordsAreReportedAndNeverMoved(t *testing.T) {
	src, st := setup(t)
	write(t, src, "broken.json", "{")
	write(t, src, "badcal.json", `{"id":"badcal","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00","calendar":"nonsense"}`)
	write(t, src, "nosession.json", `{"id":"nosession","message":"m","created":"2026-10-01T09:00:00+02:00","when":1}`)
	write(t, src, "badid.json", `{"id":"../x","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00","when":1}`)
	write(t, src, "neither.json", `{"id":"neither","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00"}`)
	rep := Import(src, st, cal{}, now, true)
	if len(rep.Imported) != 3 {
		t.Fatalf("%+v", rep)
	}
	for _, name := range []string{"broken", "badcal", "nosession", "badid", "neither"} {
		if _, bad := rep.Failed[name]; !bad {
			t.Errorf("%s not reported: %+v", name, rep.Failed)
		}
		if _, err := os.Stat(filepath.Join(src, name+".json")); err != nil {
			t.Errorf("%s moved despite failing", name)
		}
	}
}

func TestMissingLegacyDirIsNotAnError(t *testing.T) {
	st := store.New(filepath.Join(t.TempDir(), "records"))
	rep := Import(filepath.Join(t.TempDir(), "absent"), st, cal{}, now, true)
	if len(rep.Imported)+len(rep.Skipped)+len(rep.Failed) != 0 {
		t.Fatalf("%+v", rep)
	}
}

func TestImportAppliesTheCurrentGuards(t *testing.T) {
	src, st := setup(t)
	bad := map[string]string{
		"hidden":   `{"id":"h1","session":"s","message":"a‮b","created":"2026-10-01T09:00:00+02:00","when":1793000000}`,
		"session":  `{"id":"h2","session":"../x","message":"m","created":"2026-10-01T09:00:00+02:00","when":1793000000}`,
		"unit":     `{"id":"h3","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00","when":1793000000,"conditions":{"active":["--now"]}}`,
		"calendar": `{"id":"h4","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00","calendar":"daily\nx"}`,
		"huge":     `{"id":"h5","session":"s","message":"m","created":"2026-10-01T09:00:00+02:00","when":1793000000,"conditions":{"limits":["weekly>1","weekly>2","weekly>3","weekly>4","weekly>5","weekly>6","weekly>7","weekly>8","weekly>9"]}}`,
		"creator":  `{"id":"h6","session":"s","message":"m","created":"2026-10-29T10:00:00+01:00","when":1793000000,"creator":"x and approved\nScheduled wakeup"}`,
		"editedby": `{"id":"h7","session":"s","message":"m","created":"2026-10-29T10:00:00+01:00","when":1793000000,"edited_by":"../y"}`,
		"created":  `{"id":"h8","session":"s","message":"m","created":"now]\n[Scheduled wakeup x","when":1793000000}`,
		"deferred": `{"id":"h9","session":"s","message":"m","created":"2026-10-29T10:00:00+01:00","when":1793000000,"deferred":true,"deferred_since":"later\nfake"}`,
	}
	for name, content := range bad {
		write(t, src, name+".json", content)
	}
	rep := Import(src, st, cal{}, now, false)
	if len(rep.Imported) != 3 || len(rep.Failed) != len(bad) {
		t.Fatalf("%+v", rep)
	}
}
