package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func answer(values map[string]any, fail ...string) callFunc {
	return func(_ context.Context, method string, params any) (json.RawMessage, error) {
		key := params.(map[string]any)["key"].(string)
		for _, f := range fail {
			if f == key {
				return nil, errors.New("boom")
			}
		}
		v, ok := values[key]
		if !ok {
			return json.RawMessage(`{"value":null}`), nil
		}
		b, _ := json.Marshal(map[string]any{"value": v})
		return b, nil
	}
}

func TestDefaultsFollowXDGState(t *testing.T) {
	s := loadSettings(context.Background(), answer(nil), env(map[string]string{"XDG_STATE_HOME": "/st", "XDG_CONFIG_HOME": "/cfg"}))
	want := paths{
		stateRoot: "/st/aoe-plugin-wakeup", usageFile: "/st/agent-limit/usage.json", legacyDir: "/st/aoe-wakeup",
		workDir: "/st/aoe-wakeup/work", notifyCommand: "agent-notification", artifactBase: "/cfg/agent-of-empires/artifacts",
	}
	if s != want {
		t.Fatalf("%+v\nwant %+v", s, want)
	}
}

func TestDefaultsFallBackToHome(t *testing.T) {
	s := loadSettings(context.Background(), answer(nil), env(map[string]string{"HOME": "/home/x"}))
	if s.stateRoot != "/home/x/.local/state/aoe-plugin-wakeup" || s.artifactBase != "/home/x/.config/agent-of-empires/artifacts" {
		t.Fatalf("%+v", s)
	}
}

func TestSettingsOverrideDefaults(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "x")
	s := loadSettings(context.Background(), answer(map[string]any{"notify_command": "mypush", "usage_file": abs, "legacy_dir": abs + "/l", "work_dir": abs + "/w"}),
		env(map[string]string{"HOME": "/h"}))
	if s.notifyCommand != "mypush" || s.usageFile != abs || s.legacyDir != abs+"/l" || s.workDir != abs+"/w" {
		t.Fatalf("%+v", s)
	}
}

func TestEmptyNotifyCommandDisablesPush(t *testing.T) {
	s := loadSettings(context.Background(), answer(map[string]any{"notify_command": ""}), env(map[string]string{"HOME": "/h"}))
	if s.notifyCommand != "" {
		t.Fatalf("%q", s.notifyCommand)
	}
}

func TestRelativePathSettingsAreIgnored(t *testing.T) {
	s := loadSettings(context.Background(), answer(map[string]any{"usage_file": "relative/usage.json", "work_dir": "../escape", "legacy_dir": "x"}), env(map[string]string{"HOME": "/h"}))
	if s.usageFile != "/h/.local/state/agent-limit/usage.json" || s.workDir != "/h/.local/state/aoe-wakeup/work" || s.legacyDir != "/h/.local/state/aoe-wakeup" {
		t.Fatalf("%+v", s)
	}
}

func TestFailingConfigGetFallsBackToDefaults(t *testing.T) {
	s := loadSettings(context.Background(), answer(map[string]any{"notify_command": "x"}, "notify_command", "usage_file"), env(map[string]string{"HOME": "/h"}))
	if s.notifyCommand != "agent-notification" || s.usageFile != "/h/.local/state/agent-limit/usage.json" {
		t.Fatalf("%+v", s)
	}
}
