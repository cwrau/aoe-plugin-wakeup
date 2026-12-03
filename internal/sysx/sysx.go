package sysx

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

type Calendar struct{ Bin string }

func (c Calendar) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "systemd-analyze"
}

var elapseLine = regexp.MustCompile(`^\s*(?:Next elapse|Iteration #\d+): (?:\S+ )?(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`)

func (c Calendar) elapses(spec string, n int, base time.Time) ([]time.Time, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("empty calendar spec")
	}
	args := []string{"calendar", "--iterations=" + strconv.Itoa(n)}
	if !base.IsZero() {
		args = append(args, "--base-time="+base.Format("2006-01-02 15:04:05"))
	}
	args = append(args, "--", spec)
	out, err := exec.Command(c.bin(), args...).Output()
	if err != nil {
		return nil, fmt.Errorf("invalid or never-matching OnCalendar spec: %s", spec)
	}
	var times []time.Time
	for _, line := range strings.Split(string(out), "\n") {
		m := elapseLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		t, perr := time.ParseInLocation("2006-01-02 15:04:05", m[1], time.Local)
		if perr != nil {
			return nil, perr
		}
		times = append(times, t)
	}
	if len(times) == 0 {
		return nil, fmt.Errorf("invalid or never-matching OnCalendar spec: %s", spec)
	}
	return times, nil
}

func (c Calendar) Next(spec string, after time.Time) (time.Time, error) {
	times, err := c.elapses(spec, 1, after)
	if err != nil {
		return time.Time{}, err
	}
	return times[0], nil
}

func (c Calendar) Interval(spec string) (time.Duration, error) {
	times, err := c.elapses(spec, 7, time.Time{})
	if err != nil {
		return 0, err
	}
	var shortest time.Duration
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if shortest == 0 || gap < shortest {
			shortest = gap
		}
	}
	return shortest, nil
}

type DateParser struct{ Bin string }

func (d DateParser) Parse(input string) (time.Time, error) {
	input = strings.TrimSpace(input)
	if input == "" || strings.HasPrefix(input, "-") {
		return time.Time{}, fmt.Errorf("cannot understand WHEN %q", input)
	}
	bin := d.Bin
	if bin == "" {
		bin = "date"
	}
	out, err := exec.Command(bin, "-d", input, "+%s").Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("cannot understand WHEN %q (anything `date -d` accepts, e.g. \"tomorrow 09:00\", \"2026-10-06 14:30\", \"now + 2 hours\")", input)
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(secs, 0), nil
}

type SystemctlUnits struct{ Bin string }

func (u SystemctlUnits) bin() string {
	if u.Bin != "" {
		return u.Bin
	}
	return "systemctl"
}

func (u SystemctlUnits) Active(unit string) bool {
	if !model.ValidUnit(unit) {
		return false
	}
	return exec.Command(u.bin(), "--user", "is-active", "--quiet", "--", unit).Run() == nil
}

func (u SystemctlUnits) Loaded(unit string) bool {
	if !model.ValidUnit(unit) {
		return false
	}
	out, err := exec.Command(u.bin(), "--user", "show", "-p", "LoadState", "--value", "--", unit).Output()
	return err == nil && strings.TrimSpace(string(out)) == "loaded"
}

func Sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
