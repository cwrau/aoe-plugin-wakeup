package unitwatch

import (
	"bufio"
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestUnitFromPath(t *testing.T) {
	cases := map[string]string{
		"/org/freedesktop/systemd1/unit/work_2etarget":           "work.target",
		"/org/freedesktop/systemd1/unit/aoe_2dwakeup_40x_2eserv": "aoe-wakeup@x.serv",
		"/org/freedesktop/systemd1/unit/plain":                   "plain",
		"/org/freedesktop/systemd1/unit/bad_zz":                  "bad_zz",
	}
	for path, want := range cases {
		if got := unitFromPath(dbus.ObjectPath(path)); got != want {
			t.Errorf("%s -> %q, want %q", path, got, want)
		}
	}
}

func privateBus(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("no dbus-daemon: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(addr)
}

type manager struct {
	mu         sync.Mutex
	subscribed int
}

func (m *manager) Subscribe() *dbus.Error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribed++
	return nil
}

func (m *manager) count() int { m.mu.Lock(); defer m.mu.Unlock(); return m.subscribed }

func fakeSystemd(t *testing.T, addr string) (*dbus.Conn, *manager) {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	m := &manager{}
	if err := conn.Export(m, "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager"); err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestName("org.freedesktop.systemd1", dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("name: %v %v", reply, err)
	}
	return conn, m
}

func emit(t *testing.T, conn *dbus.Conn, unit, state string) {
	t.Helper()
	path := dbus.ObjectPath("/org/freedesktop/systemd1/unit/" + escape(unit))
	err := conn.Emit(path, "org.freedesktop.DBus.Properties.PropertiesChanged",
		"org.freedesktop.systemd1.Unit", map[string]dbus.Variant{"ActiveState": dbus.MakeVariant(state)}, []string{})
	if err != nil {
		t.Fatal(err)
	}
}

func escape(unit string) string {
	var b strings.Builder
	for _, c := range []byte(unit) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteByte(c)
		} else {
			b.WriteString("_" + strings.ToLower(string("0123456789abcdef"[c>>4])) + string("0123456789abcdef"[c&15]))
		}
	}
	return b.String()
}

func TestWatcherReportsOnlyUnitsBecomingActive(t *testing.T) {
	addr := privateBus(t)
	srv, mgr := fakeSystemd(t, addr)

	var mu sync.Mutex
	var active []string
	syncs := 0
	w := &Watcher{
		Dial:     func() (*dbus.Conn, error) { return dbus.Connect(addr) },
		OnActive: func(u string) { mu.Lock(); active = append(active, u); mu.Unlock() },
		OnSync:   func() { mu.Lock(); syncs++; mu.Unlock() },
		After:    time.After,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return syncs == 1 && mgr.count() >= 1 })
	emit(t, srv, "work.target", "activating")
	emit(t, srv, "work.target", "inactive")
	emit(t, srv, "other.target", "active")
	emit(t, srv, "work.target", "active")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(active) >= 2 })
	mu.Lock()
	defer mu.Unlock()
	if len(active) != 2 || active[0] != "other.target" || active[1] != "work.target" {
		t.Fatalf("active events %v", active)
	}
}

func TestWatcherIgnoresNonUnitInterfaceChanges(t *testing.T) {
	addr := privateBus(t)
	srv, _ := fakeSystemd(t, addr)
	var mu sync.Mutex
	var active []string
	synced := make(chan struct{}, 1)
	w := &Watcher{
		Dial:     func() (*dbus.Conn, error) { return dbus.Connect(addr) },
		OnActive: func(u string) { mu.Lock(); active = append(active, u); mu.Unlock() },
		OnSync:   func() { synced <- struct{}{} },
		After:    time.After,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	<-synced
	err := srv.Emit("/org/freedesktop/systemd1/unit/x_2etarget", "org.freedesktop.DBus.Properties.PropertiesChanged",
		"org.freedesktop.systemd1.Service", map[string]dbus.Variant{"ActiveState": dbus.MakeVariant("active")}, []string{})
	if err != nil {
		t.Fatal(err)
	}
	emit(t, srv, "marker.target", "active")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(active) >= 1 })
	mu.Lock()
	defer mu.Unlock()
	if len(active) != 1 || active[0] != "marker.target" {
		t.Fatalf("active %v", active)
	}
}

func TestWatcherRetriesDialAndResyncsAfterReconnect(t *testing.T) {
	addr := privateBus(t)
	_, _ = fakeSystemd(t, addr)
	attempts := 0
	var mu sync.Mutex
	syncs := 0
	w := &Watcher{
		Dial: func() (*dbus.Conn, error) {
			mu.Lock()
			attempts++
			n := attempts
			mu.Unlock()
			if n < 3 {
				return nil, context.DeadlineExceeded
			}
			return dbus.Connect(addr)
		},
		OnActive: func(string) {},
		OnSync:   func() { mu.Lock(); syncs++; mu.Unlock() },
		After:    func(time.Duration) <-chan time.Time { return time.After(5 * time.Millisecond) },
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return syncs == 1 })
	mu.Lock()
	defer mu.Unlock()
	if attempts != 3 {
		t.Fatalf("attempts %d", attempts)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}
