//go:build !windows

package api

import (
	"encoding/json"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

// The credential-store helper tests below run through fakeCredentialCommand
// (anthropic_token_hardening_test.go): no real or scripted `security` or
// `secret-tool` binary is ever executed, so they cannot reach the developer's
// Keychain or keyring even if PATH or test mode were wrong.

func TestWriteCredentialsToLinuxKeyring_Success(t *testing.T) {
	var stored string
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		if name != "secret-tool" {
			t.Fatalf("unexpected command %q", name)
		}
		switch args[0] {
		case "lookup":
			return []byte(`{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1},"subscriptionType":"pro"}`), nil
		case "store":
			stored = stdin
			return nil, nil
		}
		t.Fatalf("unexpected secret-tool subcommand %q", args[0])
		return nil, nil
	})

	if err := writeCredentialsToLinuxKeyring("new-access", "new-refresh", 1800); err != nil {
		t.Fatalf("writeCredentialsToLinuxKeyring() error = %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal([]byte(stored), &raw); err != nil {
		t.Fatalf("unmarshal stored keyring payload: %v", err)
	}
	oauth, ok := raw["claudeAiOauth"].(map[string]any)
	if !ok {
		t.Fatalf("missing OAuth section: %+v", raw)
	}
	if got, _ := oauth["accessToken"].(string); got != "new-access" {
		t.Fatalf("accessToken = %q, want new-access", got)
	}
	if got, _ := oauth["refreshToken"].(string); got != "new-refresh" {
		t.Fatalf("refreshToken = %q, want new-refresh", got)
	}
	if got, _ := raw["subscriptionType"].(string); got != "pro" {
		t.Fatalf("subscriptionType = %q, want pro", got)
	}
}

func TestWriteCredentialsToLinuxKeyring_ErrorPaths(t *testing.T) {
	t.Run("secret-tool missing", func(t *testing.T) {
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
		})
		err := writeCredentialsToLinuxKeyring("a", "b", 60)
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("error = %v, want exec.ErrNotFound", err)
		}
		if errors.Is(err, errCredentialStoreStale) {
			t.Fatalf("a missing keyring holds no stale tokens: %v", err)
		}
	})

	t.Run("lookup error", func(t *testing.T) {
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			if args[0] == "lookup" {
				return nil, errors.New("exit status 1")
			}
			t.Fatalf("must not store after a failed lookup: %v", args)
			return nil, nil
		})
		err := writeCredentialsToLinuxKeyring("a", "b", 60)
		if err == nil || !strings.Contains(err.Error(), "read keyring") {
			t.Fatalf("error = %v, want read keyring", err)
		}
	})

	t.Run("invalid keyring JSON", func(t *testing.T) {
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			if args[0] == "lookup" {
				return []byte("not-json"), nil
			}
			t.Fatalf("must not store after a parse failure: %v", args)
			return nil, nil
		})
		err := writeCredentialsToLinuxKeyring("a", "b", 60)
		if err == nil || !strings.Contains(err.Error(), "parse keyring JSON") {
			t.Fatalf("error = %v, want parse keyring JSON", err)
		}
	})

	t.Run("store failure after a successful read", func(t *testing.T) {
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			if args[0] == "lookup" {
				return []byte(`{"claudeAiOauth":{"accessToken":"old"}}`), nil
			}
			return nil, errors.New("exit status 1")
		})
		err := writeCredentialsToLinuxKeyring("a", "b", 60)
		if err == nil || !strings.Contains(err.Error(), "write keyring") {
			t.Fatalf("error = %v, want write keyring", err)
		}
		if !errors.Is(err, errCredentialStoreStale) {
			t.Fatalf("a failed store leaves the old pair in the keyring: %v", err)
		}
	})
}

