package legacy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

var sessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type Report struct {
	Imported []string          `json:"imported"`
	Skipped  map[string]string `json:"skipped"`
	Failed   map[string]string `json:"failed"`
}

func Import(srcDir string, st *store.Store, cal engine.Calendar, now time.Time, move bool) Report {
	rep := Report{Imported: []string{}, Skipped: map[string]string{}, Failed: map[string]string{}}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			rep.Failed["."] = err.Error()
		}
		return rep
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(srcDir, name+".json")
		rec, err := convert(path, cal, now)
		if err != nil {
			rep.Failed[name] = err.Error()
			continue
		}
		if _, exists, gerr := st.Get(rec.ID); gerr != nil {
			rep.Failed[name] = gerr.Error()
			continue
		} else if exists {
			rep.Skipped[rec.ID] = "already imported"
			continue
		}
		if err := st.Put(rec); err != nil {
			rep.Failed[name] = err.Error()
			continue
		}
		rep.Imported = append(rep.Imported, rec.ID)
		if move {
			if err := os.MkdirAll(filepath.Join(srcDir, "migrated"), 0o755); err != nil {
				rep.Failed[name] = "imported but could not move: " + err.Error()
				continue
			}
			if err := os.Rename(path, filepath.Join(srcDir, "migrated", name+".json")); err != nil {
				rep.Failed[name] = "imported but could not move: " + err.Error()
			}
		}
	}
	return rep
}

func convert(path string, cal engine.Calendar, now time.Time) (model.Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return model.Record{}, err
	}
	var r model.Record
	if err := json.Unmarshal(data, &r); err != nil {
		return model.Record{}, fmt.Errorf("unreadable record: %w", err)
	}
	switch {
	case !idPattern.MatchString(r.ID):
		return model.Record{}, fmt.Errorf("invalid id %q", r.ID)
	case r.Session == "":
		return model.Record{}, errors.New("record has no session")
	case r.Message == "":
		return model.Record{}, errors.New("record has no message")
	case r.Calendar == "" && r.When == 0:
		return model.Record{}, errors.New("record has neither calendar nor when")
	}
	if err := guard(r); err != nil {
		return model.Record{}, err
	}
	if r.Calendar != "" {
		next, err := cal.Next(r.Calendar, now)
		if err != nil {
			return model.Record{}, fmt.Errorf("calendar %q: %w", r.Calendar, err)
		}
		r.NextDue = next.Unix()
		r.When = 0
	}
	return r, nil
}

func guard(r model.Record) error {
	if !sessionPattern.MatchString(r.Session) {
		return fmt.Errorf("invalid session id %q", model.Visible(r.Session))
	}
	for field, v := range map[string]string{"creator": r.Creator, "edited_by": r.EditedBy} {
		if v != "" && !model.ValidSessionID(v) {
			return fmt.Errorf("invalid %s %q", field, model.Visible(v))
		}
	}
	for field, v := range map[string]string{"created": r.Created, "deferred_since": r.DeferredSince, "last_fired": r.LastFired, "edited": r.Edited} {
		if v == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, v); err != nil {
			return fmt.Errorf("%s is not an RFC 3339 time: %q", field, model.Visible(v))
		}
	}
	if len(r.Message) > 8192 {
		return errors.New("message is longer than 8192 bytes")
	}
	if err := model.ValidMessageText(r.Message); err != nil {
		return err
	}
	if len(r.Calendar) > engine.MaxCalendarBytes || model.Visible(r.Calendar) != r.Calendar || strings.ContainsAny(r.Calendar, "\n\r\t") {
		return errors.New("calendar spec is not one plain visible line of bounded size")
	}
	if len(r.Units()) > engine.MaxConditions || len(r.Limits()) > engine.MaxLimits {
		return errors.New("too many conditions or limit filters")
	}
	for _, u := range r.Units() {
		if !model.ValidUnit(u) {
			return fmt.Errorf("invalid condition unit %q", model.Visible(u))
		}
	}
	for _, l := range r.Limits() {
		if len(l) > engine.MaxEntryBytes || model.Visible(l) != l {
			return errors.New("invalid limit filter")
		}
	}
	return nil
}
