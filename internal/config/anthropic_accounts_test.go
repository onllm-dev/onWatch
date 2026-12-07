package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Profile accounts alone (ANTHROPIC_TOKEN_<NAME> or anthropic-profiles files,
// no ANTHROPIC_TOKEN and no local Claude Code) configure Anthropic.
func TestAnthropicProfileAccountsAloneConfigureAnthropic(t *testing.T) {
	c := &Config{AnthropicHasAccounts: true}
	if !c.HasProvider("anthropic") {
		t.Fatal("HasProvider(anthropic) = false with profile accounts")
	}
	if !slices.Contains(c.AvailableProviders(), "anthropic") {
		t.Fatalf("AvailableProviders() = %v, want anthropic", c.AvailableProviders())
	}
	c.SyntheticAPIKey = "syn_x"
	if !c.HasMultipleProviders() {
		t.Fatal("HasMultipleProviders() = false with profile accounts and Synthetic")
	}
}

// ANTHROPIC_CONFIG_DIRS lists extra Claude config dirs, separated like PATH or
// by commas, with ~ expanded.
func TestParseAnthropicConfigDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	raw := "~/.claude-work, /opt/claude-b" + string(os.PathListSeparator) + " ," + string(os.PathListSeparator) + "~"
	got := parseAnthropicConfigDirs(raw)
	want := []string{filepath.Join(home, ".claude-work"), filepath.Clean("/opt/claude-b"), home}
	if !slices.Equal(got, want) {
		t.Fatalf("dirs = %v, want %v", got, want)
	}
	if parseAnthropicConfigDirs("") != nil {
		t.Fatal("empty value should give no dirs")
	}
}
