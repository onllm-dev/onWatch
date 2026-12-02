package main

import (
	"errors"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/config"
)

type fakeSettings struct {
	value string
	err   error
}

func (f fakeSettings) GetSetting(string) (string, error) { return f.value, f.err }

func TestProviderToggleOn(t *testing.T) {
	cases := []struct {
		name     string
		db       fakeSettings
		fallback bool
		want     bool
	}{
		{"on", fakeSettings{value: `{"anthropic":{"auto_start_5h":"on"}}`}, false, true},
		{"off overrides env on", fakeSettings{value: `{"anthropic":{"auto_start_5h":"off"}}`}, true, false},
		{"missing field uses env", fakeSettings{value: `{"anthropic":{"source":"auto"}}`}, true, true},
		{"missing provider uses env", fakeSettings{value: `{"codex":{"auto_start_5h":"on"}}`}, false, false},
		{"empty value uses env", fakeSettings{value: `{"anthropic":{"auto_start_5h":""}}`}, true, true},
		{"no settings", fakeSettings{}, false, false},
		{"read error", fakeSettings{err: errors.New("db closed")}, true, true},
		{"bad json", fakeSettings{value: `{`}, true, true},
		{"non-string value", fakeSettings{value: `{"anthropic":{"auto_start_5h":true}}`}, false, false},
	}
	for _, tc := range cases {
		if got := providerToggleOn(tc.db, "anthropic", "auto_start_5h", tc.fallback); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The daemon's Anthropic auto-start check reads the dashboard toggle first
// and the ANTHROPIC_AUTO_START_5H fallback from the live config, so a reload
// that changes the fallback applies without a restart.
func TestAnthropicAutoStartCheck(t *testing.T) {
	cfg := &config.Config{AnthropicAutoStart5h: true}
	if !anthropicAutoStartCheck(cfg, fakeSettings{})() {
		t.Fatal("env fallback on: check is off")
	}
	if anthropicAutoStartCheck(cfg, fakeSettings{value: `{"anthropic":{"auto_start_5h":"off"}}`})() {
		t.Fatal("dashboard toggle off: check is on")
	}
	check := anthropicAutoStartCheck(cfg, fakeSettings{})
	cfg.WithWrite(func() { cfg.AnthropicAutoStart5h = false })
	if check() {
		t.Fatal("fallback switched off by a reload: check is still on")
	}
	if !anthropicAutoStartCheck(cfg, fakeSettings{value: `{"anthropic":{"auto_start_5h":"on"}}`})() {
		t.Fatal("dashboard toggle on: check is off")
	}
}

// The Codex check maps each quota to its own toggle and refuses any other.
func TestCodexAutoStartCheck(t *testing.T) {
	cfg := &config.Config{CodexAutoStart5h: true, CodexAutoStart7d: false}
	check := codexAutoStartCheck(cfg, fakeSettings{})
	if !check("five_hour") || check("seven_day") || check("monthly") {
		t.Fatal("env fallbacks not applied per quota")
	}
	check = codexAutoStartCheck(cfg, fakeSettings{value: `{"codex":{"auto_start_5h":"off","auto_start_7d":"on"}}`})
	if check("five_hour") || !check("seven_day") {
		t.Fatal("dashboard toggles not applied per quota")
	}
}
