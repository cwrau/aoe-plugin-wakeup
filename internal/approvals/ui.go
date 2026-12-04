package approvals

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
)

const summaryRunes = 240

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

func oneLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < ' ' || r == 0x7f || r == 0x85 || unicode.In(r, unicode.Zl, unicode.Zp):
			b.WriteByte(' ')
		case r != ' ' && (!unicode.IsGraphic(r) || unicode.Is(unicode.Zs, r)):
			fmt.Fprintf(&b, "⟦U+%04X⟧", r)
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func fence(s string) string {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

func scheduleText(calendar string, when int64) string {
	switch {
	case calendar != "":
		return fmt.Sprintf("every %q", oneLine(calendar))
	case when != 0:
		return "once at " + time.Unix(when, 0).Local().Format("2006-01-02 15:04:05 MST")
	}
	return ""
}

func schedule(p Payload) string { return scheduleText(p.Calendar, p.When) }

func conditionText(active, limits []string) string {
	var parts []string
	if len(active) > 0 {
		parts = append(parts, "only while active: "+strings.Join(active, " "))
	}
	if len(limits) > 0 {
		parts = append(parts, "only if limits: "+strings.Join(limits, " "))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

func actionName(op Op) string {
	switch op {
	case OpAdd:
		return "schedule a wakeup"
	case OpEdit:
		return "edit a wakeup"
	case OpCancel:
		return "cancel a wakeup"
	case OpFire:
		return "deliver a wakeup now"
	}
	return string(op)
}

func Summary(r Request) string {
	var s string
	target := clip(oneLine(r.Target), 40)
	switch r.Op {
	case OpAdd:
		s = "Wakeup for " + target
		if sch := schedule(r.Payload); sch != "" {
			s += " " + sch
		}
		if m := clip(oneLine(r.Payload.Message), 100); m != "" {
			s += ": " + m
		}
	case OpEdit:
		s = "Edit wakeup " + clip(oneLine(r.Payload.WakeupID), 40) + " of " + target
		if r.Payload.HasMessage {
			s += ": " + clip(oneLine(r.Payload.Message), 100)
		}
	case OpCancel:
		s = "Cancel wakeup " + clip(oneLine(r.Payload.WakeupID), 40) + " of " + target
	case OpFire:
		s = "Deliver wakeup " + clip(oneLine(r.Payload.WakeupID), 40) + " of " + target + " now"
	default:
		s = oneLine(string(r.Op))
	}
	return clip(s, summaryRunes)
}

const (
	keyMessage    = "message"
	keyNewMessage = "new message"
	keyCurrent    = "current message"
)

func isMessageKey(k string) bool { return k == keyMessage || k == keyNewMessage || k == keyCurrent }

func Facts(r Request) []Fact {
	p := r.Payload
	facts := []Fact{
		{"action", actionName(r.Op)},
		{"requested by", model.Visible(r.Requester)},
		{"target session", model.Visible(r.Target)},
	}
	if p.WakeupID != "" {
		facts = append(facts, Fact{"wakeup", model.Visible(p.WakeupID)})
	}
	if p.NewSession != "" {
		facts = append(facts, Fact{"new target session", model.Visible(p.NewSession)})
	}
	if sch := schedule(p); sch != "" {
		facts = append(facts, Fact{"schedule", sch})
	}
	if len(p.Active) > 0 {
		facts = append(facts, Fact{"only while active", model.Visible(strings.Join(p.Active, " "))})
	}
	if len(p.Limits) > 0 {
		facts = append(facts, Fact{"only if limits", model.Visible(strings.Join(p.Limits, " "))})
	}
	if p.NoConditions {
		facts = append(facts, Fact{"conditions", "drop all conditions and limit filters"})
	} else if p.NoLimits {
		facts = append(facts, Fact{"limits", "drop the limit filters"})
	}
	if s := p.Snap; s != nil && r.Op != OpAdd {
		if sch := scheduleText(s.Calendar, s.When); sch != "" {
			facts = append(facts, Fact{"current schedule", sch})
		}
		facts = append(facts, Fact{"current conditions", model.Visible(conditionText(s.Active, s.Limits))})
		if s.Creator != "" {
			facts = append(facts, Fact{"created by", model.Visible(s.Creator)})
		}
	}
	switch {
	case r.Op == OpAdd:
		facts = append(facts, Fact{keyMessage, model.Visible(p.Message)})
	case p.HasMessage:
		facts = append(facts, Fact{keyNewMessage, model.Visible(p.Message)})
		if p.Snap != nil {
			facts = append(facts, Fact{keyCurrent, model.Visible(p.Snap.Message)})
		}
	case p.Snap != nil:
		facts = append(facts, Fact{keyMessage, model.Visible(p.Snap.Message)})
	default:
		facts = append(facts, Fact{keyMessage, "(the current message was not recorded with this request; do not approve it)"})
	}
	return facts
}

func messageParts(r Request) (message, current string) {
	for _, f := range Facts(r) {
		switch f.Key {
		case keyMessage, keyNewMessage:
			message = f.Value
		case keyCurrent:
			current = f.Value
		}
	}
	return message, current
}

func HeaderBadge(n int) (map[string]any, bool) {
	if n <= 0 {
		return nil, false
	}
	return map[string]any{
		"text": fmt.Sprintf("%d approvals", n), "icon": "shield", "tone": "warn", "href": PagePath,
		"tooltip": fmt.Sprintf("%d wakeup %s %s waiting for your approval", n, plural(n, "request", "requests"), plural(n, "is", "are")),
	}, true
}

func SessionBadge(items []Request) map[string]any {
	text := "approval"
	if len(items) > 1 {
		text = fmt.Sprintf("%d approvals", len(items))
	}
	var lines []string
	for _, it := range items[:min(3, len(items))] {
		lines = append(lines, Summary(it))
	}
	more := ""
	if len(items) > 3 {
		more = ", …"
	}
	return map[string]any{
		"text": text, "icon": "shield", "tone": "warn", "href": page.SessionLink(items[0].Requester),
		"tooltip": clip("Waiting: "+strings.Join(lines, " | ")+more, 240),
	}
}

var linkValuePattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

func Toast(r Request, sessionTitle string) map[string]any {
	who := clip(oneLine(sessionTitle), 40)
	if who == "" {
		who = clip(oneLine(r.Requester), 40)
	}
	out := map[string]any{
		"title": "Approval needed", "tone": "warn",
		"body":       clip(who+": "+Summary(r), 200),
		"session_id": r.Requester,
	}
	if linkValuePattern.MatchString(r.ID) {
		out["link"] = map[string]any{"page": PageID, "value": r.ID}
	}
	return out
}

func expiry(r Request, now time.Time) (text, tone string) {
	left := r.ExpiresAt.Sub(now)
	switch {
	case r.ExpiresAt.IsZero():
		return "", ""
	case left <= 0:
		return "expired", "danger"
	case left < time.Hour:
		return fmt.Sprintf("expires in %dm", max(1, int(left.Round(time.Minute)/time.Minute))), "warn"
	default:
		return fmt.Sprintf("expires in %dh", int(left.Round(time.Hour)/time.Hour)), ""
	}
}

func action(label, method, id string, extra map[string]any) map[string]any {
	a := map[string]any{"kind": "action", "label": label, "method": method, "params": map[string]any{"id": id}}
	maps.Copy(a, extra)
	return a
}

func paneItem(r Request, armed bool, now time.Time, linkable func(string) bool) map[string]any {
	var children []any
	for _, f := range Facts(r) {
		if isMessageKey(f.Key) {
			continue
		}
		row := map[string]any{"kind": "row", "label": f.Key, "value": f.Value, "mono": true}
		if id := sessionOfFact(r, f.Key); id != "" && linkable != nil && linkable(id) {
			row["href"] = "/session/" + id
		}
		children = append(children, row)
	}
	message, current := messageParts(r)
	if current != "" {
		f := fence(current)
		children = append(children, map[string]any{"kind": "note", "text": "Current message, replaced by this edit:"}, map[string]any{"kind": "markdown", "text": f + "\n" + current + "\n" + f})
	}
	if message != "" {
		f := fence(message)
		children = append(children, map[string]any{"kind": "markdown", "text": f + "\n" + message + "\n" + f})
	}
	var buttons []any
	if armed {
		buttons = []any{
			action("Confirm approve", MethodApprove, r.ID, map[string]any{"variant": "primary"}),
			action("Cancel", MethodDisarm, r.ID, nil),
		}
	} else {
		buttons = []any{
			action("Approve…", MethodArm, r.ID, nil),
			action("Deny", MethodDeny, r.ID, map[string]any{"tone": "danger"}),
		}
	}
	children = append(children, map[string]any{"kind": "columns", "children": buttons})
	text, tone := expiry(r, now)
	return map[string]any{
		"kind": "section", "title": clip(Summary(r), 100), "boxed": true,
		"value": text, "value_tone": tone, "children": children,
	}
}

func SessionPane(items []Request, armed func(id string) bool, now time.Time, linkable func(string) bool) map[string]any {
	build := func(shown []Request, hidden int) map[string]any {
		blocks := []any{map[string]any{"kind": "note", "text": "These wakeup requests wait for you. Approving does exactly what is shown, with the message verbatim."}}
		for _, it := range shown {
			blocks = append(blocks, paneItem(it, armed(it.ID), now, linkable))
		}
		if hidden > 0 {
			blocks = append(blocks, map[string]any{"kind": "note", "tone": "warn", "text": fmt.Sprintf("%d more waiting: see the Wakeups page.", hidden)})
		}
		return map[string]any{"title": "Wakeup approvals", "default_location": "right", "icon": "shield", "blocks": blocks}
	}
	size := func(p map[string]any) int { b, _ := json.Marshal(p); return len(b) }
	for n := len(items); n > 1; n-- {
		if p := build(items[:n], len(items)-n); size(p) <= payloadBudget {
			return p
		}
	}
	return build(items[:1], len(items)-1)
}

type PageFact struct {
	Key     string `json:"key"`
	Value   string `json:"value"`
	Session string `json:"session,omitempty"`
}

type PageItem struct {
	ID          string     `json:"id"`
	Op          string     `json:"op"`
	Requester   string     `json:"requester"`
	Target      string     `json:"target"`
	Summary     string     `json:"summary"`
	Message     string     `json:"message"`
	Current     string     `json:"current"`
	Facts       []PageFact `json:"facts"`
	RequestedAt string     `json:"requestedAt"`
	ExpiresAt   string     `json:"expiresAt"`
}

type PageDecision struct {
	ID               string `json:"id"`
	Requester        string `json:"requester"`
	RequesterSession string `json:"requesterSession,omitempty"`
	Target           string `json:"target"`
	TargetSession    string `json:"targetSession,omitempty"`
	Summary          string `json:"summary"`
	Outcome          string `json:"outcome"`
	Reason           string `json:"reason"`
	At               string `json:"at"`
}

type PageStateView struct {
	Version int            `json:"version"`
	Now     string         `json:"now"`
	Pending []PageItem     `json:"pending"`
	More    int            `json:"more"`
	History []PageDecision `json:"history"`
	Refusal *Refusal       `json:"refusal,omitempty"`
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func pageItem(r Request) PageItem {
	p := PageItem{
		ID: r.ID, Op: string(r.Op), Requester: r.Requester, Target: r.Target, Summary: Summary(r),
		RequestedAt: rfc(r.RequestedAt), ExpiresAt: rfc(r.ExpiresAt), Facts: []PageFact{},
	}
	p.Message, p.Current = messageParts(r)
	for _, f := range Facts(r) {
		if isMessageKey(f.Key) {
			continue
		}
		p.Facts = append(p.Facts, PageFact{Key: f.Key, Value: f.Value, Session: sessionOfFact(r, f.Key)})
	}
	return p
}

func PageState(items []Request, history []Decision, now time.Time, budget int) PageStateView {
	st := PageStateView{Version: 1, Now: rfc(now), Pending: []PageItem{}, History: make([]PageDecision, 0, len(history))}
	for _, d := range history {
		st.History = append(st.History, PageDecision{ID: d.ID, Requester: d.Requester, RequesterSession: validSession(d.Requester), Target: d.Target, TargetSession: validSession(d.Target), Summary: d.Summary, Outcome: d.Outcome, Reason: d.Reason, At: rfc(d.At)})
	}
	sorted := slices.Clone(items)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].RequestedAt.Before(sorted[j].RequestedAt) })
	size := func() int { b, _ := json.Marshal(st); return len(b) }
	full := false
	for _, it := range sorted {
		if full {
			st.More++
			continue
		}
		item := pageItem(it)
		if raw, _ := json.Marshal(item); len(raw) > budget {
			st.More++
			continue
		}
		st.Pending = append(st.Pending, item)
		if size() > budget {
			st.Pending = st.Pending[:len(st.Pending)-1]
			st.More++
			full = true
		}
	}
	return st
}

type Refusal struct {
	Method string `json:"method"`
	Origin string `json:"origin"`
	At     string `json:"at"`
}

func validSession(id string) string {
	if model.ValidSessionID(id) {
		return id
	}
	return ""
}

func sessionOfFact(r Request, key string) string {
	switch key {
	case "requested by":
		return validSession(r.Requester)
	case "target session":
		return validSession(r.Target)
	case "new target session":
		return validSession(r.Payload.NewSession)
	case "created by":
		if r.Payload.Snap != nil {
			return validSession(r.Payload.Snap.Creator)
		}
	}
	return ""
}
