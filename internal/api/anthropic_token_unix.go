//go:build !windows

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	// errCredentialCommandInTestMode is returned by the real helper runner in
	// test mode, so a test that forgot to fake it fails instead of touching
	// the developer's Keychain or keyring.
	errCredentialCommandInTestMode = errors.New("anthropic: test mode refuses to run a credential-store helper")

	// errCredentialStoreStale marks a Keychain/keyring update that failed while
	// an item may exist: either the write after a good read failed, or the read
	// failed for a reason other than "item not found" (for example a locked
	// keychain). The item still holds the consumed token pair, and readers
	// (Claude Code and onWatch) prefer it over the file.
	errCredentialStoreStale = errors.New("credential store still holds the previous tokens")
)

// macOSKeychainItemNotFound is the exit status of `security find-generic-password`
// when no matching item exists (errSecItemNotFound).
const macOSKeychainItemNotFound = 44

// keychainItemMissing reports whether a failed Keychain read means there is no
// item at all. Every other failure (locked keychain, exit 36, and so on) may
// hide an item that still holds the previous tokens.
func keychainItemMissing(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == macOSKeychainItemNotFound
}

// keyringItemMissing reports whether a failed `secret-tool lookup` means there
// is no item: secret-tool is not installed, or it exited 1 without printing
// anything. A D-Bus or locked-collection failure also exits 1, but says why on
// stderr, and the item may still be there.
func keyringItemMissing(out []byte, err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1 &&
		len(bytes.TrimSpace(out)) == 0 && len(bytes.TrimSpace(ee.Stderr)) == 0
}

// credentialCommand runs a credential-store helper binary. It is a package
// variable so tests can replace it and never execute the real `security` or
// `secret-tool` binary, which would touch the developer's real Keychain or
// keyring. An empty stdin leaves the child with no input, like exec.Command.
// A missing binary surfaces as an exec.ErrNotFound error.
var credentialCommand = func(name, stdin string, args ...string) ([]byte, error) {
	if testMode {
		return nil, errCredentialCommandInTestMode
	}
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return cmd.Output()
}

// readConfigDirKeychain reads one Keychain item's password (macOS only). It
// is a read: `security find-generic-password` never changes the item.
func readConfigDirKeychain(service string) ([]byte, error) {
	if runtime.GOOS != "darwin" {
		return nil, ErrAnthropicConfigDirNoCredentials
	}
	u, err := user.Current()
	if err != nil || u.Username == "" {
		return nil, ErrAnthropicConfigDirNoCredentials
	}
	return credentialCommand("security", "", "find-generic-password", "-s", service, "-a", u.Username, "-w")
}

// getCredentialsFilePath returns the path to the Claude credentials file.
// It returns "" in test mode when the path would be the real account's file.
func getCredentialsFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	if home == "" || anthropicHomeBlocked(home) {
		return ""
	}
	return filepath.Join(home, ".claude", ".credentials.json")
}

// detectAnthropicTokenPlatform tries platform-specific credential stores.
func detectAnthropicTokenPlatform(logger *slog.Logger) string {
	if logger == nil {
		logger = slog.Default()
	}

	username := ""
	var homeDir string
	if u, err := user.Current(); err == nil {
		username = u.Username
		homeDir = u.HomeDir
	}

	// macOS: try Keychain (skip in test mode to avoid reading real credentials)
	if !testMode && runtime.GOOS == "darwin" && username != "" {
		out, err := credentialCommand("security", "", "find-generic-password",
			"-s", "Claude Code-credentials",
			"-a", username,
			"-w")
		if err == nil {
			token, err := parseClaudeCredentials(out)
			if err == nil && token != "" {
				logger.Info("Anthropic token auto-detected from macOS Keychain")
				return token
			}
		}
	}

	// Linux: try secret-tool (GNOME Keyring) (skip in test mode)
	if !testMode && runtime.GOOS == "linux" && username != "" {
		out, err := credentialCommand("secret-tool", "", "lookup",
			"service", "Claude Code-credentials",
			"account", username)
		if err == nil {
			token, err := parseClaudeCredentials(out)
			if err == nil && token != "" {
				logger.Info("Anthropic token auto-detected from Linux keyring")
				return token
			}
		}
	}

	// File fallback: ~/.claude/.credentials.json
	// Use os.UserHomeDir() first ($HOME), then fall back to user.Current().HomeDir
	// (handles systemd services where $HOME is not set)
	home, err := os.UserHomeDir()
	if err != nil {
		home = homeDir // fallback to passwd-based home from user.Current()
	}
	if home == "" {
		logger.Debug("Cannot determine home directory for credential file lookup")
		return ""
	}
	if anthropicHomeBlocked(home) {
		logger.Debug("Test mode: skipping the real credentials file")
		return ""
	}
	credPath := filepath.Join(home, ".claude", ".credentials.json")
	data, err := os.ReadFile(credPath)
	if err != nil {
		logger.Debug("Credential file not readable", "path", credPath, "error", err)
		return ""
	}
	token, err := parseClaudeCredentials(data)
	if err != nil {
		logger.Debug("Failed to parse credentials", "path", credPath, "error", err)
		return ""
	}
	if token == "" {
		logger.Debug("Credentials file has empty access token", "path", credPath)
		return ""
	}
	logger.Info("Anthropic token auto-detected from credentials file", "path", credPath)
	return strings.TrimSpace(token)
}

