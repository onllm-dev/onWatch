package agent

import (
	"log/slog"
	"os"
	"path/filepath"
)

// Claude logins kept apart with CLAUDE_CONFIG_DIR (for example
// `alias claude-work='CLAUDE_CONFIG_DIR=~/.claude-work claude'`) live in their
// own config dir. Without a profile manager that copies ~/.claude/settings.json
// into each dir, such a dir has no onWatch statusline hook, and onWatch only
// learns a dir from that hook's samples. ANTHROPIC_CONFIG_DIRS names these
// dirs: each gets the hook, and is known up front so the read-only login
// poller covers it. Their tokens stay read-only, as for any other login.

// ValidAnthropicConfigDirs keeps the configured dirs that are absolute,
// existing directories other than ~/.claude, canonical and without duplicates.
func ValidAnthropicConfigDirs(dirs []string, logger *slog.Logger) []string {
	if logger == nil {
		logger = slog.Default()
	}
	var defaultDir string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		defaultDir = canonicalDir(filepath.Join(home, ".claude"))
	}
	seen := map[string]bool{}
	var out []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) {
			logger.Warn("Ignoring ANTHROPIC_CONFIG_DIRS entry that is not an absolute path", "dir", dir)
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			logger.Warn("Ignoring ANTHROPIC_CONFIG_DIRS entry that is not a directory", "dir", dir)
			continue
		}
		dir = canonicalDir(dir)
		if dir == defaultDir || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	return out
}

// RegisterAnthropicConfigDirs records each configured dir's login, so it is
// tracked (and polled read-only) before any session in it has reported.
func RegisterAnthropicConfigDirs(r *AnthropicAccountRouter, dirs []string, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	for _, dir := range dirs {
		id, isDefault, err := r.ResolveDir(dir)
		if err != nil {
			logger.Warn("Could not read the Claude login in a configured config dir", "dir", dir, "error", err)
			continue
		}
		logger.Info("Claude config dir configured", "dir", dir, "account", id, "same_as_default", isDefault)
	}
}
