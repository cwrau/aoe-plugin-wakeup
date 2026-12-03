package engine

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/limits"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const (
	MaxConditions    = 8
	MaxLimits        = 8
	MaxEntryBytes    = 128
	MaxCalendarBytes = 128
	MinInterval      = 5 * time.Minute
	MaxPerCreator    = 50
	MaxTotal         = 500
	maxSendsPerHour  = 60
)

func dedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (e *Engine) vet(active, lim []string, syntaxOnly bool) ([]string, []string, error) {
	active, lim = dedupe(active), dedupe(lim)
	if len(active) > MaxConditions {
		return nil, nil, fmt.Errorf("at most %d condition units are allowed", MaxConditions)
	}
	if len(lim) > MaxLimits {
		return nil, nil, fmt.Errorf("at most %d limit filters are allowed", MaxLimits)
	}
	for _, u := range active {
		if !model.ValidUnit(u) {
			return nil, nil, fmt.Errorf("not a valid unit name (up to %d bytes, ends in .service, .target, ...): %q", MaxEntryBytes, model.Visible(trim(u)))
		}
		if !syntaxOnly && !e.cfg.Units.Loaded(u) {
			return nil, nil, fmt.Errorf("condition unit not found: %s", u)
		}
	}
	for _, l := range lim {
		if len(l) > MaxEntryBytes {
			return nil, nil, fmt.Errorf("a limit filter may be at most %d bytes", MaxEntryBytes)
		}
		if err := limits.Validate(l, e.cfg.UsagePath); err != nil {
			return nil, nil, err
		}
	}
	return active, lim, nil
}

func trim(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

func (e *Engine) vetCalendar(spec string) (time.Time, error) {
	if len(spec) > MaxCalendarBytes {
		return time.Time{}, fmt.Errorf("a calendar spec may be at most %d bytes", MaxCalendarBytes)
	}
	if strings.TrimSpace(spec) == "" || model.Visible(spec) != spec || strings.ContainsAny(spec, "\n\r\t") {
		return time.Time{}, errors.New("invalid OnCalendar spec: plain visible text on one line expected")
	}
	next, err := e.cfg.Calendar.Next(spec, e.cfg.Now())
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid or never-matching OnCalendar spec: %s", spec)
	}
	if iv, ierr := e.cfg.Calendar.Interval(spec); ierr == nil && iv > 0 && iv < MinInterval {
		return time.Time{}, fmt.Errorf("OnCalendar spec fires every %s; the shortest allowed interval is %s", iv.Round(time.Second), MinInterval)
	}
	return next, nil
}

func (e *Engine) checkCaps(creator string) error {
	all, err := e.cfg.Store.List()
	if err != nil {
		return err
	}
	if len(all) >= MaxTotal {
		return fmt.Errorf("the host holds %d pending wakeups, which is the limit; cancel some first", MaxTotal)
	}
	if creator == "" {
		return nil
	}
	n := 0
	for _, r := range all {
		if r.Creator == creator {
			n++
		}
	}
	if n >= MaxPerCreator {
		return fmt.Errorf("a session may have created at most %d pending wakeups; cancel or reuse a recurring one", MaxPerCreator)
	}
	return nil
}

func (e *Engine) allowSend(session string, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sent == nil {
		e.sent = map[string][]time.Time{}
	}
	recent := e.sent[session][:0]
	for _, t := range e.sent[session] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxSendsPerHour {
		e.sent[session] = recent
		return false
	}
	e.sent[session] = append(recent, now)
	return true
}
