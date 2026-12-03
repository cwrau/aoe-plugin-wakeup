package sysx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stubBin(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

const analyzeStub = `
for a in "$@"; do case $a in --iterations=*) n=${a#*=};; --base-time=*) base=${a#*=};; calendar|--no-pager) ;; *) spec=$a;; esac; done
echo "$@" >> "$STUB_LOG"
if [[ $spec == nonsense ]]; then echo "Failed to parse calendar specification" >&2; exit 1; fi
if [[ $spec == "Mon..Fri 10:00" ]]; then
  days=(2026-10-30 2026-11-02 2026-11-03 2026-11-04 2026-11-05 2026-11-06 2026-11-09)
else
  days=(2026-10-30 2026-10-31 2026-11-01 2026-11-02 2026-11-03 2026-11-04 2026-11-05)
fi
for ((i = 0; i < n && i < ${#days[@]}; i++)); do
  if ((i == 0)); then echo "    Next elapse: $(date -d "${days[i]}" '+%a %F') 10:00:00 CET"
  else echo "   Iteration #$((i + 1)): $(date -d "${days[i]}" '+%a %F') 10:00:00 CET"; fi
done
`

func TestCalendarNextParsesAndPassesBaseTime(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("STUB_LOG", log)
	c := Calendar{Bin: filepath.Join(stubBin(t, "systemd-analyze", analyzeStub), "systemd-analyze")}
	after := time.Date(2026, 10, 29, 12, 0, 0, 0, time.Local)
	got, err := c.Next("Mon..Fri 10:00", after)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 30, 10, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	raw, _ := os.ReadFile(log)
	if !strings.Contains(string(raw), "--base-time=") || !strings.Contains(string(raw), "--iterations=1") {
		t.Fatalf("args %q", raw)
	}
}

func TestCalendarNextRejectsInvalid(t *testing.T) {
	t.Setenv("STUB_LOG", filepath.Join(t.TempDir(), "log"))
	c := Calendar{Bin: filepath.Join(stubBin(t, "systemd-analyze", analyzeStub), "systemd-analyze")}
	if _, err := c.Next("nonsense", time.Now()); err == nil {
		t.Fatal("accepted")
	}
}

func TestCalendarIntervalIsShortestGapOverAWeek(t *testing.T) {
	t.Setenv("STUB_LOG", filepath.Join(t.TempDir(), "log"))
	c := Calendar{Bin: filepath.Join(stubBin(t, "systemd-analyze", analyzeStub), "systemd-analyze")}
	got, err := c.Interval("Mon..Fri 10:00")
	if err != nil || got != 24*time.Hour {
		t.Fatalf("weekday interval %v %v: the weekend gap must not win", got, err)
	}
	if _, err := c.Interval("nonsense"); err == nil {
		t.Fatal("accepted")
	}
}

func TestCalendarSpecIsNeverTakenForAnOption(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("STUB_LOG", log)
	c := Calendar{Bin: filepath.Join(stubBin(t, "systemd-analyze", analyzeStub), "systemd-analyze")}
	_, _ = c.Next("--help", time.Now())
	raw, _ := os.ReadFile(log)
	if strings.Contains(string(raw), "\n--help") || !strings.Contains(string(raw), "-- --help") {
		t.Fatalf("spec not protected by --: %q", raw)
	}
}

func TestParseWhen(t *testing.T) {
	p := DateParser{}
	got, err := p.Parse("2026-10-30 14:30")
	if err != nil || !got.Equal(time.Date(2026, 10, 30, 14, 30, 0, 0, time.Local)) {
		t.Fatalf("%v %v", got, err)
	}
	got, err = p.Parse("2026-10-30T14:30:00+02:00")
	if err != nil || got.Unix() != time.Date(2026, 10, 30, 12, 30, 0, 0, time.UTC).Unix() {
		t.Fatalf("rfc3339 %v %v", got, err)
	}
	if _, err := p.Parse("not a date at all"); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := p.Parse(""); err == nil {
		t.Fatal("empty accepted")
	}
	if _, err := p.Parse("--version"); err == nil {
		t.Fatal("option-looking input accepted")
	}
}

func TestParseWhenRelative(t *testing.T) {
	got, err := DateParser{}.Parse("now + 2 hours")
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(got); d < time.Hour+55*time.Minute || d > 2*time.Hour+5*time.Minute {
		t.Fatalf("relative parse off: %v", d)
	}
}

func TestUnitsActiveAndLoaded(t *testing.T) {
	dir := stubBin(t, "systemctl", `
case "$*" in
  *"is-active --quiet -- up.target"*) exit 0 ;;
  *"is-active"*) exit 3 ;;
  *"show -p LoadState --value -- up.target"*) echo loaded ;;
  *"show"*) echo not-found ;;
esac
`)
	u := SystemctlUnits{Bin: filepath.Join(dir, "systemctl")}
	if !u.Active("up.target") || u.Active("down.target") {
		t.Fatal("active wrong")
	}
	if !u.Loaded("up.target") || u.Loaded("missing.target") {
		t.Fatal("loaded wrong")
	}
	if u.Active("--now") || u.Loaded("--now") {
		t.Fatal("option-looking unit name accepted")
	}
	if u.Active("-x.service") || u.Loaded("-x.service") {
		t.Fatal("leading dash accepted")
	}
}

func TestTimersFireCancelAndReplace(t *testing.T) {
	tm := NewTimers()
	var a, b, c atomic.Int32
	tm.Set("a", time.Now().Add(10*time.Millisecond), func() { a.Add(1) })
	tm.Set("b", time.Now().Add(10*time.Millisecond), func() { b.Add(1) })
	tm.Set("c", time.Now().Add(10*time.Millisecond), func() { c.Add(1) })
	tm.Cancel("b")
	tm.Set("c", time.Now().Add(20*time.Millisecond), func() { c.Add(10) })
	time.Sleep(120 * time.Millisecond)
	if a.Load() != 1 || b.Load() != 0 || c.Load() != 10 {
		t.Fatalf("a=%d b=%d c=%d", a.Load(), b.Load(), c.Load())
	}
}

func TestTimersPastTimeFiresImmediately(t *testing.T) {
	tm := NewTimers()
	var n atomic.Int32
	tm.Set("x", time.Now().Add(-time.Hour), func() { n.Add(1) })
	time.Sleep(50 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatal("did not fire")
	}
}

func TestTimersStopAllPreventsFiring(t *testing.T) {
	tm := NewTimers()
	var n atomic.Int32
	tm.Set("x", time.Now().Add(30*time.Millisecond), func() { n.Add(1) })
	tm.StopAll()
	time.Sleep(80 * time.Millisecond)
	if n.Load() != 0 {
		t.Fatal("fired after StopAll")
	}
}

func TestSleepReturnsEarlyOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	Sleep(ctx, time.Minute)
	if time.Since(start) > time.Second {
		t.Fatal("did not return")
	}
}

