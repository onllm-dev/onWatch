//go:build !windows

package api

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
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

// helperExitError returns the error a credential helper's Output() reports when
// it exits with code and writes stderr: a genuine *exec.ExitError. It runs
// /bin/sh, never `security` or `secret-tool`.
func helperExitError(t *testing.T, code int, stderr string) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", "exit "+strconv.Itoa(code)).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != code {
		t.Fatalf("could not build an exit-%d error: %v", code, err)
	}
	ee.Stderr = []byte(stderr)
	return ee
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

// The default runner must refuse to execute anything in test mode. A test that
// forgets fakeCredentialCommand then fails loudly instead of running the real
// `security` or `secret-tool` against the developer's Keychain or keyring.
func TestCredentialCommand_RefusesInTestMode(t *testing.T) {
	if !IsTestMode() {
		t.Fatal("api tests must run in test mode")
	}
	// A name that cannot resolve: even before the guard existed this test
	// could not run a real helper.
	_, err := credentialCommand("onwatch-test-no-such-helper", "")
	if !errors.Is(err, errCredentialCommandInTestMode) {
		t.Fatalf("err = %v, want errCredentialCommandInTestMode", err)
	}
}

// keychainRunner fakes `security`: find returns findOut (or findErr), add
// returns addErr. Nothing real is executed.
func keychainRunner(t *testing.T, findOut string, findErr, addErr error) {
	t.Helper()
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		if name != "security" {
			t.Fatalf("unexpected command %q", name)
		}
		switch args[0] {
		case "find-generic-password":
			if findErr != nil {
				return nil, findErr
			}
			return []byte(findOut), nil
		case "add-generic-password":
			return nil, addErr
		}
		t.Fatalf("unexpected security subcommand %q", args[0])
		return nil, nil
	})
}

func readCredentialsFileRefreshToken(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read credentials file: %v", err)
	}
	creds, err := parseFullClaudeCredentials(data)
	if err != nil || creds == nil {
		t.Fatalf("parse credentials file: %v", err)
	}
	return creds.RefreshToken
}

