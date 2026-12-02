package main

import (
	"encoding/json"

	"github.com/onllm-dev/onwatch/v2/internal/config"
)

// settingGetter is the part of the store providerToggleOn reads.
type settingGetter interface {
	GetSetting(key string) (string, error)
}

// providerToggleOn reports whether an "on"/"off" provider setting is on. The
// dashboard stores it in provider_settings as {provider: {field: "on"}}; a
// missing, empty or unreadable value falls back to the env default.
func providerToggleOn(db settingGetter, provider, field string, fallback bool) bool {
	v, err := db.GetSetting("provider_settings")
	if err != nil || v == "" {
		return fallback
	}
	var ps map[string]map[string]interface{}
	if json.Unmarshal([]byte(v), &ps) != nil {
		return fallback
	}
	if setting, ok := ps[provider][field].(string); ok && setting != "" {
		return setting == "on"
	}
	return fallback
}

// anthropicAutoStartCheck is the Anthropic auto quota-starter's enablement
// check: the dashboard toggle, else ANTHROPIC_AUTO_START_5H. The .env fallback
// is read under the config lock on every call, because a provider reload can
// replace it while the daemon runs.
func anthropicAutoStartCheck(cfg *config.Config, db settingGetter) func() bool {
	return func() bool {
		cfg.ReadLock()
		fallback := cfg.AnthropicAutoStart5h
		cfg.ReadUnlock()
		return providerToggleOn(db, "anthropic", "auto_start_5h", fallback)
	}
}

// codexAutoStartCheck is the Codex auto quota-starter's enablement check for
// one quota window, with CODEX_AUTO_START_5H/7D as the fallbacks. Any other
// quota is never started.
func codexAutoStartCheck(cfg *config.Config, db settingGetter) func(quotaName string) bool {
	return func(quotaName string) bool {
		cfg.ReadLock()
		auto5h, auto7d := cfg.CodexAutoStart5h, cfg.CodexAutoStart7d
		cfg.ReadUnlock()
		switch quotaName {
		case "five_hour":
			return providerToggleOn(db, "codex", "auto_start_5h", auto5h)
		case "seven_day":
			return providerToggleOn(db, "codex", "auto_start_7d", auto7d)
		default:
			return false
		}
	}
}
