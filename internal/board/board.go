package board

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
)

const (
	PageID        = page.ID
	MethodCancel  = "wakeup.cancel"
	MethodRefresh = "wakeup.refresh"
	MessageRunes  = 600
	budget        = page.WakeupsBudget
	origin        = "dashboard"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type Item struct {
	ID            string   `json:"id"`
	Session       string   `json:"session"`
	Title         string   `json:"title"`
	Kind          string   `json:"kind"`
	Spec          string   `json:"spec"`
	Next          string   `json:"next"`
	Conditions    []string `json:"conditions"`
	Limits        []string `json:"limits"`
	DeferredSince string   `json:"deferredSince"`
	Runs          int      `json:"runs"`
	LastFired     string   `json:"lastFired"`
	Message       string   `json:"message"`
	Cut           bool     `json:"cut"`
}

type State struct {
	Version int    `json:"version"`
	Now     string `json:"now"`
	Items   []Item `json:"items"`
	More    int    `json:"more"`
}

func clip(s string, n int) (string, bool) {
	if utf8.RuneCountInString(s) <= n {
		return s, false
	}
	return string([]rune(s)[:n-1]) + "…", true
}

func Build(records []model.Record, titles map[string]string, now time.Time, limit int) State {
	st := State{Version: 1, Now: now.UTC().Format(time.RFC3339), Items: []Item{}}
	sorted := append([]model.Record(nil), records...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].Due().Equal(sorted[j].Due()) {
			return sorted[i].Due().Before(sorted[j].Due())
		}
		return sorted[i].ID < sorted[j].ID
	})
	size := func() int { b, _ := json.Marshal(st); return len(b) }
	full := false
	for _, r := range sorted {
		if full {
			st.More++
			continue
		}
		msg, cut := clip(r.Message, MessageRunes)
		it := Item{
			ID: r.ID, Session: r.Session, Title: titles[r.Session], Kind: "once", Spec: "",
			Next: r.Due().UTC().Format(time.RFC3339), Conditions: nonNil(r.Units()), Limits: nonNil(r.Limits()),
			DeferredSince: r.DeferredSince, Runs: r.Runs, LastFired: r.LastFired, Message: msg, Cut: cut,
		}
		if r.Recurring() {
			it.Kind, it.Spec = "recurring", r.Calendar
		}
		if raw, _ := json.Marshal(it); len(raw) > limit {
			st.More++
			continue
		}
		st.Items = append(st.Items, it)
		if size() > limit {
			st.Items = st.Items[:len(st.Items)-1]
			st.More++
			full = true
		}
	}
	return st
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

type Host interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

type Canceller interface {
	Cancel(ctx context.Context, id string) error
}

type Config struct {
	Host      Host
	Canceller Canceller
	Records   func() ([]model.Record, error)
	Now       func() time.Time
	Log       *slog.Logger
	Page      *page.Hub
}

type Service struct {
	cfg         Config
	mu          sync.Mutex
	poke        chan struct{}
	chips       map[string]string
	facetPushed bool
	swept       bool
}

func NewService(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Page == nil {
		cfg.Page = page.New(cfg.Host, cfg.Log)
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{cfg: cfg, poke: make(chan struct{}, 1)}
}

func (s *Service) Poke() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

func (s *Service) Run(ctx context.Context) {
	s.Publish(ctx)
	midnight := time.NewTimer(untilMidnight(s.cfg.Now()))
	defer midnight.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.poke:
			s.Publish(ctx)
		case <-midnight.C:
			s.Publish(ctx)
			midnight.Reset(untilMidnight(s.cfg.Now()))
		}
	}
}

func (s *Service) titles(ctx context.Context) (map[string]string, []string, bool) {
	out := map[string]string{}
	raw, err := s.cfg.Host.Call(ctx, "sessions.list", map[string]any{})
	if err != nil {
		return out, nil, false
	}
	var res struct {
		Sessions []struct{ ID, Title string } `json:"sessions"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return out, nil, false
	}
	var ids []string
	for _, se := range res.Sessions {
		out[se.ID] = se.Title
		ids = append(ids, se.ID)
	}
	return out, ids, true
}

func (s *Service) Publish(ctx context.Context) {
	records, err := s.cfg.Records()
	if err != nil {
		s.cfg.Log.Warn("some wakeup records are unreadable", "error", err)
	}
	titles, ids, listed := s.titles(ctx)
	state := Build(records, titles, s.cfg.Now(), budget)
	if !listed {
		ids = nil
	}
	s.pushActivity(ctx, records, ids, listed)
	same := state
	same.Now = ""
	cmp, _ := json.Marshal(same)
	s.cfg.Page.Set(ctx, page.SectionWakeups, state, string(cmp))
}

func (s *Service) HandleAction(ctx context.Context, method string, raw json.RawMessage) {
	var p struct {
		ID     string `json:"id"`
		Origin string `json:"origin"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		s.cfg.Log.Warn("ignored a wakeup action with unreadable params", "method", method)
		return
	}
	switch method {
	case MethodRefresh:
		s.Publish(ctx)
	case MethodCancel:
		if p.Origin != origin {
			s.cfg.Log.Warn("ignored a cancel that did not come from a dashboard login", "origin", p.Origin)
			return
		}
		if !idPattern.MatchString(p.ID) {
			s.cfg.Log.Warn("ignored a cancel without a usable id")
			return
		}
		if err := s.cfg.Canceller.Cancel(ctx, p.ID); err != nil {
			if _, cerr := s.cfg.Host.Call(ctx, "ui.notify", map[string]any{"title": "Not cancelled", "body": fmt.Sprintf("%v", err), "tone": "danger"}); cerr != nil {
				s.cfg.Log.Warn("toast failed", "error", cerr)
			}
		}
	default:
		s.cfg.Log.Warn("ignored an unknown wakeup action", "method", method)
	}
}
