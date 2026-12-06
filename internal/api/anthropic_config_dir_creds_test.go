package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const configDirCredsJSON = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-profile","refreshToken":"sk-ant-ort01-profile","expiresAt":4102444800000}}`

func TestAnthropicConfigDirKeychainService(t *testing.T) {
	// Vector: printf '%s' <dir> | shasum -a 256 | cut -c1-8
	got := AnthropicConfigDirKeychainService("/Users/ann/Library/Application Support/orca/claude-profiles/p1/home")
	if got != "Claude Code-credentials-aadc52fb" {
		t.Errorf("service = %q", got)
	}
}

func TestReadAnthropicConfigDirCredentialsFromFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadAnthropicConfigDirCredentials(dir); !errors.Is(err, ErrAnthropicConfigDirNoCredentials) {
		t.Fatalf("empty dir: err = %v, want ErrAnthropicConfigDirNoCredentials", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(configDirCredsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := ReadAnthropicConfigDirCredentials(dir)
	if err != nil || creds == nil || creds.AccessToken != "sk-ant-oat01-profile" {
		t.Fatalf("creds = %+v, %v", creds, err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if string(before) != configDirCredsJSON {
		t.Error("reading changed the credentials file")
	}
	if _, err := ReadAnthropicConfigDirCredentials("relative/dir"); err == nil {
		t.Error("a relative dir must be refused")
	}
}

func TestReadAnthropicConfigDirCredentialsRefusesRealHomeInTestMode(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home dir")
	}
	captureRealHomes()
	realHomesMu.Lock()
	homes := append([]string(nil), realHomes...)
	realHomesMu.Unlock()
	if len(homes) == 0 {
		t.Skip("no real home recorded")
	}
	_, err = ReadAnthropicConfigDirCredentials(filepath.Join(homes[0], "Library", "Application Support", "orca", "claude-profiles", "x", "home"))
	if !errors.Is(err, errRealCredentialsInTestMode) {
		t.Errorf("err = %v, want the test-mode refusal", err)
	}
}
