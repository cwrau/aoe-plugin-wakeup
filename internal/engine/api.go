package engine

import (
	"context"
	"log/slog"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
)

type State int

const (
	StateLive State = iota
	StateTrashed
	StateMissing
	StateArchived
)

func (s State) String() string {
	switch s {
	case StateTrashed:
		return "trashed"
	case StateMissing:
		return "missing"
	case StateArchived:
		return "archived"
	default:
		return "live"
	}
}

type Host interface {
	SessionState(ctx context.Context, id string) (State, error)
	Send(ctx context.Context, id, message string) error
	Notify(ctx context.Context, sessionID, title, body string)
}

type Units interface {
	Active(unit string) bool
	Loaded(unit string) bool
}

type Calendar interface {
	Next(spec string, after time.Time) (time.Time, error)
	Interval(spec string) (time.Duration, error)
}

type Timers interface {
	Set(key string, at time.Time, fn func())
	Cancel(key string)
}

type Config struct {
	Store        *store.Store
	Host         Host
	Units        Units
	Calendar     Calendar
	Timers       Timers
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration)
	UsagePath    string
	Log          *slog.Logger
	NotifyAfter  time.Duration
	RetryDelays  []time.Duration
	SendAttempts int
	SendPause    time.Duration
	OnChange     func()
}

type EditSpec struct {
	Message      *string
	Session      *string
	When         *time.Time
	Calendar     *string
	Active       *[]string
	Limits       *[]string
	NoLimits     bool
	NoConditions bool
	By           string
	SyntaxOnly   bool
	Check        Check
}

type Check func(model.Record) error

type NewOnce struct {
	Session    string
	Message    string
	At         time.Time
	Creator    string
	Active     []string
	Limits     []string
	SyntaxOnly bool
}

type NewRecurring struct {
	Session    string
	Message    string
	Calendar   string
	Creator    string
	Active     []string
	Limits     []string
	SyntaxOnly bool
}

type SendError struct{ Kind string }

func (e *SendError) Error() string { return "send failed: " + e.Kind }
