package unitwatch

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	systemdName   = "org.freedesktop.systemd1"
	systemdPath   = "/org/freedesktop/systemd1"
	unitPathBase  = "/org/freedesktop/systemd1/unit"
	unitInterface = "org.freedesktop.systemd1.Unit"
)

type Watcher struct {
	Dial     func() (*dbus.Conn, error)
	OnActive func(unit string)
	OnSync   func()
	After    func(d time.Duration) <-chan time.Time
}

func DialUserBus() (*dbus.Conn, error) {
	addr := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if addr == "" {
		runtime := os.Getenv("XDG_RUNTIME_DIR")
		if runtime == "" {
			return nil, errors.New("no user bus: neither DBUS_SESSION_BUS_ADDRESS nor XDG_RUNTIME_DIR is set")
		}
		addr = "unix:path=" + runtime + "/bus"
	}
	return dbus.Connect(addr)
}

func unitFromPath(p dbus.ObjectPath) string {
	name := string(p)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '_' && i+2 < len(name) {
			if v, err := strconv.ParseUint(name[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

func backoff(attempt int) time.Duration {
	return min(30*time.Second, time.Second<<min(attempt-1, 5))
}

func (w *Watcher) Run(ctx context.Context) {
	attempt := 0
	for ctx.Err() == nil {
		if w.follow(ctx) {
			attempt = 1
		} else {
			attempt++
		}
		select {
		case <-ctx.Done():
			return
		case <-w.After(backoff(attempt)):
		}
	}
}

func (w *Watcher) follow(ctx context.Context) bool {
	conn, err := w.Dial()
	if err != nil {
		return false
	}
	defer conn.Close()

	if err := conn.AddMatchSignal(
		dbus.WithMatchSender(systemdName),
		dbus.WithMatchPathNamespace(unitPathBase),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
	); err != nil {
		return false
	}
	signals := make(chan *dbus.Signal, 256)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)

	call := conn.Object(systemdName, systemdPath).CallWithContext(ctx, systemdName+".Manager.Subscribe", 0)
	if call.Err != nil {
		return false
	}
	w.OnSync()

	closed := make(chan struct{})
	go func() {
		<-conn.Context().Done()
		close(closed)
	}()
	for {
		select {
		case <-ctx.Done():
			return true
		case <-closed:
			return true
		case sig, ok := <-signals:
			if !ok {
				return true
			}
			w.handle(sig)
		}
	}
}

func (w *Watcher) handle(sig *dbus.Signal) {
	if sig.Name != "org.freedesktop.DBus.Properties.PropertiesChanged" || len(sig.Body) < 2 {
		return
	}
	iface, _ := sig.Body[0].(string)
	if iface != unitInterface {
		return
	}
	changed, _ := sig.Body[1].(map[string]dbus.Variant)
	state, ok := changed["ActiveState"]
	if !ok {
		return
	}
	if s, _ := state.Value().(string); s == "active" {
		if unit := unitFromPath(sig.Path); unit != "" {
			w.OnActive(unit)
		}
	}
}
