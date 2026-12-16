package board

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
)

const (
	PluginID     = "io.cwrau.wakeup"
	PagePath     = page.Path
	ActivityID   = "wakeups"
	slotBadge    = "row-badge"
	slotColumn   = "row-column"
	slotFacet    = "filter-facet"
	activityIcon = "clock"
)

type SessionActivity struct {
	Total, Deferred, Recurring, Once int
	Next                             time.Time
}

func untilMidnight(now time.Time) time.Duration {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location()).Sub(now)
}

func day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func shortTime(next, now time.Time) string {
	next = next.In(now.Location())
	days := int(day(next).Sub(day(now)).Hours() / 24)
	switch {
	case days == 0:
		return next.Format("15:04")
	case days > 0 && days < 7:
		return next.Format("Mon 15:04")
	case next.Year() == now.Year():
		return next.Format("Jan 2")
	default:
		return next.Format("2006-01-02")
	}
}

func Activity(records []model.Record) map[string]SessionActivity {
	out := map[string]SessionActivity{}
	for _, r := range records {
		a := out[r.Session]
		a.Total++
		if r.Deferred {
			a.Deferred++
		} else if due := r.Due(); a.Next.IsZero() || due.Before(a.Next) {
			a.Next = due
		}
		if r.Recurring() {
			a.Recurring++
		} else {
			a.Once++
		}
		out[r.Session] = a
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (a SessionActivity) Badge(session string, now time.Time) map[string]any {
	tip := fmt.Sprintf("%d pending %s", a.Total, plural(a.Total, "wakeup", "wakeups"))
	if a.Deferred > 0 {
		tip += fmt.Sprintf(", %d deferred (waiting on conditions)", a.Deferred)
	}
	text := "deferred"
	if !a.Next.IsZero() {
		text = shortTime(a.Next, now)
		tip = "Next wakeup " + a.Next.In(now.Location()).Format("Mon 2006-01-02 15:04 MST") + "; " + tip
	}
	return map[string]any{"text": text, "icon": activityIcon, "tone": "neutral", "href": page.SessionLink(session), "tooltip": tip}
}

func (a SessionActivity) Values() []string {
	values := []string{"wakeups:any"}
	if a.Deferred > 0 {
		values = append(values, "wakeups:deferred")
	}
	if a.Recurring > 0 {
		values = append(values, "wakeups:recurring")
	}
	if a.Once > 0 {
		values = append(values, "wakeups:once")
	}
	return values
}

func facetPayload() map[string]any {
	opt := func(value, label, tone string) map[string]any {
		return map[string]any{"value": "wakeups:" + value, "label": label, "tone": tone}
	}
	return map[string]any{
		"label": "Wakeups", "column": ActivityID,
		"options": []map[string]any{
			opt("any", "has wakeups", "info"),
			opt("deferred", "deferred", "warn"),
			opt("recurring", "recurring", "neutral"),
			opt("once", "one-shot", "neutral"),
		},
	}
}

func (s *Service) pushActivity(ctx context.Context, records []model.Record, listed []string, listOK bool) {
	counts := Activity(records)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.chips == nil {
		s.chips = map[string]string{}
	}
	if !s.facetPushed {
		if s.state(ctx, "ui.state.set", map[string]any{"slot": slotFacet, "id": ActivityID, "payload": facetPayload()}) {
			s.facetPushed = true
		}
	}
	now := s.cfg.Now()
	for session, a := range counts {
		badge := a.Badge(session, now)
		cmp := fmt.Sprintf("%v/%v/%v", badge["text"], badge["tooltip"], a.Values())
		if s.chips[session] == cmp {
			continue
		}
		ok := s.state(ctx, "ui.state.set", map[string]any{"slot": slotBadge, "id": ActivityID, "session_id": session, "payload": badge})
		ok = s.state(ctx, "ui.state.set", map[string]any{"slot": slotColumn, "id": ActivityID, "session_id": session, "payload": map[string]any{"text": "", "filter_values": a.Values()}}) && ok
		if ok {
			s.chips[session] = cmp
		}
	}
	stale := slices.Clone(listed)
	if !listOK || s.swept {
		stale = nil
	} else {
		s.swept = true
	}
	for session := range s.chips {
		if _, still := counts[session]; !still {
			stale = append(stale, session)
		}
	}
	for _, session := range stale {
		if _, still := counts[session]; still {
			continue
		}
		s.state(ctx, "ui.state.remove", map[string]any{"slot": slotBadge, "id": ActivityID, "session_id": session})
		s.state(ctx, "ui.state.remove", map[string]any{"slot": slotColumn, "id": ActivityID, "session_id": session})
		delete(s.chips, session)
	}
}

func (s *Service) state(ctx context.Context, method string, params map[string]any) bool {
	if _, err := s.cfg.Host.Call(ctx, method, params); err != nil {
		s.cfg.Log.Warn("pushing wakeup activity failed", "method", method, "slot", params["slot"], "error", err)
		return false
	}
	return true
}