// detectAnthropicCredentialsPlatform tries to detect full OAuth credentials.
// On macOS, tries Keychain first, then falls back to file.
// On Linux, tries keyring first, then falls back to file.
func detectAnthropicCredentialsPlatform(logger *slog.Logger) *AnthropicCredentials {
	if logger == nil {
		logger = slog.Default()
	}

	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}

	// macOS: try Keychain first (skip in test mode)
	if !testMode && runtime.GOOS == "darwin" && username != "" {
		out, err := credentialCommand("security", "", "find-generic-password",
			"-s", "Claude Code-credentials",
			"-a", username,
			"-w")
		if err == nil {
			creds, err := parseFullClaudeCredentials(out)
			if err == nil && creds != nil {
				logger.Debug("Full Anthropic credentials detected from macOS Keychain",
					"expires_in", creds.ExpiresIn.Round(time.Minute),
					"has_refresh_token", creds.RefreshToken != "",
				)
				return creds
			}
		}
	}

	// Linux: try keyring first (skip in test mode)
	if !testMode && runtime.GOOS == "linux" && username != "" {
		out, err := credentialCommand("secret-tool", "", "lookup",
			"service", "Claude Code-credentials",
			"account", username)
		if err == nil {
			creds, err := parseFullClaudeCredentials(out)
			if err == nil && creds != nil {
				logger.Debug("Full Anthropic credentials detected from Linux keyring",
					"expires_in", creds.ExpiresIn.Round(time.Minute),
					"has_refresh_token", creds.RefreshToken != "",
				)
				return creds
			}
		}
	}

	// File fallback
	credPath := getCredentialsFilePath()
	if credPath == "" {
		logger.Debug("Cannot determine credentials file path")
		return nil
	}

	data, err := os.ReadFile(credPath)
	if err != nil {
		logger.Debug("Credential file not readable", "path", credPath, "error", err)
		return nil
	}

	creds, err := parseFullClaudeCredentials(data)
	if err != nil {
		logger.Debug("Failed to parse full credentials", "path", credPath, "error", err)
		return nil
	}
	if creds == nil {
		logger.Debug("Credentials file has no OAuth data", "path", credPath)
		return nil
	}

	logger.Debug("Full Anthropic credentials detected",
		"path", credPath,
		"expires_in", creds.ExpiresIn.Round(time.Minute),
		"has_refresh_token", creds.RefreshToken != "",
	)
	return creds
}

// WriteAnthropicCredentials updates the credentials with new OAuth tokens.
//
// IMPORTANT: This function MUST be called after every successful OAuth token refresh
// because Anthropic uses refresh token rotation (one-time use refresh tokens).
// Failing to save the new refresh token will break future refresh attempts.
//
// Platform behavior:
//   - macOS: Updates BOTH the Keychain AND the credentials file for redundancy.
//     Keychain is the primary store (what Claude Code reads), file is backup.
//   - Linux: Updates BOTH the GNOME Keyring (via secret-tool) AND the credentials file.
//     Keyring is the primary store, file is backup.
//   - Windows: Updates the credentials file (see anthropic_token_windows.go).
//
// Safety features:
//   - Creates a backup (.credentials.json.bak) before modifying
//   - Uses atomic write (temp file + rename) to prevent corruption
//   - Preserves existing fields (scopes, subscriptionType, etc.) from the original file
//
// Related: https://github.com/onllm-dev/onWatch/issues/16
func WriteAnthropicCredentials(accessToken, refreshToken string, expiresIn int) error {
	name, primary := primaryCredentialStore()
	return persistAnthropicCredentials(name, primary, accessToken, refreshToken, expiresIn)
}

