package approvals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
)

const (
	MaxMessageBytes = 4096
	MaxPayloadBytes = 16 << 10
	maxHistory      = 50
	maxReasonRunes  = 200
	decisionsBudget = page.DecisionsBudget
)

type Op string

const (
	OpAdd    Op = "add"
	OpEdit   Op = "edit"
	OpCancel Op = "cancel"
	OpFire   Op = "fire"
)

type Payload struct {
	WakeupID     string    `json:"wakeup_id,omitempty"`
	Message      string    `json:"message,omitempty"`
	HasMessage   bool      `json:"has_message,omitempty"`
	When         int64     `json:"when,omitempty"`
	Calendar     string    `json:"calendar,omitempty"`
	Active       []string  `json:"active,omitempty"`
	HasActive    bool      `json:"has_active,omitempty"`
	Limits       []string  `json:"limits,omitempty"`
	HasLimits    bool      `json:"has_limits,omitempty"`
	NoLimits     bool      `json:"no_limits,omitempty"`
	NoConditions bool      `json:"no_conditions,omitempty"`
	NewSession   string    `json:"new_session,omitempty"`
	Snap         *Snapshot `json:"snap,omitempty"`
}

type Request struct {
	ID        string  `json:"id"`
	Op        Op      `json:"op"`
	Requester string  `json:"requester"`
	Target    string  `json:"target"`
	Payload   Payload `json:"payload"`
}

type Decision struct {
	ID        string    `json:"id"`
	Op        Op        `json:"op"`
	Requester string    `json:"requester"`
	Target    string    `json:"target"`
	Summary   string    `json:"summary"`
	Outcome   string    `json:"outcome"`
	Reason    string    `json:"reason,omitempty"`
	At        time.Time `json:"at"`
}

type Fact struct{ Key, Value string }

type Snapshot struct {
	Session  string   `json:"session"`
	Creator  string   `json:"creator,omitempty"`
	Message  string   `json:"message"`
	Calendar string   `json:"calendar,omitempty"`
	When     int64    `json:"when,omitempty"`
	Active   []string `json:"active,omitempty"`
	Limits   []string `json:"limits,omitempty"`
	Edited   string   `json:"edited,omitempty"`
	EditedBy string   `json:"edited_by,omitempty"`
	Hash     string   `json:"hash"`
}

func SnapshotOf(r model.Record) *Snapshot {
	s := &Snapshot{
		Session: r.Session, Creator: r.Creator, Message: r.Message, Calendar: r.Calendar, When: r.When,
		Active: r.Units(), Limits: r.Limits(), Edited: r.Edited, EditedBy: r.EditedBy,
	}
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	s.Hash = hex.EncodeToString(sum[:])
	return s
}

func (s *Snapshot) Matches(r model.Record) bool {
	return s != nil && SnapshotOf(r).Hash == s.Hash
}