func TestWriteCredentialsToKeychain_SuccessAndErrors(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var added string
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			switch args[0] {
			case "find-generic-password":
				return []byte(`{"other":"keep"}`), nil
			case "add-generic-password":
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "-w" {
						added = args[i+1]
					}
				}
				return nil, nil
			}
			t.Fatalf("unexpected security subcommand %q", args[0])
			return nil, nil
		})

		if err := writeCredentialsToKeychain("new-access", "new-refresh", 1200); err != nil {
			t.Fatalf("writeCredentialsToKeychain() error = %v", err)
		}

		var raw map[string]any
		if err := json.Unmarshal([]byte(added), &raw); err != nil {
			t.Fatalf("unmarshal keychain payload: %v", err)
		}
		oauth, ok := raw["claudeAiOauth"].(map[string]any)
		if !ok {
			t.Fatalf("missing OAuth section in keychain payload: %+v", raw)
		}
		if got, _ := oauth["accessToken"].(string); got != "new-access" {
			t.Fatalf("accessToken = %q, want new-access", got)
		}
		if got, _ := oauth["refreshToken"].(string); got != "new-refresh" {
			t.Fatalf("refreshToken = %q, want new-refresh", got)
		}
		if got, _ := raw["other"].(string); got != "keep" {
			t.Fatalf("other = %q, want keep", got)
		}
	})

	t.Run("item not found", func(t *testing.T) {
		notFound := helperExitError(t, 44, "")
		fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
			if args[0] == "find-generic-password" {
				return nil, notFound
			}
			t.Fatalf("must not add after a failed read: %v", args)
			return nil, nil
		})
		err := writeCredentialsToKeychain("a", "b", 60)
		if err == nil || !strings.Contains(err.Error(), "read Keychain") {
			t.Fatalf("error = %v, want read Keychain", err)
		}
		if errors.Is(err, errCredentialStoreStale) {
			t.Fatalf("an unreadable Keychain item is not one readers prefer: %v", err)
		}
	})
}

func TestDarwinAnthropicKeychainPaths(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin-specific keychain detection behavior")
	}

	// The fake runner is installed before test mode is lifted, so no real
	// `security` binary can run while the Keychain code paths are enabled.
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		if name != "security" || args[0] != "find-generic-password" {
			t.Fatalf("unexpected credential command %s %v", name, args)
		}
		return []byte(`{"claudeAiOauth":{"accessToken":"keychain-token","refreshToken":"keychain-refresh","expiresAt":4102444800000}}`), nil
	})
	testhome.SetTestHome(t, t.TempDir())
	SetTestMode(false)
	t.Cleanup(func() { SetTestMode(true) })

	token := detectAnthropicTokenPlatform(nil)
	if token != "keychain-token" {
		t.Fatalf("detectAnthropicTokenPlatform() = %q, want keychain-token", token)
	}

	creds := detectAnthropicCredentialsPlatform(nil)
	if creds == nil {
		t.Fatal("detectAnthropicCredentialsPlatform() returned nil")
	}
	if creds.AccessToken != "keychain-token" || creds.RefreshToken != "keychain-refresh" {
		t.Fatalf("unexpected keychain credentials: %+v", creds)
	}
}

func TestParseMiniMaxTimestamp_MoreBranches(t *testing.T) {
	rfc := "2026-03-09T10:11:12Z"
	ms := int64(1773051072000)
	tests := []struct {
		name    string
		input   any
		wantNil bool
	}{
		{name: "rfc3339 string", input: rfc},
		{name: "trimmed rfc3339", input: "  \n\t" + rfc + "\r "},
		{name: "int64", input: ms},
		{name: "int", input: int(ms)},
		{name: "json number", input: json.Number("1773051072000")},
		{name: "invalid json number", input: json.Number("bad"), wantNil: true},
		{name: "invalid string", input: "bad-value", wantNil: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseMiniMaxTimestamp(tc.input)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("parseMiniMaxTimestamp(%v) = %v, want nil", tc.input, got)
				}
				return
			}
			if got == nil {
				t.Fatalf("parseMiniMaxTimestamp(%v) returned nil", tc.input)
			}
			if got.Location() != time.UTC {
				t.Fatalf("timestamp location = %v, want UTC", got.Location())
			}
		})
	}
}