// credentialStoreWriter writes a rotated OAuth token pair to one credential store.
type credentialStoreWriter func(accessToken, refreshToken string, expiresIn int) error

// primaryCredentialStore returns the store Claude Code reads first on this
// platform: the macOS Keychain or the Linux keyring. It returns nil on other
// platforms and always in test mode, so tests never write the real one.
func primaryCredentialStore() (string, credentialStoreWriter) {
	if testMode {
		return "", nil
	}
	switch runtime.GOOS {
	case "darwin":
		return "macOS Keychain", writeCredentialsToKeychain
	case "linux":
		return "Linux keyring", writeCredentialsToLinuxKeyring
	}
	return "", nil
}

// persistAnthropicCredentials writes the pair to the primary store (when there
// is one) and to the credentials file, and reports whether it was persisted
// where readers will find it. It is separate from WriteAnthropicCredentials
// so tests can drive it with a fake primary store while test mode stays on.
func persistAnthropicCredentials(primaryName string, primary credentialStoreWriter, accessToken, refreshToken string, expiresIn int) error {
	// primaryOK records whether the Keychain/keyring, the store Claude Code
	// reads on macOS and Linux, accepted the new tokens. The file is only a
	// backup there.
	primaryOK := false
	var primaryErr error
	if primary != nil {
		if primaryErr = primary(accessToken, refreshToken, expiresIn); primaryErr != nil {
			// Do not log token values: the error only names the failed step.
			slog.Warn("Failed to update credential store", "store", primaryName, "error", primaryErr)
		} else {
			primaryOK = true
		}
	}

	// Also write to file for redundancy and cross-platform compatibility.
	fileErr := writeCredentialsToFile(accessToken, refreshToken, expiresIn)
	if primaryOK {
		if fileErr != nil {
			// The primary store holds the tokens; the backup is best effort.
			// On macOS the file normally does not exist, so that is not news.
			if os.IsNotExist(fileErr) {
				slog.Debug("Failed to update credentials file backup", "error", fileErr)
			} else {
				slog.Warn("Failed to update credentials file backup", "error", fileErr)
			}
		}
		return nil
	}
	if errors.Is(primaryErr, errCredentialStoreStale) {
		// The existing item (or one that could not be read) still holds the
		// consumed pair and readers prefer it, so the file alone has not
		// persisted the new tokens.
		return fmt.Errorf("%s: %w", primaryName, primaryErr)
	}
	// No primary item exists (unsupported platform, test mode, or the store
	// reported "not found"): readers use the file, the only remaining chance
	// to persist the rotated one-time refresh token, so surface its error.
	return fileErr
}

