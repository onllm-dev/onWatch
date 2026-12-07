package config

import (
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
