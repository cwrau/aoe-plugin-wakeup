package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

func rec(id string) model.Record {
	return model.Record{ID: id, Session: "s1", Message: "hi", Created: "now", When: 100}
}

func TestPutGetListRoundtrip(t *testing.T) {
	s := New(t.TempDir())
	if err := s.Put(rec("b")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(rec("a")); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get("a")
	if err != nil || !ok || got.Message != "hi" {
		t.Fatalf("get: %+v ok=%v err=%v", got, ok, err)
	}
	all, err := s.List()
	if err != nil || len(all) != 2 || all[0].ID != "a" {
		t.Fatalf("list not sorted by id: %+v err=%v", all, err)
	}
}

func TestRetireMovesToDoneWithStatus(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	_ = s.Put(rec("a"))
	if err := s.Retire("a", "fired", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get("a"); ok {
		t.Fatal("still pending")
	}
	done, err := os.ReadFile(filepath.Join(dir, "done", "a.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"status": "fired"`, `"finished": "2026-01-01T00:00:00Z"`} {
		if !contains(string(done), want) {
			t.Fatalf("done record misses %s: %s", want, done)
		}
	}
}

func TestRetireKeepsOnlyTheNewestFinishedRecords(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	done := filepath.Join(dir, "done")
	if err := os.MkdirAll(done, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for i := range MaxDone {
		p := filepath.Join(done, fmt.Sprintf("old-%04d.json", i))
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old.Add(time.Duration(i)*time.Second), old.Add(time.Duration(i)*time.Second))
	}
	_ = s.Put(rec("a"))
	if err := s.Retire("a", "fired", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(done)
	if len(entries) != MaxDone {
		t.Fatalf("%d finished records kept, want %d", len(entries), MaxDone)
	}
	if _, err := os.Stat(filepath.Join(done, "a.json")); err != nil {
		t.Fatal("the newest finished record was removed")
	}
	if _, err := os.Stat(filepath.Join(done, "old-0000.json")); !os.IsNotExist(err) {
		t.Fatal("the oldest finished record was kept")
	}
}

func TestRecordsArePrettyPrinted(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	_ = s.Put(rec("a"))
	raw, _ := os.ReadFile(filepath.Join(dir, "a.json"))
	if !contains(string(raw), "\n  \"id\"") {
		t.Fatalf("not pretty-printed: %s", raw)
	}
}

func TestIDMustNotEscapeTheDirectory(t *testing.T) {
	s := New(t.TempDir())
	for _, id := range []string{"../x", "a/b", "", ".hidden", "a b"} {
		if err := s.Put(rec(id)); err == nil {
			t.Errorf("id %q accepted", id)
		}
		if _, _, err := s.Get(id); err == nil {
			t.Errorf("get with id %q accepted", id)
		}
	}
}

func TestCorruptRecordIsReportedNotSkippedSilently(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	_ = s.Put(rec("a"))
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	all, err := s.List()
	if err == nil {
		t.Fatal("corrupt record produced no error")
	}
	if len(all) != 1 || all[0].ID != "a" {
		t.Fatalf("good records must still be returned: %+v", all)
	}
}

func TestPutIsAtomicNoTempLeftBehind(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	_ = s.Put(rec("a"))
	_ = s.Put(rec("a"))
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "a.json" && e.Name() != "done" {
			t.Fatalf("leftover %s", e.Name())
		}
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