// writeCredentialsToLinuxKeyring updates the Linux GNOME Keyring with new OAuth tokens.
// This is critical for the rate limit bypass workaround to persist across restarts,
// since Claude Code reads credentials from keyring (not the file) on Linux.
// Uses secret-tool (libsecret) which works with GNOME Keyring, KWallet, etc.
func writeCredentialsToLinuxKeyring(accessToken, refreshToken string, expiresIn int) error {
	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	if username == "" {
		return errors.New("cannot determine username for keyring")
	}

	// Read existing keyring entry to preserve other fields. A missing
	// secret-tool binary fails here with exec.ErrNotFound.
	out, err := credentialCommand("secret-tool", "", "lookup",
		"service", "Claude Code-credentials",
		"account", username)
	if err != nil {
		if keyringItemMissing(out, err) {
			return fmt.Errorf("read keyring: no item: %w", err)
		}
		return fmt.Errorf("read keyring: %w: %w", errCredentialStoreStale, err)
	}

	// Parse existing credentials
	var rawCreds map[string]interface{}
	if err := json.Unmarshal(out, &rawCreds); err != nil {
		return fmt.Errorf("parse keyring JSON: %w", err)
	}

	// Update OAuth section
	oauth, ok := rawCreds["claudeAiOauth"].(map[string]interface{})
	if !ok {
		oauth = make(map[string]interface{})
		rawCreds["claudeAiOauth"] = oauth
	}
	oauth["accessToken"] = accessToken
	oauth["refreshToken"] = refreshToken
	oauth["expiresAt"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()

	// Marshal back to JSON
	newData, err := json.Marshal(rawCreds)
	if err != nil {
		return fmt.Errorf("marshal JSON: %w", err)
	}

	// Store in keyring using secret-tool
	// secret-tool store reads from stdin
	if _, err := credentialCommand("secret-tool", string(newData), "store",
		"--label", "Claude Code-credentials",
		"service", "Claude Code-credentials",
		"account", username); err != nil {
		return fmt.Errorf("write keyring: %w: %w", errCredentialStoreStale, err)
	}

	return nil
}

// writeCredentialsToKeychain updates the macOS Keychain with new OAuth tokens.
// This is critical for the rate limit bypass workaround to persist across restarts,
// since Claude Code reads credentials from Keychain (not the file) on macOS.
func writeCredentialsToKeychain(accessToken, refreshToken string, expiresIn int) error {
	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	if username == "" {
		return errors.New("cannot determine username for Keychain")
	}

	// Read existing Keychain entry to preserve other fields
	out, err := credentialCommand("security", "", "find-generic-password",
		"-s", "Claude Code-credentials",
		"-a", username,
		"-w")
	if err != nil {
		if keychainItemMissing(err) {
			return fmt.Errorf("read Keychain: no item: %w", err)
		}
		return fmt.Errorf("read Keychain: %w: %w", errCredentialStoreStale, err)
	}

	// Parse existing credentials
	var rawCreds map[string]interface{}
	if err := json.Unmarshal(out, &rawCreds); err != nil {
		return fmt.Errorf("parse Keychain JSON: %w", err)
	}

	// Update OAuth section
	oauth, ok := rawCreds["claudeAiOauth"].(map[string]interface{})
	if !ok {
		oauth = make(map[string]interface{})
		rawCreds["claudeAiOauth"] = oauth
	}
	oauth["accessToken"] = accessToken
	oauth["refreshToken"] = refreshToken
	oauth["expiresAt"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()

	// Marshal back to JSON
	newData, err := json.Marshal(rawCreds)
	if err != nil {
		return fmt.Errorf("marshal JSON: %w", err)
	}

	// -U updates the existing item in place. Do not delete first: a delete
	// opens a window where the item is gone, and if the add then fails the
	// freshly rotated one-time refresh token is lost, logging Claude Code out.
	_, err = credentialCommand("security", "", "add-generic-password",
		"-s", "Claude Code-credentials",
		"-a", username,
		"-w", string(newData),
		"-U")
	if err != nil {
		return fmt.Errorf("write Keychain: %w: %w", errCredentialStoreStale, err)
	}

	return nil
}

// writeCredentialsToFile updates the credentials file with new OAuth tokens.
func writeCredentialsToFile(accessToken, refreshToken string, expiresIn int) error {
	credPath := getCredentialsFilePath()
	if credPath == "" {
		return os.ErrNotExist
	}

	// Read existing credentials to preserve other fields
	data, err := os.ReadFile(credPath)
	if err != nil {
		// A missing file is reported, not swallowed: WriteAnthropicCredentials
		// needs to know that this store did not persist the rotated tokens, so
		// it can report failure when the Keychain/keyring did not either.
		return err
	}

	// Create backup BEFORE modifying (overwrites previous backup)
	backupPath := credPath + ".bak"
	if err := os.WriteFile(backupPath, data, 0600); err != nil {
		// Log but don't fail - backup is nice-to-have, not critical
		// The atomic write still protects against corruption
	}

	// Parse into a map to preserve unknown fields
	var rawCreds map[string]interface{}
	if err := json.Unmarshal(data, &rawCreds); err != nil {
		return err
	}

	// Get or create claudeAiOauth section
	oauth, ok := rawCreds["claudeAiOauth"].(map[string]interface{})
	if !ok {
		oauth = make(map[string]interface{})
		rawCreds["claudeAiOauth"] = oauth
	}

	// Update tokens and expiry
	oauth["accessToken"] = accessToken
	oauth["refreshToken"] = refreshToken
	oauth["expiresAt"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()

	// Marshal back to JSON
	newData, err := json.Marshal(rawCreds)
	if err != nil {
		return err
	}

	// Atomic write: write to temp file, then rename
	tempPath := credPath + ".tmp"
	if err := os.WriteFile(tempPath, newData, 0600); err != nil {
		return err
	}

	return os.Rename(tempPath, credPath)
}
