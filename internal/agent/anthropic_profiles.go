package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// Profile accounts: Claude accounts onWatch polls with a token it owns.
//
// Claude logins on this machine are found through their config dirs and read
// strictly read-only (see AnthropicAccountRouter). A profile account is
// different: its credentials live in <data dir>/anthropic-profiles/<name>.json,
// in the layout of Claude Code's .credentials.json ({"claudeAiOauth": {...}}),
// so a credentials file copied from another machine works as-is. For Docker
// the files can be seeded from environment variables:
//
//	ANTHROPIC_TOKEN_<NAME>=<access token>
//	ANTHROPIC_REFRESH_TOKEN_<NAME>=<refresh token>   (optional, enables OAuth refresh)
//
// onWatch owns these tokens: it refreshes them like the System default's, and
// writes each rotated pair back to that account's file only, never to Claude
// Code's credentials or to another account. The env seed is fingerprinted, so a
// restart keeps the rotated tokens while a changed env value re-seeds the file.

const (
	// AnthropicProfilesDirName is the directory (inside the data dir) holding
	// profile account credential files.
	AnthropicProfilesDirName = "anthropic-profiles"

	// MaxAnthropicAccounts bounds the number of profile accounts (RAM budget).
	MaxAnthropicAccounts = 20

	anthropicTokenEnvPrefix   = "ANTHROPIC_TOKEN_"
	anthropicRefreshEnvPrefix = "ANTHROPIC_REFRESH_TOKEN_"

	// anthropicProfileExternalPrefix keys a profile's provider_accounts row,
	// apart from Claude logins (account uuids) and config dirs ("dir:").
	anthropicProfileExternalPrefix = "profile:"
)

var anthropicAccountNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// anthropicProfileWriteMu serializes profile file writes within the process.
var anthropicProfileWriteMu sync.Mutex

// AnthropicAccountProfile is one profile account.
type AnthropicAccountProfile struct {
	Name string // normalized account name (lowercase)
	Path string // credentials file path
}

// NormalizeAnthropicAccountName lowercases and validates an account name.
// "default" is reserved for the System default account.
func NormalizeAnthropicAccountName(raw string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" || name == "default" || !anthropicAccountNameRe.MatchString(name) {
		return "", false
	}
	return name, true
}

// AnthropicProfilesDir returns the profile directory inside dataDir.
func AnthropicProfilesDir(dataDir string) string {
	return filepath.Join(dataDir, AnthropicProfilesDirName)
}

// anthropicProfileOAuth is the claudeAiOauth object of a profile file. Fields
// it does not name are preserved on rewrite.
type anthropicProfileOAuth struct {
	AccessToken      string `json:"accessToken"`
	RefreshToken     string `json:"refreshToken,omitempty"`
	ExpiresAt        int64  `json:"expiresAt,omitempty"` // Unix milliseconds, 0 = unknown
	SubscriptionType string `json:"subscriptionType,omitempty"`
	RateLimitTier    string `json:"rateLimitTier,omitempty"`
}

func anthropicSeedFingerprint(access, refresh string) string {
	sum := sha256.Sum256([]byte(access + "\x00" + refresh))
	return hex.EncodeToString(sum[:])
}

// anthropicProfileMaxBytes caps a profile read; real files are under 1 KB.
const anthropicProfileMaxBytes = 64 << 10

// errProfileNotPlainFile marks a profile path that is a symlink or not a
// regular file. It is never read: a symlink could point at a Claude login's
// own credentials and hand its one-time refresh token to a profile agent.
var errProfileNotPlainFile = errors.New("anthropic profile is not a regular file")

// readAnthropicProfileRaw returns the decoded top-level object. The path must
// be a regular file, checked on every read (not only when the profile was
// found) and again on the opened file.
func readAnthropicProfileRaw(path string) (map[string]json.RawMessage, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errProfileNotPlainFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, errProfileNotPlainFile
	}
	data, err := io.ReadAll(io.LimitReader(f, anthropicProfileMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > anthropicProfileMaxBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), anthropicProfileMaxBytes)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid JSON in %s: %w", filepath.Base(path), err)
	}
	return raw, nil
}

