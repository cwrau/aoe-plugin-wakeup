package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"time"
)

type callFunc func(ctx context.Context, method string, params any) (json.RawMessage, error)

type paths struct {
	stateRoot     string
	usageFile     string
	legacyDir     string
	workDir       string
	notifyCommand string
	artifactBase  string
}

func stateHome(getenv func(string) string) string {
	if v := getenv("XDG_STATE_HOME"); v != "" {
		return v
	}
	return filepath.Join(getenv("HOME"), ".local", "state")
}

func configHome(getenv func(string) string) string {
	if v := getenv("XDG_CONFIG_HOME"); v != "" {
		return v
	}
	return filepath.Join(getenv("HOME"), ".config")
}

func readString(ctx context.Context, call callFunc, key string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	raw, err := call(ctx, "config.get", map[string]any{"key": key})
	if err != nil {
		slog.Warn("cannot read setting, using the default", "key", key, "error", err)
		return "", false
	}
	var reply struct {
		Value *string `json:"value"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Value == nil {
		return "", false
	}
	return *reply.Value, true
}

func loadSettings(ctx context.Context, call callFunc, getenv func(string) string) paths {
	state := stateHome(getenv)
	p := paths{
		stateRoot:     filepath.Join(state, "aoe-plugin-wakeup"),
		usageFile:     filepath.Join(state, "agent-limit", "usage.json"),
		legacyDir:     filepath.Join(state, "aoe-wakeup"),
		workDir:       filepath.Join(state, "aoe-wakeup", "work"),
		notifyCommand: "agent-notification",
		artifactBase:  filepath.Join(configHome(getenv), "agent-of-empires", "artifacts"),
	}
	override := func(key string, dst *string) {
		v, ok := readString(ctx, call, key)
		if !ok {
			return
		}
		if v != "" && !filepath.IsAbs(v) {
			slog.Warn("ignoring a relative path setting", "key", key)
			return
		}
		if v != "" {
			*dst = filepath.Clean(v)
		}
	}
	override("usage_file", &p.usageFile)
	override("legacy_dir", &p.legacyDir)
	override("work_dir", &p.workDir)
	if v, ok := readString(ctx, call, "notify_command"); ok {
		p.notifyCommand = v
	}
	return p
}
