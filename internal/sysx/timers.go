package sysx

import (
	"errors"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

type Timers struct {
	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	file *os.File
	at   time.Time
}

func NewTimers() *Timers { return &Timers{entries: map[string]*entry{}} }

func wallTarget(at time.Time) unix.Timespec {
	if at.Unix() <= 0 {
		at = time.Unix(1, 0)
	}
	return unix.NsecToTimespec(at.UnixNano())
}

func armFd(file *os.File, at time.Time) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	spec := [2]unix.Timespec{{}, wallTarget(at)}
	var serr error
	if err := conn.Control(func(fd uintptr) {
		_, _, errno := unix.Syscall6(unix.SYS_TIMERFD_SETTIME, fd,
			uintptr(unix.TFD_TIMER_ABSTIME|unix.TFD_TIMER_CANCEL_ON_SET),
			uintptr(unsafe.Pointer(&spec[0])), 0, 0, 0)
		if errno != 0 {
			serr = errno
		}
	}); err != nil {
		return err
	}
	return serr
}

func newWallTimerFile(at time.Time) (*os.File, error) {
	fd, _, errno := unix.Syscall(unix.SYS_TIMERFD_CREATE, unix.CLOCK_REALTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC, 0)
	if errno != 0 {
		return nil, errno
	}
	file := os.NewFile(fd, "wakeup-timerfd")
	if err := armFd(file, at); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (t *Timers) Set(key string, at time.Time, fn func()) {
	file, err := newWallTimerFile(at)
	if err != nil {
		time.AfterFunc(max(0, time.Until(at)), fn)
		return
	}
	e := &entry{file: file, at: at}
	t.mu.Lock()
	if old := t.entries[key]; old != nil {
		old.file.Close()
	}
	t.entries[key] = e
	t.mu.Unlock()
	go t.wait(key, e, fn)
}

func (t *Timers) wait(key string, e *entry, fn func()) {
	var buf [8]byte
	for {
		_, err := e.file.Read(buf[:])
		switch {
		case err == nil:
			t.mu.Lock()
			current := t.entries[key] == e
			if current {
				delete(t.entries, key)
			}
			t.mu.Unlock()
			e.file.Close()
			if current {
				fn()
			}
			return
		case errors.Is(err, syscall.ECANCELED):
			if armFd(e.file, e.at) != nil {
				return
			}
		case errors.Is(err, syscall.EAGAIN):
		default:
			return
		}
	}
}

func (t *Timers) Cancel(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if old := t.entries[key]; old != nil {
		old.file.Close()
		delete(t.entries, key)
	}
}

func (t *Timers) StopAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, old := range t.entries {
		old.file.Close()
		delete(t.entries, k)
	}
}