func writeAnthropicProfileRaw(path string, raw map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".anthropic-profile-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	// os.CreateTemp already uses 0600; Chmod is best-effort for platforms
	// that ignore it.
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// readAnthropicProfileOAuth reads the claudeAiOauth object of a profile file.
func readAnthropicProfileOAuth(path string) (anthropicProfileOAuth, bool) {
	var oauth anthropicProfileOAuth
	raw, err := readAnthropicProfileRaw(path)
	if err != nil {
		return oauth, false
	}
	msg, ok := raw["claudeAiOauth"]
	if !ok || json.Unmarshal(msg, &oauth) != nil {
		return oauth, false
	}
	return oauth, true
}

// ReadAnthropicProfileCredentials reads one account's credentials file.
// Returns nil when the file is missing, unreadable or has no access token.
func ReadAnthropicProfileCredentials(path string) *api.AnthropicCredentials {
	oauth, ok := readAnthropicProfileOAuth(path)
	if !ok || strings.TrimSpace(oauth.AccessToken) == "" {
		return nil
	}
	creds := &api.AnthropicCredentials{
		AccessToken:  strings.TrimSpace(oauth.AccessToken),
		RefreshToken: strings.TrimSpace(oauth.RefreshToken),
	}
	if oauth.ExpiresAt > 0 {
		creds.ExpiresAt = time.UnixMilli(oauth.ExpiresAt)
		creds.ExpiresIn = time.Until(creds.ExpiresAt)
	}
	return creds
}

// WriteAnthropicProfileCredentials persists a rotated token pair to one
// account's file, preserving every other field. It never touches Claude Code's
// own credentials, so accounts can't consume each other's refresh tokens.
func WriteAnthropicProfileCredentials(path, accessToken, refreshToken string, expiresIn int) error {
	anthropicProfileWriteMu.Lock()
	defer anthropicProfileWriteMu.Unlock()

	raw, err := readAnthropicProfileRaw(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	oauth := map[string]interface{}{}
	if msg, ok := raw["claudeAiOauth"]; ok {
		_ = json.Unmarshal(msg, &oauth)
	}
	oauth["accessToken"] = accessToken
	if refreshToken != "" {
		oauth["refreshToken"] = refreshToken
	}
	if expiresIn > 0 {
		oauth["expiresAt"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()
	}
	encoded, err := json.Marshal(oauth)
	if err != nil {
		return err
	}
	raw["claudeAiOauth"] = encoded
	return writeAnthropicProfileRaw(path, raw)
}

// SeedAnthropicProfilesFromEnv writes profile files for every
// ANTHROPIC_TOKEN_<NAME> variable in environ. A file whose seed fingerprint
// matches the env value is left alone, so rotated tokens survive restarts.
// Returns the normalized names that were seeded or already up to date.
func SeedAnthropicProfilesFromEnv(dir string, environ []string, logger *slog.Logger) []string {
	if logger == nil {
		logger = slog.Default()
	}
	env := make(map[string]string, len(environ))
	for _, kv := range environ {
		if i := strings.IndexByte(kv, '='); i > 0 {
			env[kv[:i]] = kv[i+1:]
		}
	}

	// Only a seed touches the dir: without ANTHROPIC_TOKEN_<NAME> nothing is
	// created.
	seeding := false
	for key := range env {
		if strings.HasPrefix(key, anthropicTokenEnvPrefix) {
			seeding = true
			break
		}
	}
	if !seeding || !anthropicProfilesDirUsable(dir, logger) {
		return nil
	}
	var names []string
	for key, value := range env {
		if !strings.HasPrefix(key, anthropicTokenEnvPrefix) {
			continue
		}
		suffix := strings.TrimPrefix(key, anthropicTokenEnvPrefix)
		access := strings.TrimSpace(value)
		if access == "" {
			continue
		}
		name, ok := NormalizeAnthropicAccountName(suffix)
		if !ok {
			logger.Warn("Ignoring Anthropic account env var with invalid name", "variable", key)
			continue
		}
		refresh := strings.TrimSpace(env[anthropicRefreshEnvPrefix+suffix])
		seed := anthropicSeedFingerprint(access, refresh)
		path := filepath.Join(dir, name+".json")

		if raw, err := readAnthropicProfileRaw(path); err == nil {
			var existing string
			if msg, ok := raw["onwatchSeed"]; ok {
				_ = json.Unmarshal(msg, &existing)
			}
			if existing == seed {
				names = append(names, name)
				continue // keep rotated tokens
			}
		}

		oauth, _ := json.Marshal(anthropicProfileOAuth{AccessToken: access, RefreshToken: refresh})
		seedJSON, _ := json.Marshal(seed)
		raw := map[string]json.RawMessage{
			"claudeAiOauth": oauth,
			"onwatchSeed":   seedJSON,
		}
		anthropicProfileWriteMu.Lock()
		err := writeAnthropicProfileRaw(path, raw)
		anthropicProfileWriteMu.Unlock()
		if err != nil {
			logger.Error("Failed to seed Anthropic account profile", "account", name, "error", err)
			continue
		}
		logger.Info("Seeded Anthropic account profile from environment", "account", name, "has_refresh_token", refresh != "")
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// anthropicProfilesDirUsable makes sure dir is a real, private directory
// before any profile is seeded into it: never a symlink (its target would
// receive the tokens), never readable by other users. A missing dir is
// created private.
func anthropicProfilesDirUsable(dir string, logger *slog.Logger) bool {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			logger.Warn("Could not create the Anthropic profiles dir", "dir", dir, "error", err)
			return false
		}
		info, err = os.Lstat(dir)
	}
	if err != nil || !info.IsDir() {
		logger.Warn("Not using an Anthropic profiles dir that is a symlink or not a directory", "dir", dir)
		return false
	}
	if !makePrivate(dir, 0o700, logger) {
		logger.Warn("Not using an Anthropic profiles dir that other users can read", "dir", dir)
		return false
	}
	return true
}

// LoadAnthropicProfiles lists the profile credential files in dir, sorted by
// name and capped at MaxAnthropicAccounts.
//
// Only regular files count: a symlink to a Claude login's own credentials
// would let a profile agent spend that login's one-time refresh token and
// sign Claude Code out. The dir and every profile are made private, since a
// copied credentials file is often world-readable.
func LoadAnthropicProfiles(dir string, logger *slog.Logger) []AnthropicAccountProfile {
	if logger == nil {
		logger = slog.Default()
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		if err == nil {
			logger.Warn("Ignoring Anthropic profiles dir that is a symlink or not a directory", "dir", dir)
		}
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	if !makePrivate(dir, 0o700, logger) {
		logger.Warn("Ignoring Anthropic profiles dir that other users can read", "dir", dir)
		return nil
	}
	var profiles []AnthropicAccountProfile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if !e.Type().IsRegular() {
			logger.Warn("Ignoring Anthropic profile that is not a regular file (symlinks are not followed)", "file", e.Name())
			continue
		}
		name, ok := NormalizeAnthropicAccountName(strings.TrimSuffix(e.Name(), ".json"))
		if !ok || name+".json" != e.Name() {
			logger.Warn("Ignoring Anthropic profile with invalid file name", "file", e.Name())
			continue
		}
		path := filepath.Join(dir, e.Name())
		if ReadAnthropicProfileCredentials(path) == nil {
			logger.Warn("Ignoring Anthropic profile without an access token", "account", name)
			continue
		}
		if !makePrivate(path, 0o600, logger) {
			logger.Warn("Ignoring Anthropic profile that other users can read", "account", name)
			continue
		}
		profiles = append(profiles, AnthropicAccountProfile{Name: name, Path: path})
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	if len(profiles) > MaxAnthropicAccounts {
		logger.Warn("Too many Anthropic accounts, extra profiles ignored", "max", MaxAnthropicAccounts, "found", len(profiles))
		profiles = profiles[:MaxAnthropicAccounts]
	}
	return profiles
}

// SkipLocalLoginProfiles drops profiles that hold a current access or
// refresh token of a Claude login on this machine (localTokens). Such a
// profile is a copy of a login onWatch already tracks, and refreshing it
// would spend that login's one-time refresh token and sign Claude Code out.
func SkipLocalLoginProfiles(profiles []AnthropicAccountProfile, localTokens []string, logger *slog.Logger) []AnthropicAccountProfile {
	if logger == nil {
		logger = slog.Default()
	}
	local := make(map[string]bool, len(localTokens))
	for _, tok := range localTokens {
		if tok = strings.TrimSpace(tok); tok != "" {
			local[tok] = true
		}
	}
	out := profiles[:0:0]
	for _, prof := range profiles {
		if creds := ReadAnthropicProfileCredentials(prof.Path); creds != nil && (local[creds.AccessToken] || local[creds.RefreshToken]) {
			logger.Warn("Ignoring Anthropic profile that holds the token of a Claude login on this machine; that login is tracked already", "account", prof.Name)
			continue
		}
		out = append(out, prof)
	}
	return out
}

// DropDuplicateAnthropicProfiles keeps one profile per set of tokens: two
// profiles holding the same refresh (or access) token would each spend the
// same one-time refresh token. The first by name is kept.
func DropDuplicateAnthropicProfiles(profiles []AnthropicAccountProfile, logger *slog.Logger) []AnthropicAccountProfile {
	if logger == nil {
		logger = slog.Default()
	}
	seen := map[string]string{}
	out := profiles[:0:0]
	for _, prof := range profiles {
		creds := ReadAnthropicProfileCredentials(prof.Path)
		if creds == nil {
			continue
		}
		dup := ""
		for _, tok := range []string{creds.AccessToken, creds.RefreshToken} {
			if tok != "" && seen[tok] != "" {
				dup = seen[tok]
			}
		}
		if dup != "" {
			logger.Warn("Ignoring Anthropic profile that holds the same tokens as another profile", "account", prof.Name, "same_as", dup)
			continue
		}
		for _, tok := range []string{creds.AccessToken, creds.RefreshToken} {
			if tok != "" {
				seen[tok] = prof.Name
			}
		}
		out = append(out, prof)
	}
	return out
}

// AnthropicProfileRefreshGuard returns a check run before every OAuth refresh
// of a profile account, with the refresh token about to be spent ("" checks
// the one in the profile file). It refuses while that token, or the profile's
// access token, is also held by a Claude login on this machine (localTokens
// returns their current access and refresh tokens) or by another profile:
// spending it would sign that login out, or break the other profile. It also
// refuses when the profile cannot be read, since ownership cannot be checked
// then. Startup checks cannot catch an overlap that appears later, so it runs
// each time.
func AnthropicProfileRefreshGuard(prof AnthropicAccountProfile, all []AnthropicAccountProfile, localTokens func() []string, logger *slog.Logger) func(refreshToken string) bool {
	if logger == nil {
		logger = slog.Default()
	}
	return func(refreshToken string) bool {
		creds := ReadAnthropicProfileCredentials(prof.Path)
		if creds == nil {
			logger.Warn("Not refreshing an Anthropic profile that cannot be read", "account", prof.Name)
			return false
		}
		if refreshToken == "" {
			refreshToken = creds.RefreshToken
		}
		ours := map[string]bool{}
		for _, tok := range []string{refreshToken, creds.AccessToken} {
			if tok != "" {
				ours[tok] = true
			}
		}
		if localTokens != nil {
			for _, tok := range localTokens() {
				if tok != "" && ours[tok] {
					logger.Warn("Not refreshing an Anthropic profile whose tokens a Claude login on this machine also holds", "account", prof.Name)
					return false
				}
			}
		}
		for _, other := range all {
			if other.Path == prof.Path {
				continue
			}
			oc := ReadAnthropicProfileCredentials(other.Path)
			if oc == nil {
				continue
			}
			for _, tok := range []string{oc.AccessToken, oc.RefreshToken} {
				if tok != "" && ours[tok] {
					logger.Warn("Not refreshing an Anthropic profile whose tokens another profile also holds", "account", prof.Name, "other", other.Name)
					return false
				}
			}
		}
		return true
	}
}

// makePrivate sets path to mode when group or other users have any access,
// and reports whether path is private afterwards. Windows ignores the mode
// bits, so it is a no-op there.
func makePrivate(path string, mode os.FileMode, logger *slog.Logger) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if info.Mode().Perm()&0o077 == 0 {
		return true
	}
	if err := os.Chmod(path, mode); err != nil {
		logger.Warn("Could not make an Anthropic profile private", "file", filepath.Base(path), "error", err)
		return false
	}
	return true
}

// anthropicProfileLabel is the account's display label: its name, plus the
// plan when the credentials file records one (Claude Code writes
// subscriptionType and rateLimitTier).
func anthropicProfileLabel(prof AnthropicAccountProfile) string {
	oauth, _ := readAnthropicProfileOAuth(prof.Path)
	if plan := claudePlanName(oauth.RateLimitTier, oauth.SubscriptionType); plan != "" {
		return prof.Name + " (" + plan + ")"
	}
	return prof.Name
}

// NewAnthropicProfileAgent builds the agent that polls one profile account. It
// records the account (keyed by profile name, so a restart keeps its history)
// and returns the agent with that account's tracker.
//
// The agent polls the usage API only: the statusline, session tracking, the
// Claude Code guard and the quota starter all belong to the local login. It
// polls no more often than the read-only login poller, which stays well
// inside the usage API's per-token limit, so a refresh to get past a rate
// limit is rare.
func NewAnthropicProfileAgent(prof AnthropicAccountProfile, st *store.Store, interval time.Duration, logger *slog.Logger, opts ...api.AnthropicOption) (*AnthropicAgent, *tracker.AnthropicTracker, error) {
	if logger == nil {
		logger = slog.Default()
	}
	creds := ReadAnthropicProfileCredentials(prof.Path)
	if creds == nil {
		return nil, nil, fmt.Errorf("anthropic profile %s has no access token", prof.Name)
	}
	label := anthropicProfileLabel(prof)
	accountID, err := st.EnsureAnthropicAccount(anthropicProfileExternalPrefix+prof.Name, label, false)
	if err != nil {
		return nil, nil, fmt.Errorf("anthropic profile %s: %w", prof.Name, err)
	}
	if interval < anthropicLoginPollInterval {
		interval = anthropicLoginPollInterval
	}
	logger = logger.With("anthropic_account", prof.Name)
	tr := tracker.NewAnthropicTrackerForAccount(st, logger, accountID)
	ag := NewAnthropicAgent(api.NewAnthropicClient(creds.AccessToken, logger, opts...), st, tr, interval, logger, nil)
	ag.SetAccount(accountID, label, fmt.Sprintf(
		"Replace the token in %s/%s.json, or set %s%s and restart onWatch.",
		AnthropicProfilesDirName, prof.Name, anthropicTokenEnvPrefix, strings.ToUpper(prof.Name)))
	path := prof.Path
	ag.SetTokenRefresh(func() string {
		if c := ReadAnthropicProfileCredentials(path); c != nil {
			return c.AccessToken
		}
		return ""
	})
	ag.SetCredentialsRefresh(func() *api.AnthropicCredentials {
		return ReadAnthropicProfileCredentials(path)
	})
	ag.SetCredentialsWriter(func(accessToken, refreshToken string, expiresIn int) error {
		return WriteAnthropicProfileCredentials(path, accessToken, refreshToken, expiresIn)
	})
	ag.SetCCDetectionEnabled(false)
	return ag, tr, nil
}
