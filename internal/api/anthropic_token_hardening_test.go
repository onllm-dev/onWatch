//go:build !windows

package api

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

// fakeCredentialCommand replaces the credential-store helper runner for the
// duration of a test. It never executes the real `security` or `secret-tool`
// binary, so no test can reach the developer's real Keychain or keyring.
func fakeCredentialCommand(t *testing.T, fn func(name, stdin string, args ...string) ([]byte, error)) {
	t.Helper()
	saved := credentialCommand
	credentialCommand = fn
	t.Cleanup(func() { credentialCommand = saved })
}

// Regression test for the non-atomic Keychain write: the item must be updated
// in place with -U, never deleted first. A delete followed by a failed add is
// one of the ways a freshly rotated one-time refresh token is lost.
func TestWriteCredentialsToKeychain_DoesNotDeleteBeforeUpdate(t *testing.T) {
	var calls []string
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		if name != "security" {
			t.Fatalf("unexpected command %q", name)
		}
		if len(args) == 0 {
			t.Fatal("security invoked without a subcommand")
		}
		calls = append(calls, args[0])
		switch args[0] {
		case "find-generic-password":
			return []byte(`{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`), nil
		case "add-generic-password":
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "-U") {
				t.Fatalf("add-generic-password must update in place with -U: %v", args)
			}
			return nil, nil
		default:
			t.Fatalf("unexpected security subcommand %q", args[0])
			return nil, nil
		}
	})

	if err := writeCredentialsToKeychain("new-access", "new-refresh", 600); err != nil {
		t.Fatalf("writeCredentialsToKeychain() error = %v", err)
	}
	for _, c := range calls {
		if c == "delete-generic-password" {
			t.Fatal("keychain write must not delete the item before adding: -U already updates in place")
		}
	}
}

func TestWriteCredentialsToKeychain_AddFailureIsReturned(t *testing.T) {
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		switch args[0] {
		case "find-generic-password":
			return []byte(`{"claudeAiOauth":{"accessToken":"old-access"}}`), nil
		case "add-generic-password":
			return nil, errors.New("keychain unavailable")
		}
		return nil, nil
	})

	err := writeCredentialsToKeychain("a", "b", 1)
	if err == nil || !strings.Contains(err.Error(), "write Keychain") {
		t.Fatalf("err = %v, want a write Keychain failure", err)
	}
}

// When the keychain/keyring is unavailable and the credentials file is absent,
// the rotated refresh token is persisted nowhere. Reporting success would let
// the caller discard the only copy of that one-time token.
func TestWriteAnthropicCredentials_NoStoreReturnsError(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)

	err := WriteAnthropicCredentials("access", "refresh", 3600)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist when no store persisted the tokens", err)
	}
}

// The file is a valid store by itself (Linux without secret-tool, and the
// macOS backup path): a successful file write must not surface an error.
func TestWriteAnthropicCredentials_FileStoreSucceedsWithoutKeychain(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)

	if err := WriteAnthropicCredentials("new-access", "new-refresh", 600); err != nil {
		t.Fatalf("WriteAnthropicCredentials() error = %v", err)
	}
}