// Regression test: the Keychain item exists, so it is what Claude Code and
// onWatch read, but the in-place update failed. It still holds the consumed
// refresh token. Writing the file alone does not persist the pair, and
// reporting success would let the agent drop the only usable copy.
func TestPersistAnthropicCredentials_StaleKeychainIsAnError(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	path := writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)
	keychainRunner(t, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`, nil, errors.New("exit status 1"))

	err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600)
	if !errors.Is(err, errCredentialStoreStale) {
		t.Fatalf("err = %v, want errCredentialStoreStale", err)
	}
	// The file is still written as a backup.
	if got := readCredentialsFileRefreshToken(t, path); got != "new-refresh" {
		t.Fatalf("file refresh token = %q, want new-refresh", got)
	}
}

// Without a Keychain item (`security` exits 44, errSecItemNotFound), readers
// fall back to the file, so a file write alone persists the pair.
func TestPersistAnthropicCredentials_NoKeychainItemUsesFile(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	path := writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)
	keychainRunner(t, "", helperExitError(t, 44, "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\n"), nil)

	if err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600); err != nil {
		t.Fatalf("err = %v, want nil when the file holds the new pair", err)
	}
	if got := readCredentialsFileRefreshToken(t, path); got != "new-refresh" {
		t.Fatalf("file refresh token = %q, want new-refresh", got)
	}
}

// Regression test: a Keychain item that exists but cannot be read right now
// (locked keychain in a non-interactive session, `security` exit 36) still
// holds the consumed pair, and readers prefer it once it unlocks. A file write
// alone must not report the pair as saved.
func TestPersistAnthropicCredentials_LockedKeychainIsAnError(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	path := writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)
	keychainRunner(t, "", helperExitError(t, 36, "security: SecKeychainSearchCopyNext: User interaction is not allowed.\n"), nil)

	err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600)
	if !errors.Is(err, errCredentialStoreStale) {
		t.Fatalf("err = %v, want errCredentialStoreStale for an unreadable existing item", err)
	}
	// The file is still written as a backup.
	if got := readCredentialsFileRefreshToken(t, path); got != "new-refresh" {
		t.Fatalf("file refresh token = %q, want new-refresh", got)
	}
}

// Any read failure other than "item not found" is stale, including one that is
// not an exit status at all.
func TestWriteCredentialsToKeychain_UnknownReadFailureIsStale(t *testing.T) {
	keychainRunner(t, "", errors.New("signal: killed"), nil)
	if err := writeCredentialsToKeychain("a", "b", 60); !errors.Is(err, errCredentialStoreStale) {
		t.Fatalf("err = %v, want errCredentialStoreStale", err)
	}
}

// Linux: secret-tool exits 1 with no output when the item is absent, and that
// is the only read failure that means "no item".
func TestPersistAnthropicCredentials_LinuxKeyringReadFailures(t *testing.T) {
	cases := []struct {
		name      string
		lookupErr func(t *testing.T) error
		wantStale bool
	}{
		{"secret-tool not installed", func(t *testing.T) error { return &exec.Error{Name: "secret-tool", Err: exec.ErrNotFound} }, false},
		{"item not found (exit 1, no output)", func(t *testing.T) error { return helperExitError(t, 1, "") }, false},
		{"no D-Bus session (exit 1 with stderr)", func(t *testing.T) error {
			return helperExitError(t, 1, "secret-tool: Cannot autolaunch D-Bus without X11 $DISPLAY\n")
		}, true},
		{"locked collection (other exit)", func(t *testing.T) error { return helperExitError(t, 2, "") }, true},
		{"not an exit status", func(t *testing.T) error { return errors.New("signal: killed") }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			testhome.SetTestHome(t, home)
			path := writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)
			lookupErr := tc.lookupErr(t)
			fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
				if name != "secret-tool" || args[0] != "lookup" {
					t.Fatalf("unexpected credential command %s %v", name, args)
				}
				return nil, lookupErr
			})

			err := persistAnthropicCredentials("Linux keyring", writeCredentialsToLinuxKeyring, "new-access", "new-refresh", 600)
			if tc.wantStale {
				if !errors.Is(err, errCredentialStoreStale) {
					t.Fatalf("err = %v, want errCredentialStoreStale", err)
				}
			} else if err != nil {
				t.Fatalf("err = %v, want nil when the file holds the new pair", err)
			}
			if got := readCredentialsFileRefreshToken(t, path); got != "new-refresh" {
				t.Fatalf("file refresh token = %q, want new-refresh", got)
			}
		})
	}
}

func TestPersistAnthropicCredentials_NoKeychainItemAndNoFileIsAnError(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir())
	keychainRunner(t, "", helperExitError(t, 44, ""), nil)

	err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist when no store persisted the tokens", err)
	}
}

// The Keychain is the store Claude Code reads on macOS: when it accepts the
// pair, a missing backup file is not a failure.
func TestPersistAnthropicCredentials_KeychainWithoutFileSucceeds(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir())
	keychainRunner(t, `{"claudeAiOauth":{"accessToken":"old-access"}}`, nil, nil)

	if err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600); err != nil {
		t.Fatalf("err = %v, want nil when the Keychain holds the new pair", err)
	}
}

// Same rule for the Linux keyring: an existing entry whose store failed is
// stale and must surface as an error even though the file was written.
func TestPersistAnthropicCredentials_StaleLinuxKeyringIsAnError(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	writeAnthropicCredentialsFile(t, home, `{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"old-refresh"}}`)
	fakeCredentialCommand(t, func(name, stdin string, args ...string) ([]byte, error) {
		if args[0] == "lookup" {
			return []byte(`{"claudeAiOauth":{"accessToken":"old-access"}}`), nil
		}
		return nil, errors.New("exit status 1")
	})

	err := persistAnthropicCredentials("Linux keyring", writeCredentialsToLinuxKeyring, "new-access", "new-refresh", 600)
	if !errors.Is(err, errCredentialStoreStale) {
		t.Fatalf("err = %v, want errCredentialStoreStale", err)
	}
}

// Test mode never selects a primary store, so WriteAnthropicCredentials cannot
// reach the real Keychain or keyring from a test.
func TestPrimaryCredentialStore_NoneInTestMode(t *testing.T) {
	if name, w := primaryCredentialStore(); w != nil {
		t.Fatalf("primaryCredentialStore() = %q, want none in test mode", name)
	}
}

// levelRecorder is a slog.Handler that keeps the level of each record by message.
type levelRecorder struct {
	mu     sync.Mutex
	levels map[string][]slog.Level
}

func (r *levelRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *levelRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.levels[rec.Message] = append(r.levels[rec.Message], rec.Level)
	return nil
}
func (r *levelRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *levelRecorder) WithGroup(string) slog.Handler      { return r }

func (r *levelRecorder) get(msg string) []slog.Level {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]slog.Level(nil), r.levels[msg]...)
}

// On macOS the credentials file normally does not exist: the Keychain is the
// store. A missing backup file must not log a Warn on every refresh.
func TestPersistAnthropicCredentials_MissingBackupFileLogsAtDebug(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir())
	keychainRunner(t, `{"claudeAiOauth":{"accessToken":"old-access"}}`, nil, nil)
	rec := &levelRecorder{levels: map[string][]slog.Level{}}
	prev := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(prev) })

	if err := persistAnthropicCredentials("macOS Keychain", writeCredentialsToKeychain, "new-access", "new-refresh", 600); err != nil {
		t.Fatalf("err = %v, want nil when the Keychain holds the new pair", err)
	}
	got := rec.get("Failed to update credentials file backup")
	if len(got) != 1 || got[0] != slog.LevelDebug {
		t.Fatalf("backup-file log levels = %v, want a single Debug for a missing file", got)
	}
}
