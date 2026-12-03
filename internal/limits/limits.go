package limits

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const StaleAfter = 30 * time.Minute

var exprPattern = regexp.MustCompile(`^(session|weekly)(>=|<=|>|<)([0-9]+(?:\.[0-9]+)?)(?:@([A-Za-z0-9._-]+))?$`)

type Outcome int

const (
	Holds Outcome = iota
	NotMet
	Unchecked
)

func load(path string, now time.Time) (map[string]any, string) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "usage data missing"
	}
	if now.Sub(info.ModTime()) > StaleAfter {
		return nil, fmt.Sprintf("usage data older than %d min", int(StaleAfter/time.Minute))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "usage data unreadable"
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil || doc == nil {
		return nil, "usage data unreadable"
	}
	return doc, ""
}

func accountNames(doc map[string]any) []string {
	var names []string
	accounts, _ := doc["accounts"].([]any)
	for _, a := range accounts {
		if m, ok := a.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				names = append(names, n)
			}
		}
	}
	return names
}

func figure(doc map[string]any, account, key string) (float64, bool) {
	scope := doc
	if account != "" {
		scope = nil
		accounts, _ := doc["accounts"].([]any)
		for _, a := range accounts {
			if m, ok := a.(map[string]any); ok && m["name"] == account {
				scope = m
				break
			}
		}
	}
	v, ok := scope[key].(float64)
	return v, ok
}

func compare(v float64, op string, t float64) bool {
	switch op {
	case ">":
		return v > t
	case ">=":
		return v >= t
	case "<":
		return v < t
	default:
		return v <= t
	}
}

func Evaluate(exprs []string, usagePath string, now time.Time) (Outcome, string) {
	if len(exprs) == 0 {
		return Holds, ""
	}
	doc, why := load(usagePath, now)
	if why != "" {
		return Unchecked, "limit filter unchecked: " + why
	}
	var failed, unknown []string
	for _, expr := range exprs {
		m := exprPattern.FindStringSubmatch(expr)
		if m == nil {
			unknown = append(unknown, "bad expression "+expr)
			continue
		}
		window, op, want, account := m[1], m[2], m[3], m[4]
		if account != "" && !contains(accountNames(doc), account) {
			unknown = append(unknown, fmt.Sprintf("account %s not in usage data", account))
			continue
		}
		key := "limitUsed"
		if window == "weekly" {
			key = "weeklyLimitUsed"
		}
		value, ok := figure(doc, account, key)
		if !ok {
			label := "no " + window + " figure"
			if account != "" {
				label += " for " + account
			}
			unknown = append(unknown, label)
			continue
		}
		target, _ := strconv.ParseFloat(want, 64)
		if !compare(value, op, target) {
			failed = append(failed, fmt.Sprintf("%s (now %s%%)", expr, strconv.FormatFloat(value, 'f', -1, 64)))
		}
	}
	if len(failed) > 0 {
		return NotMet, strings.Join(failed, "; ")
	}
	if len(unknown) > 0 {
		return Unchecked, "limit filter unchecked: " + strings.Join(unknown, "; ")
	}
	return Holds, ""
}

func Validate(expr, usagePath string) error {
	m := exprPattern.FindStringSubmatch(expr)
	if m == nil {
		return fmt.Errorf("bad limit %q: expected WINDOW OP PERCENT[@ACCOUNT], e.g. weekly>90, session<95, weekly>90@claude (WINDOW session|weekly, OP > >= < <=)", expr)
	}
	account := m[4]
	if account == "" {
		return nil
	}
	data, err := os.ReadFile(usagePath)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil
	}
	names := accountNames(doc)
	if !contains(names, account) {
		return fmt.Errorf("unknown account %q in limit %q; usage data has: %s", account, expr, strings.Join(names, ", "))
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
