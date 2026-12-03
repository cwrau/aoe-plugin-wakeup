package main

import (
	"os"
	"strings"
	"testing"
)

func TestManifestRegistersOnePageForWakeupsAndApprovals(t *testing.T) {
	raw, err := os.ReadFile("../../aoe-plugin.toml")
	if err != nil {
		t.Fatal(err)
	}
	toml := string(raw)
	if n := strings.Count(toml, `slot = "page"`); n != 1 {
		t.Fatalf("%d pages registered", n)
	}
	for _, want := range []string{`id = "wakeups"`, `entry = "pages/wakeups.html"`, "deep_link = true"} {
		if !strings.Contains(toml, want) {
			t.Errorf("manifest lacks %s", want)
		}
	}
	if strings.Contains(toml, "approvals.html") {
		t.Error("the approvals page is still registered")
	}
	if _, err := os.Stat("../../pages/approvals.html"); err == nil {
		t.Error("pages/approvals.html still exists")
	}
}
