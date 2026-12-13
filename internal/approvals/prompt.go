package approvals

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

const (
	ConfirmMethod    = "mcp.call.confirm"
	PromptTimeoutS   = 300
	maxTitleRunes    = 80
	maxSummaryRunes  = 300
	maxDetails       = 12
	maxSessions      = 4
	maxLabelRunes    = 40
	maxValueRunes    = 500
	maxVerbatimBytes = 10 << 10
	maxVerbatimLines = 200
	summaryRunes     = 240
	quotePrefix      = "│ "
	headingNew       = "New message:"
	headingCurrent   = "Replaces the current message:"
)

type Detail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Verbatim struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

type PromptSession struct {
	Label     string `json:"label"`
	SessionID string `json:"session_id"`
}

type ConfirmParams struct {
	RequestID string          `json:"request_id"`
	Title     string          `json:"title"`
	Summary   string          `json:"summary,omitempty"`
	Details   []Detail        `json:"details,omitempty"`
	Verbatim  *Verbatim       `json:"verbatim,omitempty"`
	Sessions  []PromptSession `json:"sessions,omitempty"`
	TimeoutS  int             `json:"timeout_s"`
}

func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

func oneLine(s string) string {
	var b strings.Builder
	for _, r := range model.Visible(s) {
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

func block(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return model.Visible(s)
}

func quote(s string) string {
	lines := strings.Split(block(s), "\n")
	for i, l := range lines {
		lines[i] = quotePrefix + l
	}
	return strings.Join(lines, "\n")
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

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, " ")
}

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

func capital(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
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
		if r.Payload.NewSession != "" {
			s += " to " + clip(oneLine(r.Payload.NewSession), 40)
		}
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

func title(r Request) string {
	switch r.Op {
	case OpAdd:
		return "Schedule a wakeup for another session"
	case OpEdit:
		if r.Target == r.Requester {
			return "Move your wakeup to another session"
		}
		return "Edit another session's wakeup"
	case OpCancel:
		return "Cancel another session's wakeup"
	case OpFire:
		return "Deliver another session's wakeup now"
	}
	return ""
}

func promptSummary(r Request) string {
	if r.Op == OpAdd {
		return capital(schedule(r.Payload))
	}
	s := "Wakeup " + clip(oneLine(r.Payload.WakeupID), 64)
	if r.Payload.NewSession != "" {
		s += ", moved to " + clip(oneLine(r.Payload.NewSession), 120)
	}
	return s
}

type prompt struct {
	ConfirmParams
	live func(string) bool
	err  error
}

func (p *prompt) detail(label, value string) {
	value = oneLine(value)
	if utf8.RuneCountInString(value) > maxValueRunes {
		p.err = errors.Join(p.err, fmt.Errorf("the %s (%d characters) is too long to show for approval; at most %d", strings.ToLower(label), utf8.RuneCountInString(value), maxValueRunes))
		return
	}
	p.Details = append(p.Details, Detail{Label: label, Value: value})
}

func (p *prompt) session(label, detailLabel, id string) {
	if id == "" {
		return
	}
	if model.ValidSessionID(id) && p.live != nil && p.live(id) && len(p.Sessions) < maxSessions {
		p.Sessions = append(p.Sessions, PromptSession{Label: label, SessionID: id})
		return
	}
	p.detail(detailLabel, id)
}

func Prompt(callID string, r Request, live func(string) bool) (ConfirmParams, error) {
	if callID == "" {
		return ConfirmParams{}, errors.New("this call carries no host request id, so the user cannot be asked")
	}
	t := title(r)
	if t == "" {
		return ConfirmParams{}, fmt.Errorf("unknown operation %q", r.Op)
	}
	if r.Op != OpAdd && r.Payload.Snap == nil {
		return ConfirmParams{}, errors.New("the current state of the wakeup was not recorded with this request, so it cannot be shown for approval")
	}
	pr := &prompt{ConfirmParams: ConfirmParams{RequestID: callID, Title: t, Summary: clip(promptSummary(r), maxSummaryRunes), TimeoutS: PromptTimeoutS}, live: live}
	p := r.Payload
	if r.Target != r.Requester {
		pr.session("Target", "Target session", r.Target)
	}
	pr.session("New target", "New target session", p.NewSession)
	if s := p.Snap; s != nil && r.Op != OpAdd && s.Creator != "" {
		pr.session("Created by", "Created by", s.Creator)
	}
	if p.WakeupID != "" {
		pr.detail("Wakeup", p.WakeupID)
	}
	if r.Op == OpAdd {
		pr.detail("Schedule", schedule(p))
		if len(p.Active) > 0 {
			pr.detail("Only while active", strings.Join(p.Active, " "))
		}
		if len(p.Limits) > 0 {
			pr.detail("Only if limits", strings.Join(p.Limits, " "))
		}
	} else {
		if sch := schedule(p); sch != "" {
			pr.detail("New schedule", sch)
		}
		if p.HasActive {
			pr.detail("New unit conditions", listOrNone(p.Active))
		}
		if p.HasLimits {
			pr.detail("New limit filters", listOrNone(p.Limits))
		}
		switch {
		case p.NoConditions:
			pr.detail("Conditions", "drop all unit conditions and limit filters")
		case p.NoLimits:
			pr.detail("Limit filters", "drop them")
		}
		if sch := scheduleText(p.Snap.Calendar, p.Snap.When); sch != "" {
			pr.detail("Current schedule", sch)
		}
		pr.detail("Current conditions", conditionText(p.Snap.Active, p.Snap.Limits))
	}
	var text string
	switch {
	case r.Op == OpAdd:
		text = block(p.Message)
	case p.HasMessage:
		text = headingNew + "\n" + quote(p.Message) + "\n\n" + headingCurrent + "\n" + quote(p.Snap.Message)
	default:
		text = block(p.Snap.Message)
	}
	pr.Verbatim = &Verbatim{Label: "Message", Text: text}
	if lines := strings.Count(text, "\n") + 1; lines > maxVerbatimLines || len(text) > maxVerbatimBytes {
		pr.err = errors.Join(pr.err, fmt.Errorf("the message is too long to show in full for approval (%d lines, %d bytes; at most %d lines and %d bytes, both messages together for an edit)", lines, len(text), maxVerbatimLines, maxVerbatimBytes))
	}
	if len(pr.Details) > maxDetails {
		pr.err = errors.Join(pr.err, fmt.Errorf("the request has %d facts; at most %d fit the prompt", len(pr.Details), maxDetails))
	}
	if pr.err != nil {
		return ConfirmParams{}, pr.err
	}
	return pr.ConfirmParams, nil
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
	History []PageDecision `json:"history"`
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func validSession(id string) string {
	if model.ValidSessionID(id) {
		return id
	}
	return ""
}

func PageState(history []Decision, now time.Time, budget int) PageStateView {
	st := PageStateView{Version: 2, Now: rfc(now), History: make([]PageDecision, 0, len(history))}
	for _, d := range history {
		st.History = append(st.History, PageDecision{ID: d.ID, Requester: d.Requester, RequesterSession: validSession(d.Requester), Target: d.Target, TargetSession: validSession(d.Target), Summary: d.Summary, Outcome: d.Outcome, Reason: d.Reason, At: rfc(d.At)})
	}
	for len(st.History) > 0 {
		if raw, _ := json.Marshal(st); len(raw) <= budget {
			break
		}
		st.History = st.History[:len(st.History)-1]
	}
	return st
}
