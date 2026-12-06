package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrAnthropicConfigDirNoCredentials reports a config dir with no readable
// Claude credentials: nothing in the Keychain under its service name and no
// .credentials.json in the dir.
var ErrAnthropicConfigDirNoCredentials = errors.New("anthropic: no credentials for this Claude config dir")

// anthropicConfigDirCredsMaxBytes caps a .credentials.json read.
const anthropicConfigDirCredsMaxBytes = 1 << 20

// AnthropicConfigDirKeychainService is the macOS Keychain service Claude Code
// keeps a login under when it runs with a config dir other than ~/.claude:
// "Claude Code-credentials-" plus the first 8 hex digits of sha256(dir).
// Claude Code hashes the NFC form of the dir; for an ASCII path (the usual
// case) that is the path itself. A non-ASCII dir that is not already in NFC
// simply finds no item, so that login keeps its statusline data only.
func AnthropicConfigDirKeychainService(configDir string) string {
	sum := sha256.Sum256([]byte(configDir))
	return "Claude Code-credentials-" + hex.EncodeToString(sum[:])[:8]
}

// ReadAnthropicConfigDirCredentials reads the OAuth credentials of the Claude
// login kept in configDir, without changing anything. It is for logins other
// than the System default (~/.claude): onWatch only reads their tokens and
// never refreshes or writes them, because Claude Code owns those tokens and a
// refresh would rotate the refresh token out from under it.
//
// The Keychain item is tried first on macOS (each spelling of the dir: as
// given, then with symlinks resolved), then <configDir>/.credentials.json,
// which is where Claude Code keeps the login on Linux and Windows.
func ReadAnthropicConfigDirCredentials(configDir string) (*AnthropicCredentials, error) {
	configDir = strings.TrimSpace(configDir)
	if configDir == "" || !filepath.IsAbs(configDir) {
		return nil, fmt.Errorf("anthropic: config dir must be an absolute path")
	}
	if anthropicPathUnderRealHome(configDir) {
		return nil, errRealCredentialsInTestMode
	}
	spellings := []string{configDir}
	if real, err := filepath.EvalSymlinks(configDir); err == nil && real != configDir {
		spellings = append(spellings, real)
	}
	for _, dir := range spellings {
		data, err := readConfigDirKeychain(AnthropicConfigDirKeychainService(dir))
		if err != nil || len(data) == 0 {
			continue
		}
		if creds, err := parseFullClaudeCredentials(data); err == nil && creds != nil {
			return creds, nil
		}
	}

	f, err := os.Open(filepath.Join(configDir, ".credentials.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrAnthropicConfigDirNoCredentials
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, anthropicConfigDirCredsMaxBytes))
	if err != nil {
		return nil, err
	}
	creds, err := parseFullClaudeCredentials(data)
	if err != nil {
		return nil, err
	}
	if creds == nil {
		return nil, ErrAnthropicConfigDirNoCredentials
	}
	return creds, nil
}

// anthropicPathUnderRealHome reports, in test mode only, whether path lies in
// the account's real home directory, where the developer's real Claude logins
// live. Tests must use temp dirs.
func anthropicPathUnderRealHome(path string) bool {
	if !testMode {
		return false
	}
	realHomesMu.Lock()
	homes := realHomes
	realHomesMu.Unlock()
	clean := filepath.Clean(path)
	for _, home := range homes {
		home = filepath.Clean(home)
		if clean == home || strings.HasPrefix(clean, home+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
