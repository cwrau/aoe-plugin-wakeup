package model

import (
	"fmt"
	"strings"
	"time"
)

type Conditions struct {
	Active []string `json:"active,omitempty"`
	Limits []string `json:"limits,omitempty"`
}

func (c *Conditions) Empty() bool {
	return c == nil || (len(c.Active) == 0 && len(c.Limits) == 0)
}

type Record struct {
	ID        string      `json:"id"`
	Session   string      `json:"session"`
	Message   string      `json:"message"`
	Created   string      `json:"created"`
	Creator   string      `json:"creator,omitempty"`
	Calendar  string      `json:"calendar,omitempty"`
	When      int64       `json:"when,omitempty"`
	NextDue   int64       `json:"next_due,omitempty"`
	Condition *Conditions `json:"conditions,omitempty"`

	Runs         int    `json:"runs,omitempty"`
	LastFired    string `json:"last_fired,omitempty"`
	Absorbed     int    `json:"absorbed,omitempty"`
	Coalesced    int    `json:"coalesced,omitempty"`
	LimitSkipped int    `json:"limit_skipped,omitempty"`

	Deferred         bool   `json:"deferred,omitempty"`
	DeferredSince    string `json:"deferred_since,omitempty"`
	Retries          int    `json:"retries,omitempty"`
	Notified         bool   `json:"notified,omitempty"`
	LastCatchupEpoch int64  `json:"last_catchup_epoch,omitempty"`
	Edited           string `json:"edited,omitempty"`
	EditedBy         string `json:"edited_by,omitempty"`

	Status   string `json:"status,omitempty"`
	Finished string `json:"finished,omitempty"`
}

func (r Record) Recurring() bool { return r.Calendar != "" }

func (r Record) Units() []string {
	if r.Condition == nil {
		return nil
	}
	return r.Condition.Active
}

func (r Record) Limits() []string {
	if r.Condition == nil {
		return nil
	}
	return r.Condition.Limits
}

func (r Record) Due() time.Time {
	if r.Recurring() {
		return time.Unix(r.NextDue, 0)
	}
	return time.Unix(r.When, 0)
}

func (r Record) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: wakes %s ", r.ID, r.Session)
	if r.Recurring() {
		fmt.Fprintf(&b, "every %q", r.Calendar)
	} else {
		fmt.Fprintf(&b, "once at %s", time.Unix(r.When, 0).Format("2006-01-02 15:04:05 MST"))
	}
	if u := r.Units(); len(u) > 0 {
		fmt.Fprintf(&b, ", only while active: %s", strings.Join(u, " "))
	}
	if l := r.Limits(); len(l) > 0 {
		fmt.Fprintf(&b, ", only if limits: %s", strings.Join(l, " "))
	}
	if r.Deferred {
		fmt.Fprintf(&b, ", DEFERRED since %s", r.DeferredSince)
	}
	fmt.Fprintf(&b, ": %s", r.Message)
	return b.String()
}
