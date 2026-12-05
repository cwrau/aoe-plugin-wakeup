package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/cwrau/aoe-plugin-wakeup/internal/approvals"
	"github.com/cwrau/aoe-plugin-wakeup/internal/board"
	"github.com/cwrau/aoe-plugin-wakeup/internal/engine"
	"github.com/cwrau/aoe-plugin-wakeup/internal/host"
	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
	"github.com/cwrau/aoe-plugin-wakeup/internal/legacy"
	"github.com/cwrau/aoe-plugin-wakeup/internal/mcp"
	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
	"github.com/cwrau/aoe-plugin-wakeup/internal/page"
	"github.com/cwrau/aoe-plugin-wakeup/internal/store"
	"github.com/cwrau/aoe-plugin-wakeup/internal/sysx"
	"github.com/cwrau/aoe-plugin-wakeup/internal/unitwatch"
)

type Options struct {
	Getenv      func(string) string
	Logger      *slog.Logger
	NoUnitWatch bool
	DialBus     func() (*dbus.Conn, error)
}

type App struct {
	conn  *jsonrpc.Conn
	opts  Options
	ready chan struct{}

	eng   *engine.Engine
	appr  *approvals.Service
	board *board.Service
	srv   *mcp.Server
	st    *store.Store
	cal   sysx.Calendar
	paths paths
}

type schedAdapter struct {
	*engine.Engine
	st *store.Store
}

func (s schedAdapter) Get(id string) (model.Record, bool, error) { return s.st.Get(id) }
func (s schedAdapter) List() ([]model.Record, error)             { return s.st.List() }

func wire(conn *jsonrpc.Conn, o Options) *App {
	a := &App{conn: conn, opts: o, ready: make(chan struct{})}
	conn.Handle("mcp.session.servers", func(context.Context, json.RawMessage) (any, error) {
		return mcp.Servers(), nil
	})
	conn.Handle("mcp.servers.list", func(context.Context, json.RawMessage) (any, error) {
		return mcp.Servers(), nil
	})
	conn.Handle("mcp.tools.list", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := a.wait(ctx); err != nil {
			return nil, err
		}
		return a.srv.ListTools(), nil
	})
	conn.Handle("mcp.tools.call", func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := a.wait(ctx); err != nil {
			return nil, err
		}
		var p mcp.CallParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &jsonrpc.RPCError{Code: -32602, Message: "invalid params"}
		}
		res, err := a.srv.CallTool(ctx, p)
		if err != nil {
			return nil, &jsonrpc.RPCError{Code: -32602, Message: err.Error()}
		}
		return res, nil
	})
	conn.Handle("provider.import_legacy", func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := a.wait(ctx); err != nil {
			return nil, err
		}
		var p struct {
			Move bool `json:"move"`
		}
		_ = json.Unmarshal(raw, &p)
		rep := legacy.Import(a.paths.legacyDir, a.st, a.cal, time.Now(), p.Move)
		if err := a.eng.Start(ctx); err != nil {
			return nil, err
		}
		a.board.Poke()
		return rep, nil
	})
	conn.Handle("provider.status", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := a.wait(ctx); err != nil {
			return nil, err
		}
		recs, _ := a.st.List()
		deferred := 0
		for _, r := range recs {
			if r.Deferred {
				deferred++
			}
		}
		return map[string]int{"pending_wakeups": len(recs), "deferred": deferred, "pending_approvals": len(a.appr.Pending())}, nil
	})
	for _, m := range []string{approvals.MethodArm, approvals.MethodDisarm, approvals.MethodApprove, approvals.MethodDeny, approvals.MethodRefresh} {
		conn.OnNotifyOrdered(m, func(p json.RawMessage) {
			select {
			case <-a.ready:
				a.appr.Enqueue(m, p)
			default:
				o.Logger.Warn("dropped an approval action: worker still starting", "method", m)
			}
		})
	}
	for _, m := range []string{board.MethodCancel, board.MethodRefresh} {
		conn.OnNotify(m, func(p json.RawMessage) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if a.wait(ctx) == nil {
				a.board.HandleAction(ctx, m, p)
			}
		})
	}
	return a
}

func (a *App) wait(ctx context.Context) error {
	select {
	case <-a.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return errors.New("worker is still starting")
	}
}

func (a *App) Run(ctx context.Context) {
	o := a.opts
	a.paths = loadSettings(ctx, a.conn.Call, o.Getenv)
	p := a.paths
	a.st = store.New(filepath.Join(p.stateRoot, "records"))
	hostAdapter := host.New(a.conn, host.CommandPusher{Bin: p.notifyCommand, ArtifactBase: p.artifactBase})
	timers := sysx.NewTimers()
	defer timers.StopAll()
	a.cal = sysx.Calendar{}
	dates := sysx.DateParser{}

	hub := page.New(a.conn, o.Logger)
	a.board = board.NewService(board.Config{Page: hub, Host: a.conn, Canceller: cancelFn(func(ctx context.Context, id string) error { return a.eng.Cancel(ctx, id) }), Records: a.st.List, Log: o.Logger})
	a.eng = engine.New(engine.Config{
		Store: a.st, Host: hostAdapter, Units: sysx.SystemctlUnits{}, Calendar: a.cal, Timers: timers,
		Sleep: sysx.Sleep, UsagePath: p.usageFile, Log: o.Logger, OnChange: a.board.Poke,
	})
	sched := schedAdapter{a.eng, a.st}
	a.appr = approvals.NewService(approvals.Config{
		Page: hub, Host: a.conn, Applier: mcp.NewApplier(sched, dates, time.Now, hostAdapter), Messenger: hostAdapter,
		Path: filepath.Join(p.stateRoot, "approvals.json"), Log: o.Logger,
	})
	if err := a.appr.Load(); err != nil {
		o.Logger.Error("cannot load approvals", "error", err)
	}
	a.srv = mcp.New(mcp.Deps{Sched: sched, Approvals: a.appr, Sessions: hostAdapter, Dates: dates, WorkBase: p.workDir})

	if err := a.eng.Start(ctx); err != nil {
		o.Logger.Error("engine start", "error", err)
	}
	close(a.ready)
	a.appr.Start(ctx)
	go a.appr.Run(ctx)
	go a.board.Run(ctx)
	if !o.NoUnitWatch {
		dial := o.DialBus
		if dial == nil {
			dial = unitwatch.DialUserBus
		}
		w := &unitwatch.Watcher{
			Dial:     dial,
			OnActive: func(u string) { go a.eng.OnUnitActive(ctx, u) },
			OnSync:   func() { go a.eng.Resync(ctx) },
			After:    time.After,
		}
		go w.Run(ctx)
	}
	<-ctx.Done()
}

type cancelFn func(ctx context.Context, id string) error

func (f cancelFn) Cancel(ctx context.Context, id string) error { return f(ctx, id) }