func timerfdInfos(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var infos []string
	for _, e := range entries {
		target, err := os.Readlink("/proc/self/fd/" + e.Name())
		if err != nil || !strings.Contains(target, "timerfd") {
			continue
		}
		raw, err := os.ReadFile("/proc/self/fdinfo/" + e.Name())
		if err == nil {
			infos = append(infos, string(raw))
		}
	}
	return infos
}

func TestTimersAreWallClockAbsoluteAndCancelOnSet(t *testing.T) {
	tm := NewTimers()
	defer tm.StopAll()
	tm.Set("far", time.Now().Add(time.Hour), func() {})
	infos := timerfdInfos(t)
	if len(infos) != 1 {
		t.Fatalf("want one timerfd, got %d", len(infos))
	}
	if !strings.Contains(infos[0], "clockid: 0") {
		t.Fatalf("not CLOCK_REALTIME:\n%s", infos[0])
	}
	if !strings.Contains(infos[0], "settime flags: 03") {
		t.Fatalf("not absolute+cancel-on-set:\n%s", infos[0])
	}
}

func TestTimersCancelAndStopAllCloseTheirFds(t *testing.T) {
	tm := NewTimers()
	tm.Set("a", time.Now().Add(time.Hour), func() {})
	tm.Set("b", time.Now().Add(time.Hour), func() {})
	tm.Cancel("a")
	tm.StopAll()
	deadline := time.Now().Add(2 * time.Second)
	for len(timerfdInfos(t)) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(timerfdInfos(t)); n != 0 {
		t.Fatalf("%d timerfds leaked", n)
	}
}

func TestTimersReplaceClosesOldFd(t *testing.T) {
	tm := NewTimers()
	defer tm.StopAll()
	for range 5 {
		tm.Set("k", time.Now().Add(time.Hour), func() {})
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(timerfdInfos(t)) != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(timerfdInfos(t)); n != 1 {
		t.Fatalf("%d timerfds for one key", n)
	}
}
