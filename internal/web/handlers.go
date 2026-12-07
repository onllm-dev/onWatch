package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/agent"
	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/menubar"
	"github.com/onllm-dev/onwatch/v2/internal/metrics"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
	"github.com/onllm-dev/onwatch/v2/internal/update"
)

// Login error codes for whitelisting - prevents XSS and information leakage
const (
	LoginErrorInvalid   = "invalid"
	LoginErrorExpired   = "expired"
	LoginErrorRequired  = "required"
	LoginErrorRateLimit = "ratelimit"
)

// loginErrors maps whitelisted error codes to user-friendly messages
var loginErrors = map[string]string{
	LoginErrorInvalid:   "Invalid username or password",
	LoginErrorExpired:   "Session expired, please log in again",
	LoginErrorRequired:  "Authentication required",
	LoginErrorRateLimit: "Too many login attempts. Please try again later.",
}

// Webhook limits enforced when settings are saved. The timeout and retry caps
// mirror the sender's own clamps in internal/notify so the UI reports a clear
// validation error instead of silently accepting a value that gets reduced.
const (
	maxWebhookHeaders        = 10
	maxWebhookHeaderNameLen  = 64
	maxWebhookHeaderValueLen = 512
	maxWebhookTimeoutSeconds = 15
	maxWebhookRetries        = 5
)

// Notifier defines the interface for the notification engine.
// The concrete implementation lives in internal/notify.
type Notifier interface {
	Reload() error
	ConfigureSMTP() error
	ConfigurePush() error
	SendTestEmail() error
	SendTestPush() error
	TestSMTPDiag() (string, error)
	SetEncryptionKey(key string)
	GetVAPIDPublicKey() string
	ConfigureWebhook() error
	SendTestWebhook() error
}

// ProviderAgentController controls provider agent runtime lifecycle.
type ProviderAgentController interface {
	Start(key string) error
	Stop(key string)
	IsRunning(key string) bool
}

// ProviderStatus represents one provider's runtime/config status.
type ProviderStatus struct {
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Configured       bool   `json:"configured"`
	AutoDetectable   bool   `json:"autoDetectable"`
	PollingEnabled   bool   `json:"pollingEnabled"`
	DashboardVisible bool   `json:"dashboardVisible"`
	IsPolling        bool   `json:"isPolling"`
}

// MiniMaxAccountReloader is called to hot-reload MiniMax agents after account CRUD.
type MiniMaxAccountReloader interface {
	Reload()
}

// CodexPauseReporter reports which Codex accounts are paused pending
// re-authentication, keyed by database account ID (issue #147).
type CodexPauseReporter interface {
	PausedAccounts() map[int64]agent.CodexPauseState
}

// Handler handles HTTP requests for the web dashboard
type Handler struct {
	store              *store.Store
	zenmuxUsageMu      sync.Mutex
	zenmuxUsageLast    time.Time
	zenmuxUsageBusy    bool
	zenmuxUsageFetch   func(context.Context, string, api.ZenmuxUsageQuery) (*api.ZenmuxUsage, error)
	tracker            *tracker.Tracker
	zaiTracker         *tracker.ZaiTracker
	anthropicTracker   *tracker.AnthropicTracker
	copilotTracker     *tracker.CopilotTracker
	codexTracker       *tracker.CodexTracker
	antigravityTracker *tracker.AntigravityTracker
	minimaxTracker     *tracker.MiniMaxTracker
	geminiTracker      *tracker.GeminiTracker
	openrouterTracker  *tracker.OpenRouterTracker
	moonshotTracker    *tracker.MoonshotTracker
	deepseekTracker    *tracker.DeepSeekTracker
	cursorTracker      *tracker.CursorTracker
	grokTracker        *tracker.GrokTracker
	kimiTracker        *tracker.KimiTracker
	opencodeTracker    *tracker.OpenCodeTracker
	ollamaTracker      *tracker.OllamaTracker
	museTracker        *tracker.MuseTracker
	commandCodeTracker *tracker.CommandCodeTracker
	alibabaTracker     *tracker.AlibabaTracker
	updater            *update.Updater
	notifier           Notifier
	agentManager       ProviderAgentController
	minimaxAgentMgr    MiniMaxAccountReloader
	alibabaAgentMgr    AlibabaAccountReloader
	logger             *slog.Logger
	dashboardTmpl      *template.Template
	loginTmpl          *template.Template
	settingsTmpl       *template.Template
	sessions           *SessionStore
	config             *config.Config
	metrics            *metrics.Metrics
	version            string
	codexPauseReporter CodexPauseReporter
	// pollStatus is the agent-side last-poll-outcome registry (classes only,
	// never raw error text) used to explain stale menubar cards.
	pollStatus        *agent.PollStatusRegistry
	menubarSettingsMu sync.Mutex
	// menubarLastGood holds the last successfully built card per menubar card
	// ID (one entry per provider, or per account for Codex/MiniMax). When a
	// provider's storage read fails, the snapshot serves this card unchanged -
	// including its original updated_at_time - so a client's age keeps counting
	// up instead of the card vanishing or turning into a fake-fresh zero.
	// Bounded by the number of provider cards.
	menubarLastGoodMu sync.Mutex
	menubarLastGood   map[string]menubar.ProviderCard
	// menubarQuotas remembers the last-seen capture time of every quota that
	// has appeared on a card. A quota's time is used from the current payload
	// while it is present; the remembered value is used only when that quota
	// has disappeared from the payload (aged out of the builder's query
	// window). The entry is dropped once every quota is back, and after
	// menubarQuotaMemoryBound of continuous absence so a removed quota cannot
	// pin the card's age until restart. Bounded by the number of cards and
	// quotas and pruned with the last-good cache.
	menubarQuotas map[string]map[string]time.Time
	// menubarQuotaMissing records when a quota was first absent from a
	// payload, so a permanently removed quota stops pinning the card's age
	// after menubarQuotaMemoryBound. Pruned with the quota map.
	menubarQuotaMissing map[string]map[string]time.Time
	// menubarSnapshotData caches the last successfully built data so the
	// summary, tray-title and preferences endpoints can answer without
	// rebuilding roughly 60-90 SQL statements on every request. Only one build
	// runs at a time.
	menubarSnapshotMu    sync.Mutex
	menubarSnapshotData  menubarBuiltData
	menubarSnapshotAt    time.Time
	menubarSnapshotGen   uint64
	menubarSnapshotBuild *menubarSnapshotBuild
	menubarBuildMu       sync.Mutex
	// menubarLastSettings is the last settings read that succeeded. When a
	// later read fails, a snapshot can still be built from it (gap A) instead
	// of answering 500.
	menubarLastSettingsMu sync.Mutex
	menubarLastSettings   *menubar.Settings
	// Test and diagnostics hooks. Nil in production.
	menubarNow            func() time.Time
	menubarBuildHook      func(context.Context) (menubarBuiltData, error)
	menubarJoinHook       func()
	menubarAfterBuildHook func(*menubar.Snapshot, error)
	// menubarBuildAcquiredHook runs once a build goroutine has acquired
	// menubarBuildMu, with the generation the build was created for and whether
	// it is still current (runs queries) or already superseded (skips them). It
	// is called with menubarBuildMu held, so the hook must not block. Tests use
	// it to synchronise with the serialised build queue instead of relying on
	// mutex handoff order.
	menubarBuildAcquiredHook func(generation uint64, ran bool)
	// menubarBuildRegisteredHook runs when a build becomes the registered
	// in-flight build, before its goroutine has necessarily acquired the build
	// mutex. It is called with menubarSnapshotMu held, so the hook must not
	// block (a buffered channel send is fine). Tests use it to wait for an
	// exact generation to be registered.
	menubarBuildRegisteredHook func(generation uint64)
	// menubarProvidersBuildHook counts entries into the provider build, so a
	// test can prove the preferences endpoint never starts its own.
	menubarProvidersBuildHook func()
	menubarFreshFor           time.Duration
	menubarWaitFor            time.Duration
	menubarNoCacheFor         time.Duration
	// menubarLastBuildEnd is the unix-nano time the last build finished
	// (success or failure); background builds keep menubarMinRebuildGap apart.
	menubarLastBuildEnd atomic.Int64
	// menubarRebuildGapFor overrides menubarMinRebuildGap in tests; negative
	// disables it.
	menubarRebuildGapFor time.Duration
	// responses caches dashboard aggregate responses until the provider they
	// cover polls again (see response_cache.go).
	responses *responseCache
	// menubarLastRequest is the unix-nano time of the last menubar snapshot
	// request; background prebuilds run only while a client is active.
	menubarLastRequest atomic.Int64
	// menubarPrebuildPending coalesces poll-driven prebuilds.
	menubarPrebuildPending atomic.Bool
	smtpTestMu             sync.Mutex
	smtpTestLastSent       time.Time
	webhookTestMu          sync.Mutex
	webhookTestLastSent    time.Time
	pushTestMu             sync.Mutex
	pushTestLastSent       time.Time
	rateLimiter            *LoginRateLimiter // Per-IP rate limiting for login attempts
}

// DefaultCodexAccountID is the default account ID for single-account setups.
const DefaultCodexAccountID int64 = 1

// codexSnapshotStaleAfter is how old a Codex snapshot may be before the
// dashboard marks it stale. The poll interval is one minute, so anything much
// older means the account is not being polled (paused, orphaned, or offline).
const codexSnapshotStaleAfter = 15 * time.Minute

// snapshotStale reports whether a snapshot captured at capturedAt is too old to
// present as live data. A zero capturedAt is treated as not stale.
func snapshotStale(now, capturedAt time.Time) bool {
	if capturedAt.IsZero() {
		return false
	}
	return now.Sub(capturedAt) > codexSnapshotStaleAfter
}

// parseCodexAccountID extracts the account ID from query params, defaulting to 1.
func parseCodexAccountID(r *http.Request) int64 {
	accountStr := r.URL.Query().Get("account")
	if accountStr == "" {
		return DefaultCodexAccountID
	}
	accountID, err := strconv.ParseInt(accountStr, 10, 64)
	if err != nil || accountID <= 0 {
		return DefaultCodexAccountID
	}
	return accountID
}

// CodexProfile represents a saved Codex credential profile (mirrors agent.CodexProfile).
type CodexProfile struct {
	Name      string    `json:"name"`
	AccountID string    `json:"account_id"`
	UserID    string    `json:"user_id"`
	SavedAt   time.Time `json:"saved_at"`
	Tokens    struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	} `json:"tokens"`
	APIKey string `json:"api_key,omitempty"`
}

type codexRefreshAuthCredentials struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string
	APIKey       string
}

// validProfileName checks if a profile name is valid (alphanumeric, hyphen, underscore).
var validProfileName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// codexProfilesDir returns the directory for storing Codex profiles.
func codexProfilesDir() string {
	// Docker: use /data
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "/data/codex-profiles"
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return "/data/codex-profiles"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".onwatch", "data", "codex-profiles")
}

// codexCompositeExternalID returns a composite external ID for deduplication.
func codexCompositeExternalID(accountID, userID string) string {
	if strings.TrimSpace(accountID) == "" {
		return ""
	}
	creds := &api.CodexCredentials{AccountID: accountID, UserID: userID}
	return creds.CompositeExternalID()
}

// codexCredUserID extracts the user ID from Codex credentials.
func codexCredUserID(creds *api.CodexCredentials) string {
	if creds == nil {
		return ""
	}
	if strings.TrimSpace(creds.UserID) != "" {
		return strings.TrimSpace(creds.UserID)
	}
	return api.ParseIDTokenUserID(creds.IDToken)
}

// codexRefreshUserID extracts the user ID from refresh credentials.
func codexRefreshUserID(creds *codexRefreshAuthCredentials) string {
	if creds == nil {
		return ""
	}
	return api.ParseIDTokenUserID(creds.IDToken)
}

// isDuplicateCodexProfile checks if a profile matches the given credentials.
func isDuplicateCodexProfile(profile CodexProfile, creds *api.CodexCredentials) bool {
	if strings.TrimSpace(profile.Name) == "" || creds == nil {
		return false
	}
	targetComposite := codexCompositeExternalID(creds.AccountID, codexCredUserID(creds))
	existingComposite := codexProfileCompositeExternalID(profile)
	if targetComposite != "" && existingComposite != "" {
		return existingComposite == targetComposite
	}
	existingUser := strings.TrimSpace(profile.UserID)
	if existingUser == "" {
		existingUser = api.ParseIDTokenUserID(profile.Tokens.IDToken)
	}
	newUser := codexCredUserID(creds)
	if existingUser == "" && newUser == "" {
		return false
	}
	if existingUser != "" && newUser != "" && existingUser == newUser {
		return true
	}
	return false
}

func codexProfileCompositeExternalID(profile CodexProfile) string {
	userID := strings.TrimSpace(profile.UserID)
	if userID == "" {
		userID = api.ParseIDTokenUserID(profile.Tokens.IDToken)
	}
	return codexCompositeExternalID(profile.AccountID, userID)
}

// listCodexProfiles returns all saved Codex profiles from disk.
func listCodexProfiles() ([]CodexProfile, error) {
	profilesDir := codexProfilesDir()
	if profilesDir == "" {
		return nil, fmt.Errorf("could not determine profiles directory")
	}
	entries, err := os.ReadDir(profilesDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read profiles directory: %w", err)
	}
	var profiles []CodexProfile
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		profilePath := filepath.Join(profilesDir, entry.Name())
		profile, err := loadCodexProfile(profilePath)
		if err != nil {
			continue
		}
		profiles = append(profiles, *profile)
	}
	return profiles, nil
}

// loadCodexProfile loads a single Codex profile from disk.
func loadCodexProfile(path string) (*CodexProfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var profile CodexProfile
	if err := json.Unmarshal(data, &profile); err != nil {
		return nil, err
	}
	if profile.Name == "" {
		base := filepath.Base(path)
		profile.Name = strings.TrimSuffix(base, ".json")
	}
	if strings.TrimSpace(profile.UserID) == "" {
		profile.UserID = api.ParseIDTokenUserID(profile.Tokens.IDToken)
	}
	return &profile, nil
}

// CodexProfiles handles profile management for Codex.
// GET /api/codex/profiles - list all profiles
// POST /api/codex/profiles - save current auth as a new profile (body: {name: "xxx"})
// DELETE /api/codex/profiles?name=xxx - delete a profile
// POST /api/codex/profiles/refresh?name=xxx - refresh a profile from current auth
func (h *Handler) CodexProfiles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.codexProfilesList(w, r)
	case http.MethodPost:
		// Check if this is a refresh request
		if r.URL.Query().Get("refresh") != "" {
			h.codexProfileRefresh(w, r)
		} else {
			h.codexProfileSave(w, r)
		}
	case http.MethodDelete:
		h.codexProfileDelete(w, r)
	default:
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// codexProfilesList returns all Codex profiles/accounts from the database.
func (h *Handler) codexProfilesList(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"profiles": []interface{}{}})
		return
	}

	accounts, err := h.store.QueryProviderAccounts("codex")
	if err != nil {
		h.logger.Error("failed to query Codex profiles", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query profiles")
		return
	}

	profiles := make([]map[string]interface{}, 0, len(accounts))
	for _, acc := range accounts {
		p := map[string]interface{}{
			"id":        acc.ID,
			"name":      acc.Name,
			"createdAt": acc.CreatedAt.Format(time.RFC3339),
		}
		if acc.DeletedAt != nil {
			p["deletedAt"] = acc.DeletedAt.Format(time.RFC3339)
		}
		profiles = append(profiles, p)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{"profiles": profiles})
}

// codexProfileSave saves the current Codex auth as a new profile.
func (h *Handler) codexProfileSave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		respondError(w, http.StatusBadRequest, "profile name is required")
		return
	}
	if !validProfileName.MatchString(req.Name) {
		respondError(w, http.StatusBadRequest, "invalid profile name: use only letters, numbers, hyphens, and underscores")
		return
	}

	// Detect current Codex credentials
	creds := api.DetectCodexCredentials(h.logger)
	if creds == nil || (creds.AccessToken == "" && creds.APIKey == "") {
		respondError(w, http.StatusBadRequest, "no Codex credentials found. Run 'codex auth' first to authenticate")
		return
	}

	// Determine profiles directory
	profilesDir := codexProfilesDir()
	if profilesDir == "" {
		respondError(w, http.StatusInternalServerError, "could not determine profiles directory")
		return
	}
	if err := os.MkdirAll(profilesDir, 0o700); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create profiles directory")
		return
	}

	profilePath := filepath.Join(profilesDir, req.Name+".json")
	if _, err := os.Stat(profilePath); err == nil {
		respondError(w, http.StatusConflict, "profile already exists")
		return
	}

	// Check for duplicate accounts
	existingProfiles, err := listCodexProfiles()
	if err != nil {
		h.logger.Warn("failed to list existing profiles for duplicate check", "error", err)
	}
	for _, p := range existingProfiles {
		if isDuplicateCodexProfile(p, creds) {
			respondError(w, http.StatusConflict, "account "+creds.AccountID+" is already saved as profile "+p.Name)
			return
		}
	}

	profile := CodexProfile{
		Name:      req.Name,
		AccountID: creds.AccountID,
		UserID:    codexCredUserID(creds),
		SavedAt:   time.Now().UTC(),
		APIKey:    creds.APIKey,
	}
	profile.Tokens.AccessToken = creds.AccessToken
	profile.Tokens.RefreshToken = creds.RefreshToken
	profile.Tokens.IDToken = creds.IDToken

	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to marshal profile")
		return
	}
	if err := os.WriteFile(profilePath, data, 0o600); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to write profile")
		return
	}

	// Ensure profile is active in the database
	if h.store != nil {
		externalID := codexCompositeExternalID(profile.AccountID, profile.UserID)
		if externalID == "" {
			externalID = profile.AccountID
		}
		h.store.GetOrCreateProviderAccountByExternalID("codex", req.Name, externalID)
		h.invalidateMenubarSnapshot()
	}

	respondJSON(w, http.StatusCreated, map[string]interface{}{
		"message":   "profile saved",
		"name":      req.Name,
		"accountID": creds.AccountID,
	})
}

// codexProfileDelete deletes a Codex profile.
func (h *Handler) codexProfileDelete(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		respondError(w, http.StatusBadRequest, "profile name is required")
		return
	}
	if !validProfileName.MatchString(name) {
		respondError(w, http.StatusBadRequest, "invalid profile name")
		return
	}

	profilesDir := codexProfilesDir()
	if profilesDir == "" {
		respondError(w, http.StatusInternalServerError, "could not determine profiles directory")
		return
	}

	profilePath := filepath.Join(profilesDir, name+".json")
	if _, err := os.Stat(profilePath); os.IsNotExist(err) {
		respondError(w, http.StatusNotFound, "profile not found")
		return
	}

	if err := os.Remove(profilePath); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete profile")
		return
	}

	// Mark profile as deleted in database
	if h.store != nil {
		h.store.MarkProviderAccountDeleted("codex", name)
		h.invalidateMenubarSnapshot()
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"message": "profile deleted",
		"name":    name,
	})
}

// codexProfileRefresh refreshes a profile with current Codex auth.
func (h *Handler) codexProfileRefresh(w http.ResponseWriter, r *http.Request) {
	// JS sends ?refresh=profileName, fall back to ?name= for direct API callers
	name := r.URL.Query().Get("refresh")
	if name == "" {
		name = r.URL.Query().Get("name")
	}
	if name == "" {
		respondError(w, http.StatusBadRequest, "profile name is required")
		return
	}
	if !validProfileName.MatchString(name) {
		respondError(w, http.StatusBadRequest, "invalid profile name")
		return
	}

	profilesDir := codexProfilesDir()
	if profilesDir == "" {
		respondError(w, http.StatusInternalServerError, "could not determine profiles directory")
		return
	}

	profilePath := filepath.Join(profilesDir, name+".json")
	if _, err := os.Stat(profilePath); os.IsNotExist(err) {
		respondError(w, http.StatusNotFound, "profile not found")
		return
	}

	// Load current auth from Codex auth.json or opencode-codex auth.json.
	// DetectCodexCredentials unifies both shapes (Codex wins when both exist).
	detected := api.DetectCodexCredentials(h.logger)
	if detected == nil || strings.TrimSpace(detected.AccessToken) == "" {
		respondError(w, http.StatusBadRequest, "cannot read auth: run 'codex auth' or 'opencode auth login' first")
		return
	}

	creds := &codexRefreshAuthCredentials{
		AccessToken:  strings.TrimSpace(detected.AccessToken),
		RefreshToken: strings.TrimSpace(detected.RefreshToken),
		IDToken:      strings.TrimSpace(detected.IDToken),
		AccountID:    strings.TrimSpace(detected.AccountID),
		APIKey:       strings.TrimSpace(detected.APIKey),
	}

	// Load existing profile
	existing, err := loadCodexProfile(profilePath)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "cannot read profile")
		return
	}

	// Check account override if account IDs differ
	if existing.AccountID != "" && creds.AccountID != "" && existing.AccountID != creds.AccountID {
		respondError(w, http.StatusConflict, "current auth is for account "+creds.AccountID+" but profile is linked to "+existing.AccountID+". Delete and re-save to change accounts.")
		return
	}

	// Update profile
	profile := *existing
	profile.AccountID = creds.AccountID
	profile.UserID = codexRefreshUserID(creds)
	profile.SavedAt = time.Now().UTC()
	profile.Tokens.AccessToken = creds.AccessToken
	profile.Tokens.RefreshToken = creds.RefreshToken
	profile.Tokens.IDToken = creds.IDToken
	if creds.APIKey != "" {
		profile.APIKey = creds.APIKey
	}

	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to marshal profile")
		return
	}
	if err := os.WriteFile(profilePath, data, 0o600); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to write profile")
		return
	}

	// Ensure the profile is active in the database (undelete if previously deleted)
	if h.store != nil {
		externalID := codexCompositeExternalID(profile.AccountID, profile.UserID)
		if externalID == "" {
			externalID = profile.AccountID
		}
		h.store.GetOrCreateProviderAccountByExternalID("codex", name, externalID)
		h.invalidateMenubarSnapshot()
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"message":   "profile refreshed",
		"name":      name,
		"accountID": creds.AccountID,
	})
}

// menubarAccountUsage pairs one account's current payload with the outcome of
// the storage read that built it, so the menubar can serve its last good card
// instead of an empty payload when that read failed.
type menubarAccountUsage struct {
	Usage   map[string]interface{}
	ReadOK  bool
	HasData bool
}

func (h *Handler) codexUsageAccounts() []map[string]interface{} {
	usages, _ := h.codexUsageAccountsOK()
	accounts := make([]map[string]interface{}, 0, len(usages))
	for _, usage := range usages {
		accounts = append(accounts, usage.Usage)
	}
	return accounts
}

// codexUsageAccountsOK is codexUsageAccounts with an explicit enumeration
// outcome and the read outcome of each account's builder. enumerated is false
// only when the account list itself could not be read; callers that cache
// per-account data must then keep their known accounts and prune nothing.
func (h *Handler) codexUsageAccountsOK() (accounts []menubarAccountUsage, enumerated bool) {
	if h.store == nil {
		return nil, true
	}

	// Only return active (non-deleted) accounts for dashboard rendering
	rows, err := h.store.QueryActiveProviderAccounts("codex")
	if err != nil {
		h.logger.Error("failed to query Codex accounts", "error", err)
		return nil, false
	}
	if len(rows) == 0 {
		rows = []store.ProviderAccount{
			{ID: DefaultCodexAccountID, Name: "default"},
		}
	}

	accounts = make([]menubarAccountUsage, 0, len(rows))
	for _, acc := range rows {
		usage, readOK, hasData := h.buildCodexCurrentOK(acc.ID)
		usage["accountId"] = acc.ID
		usage["accountName"] = acc.Name
		usage["id"] = acc.ID
		usage["name"] = acc.Name
		accounts = append(accounts, menubarAccountUsage{Usage: usage, ReadOK: readOK, HasData: hasData})
	}
	return accounts, true
}

func codexUsageAccountID(usage map[string]interface{}) int64 {
	if usage == nil {
		return DefaultCodexAccountID
	}
	switch v := usage["accountId"].(type) {
	case int64:
		if v > 0 {
			return v
		}
	case int:
		if v > 0 {
			return int64(v)
		}
	case float64:
		if v > 0 {
			return int64(v)
		}
	}
	return DefaultCodexAccountID
}

func codexUsageAccountName(usage map[string]interface{}) string {
	if usage == nil {
		return ""
	}
	name, _ := usage["accountName"].(string)
	return name
}

func codexIsFreePlan(planType string) bool {
	return strings.EqualFold(strings.TrimSpace(planType), "free")
}

func codexNormalizedQuotaName(planType, quotaName string) string {
	if codexIsFreePlan(planType) && quotaName == "five_hour" {
		return "seven_day"
	}
	return quotaName
}

func codexNormalizeQuotasForPlan(planType string, quotas []api.CodexQuota) []api.CodexQuota {
	if len(quotas) == 0 {
		return quotas
	}
	out := make([]api.CodexQuota, 0, len(quotas))
	indexByName := make(map[string]int, len(quotas))
	for _, q := range quotas {
		normalized := q
		normalized.Name = codexNormalizedQuotaName(planType, q.Name)
		if idx, exists := indexByName[normalized.Name]; exists {
			// Keep the stronger sample if a legacy + normalized key collide.
			if normalized.Utilization >= out[idx].Utilization {
				out[idx] = normalized
			}
			continue
		}
		indexByName[normalized.Name] = len(out)
		out = append(out, normalized)
	}
	return out
}

// CodexUsage returns Codex usage for a single account by default, or all accounts with ?all=true.
func (h *Handler) CodexUsage(w http.ResponseWriter, r *http.Request) {
	all := strings.EqualFold(r.URL.Query().Get("all"), "true")
	if all {
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"accounts": h.codexUsageAccounts(),
		})
		return
	}

	accountID := parseCodexAccountID(r)
	response := h.buildCodexCurrent(accountID)
	response["accountId"] = accountID
	respondJSON(w, http.StatusOK, response)
}

// CodexAccountsUsage returns Codex usage across all configured accounts.
func (h *Handler) CodexAccountsUsage(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"accounts": h.codexUsageAccounts(),
	})
}

// NewHandler creates a new Handler instance
func NewHandler(store *store.Store, tracker *tracker.Tracker, logger *slog.Logger, sessions *SessionStore, cfg *config.Config, zaiTracker ...*tracker.ZaiTracker) *Handler {
	if logger == nil {
		logger = slog.Default()
	}

	// Parse dashboard template (layout + dashboard)
	dashboardTmpl, err := template.New("").Funcs(recoveryTemplateFuncs).Funcs(peakHoursTemplateFuncs).Funcs(assetTemplateFuncs).ParseFS(templatesFS, "templates/layout.html", "templates/dashboard.html")
	if err != nil {
		logger.Error("failed to parse dashboard template", "error", err)
		dashboardTmpl = template.New("empty")
	}

	// Parse login template (layout + login)
	loginTmpl, err := template.New("").Funcs(recoveryTemplateFuncs).Funcs(peakHoursTemplateFuncs).Funcs(assetTemplateFuncs).ParseFS(templatesFS, "templates/layout.html", "templates/login.html")
	if err != nil {
		logger.Error("failed to parse login template", "error", err)
		loginTmpl = template.New("empty")
	}

	// Parse settings template (layout + settings)
	settingsTmpl, err := template.New("").Funcs(recoveryTemplateFuncs).Funcs(peakHoursTemplateFuncs).Funcs(assetTemplateFuncs).ParseFS(templatesFS, "templates/layout.html", "templates/settings.html")
	if err != nil {
		logger.Error("failed to parse settings template", "error", err)
		settingsTmpl = template.New("empty")
	}

	h := &Handler{
		responses:     newResponseCache(),
		store:         store,
		tracker:       tracker,
		logger:        logger,
		dashboardTmpl: dashboardTmpl,
		loginTmpl:     loginTmpl,
		settingsTmpl:  settingsTmpl,
		sessions:      sessions,
		config:        cfg,
		metrics:       metrics.New(),
	}
	if len(zaiTracker) > 0 && zaiTracker[0] != nil {
		h.zaiTracker = zaiTracker[0]
	}
	return h
}

// SetVersion sets the version string for display in the dashboard and
// also publishes onwatch_build_info{version=v,...} so scrapers can pin
// alerts to a specific release.
func (h *Handler) SetVersion(v string) {
	h.version = v
	if h.metrics != nil {
		h.metrics.SetBuildInfo(v)
	}
}

// SetAnthropicTracker sets the Anthropic tracker for usage summary enrichment.
func (h *Handler) SetAnthropicTracker(t *tracker.AnthropicTracker) {
	h.anthropicTracker = t
}

// SetCopilotTracker sets the Copilot tracker for usage summary enrichment.
func (h *Handler) SetCopilotTracker(t *tracker.CopilotTracker) {
	h.copilotTracker = t
}

// SetCodexTracker sets the Codex tracker for usage summary enrichment.
func (h *Handler) SetCodexTracker(t *tracker.CodexTracker) {
	h.codexTracker = t
}

// SetAntigravityTracker sets the Antigravity tracker for usage summary enrichment.
func (h *Handler) SetAntigravityTracker(t *tracker.AntigravityTracker) {
	h.antigravityTracker = t
}

// SetMiniMaxTracker sets the MiniMax tracker for usage summary enrichment.
func (h *Handler) SetMiniMaxTracker(t *tracker.MiniMaxTracker) {
	h.minimaxTracker = t
}

// SetGeminiTracker sets the Gemini tracker for usage summary enrichment.
func (h *Handler) SetGeminiTracker(t *tracker.GeminiTracker) {
	h.geminiTracker = t
}

// SetOpenRouterTracker sets the OpenRouter tracker for usage summary enrichment.
func (h *Handler) SetOpenRouterTracker(t *tracker.OpenRouterTracker) {
	h.openrouterTracker = t
}

// SetMoonshotTracker sets the Moonshot tracker for usage summary enrichment.
func (h *Handler) SetMoonshotTracker(t *tracker.MoonshotTracker) {
	h.moonshotTracker = t
}

// SetDeepSeekTracker sets the DeepSeek tracker for usage summary enrichment.
func (h *Handler) SetDeepSeekTracker(t *tracker.DeepSeekTracker) {
	h.deepseekTracker = t
}

// SetCursorTracker sets the Cursor tracker for usage summary enrichment.
func (h *Handler) SetCursorTracker(t *tracker.CursorTracker) {
	h.cursorTracker = t
}

// SetGrokTracker sets the Grok tracker for usage summary enrichment.
func (h *Handler) SetGrokTracker(t *tracker.GrokTracker) {
	h.grokTracker = t
}

// SetAgentManager sets provider agent lifecycle controller.
func (h *Handler) SetAgentManager(m ProviderAgentController) {
	h.agentManager = m
}

// SetUpdater sets the updater for self-update functionality.
func (h *Handler) SetUpdater(u *update.Updater) {
	h.updater = u
}

// SetNotifier sets the notification engine for alert management.
func (h *Handler) SetNotifier(n Notifier) {
	h.notifier = n
}

// getBasePath returns the configured base path, or empty string if not configured.
func (h *Handler) getBasePath() string {
	if h.config != nil {
		return h.config.BasePath
	}
	return ""
}

// getPollIntervalSec returns the poll interval in seconds, defaulting to 120 if not configured.
func (h *Handler) getPollIntervalSec() int {
	if h.config != nil && h.config.PollInterval > 0 {
		return int(h.config.PollInterval.Seconds())
	}
	return 120
}

// GetSessionStore returns the session store for token eviction.
func (h *Handler) GetSessionStore() *SessionStore {
	return h.sessions
}

// SetRateLimiter sets the login rate limiter for brute force protection.
func (h *Handler) SetRateLimiter(l *LoginRateLimiter) {
	h.rateLimiter = l
}

// SetMiniMaxAgentManager sets the MiniMax agent manager for hot-reload on account changes.
func (h *Handler) SetMiniMaxAgentManager(m MiniMaxAccountReloader) {
	h.minimaxAgentMgr = m
}

// SetCodexPauseReporter wires the Codex agent manager so /api/current can flag
// paused accounts that need re-authentication.
func (h *Handler) SetCodexPauseReporter(r CodexPauseReporter) {
	h.codexPauseReporter = r
}

// codexPauseState returns the pause state for an account, if any.
func (h *Handler) codexPauseState(accountID int64) (agent.CodexPauseState, bool) {
	if h.codexPauseReporter == nil {
		return agent.CodexPauseState{}, false
	}
	state, ok := h.codexPauseReporter.PausedAccounts()[accountID]
	return state, ok && state.Paused
}

func (h *Handler) triggerMenubarRefresh() {
	if h == nil {
		return
	}
	// The companion re-fetches the summary; make sure that fetch rebuilds
	// instead of serving the snapshot from before the change that triggered
	// this refresh.
	h.invalidateMenubarSnapshot()
	testMode := false
	if h.config != nil {
		testMode = h.config.TestMode
	}
	if err := menubar.TriggerRefresh(testMode); err != nil {
		h.logger.Debug("menubar refresh trigger failed", "error", err)
	}
}

// SettingsPage renders the settings page.
func (h *Handler) SettingsPage(w http.ResponseWriter, r *http.Request) {
	data := map[string]interface{}{
		"Title":    "Settings",
		"Version":  h.version,
		"BasePath": h.getBasePath(),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := h.settingsTmpl.ExecuteTemplate(w, "layout.html", data); err != nil {
		h.logger.Error("failed to render settings template", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// respondJSON sends a JSON response
func respondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	// Every API response is live quota data; a stale browser cache served as
	// "now" is indistinguishable from fresh data and defeats the age labels
	// (macOS WKWebView was observed serving a day-old menubar summary). This is
	// applied at respondJSON rather than per menubar endpoint because the
	// dashboard has the same problem and no API response here is cacheable;
	// the service worker does not cache /api/ paths, so no other client relied
	// on revalidation.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

// respondError sends an error response
func respondError(w http.ResponseWriter, status int, message string) {
	respondJSON(w, status, map[string]string{"error": message})
}

// isMaxBytesError checks if an error is from http.MaxBytesReader
func isMaxBytesError(err error) bool {
	if err == nil {
		return false
	}
	// MaxBytesReader returns an error with a specific message
	return strings.Contains(err.Error(), "http: request body too large")
}

// sanitizeSMTPError classifies SMTP errors into user-friendly categories
// to prevent information leakage about internal system details
func sanitizeSMTPError(err error) string {
	if err == nil {
		return "SMTP test failed"
	}
	errStr := strings.ToLower(err.Error())

	// Classify errors by type
	switch {
	case strings.Contains(errStr, "select none to allow unencrypted smtp authentication") ||
		strings.Contains(errStr, "server does not offer tls"):
		return "Server requires plaintext SMTP auth. Choose None only if you trust the server and network."
	case strings.Contains(errStr, "authentication") || strings.Contains(errStr, "auth") ||
		strings.Contains(errStr, "username") || strings.Contains(errStr, "password") ||
		strings.Contains(errStr, "535") || strings.Contains(errStr, "530"):
		return "Authentication failed: check username/password"
	case strings.Contains(errStr, "connection") || strings.Contains(errStr, "refused") ||
		strings.Contains(errStr, "timeout") || strings.Contains(errStr, "no such host") ||
		strings.Contains(errStr, "i/o timeout"):
		return "Connection failed: unable to reach SMTP server"
	case strings.Contains(errStr, "tls") || strings.Contains(errStr, "ssl") ||
		strings.Contains(errStr, "certificate") || strings.Contains(errStr, "x509"):
		return "TLS error: try STARTTLS on port 587 or SSL/TLS on port 465"
	default:
		return "SMTP test failed"
	}
}

// parseTimeRange parses a time range string (1h, 6h, 24h, 1d, 7d, 30d)
func parseTimeRange(rangeStr string) (time.Duration, error) {
	if rangeStr == "" {
		return 6 * time.Hour, nil
	}

	switch rangeStr {
	case "1h":
		return time.Hour, nil
	case "6h":
		return 6 * time.Hour, nil
	case "24h", "1d":
		return 24 * time.Hour, nil
	case "7d":
		return 7 * 24 * time.Hour, nil
	case "30d":
		return 30 * 24 * time.Hour, nil
	default:
		return 0, fmt.Errorf("invalid range: %s", rangeStr)
	}
}

// maxChartPoints is the target number of data points for chart responses.
// Charts beyond this density add no visual value on typical displays (~1000px wide)
// but increase JSON size and browser rendering time.
const maxChartPoints = 500

// downsampleStep returns the step size to reduce n items to at most max items.
// Returns 1 if no downsampling is needed.
func downsampleStep(n, max int) int {
	if n <= max || max <= 0 {
		return 1
	}
	return (n + max - 1) / max // ceil division
}

// parseInsightsRange parses the insights range param, defaulting to 7d.
func parseInsightsRange(rangeStr string) time.Duration {
	switch rangeStr {
	case "1d":
		return 24 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour
	default:
		return 7 * 24 * time.Hour // default "7d"
	}
}

// formatDuration formats a duration as a human-readable string (e.g., "4d 11h" or "3h 16m")
func formatDuration(d time.Duration) string {
	if d < 0 {
		return "Resetting..."
	}

	totalHours := int(d.Hours())
	days := totalHours / 24
	hours := totalHours % 24
	minutes := int(d.Minutes()) % 60

	if days > 0 && hours > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	} else if days > 0 {
		return fmt.Sprintf("%dd %dm", days, minutes)
	} else if hours > 0 && minutes > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	} else if hours > 0 {
		return fmt.Sprintf("%dh", hours)
	} else {
		return fmt.Sprintf("%dm", minutes)
	}
}

// putResetCountdown sets timeUntilReset and timeUntilResetSeconds for a reset
// that is until away. A reset already in the past, from a snapshot taken
// before it, reads as "reset due" with resetElapsed set, not as a negative
// countdown that says "Resetting..." until the next poll (#147).
func putResetCountdown(m map[string]interface{}, until time.Duration) {
	if until <= 0 {
		m["timeUntilReset"] = "reset due"
		m["timeUntilResetSeconds"] = int64(0)
		m["resetElapsed"] = true
		return
	}
	m["timeUntilReset"] = formatDuration(until)
	m["timeUntilResetSeconds"] = int64(until.Seconds())
}

// getProviderFromRequest extracts and validates the provider from the request
func (h *Handler) getProviderFromRequest(r *http.Request) (string, error) {
	if h.config == nil {
		return "", fmt.Errorf("configuration not available")
	}

	providers := h.config.AvailableProviders()
	if len(providers) == 0 {
		return "", fmt.Errorf("no providers configured")
	}

	provider := r.URL.Query().Get("provider")
	if provider == "" {
		// Default to first available provider
		return providers[0], nil
	}

	// Normalize provider name
	provider = strings.ToLower(provider)

	// "both" is a virtual provider - allowed when multiple are configured
	if provider == "both" {
		if h.config.HasMultipleProviders() {
			return "both", nil
		}
		return "", fmt.Errorf("'both' requires multiple providers to be configured")
	}

	// Validate provider is available
	if !h.config.HasProvider(provider) {
		return "", fmt.Errorf("provider '%s' is not configured", provider)
	}

	return provider, nil
}

func (h *Handler) providerVisibilitySettings() map[string]interface{} {
	if h.store == nil {
		return map[string]interface{}{}
	}
	visJSON, err := h.store.GetSetting("provider_visibility")
	if err != nil || visJSON == "" {
		return map[string]interface{}{}
	}
	var vis map[string]interface{}
	if err := json.Unmarshal([]byte(visJSON), &vis); err != nil {
		return map[string]interface{}{}
	}
	return vis
}

func (h *Handler) apiIntegrationsVisibilityMap() map[string]bool {
	if h.store == nil {
		return map[string]bool{}
	}
	raw, err := h.store.GetSetting("api_integrations_visibility")
	if err != nil || raw == "" {
		return map[string]bool{}
	}
	var vis map[string]bool
	if err := json.Unmarshal([]byte(raw), &vis); err != nil {
		return map[string]bool{}
	}
	return vis
}

func (h *Handler) apiIntegrationsDashboardVisible() bool {
	vis := h.apiIntegrationsVisibilityMap()
	if dashboard, ok := vis["dashboard"]; ok {
		return dashboard
	}
	return true
}

func (h *Handler) saveAPIIntegrationsVisibility(vis map[string]bool) error {
	if h.store == nil {
		return fmt.Errorf("store not available")
	}
	data, err := json.Marshal(vis)
	if err != nil {
		return err
	}
	if err := h.store.SetSetting("api_integrations_visibility", string(data)); err != nil {
		return err
	}
	// Dashboard visibility gates provider card selection.
	h.invalidateMenubarSnapshot()
	return nil
}

func providerPollingValue(entry interface{}) (bool, bool) {
	switch v := entry.(type) {
	case map[string]interface{}:
		raw, exists := v["polling"]
		if !exists {
			return true, false
		}
		b, ok := raw.(bool)
		return b, ok
	case map[string]bool:
		b, exists := v["polling"]
		return b, exists
	}
	return true, false
}

func providerTelemetryEnabled(visibility map[string]interface{}, providerKey string) bool {
	if visibility == nil {
		return true
	}
	if polling, exists := providerPollingValue(visibility[providerKey]); exists {
		return polling
	}
	return true
}

func codexAccountTelemetryEnabled(visibility map[string]interface{}, accountID int64) bool {
	accountKey := fmt.Sprintf("codex:%d", accountID)
	if polling, exists := providerPollingValue(visibility[accountKey]); exists {
		return polling
	}
	return providerTelemetryEnabled(visibility, "codex")
}

type providerCatalogItem struct {
	Key            string
	Name           string
	Description    string
	AutoDetectable bool
}

func providerCatalog() []providerCatalogItem {
	return []providerCatalogItem{
		{Key: "anthropic", Name: "Anthropic", Description: "Claude Code usage tracking", AutoDetectable: true},
		{Key: "synthetic", Name: "Synthetic", Description: "Synthetic API quota monitoring"},
		{Key: "zai", Name: "Z.ai", Description: "Z.ai API usage tracking"},
		{Key: "copilot", Name: "Copilot", Description: "GitHub Copilot premium request tracking"},
		{Key: "codex", Name: "Codex", Description: "OpenAI Codex usage tracking", AutoDetectable: true},
		{Key: "antigravity", Name: "Antigravity", Description: "Antigravity model usage tracking", AutoDetectable: true},
		{Key: "minimax", Name: "MiniMax", Description: "MiniMax Coding Plan usage tracking"},
		{Key: "openrouter", Name: "OpenRouter", Description: "OpenRouter credits usage tracking"},
		{Key: "moonshot", Name: "Moonshot", Description: "Moonshot Kimi balance tracking"},
		{Key: "deepseek", Name: "DeepSeek", Description: "DeepSeek API balance tracking"},
		{Key: "gemini", Name: "Gemini", Description: "Google Gemini CLI quota tracking", AutoDetectable: true},
		{Key: "cursor", Name: "Cursor", Description: "Cursor usage and quota tracking", AutoDetectable: true},
		{Key: "grok", Name: "Grok", Description: "Grok (xAI) usage tracking", AutoDetectable: true},
		{Key: "kimi", Name: "Kimi Code", Description: "Kimi Code CLI OAuth quota tracking", AutoDetectable: true},
		{Key: "mistral", Name: "Mistral", Description: "Included API, Vibe Code and pay-as-you-go tracking", AutoDetectable: true},
		{Key: "opencode", Name: "OpenCode Go", Description: "OpenCode Go quota tracking", AutoDetectable: false},
		{Key: "ollama", Name: "Ollama Cloud", Description: "Ollama Cloud included usage tracking", AutoDetectable: false},
		{Key: "muse", Name: "Muse", Description: "Meta Muse coding-plan quota tracking", AutoDetectable: true},
		{Key: "commandcode", Name: "Command Code", Description: "Command Code credit and rate-limit tracking", AutoDetectable: true},
		{Key: "zenmux", Name: "Zenmux", Description: "Zenmux subscription quota tracking"},
		{Key: "alibaba", Name: "Alibaba Token Plan", Description: "Alibaba Cloud Model Studio Token Plan usage tracking (browser cookies)"},
	}
}

func (h *Handler) providerVisibilityMap() map[string]map[string]bool {
	if h.store == nil {
		return map[string]map[string]bool{}
	}
	raw, err := h.store.GetSetting("provider_visibility")
	if err != nil || raw == "" {
		return map[string]map[string]bool{}
	}
	var vis map[string]map[string]bool
	if err := json.Unmarshal([]byte(raw), &vis); err != nil {
		return map[string]map[string]bool{}
	}
	return vis
}

// isProviderConfigured reports whether a provider has credentials. The config
// fields are read under a short read lock; any detection (keychain reads, the
// 2s Antigravity probe, the MiniMax store query) runs outside the lock, so a
// slow probe never blocks a settings save.
func (h *Handler) isProviderConfigured(provider string) bool {
	if h.config == nil {
		return false
	}
	h.config.ReadLock()
	configured, needsDetect := h.providerConfiguredFromConfig(provider)
	h.config.ReadUnlock()
	if configured || !needsDetect {
		return configured
	}
	return h.providerConfiguredByDetection(provider)
}

// providerConfiguredFromConfig evaluates the config-only half of the check
// while the caller holds the read lock. needsDetect is true when a false result
// may still be resolved by detection outside the lock.
func (h *Handler) providerConfiguredFromConfig(provider string) (configured, needsDetect bool) {
	switch provider {
	case "anthropic":
		return strings.TrimSpace(h.config.AnthropicToken) != "" || h.config.AnthropicHasAccounts, true
	case "synthetic":
		return strings.TrimSpace(h.config.SyntheticAPIKey) != "", false
	case "zai":
		return strings.TrimSpace(h.config.ZaiAPIKey) != "", false
	case "copilot":
		return strings.TrimSpace(h.config.CopilotToken) != "", false
	case "codex":
		return strings.TrimSpace(h.config.CodexToken) != "", true
	case "antigravity":
		return h.config.AntigravityEnabled, true
	case "minimax":
		return strings.TrimSpace(h.config.MiniMaxAPIKey) != "", true
	case "openrouter":
		return strings.TrimSpace(h.config.OpenRouterAPIKey) != "", false
	case "moonshot":
		return strings.TrimSpace(h.config.MoonshotAPIKey) != "", false
	case "deepseek":
		return strings.TrimSpace(h.config.DeepSeekAPIKey) != "", false
	case "gemini":
		return h.config.GeminiEnabled, false
	case "cursor":
		return strings.TrimSpace(h.config.CursorToken) != "", true
	case "grok":
		return h.config.GrokEnabled || strings.TrimSpace(h.config.GrokToken) != "", true
	case "kimi":
		return strings.TrimSpace(h.config.KimiToken) != "" || h.config.KimiEnabled, true
	case "mistral":
		return h.config.HasProviderLocked("mistral"), false
	case "opencode":
		return h.config.OpenCodeGoConfiguredLocked(), false
	case "ollama":
		return strings.TrimSpace(h.config.OllamaAPIKey) != "", false
	case "muse":
		// MUSE_ENABLED=false is an explicit opt-out and wins over everything,
		// including a key that is present in the environment.
		if h.config.MuseDisabled {
			return false, false
		}
		return h.config.MuseEnabled || strings.TrimSpace(h.config.MuseAPIKey) != "", true
	case "zenmux":
		return !h.config.ZenmuxDisabled && strings.TrimSpace(h.config.ZenmuxManagementAPIKey) != "", false
	case "commandcode":
		// COMMANDCODE_ENABLED=false is an explicit opt-out and wins over
		// everything, including a key that is present in the environment.
		if h.config.CommandCodeDisabled {
			return false, false
		}
		return h.config.CommandCodeEnabled || strings.TrimSpace(h.config.CommandCodeAPIKey) != "", true
	case "alibaba":
		// ALIBABA_ENABLED=false is an explicit opt-out. Otherwise cookies from
		// the environment, a cookies file or a UI account (checked by
		// detection, outside the lock) configure the provider.
		if h.config.AlibabaDisabled {
			return false, false
		}
		return h.config.AlibabaEnabled || strings.TrimSpace(h.config.AlibabaCookies) != "" || strings.TrimSpace(h.config.AlibabaCookiesFile) != "", true
	default:
		return false, false
	}
}

// testHookBeforeDetect, when set, runs at the start of credential detection.
// Tests use it to prove detection runs without the config lock held.
var testHookBeforeDetect func(provider string)

// providerConfiguredByDetection runs credential detection without holding the
// config lock.
func (h *Handler) providerConfiguredByDetection(provider string) bool {
	if testHookBeforeDetect != nil {
		testHookBeforeDetect(provider)
	}
	switch provider {
	case "anthropic":
		return strings.TrimSpace(api.DetectAnthropicToken(h.logger)) != ""
	case "codex":
		return strings.TrimSpace(api.DetectCodexToken(h.logger)) != ""
	case "antigravity":
		return h.detectAntigravityConnection() != nil
	case "minimax":
		// Configured if any active MiniMax accounts have API keys.
		if h.store != nil {
			if accounts, err := h.store.QueryActiveProviderAccounts("minimax"); err == nil {
				for _, acc := range accounts {
					if acc.Metadata != "" && strings.Contains(acc.Metadata, "api_key") {
						return true
					}
				}
			}
		}
		return false
	case "cursor":
		return strings.TrimSpace(api.DetectCursorToken(h.logger)) != ""
	case "grok":
		creds := api.DetectGrokCredentials(h.logger)
		return creds != nil && strings.TrimSpace(creds.AccessToken) != ""
	case "kimi":
		return api.DetectKimiCredentials(h.logger) != nil
	case "muse":
		// Cached: detection can shell out to the keychain with a multi-second
		// deadline, and this runs on every provider-list request.
		return api.DetectMuseCredentialsCached(h.logger) != nil
	case "commandcode":
		// Reading a few small JSON files, so no cache is needed.
		return api.DetectCommandCodeCredentials(h.logger) != nil
	case "alibaba":
		// Configured if any active Alibaba account has cookies.
		if h.store != nil {
			if accounts, err := h.store.QueryActiveProviderAccounts("alibaba"); err == nil {
				for _, acc := range accounts {
					if alibabaAccountHasCookies(acc.Metadata) {
						return true
					}
				}
			}
		}
		return false
	default:
		return false
	}
}

func (h *Handler) providerPollingEnabled(provider string, vis map[string]map[string]bool) bool {
	if pv, ok := vis[provider]; ok {
		if polling, exists := pv["polling"]; exists {
			return polling
		}
	}
	return true
}

func (h *Handler) providerDashboardVisible(provider string, vis map[string]map[string]bool) bool {
	if pv, ok := vis[provider]; ok {
		if dashboard, exists := pv["dashboard"]; exists {
			return dashboard
		}
	}
	return true
}

func (h *Handler) saveProviderVisibility(vis map[string]map[string]bool) error {
	if h.store == nil {
		return fmt.Errorf("store not available")
	}
	data, err := json.Marshal(vis)
	if err != nil {
		return err
	}
	if err := h.store.SetSetting("provider_visibility", string(data)); err != nil {
		return err
	}
	// Dashboard visibility and polling state select which cards the menubar
	// shows.
	h.invalidateMenubarSnapshot()
	return nil
}

func (h *Handler) setProviderVisibility(provider string, polling, dashboard *bool) error {
	vis := h.providerVisibilityMap()
	if _, ok := vis[provider]; !ok {
		vis[provider] = map[string]bool{
			"polling":   true,
			"dashboard": true,
		}
	}
	if polling != nil {
		vis[provider]["polling"] = *polling
	}
	if dashboard != nil {
		vis[provider]["dashboard"] = *dashboard
	}
	return h.saveProviderVisibility(vis)
}

// tryAutoDetect probes for local credentials and, on success, records them in
// the live config. Detection (keychain reads, the 2s Antigravity network probe)
// runs WITHOUT the config lock, so a slow probe never blocks a settings save or
// an agent factory; only the field assignments take the write lock.
func (h *Handler) tryAutoDetect(provider string) bool {
	if h.config == nil {
		return false
	}
	if h.autoDetectProvider(provider) {
		// Credentials discovered here can enable a provider, which changes the
		// menubar's card set.
		h.invalidateMenubarSnapshot()
		return true
	}
	return false
}

func (h *Handler) autoDetectProvider(provider string) bool {
	switch provider {
	case "mistral":
		// Enabling schedules discovery in the agent; never read browsers in HTTP handlers.
		if h.store == nil {
			return false
		}
		raw, err := h.store.GetSetting("provider_settings")
		if err != nil {
			return false
		}
		settings := map[string]map[string]interface{}{}
		if raw != "" && json.Unmarshal([]byte(raw), &settings) != nil {
			return false
		}
		if settings["mistral"] == nil {
			settings["mistral"] = map[string]interface{}{}
		}
		settings["mistral"]["enabled"] = true
		data, err := json.Marshal(settings)
		if err != nil || h.store.SetSetting("provider_settings", string(data)) != nil {
			return false
		}
		h.config.WithWrite(func() {
			h.config.MistralEnabled = true
			h.config.MistralDisabled = false
		})
		return true

	case "anthropic":
		token := strings.TrimSpace(api.DetectAnthropicToken(h.logger))
		if token == "" {
			return false
		}
		h.config.WithWrite(func() {
			h.config.AnthropicToken = token
			h.config.AnthropicAutoToken = true
		})
		return true
	case "codex":
		creds := api.DetectCodexCredentials(h.logger)
		if creds == nil || strings.TrimSpace(creds.AccessToken) == "" {
			return false
		}
		token := strings.TrimSpace(creds.AccessToken)
		isOpenCode := creds.Source == api.CredentialSourceOpenCode
		h.config.WithWrite(func() {
			h.config.CodexToken = token
			h.config.CodexAutoToken = true
			if isOpenCode {
				h.config.CodexAutoSource = "opencode"
				h.config.OpenCodeEnabled = true
			} else {
				h.config.CodexAutoSource = "codex"
			}
		})
		return true
	case "antigravity":
		conn := h.detectAntigravityConnection()
		if conn == nil {
			return false
		}
		h.config.WithWrite(func() {
			h.config.AntigravityEnabled = true
			if h.config.AntigravityBaseURL == "" {
				h.config.AntigravityBaseURL = conn.BaseURL
			}
			if h.config.AntigravityCSRFToken == "" {
				h.config.AntigravityCSRFToken = conn.CSRFToken
			}
		})
		return true
	case "gemini":
		token := strings.TrimSpace(api.DetectGeminiToken(h.logger))
		if token == "" {
			return false
		}
		h.config.WithWrite(func() {
			h.config.GeminiEnabled = true
			h.config.GeminiAutoToken = true
		})
		return true
	case "grok":
		creds := api.DetectGrokCredentials(h.logger)
		if creds == nil || strings.TrimSpace(creds.AccessToken) == "" {
			return false
		}
		token := strings.TrimSpace(creds.AccessToken)
		h.config.WithWrite(func() {
			if h.config.GrokToken == "" {
				h.config.GrokToken = token
				h.config.GrokAutoToken = true
			}
			h.config.GrokEnabled = true
		})
		return true
	case "kimi":
		creds := api.DetectKimiCredentials(h.logger)
		if creds == nil || (strings.TrimSpace(creds.AccessToken) == "" && strings.TrimSpace(creds.RefreshToken) == "") {
			return false
		}
		token := strings.TrimSpace(creds.AccessToken)
		h.config.WithWrite(func() {
			if h.config.KimiToken == "" && token != "" {
				h.config.KimiToken = token
				h.config.KimiAutoToken = true
			}
			h.config.KimiEnabled = true
		})
		return true
	}
	return false
}

func (h *Handler) detectAntigravityConnection() *api.AntigravityConnection {
	client := api.NewAntigravityClient(h.logger)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := client.Detect(ctx)
	if err != nil {
		return nil
	}
	return conn
}

func providerKeyBase(provider string) string {
	if strings.HasPrefix(provider, "codex:") {
		return "codex"
	}
	if strings.HasPrefix(provider, "minimax:") {
		return "minimax"
	}
	if strings.HasPrefix(provider, "alibaba:") {
		return "alibaba"
	}
	return provider
}

func applyProviderConfig(dst, src *config.Config) {
	if dst == nil || src == nil {
		return
	}
	dst.SyntheticAPIKey = src.SyntheticAPIKey
	dst.ZaiAPIKey = src.ZaiAPIKey
	dst.ZaiBaseURL = src.ZaiBaseURL
	dst.AnthropicToken = src.AnthropicToken
	dst.AnthropicAutoToken = src.AnthropicAutoToken
	dst.CopilotToken = src.CopilotToken
	dst.CodexToken = src.CodexToken
	dst.CodexAutoToken = src.CodexAutoToken
	dst.CodexAutoSource = src.CodexAutoSource
	dst.MistralDisabled = src.MistralDisabled
	dst.MistralEnabled = src.MistralEnabled
	dst.MistralAuthCookie = src.MistralAuthCookie
	dst.MistralAuthMode = src.MistralAuthMode
	dst.MistralBrowser = src.MistralBrowser
	dst.MistralBrowserProfile = src.MistralBrowserProfile
	dst.OpenCodeEnabled = src.OpenCodeEnabled
	dst.OpenCodeGoWorkspaceID = src.OpenCodeGoWorkspaceID
	dst.OpenCodeGoAuthCookie = src.OpenCodeGoAuthCookie
	dst.OpenCodeGoAPIKey = src.OpenCodeGoAPIKey
	dst.OllamaAPIKey = src.OllamaAPIKey
	dst.OllamaMonthlyLimit = src.OllamaMonthlyLimit
	dst.OllamaResetDay = src.OllamaResetDay
	dst.MuseAPIKey = src.MuseAPIKey
	dst.MuseAutoToken = src.MuseAutoToken
	dst.MuseModel = src.MuseModel
	dst.MuseEnabled = src.MuseEnabled
	dst.MuseBaseURL = src.MuseBaseURL
	dst.MuseDisabled = src.MuseDisabled
	dst.CommandCodeAPIKey = src.CommandCodeAPIKey
	dst.CommandCodeAutoToken = src.CommandCodeAutoToken
	dst.CommandCodeEnabled = src.CommandCodeEnabled
	dst.CommandCodeDisabled = src.CommandCodeDisabled
	dst.CommandCodeBaseURL = src.CommandCodeBaseURL
	dst.ZenmuxManagementAPIKey = src.ZenmuxManagementAPIKey
	dst.ZenmuxDisabled = src.ZenmuxDisabled
	dst.AlibabaCookies = src.AlibabaCookies
	dst.AlibabaCookiesFile = src.AlibabaCookiesFile
	dst.AlibabaRegion = src.AlibabaRegion
	dst.AlibabaEnabled = src.AlibabaEnabled
	dst.AlibabaDisabled = src.AlibabaDisabled
	dst.AntigravityBaseURL = src.AntigravityBaseURL
	dst.AntigravityCSRFToken = src.AntigravityCSRFToken
	dst.AntigravityEnabled = src.AntigravityEnabled
	dst.MiniMaxAPIKey = src.MiniMaxAPIKey
	dst.OpenRouterAPIKey = src.OpenRouterAPIKey
	dst.MoonshotAPIKey = src.MoonshotAPIKey
	dst.DeepSeekAPIKey = src.DeepSeekAPIKey
	dst.GeminiEnabled = src.GeminiEnabled
	dst.GeminiAutoToken = src.GeminiAutoToken
	dst.GrokToken = src.GrokToken
	dst.GrokAutoToken = src.GrokAutoToken
	dst.GrokEnabled = src.GrokEnabled
	dst.KimiToken = src.KimiToken
	dst.KimiAutoToken = src.KimiAutoToken
	dst.KimiEnabled = src.KimiEnabled
	dst.ZaiRegion = src.ZaiRegion
	dst.MiniMaxRegion = src.MiniMaxRegion
	// Auto-start toggles with nothing saved in the dashboard follow .env.
	// Like every .env value, a reload picks up one that was not set when the
	// daemon started; changing one already loaded needs a restart, because
	// .env never overrides a variable already in the environment.
	dst.AnthropicAutoStart5h = src.AnthropicAutoStart5h
	dst.CodexAutoStart5h = src.CodexAutoStart5h
	dst.CodexAutoStart7d = src.CodexAutoStart7d
}

// providerSecretKeys lists the provider_settings field names that contain
// sensitive values (API keys, tokens). These are stripped from GET responses
// and replaced with a "{key}_set: true" flag so the UI can show status
// without exposing the actual values.
var providerSecretKeys = map[string]bool{
	"api_key":     true,
	"token":       true,
	"csrf_token":  true,
	"auth_cookie": true,
}

// stripProviderSecrets removes sensitive field values from provider_settings
// and replaces them with "{field}_set: true" flags for the UI.
func stripProviderSecrets(providers map[string]interface{}) {
	for _, provMap := range providers {
		m, ok := provMap.(map[string]interface{})
		if !ok {
			continue
		}
		for k, v := range m {
			if !providerSecretKeys[k] {
				continue
			}
			if str, ok := v.(string); ok && str != "" {
				m[k] = ""          // Don't send actual value
				m[k+"_set"] = true // Signal that it's configured
			}
		}
	}
}

// providerEnumFields defines valid values for enum-type provider settings.
// Fields not listed here pass through unvalidated (free-form strings, numbers).
var providerEnumFields = map[string]map[string][]string{
	"mistral": {"display_mode": {"usage", "available"}, "auth_mode": {"automatic", "manual"}, "browser": {"auto", "chrome", "firefox", "safari", "edge"}, "show_payg": {"true", "false"}},
	"global": {
		"display_mode": {"usage", "available"},
	},
	"codex": {
		"display_mode":  {"usage", "available"},
		"auto_start_5h": {"off", "on"},
		"auto_start_7d": {"off", "on"},
	},
	"anthropic": {
		"display_mode":  {"usage", "available"},
		"source":        {"auto", "statusline", "api"},
		"cc_detection":  {"on", "off"},
		"auto_start_5h": {"off", "on"},
	},
	"copilot": {
		"display_mode": {"usage", "available"},
	},
	"synthetic": {
		"display_mode": {"usage", "available"},
	},
	"zai": {
		"display_mode": {"usage", "available"},
		"region":       {"global", "cn"},
	},
	"minimax": {
		"display_mode": {"usage", "available"},
		"region":       {"global", "cn"},
	},
	"antigravity": {
		"display_mode": {"usage", "available"},
		"source":       {"both", "ide", "cli"},
	},
	"gemini": {
		"display_mode": {"usage", "available"},
	},
	"cursor": {
		"display_mode": {"usage", "available"},
	},
	"opencode": {
		"display_mode": {"usage", "available"},
	},
	"ollama": {
		"display_mode": {"usage", "available"},
	},
	"muse": {
		"display_mode": {"usage", "available"},
	},
	"commandcode": {
		"display_mode": {"usage", "available"},
	},
	"alibaba": {
		"display_mode": {"usage", "available"},
	},
}

// sanitizeProviderSettings validates enum fields and resets invalid values
// to their defaults before persisting to DB.
func sanitizeProviderSettings(providers map[string]interface{}) {
	for provKey, enumFields := range providerEnumFields {
		provMap, ok := providers[provKey].(map[string]interface{})
		if !ok {
			continue
		}
		for field, validValues := range enumFields {
			val, ok := provMap[field].(string)
			if !ok || val == "" {
				continue
			}
			valid := false
			for _, v := range validValues {
				if val == v {
					valid = true
					break
				}
			}
			if !valid {
				// Reset to first valid value (the default)
				provMap[field] = validValues[0]
			}
		}
	}
}

// ApplyProviderSettingsFromDB loads provider_settings from the DB and applies
// API keys, tokens, and region overrides to the runtime config. This allows
// the UI to override .env values without requiring a daemon restart. The whole
// apply is serialized on the config write lock so it cannot interleave with a
// concurrent agent-factory snapshot or another save.
func ApplyProviderSettingsFromDB(st *store.Store, cfg *config.Config, logger *slog.Logger) {
	cfg.WriteLock()
	defer cfg.WriteUnlock()
	applyProviderSettingsFromDBLocked(st, cfg, logger)
}

func applyProviderSettingsFromDBLocked(st *store.Store, cfg *config.Config, logger *slog.Logger) {
	applyProviderSettingsLocked(st, cfg, logger, nil)
}

// applyProviderSettingsLocked applies stored provider_settings to cfg. When
// only is non-nil, only those providers are applied, and every field is written
// only when it differs from the current value. A save that touches one provider
// therefore never rewrites another provider's fields, which handlers and the
// menubar read without the config lock (a write there would be a data race
// even when the value is unchanged).
func applyProviderSettingsLocked(st *store.Store, cfg *config.Config, logger *slog.Logger, only map[string]bool) {
	provJSON, err := st.GetSetting("provider_settings")
	if err != nil || provJSON == "" {
		return
	}
	var provSettings map[string]map[string]interface{}
	if json.Unmarshal([]byte(provJSON), &provSettings) != nil {
		return
	}
	if only != nil {
		for provider := range provSettings {
			if !only[provider] {
				delete(provSettings, provider)
			}
		}
	}

	// applySecret sets *dst from a stored secret field, honoring an explicit
	// clear (a "<field>_cleared" marker) while an absent or legacy-blank field
	// keeps the current value. The value is written only when it differs.
	applySecret := func(dst *string, s map[string]interface{}, field string) {
		if v, _ := s[field].(string); v != "" {
			if *dst != v {
				*dst = v
			}
		} else if providerSettingIsCleared(s, field) {
			if *dst != "" {
				*dst = ""
			}
		}
	}
	// setString writes only when the value differs, so an unchanged save never
	// touches a field a lock-free reader may be reading.
	setString := func(dst *string, v string) {
		if *dst != v {
			*dst = v
		}
	}
	setBool := func(dst *bool, v bool) {
		if *dst != v {
			*dst = v
		}
	}
	setFloat := func(dst *float64, v float64) {
		if *dst != v {
			*dst = v
		}
	}
	setInt := func(dst *int, v int) {
		if *dst != v {
			*dst = v
		}
	}

	if s := provSettings["synthetic"]; s != nil {
		applySecret(&cfg.SyntheticAPIKey, s, "api_key")
	}
	if s := provSettings["zai"]; s != nil {
		applySecret(&cfg.ZaiAPIKey, s, "api_key")
		if region, _ := s["region"].(string); region != "" {
			setString(&cfg.ZaiRegion, region)
			if region == "cn" {
				setString(&cfg.ZaiBaseURL, "https://open.bigmodel.cn/api")
			} else {
				setString(&cfg.ZaiBaseURL, "https://api.z.ai/api")
			}
		}
	}
	if s := provSettings["copilot"]; s != nil {
		applySecret(&cfg.CopilotToken, s, "token")
	}
	if s := provSettings["minimax"]; s != nil {
		applySecret(&cfg.MiniMaxAPIKey, s, "api_key")
		if region, _ := s["region"].(string); region != "" {
			setString(&cfg.MiniMaxRegion, region)
		}
	}
	if s := provSettings["openrouter"]; s != nil {
		applySecret(&cfg.OpenRouterAPIKey, s, "api_key")
	}
	if s := provSettings["moonshot"]; s != nil {
		applySecret(&cfg.MoonshotAPIKey, s, "api_key")
	}
	if s := provSettings["deepseek"]; s != nil {
		applySecret(&cfg.DeepSeekAPIKey, s, "api_key")
	}
	if s := provSettings["antigravity"]; s != nil {
		if url, _ := s["base_url"].(string); url != "" {
			setString(&cfg.AntigravityBaseURL, url)
			setBool(&cfg.AntigravityEnabled, true)
		}
		applySecret(&cfg.AntigravityCSRFToken, s, "csrf_token")
		if source, _ := s["source"].(string); source != "" {
			setString(&cfg.AntigravitySource, api.NormalizeAntigravitySource(source))
		}
	}
	// OpenCode (opencode-codex) feeds the Codex provider; the UI persists a
	// simple enabled flag, mirroring the OPENCODE_ENABLED env var.
	if s := provSettings["mistral"]; s != nil {
		if enabled, ok := s["enabled"].(string); ok {
			setBool(&cfg.MistralEnabled, enabled == "true")
			setBool(&cfg.MistralDisabled, !cfg.MistralEnabled)
		}
		if enabled, ok := s["enabled"].(bool); ok {
			setBool(&cfg.MistralDisabled, !enabled)
			setBool(&cfg.MistralEnabled, enabled)
		}
		if v, ok := s["auth_mode"].(string); ok {
			setString(&cfg.MistralAuthMode, v)
		}
		if v, ok := s["browser"].(string); ok {
			setString(&cfg.MistralBrowser, v)
		}
		if v, ok := s["browser_profile"].(string); ok {
			setString(&cfg.MistralBrowserProfile, v)
		}
		if v, ok := s["auth_cookie"].(string); ok && v != "" {
			setString(&cfg.MistralAuthCookie, v)
		} else if providerSettingIsCleared(s, "auth_cookie") {
			setString(&cfg.MistralAuthCookie, "")
		}
	}
	if s := provSettings["opencode"]; s != nil {
		if enabled, ok := s["enabled"].(bool); ok {
			setBool(&cfg.OpenCodeEnabled, enabled)
		}
		// A value is removed only when an explicit "<field>_cleared" marker is
		// stored. A legacy bare "" (written by older versions, which always sent
		// workspace_id) keeps the env/current value, so an upgrade cannot wipe a
		// workspace ID that lives in .env.
		if id, _ := s["workspace_id"].(string); id != "" {
			setString(&cfg.OpenCodeGoWorkspaceID, id)
		} else if providerSettingIsCleared(s, "workspace_id") {
			setString(&cfg.OpenCodeGoWorkspaceID, "")
		}
		if cookie, _ := s["auth_cookie"].(string); cookie != "" {
			setString(&cfg.OpenCodeGoAuthCookie, cookie)
		} else if providerSettingIsCleared(s, "auth_cookie") {
			setString(&cfg.OpenCodeGoAuthCookie, "")
		}
		// Usage-API mode: a console service-account key (preferred over the cookie).
		if key, _ := s["api_key"].(string); strings.TrimSpace(key) != "" {
			setString(&cfg.OpenCodeGoAPIKey, strings.TrimSpace(key))
		} else if providerSettingIsCleared(s, "api_key") {
			setString(&cfg.OpenCodeGoAPIKey, "")
		}
	}
	// Ollama Cloud: API key plus optional included-usage cap and reset day.
	if s := provSettings["ollama"]; s != nil {
		applySecret(&cfg.OllamaAPIKey, s, "api_key")
		if limit := parseSettingFloat(s["monthly_limit"]); limit > 0 {
			setFloat(&cfg.OllamaMonthlyLimit, limit)
		}
		if day := parseSettingInt(s["reset_day"]); day >= 1 && day <= 31 {
			setInt(&cfg.OllamaResetDay, day)
		}
	}
	// Muse coding plan: API key plus optional probe model override.
	if s := provSettings["muse"]; s != nil {
		if key, _ := s["api_key"].(string); key != "" {
			setString(&cfg.MuseAPIKey, key)
			// Saving a key through Settings is an explicit opt-in, so it grants
			// the consent that auto-detection deliberately does not.
			if !cfg.MuseDisabled {
				setBool(&cfg.MuseEnabled, true)
			}
		} else if providerSettingIsCleared(s, "api_key") {
			setString(&cfg.MuseAPIKey, "")
			setBool(&cfg.MuseEnabled, false)
		}
		if model, _ := s["model"].(string); strings.TrimSpace(model) != "" {
			setString(&cfg.MuseModel, strings.TrimSpace(model))
		}
		// Detection is cached for 60s, misses included. Without this a key
		// saved from Settings stays invisible to the provider list until the
		// cached miss expires.
		api.InvalidateMuseCredentialsCache()
	}
	if s := provSettings["zenmux"]; s != nil {
		applySecret(&cfg.ZenmuxManagementAPIKey, s, "api_key")
	}
	// Command Code: API key plus optional base URL override.
	if s := provSettings["commandcode"]; s != nil {
		if key, _ := s["api_key"].(string); strings.TrimSpace(key) != "" {
			setString(&cfg.CommandCodeAPIKey, strings.TrimSpace(key))
			if !cfg.CommandCodeDisabled {
				setBool(&cfg.CommandCodeEnabled, true)
			}
		} else if providerSettingIsCleared(s, "api_key") {
			setString(&cfg.CommandCodeAPIKey, "")
			setBool(&cfg.CommandCodeEnabled, false)
		}
		if base, _ := s["base_url"].(string); strings.TrimSpace(base) != "" {
			setString(&cfg.CommandCodeBaseURL, strings.TrimSpace(base))
		}
	}

	if logger != nil {
		logger.Debug("Applied provider_settings from DB")
	}
}

// parseSettingFloat reads a provider-setting value that may arrive as a JSON
// number (float64) or a numeric string. Returns 0 when it cannot be parsed.
func parseSettingFloat(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0
		}
		return f
	}
	return 0
}

// parseSettingInt reads a provider-setting value that may arrive as a JSON
// number (float64) or a numeric string. Returns 0 when it cannot be parsed.
func parseSettingInt(v interface{}) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return 0
		}
		return i
	}
	return 0
}

func (h *Handler) providerStatuses() []ProviderStatus {
	vis := h.providerVisibilityMap()
	catalog := providerCatalog()
	statuses := make([]ProviderStatus, 0, len(catalog))
	for _, p := range catalog {
		status := ProviderStatus{
			Key:              p.Key,
			Name:             p.Name,
			Description:      p.Description,
			AutoDetectable:   p.AutoDetectable,
			Configured:       h.isProviderConfigured(p.Key),
			PollingEnabled:   h.providerPollingEnabled(p.Key, vis),
			DashboardVisible: h.providerDashboardVisible(p.Key, vis),
		}
		if h.agentManager != nil {
			status.IsPolling = h.agentManager.IsRunning(p.Key)
		}
		statuses = append(statuses, status)
	}
	return statuses
}

// ProvidersStatus returns status for all providers.
func (h *Handler) ProvidersStatus(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"providers": h.providerStatuses(),
	})
}

// ToggleProvider updates provider polling/dashboard settings and reconciles agent state.
func (h *Handler) ToggleProvider(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Provider  string `json:"provider"`
		Polling   *bool  `json:"polling,omitempty"`
		Dashboard *bool  `json:"dashboard,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request")
		return
	}

	baseProvider := strings.TrimSpace(strings.ToLower(providerKeyBase(req.Provider)))
	if baseProvider == "" {
		respondError(w, http.StatusBadRequest, "provider is required")
		return
	}

	valid := false
	for _, p := range providerCatalog() {
		if p.Key == baseProvider {
			valid = true
			break
		}
	}
	if !valid {
		respondError(w, http.StatusBadRequest, "unknown provider")
		return
	}

	if req.Polling != nil && *req.Polling {
		if !h.isProviderConfigured(baseProvider) && !h.tryAutoDetect(baseProvider) {
			respondJSON(w, http.StatusOK, map[string]interface{}{
				"success":        false,
				"error":          "credentials_required",
				"message":        "Provider requires configuration. Add credentials to ~/.onwatch/.env",
				"autoDetectable": baseProvider == "anthropic" || baseProvider == "codex" || baseProvider == "antigravity",
			})
			return
		}
	}

	if err := h.setProviderVisibility(req.Provider, req.Polling, req.Dashboard); err != nil {
		h.logger.Error("failed to save provider visibility", "provider", req.Provider, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save provider settings")
		return
	}

	if h.agentManager != nil && req.Polling != nil {
		if *req.Polling {
			if err := h.agentManager.Start(baseProvider); err != nil {
				h.logger.Warn("failed to start provider agent", "provider", baseProvider, "error", err)
			}
		} else {
			h.agentManager.Stop(baseProvider)
		}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success":    true,
		"provider":   req.Provider,
		"isPolling":  h.agentManager != nil && h.agentManager.IsRunning(baseProvider),
		"configured": h.isProviderConfigured(baseProvider),
	})
}

// reconcileProviderAgents applies provider_settings from the DB to the live
// config and starts, stops or restarts the affected provider agents. It is
// called after a Settings save. Stopping a disabled or no-longer-configured
// provider always applies; a start or restart applies only to providers whose
// factory builds a fresh agent (opencode, mistral), so a rotated key takes
// effect immediately for them. Only providers named in changed are touched, so
// an unrelated save never disrupts a healthy agent.
func (h *Handler) reconcileProviderAgents(changed []string, restart map[string]bool) {
	if h.agentManager == nil || h.store == nil || h.config == nil {
		return
	}
	// Only providers whose settings actually changed are applied and reconciled.
	// A save that touches one provider must not rewrite another provider's
	// fields: handlers and the menubar read those fields without the config
	// lock, so a write there is a data race even when the value is unchanged.
	// The special "global" bucket carries display settings, not provider config.
	changedSet := make(map[string]bool, len(changed))
	for _, key := range changed {
		changedSet[key] = true
	}
	// Apply the settings under the config write lock, then release it before
	// touching agents: a factory build takes the read lock (Snapshot), and
	// nested locking would deadlock. The reconcile decisions below read the
	// config under their own read lock.
	var only map[string]bool
	if len(changed) > 0 {
		only = changedSet
	}
	h.config.WithWrite(func() {
		applyProviderSettingsLocked(h.store, h.config, h.logger, only)
	})
	if len(changed) == 0 {
		// No provider list: reconcile every provider (used by callers that do
		// not track which settings changed).
		vis := h.providerVisibilityMap()
		for _, p := range providerCatalog() {
			h.reconcileProviderAgent(p.Key, vis, true)
		}
		return
	}
	vis := h.providerVisibilityMap()
	for _, p := range providerCatalog() {
		if !changedSet[p.Key] {
			continue
		}
		h.reconcileProviderAgent(p.Key, vis, restart[p.Key])
	}
}

// reconcileProviderAgent starts, stops or restarts one provider's agent to
// match the current config and visibility. A stop (provider disabled or no
// longer configured) always applies. A start or restart only applies to
// providers whose factory builds a fresh agent and client (see
// providerRuntimeRestartable); every other provider keeps its startup-built
// shared instance, so an enable or key change takes effect on the next daemon
// restart, exactly as before this reconcile path existed.
func (h *Handler) reconcileProviderAgent(key string, vis map[string]map[string]bool, forceRestart bool) {
	polling := h.providerPollingEnabled(key, vis)
	configured := h.isProviderConfigured(key)
	running := h.agentManager.IsRunning(key)
	if !polling || !configured {
		if running {
			h.agentManager.Stop(key)
		}
		if polling && !configured {
			h.logger.Warn("provider enabled but not configured; skipping polling",
				"provider", key, "hint", "add its API key or credentials in Settings -> Providers")
		}
		return
	}
	if !providerRuntimeRestartable[key] {
		// A shared-instance provider: starting it now would run a second copy
		// of an agent whose client was built at startup (and never pick up the
		// new credential anyway), so leave it untouched.
		return
	}
	if running {
		if !forceRestart {
			return
		}
		// Restart so a changed key or credential is re-read. Stop waits for the
		// old Run to exit, so Start cannot overlap two agents for this key.
		h.agentManager.Stop(key)
	}
	if err := h.agentManager.Start(key); err != nil {
		h.logger.Warn("provider start failed after settings update", "provider", key, "error", err)
	}
}

// providerRestartFields are the provider_settings field names that only take
// effect when the agent is (re)built: credentials, enable flags and connection
// details. Any other field (display_mode, pace_mode, auto_start_*, thresholds)
// applies live, so a save that touches only those leaves a running agent alone.
var providerRestartFields = map[string]bool{
	"api_key":         true,
	"token":           true,
	"auth_cookie":     true,
	"csrf_token":      true,
	"workspace_id":    true,
	"base_url":        true,
	"enabled":         true,
	"profiles_dir":    true,
	"region":          true,
	"browser":         true,
	"browser_profile": true,
	"auth_mode":       true,
	"model":           true,
	"monthly_limit":   true,
	"reset_day":       true,
}

// providerRuntimeRestartable lists providers whose agent factory builds a fresh
// agent and client on every Start, so a runtime restart actually applies new
// credentials. Every other provider shares one instance built at startup; for
// them a restart would run two copies of the same agent and re-read nothing, so
// changes keep applying on the next daemon restart (as before).
var providerRuntimeRestartable = map[string]bool{
	"opencode": true,
	"mistral":  true,
	"zenmux":   true,
}

// providerSettingsNeedRestart reports which providers in a saved
// provider_settings payload changed a restart-requiring field to a different
// value. The UI sends every non-password field on every save, so presence of a
// field is not a change; only a value that differs from the stored one is. A
// display-only save, a no-op save, or a change to a provider that is not
// restarted at runtime returns no entries.
func providerSettingsNeedRestart(provSettings, stored map[string]interface{}, cleared map[string]map[string]bool) map[string]bool {
	restart := map[string]bool{}
	for provider, raw := range provSettings {
		if !providerRuntimeRestartable[provider] {
			continue
		}
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		storedMap, _ := stored[provider].(map[string]interface{})
		for field, value := range m {
			if !providerRestartFields[field] {
				continue
			}
			if !providerSettingChanged(field, value, storedMap[field], cleared[provider][field]) {
				continue
			}
			restart[provider] = true
			break
		}
	}
	return restart
}

// providerSettingChanged reports whether an incoming restart-field value is a
// real change from the stored one. An empty incoming string is normally not a
// change: the settings merge and ApplyProviderSettingsFromDB treat an empty
// value as "keep the stored one" (the UI omits unchanged sensitive fields
// entirely). An explicit clear (null or a clear_ flag) is a change even though
// it arrives as an empty string.
func providerSettingChanged(field string, incoming, stored interface{}, explicitlyCleared bool) bool {
	if explicitlyCleared {
		return true
	}
	if incoming == nil {
		return false
	}
	if s, ok := incoming.(string); ok && strings.TrimSpace(s) == "" {
		return false
	}
	return !providerSettingValuesEqual(incoming, stored)
}

// providerSettingValuesEqual compares two setting values that may have arrived
// as different JSON types (for example a select's "true" string against a bool
// stored by another path). Numbers and bools are compared by their text form.
func providerSettingValuesEqual(a, b interface{}) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// applyProviderSettingClearFlags rewrites an incoming provider_settings payload
// so an explicit clear is unambiguous: a null value for any field, or a
// `clear_<field>: true` flag, becomes the empty string and the flag is dropped.
// It returns the set of explicitly cleared fields per provider. A blank string
// (what the UI sends for an empty plain text field) is NOT a clear - only null
// or the explicit flag is - so a blank workspace_id or browser_profile never
// wipes a stored or .env value.
func applyProviderSettingClearFlags(provSettings map[string]interface{}) map[string]map[string]bool {
	cleared := map[string]map[string]bool{}
	for provider, raw := range provSettings {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		for key, value := range m {
			if strings.HasPrefix(key, "clear_") {
				field := strings.TrimPrefix(key, "clear_")
				if isTruthy(value) {
					m[field] = ""
					if cleared[provider] == nil {
						cleared[provider] = map[string]bool{}
					}
					cleared[provider][field] = true
				}
				delete(m, key)
				continue
			}
			if value == nil {
				// A null value means clear, not "leave as is".
				m[key] = ""
				if cleared[provider] == nil {
					cleared[provider] = map[string]bool{}
				}
				cleared[provider][key] = true
			}
		}
	}
	return cleared
}

// isTruthy reads a JSON flag that may arrive as a bool or a string.
func isTruthy(v interface{}) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	}
	return false
}

// providerSettingClearMarker is the stored key that records an intentional
// clear of a provider field, e.g. "workspace_id_cleared": true. A bare empty
// string is NOT a clear: older versions always persisted a blank workspace_id,
// so treating "" as a clear would wipe a value that comes from .env on upgrade.
func providerSettingClearMarker(field string) string {
	return field + "_cleared"
}

// providerSettingIsCleared reports whether a stored provider setting was
// intentionally cleared, i.e. it carries the "<field>_cleared" marker. A
// present-but-empty legacy value without the marker is not a clear.
func providerSettingIsCleared(m map[string]interface{}, field string) bool {
	return isTruthy(m[providerSettingClearMarker(field)])
}

// setProviderSettingClearMarker records or removes the explicit-clear marker
// for a field, so a later apply knows the empty value is intentional. Setting a
// non-empty value must remove the marker.
func setProviderSettingClearMarker(m map[string]interface{}, field string, cleared bool) {
	if cleared {
		m[providerSettingClearMarker(field)] = true
		return
	}
	delete(m, providerSettingClearMarker(field))
}

// cloneProviderSettings deep-copies a provider_settings map so the pre-merge
// snapshot used for change detection is not mutated by the merge.
func cloneProviderSettings(in map[string]interface{}) map[string]interface{} {
	if in == nil {
		return nil
	}
	data, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var out map[string]interface{}
	if json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

// ReloadProviders reloads provider configuration from env and reconciles runtime polling.
func (h *Handler) ReloadProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.config == nil {
		respondError(w, http.StatusInternalServerError, "configuration not available")
		return
	}
	cfg, err := config.Load()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reload config")
		return
	}
	// Replace the live config under the write lock, so a factory snapshot or a
	// concurrent save cannot observe a half-applied config.
	h.config.WithWrite(func() {
		applyProviderConfig(h.config, cfg)
		// Apply provider_settings from DB (keys/regions set via UI override .env)
		if h.store != nil {
			applyProviderSettingsFromDBLocked(h.store, h.config, h.logger)
		}
	})
	h.invalidateMenubarSnapshot()

	if h.agentManager != nil {
		vis := h.providerVisibilityMap()
		for _, p := range providerCatalog() {
			enabled := h.providerPollingEnabled(p.Key, vis)
			if enabled && h.isProviderConfigured(p.Key) {
				if err := h.agentManager.Start(p.Key); err != nil {
					h.logger.Warn("provider start skipped after reload", "provider", p.Key, "error", err)
				}
			} else {
				h.agentManager.Stop(p.Key)
			}
		}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success":   true,
		"providers": h.providerStatuses(),
	})
}

// Providers returns available providers configuration
func (h *Handler) Providers(w http.ResponseWriter, r *http.Request) {
	if h.config == nil {
		respondError(w, http.StatusInternalServerError, "configuration not available")
		return
	}

	providers := h.config.AvailableProviders()
	providers = h.filterDashboardProviders(providers)

	if h.config.HasMultipleProviders() {
		providers = append(providers, "both")
	}
	providers = orderDashboardProviders(providers, h.loadDashboardProvidersOrder())
	labels := h.loadDashboardProviderLabels()
	current := ""
	if len(providers) > 0 {
		current = providers[0]
	}

	// Check if a specific provider was requested
	if reqProvider := r.URL.Query().Get("provider"); reqProvider != "" {
		reqProvider = strings.ToLower(reqProvider)
		for _, p := range providers {
			if p == reqProvider {
				current = p
				break
			}
		}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"providers":       providers,
		"provider_labels": providerTabLabelsMap(providers, labels),
		"current":         current,
	})
}

// Dashboard renders the main dashboard page
func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	providers := []string{}
	currentProvider := ""
	providerLabels := map[string]string{}
	hasTools := false
	toolsVisible := false
	if h.config != nil {
		providers = h.buildDashboardProviderTabs()
		providerLabels = providerTabLabelsMap(providers, h.loadDashboardProviderLabels())
		hasTools = h.config.APIIntegrationsEnabled
		toolsVisible = hasTools && h.apiIntegrationsDashboardVisible()
		if len(providers) > 0 {
			currentProvider = providers[0]
		}
		// Allow overriding via query param
		if reqProvider := r.URL.Query().Get("provider"); reqProvider != "" {
			reqProvider = strings.ToLower(reqProvider)
			for _, p := range providers {
				if p == reqProvider {
					currentProvider = reqProvider
					break
				}
			}
		}
	}

	hasVisibleProvider := func(name string) bool {
		for _, p := range providers {
			if p == name {
				return true
			}
		}
		return false
	}

	hasSynthetic := hasVisibleProvider("synthetic")
	hasZai := hasVisibleProvider("zai")
	hasAnthropic := hasVisibleProvider("anthropic")
	hasCopilot := hasVisibleProvider("copilot")
	hasCodex := hasVisibleProvider("codex")
	hasAntigravity := hasVisibleProvider("antigravity")
	hasMiniMax := hasVisibleProvider("minimax")
	hasAlibaba := hasVisibleProvider("alibaba")
	hasOpenRouter := hasVisibleProvider("openrouter")
	hasMoonshot := hasVisibleProvider("moonshot")
	hasDeepSeek := hasVisibleProvider("deepseek")
	hasToolsVisible := hasVisibleProvider("api-integrations")
	_ = hasOpenRouter // used by template if needed
	_ = hasMoonshot
	_ = hasDeepSeek
	data := map[string]interface{}{
		"Title":           "Dashboard",
		"Providers":       providers,
		"ProviderLabels":  providerLabels,
		"CurrentProvider": currentProvider,
		"Version":         h.version,
		"HasSynthetic":    hasSynthetic,
		"HasZai":          hasZai,
		"HasAnthropic":    hasAnthropic,
		"HasCopilot":      hasCopilot,
		"HasCodex":        hasCodex,
		"HasAntigravity":  hasAntigravity,
		"HasMiniMax":      hasMiniMax,
		"HasAlibaba":      hasAlibaba,
		"HasTools":        hasToolsVisible,
		"ToolsVisible":    toolsVisible,
		"PollIntervalSec": h.getPollIntervalSec(),
		"BasePath":        h.getBasePath(),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := h.dashboardTmpl.ExecuteTemplate(w, "layout.html", data); err != nil {
		h.logger.Error("failed to render dashboard template", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// Current returns current quota status (API endpoint)
func (h *Handler) Current(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch provider {
	case "both":
		h.currentBoth(w, r)
	case "zai":
		h.currentZai(w, r)
	case "synthetic":
		h.currentSynthetic(w, r)
	case "anthropic":
		h.currentAnthropic(w, r)
	case "copilot":
		h.currentCopilot(w, r)
	case "codex":
		h.currentCodex(w, r)
	case "antigravity":
		h.currentAntigravity(w, r)
	case "minimax":
		h.currentMiniMax(w, r)
	case "openrouter":
		h.currentOpenRouter(w, r)
	case "moonshot":
		h.currentMoonshot(w, r)
	case "deepseek":
		h.currentDeepSeek(w, r)
	case "gemini":
		h.currentGemini(w, r)
	case "cursor":
		h.currentCursor(w, r)
	case "grok":
		h.currentGrok(w, r)
	case "kimi":
		h.currentKimi(w, r)
	case "mistral":
		h.currentMistral(w, r)
		return
	case "opencode":
		h.currentOpenCode(w, r)
	case "ollama":
		h.currentOllama(w, r)
	case "muse":
		h.currentMuse(w, r)
	case "commandcode":
		h.currentCommandCode(w, r)
	case "zenmux":
		respondJSON(w, http.StatusOK, h.buildZenmuxCurrent(r.Context()))
	case "alibaba":
		h.currentAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

func (h *Handler) currentCursor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	response := h.buildCursorCurrent()
	json.NewEncoder(w).Encode(response)
}

func (h *Handler) currentGrok(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildGrokCurrent())
}

// latestGrokSnapshot returns the most recent Grok snapshot that actually carries
// quota values. Some polls store an empty snapshot (transient API response), so
// falling back keeps the card/insights populated instead of flickering empty.
func (h *Handler) latestGrokSnapshot() *api.GrokSnapshot {
	latest, _, _ := h.latestGrokSnapshotOK()
	return latest
}

// latestGrokSnapshotOK is latestGrokSnapshot plus the outcome of the reads it
// actually performed. ok is false when the latest read, or the 7-day fallback
// read it needed, failed. A latest snapshot with quotas needs no fallback read,
// so only that first read decides success then.
//
// A failed latest read still tries the 7-day fallback (the dashboard builder
// behaved that way before the menubar refactor). When the fallback supplies
// data, the snapshot is returned with ok=false so the menubar keeps serving its
// last good card while the dashboard still renders the older rows.
func (h *Handler) latestGrokSnapshotOK() (latest *api.GrokSnapshot, ok bool, hasData bool) {
	if h.store == nil {
		return nil, true, false
	}
	latest, err := h.store.QueryLatestGrok(store.DefaultGrokAccountID)
	if err != nil {
		latest = nil
	}
	if err == nil && latest != nil && len(latest.Quotas) > 0 {
		return latest, true, true
	}
	now := time.Now().UTC()
	snaps, rerr := h.store.QueryGrokRange(store.DefaultGrokAccountID, now.Add(-7*24*time.Hour), now)
	if rerr != nil {
		return latest, false, false
	}
	for i := len(snaps) - 1; i >= 0; i-- {
		if len(snaps[i].Quotas) > 0 {
			return snaps[i], err == nil, true
		}
	}
	return latest, err == nil, latest != nil
}

// buildGrokCurrent builds the response for the Grok provider using the dedicated store
// and tracker. Returns a structure with "quotas" array (for the custom Grok card renderer)
// plus identity info from the auth.json snapshot.
func (h *Handler) buildGrokCurrent() map[string]interface{} {
	response, _, _ := h.buildGrokCurrentOK()
	// Main's dashboard builder reports the build time here; the stored time is
	// used only by the menubar age label.
	response["capturedAt"] = time.Now().UTC().Format(time.RFC3339)
	return response
}

// buildGrokCurrentOK is buildGrokCurrent with an explicit storage outcome.
// readOK reports the outcome of the very read that supplied the payload,
// including the fallback range read, so the menubar never treats a failed read
// as a successful empty one.
func (h *Handler) buildGrokCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"provider":   "grok",
		"capturedAt": now.Format(time.RFC3339),
		"quotas":     []interface{}{},
	}

	if h.store == nil {
		return response, true, false
	}

	latest, readOK, hasData := h.latestGrokSnapshotOK()
	if !readOK && !hasData {
		return response, false, false
	}
	if latest == nil {
		// No data yet (agent may not have run, or first poll pending). Return empty quotas but identity if we can detect.
		if creds := api.DetectGrokCredentials(h.logger); creds != nil {
			response["email"] = creds.Email
			response["team_id"] = creds.TeamID
			response["login_method"] = creds.LoginMethod()
		}
		return response, true, false
	}

	// The menubar age label reads capturedAt, so it must be the stored snapshot
	// time, not the build time: a provider whose polls have stopped must show a
	// growing age even while the daemon keeps serving snapshots.
	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)

	// Build quotas array matching what renderGrokQuotaCards expects.
	// Also provide displayName/label so menubar normalizeQuotas shows nice "Credits".
	quotas := make([]map[string]interface{}, 0, len(latest.Quotas))
	for _, q := range latest.Quotas {
		display := q.Name
		if q.Name == "credits" {
			display = "Credits"
		}
		qm := map[string]interface{}{
			"name":        q.Name,
			"displayName": display,
			"label":       display,
			"utilization": q.Utilization,
			"status":      q.Status,
		}
		if q.ResetsAt != nil {
			// CamelCase fields match menubar normalizeQuotas + other providers;
			// snake_case kept for dashboard renderGrokQuotaCards compatibility.
			timeUntilReset := time.Until(*q.ResetsAt)
			resetStr := q.ResetsAt.Format(time.RFC3339)
			qm["resetsAt"] = resetStr
			qm["resets_at"] = resetStr
			qm["timeUntilReset"] = formatDuration(timeUntilReset)
			qm["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}
		quotas = append(quotas, qm)
	}
	response["quotas"] = quotas

	// Carry identity for potential future UI use (displayed in settings or menubar perhaps).
	response["email"] = latest.Email
	response["team_id"] = latest.TeamID
	response["login_method"] = latest.LoginMethod

	// If tracker available, we could enrich with rate/projected, but the custom renderer
	// currently focuses on the quota cards. The summary is available for insights.
	if h.grokTracker != nil {
		// Optionally attach a top-level summary for the primary quota.
		if len(latest.Quotas) > 0 {
			primary := latest.Quotas[0]
			sum := h.grokTracker.GetGrokSummary(store.DefaultGrokAccountID, primary.Name, latest)
			if sum != nil {
				sm := map[string]interface{}{
					"current_util":     sum.CurrentUtil,
					"current_rate":     sum.CurrentRate,
					"projected_util":   sum.ProjectedUtil,
					"completed_cycles": sum.CompletedCycles,
				}
				if sum.ResetsAt != nil {
					timeUntilReset := time.Until(*sum.ResetsAt)
					resetStr := sum.ResetsAt.Format(time.RFC3339)
					sm["resetsAt"] = resetStr
					sm["resets_at"] = resetStr
					sm["timeUntilReset"] = formatDuration(timeUntilReset)
					sm["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
				}
				response["summary"] = sm
			}
		}
	}

	return response, readOK, hasData
}

// historyGrok serves /api/history?provider=grok . Returns a flat array of points
// keyed by quota name (e.g. {capturedAt, credits: <utilization%>}) for the chart.
func (h *Handler) historyGrok(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	duration, err := parseTimeRange(r.URL.Query().Get("range"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	snaps, err := h.store.QueryGrokRangeSampled(store.DefaultGrokAccountID, now.Add(-duration), now)
	if err != nil {
		h.logger.Error("failed to query grok range for history", "error", err)
		// An error status, not an empty 200: the dashboard keeps its last
		// chart on a failed fetch, and the response cache never stores it.
		respondError(w, http.StatusInternalServerError, "failed to load history")
		return
	}
	// Drop snapshots without quota values - some grok polls store an empty
	// snapshot, and plotting those as 0% produces a false sawtooth on the chart.
	withQuotas := make([]*api.GrokSnapshot, 0, len(snaps))
	for _, s := range snaps {
		if len(s.Quotas) > 0 {
			withQuotas = append(withQuotas, s)
		}
	}

	step := downsampleStep(len(withQuotas), maxChartPoints)
	last := len(withQuotas) - 1
	out := make([]map[string]interface{}, 0, min(len(withQuotas), maxChartPoints))
	for i, s := range withQuotas {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{"capturedAt": s.CapturedAt.Format(time.RFC3339)}
		for _, q := range s.Quotas {
			entry[q.Name] = q.Utilization
		}
		out = append(out, entry)
	}
	respondJSON(w, http.StatusOK, out)
}

// loggingHistoryGrok serves /api/logging-history?provider=grok - per-poll rows
// with the credits utilization for the Logging History table.
func (h *Handler) loggingHistoryGrok(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"provider": "grok", "quotaNames": []string{}, "logs": []interface{}{}})
		return
	}
	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snaps, err := h.store.QueryGrokRange(store.DefaultGrokAccountID, start, end, limit)
	if err != nil {
		h.logger.Error("failed to query grok logging history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	quotaNames := []string{"credits"}
	// Only include snapshots that actually carry the credits value (some polls
	// store an empty snapshot); the table reads crossQuotas via the shared helper.
	capturedAt := make([]time.Time, 0, len(snaps))
	ids := make([]int64, 0, len(snaps))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snaps))
	for _, s := range snaps {
		var credits *api.GrokQuota
		for i := range s.Quotas {
			if s.Quotas[i].Name == "credits" {
				credits = &s.Quotas[i]
				break
			}
		}
		if credits == nil {
			continue
		}
		capturedAt = append(capturedAt, s.CapturedAt)
		ids = append(ids, s.ID)
		series = append(series, map[string]loggingHistoryCrossQuota{
			"credits": {
				Name:     "credits",
				Value:    credits.Utilization,
				Limit:    100,
				Percent:  credits.Utilization,
				HasValue: true,
				HasLimit: true,
			},
		})
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "grok",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

// grokCycleToMap renders a reset cycle. The tracker only persists peak/delta when
// a cycle closes, so for the active (open) cycle we fold in the live utilization
// so the table shows the current peak instead of a stale value.
func grokCycleToMap(c *store.GrokResetCycle, liveUtil float64) map[string]interface{} {
	peak := c.PeakUtilization
	delta := c.TotalDelta
	if c.CycleEnd == nil && liveUtil > peak {
		peak = liveUtil
	}
	m := map[string]interface{}{
		"id":           c.ID,
		"quotaType":    c.QuotaName,
		"cycleStart":   c.CycleStart.Format(time.RFC3339),
		"cycleEnd":     nil,
		"peakRequests": peak,
		"totalDelta":   delta,
		"crossQuotas": []map[string]interface{}{{
			"name":    c.QuotaName,
			"value":   peak,
			"limit":   100.0,
			"percent": peak,
			"delta":   delta,
		}},
	}
	if c.CycleEnd != nil {
		m["cycleEnd"] = c.CycleEnd.Format(time.RFC3339)
	}
	return m
}

// cycleOverviewGrok serves /api/cycle-overview?provider=grok .
func (h *Handler) cycleOverviewGrok(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}, "provider": "grok"})
		return
	}
	quotaType := "credits"
	// Current utilization, used to keep the active cycle's peak up to date.
	liveUtil := 0.0
	if latest := h.latestGrokSnapshot(); latest != nil {
		for _, q := range latest.Quotas {
			if q.Name == quotaType {
				liveUtil = q.Utilization
				break
			}
		}
	}
	cycles := make([]map[string]interface{}, 0)
	// QueryGrokCyclesForQuota already includes the active (open) cycle, so we don't
	// query the active cycle separately to avoid duplicate rows.
	if history, err := h.store.QueryGrokCyclesForQuota(store.DefaultGrokAccountID, quotaType, 50); err == nil {
		for _, c := range history {
			cycles = append(cycles, grokCycleToMap(c, liveUtil))
		}
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    quotaType,
		"provider":   "grok",
		"quotaNames": []string{"credits"},
		"cycles":     cycles,
	})
}

// insightsGrok serves /api/insights?provider=grok .
func (h *Handler) insightsGrok(w http.ResponseWriter, _ *http.Request, _ time.Duration) {
	respondInsights(w, h.buildGrokInsights(h.getHiddenInsightKeys()))
}

// buildGrokInsights builds stats + forecast insights for the single Grok credits quota.
func (h *Handler) buildGrokInsights(hidden map[string]bool) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	if h.store == nil {
		return resp
	}
	latest := h.latestGrokSnapshot()
	if latest == nil || len(latest.Quotas) == 0 {
		return resp
	}

	primary := latest.Quotas[0]
	var sum *tracker.GrokSummary
	if h.grokTracker != nil {
		sum = h.grokTracker.GetGrokSummary(store.DefaultGrokAccountID, primary.Name, latest)
	}

	if !hidden["utilization"] {
		resp.Stats = append(resp.Stats, insightStat{
			Label: "Credits Used", Value: fmt.Sprintf("%.1f%%", primary.Utilization), Sublabel: "current cycle",
		})
	}
	if sum != nil {
		if !hidden["rate"] && sum.CurrentRate > 0 {
			resp.Stats = append(resp.Stats, insightStat{
				Label: "Burn Rate", Value: fmt.Sprintf("%.2f%%/poll", sum.CurrentRate), Sublabel: "recent",
			})
		}
		if !hidden["completed_cycles"] && sum.CompletedCycles > 0 {
			resp.Stats = append(resp.Stats, insightStat{
				Label: "Cycles Tracked", Value: fmt.Sprintf("%d", sum.CompletedCycles), Sublabel: fmt.Sprintf("avg %.1f%%", sum.AvgPerCycle),
			})
		}
		// The tracker only persists peak on cycle close, so fold in the live value.
		peak := sum.PeakCycle
		if primary.Utilization > peak {
			peak = primary.Utilization
		}
		if !hidden["peak"] && peak > 0 {
			resp.Stats = append(resp.Stats, insightStat{
				Label: "Peak Cycle", Value: fmt.Sprintf("%.1f%%", peak), Sublabel: "highest usage",
			})
		}
	}

	// Forecast / threshold insights. Severities use the frontend's insight
	// classes (positive, info, warning, negative), and every card carries a
	// metric so it never renders as a bare title.
	if primary.Utilization >= 90 {
		if !hidden["high_usage"] {
			resp.Insights = append(resp.Insights, insightItem{
				Key: "high_usage", Type: "warning", Severity: "negative",
				Title:  "High Credit Usage",
				Metric: fmt.Sprintf("%.1f%%", primary.Utilization), Sublabel: "of credits used",
				Desc: fmt.Sprintf("Grok credits are at %.1f%% for the current cycle.", primary.Utilization),
			})
		}
	} else if primary.Utilization >= 75 && !hidden["moderate_usage"] {
		resp.Insights = append(resp.Insights, insightItem{
			Key: "moderate_usage", Type: "info", Severity: "warning",
			Title:  "Moderate Credit Usage",
			Metric: fmt.Sprintf("%.1f%%", primary.Utilization), Sublabel: "of credits used",
			Desc: fmt.Sprintf("Grok credits are at %.1f%% for the current cycle.", primary.Utilization),
		})
	}
	if sum != nil && sum.ProjectedUtil > 100 && sum.TimeUntilReset > 0 && !hidden["projected"] {
		resp.Insights = append(resp.Insights, insightItem{
			Key: "projected", Type: "warning", Severity: "negative",
			Title:  "Projected to Exhaust",
			Metric: fmt.Sprintf("%.0f%%", sum.ProjectedUtil), Sublabel: "projected at reset",
			Desc: fmt.Sprintf("At the current rate, Grok credits may reach 100%% before the reset in %s.", formatDuration(sum.TimeUntilReset)),
		})
	}
	if primary.ResetsAt != nil && !hidden["resets_at"] {
		metric, sublabel := primary.ResetsAt.Format("Jan 2, 15:04 MST"), "reset time"
		if until := time.Until(*primary.ResetsAt); until > 0 {
			metric, sublabel = formatDuration(until), "until reset"
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key: "resets_at", Type: "info", Severity: "info",
			Title:  "Next Reset",
			Metric: metric, Sublabel: sublabel,
			Desc: fmt.Sprintf("The current Grok credit cycle resets at %s.", primary.ResetsAt.Format("Jan 2, 15:04 MST")),
		})
	}
	return resp
}

// currentBoth returns combined quota status for all configured providers.
func (h *Handler) currentBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	visibility := h.providerVisibilitySettings()

	if h.config.HasProvider("synthetic") && providerTelemetryEnabled(visibility, "synthetic") {
		response["synthetic"] = h.buildSyntheticCurrent()
	}
	if h.config.HasProvider("zai") && providerTelemetryEnabled(visibility, "zai") {
		response["zai"] = h.buildZaiCurrent()
	}
	if h.config.HasProvider("anthropic") && providerTelemetryEnabled(visibility, "anthropic") {
		response["anthropic"] = h.buildAnthropicCurrent()
	}
	if h.config.HasProvider("copilot") && providerTelemetryEnabled(visibility, "copilot") {
		response["copilot"] = h.buildCopilotCurrent()
	}
	if h.config.HasProvider("codex") && providerTelemetryEnabled(visibility, "codex") {
		codexAccounts := h.codexUsageAccounts()
		originalAccountCount := len(codexAccounts)
		filteredAccounts := make([]map[string]interface{}, 0, len(codexAccounts))
		for _, acc := range codexAccounts {
			accountID := codexUsageAccountID(acc)
			if codexAccountTelemetryEnabled(visibility, accountID) {
				filteredAccounts = append(filteredAccounts, acc)
			}
		}
		codexAccounts = filteredAccounts
		if len(codexAccounts) > 1 {
			response["codexAccounts"] = codexAccounts
		} else if len(codexAccounts) == 1 {
			response["codex"] = codexAccounts[0]
		} else if originalAccountCount == 0 {
			response["codex"] = h.buildCodexCurrent(DefaultCodexAccountID)
		}
	}
	if h.config.HasProvider("antigravity") && providerTelemetryEnabled(visibility, "antigravity") {
		response["antigravity"] = h.buildAntigravityCurrent()
	}
	if h.config.HasProvider("minimax") && providerTelemetryEnabled(visibility, "minimax") {
		minimaxAccounts := h.minimaxUsageAccounts()
		originalCount := len(minimaxAccounts)
		filtered := make([]map[string]interface{}, 0, len(minimaxAccounts))
		for _, acc := range minimaxAccounts {
			accountID := minimaxUsageAccountID(acc)
			if minimaxAccountTelemetryEnabled(visibility, accountID) {
				filtered = append(filtered, acc)
			}
		}
		minimaxAccounts = filtered
		if len(minimaxAccounts) > 1 {
			response["minimaxAccounts"] = minimaxAccounts
		} else if len(minimaxAccounts) == 1 {
			response["minimax"] = minimaxAccounts[0]
		} else if originalCount == 0 {
			response["minimax"] = h.buildMiniMaxCurrent(h.defaultMiniMaxAccountID())
		}
	}
	if h.config.HasProvider("openrouter") && providerTelemetryEnabled(visibility, "openrouter") {
		response["openrouter"] = h.buildOpenRouterCurrent()
	}
	if h.config.HasProvider("moonshot") && providerTelemetryEnabled(visibility, "moonshot") {
		response["moonshot"] = h.buildMoonshotCurrent()
	}
	if h.config.HasProvider("deepseek") && providerTelemetryEnabled(visibility, "deepseek") {
		response["deepseek"] = h.buildDeepSeekCurrent()
	}
	if h.config.HasProvider("gemini") && providerTelemetryEnabled(visibility, "gemini") {
		response["gemini"] = h.buildGeminiCurrent()
	}
	if h.config.HasProvider("cursor") && providerTelemetryEnabled(visibility, "cursor") {
		response["cursor"] = h.buildCursorCurrent()
	}
	if h.config.HasProvider("grok") && providerTelemetryEnabled(visibility, "grok") {
		response["grok"] = h.buildGrokCurrent()
	}
	if h.config.HasProvider("kimi") && providerTelemetryEnabled(visibility, "kimi") {
		response["kimi"] = h.buildKimiCurrent()
	}
	if h.config.HasProvider("mistral") && providerTelemetryEnabled(visibility, "mistral") {
		response["mistral"] = h.buildMistralCurrent()
	}
	if h.config.HasProvider("opencode") && providerTelemetryEnabled(visibility, "opencode") {
		response["opencode"] = h.buildOpenCodeCurrent()
	}
	if h.config.HasProvider("ollama") && providerTelemetryEnabled(visibility, "ollama") {
		response["ollama"] = h.buildOllamaCurrent()
	}
	if h.config.HasProvider("muse") && providerTelemetryEnabled(visibility, "muse") {
		response["muse"] = h.buildMuseCurrent()
	}
	if h.config.HasProvider("commandcode") && providerTelemetryEnabled(visibility, "commandcode") {
		response["commandcode"] = h.buildCommandCodeCurrent()
	}
	if h.config.HasProvider("zenmux") && providerTelemetryEnabled(visibility, "zenmux") {
		response["zenmux"] = h.buildZenmuxCurrent(r.Context())
	}
	if h.config.HasProvider("alibaba") && providerTelemetryEnabled(visibility, "alibaba") {
		alibabaAccounts := h.alibabaUsageAccounts()
		originalCount := len(alibabaAccounts)
		filtered := make([]map[string]interface{}, 0, len(alibabaAccounts))
		for _, acc := range alibabaAccounts {
			if alibabaAccountTelemetryEnabled(visibility, alibabaUsageAccountID(acc)) {
				filtered = append(filtered, acc)
			}
		}
		alibabaAccounts = filtered
		if len(alibabaAccounts) > 1 {
			response["alibabaAccounts"] = alibabaAccounts
		} else if len(alibabaAccounts) == 1 {
			response["alibaba"] = alibabaAccounts[0]
		} else if originalCount == 0 {
			response["alibaba"] = h.buildAlibabaCurrent(h.defaultAlibabaAccountID())
		}
	}
	respondJSON(w, http.StatusOK, response)
}

// currentSynthetic returns Synthetic quota status
func (h *Handler) currentSynthetic(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildSyntheticCurrent())
}

// buildSyntheticCurrent builds the Synthetic current quota response map.
func (h *Handler) buildSyntheticCurrent() map[string]interface{} {
	response, _, _ := h.buildSyntheticCurrentOK()
	return response
}

// buildSyntheticCurrentOK is buildSyntheticCurrent with an explicit storage
// outcome. The menubar needs to tell a read failure apart from a genuine
// first run: the fallback map is stamped time.Now(), so serving it after a
// failure would show a fake-fresh zero card. readOK is false only when the
// store read itself failed; hasData reports whether a stored snapshot backed
// the payload.
func (h *Handler) buildSyntheticCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt":   now.Format(time.RFC3339),
		"subscription": buildEmptyQuotaResponse("Subscription", "Main API request quota for your plan"),
		"search":       buildEmptyQuotaResponse("Search (Hourly)", "Search endpoint calls, resets every hour"),
		"toolCalls":    buildEmptyQuotaResponse("Tool Call Discounts", "Discounted tool call requests"),
	}

	// Without a tracker the builder cannot read the store, so it can only
	// produce the fabricated fallback. Report that as a failure: the menubar
	// keeps the last good card instead of showing a fake-fresh zero.
	if h.store != nil && h.tracker == nil {
		applyDisplayModeToResponse(response, h.getDisplayMode("synthetic"))
		return response, false, false
	}

	if h.store != nil && h.tracker != nil {
		latest, err := h.store.QueryLatest()
		if err != nil {
			h.logger.Error("failed to query latest snapshot", "error", err)
			applyDisplayModeToResponse(response, h.getDisplayMode("synthetic"))
			return response, false, false
		}

		if latest != nil {
			hasData = true
			response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
			response["subscription"] = buildQuotaResponse("Subscription", "Main API request quota for your plan", latest.Sub, h.tracker, "subscription")
			response["search"] = buildQuotaResponse("Search (Hourly)", "Search endpoint calls, resets every hour", latest.Search, h.tracker, "search")
			response["toolCalls"] = buildQuotaResponse("Tool Call Discounts", "Discounted tool call requests", latest.ToolCall, h.tracker, "toolcall")
		}
	}

	applyDisplayModeToResponse(response, h.getDisplayMode("synthetic"))
	return response, true, hasData
}

// currentZai returns Z.ai quota status
func (h *Handler) currentZai(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildZaiCurrent())
}

// buildZaiCurrent builds the Z.ai current quota response map.
func (h *Handler) buildZaiCurrent() map[string]interface{} {
	response, _, _ := h.buildZaiCurrentOK()
	return response
}

// buildZaiCurrentOK is buildZaiCurrent with an explicit storage outcome. readOK
// is false only when the store read itself failed; the menubar then serves the
// last good card instead of this time.Now()-stamped fallback. hasData reports
// whether a stored snapshot backed the payload.
func (h *Handler) buildZaiCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt":  now.Format(time.RFC3339),
		"tokensLimit": buildEmptyZaiQuotaResponse("Tokens Limit", "Token consumption budget"),
		"timeLimit":   buildEmptyZaiQuotaResponse("Time Limit", "Tool call time budget"),
		"toolCalls":   buildEmptyZaiQuotaResponse("Tool Calls", "Individual tool call breakdown"),
	}

	if h.store != nil {
		latest, err := h.store.QueryLatestZai()
		if err != nil {
			h.logger.Error("failed to query latest Z.ai snapshot", "error", err)
			applyDisplayModeToResponse(response, h.getDisplayMode("zai"))
			return response, false, false
		}

		if latest != nil {
			hasData = true
			response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
			tokensResp := buildZaiTokensQuotaResponse(latest)
			timeResp := buildZaiTimeQuotaResponse(latest)

			// Enrich with tracker data (rate, projection)
			if h.zaiTracker != nil {
				if tokensSummary, err := h.zaiTracker.UsageSummary("tokens"); err == nil && tokensSummary != nil {
					tokensResp["currentRate"] = tokensSummary.CurrentRate
					tokensResp["projectedUsage"] = tokensSummary.ProjectedUsage
				}
				if timeSummary, err := h.zaiTracker.UsageSummary("time"); err == nil && timeSummary != nil {
					timeResp["currentRate"] = timeSummary.CurrentRate
					timeResp["projectedUsage"] = timeSummary.ProjectedUsage
				}
			}

			response["tokensLimit"] = tokensResp
			response["timeLimit"] = timeResp
			response["toolCalls"] = buildZaiToolCallsResponse(latest)
		}
	}

	applyDisplayModeToResponse(response, h.getDisplayMode("zai"))
	return response, true, hasData
}

func buildEmptyQuotaResponse(name, description string) map[string]interface{} {
	return map[string]interface{}{
		"name":                  name,
		"description":           description,
		"usage":                 0.0,
		"limit":                 0.0,
		"percent":               0.0,
		"status":                "healthy",
		"renewsAt":              time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":        "0m",
		"timeUntilResetSeconds": 0,
		"currentRate":           0.0,
		"projectedUsage":        0.0,
		"insight":               "No data available.",
	}
}

func buildEmptyZaiQuotaResponse(name, description string) map[string]interface{} {
	return map[string]interface{}{
		"name":                  name,
		"description":           description,
		"usage":                 0.0,
		"limit":                 0.0,
		"percent":               0.0,
		"status":                "healthy",
		"renewsAt":              time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":        "0m",
		"timeUntilResetSeconds": 0,
	}
}

func buildZaiTokensQuotaResponse(snapshot *api.ZaiSnapshot) map[string]interface{} {
	// Z.ai API: "usage" = total budget/capacity, "currentValue" = actual usage
	budget := snapshot.TokensUsage              // API's "usage" = total budget
	currentUsage := snapshot.TokensCurrentValue // API's "currentValue" = actual usage
	percent := float64(snapshot.TokensPercentage)

	status := "healthy"
	if percent >= 95 {
		status = "critical"
	} else if percent >= 80 {
		status = "danger"
	} else if percent >= 50 {
		status = "warning"
	}

	name, description := "Tokens Limit", "Token consumption budget"
	if snapshot.TokensLimitType == api.ZaiLimitTypeCredit {
		// GLM Coding Plan Lite reports credit windows instead of tokens (#122).
		name, description = "Weekly Credits", "Credit budget for the weekly window"
	}

	result := map[string]interface{}{
		"name":        name,
		"description": description,
		"usage":       currentUsage,
		"limit":       budget,
		"percent":     percent,
		"status":      status,
	}

	if snapshot.TokensNextResetTime != nil {
		timeUntilReset := time.Until(*snapshot.TokensNextResetTime)
		result["renewsAt"] = snapshot.TokensNextResetTime.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(timeUntilReset)
		result["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
	} else {
		result["renewsAt"] = time.Now().UTC().Format(time.RFC3339)
		result["timeUntilReset"] = "N/A"
		result["timeUntilResetSeconds"] = 0
	}

	return result
}

func buildZaiTimeQuotaResponse(snapshot *api.ZaiSnapshot) map[string]interface{} {
	// Z.ai API: "usage" = total budget/capacity, "currentValue" = actual usage
	budget := snapshot.TimeUsage              // API's "usage" = total budget
	currentUsage := snapshot.TimeCurrentValue // API's "currentValue" = actual usage
	percent := float64(snapshot.TimePercentage)

	status := "healthy"
	if percent >= 95 {
		status = "critical"
	} else if percent >= 80 {
		status = "danger"
	} else if percent >= 50 {
		status = "warning"
	}

	name, description := "Time Limit", "Tool call time budget"
	if snapshot.TimeLimitType == api.ZaiLimitTypeCredit {
		// GLM Coding Plan Lite reports credit windows instead of prompts (#122).
		name, description = "5-Hour Credits", "Credit budget for the 5-hour window"
	}

	result := map[string]interface{}{
		"name":                  name,
		"description":           description,
		"usage":                 currentUsage,
		"limit":                 budget,
		"percent":               percent,
		"status":                status,
		"renewsAt":              time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":        "N/A",
		"timeUntilResetSeconds": 0,
	}

	// Legacy TIME_LIMIT carries no reset time; credit windows do.
	if snapshot.TimeNextResetTime != nil {
		timeUntilReset := time.Until(*snapshot.TimeNextResetTime)
		result["renewsAt"] = snapshot.TimeNextResetTime.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(timeUntilReset)
		result["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
	}

	return result
}

func buildZaiToolCallsResponse(snapshot *api.ZaiSnapshot) map[string]interface{} {
	var totalCalls float64
	var details []api.ZaiUsageDetail

	if snapshot.TimeUsageDetails != "" {
		if err := json.Unmarshal([]byte(snapshot.TimeUsageDetails), &details); err == nil {
			for _, d := range details {
				totalCalls += d.Usage
			}
		}
	}

	budget := snapshot.TimeUsage // tool calls draw from the time budget
	percent := 0.0
	if budget > 0 {
		percent = (totalCalls / budget) * 100
	}

	status := "healthy"
	if percent >= 95 {
		status = "critical"
	} else if percent >= 80 {
		status = "danger"
	} else if percent >= 50 {
		status = "warning"
	}

	result := map[string]interface{}{
		"name":                  "Tool Calls",
		"description":           "Individual tool call breakdown",
		"usage":                 totalCalls,
		"limit":                 budget,
		"percent":               percent,
		"status":                status,
		"renewsAt":              time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":        "N/A",
		"timeUntilResetSeconds": 0,
	}

	if len(details) > 0 {
		result["usageDetails"] = details
	}

	return result
}

// zaiToolCallsPercent computes the tool calls utilization from a Z.ai snapshot's time_usage_details.
func zaiToolCallsPercent(snapshot *api.ZaiSnapshot) float64 {
	if snapshot.TimeUsageDetails == "" || snapshot.TimeUsage <= 0 {
		return 0
	}
	var details []api.ZaiUsageDetail
	if err := json.Unmarshal([]byte(snapshot.TimeUsageDetails), &details); err != nil {
		return 0
	}
	var totalCalls float64
	for _, d := range details {
		totalCalls += d.Usage
	}
	return (totalCalls / snapshot.TimeUsage) * 100
}

func buildQuotaResponse(name, description string, info api.QuotaInfo, tr *tracker.Tracker, quotaType string) map[string]interface{} {
	timeUntilReset := time.Until(info.RenewsAt)

	percent := 0.0
	if info.Limit > 0 {
		percent = (info.Requests / info.Limit) * 100
	}

	status := "healthy"
	if percent >= 95 {
		status = "critical"
	} else if percent >= 80 {
		status = "danger"
	} else if percent >= 50 {
		status = "warning"
	}

	result := map[string]interface{}{
		"name":                  name,
		"description":           description,
		"usage":                 info.Requests,
		"limit":                 info.Limit,
		"percent":               percent,
		"status":                status,
		"renewsAt":              info.RenewsAt.Format(time.RFC3339),
		"timeUntilReset":        formatDuration(timeUntilReset),
		"timeUntilResetSeconds": int64(timeUntilReset.Seconds()),
	}

	// Get summary for rate and projection
	if tr != nil {
		summary, err := tr.UsageSummary(quotaType)
		if err == nil && summary != nil {
			result["currentRate"] = summary.CurrentRate
			result["projectedUsage"] = summary.ProjectedUsage
			result["insight"] = buildInsight(name, info, percent, summary)
		}
	}

	// Ensure defaults if summary failed
	if _, ok := result["currentRate"]; !ok {
		result["currentRate"] = 0.0
		result["projectedUsage"] = 0.0
		result["insight"] = buildInsight(name, info, percent, nil)
	}

	return result
}

func buildInsight(name string, info api.QuotaInfo, percent float64, summary *tracker.Summary) string {
	if info.Limit == 0 {
		return "No data available."
	}

	if percent == 0 {
		return fmt.Sprintf("No %s requests in this cycle.", strings.ToLower(name))
	}

	if summary != nil && summary.ProjectedUsage > 0 {
		return fmt.Sprintf("You've used %.1f%% of your %.0f request quota. At current rate, projected %.0f before reset (%.1f%% of limit).",
			percent, info.Limit, summary.ProjectedUsage, (summary.ProjectedUsage/info.Limit)*100)
	}

	return fmt.Sprintf("You've used %.1f%% of your %.0f request quota.", percent, info.Limit)
}

// History returns usage history (API endpoint)
func (h *Handler) History(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch provider {
	case "both":
		h.historyBoth(w, r)
	case "zai":
		h.historyZai(w, r)
	case "synthetic":
		h.historySynthetic(w, r)
	case "anthropic":
		h.historyAnthropic(w, r)
	case "copilot":
		h.historyCopilot(w, r)
	case "codex":
		h.historyCodex(w, r)
	case "antigravity":
		h.historyAntigravity(w, r)
	case "minimax":
		h.historyMiniMax(w, r)
	case "openrouter":
		h.historyOpenRouter(w, r)
	case "moonshot":
		h.historyMoonshot(w, r)
	case "deepseek":
		h.historyDeepSeek(w, r)
	case "gemini":
		h.historyGemini(w, r)
	case "cursor":
		h.historyCursor(w, r)
	case "grok":
		h.historyGrok(w, r)
	case "kimi":
		h.historyKimi(w, r)
	case "mistral":
		h.historyMistral(w, r)
		return
	case "opencode":
		h.historyOpenCode(w, r)
	case "ollama":
		h.historyOllama(w, r)
	case "muse":
		h.historyMuse(w, r)
	case "commandcode":
		h.historyCommandCode(w, r)
	case "zenmux":
		h.historyZenmux(w, r)
	case "alibaba":
		h.historyAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

// historyBoth returns both providers' history.
func (h *Handler) historyBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	historyErrors := map[string]string{}
	visibility := h.providerVisibilitySettings()

	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	start := now.Add(-duration)

	if h.config.HasProvider("synthetic") && providerTelemetryEnabled(visibility, "synthetic") && h.store != nil {
		snapshots, err := h.store.QueryRangeSampled(start, now)
		if err != nil {
			historyErrors["synthetic"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			synData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, s := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				subPct, searchPct, toolPct := 0.0, 0.0, 0.0
				if s.Sub.Limit > 0 {
					subPct = (s.Sub.Requests / s.Sub.Limit) * 100
				}
				if s.Search.Limit > 0 {
					searchPct = (s.Search.Requests / s.Search.Limit) * 100
				}
				if s.ToolCall.Limit > 0 {
					toolPct = (s.ToolCall.Requests / s.ToolCall.Limit) * 100
				}
				synData = append(synData, map[string]interface{}{
					"capturedAt":          s.CapturedAt.Format(time.RFC3339),
					"subscription":        s.Sub.Requests,
					"subscriptionLimit":   s.Sub.Limit,
					"subscriptionPercent": subPct,
					"search":              s.Search.Requests,
					"searchLimit":         s.Search.Limit,
					"searchPercent":       searchPct,
					"toolCalls":           s.ToolCall.Requests,
					"toolCallsLimit":      s.ToolCall.Limit,
					"toolCallsPercent":    toolPct,
				})
			}
			response["synthetic"] = synData
		}
	}

	if h.config.HasProvider("zai") && providerTelemetryEnabled(visibility, "zai") && h.store != nil {
		snapshots, err := h.store.QueryZaiRangeSampled(start, now)
		if err != nil {
			historyErrors["zai"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			zaiData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, s := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				zaiData = append(zaiData, map[string]interface{}{
					"capturedAt":       s.CapturedAt.Format(time.RFC3339),
					"tokensLimit":      s.TokensUsage,
					"tokensUsage":      s.TokensCurrentValue,
					"tokensPercent":    float64(s.TokensPercentage),
					"timeLimit":        s.TimeUsage,
					"timeUsage":        s.TimeCurrentValue,
					"timePercent":      float64(s.TimePercentage),
					"toolCallsPercent": zaiToolCallsPercent(s),
				})
			}
			response["zai"] = zaiData
		}
	}

	if h.config.HasProvider("anthropic") && providerTelemetryEnabled(visibility, "anthropic") && h.store != nil {
		snapshots, err := h.store.QueryAnthropicRangeSampled(start, now)
		if err != nil {
			historyErrors["anthropic"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			anthData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				anthData = append(anthData, entry)
			}
			response["anthropic"] = anthData
		}
	}

	if h.config.HasProvider("copilot") && providerTelemetryEnabled(visibility, "copilot") && h.store != nil {
		snapshots, err := h.store.QueryCopilotRangeSampled(start, now)
		if err != nil {
			historyErrors["copilot"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			copData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					if q.Entitlement > 0 {
						entry[q.Name] = float64(q.Entitlement-q.Remaining) / float64(q.Entitlement) * 100
					}
				}
				copData = append(copData, entry)
			}
			response["copilot"] = copData
		}
	}

	if h.config.HasProvider("codex") && providerTelemetryEnabled(visibility, "codex") && h.store != nil {
		codexAccountUsages, enumerated := h.codexUsageAccountsOK()
		if !enumerated {
			historyErrors["codex"] = "failed to list accounts"
		}
		codexAccounts := make([]map[string]interface{}, 0, len(codexAccountUsages))
		for _, usage := range codexAccountUsages {
			codexAccounts = append(codexAccounts, usage.Usage)
		}
		codexHistories := make([]map[string]interface{}, 0, len(codexAccounts))
		for _, acc := range codexAccounts {
			accountID := codexUsageAccountID(acc)
			if !codexAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			snapshots, err := h.store.QueryCodexRangeSampled(accountID, start, now)
			if err != nil {
				historyErrors[fmt.Sprintf("codex:%d", accountID)] = "history read failed"
				continue
			}
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			codexData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					name := codexNormalizedQuotaName(snap.PlanType, q.Name)
					entry[name] = q.Utilization
				}
				codexData = append(codexData, entry)
			}
			codexHistories = append(codexHistories, map[string]interface{}{
				"accountId":   accountID,
				"accountName": codexUsageAccountName(acc),
				"history":     codexData,
			})
		}

		if len(codexHistories) == 1 {
			if single, ok := codexHistories[0]["history"]; ok {
				response["codex"] = single
			}
		}
		if len(codexHistories) > 0 {
			response["codexAccounts"] = codexHistories
		}
	}

	if h.config.HasProvider("antigravity") && providerTelemetryEnabled(visibility, "antigravity") && h.store != nil {
		snapshots, err := h.store.QueryAntigravityRangeSampled(start, now)
		if err != nil {
			historyErrors["antigravity"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			antData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, model := range snap.Models {
					entry[model.ModelID] = 100 - model.RemainingPercent
				}
				antData = append(antData, entry)
			}
			response["antigravity"] = antData
		}
	}

	if h.config.HasProvider("minimax") && providerTelemetryEnabled(visibility, "minimax") && h.store != nil {
		minimaxAccountUsages, enumerated := h.minimaxUsageAccountsOK()
		if !enumerated {
			historyErrors["minimax"] = "failed to list accounts"
		}
		minimaxAccounts := make([]map[string]interface{}, 0, len(minimaxAccountUsages))
		for _, usage := range minimaxAccountUsages {
			minimaxAccounts = append(minimaxAccounts, usage.Usage)
		}
		minimaxHistories := make([]map[string]interface{}, 0, len(minimaxAccounts))
		for _, acc := range minimaxAccounts {
			accountID := minimaxUsageAccountID(acc)
			if !minimaxAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			snapshots, err := h.store.QueryMiniMaxRangeSampled(start, now, accountID)
			if err != nil {
				historyErrors[fmt.Sprintf("minimax:%d", accountID)] = "history read failed"
				continue
			}
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			mmData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, g := range snap.GroupByPool() {
					entry[api.MiniMaxGroupDisplayName(g.ModelNames)] = g.Quota.UsedPercent
				}
				mmData = append(mmData, entry)
			}
			minimaxHistories = append(minimaxHistories, map[string]interface{}{
				"accountId":   accountID,
				"accountName": minimaxUsageAccountName(acc),
				"history":     mmData,
			})
		}

		if len(minimaxHistories) == 1 {
			if single, ok := minimaxHistories[0]["history"]; ok {
				response["minimax"] = single
			}
		}
		if len(minimaxHistories) > 0 {
			response["minimaxAccounts"] = minimaxHistories
		}
	}

	if h.config.HasProvider("openrouter") && providerTelemetryEnabled(visibility, "openrouter") && h.store != nil {
		snapshots, err := h.store.QueryOpenRouterRangeSampled(start, now)
		if err != nil {
			historyErrors["openrouter"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			orData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, s := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": s.CapturedAt.Format(time.RFC3339),
					"usage":      s.Usage,
					"usageDaily": s.UsageDaily,
					"isFreeTier": s.IsFreeTier,
				}
				if s.Limit != nil {
					entry["limit"] = *s.Limit
					if *s.Limit > 0 {
						entry["percent"] = (s.Usage / *s.Limit) * 100
					}
				}
				orData = append(orData, entry)
			}
			response["openrouter"] = orData
		}
	}

	if h.config.HasProvider("moonshot") && providerTelemetryEnabled(visibility, "moonshot") && h.store != nil {
		snapshots, err := h.store.QueryMoonshotRangeSampled(start, now)
		if err != nil {
			historyErrors["moonshot"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			msData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, s := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt":        s.CapturedAt.Format(time.RFC3339),
					"available_balance": s.AvailableBalance,
					"voucher_balance":   s.VoucherBalance,
					"cash_balance":      s.CashBalance,
				}
				msData = append(msData, entry)
			}
			response["moonshot"] = msData
		}
	}

	if h.config.HasProvider("deepseek") && providerTelemetryEnabled(visibility, "deepseek") && h.store != nil {
		snapshots, err := h.store.QueryDeepSeekRangeSampled(start, now)
		if err != nil {
			historyErrors["deepseek"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			dsData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, s := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt":        s.CapturedAt.Format(time.RFC3339),
					"available":         s.IsAvailable,
					"currency":          s.Currency,
					"total_balance":     s.TotalBalance,
					"granted_balance":   s.GrantedBalance,
					"topped_up_balance": s.ToppedUpBalance,
				}
				dsData = append(dsData, entry)
			}
			response["deepseek"] = dsData
		}
	}

	if h.config.HasProvider("gemini") && providerTelemetryEnabled(visibility, "gemini") && h.store != nil {
		snapshots, err := h.store.QueryGeminiRangeSampled(start, now)
		if err != nil {
			historyErrors["gemini"] = "history read failed"
		} else {
			// Filter empty snapshots and aggregate by family
			var valid []*api.GeminiSnapshot
			for _, s := range snapshots {
				if len(s.Quotas) > 0 {
					valid = append(valid, s)
				}
			}
			step := downsampleStep(len(valid), maxChartPoints)
			last := len(valid) - 1
			gemData := make([]map[string]interface{}, 0, min(len(valid), maxChartPoints))
			for i, snap := range valid {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{"capturedAt": snap.CapturedAt.Format(time.RFC3339)}
				families := api.AggregateGeminiByFamily(snap.Quotas)
				for _, fq := range families {
					entry[fq.FamilyID] = fq.UsagePercent
				}
				gemData = append(gemData, entry)
			}
			response["gemini"] = gemData
		}
	}

	if h.config.HasProvider("cursor") && providerTelemetryEnabled(visibility, "cursor") && h.store != nil {
		snapshots, err := h.store.QueryCursorRange(start, now, 200)
		if err != nil {
			historyErrors["cursor"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			cursorData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				cursorData = append(cursorData, entry)
			}
			response["cursor"] = cursorData
		}
	}

	if h.config.HasProvider("grok") && providerTelemetryEnabled(visibility, "grok") && h.store != nil {
		snaps, err := h.store.QueryGrokRangeSampled(store.DefaultGrokAccountID, start, now)
		if err != nil {
			historyErrors["grok"] = "history read failed"
		} else {
			withQuotas := make([]*api.GrokSnapshot, 0, len(snaps))
			for _, s := range snaps {
				if len(s.Quotas) > 0 {
					withQuotas = append(withQuotas, s)
				}
			}
			step := downsampleStep(len(withQuotas), maxChartPoints)
			last := len(withQuotas) - 1
			grokData := make([]map[string]interface{}, 0, min(len(withQuotas), maxChartPoints))
			for i, s := range withQuotas {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{"capturedAt": s.CapturedAt.Format(time.RFC3339)}
				for _, q := range s.Quotas {
					entry[q.Name] = q.Utilization
				}
				grokData = append(grokData, entry)
			}
			response["grok"] = grokData
		}
	}

	if h.config.HasProvider("kimi") && providerTelemetryEnabled(visibility, "kimi") && h.store != nil {
		snaps, err := h.store.QueryKimiRangeSampled(store.DefaultKimiAccountID, start, now)
		if err != nil {
			historyErrors["kimi"] = "history read failed"
		} else {
			withQuotas := make([]*api.KimiSnapshot, 0, len(snaps))
			for _, s := range snaps {
				if len(s.Quotas) > 0 {
					withQuotas = append(withQuotas, s)
				}
			}
			step := downsampleStep(len(withQuotas), maxChartPoints)
			last := len(withQuotas) - 1
			kimiData := make([]map[string]interface{}, 0, min(len(withQuotas), maxChartPoints))
			for i, s := range withQuotas {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{"capturedAt": s.CapturedAt.Format(time.RFC3339)}
				for _, q := range s.Quotas {
					entry[q.Name] = q.Utilization
				}
				kimiData = append(kimiData, entry)
			}
			response["kimi"] = kimiData
		}
	}

	if h.config.HasProvider("mistral") && providerTelemetryEnabled(visibility, "mistral") && h.store != nil {
		rows, err := h.store.MistralHistory(r.Context(), start, now, 200)
		if err != nil {
			historyErrors["mistral"] = "history read failed"
		} else {
			response["mistral"] = rows
		}
	}
	if h.config.HasProvider("opencode") && providerTelemetryEnabled(visibility, "opencode") && h.store != nil {
		snapshots, err := h.store.QueryOpenCodeChartRange(start, now)
		if err != nil {
			historyErrors["opencode"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			opencodeData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				opencodeData = append(opencodeData, entry)
			}
			response["opencode"] = opencodeData
		}
	}

	if h.config.HasProvider("ollama") && providerTelemetryEnabled(visibility, "ollama") && h.store != nil {
		snapshots, err := h.store.QueryOllamaRangeSampled(start, now)
		if err != nil {
			historyErrors["ollama"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			ollamaData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				ollamaData = append(ollamaData, entry)
			}
			response["ollama"] = ollamaData
		}
	}

	if h.config.HasProvider("muse") && providerTelemetryEnabled(visibility, "muse") && h.store != nil {
		snapshots, err := h.store.QueryMuseRange(start, now, 200)
		if err != nil {
			historyErrors["muse"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			museData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				museData = append(museData, entry)
			}
			response["muse"] = museData
		}
	}

	if h.config.HasProvider("commandcode") && providerTelemetryEnabled(visibility, "commandcode") && h.store != nil {
		snapshots, err := h.store.QueryCommandCodeChartRange(start, now)
		if err != nil {
			historyErrors["commandcode"] = "history read failed"
		} else {
			step := downsampleStep(len(snapshots), maxChartPoints)
			last := len(snapshots) - 1
			ccData := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
			for i, snap := range snapshots {
				if step > 1 && i != 0 && i != last && i%step != 0 {
					continue
				}
				entry := map[string]interface{}{
					"capturedAt": snap.CapturedAt.Format(time.RFC3339),
				}
				for _, q := range snap.Quotas {
					entry[q.Name] = q.Utilization
				}
				ccData = append(ccData, entry)
			}
			response["commandcode"] = ccData
		}
	}

	if h.config.HasProvider("zenmux") && providerTelemetryEnabled(visibility, "zenmux") && h.store != nil {
		rows, err := h.zenmuxHistoryRange(start, now)
		if err != nil {
			historyErrors["zenmux"] = "history read failed"
		} else {
			response["zenmux"] = rows
		}
	}

	if h.config.HasProvider("alibaba") && providerTelemetryEnabled(visibility, "alibaba") && h.store != nil {
		alibabaAccountUsages, enumerated := h.alibabaUsageAccountsOK()
		if !enumerated {
			historyErrors["alibaba"] = "failed to list accounts"
		}
		alibabaHistories := make([]map[string]interface{}, 0, len(alibabaAccountUsages))
		for _, usage := range alibabaAccountUsages {
			accountID := alibabaUsageAccountID(usage.Usage)
			if !alibabaAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			snapshots, err := h.store.QueryAlibabaChartRange(start, now, accountID)
			if err != nil {
				historyErrors[fmt.Sprintf("alibaba:%d", accountID)] = "history read failed"
				continue
			}
			alibabaHistories = append(alibabaHistories, map[string]interface{}{
				"accountId":   accountID,
				"accountName": alibabaUsageAccountName(usage.Usage),
				"history":     alibabaFlatHistory(snapshots),
			})
		}
		if len(alibabaHistories) == 1 {
			response["alibaba"] = alibabaHistories[0]["history"]
		}
		if len(alibabaHistories) > 0 {
			response["alibabaAccounts"] = alibabaHistories
		}
	}

	if len(historyErrors) > 0 {
		response["errors"] = historyErrors
		w.Header().Set(partialResponseHeader, "1")
	}

	respondJSON(w, http.StatusOK, response)
}

// historySynthetic returns Synthetic usage history
func (h *Handler) historySynthetic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	start := now.Add(-duration)
	end := now

	snapshots, err := h.store.QueryRangeSampled(start, end)
	if err != nil {
		h.logger.Error("failed to query history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snapshot := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}

		subPercent := 0.0
		if snapshot.Sub.Limit > 0 {
			subPercent = (snapshot.Sub.Requests / snapshot.Sub.Limit) * 100
		}

		searchPercent := 0.0
		if snapshot.Search.Limit > 0 {
			searchPercent = (snapshot.Search.Requests / snapshot.Search.Limit) * 100
		}

		toolPercent := 0.0
		if snapshot.ToolCall.Limit > 0 {
			toolPercent = (snapshot.ToolCall.Requests / snapshot.ToolCall.Limit) * 100
		}

		response = append(response, map[string]interface{}{
			"capturedAt":          snapshot.CapturedAt.Format(time.RFC3339),
			"subscription":        snapshot.Sub.Requests,
			"subscriptionLimit":   snapshot.Sub.Limit,
			"subscriptionPercent": subPercent,
			"search":              snapshot.Search.Requests,
			"searchLimit":         snapshot.Search.Limit,
			"searchPercent":       searchPercent,
			"toolCalls":           snapshot.ToolCall.Requests,
			"toolCallsLimit":      snapshot.ToolCall.Limit,
			"toolCallsPercent":    toolPercent,
		})
	}

	respondJSON(w, http.StatusOK, response)
}

// historyZai returns Z.ai usage history
func (h *Handler) historyZai(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	start := now.Add(-duration)
	end := now

	snapshots, err := h.store.QueryZaiRangeSampled(start, end)
	if err != nil {
		h.logger.Error("failed to query Z.ai history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snapshot := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		// Z.ai API: "usage" = budget, "currentValue" = actual usage, "percentage" = server %
		response = append(response, map[string]interface{}{
			"capturedAt":       snapshot.CapturedAt.Format(time.RFC3339),
			"tokensLimit":      snapshot.TokensUsage,        // budget
			"tokensUsage":      snapshot.TokensCurrentValue, // actual usage
			"tokensPercent":    float64(snapshot.TokensPercentage),
			"timeLimit":        snapshot.TimeUsage,        // budget
			"timeUsage":        snapshot.TimeCurrentValue, // actual usage
			"timePercent":      float64(snapshot.TimePercentage),
			"toolCallsPercent": zaiToolCallsPercent(snapshot),
		})
	}

	respondJSON(w, http.StatusOK, response)
}

// currentOpenRouter returns OpenRouter credits status
func (h *Handler) currentOpenRouter(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildOpenRouterCurrent())
}

// buildOpenRouterCurrent builds the OpenRouter current credits response map.
func (h *Handler) buildOpenRouterCurrent() map[string]interface{} {
	response, _, _ := h.buildOpenRouterCurrentOK()
	return response
}

// buildOpenRouterCurrentOK is buildOpenRouterCurrent with an explicit storage
// outcome. readOK is false only when the store read itself failed; the menubar
// then serves the last good card instead of this time.Now()-stamped fallback.
// hasData reports whether a stored snapshot backed the payload.
func (h *Handler) buildOpenRouterCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt": now.Format(time.RFC3339),
		"credits": map[string]interface{}{
			"name":        "Credits",
			"description": "OpenRouter API credits usage",
			"usage":       0.0,
			"limit":       nil,
			"remaining":   nil,
			"percent":     0.0,
			"isFreeTier":  false,
			"rate":        0.0,
			"projected":   0.0,
		},
	}

	if h.store != nil {
		latest, err := h.store.QueryLatestOpenRouter()
		if err != nil {
			h.logger.Error("failed to query latest OpenRouter snapshot", "error", err)
			return response, false, false
		}

		if latest != nil {
			hasData = true
			response["hasData"] = true
			response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
			credits := map[string]interface{}{
				"name":        "Credits",
				"description": "OpenRouter API credits usage",
				"usage":       latest.Usage,
				"usageDaily":  latest.UsageDaily,
				"limit":       nil,
				"remaining":   nil,
				"percent":     0.0,
				"isFreeTier":  latest.IsFreeTier,
				"rate":        0.0,
				"projected":   0.0,
			}
			if latest.Limit != nil && *latest.Limit > 0 {
				credits["limit"] = *latest.Limit
				credits["percent"] = (latest.Usage / *latest.Limit) * 100
			}
			if latest.LimitRemaining != nil {
				credits["remaining"] = *latest.LimitRemaining
			}

			// Enrich with tracker data
			if h.openrouterTracker != nil {
				if summary, err := h.openrouterTracker.UsageSummary(); err == nil && summary != nil {
					credits["rate"] = summary.CurrentRate
					credits["projected"] = summary.ProjectedUsage
					credits["completedCycles"] = summary.CompletedCycles
					credits["avgPerCycle"] = summary.AvgPerCycle
					credits["peakCycle"] = summary.PeakCycle
					credits["totalTracked"] = summary.TotalTracked
					if !summary.TrackingSince.IsZero() {
						credits["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
					}
				}
			}

			response["credits"] = credits
		}
	}

	return response, true, hasData
}

// historyOpenRouter returns OpenRouter usage history
func (h *Handler) historyOpenRouter(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	start := now.Add(-duration)
	end := now

	snapshots, err := h.store.QueryOpenRouterRangeSampled(start, end)
	if err != nil {
		h.logger.Error("failed to query OpenRouter history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	histResp := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snapshot := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{
			"capturedAt": snapshot.CapturedAt.Format(time.RFC3339),
			"usage":      snapshot.Usage,
			"usageDaily": snapshot.UsageDaily,
		}
		if snapshot.Limit != nil && *snapshot.Limit > 0 {
			entry["percent"] = (snapshot.Usage / *snapshot.Limit) * 100
		}
		histResp = append(histResp, entry)
	}

	respondJSON(w, http.StatusOK, histResp)
}

// cyclesOpenRouter returns OpenRouter cycle data
func (h *Handler) cyclesOpenRouter(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	quotaType := "credits"
	response := make([]map[string]interface{}, 0)

	active, err := h.store.QueryActiveOpenRouterCycle(quotaType)
	if err != nil {
		h.logger.Error("failed to query active OpenRouter cycle", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	if active != nil {
		response = append(response, openrouterCycleToMap(active))
	}

	history, err := h.store.QueryOpenRouterCycleHistory(quotaType, 200)
	if err != nil {
		h.logger.Error("failed to query OpenRouter cycle history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	for _, cycle := range history {
		response = append(response, openrouterCycleToMap(cycle))
	}

	respondJSON(w, http.StatusOK, response)
}

func openrouterCycleToMap(cycle *store.OpenRouterResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":           cycle.ID,
		"quotaType":    cycle.QuotaType,
		"cycleStart":   cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":     nil,
		"peakRequests": cycle.PeakUsage,
		"totalDelta":   cycle.TotalDelta,
	}

	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}

	return result
}

// summaryOpenRouter returns OpenRouter usage summary
func (h *Handler) summaryOpenRouter(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildOpenRouterSummaryMap())
}

// buildOpenRouterSummaryMap builds the OpenRouter summary response.
func (h *Handler) buildOpenRouterSummaryMap() map[string]interface{} {
	response := map[string]interface{}{
		"credits": map[string]interface{}{
			"quotaType":       "credits",
			"currentUsage":    0.0,
			"currentLimit":    0.0,
			"usagePercent":    0.0,
			"currentRate":     0.0,
			"projectedUsage":  0.0,
			"completedCycles": 0,
			"avgPerCycle":     0.0,
			"peakCycle":       0.0,
			"totalTracked":    0.0,
			"trackingSince":   nil,
		},
	}

	if h.openrouterTracker != nil {
		if summary, err := h.openrouterTracker.UsageSummary(); err == nil && summary != nil {
			response["credits"] = map[string]interface{}{
				"quotaType":       summary.QuotaType,
				"currentUsage":    summary.CurrentUsage,
				"currentLimit":    summary.CurrentLimit,
				"usagePercent":    summary.UsagePercent,
				"currentRate":     summary.CurrentRate,
				"projectedUsage":  summary.ProjectedUsage,
				"completedCycles": summary.CompletedCycles,
				"avgPerCycle":     summary.AvgPerCycle,
				"peakCycle":       summary.PeakCycle,
				"totalTracked":    summary.TotalTracked,
				"trackingSince":   nil,
				"isFreeTier":      summary.IsFreeTier,
			}
			if !summary.TrackingSince.IsZero() {
				response["credits"].(map[string]interface{})["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
			}
		}
		return response
	}

	// Fallback to snapshot-only summary
	if h.store != nil {
		latest, err := h.store.QueryLatestOpenRouter()
		if err != nil {
			h.logger.Error("failed to query latest OpenRouter snapshot", "error", err)
			return response
		}
		if latest != nil {
			creditsMap := response["credits"].(map[string]interface{})
			creditsMap["currentUsage"] = latest.Usage
			if latest.Limit != nil && *latest.Limit > 0 {
				creditsMap["currentLimit"] = *latest.Limit
				creditsMap["usagePercent"] = (latest.Usage / *latest.Limit) * 100
			}
		}
	}

	return response
}

// insightsOpenRouter returns OpenRouter insights
func (h *Handler) insightsOpenRouter(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildOpenRouterInsights(hidden))
}

// buildOpenRouterInsights builds the OpenRouter insights response.
func (h *Handler) buildOpenRouterInsights(hidden map[string]bool) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}

	if h.store == nil {
		return resp
	}

	latest, err := h.store.QueryLatestOpenRouter()
	markPartial(&resp.partial, err)
	if err != nil {
		h.logger.Error("failed to query OpenRouter data for insights", "error", err)
		return resp
	}

	if latest == nil {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to collect OpenRouter usage data. Insights appear after a few snapshots.",
		})
		return resp
	}

	now := time.Now().UTC()

	// Stats cards
	if !hidden["usage"] {
		usageLabel := fmt.Sprintf("$%.4f", latest.Usage)
		resp.Stats = append(resp.Stats, insightStat{
			Label: "Total Usage", Value: usageLabel, Sublabel: "credits consumed",
		})
	}

	if !hidden["daily_usage"] {
		dailyLabel := fmt.Sprintf("$%.4f", latest.UsageDaily)
		resp.Stats = append(resp.Stats, insightStat{
			Label: "Daily Usage", Value: dailyLabel, Sublabel: "today",
		})
	}

	if latest.Limit != nil && *latest.Limit > 0 && !hidden["remaining"] {
		remaining := *latest.Limit - latest.Usage
		if remaining < 0 {
			remaining = 0
		}
		pct := (latest.Usage / *latest.Limit) * 100
		resp.Stats = append(resp.Stats, insightStat{
			Label: "Remaining", Value: fmt.Sprintf("$%.4f", remaining), Sublabel: fmt.Sprintf("%.1f%% used", pct),
		})
	}

	if h.openrouterTracker != nil {
		if summary, err := h.openrouterTracker.UsageSummary(); err == nil && summary != nil {
			if !hidden["rate"] && summary.CurrentRate > 0 {
				resp.Stats = append(resp.Stats, insightStat{
					Label: "Usage Rate", Value: fmt.Sprintf("$%.4f/hr", summary.CurrentRate), Sublabel: "current rate",
				})
			}
		}
	}

	// Insights
	if latest.IsFreeTier && !hidden["free_tier"] {
		resp.Insights = append(resp.Insights, insightItem{
			Key: "free_tier", Type: "info", Severity: "info",
			Title: "Free Tier",
			Desc:  "You're on the OpenRouter free tier. Some models may have limited access.",
		})
	}

	if latest.Limit != nil && *latest.Limit > 0 {
		pct := (latest.Usage / *latest.Limit) * 100
		if pct >= 90 {
			if !hidden["high_usage"] {
				resp.Insights = append(resp.Insights, insightItem{
					Key: "high_usage", Type: "warning", Severity: "negative",
					Title:  "High Credit Usage",
					Metric: fmt.Sprintf("%.1f%%", pct), Sublabel: "of credit limit used",
					Desc: fmt.Sprintf("You've used %.1f%% of your $%.2f credit limit.", pct, *latest.Limit),
				})
			}
		} else if pct >= 75 && !hidden["moderate_usage"] {
			resp.Insights = append(resp.Insights, insightItem{
				Key: "moderate_usage", Type: "info", Severity: "warning",
				Title:  "Moderate Credit Usage",
				Metric: fmt.Sprintf("%.1f%%", pct), Sublabel: "of credit limit used",
				Desc: fmt.Sprintf("You've used %.1f%% of your $%.2f credit limit.", pct, *latest.Limit),
			})
		}
	}

	_ = now // for potential future time-based insights

	return resp
}

// cycleOverviewOpenRouter returns OpenRouter cycle overview.
func (h *Handler) cycleOverviewOpenRouter(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	quotaType := "credits"
	var cycles []map[string]interface{}

	if active, err := h.store.QueryActiveOpenRouterCycle(quotaType); err == nil && active != nil {
		cycles = append(cycles, openrouterCycleToMap(active))
	}
	if history, err := h.store.QueryOpenRouterCycleHistory(quotaType, 50); err == nil {
		for _, c := range history {
			cycles = append(cycles, openrouterCycleToMap(c))
		}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    quotaType,
		"provider":   "openrouter",
		"quotaNames": []string{"credits"},
		"cycles":     cycles,
	})
}

// loggingHistoryOpenRouter returns OpenRouter polling history.
func (h *Handler) loggingHistoryOpenRouter(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"provider": "openrouter", "quotaNames": []string{}, "logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)

	snapshots, err := h.store.QueryOpenRouterRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query OpenRouter logging history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	quotaNames := []string{"credits"}
	type quotaVal struct {
		Name     string
		Value    float64
		Limit    float64
		Percent  float64
		HasValue bool
		HasLimit bool
	}

	capturedAt := make([]string, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]quotaVal, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt.Format(time.RFC3339))
		ids = append(ids, snap.ID)

		limitVal := 0.0
		pct := 0.0
		hasLimit := false
		if snap.Limit != nil && *snap.Limit > 0 {
			limitVal = *snap.Limit
			pct = (snap.Usage / *snap.Limit) * 100
			hasLimit = true
		}

		row := map[string]quotaVal{
			"credits": {
				Name:     "credits",
				Value:    snap.Usage,
				Limit:    limitVal,
				Percent:  pct,
				HasValue: true,
				HasLimit: hasLimit,
			},
		}
		series = append(series, row)
	}

	// Build logs manually since loggingHistoryRowsFromSnapshots expects specific types
	logs := make([]map[string]interface{}, 0, len(snapshots))
	for i := range snapshots {
		entry := map[string]interface{}{
			"capturedAt": capturedAt[i],
			"id":         ids[i],
			"quotas":     map[string]interface{}{},
		}
		quotas := map[string]interface{}{}
		for _, qn := range quotaNames {
			if qv, ok := series[i][qn]; ok {
				quotas[qn] = map[string]interface{}{
					"name":     qv.Name,
					"value":    qv.Value,
					"limit":    qv.Limit,
					"percent":  qv.Percent,
					"hasValue": qv.HasValue,
					"hasLimit": qv.HasLimit,
				}
			}
		}
		entry["quotas"] = quotas
		logs = append(logs, entry)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "openrouter",
		"quotaNames": quotaNames,
		"logs":       logs,
	})
}

// Cycles returns reset cycle data (API endpoint)
func (h *Handler) Cycles(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch provider {
	case "both":
		h.cyclesBoth(w, r)
	case "zai":
		h.cyclesZai(w, r)
	case "synthetic":
		h.cyclesSynthetic(w, r)
	case "anthropic":
		h.cyclesAnthropic(w, r)
	case "copilot":
		h.cyclesCopilot(w, r)
	case "codex":
		h.cyclesCodex(w, r)
	case "antigravity":
		h.cyclesAntigravity(w, r)
	case "minimax":
		h.cyclesMiniMax(w, r)
	case "openrouter":
		h.cyclesOpenRouter(w, r)
	case "moonshot":
		h.cyclesMoonshot(w, r)
	case "deepseek":
		h.cyclesDeepSeek(w, r)
	case "gemini":
		h.cyclesGemini(w, r)
	case "cursor":
		h.cyclesCursor(w, r)
	case "grok":
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
	case "kimi":
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
	case "mistral":
		h.cyclesMistral(w, r)
		return
	case "opencode":
		h.cyclesOpenCode(w, r)
	case "ollama":
		h.cyclesOllama(w, r)
	case "muse":
		h.cyclesMuse(w, r)
	case "commandcode":
		h.cyclesCommandCode(w, r)
	case "alibaba":
		h.cyclesAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

// cyclesBoth returns combined cycles from all configured providers.
func (h *Handler) cyclesBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	if h.store == nil {
		respondJSON(w, http.StatusOK, response)
		return
	}

	if h.config.HasProvider("synthetic") {
		quotaType := r.URL.Query().Get("type")
		if quotaType == "" {
			quotaType = "subscription"
		}
		var synCycles []map[string]interface{}
		if active, err := h.store.QueryActiveCycle(quotaType); err == nil && active != nil {
			synCycles = append(synCycles, cycleToMap(active))
		}
		if history, err := h.store.QueryCycleHistory(quotaType, 50); err == nil {
			for _, c := range history {
				synCycles = append(synCycles, cycleToMap(c))
			}
		}
		response["synthetic"] = synCycles
	}

	if h.config.HasProvider("zai") {
		zaiType := r.URL.Query().Get("zaiType")
		if zaiType == "" {
			zaiType = "tokens"
		}
		var zaiCycles []map[string]interface{}
		if active, err := h.store.QueryActiveZaiCycle(zaiType); err == nil && active != nil {
			zaiCycles = append(zaiCycles, zaiCycleToMap(active))
		}
		if history, err := h.store.QueryZaiCycleHistory(zaiType, 50); err == nil {
			for _, c := range history {
				zaiCycles = append(zaiCycles, zaiCycleToMap(c))
			}
		}
		response["zai"] = zaiCycles
	}

	if h.config.HasProvider("anthropic") {
		anthType := r.URL.Query().Get("anthropicType")
		if anthType == "" {
			anthType = "five_hour"
		}
		var anthCycles []map[string]interface{}
		// Reject stale/unknown quota keys; leave the list empty.
		if api.IsKnownAnthropicQuota(anthType) {
			if active, err := h.store.QueryActiveAnthropicCycle(anthType); err == nil && active != nil {
				anthCycles = append(anthCycles, anthropicCycleToMap(active))
			}
			if history, err := h.store.QueryAnthropicCycleHistory(anthType, 200); err == nil {
				for _, c := range history {
					anthCycles = append(anthCycles, anthropicCycleToMap(c))
				}
			}
		}
		response["anthropic"] = anthCycles
	}

	if h.config.HasProvider("codex") {
		codexType := r.URL.Query().Get("codexType")
		if codexType == "" {
			codexType = r.URL.Query().Get("type")
		}
		if codexType == "" {
			codexType = "five_hour"
		}
		var codexCycles []map[string]interface{}
		if active, err := h.store.QueryActiveCodexCycle(DefaultCodexAccountID, codexType); err == nil && active != nil {
			codexCycles = append(codexCycles, codexCycleToMap(active))
		}
		if history, err := h.store.QueryCodexCycleHistory(DefaultCodexAccountID, codexType, 200); err == nil {
			for _, c := range history {
				codexCycles = append(codexCycles, codexCycleToMap(c))
			}
		}
		response["codex"] = codexCycles
	}

	if h.config.HasProvider("antigravity") {
		modelIDs, err := h.store.QueryAllAntigravityModelIDs()
		if err == nil {
			var antigravityCycles []map[string]interface{}
			for _, modelID := range modelIDs {
				if active, err := h.store.QueryActiveAntigravityCycle(modelID); err == nil && active != nil {
					antigravityCycles = append(antigravityCycles, antigravityCycleToMap(active))
				}
				if history, err := h.store.QueryAntigravityCycleHistory(modelID, 50); err == nil {
					for _, c := range history {
						antigravityCycles = append(antigravityCycles, antigravityCycleToMap(c))
					}
				}
			}
			response["antigravity"] = antigravityCycles
		}
	}
	if h.config.HasProvider("minimax") {
		minimaxAccID := h.parseMiniMaxAccountID(r)
		modelNames, err := h.store.QueryAllMiniMaxModelNames(minimaxAccID)
		if err == nil {
			var minimaxCycles []map[string]interface{}
			for _, modelName := range modelNames {
				if active, err := h.store.QueryActiveMiniMaxCycle(modelName, minimaxAccID); err == nil && active != nil {
					minimaxCycles = append(minimaxCycles, minimaxCycleToMap(active))
				}
				if history, err := h.store.QueryMiniMaxCycleHistory(modelName, minimaxAccID, 50); err == nil {
					for _, c := range history {
						minimaxCycles = append(minimaxCycles, minimaxCycleToMap(c))
					}
				}
			}
			response["minimax"] = minimaxCycles
		}
	}
	if h.config.HasProvider("openrouter") {
		quotaType := "credits"
		var orCycles []map[string]interface{}
		if active, err := h.store.QueryActiveOpenRouterCycle(quotaType); err == nil && active != nil {
			orCycles = append(orCycles, openrouterCycleToMap(active))
		}
		if history, err := h.store.QueryOpenRouterCycleHistory(quotaType, 50); err == nil {
			for _, c := range history {
				orCycles = append(orCycles, openrouterCycleToMap(c))
			}
		}
		response["openrouter"] = map[string]interface{}{
			"groupBy":    quotaType,
			"provider":   "openrouter",
			"quotaNames": []string{"credits"},
			"cycles":     orCycles,
		}
	}

	if h.config.HasProvider("moonshot") {
		response["moonshot"] = h.moonshotCycleOverview()
	}

	if h.config.HasProvider("deepseek") {
		response["deepseek"] = h.deepseekCycleOverview(h.deepseekCurrency(""))
	}

	if h.config.HasProvider("gemini") {
		response["gemini"] = []interface{}{}
	}

	respondJSON(w, http.StatusOK, response)
}

// cyclesSynthetic returns Synthetic reset cycles
func (h *Handler) cyclesSynthetic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	quotaType := r.URL.Query().Get("type")
	if quotaType == "" {
		quotaType = "subscription"
	}

	validTypes := map[string]bool{
		"subscription": true,
		"search":       true,
		"toolcall":     true,
	}

	if !validTypes[quotaType] {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid quota type: %s", quotaType))
		return
	}

	// Get both active and completed cycles
	response := []map[string]interface{}{}

	active, err := h.store.QueryActiveCycle(quotaType)
	if err != nil {
		h.logger.Error("failed to query active cycle", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	if active != nil {
		response = append(response, cycleToMap(active))
	}

	history, err := h.store.QueryCycleHistory(quotaType, 200)
	if err != nil {
		h.logger.Error("failed to query cycle history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	for _, cycle := range history {
		response = append(response, cycleToMap(cycle))
	}

	respondJSON(w, http.StatusOK, response)
}

// cyclesZai returns Z.ai reset cycles
func (h *Handler) cyclesZai(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	quotaType := r.URL.Query().Get("type")
	if quotaType == "" {
		quotaType = "tokens"
	}

	validTypes := map[string]bool{
		"tokens": true,
		"time":   true,
	}

	if !validTypes[quotaType] {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid quota type: %s", quotaType))
		return
	}

	// Get both active and completed cycles
	response := []map[string]interface{}{}

	active, err := h.store.QueryActiveZaiCycle(quotaType)
	if err != nil {
		h.logger.Error("failed to query active Z.ai cycle", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	if active != nil {
		response = append(response, zaiCycleToMap(active))
	}

	history, err := h.store.QueryZaiCycleHistory(quotaType, 200)
	if err != nil {
		h.logger.Error("failed to query Z.ai cycle history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	for _, cycle := range history {
		response = append(response, zaiCycleToMap(cycle))
	}

	respondJSON(w, http.StatusOK, response)
}

func cycleToMap(cycle *store.ResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":           cycle.ID,
		"quotaType":    cycle.QuotaType,
		"cycleStart":   cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":     nil,
		"renewsAt":     cycle.RenewsAt.Format(time.RFC3339),
		"peakRequests": cycle.PeakRequests,
		"totalDelta":   cycle.TotalDelta,
	}

	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}

	return result
}

func zaiCycleToMap(cycle *store.ZaiResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":           cycle.ID,
		"quotaType":    cycle.QuotaType,
		"cycleStart":   cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":     nil,
		"peakRequests": cycle.PeakValue, // normalized to match Synthetic field name for frontend
		"totalDelta":   cycle.TotalDelta,
	}

	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}

	if cycle.NextReset != nil {
		result["renewsAt"] = cycle.NextReset.Format(time.RFC3339)
	}

	return result
}

// Summary returns usage summary (API endpoint)
func (h *Handler) Summary(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch provider {
	case "both":
		h.summaryBoth(w, r)
	case "zai":
		h.summaryZai(w, r)
	case "synthetic":
		h.summarySynthetic(w, r)
	case "anthropic":
		h.summaryAnthropic(w, r)
	case "copilot":
		h.summaryCopilot(w, r)
	case "codex":
		h.summaryCodex(w, r)
	case "antigravity":
		h.summaryAntigravity(w, r)
	case "minimax":
		h.summaryMiniMax(w, r)
	case "openrouter":
		h.summaryOpenRouter(w, r)
	case "moonshot":
		h.summaryMoonshot(w, r)
	case "deepseek":
		h.summaryDeepSeek(w, r)
	case "gemini":
		h.summaryGemini(w, r)
	case "cursor":
		h.summaryCursor(w, r)
	case "grok":
		// Grok summary can be derived from the current or tracker; return minimal for now
		respondJSON(w, http.StatusOK, map[string]interface{}{"summaries": []interface{}{}})
	case "kimi":
		respondJSON(w, http.StatusOK, map[string]interface{}{"summaries": []interface{}{}})
	case "mistral":
		h.summaryMistral(w, r)
		return
	case "opencode":
		h.summaryOpenCode(w, r)
	case "ollama":
		h.summaryOllama(w, r)
	case "muse":
		h.summaryMuse(w, r)
	case "commandcode":
		h.summaryCommandCode(w, r)
	case "alibaba":
		h.summaryAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

// summaryBoth returns combined summaries from all configured providers.
func (h *Handler) summaryBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	if h.config.HasProvider("synthetic") {
		synResp := map[string]interface{}{
			"subscription": buildEmptySummaryResponse("subscription"),
			"search":       buildEmptySummaryResponse("search"),
			"toolCalls":    buildEmptySummaryResponse("toolcall"),
		}
		if h.store != nil && h.tracker != nil {
			for _, qt := range []string{"subscription", "search", "toolcall"} {
				if s, err := h.tracker.UsageSummary(qt); err == nil && s != nil {
					key := qt
					if qt == "toolcall" {
						key = "toolCalls"
					}
					synResp[key] = buildSummaryResponse(s)
				}
			}
		}
		response["synthetic"] = synResp
	}
	if h.config.HasProvider("zai") {
		response["zai"] = h.buildZaiSummaryMap()
	}
	if h.config.HasProvider("openrouter") {
		response["openrouter"] = h.buildOpenRouterSummaryMap()
	}
	if h.config.HasProvider("moonshot") {
		response["moonshot"] = h.buildMoonshotSummaryMap()
	}
	if h.config.HasProvider("deepseek") {
		response["deepseek"] = h.buildDeepSeekSummaryMap(h.deepseekCurrency(""))
	}
	if h.config.HasProvider("anthropic") {
		response["anthropic"] = h.buildAnthropicSummaryMap()
	}
	if h.config.HasProvider("copilot") {
		response["copilot"] = h.buildCopilotSummaryMap()
	}
	if h.config.HasProvider("codex") {
		response["codex"] = h.buildCodexSummaryMap(DefaultCodexAccountID)
	}
	if h.config.HasProvider("antigravity") {
		response["antigravity"] = h.buildAntigravitySummaryMap()
	}
	if h.config.HasProvider("minimax") {
		response["minimax"] = h.buildMiniMaxSummaryMap(h.defaultMiniMaxAccountID())
	}
	if h.config.HasProvider("gemini") && h.geminiTracker != nil {
		modelIDs, _ := h.store.QueryAllGeminiModelIDs()
		var geminiSummaries []map[string]interface{}
		for _, modelID := range modelIDs {
			if summary, err := h.geminiTracker.UsageSummary(modelID); err == nil && summary != nil {
				s := map[string]interface{}{
					"modelId":           summary.ModelID,
					"remainingFraction": summary.RemainingFraction,
					"usagePercent":      summary.UsagePercent,
					"currentRate":       summary.CurrentRate,
				}
				if summary.ResetTime != nil {
					s["resetTime"] = summary.ResetTime.Format(time.RFC3339)
				}
				geminiSummaries = append(geminiSummaries, s)
			}
		}
		response["gemini"] = geminiSummaries
	}
	if h.config.HasProvider("cursor") && h.cursorTracker != nil {
		response["cursor"] = h.buildCursorSummaryMap()
	}
	if h.config.HasProvider("mistral") {
		response["mistral"] = h.buildMistralSummary(r.Context())
	}
	respondJSON(w, http.StatusOK, response)
}

// summarySynthetic returns Synthetic usage summary
func (h *Handler) summarySynthetic(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{
		"subscription": buildEmptySummaryResponse("subscription"),
		"search":       buildEmptySummaryResponse("search"),
		"toolCalls":    buildEmptySummaryResponse("toolcall"),
	}

	if h.store != nil && h.tracker != nil {
		for _, quotaType := range []string{"subscription", "search", "toolcall"} {
			summary, err := h.tracker.UsageSummary(quotaType)
			if err == nil && summary != nil {
				key := quotaType
				if quotaType == "toolcall" {
					key = "toolCalls"
				}
				response[key] = buildSummaryResponse(summary)
			}
		}
	}

	respondJSON(w, http.StatusOK, response)
}

// summaryAntigravity returns Antigravity usage summary.
func (h *Handler) summaryAntigravity(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildAntigravitySummaryMap())
}

func (h *Handler) buildAntigravitySummaryMap() map[string]interface{} {
	response := map[string]interface{}{}
	if h.store == nil {
		return response
	}

	latest, err := h.store.QueryLatestAntigravity()
	if err != nil {
		h.logger.Error("failed to query latest Antigravity snapshot", "error", err)
		return response
	}
	if latest == nil {
		return response
	}

	groups := api.GroupAntigravityModelsByLogicalQuota(latest.Models)
	for _, group := range groups {
		item := map[string]interface{}{
			"quotaGroup":        group.GroupKey,
			"displayName":       group.DisplayName,
			"remainingFraction": group.RemainingFraction,
			"remainingPercent":  group.RemainingPercent,
			"usagePercent":      group.UsagePercent,
			"isExhausted":       group.IsExhausted,
			"models":            group.ModelIDs,
			"modelLabels":       group.Labels,
			"currentRate":       0.0,
			"projectedUsage":    0.0,
			"completedCycles":   0,
			"avgPerCycle":       0.0,
			"peakCycle":         0.0,
			"totalTracked":      0.0,
			"trackingSince":     nil,
		}
		if group.ResetTime != nil {
			item["resetTime"] = group.ResetTime.Format(time.RFC3339)
			item["timeUntilReset"] = formatDuration(group.TimeUntilReset)
		}

		if h.antigravityTracker != nil {
			currentRate := 0.0
			projectedUsage := 0.0
			completedCycles := 0
			avgPerCycleTotal := 0.0
			avgPerCycleCount := 0
			peakCycle := 0.0
			totalTracked := 0.0
			var trackingSince *time.Time

			for _, modelID := range group.ModelIDs {
				summary, err := h.antigravityTracker.UsageSummary(modelID)
				if err != nil || summary == nil {
					continue
				}
				currentRate += summary.CurrentRate
				projectedUsage += summary.ProjectedUsage
				completedCycles += summary.CompletedCycles
				totalTracked += summary.TotalTracked
				if summary.PeakCycle > peakCycle {
					peakCycle = summary.PeakCycle
				}
				if summary.AvgPerCycle > 0 {
					avgPerCycleTotal += summary.AvgPerCycle
					avgPerCycleCount++
				}
				if !summary.TrackingSince.IsZero() && (trackingSince == nil || summary.TrackingSince.Before(*trackingSince)) {
					ts := summary.TrackingSince
					trackingSince = &ts
				}
			}

			item["currentRate"] = currentRate
			item["projectedUsage"] = projectedUsage
			item["completedCycles"] = completedCycles
			item["peakCycle"] = peakCycle
			item["totalTracked"] = totalTracked
			if avgPerCycleCount > 0 {
				item["avgPerCycle"] = avgPerCycleTotal / float64(avgPerCycleCount)
			}
			if trackingSince != nil {
				item["trackingSince"] = trackingSince.Format(time.RFC3339)
			}
		}

		response[group.GroupKey] = item
	}

	return response
}

// summaryZai returns Z.ai usage summary
func (h *Handler) summaryZai(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildZaiSummaryMap())
}

// buildZaiSummaryMap builds the Z.ai summary response.
func (h *Handler) buildZaiSummaryMap() map[string]interface{} {
	response := map[string]interface{}{
		"tokensLimit": buildEmptyZaiSummaryResponse("tokens"),
		"timeLimit":   buildEmptyZaiSummaryResponse("time"),
	}

	// Try tracker-based summary first (has cycle data)
	if h.zaiTracker != nil {
		if tokensSummary, err := h.zaiTracker.UsageSummary("tokens"); err == nil && tokensSummary != nil {
			response["tokensLimit"] = buildZaiTrackerSummaryResponse(tokensSummary)
		}
		if timeSummary, err := h.zaiTracker.UsageSummary("time"); err == nil && timeSummary != nil {
			response["timeLimit"] = buildZaiTrackerSummaryResponse(timeSummary)
		}
		return response
	}

	// Fallback to snapshot-only summary
	if h.store != nil {
		latest, err := h.store.QueryLatestZai()
		if err != nil {
			h.logger.Error("failed to query latest Z.ai snapshot", "error", err)
			return response
		}
		if latest != nil {
			response["tokensLimit"] = buildZaiTokensSummary(latest)
			response["timeLimit"] = buildZaiTimeSummary(latest)
		}
	}

	return response
}

func buildEmptySummaryResponse(quotaType string) map[string]interface{} {
	return map[string]interface{}{
		"quotaType":       quotaType,
		"currentUsage":    0.0,
		"currentLimit":    0.0,
		"usagePercent":    0.0,
		"renewsAt":        time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":  "0m",
		"currentRate":     0.0,
		"projectedUsage":  0.0,
		"completedCycles": 0,
		"avgPerCycle":     0.0,
		"peakCycle":       0.0,
		"totalTracked":    0.0,
		"trackingSince":   nil,
	}
}

func buildSummaryResponse(summary *tracker.Summary) map[string]interface{} {
	result := map[string]interface{}{
		"quotaType":       summary.QuotaType,
		"currentUsage":    summary.CurrentUsage,
		"currentLimit":    summary.CurrentLimit,
		"usagePercent":    summary.UsagePercent,
		"renewsAt":        summary.RenewsAt.Format(time.RFC3339),
		"timeUntilReset":  formatDuration(summary.TimeUntilReset),
		"currentRate":     summary.CurrentRate,
		"projectedUsage":  summary.ProjectedUsage,
		"completedCycles": summary.CompletedCycles,
		"avgPerCycle":     summary.AvgPerCycle,
		"peakCycle":       summary.PeakCycle,
		"totalTracked":    summary.TotalTracked,
		"trackingSince":   nil,
	}

	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}

	return result
}

func buildEmptyZaiSummaryResponse(quotaType string) map[string]interface{} {
	return map[string]interface{}{
		"quotaType":       quotaType,
		"currentUsage":    0.0,
		"currentLimit":    0.0,
		"usagePercent":    0.0,
		"renewsAt":        time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":  "0m",
		"completedCycles": 0,
		"avgPerCycle":     0.0,
		"peakCycle":       0.0,
		"totalTracked":    0.0,
		"trackingSince":   nil,
	}
}

func buildZaiTokensSummary(snapshot *api.ZaiSnapshot) map[string]interface{} {
	// Z.ai API: "usage" = total budget, "currentValue" = actual usage
	budget := snapshot.TokensUsage
	currentUsage := snapshot.TokensCurrentValue

	result := map[string]interface{}{
		"quotaType":       "tokens",
		"currentUsage":    currentUsage,
		"currentLimit":    budget,
		"usagePercent":    float64(snapshot.TokensPercentage),
		"currentRate":     0.0,
		"projectedUsage":  0.0,
		"completedCycles": 0,
		"avgPerCycle":     0.0,
		"peakCycle":       0.0,
		"totalTracked":    0.0,
		"trackingSince":   nil,
	}

	if snapshot.TokensNextResetTime != nil {
		timeUntilReset := time.Until(*snapshot.TokensNextResetTime)
		result["renewsAt"] = snapshot.TokensNextResetTime.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(timeUntilReset)
	} else {
		result["renewsAt"] = time.Now().UTC().Format(time.RFC3339)
		result["timeUntilReset"] = "N/A"
	}

	return result
}

func buildZaiTimeSummary(snapshot *api.ZaiSnapshot) map[string]interface{} {
	// Z.ai API: "usage" = total budget, "currentValue" = actual usage
	budget := snapshot.TimeUsage
	currentUsage := snapshot.TimeCurrentValue

	return map[string]interface{}{
		"quotaType":       "time",
		"currentUsage":    currentUsage,
		"currentLimit":    budget,
		"usagePercent":    float64(snapshot.TimePercentage),
		"renewsAt":        time.Now().UTC().Format(time.RFC3339),
		"timeUntilReset":  "N/A",
		"currentRate":     0.0,
		"projectedUsage":  0.0,
		"completedCycles": 0,
		"avgPerCycle":     0.0,
		"peakCycle":       0.0,
		"totalTracked":    0.0,
		"trackingSince":   nil,
	}
}

// buildZaiTrackerSummaryResponse builds a summary response from ZaiTracker data.
func buildZaiTrackerSummaryResponse(summary *tracker.ZaiSummary) map[string]interface{} {
	result := map[string]interface{}{
		"quotaType":       summary.QuotaType,
		"currentUsage":    summary.CurrentUsage,
		"currentLimit":    summary.CurrentLimit,
		"usagePercent":    summary.UsagePercent,
		"currentRate":     summary.CurrentRate,
		"projectedUsage":  summary.ProjectedUsage,
		"completedCycles": summary.CompletedCycles,
		"avgPerCycle":     summary.AvgPerCycle,
		"peakCycle":       summary.PeakCycle,
		"totalTracked":    summary.TotalTracked,
		"trackingSince":   nil,
	}

	if summary.RenewsAt != nil {
		result["renewsAt"] = summary.RenewsAt.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(summary.TimeUntilReset)
	} else {
		result["renewsAt"] = time.Now().UTC().Format(time.RFC3339)
		result["timeUntilReset"] = "N/A"
	}

	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}

	return result
}

// Sessions returns session data (API endpoint)
func (h *Handler) Sessions(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	if provider == "both" {
		h.sessionsBoth(w, r)
		return
	}

	var (
		sessions []*store.Session
		queryErr error
	)
	if provider == "codex" {
		accountID := parseCodexAccountID(r)
		sessions, queryErr = h.queryCodexSessionsByAccount(accountID)
	} else if provider == "minimax" {
		sessions, queryErr = h.queryMiniMaxSessions(h.parseMiniMaxAccountID(r))
	} else {
		sessions, queryErr = h.store.QuerySessionHistory(h.mistralSessionProvider(provider))
	}
	if queryErr != nil {
		h.logger.Error("failed to query sessions", "error", queryErr)
		respondError(w, http.StatusInternalServerError, "failed to query sessions")
		return
	}

	response := []map[string]interface{}{}
	for _, session := range sessions {
		sessionMap := map[string]interface{}{
			"id":                  session.ID,
			"startedAt":           session.StartedAt.Format(time.RFC3339),
			"endedAt":             nil,
			"pollInterval":        session.PollInterval,
			"maxSubRequests":      session.MaxSubRequests,
			"maxSearchRequests":   session.MaxSearchRequests,
			"maxToolRequests":     session.MaxToolRequests,
			"startSubRequests":    session.StartSubRequests,
			"startSearchRequests": session.StartSearchRequests,
			"startToolRequests":   session.StartToolRequests,
			"snapshotCount":       session.SnapshotCount,
		}

		if session.EndedAt != nil {
			sessionMap["endedAt"] = session.EndedAt.Format(time.RFC3339)
		}

		response = append(response, sessionMap)
	}

	respondJSON(w, http.StatusOK, response)
}

func minimaxSessionTimeChanged(a, b *time.Time) bool {
	switch {
	case a == nil && b == nil:
		return false
	case a == nil || b == nil:
		return true
	default:
		return a.Sub(*b).Abs() > time.Second
	}
}

func (h *Handler) queryMiniMaxSessions(accountID int64) ([]*store.Session, error) {
	if h.store == nil {
		return []*store.Session{}, nil
	}

	now := time.Now().UTC()
	minimaxAccID := accountID
	if minimaxAccID == 0 {
		minimaxAccID = h.defaultMiniMaxAccountID()
	}
	snapshots, err := h.store.QueryMiniMaxRange(now.Add(-30*24*time.Hour), now, minimaxAccID, minimaxInsightSampleLimit)
	if err != nil {
		return nil, err
	}
	if len(snapshots) == 0 {
		return []*store.Session{}, nil
	}

	latest := snapshots[len(snapshots)-1]
	if latest == nil || !latest.IsSharedQuota() {
		return h.store.QuerySessionHistory("minimax")
	}

	samples := minimaxMergedSamplesFromSnapshots(snapshots)
	if len(samples) == 0 {
		return []*store.Session{}, nil
	}

	pollInterval := 5 * time.Minute
	if h.config != nil && h.config.PollInterval > 0 {
		pollInterval = h.config.PollInterval
	}
	idleGap := 2 * pollInterval
	if idleGap < 10*time.Minute {
		idleGap = 10 * time.Minute
	}

	buildSession := func(group []minimaxMergedSample, active bool) *store.Session {
		first := group[0]
		last := group[len(group)-1]
		peakUsed := first.Used
		peakWeeklyUsed := first.WeeklyUsed
		for _, sample := range group[1:] {
			if sample.Used > peakUsed {
				peakUsed = sample.Used
			}
			if sample.WeeklyUsed > peakWeeklyUsed {
				peakWeeklyUsed = sample.WeeklyUsed
			}
		}

		session := &store.Session{
			ID:                  fmt.Sprintf("minimax-%d", first.CapturedAt.UnixNano()),
			StartedAt:           first.CapturedAt,
			PollInterval:        int(pollInterval / time.Millisecond),
			MaxSubRequests:      float64(peakUsed),
			StartSubRequests:    float64(first.Used),
			MaxSearchRequests:   float64(peakWeeklyUsed),
			StartSearchRequests: float64(first.WeeklyUsed),
			MaxToolRequests:     float64(first.WeeklyTotal),
			SnapshotCount:       len(group),
		}
		if !active {
			endedAt := last.CapturedAt
			session.EndedAt = &endedAt
		}
		return session
	}

	shouldSplit := func(prev, curr minimaxMergedSample) bool {
		if curr.CapturedAt.Sub(prev.CapturedAt) > idleGap {
			return true
		}
		if curr.Used < prev.Used {
			return true
		}
		if minimaxSessionTimeChanged(prev.ResetAt, curr.ResetAt) {
			return true
		}
		if minimaxSessionTimeChanged(prev.WindowStart, curr.WindowStart) {
			return true
		}
		if minimaxSessionTimeChanged(prev.WindowEnd, curr.WindowEnd) {
			return true
		}
		return false
	}

	groups := make([][]minimaxMergedSample, 0, 4)
	currentGroup := []minimaxMergedSample{samples[0]}
	for i := 1; i < len(samples); i++ {
		prev := samples[i-1]
		curr := samples[i]
		if shouldSplit(prev, curr) {
			groups = append(groups, currentGroup)
			currentGroup = []minimaxMergedSample{curr}
			continue
		}
		currentGroup = append(currentGroup, curr)
	}
	groups = append(groups, currentGroup)

	sessions := make([]*store.Session, 0, len(groups))
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		active := now.Sub(group[len(group)-1].CapturedAt) <= idleGap
		sessions = append(sessions, buildSession(group, active))
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].StartedAt.After(sessions[j].StartedAt)
	})

	return sessions, nil
}

// sessionsBoth returns sessions from both providers.
func (h *Handler) sessionsBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	codexAccountID := parseCodexAccountID(r)

	buildSessionList := func(provider string) []map[string]interface{} {
		var (
			sessions []*store.Session
			err      error
		)
		if provider == "codex" {
			sessions, err = h.queryCodexSessionsByAccount(codexAccountID)
		} else if provider == "minimax" {
			sessions, err = h.queryMiniMaxSessions(h.parseMiniMaxAccountID(r))
		} else {
			sessions, err = h.store.QuerySessionHistory(h.mistralSessionProvider(provider))
		}
		if err != nil {
			return nil
		}
		var list []map[string]interface{}
		for _, s := range sessions {
			m := map[string]interface{}{
				"id":                  s.ID,
				"startedAt":           s.StartedAt.Format(time.RFC3339),
				"endedAt":             nil,
				"pollInterval":        s.PollInterval,
				"maxSubRequests":      s.MaxSubRequests,
				"maxSearchRequests":   s.MaxSearchRequests,
				"maxToolRequests":     s.MaxToolRequests,
				"startSubRequests":    s.StartSubRequests,
				"startSearchRequests": s.StartSearchRequests,
				"startToolRequests":   s.StartToolRequests,
				"snapshotCount":       s.SnapshotCount,
			}
			if s.EndedAt != nil {
				m["endedAt"] = s.EndedAt.Format(time.RFC3339)
			}
			list = append(list, m)
		}
		return list
	}

	if h.config.HasProvider("mistral") {
		response["mistral"] = buildSessionList("mistral")
	}
	if h.config.HasProvider("synthetic") {
		response["synthetic"] = buildSessionList("synthetic")
	}
	if h.config.HasProvider("zai") {
		response["zai"] = buildSessionList("zai")
	}
	if h.config.HasProvider("anthropic") {
		response["anthropic"] = buildSessionList("anthropic")
	}
	if h.config.HasProvider("copilot") {
		response["copilot"] = buildSessionList("copilot")
	}
	if h.config.HasProvider("codex") {
		response["codex"] = buildSessionList("codex")
	}
	if h.config.HasProvider("antigravity") {
		response["antigravity"] = buildSessionList("antigravity")
	}
	if h.config.HasProvider("minimax") {
		response["minimax"] = buildSessionList("minimax")
	}
	if h.config.HasProvider("openrouter") {
		quotaType := "credits"
		var orCycles []map[string]interface{}
		if active, err := h.store.QueryActiveOpenRouterCycle(quotaType); err == nil && active != nil {
			orCycles = append(orCycles, openrouterCycleToMap(active))
		}
		if history, err := h.store.QueryOpenRouterCycleHistory(quotaType, 50); err == nil {
			for _, c := range history {
				orCycles = append(orCycles, openrouterCycleToMap(c))
			}
		}
		response["openrouter"] = map[string]interface{}{
			"groupBy":    quotaType,
			"provider":   "openrouter",
			"quotaNames": []string{"credits"},
			"cycles":     orCycles,
		}
	}

	if h.config.HasProvider("gemini") {
		response["gemini"] = buildSessionList("gemini")
	}
	if h.config.HasProvider("openrouter") {
		response["openrouter"] = buildSessionList("openrouter")
	}
	if h.config.HasProvider("moonshot") {
		response["moonshot"] = buildSessionList("moonshot")
	}
	if h.config.HasProvider("deepseek") {
		response["deepseek"] = buildSessionList("deepseek")
	}

	respondJSON(w, http.StatusOK, response)
}

func (h *Handler) queryCodexSessionsByAccount(accountID int64) ([]*store.Session, error) {
	targetProvider := fmt.Sprintf("codex:%d", accountID)
	sessions, err := h.store.QuerySessionHistory(targetProvider)
	if err != nil {
		return nil, err
	}

	// Backward compatibility for older single-account sessions stored as plain "codex".
	if accountID == DefaultCodexAccountID {
		legacy, legacyErr := h.store.QuerySessionHistory("codex")
		if legacyErr != nil {
			return nil, legacyErr
		}
		sessions = append(sessions, legacy...)
	}

	if len(sessions) <= 1 {
		return sessions, nil
	}

	byID := make(map[string]*store.Session, len(sessions))
	for _, sess := range sessions {
		if _, exists := byID[sess.ID]; !exists {
			byID[sess.ID] = sess
		}
	}

	merged := make([]*store.Session, 0, len(byID))
	for _, sess := range byID {
		merged = append(merged, sess)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].StartedAt.After(merged[j].StartedAt)
	})

	return merged, nil
}

// ── Deep Insights ──

type insightStat struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel,omitempty"`
}

type insightItem struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Metric   string `json:"metric,omitempty"`
	Sublabel string `json:"sublabel,omitempty"`
	Desc     string `json:"description"`
}

// insightCorrelations maps analogous insight keys across providers.
// Hiding one key in a group hides all keys in that group.
var insightCorrelations = [][]string{
	{"cycle_utilization", "token_budget"},
	{"tool_share", "tool_breakdown"},
	{"trend", "trend_24h"},
	{"weekly_pace", "usage_7d"},
	// "coverage" uses the same key for both providers - auto-correlated
}

// getHiddenInsightKeys loads hidden insight keys from DB and expands correlations.
func (h *Handler) getHiddenInsightKeys() map[string]bool {
	hidden := map[string]bool{}
	if h.store == nil {
		return hidden
	}
	val, err := h.store.GetSetting("hidden_insights")
	if err != nil || val == "" {
		return hidden
	}
	var keys []string
	if err := json.Unmarshal([]byte(val), &keys); err != nil {
		return hidden
	}
	for _, k := range keys {
		hidden[k] = true
	}
	// Expand correlated keys
	for _, group := range insightCorrelations {
		groupHidden := false
		for _, k := range group {
			if hidden[k] {
				groupHidden = true
				break
			}
		}
		if groupHidden {
			for _, k := range group {
				hidden[k] = true
			}
		}
	}
	return hidden
}

type insightsResponse struct {
	Stats    []insightStat `json:"stats"`
	Insights []insightItem `json:"insights"`
	// partial marks an answer built after a swallowed read error; it is
	// served but never cached.
	partial bool
}

func (r insightsResponse) isPartial() bool { return r.partial }

// Insights returns computed deep analytics (API endpoint)
func (h *Handler) Insights(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	rangeDur := parseInsightsRange(r.URL.Query().Get("range"))

	switch provider {
	case "both":
		h.insightsBoth(w, r, rangeDur)
	case "zai":
		h.insightsZai(w, r, rangeDur)
	case "synthetic":
		h.insightsSynthetic(w, r, rangeDur)
	case "anthropic":
		h.insightsAnthropic(w, r, rangeDur)
	case "copilot":
		h.insightsCopilot(w, r, rangeDur)
	case "codex":
		h.insightsCodex(w, r, rangeDur)
	case "antigravity":
		h.insightsAntigravity(w, r, rangeDur)
	case "minimax":
		h.insightsMiniMax(w, r, rangeDur)
	case "openrouter":
		h.insightsOpenRouter(w, r, rangeDur)
	case "moonshot":
		h.insightsMoonshot(w, r, rangeDur)
	case "deepseek":
		h.insightsDeepSeek(w, r, rangeDur)
	case "gemini":
		h.insightsGemini(w, r, rangeDur)
	case "cursor":
		h.insightsCursor(w, r, rangeDur)
	case "grok":
		h.insightsGrok(w, r, rangeDur)
	case "kimi":
		h.insightsKimi(w, r, rangeDur)
	case "mistral":
		h.insightsMistral(w, r)
		return
	case "opencode":
		h.insightsOpenCode(w, r, rangeDur)
	case "ollama":
		h.insightsOllama(w, r, rangeDur)
	case "muse":
		h.insightsMuse(w, r, rangeDur)
	case "commandcode":
		h.insightsCommandCode(w, r, rangeDur)
	case "alibaba":
		h.insightsAlibaba(w, r, rangeDur)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

// insightsBoth returns combined insights from all configured providers.
func (h *Handler) insightsBoth(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	response := map[string]interface{}{}
	partial := false
	visibility := h.providerVisibilitySettings()

	if h.config.HasProvider("synthetic") && providerTelemetryEnabled(visibility, "synthetic") {
		response["synthetic"] = h.buildSyntheticInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("zai") && providerTelemetryEnabled(visibility, "zai") {
		response["zai"] = h.buildZaiInsights(hidden)
	}
	if h.config.HasProvider("anthropic") && providerTelemetryEnabled(visibility, "anthropic") {
		response["anthropic"] = h.buildAnthropicInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("copilot") && providerTelemetryEnabled(visibility, "copilot") {
		response["copilot"] = h.buildCopilotInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("codex") && providerTelemetryEnabled(visibility, "codex") {
		codexAccounts := h.codexUsageAccounts()
		codexInsights := make([]map[string]interface{}, 0, len(codexAccounts))
		for _, acc := range codexAccounts {
			accountID := codexUsageAccountID(acc)
			if !codexAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			ins := h.buildCodexInsights(accountID, hidden, rangeDur)
			partial = partial || ins.partial
			codexInsights = append(codexInsights, map[string]interface{}{
				"accountId":   accountID,
				"accountName": codexUsageAccountName(acc),
				"stats":       ins.Stats,
				"insights":    ins.Insights,
			})
		}
		if len(codexInsights) == 1 {
			response["codex"] = codexInsights[0]
		}
		if len(codexInsights) > 0 {
			response["codexAccounts"] = codexInsights
		}
	}
	if h.config.HasProvider("antigravity") && providerTelemetryEnabled(visibility, "antigravity") {
		response["antigravity"] = h.buildAntigravityInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("minimax") && providerTelemetryEnabled(visibility, "minimax") {
		minimaxAccounts := h.minimaxUsageAccounts()
		minimaxInsights := make([]map[string]interface{}, 0, len(minimaxAccounts))
		for _, acc := range minimaxAccounts {
			accountID := minimaxUsageAccountID(acc)
			if !minimaxAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			ins := h.buildMiniMaxInsights(accountID, hidden, rangeDur)
			partial = partial || ins.partial
			minimaxInsights = append(minimaxInsights, map[string]interface{}{
				"accountId":   accountID,
				"accountName": minimaxUsageAccountName(acc),
				"stats":       ins.Stats,
				"insights":    ins.Insights,
			})
		}
		if len(minimaxInsights) == 1 {
			response["minimax"] = minimaxInsights[0]
		}
		if len(minimaxInsights) > 0 {
			response["minimaxAccounts"] = minimaxInsights
		}
	}
	if h.config.HasProvider("openrouter") && providerTelemetryEnabled(visibility, "openrouter") {
		response["openrouter"] = h.buildOpenRouterInsights(hidden)
	}
	if h.config.HasProvider("moonshot") && providerTelemetryEnabled(visibility, "moonshot") {
		response["moonshot"] = h.buildMoonshotInsights(hidden)
	}
	if h.config.HasProvider("deepseek") && providerTelemetryEnabled(visibility, "deepseek") {
		response["deepseek"] = h.buildDeepSeekInsights(h.deepseekCurrency(""), hidden)
	}
	if h.config.HasProvider("gemini") && providerTelemetryEnabled(visibility, "gemini") {
		response["gemini"] = insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	}
	if h.config.HasProvider("cursor") && providerTelemetryEnabled(visibility, "cursor") {
		response["cursor"] = h.buildCursorInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("grok") && providerTelemetryEnabled(visibility, "grok") {
		response["grok"] = h.buildGrokInsights(hidden)
	}
	if h.config.HasProvider("kimi") && providerTelemetryEnabled(visibility, "kimi") {
		response["kimi"] = h.buildKimiInsights(hidden)
	}
	if h.config.HasProvider("mistral") && providerTelemetryEnabled(visibility, "mistral") {
		response["mistral"] = h.buildMistralInsights()
	}
	if h.config.HasProvider("opencode") && providerTelemetryEnabled(visibility, "opencode") {
		response["opencode"] = h.buildOpenCodeInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("ollama") && providerTelemetryEnabled(visibility, "ollama") {
		response["ollama"] = h.buildOllamaInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("muse") && providerTelemetryEnabled(visibility, "muse") {
		response["muse"] = h.buildMuseInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("commandcode") && providerTelemetryEnabled(visibility, "commandcode") {
		response["commandcode"] = h.buildCommandCodeInsights(hidden, rangeDur)
	}
	if h.config.HasProvider("alibaba") && providerTelemetryEnabled(visibility, "alibaba") {
		alibabaAccounts := h.alibabaUsageAccounts()
		alibabaInsights := make([]map[string]interface{}, 0, len(alibabaAccounts))
		for _, acc := range alibabaAccounts {
			accountID := alibabaUsageAccountID(acc)
			if !alibabaAccountTelemetryEnabled(visibility, accountID) {
				continue
			}
			ins := h.buildAlibabaInsights(accountID, hidden, rangeDur)
			partial = partial || ins.partial
			alibabaInsights = append(alibabaInsights, map[string]interface{}{
				"accountId":   accountID,
				"accountName": alibabaUsageAccountName(acc),
				"stats":       ins.Stats,
				"insights":    ins.Insights,
			})
		}
		if len(alibabaInsights) == 1 {
			response["alibaba"] = alibabaInsights[0]
		}
		if len(alibabaInsights) > 0 {
			response["alibabaAccounts"] = alibabaInsights
		}
	}

	for _, v := range response {
		if pm, ok := v.(partialMarker); ok && pm.isPartial() {
			partial = true
		}
	}
	if partial {
		w.Header().Set(partialResponseHeader, "1")
	}
	respondJSON(w, http.StatusOK, response)
}

// insightsSynthetic returns Synthetic deep analytics
func (h *Handler) insightsSynthetic(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildSyntheticInsights(hidden, rangeDur))
}

// buildSyntheticInsights builds the Synthetic insights response.
// rangeDur controls the time window for the 4 stat cards.
func (h *Handler) buildSyntheticInsights(hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}

	if h.store == nil {
		return resp
	}

	now := time.Now().UTC()
	rangeStart := now.Add(-rangeDur)
	d30 := now.Add(-30 * 24 * time.Hour)
	d7 := now.Add(-7 * 24 * time.Hour)

	// Fetch cycle data for all quota types (last 30 days for insights, rangeDur for stats)
	subCycles, _ := h.store.QueryCyclesSince("subscription", d30)
	searchCycles, _ := h.store.QueryCyclesSince("search", d30)
	toolCycles, _ := h.store.QueryCyclesSince("toolcall", d30)

	sessions, _ := h.store.QuerySessionHistory()
	latest, _ := h.store.QueryLatest()

	var subLimit float64
	if latest != nil {
		subLimit = latest.Sub.Limit
	}

	// Compute range-specific totals for stat cards
	rangeDays := int(rangeDur.Hours() / 24)
	if rangeDays == 0 {
		rangeDays = 1
	}
	rangeLabel := fmt.Sprintf("%dd", rangeDays)

	subRange := cycleSumConsumptionSince(subCycles, rangeStart)
	searchRange := cycleSumConsumptionSince(searchCycles, rangeStart)
	toolRange := cycleSumConsumptionSince(toolCycles, rangeStart)
	totalRange := subRange + searchRange + toolRange

	// Count sessions in range
	var sessionsInRange int
	for _, s := range sessions {
		if !s.StartedAt.Before(rangeStart) {
			sessionsInRange++
		}
	}

	// 30-day totals for insights (always based on 30d regardless of range)
	sub30 := cycleSumConsumption(subCycles)
	sub7 := cycleSumConsumptionSince(subCycles, d7)

	subAvg := billingPeriodAvg(subCycles)
	subPeak := billingPeriodPeak(subCycles)

	// ═══ Stats Cards (exactly 4, range-aware) ═══
	resp.Stats = append(resp.Stats, insightStat{Value: compactNum(subRange), Label: fmt.Sprintf("Requests (%s)", rangeLabel)})
	resp.Stats = append(resp.Stats, insightStat{Value: compactNum(totalRange), Label: fmt.Sprintf("Total API Calls (%s)", rangeLabel)})
	resp.Stats = append(resp.Stats, insightStat{Value: compactNum(toolRange), Label: fmt.Sprintf("Tool Calls (%s)", rangeLabel)})
	resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%d", sessionsInRange), Label: "Sessions"})

	// ═══ Deep Insights (analytical cards only - no session avg, no live quota duplicates) ═══

	// 1. Avg Cycle Utilization %
	if !hidden["cycle_utilization"] && subAvg > 0 && subLimit > 0 {
		util := (subAvg / subLimit) * 100
		var desc, sev string
		switch {
		case util < 25:
			desc = fmt.Sprintf("You average ~%.0f%% of your %.0f quota per cycle. Significantly under-utilizing - a lower tier could save costs.", util, subLimit)
			sev = "warning"
		case util < 50:
			desc = fmt.Sprintf("You average ~%.0f%% of your %.0f quota per cycle. Comfortable headroom - consider downgrading if optimizing costs.", util, subLimit)
			sev = "info"
		case util < 80:
			desc = fmt.Sprintf("You average ~%.0f%% of your %.0f quota per cycle. Plan fits your usage well.", util, subLimit)
			sev = "positive"
		case util < 95:
			desc = fmt.Sprintf("You average ~%.0f%% of your %.0f quota per cycle. Approaching your limit frequently - monitor closely.", util, subLimit)
			sev = "warning"
		default:
			desc = fmt.Sprintf("You average ~%.0f%% of your %.0f quota per cycle. Consistently near limit - consider upgrading.", util, subLimit)
			sev = "negative"
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key:  "cycle_utilization",
			Type: "recommendation", Severity: sev,
			Title:    "Avg Cycle Utilization",
			Metric:   fmt.Sprintf("%.0f%%", util),
			Sublabel: fmt.Sprintf("of %.0f limit/cycle", subLimit),
			Desc:     desc,
		})
	}

	subBillingCount := billingPeriodCount(subCycles)

	// 2. Weekly Pace
	if !hidden["weekly_pace"] && sub7 > 0 {
		proj := sub7 * (30.0 / 7.0)
		weeklyPct := float64(0)
		if sub30 > 0 {
			weeklyPct = (sub7 / sub30) * 100
		}
		sev := "info"
		if subLimit > 0 {
			cyclesPerMonth := float64(len(subCycles))
			if cyclesPerMonth > 0 && proj > subLimit*cyclesPerMonth*0.8 {
				sev = "warning"
			}
		}
		desc := fmt.Sprintf("%.0f requests this week", sub7)
		if sub30 > 0 {
			desc += fmt.Sprintf(" (%.0f%% of 30-day total). Monthly projection: ~%s.", weeklyPct, compactNum(proj))
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key:  "weekly_pace",
			Type: "trend", Severity: sev,
			Title:    "Weekly Pace",
			Metric:   compactNum(sub7),
			Sublabel: "last 7 days",
			Desc:     desc,
		})
	}

	// 3. Peak vs Average Variance
	if !hidden["variance"] && subPeak > 0 && subAvg > 0 && subBillingCount > 1 {
		diff := ((subPeak - subAvg) / subAvg) * 100
		var item insightItem
		peakPct := float64(0)
		if subLimit > 0 {
			peakPct = (subPeak / subLimit) * 100
		}
		switch {
		case diff > 50:
			item = insightItem{Key: "variance", Type: "factual", Severity: "warning",
				Title:    "High Variance",
				Metric:   fmt.Sprintf("+%.0f%%", diff),
				Sublabel: "peak above avg",
				Desc:     fmt.Sprintf("Peak cycle hit %.0f%% of limit (%.0f requests) - %.0f%% above your average of %.0f. Usage varies significantly.", peakPct, subPeak, diff, subAvg),
			}
		case diff > 10:
			item = insightItem{Key: "variance", Type: "factual", Severity: "info",
				Title:    "Usage Spread",
				Metric:   fmt.Sprintf("+%.0f%%", diff),
				Sublabel: "peak above avg",
				Desc:     fmt.Sprintf("Peak: %.0f%% of limit (%.0f req), average: %.0f. Moderately consistent.", peakPct, subPeak, subAvg),
			}
		default:
			item = insightItem{Key: "variance", Type: "factual", Severity: "positive",
				Title:    "Consistent",
				Metric:   fmt.Sprintf("~%.0f%%", (subAvg/subLimit)*100),
				Sublabel: "steady usage",
				Desc:     fmt.Sprintf("Peak (%.0f) is close to average (%.0f). Predictable consumption.", subPeak, subAvg),
			}
		}
		resp.Insights = append(resp.Insights, item)
	}

	// 4. Consumption Trend (needs at least 4 billing periods to be meaningful)
	if !hidden["trend"] && subBillingCount >= 4 {
		mid := len(subCycles) / 2
		recentAvg := billingPeriodAvg(subCycles[:mid])
		olderAvg := billingPeriodAvg(subCycles[mid:])
		if olderAvg > 0 {
			change := ((recentAvg - olderAvg) / olderAvg) * 100
			var desc, sev, metric string
			switch {
			case change > 15:
				metric = fmt.Sprintf("+%.0f%%", change)
				desc = fmt.Sprintf("Recent cycles avg %.0f vs earlier %.0f - usage is increasing.", recentAvg, olderAvg)
				sev = "warning"
			case change < -15:
				metric = fmt.Sprintf("%.0f%%", change)
				desc = fmt.Sprintf("Recent cycles avg %.0f vs earlier %.0f - usage is decreasing.", recentAvg, olderAvg)
				sev = "positive"
			default:
				metric = "Stable"
				desc = fmt.Sprintf("Recent avg %.0f vs earlier %.0f - steady usage pattern.", recentAvg, olderAvg)
				sev = "positive"
			}
			resp.Insights = append(resp.Insights, insightItem{
				Key:  "trend",
				Type: "trend", Severity: sev,
				Title:    "Trend",
				Metric:   metric,
				Sublabel: "recent vs earlier",
				Desc:     desc,
			})
		}
	}

	// If no insights at all, add a getting-started message
	if len(resp.Insights) == 0 {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to build up usage data. Deep insights will appear after a few cycles.",
		})
	}

	return resp
}

// insightsZai returns Z.ai deep analytics with historical data
func (h *Handler) insightsZai(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildZaiInsights(hidden))
}

// buildZaiInsights builds the Z.ai insights response.
func (h *Handler) buildZaiInsights(hidden map[string]bool) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}

	if h.store == nil {
		return resp
	}

	latest, err := h.store.QueryLatestZai()
	markPartial(&resp.partial, err)
	if err != nil {
		h.logger.Error("failed to query Z.ai data for insights", "error", err)
		return resp
	}

	if latest == nil {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to collect Z.ai usage data. Insights appear after a few snapshots.",
		})
		return resp
	}

	now := time.Now().UTC()

	// Z.ai API: "usage" = budget, "currentValue" = actual consumption
	tokensBudget := latest.TokensUsage
	tokensUsed := latest.TokensCurrentValue
	tokensRemaining := latest.TokensRemaining

	timeBudget := latest.TimeUsage
	timeUsed := latest.TimeCurrentValue
	timePercent := float64(latest.TimePercentage)
	timeRemaining := latest.TimeRemaining

	// Compute total tool calls from usageDetails
	var totalToolCalls float64
	if latest.TimeUsageDetails != "" {
		var details []api.ZaiUsageDetail
		if err := json.Unmarshal([]byte(latest.TimeUsageDetails), &details); err == nil {
			for _, d := range details {
				totalToolCalls += d.Usage
			}
		}
	}

	// Historical snapshots for rate/trend computation
	d24h := now.Add(-24 * time.Hour)
	d7d := now.Add(-7 * 24 * time.Hour)
	snapshots24h, _ := h.store.QueryZaiRange(d24h, now)
	snapshots7d, _ := h.store.QueryZaiRange(d7d, now)

	// Plan capacity: "usage" field IS the daily budget (resets daily)
	dailyTokenBudget := tokensBudget // e.g., 200,000,000 tokens/day
	monthlyTokenCapacity := dailyTokenBudget * 30
	dailyTimeBudget := timeBudget // e.g., 1000 time units/day
	monthlyTimeCapacity := dailyTimeBudget * 30

	// Avg tokens per tool call
	var avgTokensPerCall float64
	if totalToolCalls > 0 {
		avgTokensPerCall = tokensUsed / totalToolCalls
	}

	// ═══ Stats Cards (quick KPI numbers - no duplicates with insights below) ═══
	resp.Stats = append(resp.Stats, insightStat{
		Value: fmt.Sprintf("%d%%", latest.TokensPercentage),
		Label: "Tokens Used",
	})
	resp.Stats = append(resp.Stats, insightStat{
		Value: compactNum(tokensRemaining),
		Label: "Tokens Left",
	})
	resp.Stats = append(resp.Stats, insightStat{
		Value: fmt.Sprintf("%.0f", totalToolCalls),
		Label: "Tool Calls",
	})
	resp.Stats = append(resp.Stats, insightStat{
		Value: fmt.Sprintf("%.0f / %.0f", timeUsed, timeBudget),
		Label: "Time Budget",
	})

	// ═══ Deep Insights ═══

	// 1. Token Consumption Rate (computed from historical snapshots)
	if !hidden["token_rate"] && len(snapshots24h) >= 2 {
		oldest := snapshots24h[0]
		newest := snapshots24h[len(snapshots24h)-1]
		elapsed := newest.CapturedAt.Sub(oldest.CapturedAt)
		tokenDelta := newest.TokensCurrentValue - oldest.TokensCurrentValue

		if elapsed.Hours() > 0 && tokenDelta > 0 {
			ratePerHour := tokenDelta / elapsed.Hours()
			resp.Insights = append(resp.Insights, insightItem{
				Key:  "token_rate",
				Type: "trend", Severity: "info",
				Title:    "Token Rate",
				Metric:   fmt.Sprintf("%s/hr", compactNum(ratePerHour)),
				Sublabel: fmt.Sprintf("last %.0fh", elapsed.Hours()),
				Desc: fmt.Sprintf("Consuming ~%s tokens/hour over the last %.1f hours (%s total in this period).",
					compactNum(ratePerHour), elapsed.Hours(), compactNum(tokenDelta)),
			})

			// 3. Projected Token Usage (only if we have a reset time)
			if !hidden["projected_usage"] && latest.TokensNextResetTime != nil {
				hoursLeft := time.Until(*latest.TokensNextResetTime).Hours()
				if hoursLeft > 0 {
					projected := tokensUsed + (ratePerHour * hoursLeft)
					projectedPct := (projected / tokensBudget) * 100

					projSev := severityFromPercent(projectedPct)
					projDesc := fmt.Sprintf("At current rate (~%s/hr), projected %s tokens (%s%%) by reset.",
						compactNum(ratePerHour), compactNum(projected), compactNum(projectedPct))
					if projectedPct >= 100 {
						projDesc += " Likely to exhaust budget before reset."
					} else if projectedPct >= 80 {
						projDesc += " Approaching limit - monitor closely."
					} else {
						projDesc += " Comfortable headroom."
					}
					resp.Insights = append(resp.Insights, insightItem{
						Key:  "projected_usage",
						Type: "recommendation", Severity: projSev,
						Title:    "Projected Usage",
						Metric:   fmt.Sprintf("%.0f%%", projectedPct),
						Sublabel: fmt.Sprintf("~%s by reset", compactNum(projected)),
						Desc:     projDesc,
					})
				}
			}
		}
	}

	// 4. Time Budget (only when no per-tool details - Top Tool insight covers breakdown)
	if !hidden["time_budget"] && latest.TimeUsageDetails == "" {
		// No per-tool details - show basic time budget insight
		timeSev := severityFromPercent(timePercent)
		resp.Insights = append(resp.Insights, insightItem{
			Key:  "time_budget",
			Type: "factual", Severity: timeSev,
			Title:    "Time Budget",
			Metric:   fmt.Sprintf("%d%%", latest.TimePercentage),
			Sublabel: fmt.Sprintf("%.0f of %.0f used", timeUsed, timeBudget),
			Desc:     fmt.Sprintf("%.0f of %.0f time budget used (%d%%), %.0f remaining.", timeUsed, timeBudget, latest.TimePercentage, timeRemaining),
		})
	}

	// 5. 24h Token Trend (compare first half vs second half of snapshots)
	if !hidden["trend_24h"] && len(snapshots24h) >= 4 {
		mid := len(snapshots24h) / 2
		firstHalf := snapshots24h[:mid]
		secondHalf := snapshots24h[mid:]

		firstDelta := firstHalf[len(firstHalf)-1].TokensCurrentValue - firstHalf[0].TokensCurrentValue
		secondDelta := secondHalf[len(secondHalf)-1].TokensCurrentValue - secondHalf[0].TokensCurrentValue

		firstElapsed := firstHalf[len(firstHalf)-1].CapturedAt.Sub(firstHalf[0].CapturedAt).Hours()
		secondElapsed := secondHalf[len(secondHalf)-1].CapturedAt.Sub(secondHalf[0].CapturedAt).Hours()

		if firstElapsed > 0 && secondElapsed > 0 {
			firstRate := firstDelta / firstElapsed
			secondRate := secondDelta / secondElapsed

			if firstRate > 0 {
				change := ((secondRate - firstRate) / firstRate) * 100
				var trendSev, trendMetric, trendDesc string
				switch {
				case change > 25:
					trendSev = "warning"
					trendMetric = fmt.Sprintf("+%.0f%%", change)
					trendDesc = fmt.Sprintf("Token consumption accelerating: recent rate ~%s/hr vs earlier ~%s/hr.", compactNum(secondRate), compactNum(firstRate))
				case change < -25:
					trendSev = "positive"
					trendMetric = fmt.Sprintf("%.0f%%", change)
					trendDesc = fmt.Sprintf("Token consumption slowing: recent rate ~%s/hr vs earlier ~%s/hr.", compactNum(secondRate), compactNum(firstRate))
				default:
					trendSev = "positive"
					trendMetric = "Stable"
					trendDesc = fmt.Sprintf("Steady consumption: ~%s/hr over the observation period.", compactNum((firstRate+secondRate)/2))
				}
				resp.Insights = append(resp.Insights, insightItem{
					Key:  "trend_24h",
					Type: "trend", Severity: trendSev,
					Title:    "24h Trend",
					Metric:   trendMetric,
					Sublabel: "recent vs earlier",
					Desc:     trendDesc,
				})
			}
		}
	}

	// 6. 7-Day Token Summary
	if !hidden["usage_7d"] && len(snapshots7d) >= 2 {
		oldest7d := snapshots7d[0]
		newest7d := snapshots7d[len(snapshots7d)-1]
		totalDelta7d := newest7d.TokensCurrentValue - oldest7d.TokensCurrentValue
		elapsed7d := newest7d.CapturedAt.Sub(oldest7d.CapturedAt)

		if totalDelta7d > 0 && elapsed7d.Hours() > 0 {
			dailyRate := totalDelta7d / (elapsed7d.Hours() / 24)
			resp.Insights = append(resp.Insights, insightItem{
				Key:  "usage_7d",
				Type: "factual", Severity: "info",
				Title:    "7-Day Usage",
				Metric:   compactNum(totalDelta7d),
				Sublabel: fmt.Sprintf("~%s/day", compactNum(dailyRate)),
				Desc: fmt.Sprintf("%s tokens consumed over %.1f days (%d snapshots). Daily average: ~%s tokens.",
					compactNum(totalDelta7d), elapsed7d.Hours()/24, len(snapshots7d), compactNum(dailyRate)),
			})
		}
	}

	// 7. Plan Capacity (daily vs monthly context)
	if !hidden["plan_capacity"] && dailyTokenBudget > 0 {
		dailyUsedPct := (tokensUsed / dailyTokenBudget) * 100
		desc := fmt.Sprintf("Daily token limit: %s. Monthly capacity: %s (30 × daily).", compactNum(dailyTokenBudget), compactNum(monthlyTokenCapacity))
		if dailyUsedPct >= 80 {
			desc += fmt.Sprintf(" You've consumed %.0f%% of today's budget.", dailyUsedPct)
		}
		if dailyTimeBudget > 0 {
			desc += fmt.Sprintf(" Daily time limit: %.0f units (monthly: %s).", dailyTimeBudget, compactNum(monthlyTimeCapacity))
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key:  "plan_capacity",
			Type: "factual", Severity: "info",
			Title:    "Plan Capacity",
			Metric:   compactNum(monthlyTokenCapacity),
			Sublabel: fmt.Sprintf("%s tokens/day", compactNum(dailyTokenBudget)),
			Desc:     desc,
		})
	}

	// 8. Tokens Per Call (efficiency metric)
	if !hidden["tokens_per_call"] && totalToolCalls > 0 && avgTokensPerCall > 0 {
		sev := "info"
		desc := fmt.Sprintf("Each tool call consumes ~%s tokens on average (%s tokens across %.0f calls).", compactNum(avgTokensPerCall), compactNum(tokensUsed), totalToolCalls)
		if dailyTokenBudget > 0 {
			callsPerDay := dailyTokenBudget / avgTokensPerCall
			desc += fmt.Sprintf(" At this rate, your daily budget supports ~%.0f calls.", callsPerDay)
			if callsPerDay < totalToolCalls*2 {
				sev = "warning"
			}
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key:  "tokens_per_call",
			Type: "factual", Severity: sev,
			Title:    "Tokens Per Call",
			Metric:   compactNum(avgTokensPerCall),
			Sublabel: "avg tokens/call",
			Desc:     desc,
		})
	}

	// 9. Top Tool (dominant tool analysis)
	if !hidden["top_tool"] && latest.TimeUsageDetails != "" {
		var details []api.ZaiUsageDetail
		if err := json.Unmarshal([]byte(latest.TimeUsageDetails), &details); err == nil && len(details) > 1 {
			var topTool string
			var topUsage, totalUsage float64
			for _, d := range details {
				totalUsage += d.Usage
				if d.Usage > topUsage {
					topUsage = d.Usage
					topTool = d.ModelCode
				}
			}
			if totalUsage > 0 {
				topPct := (topUsage / totalUsage) * 100
				sev := "info"
				if topPct > 70 {
					sev = "warning"
				}
				desc := fmt.Sprintf("%s leads with %.0f calls (%.0f%% of %.0f total).", topTool, topUsage, topPct, totalUsage)
				// Find second-highest for comparison
				var secondTool string
				var secondUsage float64
				for _, d := range details {
					if d.ModelCode != topTool && d.Usage > secondUsage {
						secondUsage = d.Usage
						secondTool = d.ModelCode
					}
				}
				if secondTool != "" {
					ratio := topUsage / secondUsage
					desc += fmt.Sprintf(" %.1fx more than %s (%.0f calls).", ratio, secondTool, secondUsage)
				}
				resp.Insights = append(resp.Insights, insightItem{
					Key:  "top_tool",
					Type: "factual", Severity: sev,
					Title:    "Top Tool",
					Metric:   topTool,
					Sublabel: fmt.Sprintf("%.0f%% of calls", topPct),
					Desc:     desc,
				})
			}
		}
	}

	return resp
}

// ── Anthropic Provider Handlers ──

// anthropicAccountParam reads ?account= for Anthropic endpoints. 0 (absent or
// invalid) means the System default account. An id that is not an Anthropic
// account simply has no Anthropic rows.
func anthropicAccountParam(r *http.Request) int64 {
	if r == nil {
		return 0
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("account"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// anthropicRequestAccount is the account an Anthropic endpoint describes:
// ?account= when given, else the primary account (see anthropicPrimaryAccount).
func (h *Handler) anthropicRequestAccount(r *http.Request) int64 {
	if id := anthropicAccountParam(r); id > 0 {
		return id
	}
	return h.anthropicResolveAccount(h.anthropicPrimaryAccount())
}

// anthropicTrackerFor returns the tracker that summarizes an account. Summaries
// only read the store, so a non-default account gets a fresh tracker bound to
// it. nil when tracking is off.
//
// The tracker is always bound to one concrete account, even for the System
// default: the live default tracker follows a /login switch, and a response
// must not describe one account at the start and another at the end.
func (h *Handler) anthropicTrackerFor(account int64) *tracker.AnthropicTracker {
	if h.anthropicTracker == nil || h.store == nil {
		return nil
	}
	return tracker.NewAnthropicTrackerForAccount(h.store, h.logger, h.anthropicResolveAccount(account))
}

// anthropicResolveAccount turns 0 (the System default) into the concrete
// account it is right now, so one response reads one account throughout.
func (h *Handler) anthropicResolveAccount(account int64) int64 {
	if account <= 0 && h.store != nil {
		return h.store.AnthropicDefaultAccountID()
	}
	return account
}

// currentAnthropic returns Anthropic quota status.
func (h *Handler) currentAnthropic(w http.ResponseWriter, r *http.Request) {
	response, _, _ := h.buildAnthropicCurrentForAccountOK(h.anthropicRequestAccount(r))
	respondJSON(w, http.StatusOK, response)
}

// buildAnthropicCurrent builds the Anthropic current quota response map.
// Merges data from the latest snapshot (statusline or API) with per-quota
// freshness information so the UI can show all quotas with age indicators.
func (h *Handler) buildAnthropicCurrent() map[string]interface{} {
	response, _, _ := h.buildAnthropicCurrentOK()
	return response
}

// buildAnthropicCurrentOK is buildAnthropicCurrent with an explicit storage
// outcome, for the System default account, or for the first profile account
// when there is no System default login to show.
func (h *Handler) buildAnthropicCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	return h.buildAnthropicCurrentForAccountOK(h.anthropicPrimaryAccount())
}

// anthropicPrimaryAccount is the account shown where only one Anthropic
// account fits (the All view): the System default (0), unless it is not
// offered at all (see anthropicActiveAccounts), then the first account that is.
func (h *Handler) anthropicPrimaryAccount() int64 {
	if h.store == nil || h.config == nil {
		return 0
	}
	h.config.ReadLock()
	hasDefaultToken := strings.TrimSpace(h.config.AnthropicToken) != ""
	h.config.ReadUnlock()
	if hasDefaultToken {
		return 0
	}
	accounts, err := h.anthropicActiveAccounts()
	if err != nil || len(accounts) == 0 || accounts[0].IsDefault {
		return 0
	}
	return accounts[0].ID
}

// buildAnthropicCurrentForAccountOK builds one account's current quotas. The
// builder prefers the per-quota merge and falls back to the single latest
// snapshot, so only a failure of both reads is a storage failure.
func (h *Handler) buildAnthropicCurrentForAccountOK(account int64) (response map[string]interface{}, readOK bool, hasData bool) {
	account = h.anthropicResolveAccount(account)
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt": now.Format(time.RFC3339),
		"quotas":     []interface{}{},
	}

	if h.store == nil {
		return response, true, false
	}

	// Get per-quota latest values (merges statusline + API snapshots).
	// This ensures we show Sonnet/extra_usage from older API polls alongside
	// fresh five_hour/seven_day from statusline.
	latestPerQuota, err := h.store.QueryAnthropicLatestPerQuotaForAccount(account)
	if err != nil {
		h.logger.Error("failed to query latest per-quota Anthropic data", "error", err)
		// Fall back to single-snapshot approach
		response, snapOK, snapData := h.buildAnthropicCurrentFallbackOK(response, account)
		if !snapOK {
			return response, false, false
		}
		return response, true, snapData
	}

	if len(latestPerQuota) == 0 {
		// The per-quota table is empty; the single-snapshot read can still hold
		// an older API poll, and its outcome decides success.
		response, snapOK, snapData := h.buildAnthropicCurrentFallbackOK(response, account)
		if !snapOK {
			return response, false, false
		}
		return response, true, snapData
	}

	// Find the most recent capturedAt across all quotas
	var latestCaptured time.Time
	for _, q := range latestPerQuota {
		if q.CapturedAt.After(latestCaptured) {
			latestCaptured = q.CapturedAt
		}
	}
	response["capturedAt"] = latestCaptured.Format(time.RFC3339)

	// Sort by display order
	sort.SliceStable(latestPerQuota, func(i, j int) bool {
		left := anthropicQuotaDisplayOrder(latestPerQuota[i].Name)
		right := anthropicQuotaDisplayOrder(latestPerQuota[j].Name)
		if left != right {
			return left < right
		}
		return latestPerQuota[i].Name < latestPerQuota[j].Name
	})

	// Initialise so an empty result serialises as [] like the public builder
	// always did, not null.
	quotas := make([]map[string]interface{}, 0, len(latestPerQuota))
	tr := h.anthropicTrackerFor(account)
	idle := h.anthropicIdleQuotas(account)
	for _, q := range latestPerQuota {
		if idle[q.Name] {
			continue
		}
		age := now.Sub(q.CapturedAt)
		qMap := map[string]interface{}{
			"name":          q.Name,
			"displayName":   api.AnthropicDisplayName(q.Name),
			"utilization":   q.Utilization,
			"status":        anthropicUtilStatus(q.Utilization),
			"source":        q.Source,
			"lastUpdatedAt": q.CapturedAt.Format(time.RFC3339),
			"ageSeconds":    int64(age.Seconds()),
			"isStale":       age > 30*time.Minute,
		}
		if q.ResetsAt != nil {
			timeUntilReset := time.Until(*q.ResetsAt)
			qMap["resetsAt"] = q.ResetsAt.Format(time.RFC3339)
			qMap["timeUntilReset"] = formatDuration(timeUntilReset)
			qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}
		// Enrich with tracker data
		if tr != nil {
			if summary, err := tr.UsageSummary(q.Name); err == nil && summary != nil {
				qMap["currentRate"] = summary.CurrentRate
				qMap["projectedUtil"] = summary.ProjectedUtil
			}
		}
		quotas = append(quotas, qMap)
	}
	response["quotas"] = quotas
	applyDisplayModeToResponse(response, h.getDisplayMode("anthropic"))
	return response, true, true
}

// buildAnthropicCurrentFallback uses the single latest snapshot when per-quota
// merge fails. This preserves the original behavior as a safety net.
func (h *Handler) buildAnthropicCurrentFallback(response map[string]interface{}) map[string]interface{} {
	response, _, _ = h.buildAnthropicCurrentFallbackOK(response, 0)
	return response
}

// buildAnthropicCurrentFallbackOK is buildAnthropicCurrentFallback with an
// explicit storage outcome, for one account (0 = System default).
func (h *Handler) buildAnthropicCurrentFallbackOK(response map[string]interface{}, account int64) (result map[string]interface{}, readOK bool, hasData bool) {
	latest, err := h.store.QueryLatestAnthropicForAccount(account)
	if err != nil {
		return response, false, false
	}
	if latest == nil {
		return response, true, false
	}

	now := time.Now().UTC()
	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
	orderedQuotas := make([]api.AnthropicQuota, len(latest.Quotas))
	copy(orderedQuotas, latest.Quotas)
	sort.SliceStable(orderedQuotas, func(i, j int) bool {
		left := anthropicQuotaDisplayOrder(orderedQuotas[i].Name)
		right := anthropicQuotaDisplayOrder(orderedQuotas[j].Name)
		if left != right {
			return left < right
		}
		return orderedQuotas[i].Name < orderedQuotas[j].Name
	})
	// Initialise so an empty result serialises as [] rather than null, as the
	// public builder always did.
	quotas := make([]map[string]interface{}, 0, len(orderedQuotas))
	age := now.Sub(latest.CapturedAt)
	tr := h.anthropicTrackerFor(account)
	for _, q := range orderedQuotas {
		qMap := map[string]interface{}{
			"name":          q.Name,
			"displayName":   api.AnthropicDisplayName(q.Name),
			"utilization":   q.Utilization,
			"status":        anthropicUtilStatus(q.Utilization),
			"source":        "api",
			"lastUpdatedAt": latest.CapturedAt.Format(time.RFC3339),
			"ageSeconds":    int64(age.Seconds()),
			"isStale":       age > 30*time.Minute,
		}
		if q.ResetsAt != nil {
			timeUntilReset := time.Until(*q.ResetsAt)
			qMap["resetsAt"] = q.ResetsAt.Format(time.RFC3339)
			qMap["timeUntilReset"] = formatDuration(timeUntilReset)
			qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}
		if tr != nil {
			if summary, err := tr.UsageSummary(q.Name); err == nil && summary != nil {
				qMap["currentRate"] = summary.CurrentRate
				qMap["projectedUtil"] = summary.ProjectedUtil
			}
		}
		quotas = append(quotas, qMap)
	}
	response["quotas"] = quotas
	applyDisplayModeToResponse(response, h.getDisplayMode("anthropic"))
	return response, true, true
}

// anthropicUtilStatus returns a status string based on utilization percentage.
// warnIdleNearLimit turns an "Idle" forecast row into a warning when the
// quota is nearly used up (80%, the card's Danger line; 95% is negative).
// Idle says nothing about what is left, so on its own it reads as all clear
// next to a card that says Danger. The row shows the usage instead, and keeps
// the reset time it had as "idle - <sublabel>".
func warnIdleNearLimit(item *insightItem, utilization float64) {
	if utilization < 80 {
		return
	}
	item.Severity = "warning"
	if utilization >= 95 {
		item.Severity = "negative"
	}
	item.Metric = fmt.Sprintf("%.0f%% used", utilization)
	if item.Sublabel != "" {
		item.Sublabel = "idle - " + item.Sublabel
	} else {
		item.Sublabel = "idle"
	}
	item.Desc = fmt.Sprintf("No consumption detected recently, but %.0f%% is already used, so little is left until the reset.", utilization)
}

func anthropicUtilStatus(util float64) string {
	switch {
	case util >= 95:
		return "critical"
	case util >= 80:
		return "danger"
	case util >= 50:
		return "warning"
	default:
		return "healthy"
	}
}

func anthropicQuotaDisplayOrder(name string) int {
	switch name {
	case "five_hour":
		return 0
	case "seven_day":
		return 1
	case "seven_day_sonnet":
		return 2
	case "monthly_limit":
		return 4
	case "extra_usage":
		return 5
	default:
		// Per-model weekly buckets sit with the other weekly quotas rather than
		// at the end - one of them is often binding. Covers both the keys
		// promoted from limits[] and any the statusline reports directly.
		if api.IsAnthropicPerModelWeekly(name) {
			return 3
		}
		return 100
	}
}

// historyAnthropic returns Anthropic usage history.
func (h *Handler) historyAnthropic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	start := now.Add(-duration)
	account := h.anthropicRequestAccount(r)
	snapshots, err := h.store.QueryAnthropicRangeSampledForAccount(account, start, now)
	if err != nil {
		h.logger.Error("failed to query Anthropic history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}
	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	// Track last known value for each quota so statusline snapshots (which only
	// have five_hour + seven_day) don't chart supplementary quotas as 0.
	lastKnown := make(map[string]float64)
	// A per-model quota at 0% for weeks is not charted (see anthropicIdleQuotas).
	idle := h.anthropicIdleQuotas(account)
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snap := range snapshots {
		// Update lastKnown for all quotas in this snapshot
		for _, q := range snap.Quotas {
			if !idle[q.Name] {
				lastKnown[q.Name] = q.Utilization
			}
		}
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{
			"capturedAt": snap.CapturedAt.Format(time.RFC3339),
		}
		for _, q := range snap.Quotas {
			if !idle[q.Name] {
				entry[q.Name] = q.Utilization
			}
		}
		// For quotas not in this snapshot, carry forward last known value.
		// This prevents statusline-only snapshots from charting Sonnet/extra as 0.
		isStatusline := strings.Contains(snap.RawJSON, `"_source":"statusline"`)
		if isStatusline {
			for name, val := range lastKnown {
				if _, exists := entry[name]; !exists {
					entry[name] = val
				}
			}
		}
		// Tag source
		if isStatusline {
			entry["_source"] = "statusline"
		} else {
			entry["_source"] = "api"
		}
		response = append(response, entry)
	}
	respondJSON(w, http.StatusOK, response)
}

// cyclesAnthropic returns per-minute Anthropic snapshot data as cycle-shaped rows.
// Each polled snapshot becomes a row, enabling 1m/5m/30m/1h grouping in the frontend.
func (h *Handler) cyclesAnthropic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	quotaName := r.URL.Query().Get("type")
	if quotaName == "" {
		quotaName = "five_hour"
	}
	// Reject stale/unknown quota keys (e.g. legacy seven_day_omelette links).
	if !api.IsKnownAnthropicQuota(quotaName) {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	rangeDur := parseInsightsRange(r.URL.Query().Get("range"))
	since := time.Now().UTC().Add(-rangeDur)

	points, err := h.store.QueryAnthropicUtilizationSeriesForAccount(h.anthropicRequestAccount(r), quotaName, since)
	if err != nil {
		h.logger.Error("failed to query Anthropic utilization series", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	response := make([]map[string]interface{}, 0, len(points))
	for i, pt := range points {
		var delta float64
		if i > 0 {
			d := pt.Utilization - points[i-1].Utilization
			if d > 0 {
				delta = d
			}
		}
		var cycleEnd interface{}
		if i < len(points)-1 {
			cycleEnd = points[i+1].CapturedAt.Format(time.RFC3339)
		}
		response = append(response, map[string]interface{}{
			"id":              i + 1,
			"quotaName":       quotaName,
			"cycleStart":      pt.CapturedAt.Format(time.RFC3339),
			"cycleEnd":        cycleEnd,
			"peakUtilization": pt.Utilization,
			"totalDelta":      delta,
		})
	}

	// Reverse to DESC order (newest first) to match frontend expectations
	for i, j := 0, len(response)-1; i < j; i, j = i+1, j-1 {
		response[i], response[j] = response[j], response[i]
	}

	respondJSON(w, http.StatusOK, response)
}

// anthropicCycleToMap converts an AnthropicResetCycle to a JSON-friendly map.
func anthropicCycleToMap(cycle *store.AnthropicResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":              cycle.ID,
		"quotaName":       cycle.QuotaName,
		"cycleStart":      cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":        nil,
		"peakUtilization": cycle.PeakUtilization,
		"totalDelta":      cycle.TotalDelta,
	}
	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}
	if cycle.ResetsAt != nil {
		result["renewsAt"] = cycle.ResetsAt.Format(time.RFC3339)
	}
	return result
}

// summaryAnthropic returns Anthropic usage summary.
func (h *Handler) summaryAnthropic(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildAnthropicSummaryMapForAccount(h.anthropicRequestAccount(r)))
}

// buildAnthropicSummaryMap builds the System default account's summary.
func (h *Handler) buildAnthropicSummaryMap() map[string]interface{} {
	return h.buildAnthropicSummaryMapForAccount(0)
}

// buildAnthropicSummaryMapForAccount builds one account's summary response.
func (h *Handler) buildAnthropicSummaryMapForAccount(account int64) map[string]interface{} {
	account = h.anthropicResolveAccount(account)
	response := map[string]interface{}{}
	if tr := h.anthropicTrackerFor(account); tr != nil && h.store != nil {
		latest, err := h.store.QueryLatestAnthropicForAccount(account)
		if err == nil && latest != nil {
			for _, q := range latest.Quotas {
				if summary, err := tr.UsageSummary(q.Name); err == nil && summary != nil {
					response[q.Name] = buildAnthropicSummaryResponse(summary)
				}
			}
		}
	}
	return response
}

// buildAnthropicSummaryResponse builds a summary response from AnthropicTracker data.
func buildAnthropicSummaryResponse(summary *tracker.AnthropicSummary) map[string]interface{} {
	result := map[string]interface{}{
		"quotaName":       summary.QuotaName,
		"currentUtil":     summary.CurrentUtil,
		"currentRate":     summary.CurrentRate,
		"projectedUtil":   summary.ProjectedUtil,
		"completedCycles": summary.CompletedCycles,
		"avgPerCycle":     summary.AvgPerCycle,
		"peakCycle":       summary.PeakCycle,
		"totalTracked":    summary.TotalTracked,
		"trackingSince":   nil,
	}
	if summary.ResetsAt != nil {
		result["resetsAt"] = summary.ResetsAt.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(summary.TimeUntilReset)
	}
	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}
	return result
}

// insightsAnthropic returns Anthropic deep analytics.
func (h *Handler) insightsAnthropic(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildAnthropicInsightsForAccount(hidden, rangeDur, h.anthropicRequestAccount(r)))
}

// buildAnthropicInsights builds the System default account's insights.
func (h *Handler) buildAnthropicInsights(hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	return h.buildAnthropicInsightsForAccount(hidden, rangeDur, 0)
}

// buildAnthropicInsightsForAccount builds one account's insights with
// per-quota analytics.
func (h *Handler) buildAnthropicInsightsForAccount(hidden map[string]bool, rangeDur time.Duration, account int64) insightsResponse {
	account = h.anthropicResolveAccount(account)
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	if h.store == nil {
		return resp
	}
	latest, err := h.store.QueryLatestAnthropicForAccount(account)
	markPartial(&resp.partial, err)
	if err != nil || latest == nil {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to collect Anthropic usage data. Insights will appear after a few snapshots.",
		})
		return resp
	}

	// Collect summaries for all quotas
	quotaNames, _ := h.store.QueryAllAnthropicQuotaNamesForAccount(account)
	summaries := map[string]*tracker.AnthropicSummary{}
	if tr := h.anthropicTrackerFor(account); tr != nil {
		for _, name := range quotaNames {
			if s, err := tr.UsageSummary(name); err == nil && s != nil {
				summaries[name] = s
			}
		}
	}

	// Completed periods of the 5-hour and weekly limits, for the tiles.
	quotaBillingCount := map[string]int{}
	quotaBillingAvg := map[string]float64{}
	for _, name := range []string{"five_hour", "seven_day"} {
		cycles, err := h.store.QueryAnthropicCycleHistoryForAccount(account, name, 50)
		if err == nil && len(cycles) > 0 {
			quotaBillingCount[name] = anthropicBillingPeriodCount(cycles)
			quotaBillingAvg[name] = anthropicBillingPeriodAvg(cycles)
		}
	}

	idle := h.anthropicIdleQuotas(account)
	byName := map[string]api.AnthropicQuota{}
	for _, q := range latest.Quotas {
		if !idle[q.Name] {
			byName[q.Name] = q
		}
	}

	// ═══ Tiles: what a typical window and week look like ═══
	for _, tile := range []struct{ name, typical, now, unit string }{
		{"five_hour", "Typical 5-hour window", "5-hour window now", "window"},
		{"seven_day", "Typical week", "This week so far", "week"},
	} {
		q, ok := byName[tile.name]
		if !ok {
			continue
		}
		if count := quotaBillingCount[tile.name]; count > 0 {
			unit := tile.unit
			if count > 1 {
				unit += "s"
			}
			resp.Stats = append(resp.Stats, insightStat{
				Value:    fmt.Sprintf("%.0f%%", quotaBillingAvg[tile.name]),
				Label:    tile.typical,
				Sublabel: fmt.Sprintf("avg of %d %s", count, unit),
			})
		} else {
			resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%.0f%%", q.Utilization), Label: tile.now})
		}
	}

	// ═══ Cards, always in this order ═══
	// 1-2. Where the 5-hour window and the week are heading.
	for _, name := range []string{"five_hour", "seven_day"} {
		if q, ok := byName[name]; ok && !hidden["forecast_"+name] {
			resp.Insights = append(resp.Insights, h.anthropicPaceInsight(account, q, summaries[name]))
		}
	}
	// 3. How the 5-hour limit has been used this week.
	if !hidden["windows_this_week"] {
		if item, ok := h.anthropicWindowsThisWeek(account, byName); ok {
			resp.Insights = append(resp.Insights, item)
		}
	}
	// 4. Per-model weekly limits in use.
	others := make([]api.AnthropicQuota, 0, len(byName))
	for name, q := range byName {
		if name != "five_hour" && name != "seven_day" && !hidden["forecast_"+name] {
			others = append(others, q)
		}
	}
	sort.Slice(others, func(i, j int) bool {
		left, right := anthropicQuotaDisplayOrder(others[i].Name), anthropicQuotaDisplayOrder(others[j].Name)
		if left != right {
			return left < right
		}
		return others[i].Name < others[j].Name
	})
	for _, q := range others {
		resp.Insights = append(resp.Insights, h.anthropicPaceInsight(account, q, summaries[q.Name]))
	}

	// If no insights at all, add a getting-started message
	if len(resp.Insights) == 0 {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to build up usage data. Deep insights will appear after a few cycles.",
		})
	}

	return resp
}

// anthropicIdleFor is how long a per-model quota must stay at 0% before it is
// hidden. It shows again on first use.
const anthropicIdleFor = 21 * 24 * time.Hour

// anthropicIdleQuotas lists the account's per-model quotas that have been at
// 0% for anthropicIdleFor. The 5-hour and weekly limits always show.
func (h *Handler) anthropicIdleQuotas(account int64) map[string]bool {
	if h.store == nil {
		return nil
	}
	idle, err := h.store.QueryAnthropicIdleQuotasForAccount(account, anthropicIdleFor)
	if err != nil {
		h.logger.Warn("failed to query idle Anthropic quotas", "error", err)
		return nil
	}
	delete(idle, "five_hour")
	delete(idle, "seven_day")
	return idle
}

// anthropicWindowLength is how long one window of a quota lasts, 0 if unknown.
func anthropicWindowLength(name string) time.Duration {
	switch {
	case name == "five_hour":
		return 5 * time.Hour
	case strings.HasPrefix(name, "seven_day"):
		return 7 * 24 * time.Hour
	}
	return 0
}

// anthropicInsightTitle names a quota on its insight card.
func anthropicInsightTitle(name string) string {
	switch name {
	case "five_hour":
		return "5-hour window"
	case "seven_day":
		return "Weekly limit"
	}
	return api.AnthropicDisplayName(name)
}

// anthropicPaceInsight answers "will I hit this limit before it resets?".
// For the 5-hour window the pace is the current one, from the last 30 minutes
// of readings: a window is used in bursts, and one that has stopped ends
// where it is. For a weekly limit it is the pace so far, the use divided by
// the time the week has run. Each falls back to the other. The card gives
// one outcome: when the limit is reached, or the share used at the reset.
func (h *Handler) anthropicPaceInsight(account int64, q api.AnthropicQuota, summary *tracker.AnthropicSummary) insightItem {
	item := insightItem{Key: "forecast_" + q.Name, Type: "factual", Severity: "info", Title: anthropicInsightTitle(q.Name)}
	util := q.Utilization
	var resetIn time.Duration
	if q.ResetsAt != nil {
		resetIn = time.Until(*q.ResetsAt)
	}
	if resetIn > 0 {
		item.Sublabel = "resets in " + formatDuration(resetIn)
	}

	if util < 0.5 {
		item.Metric = "Not in use"
		item.Desc = "Nothing used in this window yet."
		return item
	}
	if util >= 100 {
		item.Type = "recommendation"
		item.Severity = "negative"
		item.Metric = "Limit reached"
		item.Desc = "This limit is used up."
		if resetIn > 0 {
			item.Desc = fmt.Sprintf("This limit is used up. It resets in %s.", formatDuration(resetIn))
		}
		return item
	}

	perHour, known, current := 0.0, false, false
	window := anthropicWindowLength(q.Name)
	timed := window > 0 && resetIn > 0 && resetIn < window
	soFar := func() {
		if elapsed := window - resetIn; timed && elapsed >= window/20 {
			perHour, known = util/elapsed.Hours(), true
		}
	}
	recent := func() {
		if rate := h.computeAnthropicRateForAccount(account, q.Name, util, summary); rate.HasRate {
			perHour, known, current = rate.Rate, true, true
		}
	}
	if q.Name == "five_hour" {
		recent()
		if !known {
			soFar()
		}
	} else {
		// Early in the window the pace so far is not meaningful yet, and a
		// recent burst would be worse: the card shows the use so far.
		soFar()
		if !known && !timed {
			recent()
		}
	}
	if !known || resetIn <= 0 {
		item.Metric = fmt.Sprintf("%.0f%% used", util)
		item.Desc = "The pace shows once a little more of this window has passed."
		if util >= 80 {
			item.Severity = "warning"
		}
		if util >= 95 {
			item.Severity = "negative"
		}
		return item
	}

	if perHour <= 0 {
		item.Metric = fmt.Sprintf("~%.0f%% at reset", util)
		item.Desc = fmt.Sprintf("Nothing used in the last 30 minutes. If that holds, you end this window at %.0f%%.", util)
		if util >= 80 {
			item.Severity = "warning"
		}
		return item
	}
	pace := fmt.Sprintf("%.1f%%/hr", perHour)
	if resetIn > 24*time.Hour {
		pace = fmt.Sprintf("%.0f%%/day", perHour*24)
	}
	paceWords := "your pace so far"
	if current {
		paceWords = "your current pace"
	}
	// Compared in hours first: a tiny pace puts the limit centuries away,
	// past what a time.Duration can hold.
	if hoursToLimit := (100 - util) / perHour; hoursToLimit < resetIn.Hours() {
		toLimit := time.Duration(hoursToLimit * float64(time.Hour))
		item.Type = "recommendation"
		item.Severity = "negative"
		item.Metric = "Limit in " + formatDuration(toLimit)
		item.Desc = fmt.Sprintf("At %s (%s) you reach the limit in %s, %s before it resets.",
			paceWords, pace, formatDuration(toLimit), formatDuration(resetIn-toLimit))
		return item
	}
	atReset := util + perHour*resetIn.Hours()
	if atReset > 80 {
		item.Severity = "warning"
	}
	item.Metric = fmt.Sprintf("~%.0f%% at reset", atReset)
	item.Desc = fmt.Sprintf("At %s (%s) you'll have used about %.0f%% when it resets.", paceWords, pace, atReset)
	return item
}

// anthropicWindowsThisWeek counts the 5-hour windows used since the weekly
// limit last reset, with their average and busiest use. A window is a reset
// time: cycles whose reset times lie within half a window of each other are
// one window recorded more than once, in whatever order (the reported reset
// time can shift by minutes, and history merged from two logins before they
// were kept apart alternates between two reset times).
func (h *Handler) anthropicWindowsThisWeek(account int64, quotas map[string]api.AnthropicQuota) (insightItem, bool) {
	week, ok := quotas["seven_day"]
	if _, has5h := quotas["five_hour"]; !has5h || !ok || week.ResetsAt == nil {
		return insightItem{}, false
	}
	weekStart := week.ResetsAt.Add(-7 * 24 * time.Hour)
	cycles, err := h.store.QueryAnthropicCyclesSinceForAccount(account, "five_hour", weekStart)
	if err != nil {
		return insightItem{}, false
	}
	if active, err := h.store.QueryActiveAnthropicCycleForAccount(account, "five_hour"); err == nil && active != nil && !active.CycleStart.Before(weekStart) {
		cycles = append(cycles, active)
	}
	sort.Slice(cycles, func(i, j int) bool { return cycles[i].CycleStart.Before(cycles[j].CycleStart) })

	type window struct {
		resetsAt *time.Time
		peak     float64
	}
	var windows []window
next:
	for _, c := range cycles {
		if c.ResetsAt != nil {
			for i := range windows {
				w := &windows[i]
				if w.resetsAt == nil {
					continue
				}
				if gap := c.ResetsAt.Sub(*w.resetsAt); gap < 150*time.Minute && gap > -150*time.Minute {
					if c.PeakUtilization > w.peak {
						w.peak = c.PeakUtilization
					}
					continue next
				}
			}
		}
		windows = append(windows, window{resetsAt: c.ResetsAt, peak: c.PeakUtilization})
	}
	var used int
	var sum, busiest float64
	for _, w := range windows {
		if w.peak <= 0 {
			continue
		}
		used++
		sum += w.peak
		if w.peak > busiest {
			busiest = w.peak
		}
	}

	item := insightItem{Key: "windows_this_week", Type: "factual", Severity: "info", Title: "5-hour windows this week"}
	since := formatDuration(time.Since(weekStart))
	if used == 0 {
		item.Metric = "None yet"
		item.Sublabel = "this week"
		item.Desc = fmt.Sprintf("No 5-hour window used since your weekly limit reset %s ago.", since)
		return item, true
	}
	avg := sum / float64(used)
	item.Metric = fmt.Sprintf("%d used", used)
	item.Sublabel = fmt.Sprintf("avg %.0f%%, busiest %.0f%%", avg, busiest)
	item.Desc = fmt.Sprintf("Since your weekly limit reset %s ago you've used %d 5-hour windows, %.0f%% on average; the busiest reached %.0f%%.",
		since, used, avg, busiest)
	return item, true
}

// anthropicQuotaRate holds computed burn rate and forecast for an Anthropic quota.
type anthropicQuotaRate struct {
	Rate          float64       // %/hr (0 if idle)
	HasRate       bool          // true if enough data to compute
	TimeToExhaust time.Duration // time until 100% at current rate
	TimeToReset   time.Duration // time until quota resets
	ExhaustsFirst bool          // true if exhaustion < reset
	ProjectedPct  float64       // projected % at reset time
}

// computeAnthropicRate computes burn rate from recent snapshots, falling back to tracker summary.
func (h *Handler) computeAnthropicRate(quotaName string, currentUtil float64, summary *tracker.AnthropicSummary) anthropicQuotaRate {
	return h.computeAnthropicRateForAccount(0, quotaName, currentUtil, summary)
}

// computeAnthropicRateForAccount is computeAnthropicRate for one account.
func (h *Handler) computeAnthropicRateForAccount(account int64, quotaName string, currentUtil float64, summary *tracker.AnthropicSummary) anthropicQuotaRate {
	var result anthropicQuotaRate

	// Fill reset time from summary
	if summary != nil && summary.ResetsAt != nil {
		result.TimeToReset = time.Until(*summary.ResetsAt)
	}

	// Try recent snapshots (last 30 min) for a responsive burn rate
	if h.store != nil {
		points, err := h.store.QueryAnthropicUtilizationSeriesForAccount(account, quotaName, time.Now().Add(-30*time.Minute))
		if err == nil && len(points) >= 2 {
			first := points[0]
			last := points[len(points)-1]
			elapsed := last.CapturedAt.Sub(first.CapturedAt)
			if elapsed >= 5*time.Minute {
				delta := last.Utilization - first.Utilization
				if delta > 0 {
					result.Rate = delta / elapsed.Hours()
					result.HasRate = true
				} else {
					// Utilization didn't increase - idle
					result.Rate = 0
					result.HasRate = true
				}
			}
		}
	}

	// Fall back to tracker's cycle-averaged rate
	if !result.HasRate && summary != nil && summary.CurrentRate > 0 {
		result.Rate = summary.CurrentRate
		result.HasRate = true
	}

	// Compute derived values
	if result.HasRate && result.Rate > 0 {
		remaining := 100 - currentUtil
		if remaining > 0 {
			result.TimeToExhaust = time.Duration(remaining / result.Rate * float64(time.Hour))
		}
		if result.TimeToReset > 0 {
			result.ProjectedPct = currentUtil + (result.Rate * result.TimeToReset.Hours())
			if result.ProjectedPct > 100 {
				result.ProjectedPct = 100
			}
			result.ExhaustsFirst = result.TimeToExhaust > 0 && result.TimeToExhaust < result.TimeToReset
		}
	}

	return result
}

// severityFromPercent returns a severity string based on a usage percentage
func severityFromPercent(pct float64) string {
	switch {
	case pct >= 95:
		return "negative"
	case pct >= 80:
		return "warning"
	case pct >= 50:
		return "info"
	default:
		return "positive"
	}
}

// ── Insight helpers ──

// billingPeriod represents an actual billing period (may span many mini-cycles
// created by renewsAt jitter). A real reset boundary is detected when
// peak_requests drops by >50%, indicating the quota counter went back to ~0.
type billingPeriod struct {
	start   time.Time
	maxPeak float64
}

// groupBillingPeriods groups mini-cycles into actual billing periods.
// Cycles are expected sorted DESC (newest first, as returned by QueryCyclesSince).
func groupBillingPeriods(cycles []*store.ResetCycle) []billingPeriod {
	if len(cycles) == 0 {
		return nil
	}

	// Process in chronological order (oldest first)
	last := len(cycles) - 1
	current := billingPeriod{
		start:   cycles[last].CycleStart,
		maxPeak: cycles[last].PeakRequests,
	}

	var periods []billingPeriod
	for i := last - 1; i >= 0; i-- {
		c := cycles[i]
		// If peak drops significantly, this is a new billing period
		if c.PeakRequests < current.maxPeak*0.5 {
			periods = append(periods, current)
			current = billingPeriod{
				start:   c.CycleStart,
				maxPeak: c.PeakRequests,
			}
		} else if c.PeakRequests > current.maxPeak {
			current.maxPeak = c.PeakRequests
		}
	}
	periods = append(periods, current)
	return periods
}

// cycleSumConsumption computes total consumption by grouping mini-cycles into
// actual billing periods and summing the max peak per period.
func cycleSumConsumption(cycles []*store.ResetCycle) float64 {
	var total float64
	for _, p := range groupBillingPeriods(cycles) {
		total += p.maxPeak
	}
	return total
}

// cycleSumConsumptionSince computes consumption for cycles starting after since.
func cycleSumConsumptionSince(cycles []*store.ResetCycle, since time.Time) float64 {
	var filtered []*store.ResetCycle
	for _, c := range cycles {
		if !c.CycleStart.Before(since) {
			filtered = append(filtered, c)
		}
	}
	return cycleSumConsumption(filtered)
}

// billingPeriodCount returns the number of actual billing periods.
func billingPeriodCount(cycles []*store.ResetCycle) int {
	return len(groupBillingPeriods(cycles))
}

// billingPeriodAvg returns avg consumption per actual billing period.
func billingPeriodAvg(cycles []*store.ResetCycle) float64 {
	periods := groupBillingPeriods(cycles)
	if len(periods) == 0 {
		return 0
	}
	var total float64
	for _, p := range periods {
		total += p.maxPeak
	}
	return total / float64(len(periods))
}

// billingPeriodPeak returns the highest consumption in any single billing period.
func billingPeriodPeak(cycles []*store.ResetCycle) float64 {
	var peak float64
	for _, p := range groupBillingPeriods(cycles) {
		if p.maxPeak > peak {
			peak = p.maxPeak
		}
	}
	return peak
}

// anthropicBillingPeriod represents an actual Anthropic billing period
// (many mini-cycles from renewsAt jitter merged into one real period).
type anthropicBillingPeriod struct {
	start   time.Time
	maxPeak float64 // highest PeakUtilization across mini-cycles in this period
}

// groupAnthropicBillingPeriods merges micro-cycles caused by renewsAt jitter
// into actual billing periods. A real reset is detected when PeakUtilization
// drops by >50% (utilization went back to ~0). Cycles expected sorted DESC.
func groupAnthropicBillingPeriods(cycles []*store.AnthropicResetCycle) []anthropicBillingPeriod {
	if len(cycles) == 0 {
		return nil
	}

	// Process in chronological order (oldest first)
	last := len(cycles) - 1
	current := anthropicBillingPeriod{
		start:   cycles[last].CycleStart,
		maxPeak: cycles[last].PeakUtilization,
	}

	var periods []anthropicBillingPeriod
	for i := last - 1; i >= 0; i-- {
		c := cycles[i]
		if current.maxPeak > 5 && c.PeakUtilization < current.maxPeak*0.5 {
			// Peak dropped significantly - this is a real reset
			periods = append(periods, current)
			current = anthropicBillingPeriod{
				start:   c.CycleStart,
				maxPeak: c.PeakUtilization,
			}
		} else if c.PeakUtilization > current.maxPeak {
			current.maxPeak = c.PeakUtilization
		}
	}
	periods = append(periods, current)
	return periods
}

// anthropicBillingPeriodCount returns the number of real billing periods.
func anthropicBillingPeriodCount(cycles []*store.AnthropicResetCycle) int {
	return len(groupAnthropicBillingPeriods(cycles))
}

// anthropicBillingPeriodAvg returns the avg peak utilization per real billing period.
func anthropicBillingPeriodAvg(cycles []*store.AnthropicResetCycle) float64 {
	periods := groupAnthropicBillingPeriods(cycles)
	if len(periods) == 0 {
		return 0
	}
	var total float64
	for _, p := range periods {
		total += p.maxPeak
	}
	return total / float64(len(periods))
}

func compactNum(v float64) string {
	if v >= 1000000000 {
		return fmt.Sprintf("%.1fB", v/1000000000)
	}
	if v >= 1000000 {
		return fmt.Sprintf("%.1fM", v/1000000)
	}
	if v >= 1000 {
		return fmt.Sprintf("%.1fK", v/1000)
	}
	return fmt.Sprintf("%.0f", v)
}

// Metrics serves the Prometheus /metrics endpoint. It delegates to the shared
// promhttp handler after refreshing values from the store; the promhttp
// handler owns Content-Type negotiation and error reporting.
func (h *Handler) Metrics(w http.ResponseWriter, r *http.Request) {
	h.metrics.Handler(h.store, h.config.PollInterval).ServeHTTP(w, r)
}

func (h *Handler) GetSettings(w http.ResponseWriter, r *http.Request) {
	tz := ""
	var hiddenInsights []string
	menubarSettings := menubar.DefaultSettings()
	if h.store != nil {
		val, err := h.store.GetSetting("timezone")
		if err != nil {
			h.logger.Error("failed to get timezone setting", "error", err)
		} else {
			tz = val
		}
		hiVal, err := h.store.GetSetting("hidden_insights")
		if err != nil {
			h.logger.Error("failed to get hidden_insights setting", "error", err)
		} else if hiVal != "" {
			_ = json.Unmarshal([]byte(hiVal), &hiddenInsights)
		}
		if settings, err := h.store.GetMenubarSettings(); err != nil {
			h.logger.Error("failed to get menubar settings", "error", err)
		} else if settings != nil {
			menubarSettings = settings
		}
	}
	if hiddenInsights == nil {
		hiddenInsights = []string{}
	}

	// OAuth auto-refresh: default true when unset
	autoRefreshTokens := true
	if h.store != nil {
		autoRefreshTokens = h.store.AutoRefreshTokensEnabled()
	}

	result := map[string]interface{}{
		"timezone":            tz,
		"hidden_insights":     hiddenInsights,
		"menubar":             menubarSettings,
		"auto_refresh_tokens": autoRefreshTokens,
	}

	// SMTP settings (never return the actual password)
	if h.store != nil {
		smtpJSON, _ := h.store.GetSetting("smtp")
		if smtpJSON != "" {
			var smtp map[string]interface{}
			if json.Unmarshal([]byte(smtpJSON), &smtp) == nil {
				// Mask the password - only indicate whether one is set
				if _, ok := smtp["password"]; ok {
					pwd, _ := smtp["password"].(string)
					smtp["password"] = ""
					smtp["password_set"] = pwd != ""
				}
				result["smtp"] = smtp
			}
		}

		// Notification settings
		notifJSON, _ := h.store.GetSetting("notifications")
		if notifJSON != "" {
			var notif map[string]interface{}
			if json.Unmarshal([]byte(notifJSON), &notif) == nil {
				result["notifications"] = notif
			}
		}

		// Webhook settings (never return the actual bearer token)
		webhookJSON, _ := h.store.GetSetting("webhook")
		if webhookJSON != "" {
			var wh map[string]interface{}
			if json.Unmarshal([]byte(webhookJSON), &wh) == nil {
				token, _ := wh["bearer_token"].(string)
				wh["bearer_token"] = ""
				wh["bearer_token_set"] = token != ""
				result["webhook"] = wh
			}
		}

		// Provider visibility settings
		visJSON, _ := h.store.GetSetting("provider_visibility")
		if visJSON != "" {
			var vis map[string]interface{}
			if json.Unmarshal([]byte(visJSON), &vis) == nil {
				result["provider_visibility"] = vis
			}
		}

		// Dashboard tab order + custom labels
		if order := h.loadDashboardProvidersOrder(); len(order) > 0 {
			result["dashboard_providers_order"] = order
		} else {
			result["dashboard_providers_order"] = []string{}
		}
		result["dashboard_provider_labels"] = h.loadDashboardProviderLabels()

		toolsVisJSON, _ := h.store.GetSetting("api_integrations_visibility")
		if toolsVisJSON != "" {
			var toolsVis map[string]bool
			if json.Unmarshal([]byte(toolsVisJSON), &toolsVis) == nil {
				result["api_integrations_visibility"] = toolsVis
			}
		}

		// .env values for provider toggles the dashboard can also set. A
		// toggle with nothing saved follows .env, so the settings dialog must
		// show the .env state, or saving any other field would switch it off.
		if h.config != nil {
			h.config.ReadLock()
			anthropicAutoStart := h.config.AnthropicAutoStart5h
			codexAutoStart5h, codexAutoStart7d := h.config.CodexAutoStart5h, h.config.CodexAutoStart7d
			h.config.ReadUnlock()
			result["provider_env_defaults"] = map[string]interface{}{
				"anthropic": map[string]string{"auto_start_5h": onOff(anthropicAutoStart)},
				"codex": map[string]string{
					"auto_start_5h": onOff(codexAutoStart5h),
					"auto_start_7d": onOff(codexAutoStart7d),
				},
			}
		}

		// Provider-specific settings (overrides .env)
		provJSON, _ := h.store.GetSetting("provider_settings")
		if provJSON != "" {
			var prov map[string]interface{}
			if json.Unmarshal([]byte(provJSON), &prov) == nil {
				// Strip sensitive fields (API keys, tokens) before sending to client
				stripProviderSecrets(prov)
				result["provider_settings"] = prov
			}
		}
	}

	respondJSON(w, http.StatusOK, result)
}

// onOff renders a boolean as the "on"/"off" values provider toggles use.
func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// emailRegex validates email addresses.
var emailRegex = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)

// UpdateSettings updates settings from JSON body (partial updates supported).
func (h *Handler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	// Every settings write can reshape cached dashboard answers (hidden
	// insights are filtered server-side, timezone and toggles format them),
	// so drop them however this request ends.
	defer h.responses.invalidateAll()
	if r.Method != http.MethodPut {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Limit request body size to 64KB
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		// Check if error is due to MaxBytesReader limit exceeded
		if err.Error() == "http: request body too large" {
			respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		respondError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	result := map[string]interface{}{}

	// Handle timezone
	if raw, ok := body["timezone"]; ok {
		var tz string
		if err := json.Unmarshal(raw, &tz); err != nil {
			respondError(w, http.StatusBadRequest, "invalid timezone value")
			return
		}
		if tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid timezone: %s", tz))
				return
			}
		}
		if err := h.store.SetSetting("timezone", tz); err != nil {
			h.logger.Error("failed to save timezone setting", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save setting")
			return
		}
		result["timezone"] = tz
	}

	// Handle auto_refresh_tokens (OAuth refresh of coding-harness credentials)
	if raw, ok := body["auto_refresh_tokens"]; ok {
		var enabled bool
		if err := json.Unmarshal(raw, &enabled); err != nil {
			respondError(w, http.StatusBadRequest, "invalid auto_refresh_tokens value")
			return
		}
		val := "true"
		if !enabled {
			val = "false"
		}
		if err := h.store.SetSetting(store.SettingAutoRefreshTokens, val); err != nil {
			h.logger.Error("failed to save auto_refresh_tokens setting", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save setting")
			return
		}
		result["auto_refresh_tokens"] = enabled
	}

	// Handle hidden_insights
	if raw, ok := body["hidden_insights"]; ok {
		var keys []string
		if err := json.Unmarshal(raw, &keys); err != nil {
			respondError(w, http.StatusBadRequest, "invalid hidden_insights value")
			return
		}
		if keys == nil {
			keys = []string{}
		}
		hiddenJSON, _ := json.Marshal(keys)
		if err := h.store.SetSetting("hidden_insights", string(hiddenJSON)); err != nil {
			h.logger.Error("failed to save hidden_insights setting", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save setting")
			return
		}
		result["hidden_insights"] = keys
	}

	// Handle SMTP settings
	if raw, ok := body["smtp"]; ok {
		var smtp struct {
			Host        string `json:"host"`
			Port        int    `json:"port"`
			Protocol    string `json:"protocol"`
			Username    string `json:"username"`
			Password    string `json:"password"`
			FromAddress string `json:"from_address"`
			FromName    string `json:"from_name"`
			To          string `json:"to"`
		}
		if err := json.Unmarshal(raw, &smtp); err != nil {
			respondError(w, http.StatusBadRequest, "invalid smtp value")
			return
		}
		// Validate
		if smtp.Port < 0 || smtp.Port > 65535 {
			respondError(w, http.StatusBadRequest, "SMTP port must be between 1 and 65535")
			return
		}
		validProtocols := map[string]bool{"auto": true, "tls": true, "starttls": true, "none": true, "": true}
		if !validProtocols[smtp.Protocol] {
			respondError(w, http.StatusBadRequest, "SMTP protocol must be auto, tls, starttls, or none")
			return
		}
		if smtp.FromAddress != "" && !emailRegex.MatchString(smtp.FromAddress) {
			respondError(w, http.StatusBadRequest, "invalid from address")
			return
		}
		if smtp.To != "" {
			for _, addr := range strings.Split(smtp.To, ",") {
				addr = strings.TrimSpace(addr)
				if addr != "" && !emailRegex.MatchString(addr) {
					respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid recipient address: %s", addr))
					return
				}
			}
		}

		// A blank password keeps the stored value byte for byte. The dashboard
		// never receives the password, so every save that does not retype it
		// arrives blank. The stored value is already ciphertext (bare
		// notify.Encrypt output, with no "enc:" prefix), so it must not be
		// encrypted again: each extra layer reached the mail server as the
		// password ("500 5.5.2 Line too long").
		if smtp.Password == "" {
			existingJSON, _ := h.store.GetSetting("smtp")
			if existingJSON != "" {
				var existing map[string]interface{}
				if json.Unmarshal([]byte(existingJSON), &existing) == nil {
					if pwd, ok := existing["password"].(string); ok {
						smtp.Password = pwd
					}
				}
			}
		} else {
			// A typed password is always plaintext: encrypt it exactly once.
			encryptionKey := DeriveEncryptionKey(h.sessions.passwordHash, nil)
			encryptedPass, err := notify.Encrypt(smtp.Password, encryptionKey)
			if err != nil {
				h.logger.Error("failed to encrypt SMTP password", "error", err)
				respondError(w, http.StatusInternalServerError, "failed to encrypt SMTP password")
				return
			}
			smtp.Password = encryptedPass
		}

		smtpJSON, _ := json.Marshal(smtp)
		if err := h.store.SetSetting("smtp", string(smtpJSON)); err != nil {
			h.logger.Error("failed to save SMTP settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save SMTP settings")
			return
		}
		result["smtp"] = "saved"

		// Reconfigure SMTP mailer with new settings
		if h.notifier != nil {
			if err := h.notifier.ConfigureSMTP(); err != nil {
				h.logger.Error("failed to reconfigure SMTP after settings update", "error", err)
			}
		}
	}

	// Handle notification settings
	if raw, ok := body["notifications"]; ok {
		var notif struct {
			WarningThreshold        float64 `json:"warning_threshold"`
			CriticalThreshold       float64 `json:"critical_threshold"`
			NotifyWarning           bool    `json:"notify_warning"`
			NotifyCritical          bool    `json:"notify_critical"`
			NotifyReset             bool    `json:"notify_reset"`
			NotifyAuthError         bool    `json:"notify_auth_error"`
			NotifyResetCreditExpiry *bool   `json:"notify_reset_credit_expiry"`
			NotifyRepeat            bool    `json:"notify_repeat"`
			CooldownMinutes         int     `json:"cooldown_minutes"`
			// Channels is a pointer so an omitted value keeps the stored
			// selection instead of silently resetting every channel to off.
			Channels  *notify.NotificationChannels `json:"channels,omitempty"`
			Overrides []struct {
				QuotaKey       string  `json:"quota_key"`
				Provider       string  `json:"provider"`
				Warning        float64 `json:"warning"`
				Critical       float64 `json:"critical"`
				IsAbsolute     bool    `json:"is_absolute"`
				DisableReset   bool    `json:"disable_reset"`
				DisableWarning bool    `json:"disable_warning"`
				DisableCrit    bool    `json:"disable_critical"`
			} `json:"overrides"`
		}
		if err := json.Unmarshal(raw, &notif); err != nil {
			respondError(w, http.StatusBadRequest, "invalid notifications value")
			return
		}
		// Validate thresholds
		if notif.WarningThreshold < 0 || notif.WarningThreshold > 100 {
			respondError(w, http.StatusBadRequest, "warning threshold must be between 0 and 100")
			return
		}
		if notif.CriticalThreshold < 0 || notif.CriticalThreshold > 100 {
			respondError(w, http.StatusBadRequest, "critical threshold must be between 0 and 100")
			return
		}
		if notif.WarningThreshold >= notif.CriticalThreshold {
			respondError(w, http.StatusBadRequest, "warning threshold must be less than critical threshold")
			return
		}
		if notif.CooldownMinutes < 1 {
			notif.CooldownMinutes = 1
		}
		// Validate per-quota overrides
		for _, o := range notif.Overrides {
			if o.IsAbsolute {
				if o.Warning < 0 || o.Critical < 0 {
					respondError(w, http.StatusBadRequest, "absolute threshold values must be >= 0")
					return
				}
			} else {
				if o.Warning < 0 || o.Warning > 100 || o.Critical < 0 || o.Critical > 100 {
					respondError(w, http.StatusBadRequest, "percentage threshold values must be between 0 and 100")
					return
				}
			}
		}

		// Preserve the stored channel selection and the reset-credit toggle
		// when the client omits them. The reset-credit warning defaults on when
		// it has never been saved.
		if notif.Channels == nil || notif.NotifyResetCreditExpiry == nil {
			if existingJSON, _ := h.store.GetSetting("notifications"); existingJSON != "" {
				var existing struct {
					Channels                *notify.NotificationChannels `json:"channels"`
					NotifyResetCreditExpiry *bool                        `json:"notify_reset_credit_expiry"`
				}
				if json.Unmarshal([]byte(existingJSON), &existing) == nil {
					if notif.Channels == nil {
						notif.Channels = existing.Channels
					}
					if notif.NotifyResetCreditExpiry == nil {
						notif.NotifyResetCreditExpiry = existing.NotifyResetCreditExpiry
					}
				}
			}
		}

		notifJSON, _ := json.Marshal(notif)
		if err := h.store.SetSetting("notifications", string(notifJSON)); err != nil {
			h.logger.Error("failed to save notification settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save notification settings")
			return
		}
		result["notifications"] = "saved"

		// Reload notifier if available
		if h.notifier != nil {
			if err := h.notifier.Reload(); err != nil {
				h.logger.Error("failed to reload notifier after notification update", "error", err)
			}
		}
	}

	// Handle webhook settings. The stored blob is notify.WebhookConfig, the same
	// shape the engine reloads, so there is a single definition to keep in sync.
	if raw, ok := body["webhook"]; ok {
		var wh notify.WebhookConfig
		if err := json.Unmarshal(raw, &wh); err != nil {
			respondError(w, http.StatusBadRequest, "invalid webhook value")
			return
		}

		// An empty URL disables the channel; anything else must be a usable endpoint.
		wh.URL = strings.TrimSpace(wh.URL)
		if wh.URL != "" {
			if err := notify.ValidateWebhookURL(wh.URL); err != nil {
				respondError(w, http.StatusBadRequest, err.Error())
				return
			}
		}

		if err := validateWebhookHeaders(wh.Headers); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}

		if wh.TimeoutSeconds < 0 || wh.TimeoutSeconds > maxWebhookTimeoutSeconds {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("webhook timeout must be between 0 and %d seconds (0 uses the default)", maxWebhookTimeoutSeconds))
			return
		}
		if wh.Retries < 0 || wh.Retries > maxWebhookRetries {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("webhook retries must be between 0 and %d", maxWebhookRetries))
			return
		}

		// A blank token keeps the stored one: the UI never echoes it back.
		if wh.BearerToken == "" {
			if existingJSON, _ := h.store.GetSetting("webhook"); existingJSON != "" {
				var existing map[string]interface{}
				if json.Unmarshal([]byte(existingJSON), &existing) == nil {
					if token, ok := existing["bearer_token"].(string); ok {
						wh.BearerToken = token
					}
				}
			}
		}

		// Encrypt the token at rest, keyed off the admin password hash.
		if wh.BearerToken != "" && !notify.IsEncryptedValue(wh.BearerToken) {
			if h.sessions == nil {
				respondError(w, http.StatusServiceUnavailable, "cannot encrypt webhook token before authentication is configured")
				return
			}
			encryptionKey := DeriveEncryptionKey(h.sessions.passwordHash, nil)
			encrypted, err := notify.EncryptForStorage(wh.BearerToken, encryptionKey)
			if err != nil {
				h.logger.Error("failed to encrypt webhook bearer token", "error", err)
				respondError(w, http.StatusInternalServerError, "failed to encrypt webhook token")
				return
			}
			wh.BearerToken = encrypted
		}

		webhookJSON, _ := json.Marshal(wh)
		if err := h.store.SetSetting("webhook", string(webhookJSON)); err != nil {
			h.logger.Error("failed to save webhook settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save webhook settings")
			return
		}
		result["webhook"] = "saved"

		// Reconfigure the live sender with the new settings
		if h.notifier != nil {
			if err := h.notifier.ConfigureWebhook(); err != nil {
				h.logger.Error("failed to reconfigure webhook after settings update", "error", err)
			}
		}
	}

	// Handle provider visibility
	if raw, ok := body["provider_visibility"]; ok {
		var vis map[string]map[string]bool
		if err := json.Unmarshal(raw, &vis); err != nil {
			respondError(w, http.StatusBadRequest, "invalid provider_visibility value")
			return
		}
		visJSON, _ := json.Marshal(vis)
		if err := h.store.SetSetting("provider_visibility", string(visJSON)); err != nil {
			h.logger.Error("failed to save provider visibility settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save provider visibility settings")
			return
		}
		h.invalidateMenubarSnapshot()
		if h.agentManager != nil {
			for _, p := range providerCatalog() {
				enabled := h.providerPollingEnabled(p.Key, vis)
				if enabled && h.isProviderConfigured(p.Key) {
					if err := h.agentManager.Start(p.Key); err != nil {
						h.logger.Warn("provider start skipped after settings update", "provider", p.Key, "error", err)
					}
				} else {
					h.agentManager.Stop(p.Key)
				}
			}
		}
		result["provider_visibility"] = vis
	}

	// Dashboard tab order (Settings → Providers drag-and-drop)
	if raw, ok := body["dashboard_providers_order"]; ok {
		var order []string
		if err := json.Unmarshal(raw, &order); err != nil {
			respondError(w, http.StatusBadRequest, "invalid dashboard_providers_order value")
			return
		}
		if err := h.saveDashboardProvidersOrder(order); err != nil {
			h.logger.Error("failed to save dashboard provider order", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save dashboard provider order")
			return
		}
		result["dashboard_providers_order"] = h.loadDashboardProvidersOrder()
	}

	// Custom dashboard tab labels
	if raw, ok := body["dashboard_provider_labels"]; ok {
		var labels map[string]string
		if err := json.Unmarshal(raw, &labels); err != nil {
			respondError(w, http.StatusBadRequest, "invalid dashboard_provider_labels value")
			return
		}
		if err := h.saveDashboardProviderLabels(labels); err != nil {
			h.logger.Error("failed to save dashboard provider labels", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save dashboard provider labels")
			return
		}
		result["dashboard_provider_labels"] = h.loadDashboardProviderLabels()
	}

	if raw, ok := body["api_integrations_visibility"]; ok {
		var vis map[string]bool
		if err := json.Unmarshal(raw, &vis); err != nil {
			respondError(w, http.StatusBadRequest, "invalid api_integrations_visibility value")
			return
		}
		if vis == nil {
			vis = map[string]bool{}
		}
		normalized := map[string]bool{
			"dashboard": true,
		}
		if dashboard, exists := vis["dashboard"]; exists {
			normalized["dashboard"] = dashboard
		}
		if err := h.saveAPIIntegrationsVisibility(normalized); err != nil {
			h.logger.Error("failed to save API integrations visibility settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save API integrations visibility settings")
			return
		}
		result["api_integrations_visibility"] = normalized
	}

	// Handle menubar settings
	if raw, ok := body["menubar"]; ok {
		var settings menubar.Settings
		if err := json.Unmarshal(raw, &settings); err != nil {
			respondError(w, http.StatusBadRequest, "invalid menubar value")
			return
		}
		normalized := settings.Normalize()
		normalized.DefaultView = normalizeMenubarView(string(normalized.DefaultView), menubar.ViewStandard)
		if err := h.saveMenubarSettings(normalized); err != nil {
			h.logger.Error("failed to save menubar settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save menubar settings")
			return
		}
		h.triggerMenubarRefresh()
		result["menubar"] = normalized
	}

	// Handle provider-specific settings
	if raw, ok := body["provider_settings"]; ok {
		var provSettings map[string]interface{}
		if err := json.Unmarshal(raw, &provSettings); err != nil {
			respondError(w, http.StatusBadRequest, "invalid provider_settings value")
			return
		}
		// An empty payload changes nothing: do not re-apply settings or touch
		// any agent (the full-reconcile path would otherwise restart every
		// runtime-restartable provider).
		if len(provSettings) == 0 {
			provJSON, _ := h.store.GetSetting("provider_settings")
			existing := map[string]interface{}{}
			if provJSON != "" {
				_ = json.Unmarshal([]byte(provJSON), &existing)
			}
			stripProviderSecrets(existing)
			result["provider_settings"] = existing
			respondJSON(w, http.StatusOK, result)
			return
		}
		// Deep-merge with existing settings: preserve fields not in the update
		// (e.g. sensitive keys omitted from the form when unchanged).
		existing := make(map[string]interface{})
		if existingJSON, _ := h.store.GetSetting("provider_settings"); existingJSON != "" {
			_ = json.Unmarshal([]byte(existingJSON), &existing)
		}
		// Snapshot the stored settings before merging so change detection can
		// compare each incoming value against what was there. The UI sends
		// every non-password field on every save, so presence alone is not a
		// change; only a different value requires a restart.
		storedSettings := cloneProviderSettings(existing)
		clearedFields := applyProviderSettingClearFlags(provSettings)
		for k, v := range provSettings {
			newMap, newOK := v.(map[string]interface{})
			existingMap, existOK := existing[k].(map[string]interface{})
			if newOK && existOK {
				// Merge fields: new values override, missing keys preserved. A
				// blank value that was not explicitly cleared is "unchanged" -
				// the UI always sends plain text fields, so a blank
				// workspace_id/browser_profile must not wipe a stored or .env
				// value. Only an explicit clear writes "" and records a
				// "<field>_cleared" marker so apply knows the empty value is
				// intentional (and a legacy bare "" is not).
				for fk, fv := range newMap {
					if s, ok := fv.(string); ok && s == "" {
						if !clearedFields[k][fk] {
							continue
						}
						setProviderSettingClearMarker(existingMap, fk, true)
						existingMap[fk] = fv
						continue
					}
					setProviderSettingClearMarker(existingMap, fk, false)
					existingMap[fk] = fv
				}
				existing[k] = existingMap
			} else {
				// A provider not yet stored: record clear markers so a cleared
				// field is not mistaken for a legacy blank value on apply.
				if newOK {
					for fk := range clearedFields[k] {
						setProviderSettingClearMarker(newMap, fk, true)
					}
				}
				existing[k] = v
			}
		}
		// Sanitize known enum fields before persisting
		sanitizeProviderSettings(existing)
		merged, _ := json.Marshal(existing)
		if err := h.store.SetSetting("provider_settings", string(merged)); err != nil {
			h.logger.Error("failed to save provider settings", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save provider settings")
			return
		}
		updatedProviders := make([]string, 0, len(provSettings))
		for name := range provSettings {
			updatedProviders = append(updatedProviders, name)
		}
		sort.Strings(updatedProviders)
		h.logger.Info("Provider settings updated", "providers", updatedProviders)
		// Keys and enable flags just saved must reach the runtime without a
		// daemon restart: re-apply them to the live config and start, stop or
		// restart the affected provider agents. Only providers whose factory
		// builds a fresh agent (opencode, mistral) are restarted at runtime,
		// and only when a restart-requiring field actually changed value - the
		// UI resends every field, so a no-op or display-only save must not
		// disrupt a healthy agent (nor re-run Mistral's browser cookie import).
		h.reconcileProviderAgents(updatedProviders, providerSettingsNeedRestart(provSettings, storedSettings, clearedFields))
		// Invalidate only after the live config reflects the save. A build
		// that starts in between would otherwise carry the new generation but
		// read the old provider/credential state, and cache it for the whole
		// freshness window.
		h.invalidateMenubarSnapshot()
		// Strip sensitive fields before returning to client
		stripProviderSecrets(existing)
		result["provider_settings"] = existing
	}

	respondJSON(w, http.StatusOK, result)
}

// SMTPTest sends a test email via the configured SMTP settings.
func (h *Handler) SMTPTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Rate limit: 30 second cooldown
	h.smtpTestMu.Lock()
	elapsed := time.Since(h.smtpTestLastSent)
	if elapsed < 30*time.Second {
		h.smtpTestMu.Unlock()
		remaining := int((30*time.Second - elapsed).Seconds())
		respondError(w, http.StatusTooManyRequests, fmt.Sprintf("please wait %d seconds before sending another test", remaining))
		return
	}
	h.smtpTestLastSent = time.Now()
	h.smtpTestMu.Unlock()

	if h.notifier == nil {
		respondError(w, http.StatusServiceUnavailable, "notification engine not configured")
		return
	}

	diag, err := h.notifier.TestSMTPDiag()
	if err != nil {
		h.logger.Error("SMTP test failed", "error", err)
		errorMsg := sanitizeSMTPError(err)
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"success":     false,
			"message":     errorMsg,
			"diagnostics": diag,
		})
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success":     true,
		"message":     "Test email sent successfully",
		"diagnostics": diag,
	})
}

// WebhookTest posts a test payload to the configured webhook endpoint.
func (h *Handler) WebhookTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Rate limit: 10 second cooldown
	h.webhookTestMu.Lock()
	elapsed := time.Since(h.webhookTestLastSent)
	if elapsed < 10*time.Second {
		h.webhookTestMu.Unlock()
		remaining := int((10*time.Second - elapsed).Seconds())
		respondError(w, http.StatusTooManyRequests, fmt.Sprintf("please wait %d seconds before sending another test", remaining))
		return
	}
	h.webhookTestLastSent = time.Now()
	h.webhookTestMu.Unlock()

	if h.notifier == nil {
		respondError(w, http.StatusServiceUnavailable, "notification engine not configured")
		return
	}

	if err := h.notifier.SendTestWebhook(); err != nil {
		h.logger.Error("webhook test failed", "error", err)
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Test webhook delivered successfully",
	})
}

// validateWebhookHeaders rejects malformed or oversized custom header sets at
// save time. net/http refuses non-token header names and control characters in
// values when the request is built, so anything accepted here that it would
// reject later would fail every delivery instead of failing the save.
func validateWebhookHeaders(headers map[string]string) error {
	if len(headers) > maxWebhookHeaders {
		return fmt.Errorf("at most %d custom headers are supported", maxWebhookHeaders)
	}
	for name, value := range headers {
		if name == "" {
			return fmt.Errorf("custom header names cannot be empty")
		}
		if len(name) > maxWebhookHeaderNameLen || len(value) > maxWebhookHeaderValueLen {
			return fmt.Errorf("custom header %q is too long", name)
		}
		if !isHeaderToken(name) {
			return fmt.Errorf("custom header name %q may only contain letters, digits, and !#$%%&'*+-.^_`|~", name)
		}
		if !isHeaderValue(value) {
			return fmt.Errorf("custom header %q contains invalid characters", name)
		}
	}
	return nil
}

// isHeaderToken reports whether s is an RFC 7230 token (a valid header name).
func isHeaderToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// isHeaderValue reports whether s contains only characters net/http accepts in
// a header value: printable ASCII, horizontal tab, and bytes above 0x7F.
func isHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\t' || (c >= 0x20 && c != 0x7f) {
			continue
		}
		return false
	}
	return true
}

// PushVAPIDKey returns the VAPID public key for push subscription.
func (h *Handler) PushVAPIDKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.notifier == nil {
		respondError(w, http.StatusServiceUnavailable, "notification engine not configured")
		return
	}
	key := h.notifier.GetVAPIDPublicKey()
	if key == "" {
		respondError(w, http.StatusServiceUnavailable, "push notifications not configured")
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"public_key": key})
}

// PushSubscribe handles POST (subscribe) and DELETE (unsubscribe) for push notifications.
func (h *Handler) PushSubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		// Limit request body size to 64KB
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var body struct {
			Endpoint string `json:"endpoint"`
			Keys     struct {
				P256dh string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			if err.Error() == "http: request body too large" {
				respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			respondError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if body.Endpoint == "" || body.Keys.P256dh == "" || body.Keys.Auth == "" {
			respondError(w, http.StatusBadRequest, "endpoint, p256dh, and auth are required")
			return
		}
		if err := h.store.SavePushSubscription(body.Endpoint, body.Keys.P256dh, body.Keys.Auth); err != nil {
			h.logger.Error("failed to save push subscription", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save subscription")
			return
		}
		respondJSON(w, http.StatusOK, map[string]string{"status": "subscribed"})
		return
	}

	if r.Method == http.MethodDelete {
		// Limit request body size to 64KB
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var body struct {
			Endpoint string `json:"endpoint"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			if err.Error() == "http: request body too large" {
				respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			respondError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if body.Endpoint == "" {
			respondError(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		if err := h.store.DeletePushSubscription(body.Endpoint); err != nil {
			h.logger.Error("failed to delete push subscription", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to delete subscription")
			return
		}
		respondJSON(w, http.StatusOK, map[string]string{"status": "unsubscribed"})
		return
	}

	respondError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// PushTest sends a test push notification to all subscribed devices.
func (h *Handler) PushTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Rate limit: 30 second cooldown
	h.pushTestMu.Lock()
	elapsed := time.Since(h.pushTestLastSent)
	if elapsed < 30*time.Second {
		h.pushTestMu.Unlock()
		remaining := int((30*time.Second - elapsed).Seconds())
		respondError(w, http.StatusTooManyRequests, fmt.Sprintf("please wait %d seconds before sending another test", remaining))
		return
	}
	h.pushTestLastSent = time.Now()
	h.pushTestMu.Unlock()

	if h.notifier == nil {
		respondError(w, http.StatusServiceUnavailable, "notification engine not configured")
		return
	}

	if err := h.notifier.SendTestPush(); err != nil {
		h.logger.Error("push test failed", "error", err)
		// Return generic error message to prevent information leakage
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"success": false,
			"message": "Push test failed",
		})
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Test push notification sent",
	})
}

// Login handles GET (show form) and POST (authenticate).
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	// If already logged in, redirect to dashboard
	bp := h.getBasePath()
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if h.sessions != nil && h.sessions.ValidateToken(cookie.Value) {
			http.Redirect(w, r, bp+"/", http.StatusFound)
			return
		}
	}

	if r.Method == http.MethodPost {
		h.loginPost(w, r)
		return
	}

	// Use whitelisted error messages to prevent XSS and info leakage
	errorCode := r.URL.Query().Get("error")
	errorMsg := loginErrors[errorCode] // empty string if not in whitelist

	data := map[string]interface{}{
		"Title":    "Login",
		"Error":    errorMsg,
		"Version":  h.version,
		"BasePath": h.getBasePath(),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.loginTmpl.ExecuteTemplate(w, "layout.html", data); err != nil {
		h.logger.Error("failed to render login template", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

func (h *Handler) loginPost(w http.ResponseWriter, r *http.Request) {
	bp := h.getBasePath()
	loginURL := bp + "/login"

	// Check rate limit before processing login attempt
	if h.rateLimiter != nil {
		clientIP := getClientIP(r)
		if h.rateLimiter.IsBlocked(clientIP) {
			w.Header().Set("Retry-After", "300") // 5 minutes in seconds
			http.Redirect(w, r, loginURL+"?error="+LoginErrorRateLimit, http.StatusFound)
			return
		}
	}

	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, loginURL+"?error="+LoginErrorInvalid, http.StatusFound)
		return
	}

	username := r.FormValue("username")
	password := r.FormValue("password")

	if h.sessions == nil {
		http.Redirect(w, r, loginURL+"?error="+LoginErrorRequired, http.StatusFound)
		return
	}

	token, ok := h.sessions.Authenticate(username, password)
	if !ok {
		// Record failed attempt for rate limiting
		if h.rateLimiter != nil {
			clientIP := getClientIP(r)
			if h.rateLimiter.RecordFailure(clientIP) {
				// IP is now blocked
				w.Header().Set("Retry-After", "300")
			}
		}
		http.Redirect(w, r, loginURL+"?error="+LoginErrorInvalid, http.StatusFound)
		return
	}

	// Clear rate limit on successful login
	if h.rateLimiter != nil {
		clientIP := getClientIP(r)
		h.rateLimiter.Clear(clientIP)
	}

	// Cookie path must cover the base path for subdirectory hosting
	cookiePath := "/"
	if bp != "" {
		cookiePath = bp + "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     cookiePath,
		MaxAge:   sessionMaxAge,
		Expires:  time.Now().Add(time.Duration(sessionMaxAge) * time.Second),
		HttpOnly: true,
		Secure:   h.config.SecureCookies || (h.config.Host != "" && h.config.Host != "0.0.0.0" && h.config.Host != "127.0.0.1"),
		SameSite: http.SameSiteStrictMode,
	})

	http.Redirect(w, r, bp+"/", http.StatusFound)
}

// Logout clears the session and redirects to login.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	bp := h.getBasePath()
	if cookie, err := r.Cookie(sessionCookieName); err == nil && h.sessions != nil {
		h.sessions.Invalidate(cookie.Value)
	}
	cookiePath := "/"
	if bp != "" {
		cookiePath = bp + "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:   sessionCookieName,
		Value:  "",
		Path:   cookiePath,
		MaxAge: -1,
	})
	http.Redirect(w, r, bp+"/login", http.StatusFound)
}

// ChangePassword handles password change requests.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if h.sessions == nil || h.store == nil {
		respondError(w, http.StatusInternalServerError, "auth not configured")
		return
	}

	// Limit request body size to 64KB
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if err.Error() == "http: request body too large" {
			respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.CurrentPassword == "" || req.NewPassword == "" {
		respondError(w, http.StatusBadRequest, "current and new passwords are required")
		return
	}

	if len(req.NewPassword) < 6 {
		respondError(w, http.StatusBadRequest, "new password must be at least 6 characters")
		return
	}

	// Verify current password and get old hash for re-encryption
	oldHash := h.sessions.passwordHash
	_, ok := h.sessions.Authenticate(h.sessions.username, req.CurrentPassword)
	if !ok {
		respondError(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}

	// Hash and store new password
	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		h.logger.Error("failed to hash new password", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to process new password")
		return
	}
	if err := h.store.UpsertUser(h.sessions.username, newHash); err != nil {
		h.logger.Error("failed to update password in database", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save new password")
		return
	}

	// Update in-memory hash
	h.sessions.UpdatePassword(newHash)

	// Re-encrypt all encrypted data with new password key
	reEncryptErrors := ReEncryptAllData(h.store, oldHash, newHash)
	if len(reEncryptErrors) > 0 {
		h.logger.Warn("some data could not be re-encrypted during password change", "errors", reEncryptErrors)
		// Continue anyway - data might need manual re-entry or was already encrypted with new key
	}

	// Keep the running notifier on the new key so secrets saved before the next
	// restart (which are encrypted with the new hash) can still be read back.
	if h.notifier != nil {
		h.notifier.SetEncryptionKey(DeriveEncryptionKey(newHash, nil))
	}

	// Invalidate all sessions (force re-login)
	h.sessions.InvalidateAll()

	respondJSON(w, http.StatusOK, map[string]string{"message": "password updated successfully"})
}

// CheckUpdate checks for available updates (GET /api/update/check).
func (h *Handler) CheckUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.updater == nil {
		respondError(w, http.StatusServiceUnavailable, "updater not configured")
		return
	}
	info, err := h.updater.Check()
	if err != nil {
		h.logger.Error("update check failed", "error", err)
		respondError(w, http.StatusInternalServerError, "update check failed")
		return
	}
	respondJSON(w, http.StatusOK, info)
}

// ApplyUpdate downloads and applies an update (POST /api/update/apply).
func (h *Handler) ApplyUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.updater == nil {
		respondError(w, http.StatusServiceUnavailable, "updater not configured")
		return
	}
	if err := h.updater.Apply(); err != nil {
		h.logger.Error("update apply failed", "error", err)
		// Return generic error message to prevent information leakage
		respondError(w, http.StatusInternalServerError, "update failed")
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "updated"})

	// Schedule restart after response is flushed
	go func() {
		time.Sleep(1 * time.Second)
		if err := h.updater.Restart(); err != nil {
			h.logger.Error("restart after update failed", "error", err)
		}
	}()
}

// CycleOverview returns cycle overview with cross-quota data at peak moments.
func (h *Handler) CycleOverview(w http.ResponseWriter, r *http.Request) {
	provider, err := h.getProviderFromRequest(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch provider {
	case "both":
		h.cycleOverviewBoth(w, r)
	case "zai":
		h.cycleOverviewZai(w, r)
	case "synthetic":
		h.cycleOverviewSynthetic(w, r)
	case "anthropic":
		h.cycleOverviewAnthropic(w, r)
	case "copilot":
		h.cycleOverviewCopilot(w, r)
	case "codex":
		h.cycleOverviewCodex(w, r)
	case "antigravity":
		h.cycleOverviewAntigravity(w, r)
	case "minimax":
		h.cycleOverviewMiniMax(w, r)
	case "openrouter":
		h.cycleOverviewOpenRouter(w, r)
	case "moonshot":
		h.cycleOverviewMoonshot(w, r)
	case "deepseek":
		h.cycleOverviewDeepSeek(w, r)
	case "gemini":
		h.cycleOverviewGemini(w, r)
	case "cursor":
		h.cycleOverviewCursor(w, r)
	case "grok":
		h.cycleOverviewGrok(w, r)
	case "kimi":
		h.cycleOverviewKimi(w, r)
	case "mistral":
		h.cycleOverviewMistral(w, r)
		return
	case "opencode":
		h.cycleOverviewOpenCode(w, r)
	case "ollama":
		h.cycleOverviewOllama(w, r)
	case "muse":
		h.cycleOverviewMuse(w, r)
	case "commandcode":
		h.cycleOverviewCommandCode(w, r)
	case "alibaba":
		h.cycleOverviewAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

// parseCycleOverviewLimit parses the limit query param, defaulting to 50.
// Caps at 500 to prevent unbounded queries.
func parseCycleOverviewLimit(r *http.Request) int {
	const maxLimit = 500
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 {
			if n > maxLimit {
				return maxLimit
			}
			return n
		}
	}
	return 50
}

// cycleOverviewSynthetic returns Synthetic cycle overview with cross-quota data.
func (h *Handler) cycleOverviewSynthetic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	groupBy := r.URL.Query().Get("groupBy")
	if groupBy == "" {
		groupBy = "subscription"
	}

	limit := parseCycleOverviewLimit(r)
	rows, err := h.store.QuerySyntheticCycleOverview(groupBy, limit)
	if err != nil {
		h.logger.Error("failed to query synthetic cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}

	quotaNames := []string{"subscription", "search", "toolcall"}
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "synthetic",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

// cycleOverviewZai returns Z.ai cycle overview with cross-quota data.
func (h *Handler) cycleOverviewZai(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	groupBy := r.URL.Query().Get("groupBy")
	if groupBy == "" {
		groupBy = "tokens"
	}

	limit := parseCycleOverviewLimit(r)
	rows, err := h.store.QueryZaiCycleOverview(groupBy, limit)
	if err != nil {
		h.logger.Error("failed to query Z.ai cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}

	quotaNames := []string{"tokens", "time"}
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "zai",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

// cycleOverviewAnthropic returns Anthropic cycle overview with cross-quota data.
func (h *Handler) cycleOverviewAnthropic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	groupBy := r.URL.Query().Get("groupBy")
	if groupBy == "" {
		groupBy = "five_hour"
	}

	limit := parseCycleOverviewLimit(r)
	rows, err := h.store.QueryAnthropicCycleOverviewForAccount(h.anthropicRequestAccount(r), groupBy, limit)
	if err != nil {
		h.logger.Error("failed to query Anthropic cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}

	// Determine quota names from first row with cross-quota data, or default
	quotaNames := []string{}
	for _, row := range rows {
		if len(row.CrossQuotas) > 0 {
			for _, cq := range row.CrossQuotas {
				quotaNames = append(quotaNames, cq.Name)
			}
			break
		}
	}
	if len(quotaNames) == 0 {
		// Fallback defaults
		quotaNames = []string{"five_hour", "seven_day", "seven_day_sonnet"}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "anthropic",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

// cycleOverviewBoth returns combined cycle overview from all configured providers.
func (h *Handler) cycleOverviewBoth(w http.ResponseWriter, r *http.Request) {
	response := map[string]interface{}{}
	if h.store == nil {
		respondJSON(w, http.StatusOK, response)
		return
	}

	limit := parseCycleOverviewLimit(r)

	if h.config.HasProvider("synthetic") {
		groupBy := r.URL.Query().Get("groupBy")
		if groupBy == "" {
			groupBy = "subscription"
		}
		if rows, err := h.store.QuerySyntheticCycleOverview(groupBy, limit); err == nil {
			response["synthetic"] = map[string]interface{}{
				"groupBy":    groupBy,
				"provider":   "synthetic",
				"quotaNames": []string{"subscription", "search", "toolcall"},
				"cycles":     cycleOverviewRowsToJSON(rows),
			}
		}
	}

	if h.config.HasProvider("zai") {
		groupBy := r.URL.Query().Get("zaiGroupBy")
		if groupBy == "" {
			groupBy = "tokens"
		}
		if rows, err := h.store.QueryZaiCycleOverview(groupBy, limit); err == nil {
			response["zai"] = map[string]interface{}{
				"groupBy":    groupBy,
				"provider":   "zai",
				"quotaNames": []string{"tokens", "time"},
				"cycles":     cycleOverviewRowsToJSON(rows),
			}
		}
	}

	if h.config.HasProvider("anthropic") {
		groupBy := r.URL.Query().Get("anthropicGroupBy")
		if groupBy == "" {
			groupBy = "five_hour"
		}
		if rows, err := h.store.QueryAnthropicCycleOverview(groupBy, limit); err == nil {
			quotaNames := []string{}
			for _, row := range rows {
				if len(row.CrossQuotas) > 0 {
					for _, cq := range row.CrossQuotas {
						quotaNames = append(quotaNames, cq.Name)
					}
					break
				}
			}
			if len(quotaNames) == 0 {
				quotaNames = []string{"five_hour", "seven_day", "seven_day_sonnet"}
			}
			response["anthropic"] = map[string]interface{}{
				"groupBy":    groupBy,
				"provider":   "anthropic",
				"quotaNames": quotaNames,
				"cycles":     cycleOverviewRowsToJSON(rows),
			}
		}
	}

	if h.config.HasProvider("copilot") {
		groupBy := r.URL.Query().Get("copilotGroupBy")
		if groupBy == "" {
			groupBy = "premium_interactions"
		}
		if rows, err := h.store.QueryCopilotCycleOverview(groupBy, limit); err == nil {
			quotaNames := []string{}
			for _, row := range rows {
				if len(row.CrossQuotas) > 0 {
					for _, cq := range row.CrossQuotas {
						quotaNames = append(quotaNames, cq.Name)
					}
					break
				}
			}
			if len(quotaNames) == 0 {
				quotaNames = []string{"premium_interactions", "chat", "completions"}
			}
			response["copilot"] = map[string]interface{}{
				"groupBy":    groupBy,
				"provider":   "copilot",
				"quotaNames": quotaNames,
				"cycles":     cycleOverviewRowsToJSON(rows),
			}
		}
	}

	if h.config.HasProvider("codex") {
		groupBy := r.URL.Query().Get("codexGroupBy")
		if groupBy == "" {
			groupBy = r.URL.Query().Get("groupBy")
		}
		if groupBy == "" {
			groupBy = "five_hour"
		}
		if rows, err := h.store.QueryCodexCycleOverview(DefaultCodexAccountID, groupBy, limit); err == nil {
			quotaNames := []string{}
			for _, row := range rows {
				if len(row.CrossQuotas) > 0 {
					for _, cq := range row.CrossQuotas {
						quotaNames = append(quotaNames, cq.Name)
					}
					break
				}
			}
			if len(quotaNames) == 0 {
				quotaNames = []string{"five_hour", "seven_day", "code_review"}
			}
			response["codex"] = map[string]interface{}{
				"groupBy":    groupBy,
				"provider":   "codex",
				"quotaNames": quotaNames,
				"cycles":     cycleOverviewRowsToJSON(rows),
			}
		}
	}

	if h.config.HasProvider("openrouter") {
		quotaType := "credits"
		var orCycles []map[string]interface{}
		if active, err := h.store.QueryActiveOpenRouterCycle(quotaType); err == nil && active != nil {
			orCycles = append(orCycles, openrouterCycleToMap(active))
		}
		if history, err := h.store.QueryOpenRouterCycleHistory(quotaType, 50); err == nil {
			for _, c := range history {
				orCycles = append(orCycles, openrouterCycleToMap(c))
			}
		}
		response["openrouter"] = map[string]interface{}{
			"groupBy":    quotaType,
			"provider":   "openrouter",
			"quotaNames": []string{"credits"},
			"cycles":     orCycles,
		}
	}

	if h.config.HasProvider("moonshot") {
		response["moonshot"] = h.moonshotCycleOverview()
	}

	if h.config.HasProvider("deepseek") {
		response["deepseek"] = h.deepseekCycleOverview(h.deepseekCurrency(""))
	}

	if h.config.HasProvider("gemini") {
		response["gemini"] = map[string]interface{}{
			"groupBy":    "",
			"provider":   "gemini",
			"quotaNames": []string{},
			"cycles":     []interface{}{},
		}
	}

	respondJSON(w, http.StatusOK, response)
}

// cycleOverviewRowsToJSON converts CycleOverviewRow slices to JSON-friendly maps.
func cycleOverviewRowsToJSON(rows []store.CycleOverviewRow) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		entry := map[string]interface{}{
			"cycleId":    row.CycleID,
			"quotaType":  row.QuotaType,
			"cycleStart": row.CycleStart.Format(time.RFC3339),
			"peakValue":  row.PeakValue,
			"totalDelta": row.TotalDelta,
			"peakTime":   row.PeakTime.Format(time.RFC3339),
		}
		if row.ResetsAt != nil {
			entry["resetsAt"] = row.ResetsAt.Format(time.RFC3339)
		}
		if row.CycleEnd != nil {
			entry["cycleEnd"] = row.CycleEnd.Format(time.RFC3339)
		} else {
			entry["cycleEnd"] = nil
		}

		crossQuotas := make([]map[string]interface{}, 0, len(row.CrossQuotas))
		for _, cq := range row.CrossQuotas {
			crossQuotas = append(crossQuotas, map[string]interface{}{
				"name":         cq.Name,
				"value":        cq.Value,
				"limit":        cq.Limit,
				"percent":      cq.Percent,
				"startPercent": cq.StartPercent,
				"delta":        cq.Delta,
			})
		}
		entry["crossQuotas"] = crossQuotas
		result = append(result, entry)
	}
	return result
}

// ── Copilot Handlers ──

// currentCopilot returns current Copilot quota status.
func (h *Handler) currentCopilot(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildCopilotCurrent())
}

// buildCopilotCurrent builds the Copilot current quota response map.
func (h *Handler) buildCopilotCurrent() map[string]interface{} {
	response, _, _ := h.buildCopilotCurrentOK()
	return response
}

// buildCopilotCurrentOK is buildCopilotCurrent with an explicit storage outcome.
// readOK is false only when the store read itself failed.
func (h *Handler) buildCopilotCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt": now.Format(time.RFC3339),
		"quotas":     []interface{}{},
	}

	if h.store == nil {
		return response, true, false
	}

	latest, err := h.store.QueryLatestCopilot()
	if err != nil {
		h.logger.Error("failed to query latest Copilot snapshot", "error", err)
		return response, false, false
	}

	if latest == nil {
		return response, true, false
	}

	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
	if latest.CopilotPlan != "" {
		response["copilotPlan"] = latest.CopilotPlan
	}

	var quotas []map[string]interface{}
	for _, q := range latest.Quotas {
		usagePercent := 0.0
		if q.Entitlement > 0 {
			usagePercent = float64(q.Entitlement-q.Remaining) / float64(q.Entitlement) * 100
		}
		qMap := map[string]interface{}{
			"name":             q.Name,
			"displayName":      api.CopilotDisplayName(q.Name),
			"entitlement":      q.Entitlement,
			"remaining":        q.Remaining,
			"percentRemaining": q.PercentRemaining,
			"usagePercent":     usagePercent,
			"unlimited":        q.Unlimited,
			"status":           copilotUsageStatus(usagePercent, q.Unlimited),
		}
		if latest.ResetDate != nil {
			timeUntilReset := time.Until(*latest.ResetDate)
			qMap["resetDate"] = latest.ResetDate.Format(time.RFC3339)
			qMap["timeUntilReset"] = formatDuration(timeUntilReset)
			qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}
		// Enrich with tracker data
		if h.copilotTracker != nil {
			if summary, err := h.copilotTracker.UsageSummary(q.Name); err == nil && summary != nil {
				qMap["currentRate"] = summary.CurrentRate
				qMap["projectedUsage"] = summary.ProjectedUsage
			}
		}
		quotas = append(quotas, qMap)
	}
	response["quotas"] = quotas
	applyDisplayModeToResponse(response, h.getDisplayMode("copilot"))
	return response, true, true
}

// copilotUsageStatus returns a status string based on usage percentage.
func copilotUsageStatus(usagePercent float64, unlimited bool) string {
	if unlimited {
		return "healthy"
	}
	switch {
	case usagePercent >= 95:
		return "critical"
	case usagePercent >= 80:
		return "danger"
	case usagePercent >= 50:
		return "warning"
	default:
		return "healthy"
	}
}

// historyCopilot returns Copilot usage history.
func (h *Handler) historyCopilot(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	start := now.Add(-duration)
	snapshots, err := h.store.QueryCopilotRangeSampled(start, now)
	if err != nil {
		h.logger.Error("failed to query Copilot history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}
	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snap := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{
			"capturedAt": snap.CapturedAt.Format(time.RFC3339),
		}
		for _, q := range snap.Quotas {
			if q.Entitlement > 0 {
				entry[q.Name] = float64(q.Entitlement-q.Remaining) / float64(q.Entitlement) * 100
			}
		}
		response = append(response, entry)
	}
	respondJSON(w, http.StatusOK, response)
}

// cyclesCopilot returns per-minute Copilot snapshot data as cycle-shaped rows.
func (h *Handler) cyclesCopilot(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	quotaName := r.URL.Query().Get("type")
	if quotaName == "" {
		quotaName = "premium_interactions"
	}

	rangeDur := parseInsightsRange(r.URL.Query().Get("range"))
	since := time.Now().UTC().Add(-rangeDur)

	points, err := h.store.QueryCopilotUsageSeries(quotaName, since)
	if err != nil {
		h.logger.Error("failed to query Copilot usage series", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	response := make([]map[string]interface{}, 0, len(points))
	for i, pt := range points {
		usagePercent := 0.0
		if pt.Entitlement > 0 {
			usagePercent = float64(pt.Entitlement-pt.Remaining) / float64(pt.Entitlement) * 100
		}
		var delta float64
		if i > 0 {
			prevPercent := 0.0
			if points[i-1].Entitlement > 0 {
				prevPercent = float64(points[i-1].Entitlement-points[i-1].Remaining) / float64(points[i-1].Entitlement) * 100
			}
			d := usagePercent - prevPercent
			if d > 0 {
				delta = d
			}
		}
		var cycleEnd interface{}
		if i < len(points)-1 {
			cycleEnd = points[i+1].CapturedAt.Format(time.RFC3339)
		}
		response = append(response, map[string]interface{}{
			"id":              i + 1,
			"quotaName":       quotaName,
			"cycleStart":      pt.CapturedAt.Format(time.RFC3339),
			"cycleEnd":        cycleEnd,
			"peakUtilization": usagePercent,
			"totalDelta":      delta,
		})
	}

	// Reverse to DESC order (newest first)
	for i, j := 0, len(response)-1; i < j; i, j = i+1, j-1 {
		response[i], response[j] = response[j], response[i]
	}

	respondJSON(w, http.StatusOK, response)
}

// copilotCycleToMap converts a CopilotResetCycle to a JSON-friendly map.
func copilotCycleToMap(cycle *store.CopilotResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":         cycle.ID,
		"quotaName":  cycle.QuotaName,
		"cycleStart": cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":   nil,
		"peakUsed":   cycle.PeakUsed,
		"totalDelta": cycle.TotalDelta,
	}
	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}
	if cycle.ResetDate != nil {
		result["resetDate"] = cycle.ResetDate.Format(time.RFC3339)
	}
	return result
}

// summaryCopilot returns Copilot usage summary.
func (h *Handler) summaryCopilot(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildCopilotSummaryMap())
}

// buildCopilotSummaryMap builds the Copilot summary response.
func (h *Handler) buildCopilotSummaryMap() map[string]interface{} {
	response := map[string]interface{}{}
	if h.copilotTracker != nil && h.store != nil {
		latest, err := h.store.QueryLatestCopilot()
		if err == nil && latest != nil {
			for _, q := range latest.Quotas {
				if summary, err := h.copilotTracker.UsageSummary(q.Name); err == nil && summary != nil {
					response[q.Name] = buildCopilotSummaryResponse(summary)
				}
			}
		}
	}
	return response
}

// buildCopilotSummaryResponse builds a summary response from CopilotTracker data.
func buildCopilotSummaryResponse(summary *tracker.CopilotSummary) map[string]interface{} {
	result := map[string]interface{}{
		"quotaName":        summary.QuotaName,
		"entitlement":      summary.Entitlement,
		"currentUsed":      summary.CurrentUsed,
		"currentRemaining": summary.CurrentRemaining,
		"usagePercent":     summary.UsagePercent,
		"unlimited":        summary.Unlimited,
		"currentRate":      summary.CurrentRate,
		"projectedUsage":   summary.ProjectedUsage,
		"completedCycles":  summary.CompletedCycles,
		"avgPerCycle":      summary.AvgPerCycle,
		"peakCycle":        summary.PeakCycle,
		"totalTracked":     summary.TotalTracked,
		"trackingSince":    nil,
	}
	if summary.ResetDate != nil {
		result["resetDate"] = summary.ResetDate.Format(time.RFC3339)
		result["timeUntilReset"] = formatDuration(summary.TimeUntilReset)
	}
	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}
	return result
}

// insightsCopilot returns Copilot deep analytics.
func (h *Handler) insightsCopilot(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildCopilotInsights(hidden, rangeDur))
}

// buildCopilotInsights builds the Copilot insights response.
func (h *Handler) buildCopilotInsights(hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	if h.store == nil {
		return resp
	}
	latest, err := h.store.QueryLatestCopilot()
	markPartial(&resp.partial, err)
	if err != nil || latest == nil {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info",
			Title: "Getting Started",
			Desc:  "Keep onWatch running to collect Copilot usage data. Insights will appear after a few snapshots.",
		})
		return resp
	}

	// Collect summaries for all quotas
	quotaNames, _ := h.store.QueryAllCopilotQuotaNames()
	summaries := map[string]*tracker.CopilotSummary{}
	if h.copilotTracker != nil {
		for _, name := range quotaNames {
			if s, err := h.copilotTracker.UsageSummary(name); err == nil && s != nil {
				summaries[name] = s
			}
		}
	}

	// ═══ Stats Cards ═══
	for _, q := range latest.Quotas {
		if q.Unlimited {
			resp.Stats = append(resp.Stats, insightStat{
				Value: "∞",
				Label: api.CopilotDisplayName(q.Name),
			})
			continue
		}
		usagePercent := 0.0
		if q.Entitlement > 0 {
			usagePercent = float64(q.Entitlement-q.Remaining) / float64(q.Entitlement) * 100
		}
		resp.Stats = append(resp.Stats, insightStat{
			Value:    fmt.Sprintf("%.0f%%", usagePercent),
			Label:    api.CopilotDisplayName(q.Name),
			Sublabel: fmt.Sprintf("%d / %d used", q.Entitlement-q.Remaining, q.Entitlement),
		})
	}

	// ═══ Deep Insights ═══

	// 1. Burn Rate & Forecast per non-unlimited quota
	for _, q := range latest.Quotas {
		if q.Unlimited || q.Entitlement == 0 {
			continue
		}
		key := fmt.Sprintf("forecast_%s", q.Name)
		if hidden[key] {
			continue
		}
		s := summaries[q.Name]
		usagePercent := float64(q.Entitlement-q.Remaining) / float64(q.Entitlement) * 100

		if s != nil && s.CurrentRate > 0 {
			resp.Insights = append(resp.Insights, insightItem{
				Key: key, Type: "forecast", Severity: copilotInsightSeverity(usagePercent),
				Title:  fmt.Sprintf("%s Burn Rate", api.CopilotDisplayName(q.Name)),
				Metric: fmt.Sprintf("%.1f / hr", s.CurrentRate),
				Desc:   fmt.Sprintf("Currently at %.0f%% usage (%d/%d). At this rate, projected to use %d by reset.", usagePercent, q.Entitlement-q.Remaining, q.Entitlement, s.ProjectedUsage),
			})
		} else {
			resp.Insights = append(resp.Insights, insightItem{
				Key: key, Type: "current", Severity: copilotInsightSeverity(usagePercent),
				Title:  fmt.Sprintf("%s Usage", api.CopilotDisplayName(q.Name)),
				Metric: fmt.Sprintf("%.0f%%", usagePercent),
				Desc:   fmt.Sprintf("%d of %d used. Need more data to estimate burn rate.", q.Entitlement-q.Remaining, q.Entitlement),
			})
		}
	}

	// 2. Reset countdown
	if !hidden["reset_countdown"] && latest.ResetDate != nil {
		timeLeft := time.Until(*latest.ResetDate)
		if timeLeft > 0 {
			resp.Insights = append(resp.Insights, insightItem{
				Key: "reset_countdown", Type: "info", Severity: "info",
				Title:  "Quota Reset",
				Metric: formatDuration(timeLeft),
				Desc:   fmt.Sprintf("Quotas reset on %s.", latest.ResetDate.Format("Jan 2, 2006")),
			})
		}
	}

	// 3. Coverage - how long we've been tracking
	if !hidden["coverage"] {
		snapCount := 0
		since := time.Now().Add(-rangeDur)
		if points, err := h.store.QueryCopilotUsageSeries("premium_interactions", since); err == nil {
			snapCount = len(points)
		}
		if snapCount > 0 {
			resp.Insights = append(resp.Insights, insightItem{
				Key: "coverage", Type: "info", Severity: "info",
				Title:  "Data Coverage",
				Metric: fmt.Sprintf("%d snapshots", snapCount),
				Desc:   fmt.Sprintf("Tracking Copilot usage with %d data points in selected range.", snapCount),
			})
		}
	}

	return resp
}

// copilotInsightSeverity returns an insight severity based on usage percentage.
func copilotInsightSeverity(usagePercent float64) string {
	switch {
	case usagePercent >= 90:
		return "critical"
	case usagePercent >= 70:
		return "warning"
	default:
		return "info"
	}
}

// codexInsightSeverity returns an insight severity based on usage percentage for Codex.
// Uses the same thresholds as codexUtilStatus for consistency.
func codexInsightSeverity(util float64) string {
	return codexUtilStatus(util)
}

// ── Codex Handlers ──

func (h *Handler) currentCodex(w http.ResponseWriter, r *http.Request) {
	accountID := parseCodexAccountID(r)
	respondJSON(w, http.StatusOK, h.buildCodexCurrent(accountID))
}

// getCodexDisplayMode returns the Codex display mode for a given account.
// Kept for backward compatibility with existing tests; delegates to getDisplayMode.
func (h *Handler) getCodexDisplayMode() string {
	return h.getDisplayMode("codex")
}

// getDisplayMode returns the display mode ("usage" or "available") for a given
// provider key. Priority order:
//  1. provider_settings[<providerKey>][display_mode] from DB - per-provider override
//  2. provider_settings[global][display_mode] from DB - global override
//  3. CODEX_SHOW_AVAILABLE env var (only when providerKey == "codex")
//  4. ONWATCH_DISPLAY_MODE env var - global env var
//  5. default "usage"
//
// "available" means: cards display % remaining; "usage" means: cards display % used.
func (h *Handler) getDisplayMode(providerKey string) string {
	if h.store != nil {
		provJSON, err := h.store.GetSetting("provider_settings")
		if err == nil && provJSON != "" {
			var provSettings map[string]map[string]interface{}
			if json.Unmarshal([]byte(provJSON), &provSettings) == nil {
				if providerKey != "" {
					if pSettings, ok := provSettings[providerKey]; ok {
						if dm, ok := pSettings["display_mode"].(string); ok {
							if dm == "usage" || dm == "available" {
								return dm
							}
						}
					}
				}
				if globalSettings, ok := provSettings["global"]; ok {
					if dm, ok := globalSettings["display_mode"].(string); ok {
						if dm == "usage" || dm == "available" {
							return dm
						}
					}
				}
			}
		}
	}
	if h.config != nil {
		if providerKey == "codex" && h.config.CodexShowAvailable != "" && h.config.CodexShowAvailable != "usage" {
			return h.config.CodexShowAvailable
		}
		if h.config.DisplayMode == "available" {
			return "available"
		}
	}
	return "usage"
}

// applyDisplayModeToQuotaMap mutates a quota map to reflect the requested
// display mode. When mode is "available", reads the usage percentage (trying
// usagePercent / percent / utilization in that order) and sets
// cardPercent / cardLabel / remainingPercent so dashboard and menubar surface
// the remaining percentage. When mode is "usage" (or anything else), the map
// is unchanged.
//
// applyDisplayModeToQuotaMap never overwrites cardPercent if already set, so
// providers like Codex that have per-quota overrides keep their behavior.
func applyDisplayModeToQuotaMap(qMap map[string]interface{}, mode string) {
	if qMap == nil || mode != "available" {
		return
	}
	if _, exists := qMap["cardPercent"]; exists {
		return
	}
	usagePercent, ok := readUsagePercent(qMap)
	if !ok {
		return
	}
	if usagePercent < 0 {
		usagePercent = 0
	}
	if usagePercent > 100 {
		usagePercent = 100
	}
	remaining := 100 - usagePercent
	qMap["cardPercent"] = remaining
	qMap["cardLabel"] = "Remaining"
	qMap["remainingPercent"] = remaining
}

// readUsagePercent looks up the usage percentage from a quota map. Different
// providers store this under different keys: usagePercent (most), percent
// (synthetic), utilization (anthropic/codex/cursor). Returns false if no
// usage value can be located.
func readUsagePercent(qMap map[string]interface{}) (float64, bool) {
	for _, key := range []string{"usagePercent", "percent", "utilization"} {
		switch v := qMap[key].(type) {
		case float64:
			return v, true
		case float32:
			return float64(v), true
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		}
	}
	return 0, false
}

// applyDisplayModeToResponse walks a provider response and applies the display
// mode to every quota map it finds. Supports the two response shapes used in
// onWatch:
//
//   - Top-level quota keys: synthetic and z.ai store quotas under named keys
//     (subscription, search, toolCalls, tokensLimit, timeLimit, sharedQuota,
//     credits) at the top level of the response.
//   - quotas array: most providers store a list under response["quotas"].
//
// This is a no-op for mode == "usage", so callers can safely invoke it
// unconditionally.
func applyDisplayModeToResponse(response map[string]interface{}, mode string) {
	if response == nil || mode != "available" {
		return
	}
	for _, key := range []string{"subscription", "search", "toolCalls", "tokensLimit", "timeLimit", "sharedQuota", "credits"} {
		if quotaMap, ok := response[key].(map[string]interface{}); ok {
			applyDisplayModeToQuotaMap(quotaMap, mode)
		}
	}
	switch typed := response["quotas"].(type) {
	case []map[string]interface{}:
		for _, q := range typed {
			applyDisplayModeToQuotaMap(q, mode)
		}
	case []interface{}:
		for _, raw := range typed {
			if q, ok := raw.(map[string]interface{}); ok {
				applyDisplayModeToQuotaMap(q, mode)
			}
		}
	}
}

// getCodexPaceMode returns the Codex pace mode from provider_settings.
// Returns "calendar", "5-day", or "6-day". Defaults to "calendar".
func (h *Handler) getCodexPaceMode() string {
	if h.store != nil {
		provJSON, err := h.store.GetSetting("provider_settings")
		if err == nil && provJSON != "" {
			var provSettings map[string]map[string]interface{}
			if json.Unmarshal([]byte(provJSON), &provSettings) == nil {
				if codexSettings, ok := provSettings["codex"]; ok {
					if pm, ok := codexSettings["pace_mode"].(string); ok && pm != "" {
						return pm
					}
				}
			}
		}
	}
	return "calendar"
}

func (h *Handler) buildCodexCurrent(accountID int64) map[string]interface{} {
	response, _, _ := h.buildCodexCurrentOK(accountID)
	return response
}

// buildCodexCurrentOK is buildCodexCurrent with an explicit storage outcome.
// readOK is false only when the store read itself failed; the menubar then
// serves the last good card instead of the fallback payload stamped now.
// hasData reports whether a stored snapshot backed the payload.
func (h *Handler) buildCodexCurrentOK(accountID int64) (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt": now.Format(time.RFC3339),
		"quotas":     []interface{}{},
	}

	// A paused account needs re-authentication: surface it explicitly so the UI
	// can flag it instead of rendering the last snapshot as live data (#147).
	pauseState, paused := h.codexPauseState(accountID)
	if paused {
		response["paused"] = true
		response["authRequired"] = true
		response["status"] = "paused"
		if pauseState.Reason != "" {
			response["pausedReason"] = pauseState.Reason
		}
		if !pauseState.Since.IsZero() {
			response["pausedSince"] = pauseState.Since.UTC().Format(time.RFC3339)
		}
	}

	if h.store == nil {
		return response, true, false
	}

	latest, err := h.store.QueryLatestCodex(accountID)
	if err != nil {
		h.logger.Error("failed to query latest Codex snapshot", "error", err)
		return response, false, false
	}
	if latest == nil {
		return response, true, false
	}
	hasData = true

	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
	// Snapshot age drives the dashboard's stale-card treatment: a polling-disabled
	// or long-paused account keeps serving its last snapshot, which must not look
	// live. ageSeconds lets the card show "Last updated <age> ago".
	age := now.Sub(latest.CapturedAt)
	if age < 0 {
		age = 0
	}
	response["ageSeconds"] = int64(age.Seconds())
	response["lastUpdatedAt"] = latest.CapturedAt.Format(time.RFC3339)
	// A snapshot old enough that it cannot be live is stale, not resetting: mark
	// it so the countdown does not read as a negative "Resetting..." forever.
	stale := snapshotStale(now, latest.CapturedAt)
	if stale {
		response["isStale"] = true
	}
	if latest.PlanType != "" {
		response["planType"] = latest.PlanType
		response["planLabel"] = codexPlanLabel(latest.PlanType)
	}
	if note := codexUsageSourceNote(latest.PlanType); note != "" {
		response["usageSourceNote"] = note
	}
	if latest.CreditsBalance != nil {
		response["creditsBalance"] = *latest.CreditsBalance
	}

	orderedQuotas := make([]api.CodexQuota, len(latest.Quotas))
	copy(orderedQuotas, latest.Quotas)
	sort.SliceStable(orderedQuotas, func(i, j int) bool {
		left := codexQuotaDisplayOrder(orderedQuotas[i].Name)
		right := codexQuotaDisplayOrder(orderedQuotas[j].Name)
		if left != right {
			return left < right
		}
		return orderedQuotas[i].Name < orderedQuotas[j].Name
	})

	quotas := make([]map[string]interface{}, 0, len(orderedQuotas))
	quotaIndexByName := make(map[string]int, len(orderedQuotas))
	displayMode := h.getCodexDisplayMode()
	showAvailable := displayMode == "available"
	for _, q := range orderedQuotas {
		normalizedName := codexNormalizedQuotaName(latest.PlanType, q.Name)
		headroom := 100 - q.Utilization
		if headroom < 0 {
			headroom = 0
		}
		status := codexUtilStatus(q.Utilization)
		qMap := map[string]interface{}{
			"name":        normalizedName,
			"displayName": api.CodexDisplayName(normalizedName),
			"utilization": q.Utilization,
			"headroom":    headroom,
			"status":      status,
			// Per-quota freshness so the card's stale treatment applies to a
			// polling-disabled or long-paused account (issue #147 review).
			"ageSeconds":    int64(age.Seconds()),
			"lastUpdatedAt": latest.CapturedAt.Format(time.RFC3339),
			"isStale":       stale,
		}
		// code_review always shows remaining; five_hour/seven_day show remaining when display_mode="available"
		if normalizedName == "code_review" || (showAvailable && (normalizedName == "five_hour" || normalizedName == "seven_day")) {
			remaining := 100 - q.Utilization
			if remaining < 0 {
				remaining = 0
			}
			qMap["cardPercent"] = remaining
			qMap["cardLabel"] = "Remaining"
			qMap["remainingPercent"] = remaining
			qMap["status"] = codexRemainingStatus(remaining)
		}
		if q.ResetsAt != nil {
			timeUntilReset := time.Until(*q.ResetsAt)
			qMap["resetsAt"] = q.ResetsAt.Format(time.RFC3339)
			// Clamp a reset already in the past to 0 so the UI shows an expired
			// window instead of a negative "Resetting..." countdown (#147).
			if timeUntilReset < 0 {
				qMap["timeUntilReset"] = "0m"
				qMap["timeUntilResetSeconds"] = int64(0)
				qMap["resetElapsed"] = true
			} else {
				qMap["timeUntilReset"] = formatDuration(timeUntilReset)
				qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
			}
		}
		if h.codexTracker != nil {
			if summary, err := h.codexTracker.UsageSummary(accountID, q.Name); err == nil && summary != nil {
				qMap["currentRate"] = summary.CurrentRate
				qMap["projectedUtil"] = summary.ProjectedUtil
			}
		}
		if idx, exists := quotaIndexByName[normalizedName]; exists {
			quotas[idx] = qMap
		} else {
			quotaIndexByName[normalizedName] = len(quotas)
			quotas = append(quotas, qMap)
		}
	}
	response["quotas"] = quotas
	response["resetCredits"] = h.buildCodexResetCredits(accountID, latest)
	applyDisplayModeToResponse(response, displayMode)
	return response, true, hasData
}

// buildCodexResetCredits shapes the read-only banked reset-credit view for one
// account (issue #152). It only adds fields and never fails the response: a
// missing check row is reported as "unknown", and an absent usage count stays
// null rather than 0.
func (h *Handler) buildCodexResetCredits(accountID int64, latest *api.CodexSnapshot) map[string]interface{} {
	out := map[string]interface{}{
		"status":           "unknown",
		"available_count":  nil,
		"applicable_count": nil,
		"next_expires_at":  nil,
		"credits":          []interface{}{},
		"last_checked_at":  nil,
	}
	if h.store == nil {
		return out
	}

	// Counts from the latest snapshot are always available, even when the
	// detail endpoint cannot be reached.
	if latest != nil && latest.ResetCreditsAvailableCount.Valid {
		out["available_count"] = latest.ResetCreditsAvailableCount.Value
	}
	if latest != nil && latest.ResetCreditsApplicableCount.Valid {
		out["applicable_count"] = latest.ResetCreditsApplicableCount.Value
	}

	check, err := h.store.QueryCodexResetCreditCheckStatus(accountID)
	if err != nil {
		h.logger.Error("failed to query Codex reset-credit check", "error", err, "account_id", accountID)
		return out
	}
	if check != nil {
		switch check.Status {
		case "ok":
			out["status"] = "ok"
			// The detail response's own counts are authoritative once it has
			// served data; a NULL count stays unknown and falls back to the
			// snapshot value (never 0).
			if check.AvailableCount != nil {
				out["available_count"] = *check.AvailableCount
			}
			if check.ApplicableCount != nil {
				out["applicable_count"] = *check.ApplicableCount
			}
		case "unavailable":
			out["status"] = "unavailable"
		}
		if !check.LastCheckedAt.IsZero() {
			out["last_checked_at"] = check.LastCheckedAt.UTC().Format(time.RFC3339)
		}
	}

	rows, err := h.store.QueryCodexResetCredits(accountID)
	if err != nil {
		h.logger.Error("failed to query Codex reset credits", "error", err, "account_id", accountID)
		return out
	}

	credits := make([]interface{}, 0, len(rows))
	available := make([]store.CodexResetCreditRecord, 0, len(rows))
	for _, row := range rows {
		if row.GoneAt != nil || row.Status != "available" {
			continue
		}
		available = append(available, row)
	}
	// The store already orders by expiry with never-expiring last. Keep that
	// order, but put plan-usable credits first: the soonest usable expiry
	// drives next_expires_at and the card tooltip.
	sort.SliceStable(available, func(i, j int) bool {
		left, right := available[i], available[j]
		if left.UnsupportedByPlan != right.UnsupportedByPlan {
			return !left.UnsupportedByPlan
		}
		switch {
		case left.ExpiresAt == nil && right.ExpiresAt == nil:
			return left.CreditID < right.CreditID
		case left.ExpiresAt == nil:
			return false
		case right.ExpiresAt == nil:
			return true
		default:
			return left.ExpiresAt.Before(*right.ExpiresAt)
		}
	})
	for _, row := range available {
		entry := map[string]interface{}{
			"id":                  row.CreditID,
			"status":              row.Status,
			"reset_type":          row.ResetType,
			"title":               row.Title,
			"expires_at":          nil,
			"unsupported_by_plan": row.UnsupportedByPlan,
			"expiry_unknown":      row.ExpiryUnknown,
		}
		if row.ExpiresAt != nil {
			entry["expires_at"] = row.ExpiresAt.UTC().Format(time.RFC3339)
			if out["next_expires_at"] == nil && !row.UnsupportedByPlan {
				out["next_expires_at"] = row.ExpiresAt.UTC().Format(time.RFC3339)
			}
		}
		credits = append(credits, entry)
	}
	out["credits"] = credits
	return out
}

func codexUtilStatus(util float64) string {
	switch {
	case util >= 95:
		return "critical"
	case util >= 80:
		return "danger"
	case util >= 50:
		return "warning"
	default:
		return "healthy"
	}
}

func codexQuotaDisplayOrder(name string) int {
	switch name {
	case "five_hour":
		return 0
	case "seven_day":
		return 1
	case "code_review":
		return 2
	default:
		return 100
	}
}

// currentAntigravity returns current Antigravity quota status.
func (h *Handler) currentAntigravity(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildAntigravityCurrent())
}

// buildAntigravityCurrent builds the Antigravity current quota response map.
func (h *Handler) buildAntigravityCurrent() map[string]interface{} {
	response, _, _ := h.buildAntigravityCurrentOK()
	return response
}

// buildAntigravityCurrentOK is buildAntigravityCurrent with an explicit storage
// outcome. readOK is false only when the store read itself failed.
func (h *Handler) buildAntigravityCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt": now.Format(time.RFC3339),
		"quotas":     []interface{}{},
		"pools":      []interface{}{},
	}

	if h.store == nil {
		return response, true, false
	}

	latest, err := h.store.QueryLatestAntigravity()
	if err != nil {
		h.logger.Error("failed to query latest Antigravity snapshot", "error", err)
		return response, false, false
	}

	if latest == nil {
		return response, true, false
	}

	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)
	if latest.Email != "" {
		response["email"] = latest.Email
	}
	if latest.PlanName != "" {
		response["planName"] = latest.PlanName
	}
	if latest.PromptCredits > 0 || latest.MonthlyCredits > 0 {
		response["promptCredits"] = latest.PromptCredits
		response["monthlyCredits"] = latest.MonthlyCredits
	}
	if latest.Source != "" && latest.Source != "unknown" {
		response["source"] = latest.Source
	}

	// The agy CLI source reports bucket rows (weekly + 5h per group); render them
	// directly rather than collapsing into the IDE's logical model groups.
	if latest.Source == api.AntigravitySourceCLI {
		quotas := h.buildAntigravityCLIQuotas(latest.Models)
		response["quotas"] = quotas
		response["pools"] = quotas
		if lowest := lowestAntigravityPool(quotas); lowest != nil {
			response["lowestPool"] = lowest
		}
		applyDisplayModeToResponse(response, h.getDisplayMode("antigravity"))
		return response, true, true
	}

	groups := api.GroupAntigravityModelsByLogicalQuota(latest.Models)
	quotas := make([]map[string]interface{}, 0, len(groups))
	for _, g := range groups {
		status := antigravityUsageStatus(g.UsagePercent)
		qMap := map[string]interface{}{
			"modelId":           g.GroupKey,
			"quotaGroup":        g.GroupKey,
			"label":             g.DisplayName,
			"displayName":       g.DisplayName,
			"remainingFraction": g.RemainingFraction,
			"remainingPercent":  g.RemainingPercent,
			"usagePercent":      g.UsagePercent,
			"isExhausted":       g.IsExhausted,
			"status":            status,
			"models":            g.ModelIDs,
			"modelLabels":       g.Labels,
			"color":             g.Color,
		}
		if g.ResetTime != nil {
			timeUntilReset := g.TimeUntilReset
			if timeUntilReset < 0 {
				timeUntilReset = 0
			}
			qMap["resetTime"] = g.ResetTime.Format(time.RFC3339)
			qMap["timeUntilReset"] = formatDuration(timeUntilReset)
			qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}

		if h.antigravityTracker != nil {
			groupRate := 0.0
			groupProjected := 0.0
			for _, modelID := range g.ModelIDs {
				if summary, err := h.antigravityTracker.UsageSummary(modelID); err == nil && summary != nil {
					groupRate += summary.CurrentRate
					groupProjected += summary.ProjectedUsage
				}
			}
			qMap["currentRate"] = groupRate
			qMap["projectedUsage"] = groupProjected
		}
		quotas = append(quotas, qMap)
	}
	response["quotas"] = quotas
	response["pools"] = quotas

	if lowest := lowestAntigravityPool(quotas); lowest != nil {
		response["lowestPool"] = lowest
	}

	applyDisplayModeToResponse(response, h.getDisplayMode("antigravity"))
	return response, true, true
}

// buildAntigravityCLIQuotas renders agy CLI bucket rows (one card per bucket,
// e.g. Gemini Weekly/5h, Claude+GPT Weekly/5h) in stable display order.
func (h *Handler) buildAntigravityCLIQuotas(models []api.AntigravityModelQuota) []map[string]interface{} {
	ordered := make([]api.AntigravityModelQuota, len(models))
	copy(ordered, models)
	sort.SliceStable(ordered, func(i, j int) bool {
		return api.AgyBucketOrder(ordered[i].ModelID) < api.AgyBucketOrder(ordered[j].ModelID)
	})

	quotas := make([]map[string]interface{}, 0, len(ordered))
	for _, m := range ordered {
		usagePercent := 100 - m.RemainingPercent
		if usagePercent < 0 {
			usagePercent = 0
		}
		if usagePercent > 100 {
			usagePercent = 100
		}
		qMap := map[string]interface{}{
			"modelId":           m.ModelID,
			"quotaGroup":        m.ModelID,
			"label":             m.Label,
			"displayName":       m.Label,
			"remainingFraction": m.RemainingFraction,
			"remainingPercent":  m.RemainingPercent,
			"usagePercent":      usagePercent,
			"isExhausted":       m.IsExhausted,
			"status":            antigravityUsageStatus(usagePercent),
			"models":            []string{m.ModelID},
			"modelLabels":       []string{m.Label},
			"color":             api.AgyBucketColor(m.ModelID),
		}
		if m.ResetTime != nil {
			timeUntilReset := m.TimeUntilReset
			if timeUntilReset < 0 {
				timeUntilReset = 0
			}
			qMap["resetTime"] = m.ResetTime.Format(time.RFC3339)
			qMap["timeUntilReset"] = formatDuration(timeUntilReset)
			qMap["timeUntilResetSeconds"] = int64(timeUntilReset.Seconds())
		}
		if h.antigravityTracker != nil {
			if summary, err := h.antigravityTracker.UsageSummary(m.ModelID); err == nil && summary != nil {
				qMap["currentRate"] = summary.CurrentRate
				qMap["projectedUsage"] = summary.ProjectedUsage
			}
		}
		quotas = append(quotas, qMap)
	}
	return quotas
}

// lowestAntigravityPool returns the quota entry with the least remaining.
func lowestAntigravityPool(quotas []map[string]interface{}) map[string]interface{} {
	var lowest map[string]interface{}
	lowestRemaining := 101.0
	for _, q := range quotas {
		if remaining, ok := q["remainingPercent"].(float64); ok && remaining < lowestRemaining {
			lowestRemaining = remaining
			lowest = q
		}
	}
	return lowest
}

func antigravityUsageStatus(usagePercent float64) string {
	switch {
	case usagePercent >= 95:
		return "critical"
	case usagePercent >= 80:
		return "danger"
	case usagePercent >= 50:
		return "warning"
	default:
		return "healthy"
	}
}

// insightsAntigravity returns Antigravity-specific deep analytics.
func (h *Handler) insightsAntigravity(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildAntigravityInsights(hidden, rangeDur))
}

// buildAntigravityInsights builds Antigravity insights focused on burn rates and exhaustion forecast.
func (h *Handler) buildAntigravityInsights(hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}

	if h.store == nil {
		return resp
	}

	now := time.Now().UTC()
	rangeStart := now.Add(-rangeDur)
	latest, err := h.store.QueryLatestAntigravity()
	markPartial(&resp.partial, err)
	if err != nil || latest == nil {
		return resp
	}

	groups := api.GroupAntigravityModelsByLogicalQuota(latest.Models)
	pollCount, firstPoll, lastPoll, err := h.store.QueryAntigravityRangeStats(rangeStart, now)
	markPartial(&resp.partial, err)
	if err != nil {
		pollCount = 0
	}

	type burnRateStats struct {
		avgCompleted float64
		current      float64
		hasCompleted bool
		hasCurrent   bool
	}

	burnRatesByGroup := map[string]burnRateStats{}
	for _, group := range groups {
		stats := burnRateStats{}

		for _, modelID := range group.ModelIDs {
			cycles, err := h.store.QueryAntigravityCycleHistory(modelID, 200)
			if err == nil {
				var sum float64
				var count int
				for _, cycle := range cycles {
					if cycle == nil || cycle.CycleEnd == nil {
						continue
					}
					// Filter by selected time range
					if cycle.CycleStart.Before(rangeStart) {
						continue
					}
					dur := cycle.CycleEnd.Sub(cycle.CycleStart)
					if dur <= 0 || cycle.TotalDelta <= 0 {
						continue
					}
					rate := (cycle.TotalDelta * 100) / dur.Hours()
					if rate <= 0 {
						continue
					}
					sum += rate
					count++
				}
				if count > 0 {
					stats.avgCompleted += sum / float64(count)
					stats.hasCompleted = true
				}
			}

			if active, err := h.store.QueryActiveAntigravityCycle(modelID); err == nil && active != nil {
				dur := now.Sub(active.CycleStart)
				if dur > 0 && active.TotalDelta > 0 {
					rate := (active.TotalDelta * 100) / dur.Hours()
					if rate > 0 {
						stats.current += rate
						stats.hasCurrent = true
					}
				}
			}
		}

		burnRatesByGroup[group.GroupKey] = stats
	}

	totalAvgBurn := 0.0
	totalCurrentBurn := 0.0
	avgBurnCount := 0
	currentBurnCount := 0
	for _, group := range groups {
		stats := burnRatesByGroup[group.GroupKey]
		if stats.hasCompleted {
			totalAvgBurn += stats.avgCompleted
			avgBurnCount++
		}
		if stats.hasCurrent {
			totalCurrentBurn += stats.current
			currentBurnCount++
		}
	}
	if avgBurnCount > 0 {
		totalAvgBurn = totalAvgBurn / float64(avgBurnCount)
	}
	if currentBurnCount > 0 {
		totalCurrentBurn = totalCurrentBurn / float64(currentBurnCount)
	}

	// Show effective burn rate (current if active, otherwise historical average)
	effectiveBurn := totalCurrentBurn
	burnLabel := "Current Burn"
	if effectiveBurn <= 0 && totalAvgBurn > 0 {
		effectiveBurn = totalAvgBurn
		burnLabel = "Avg Burn Rate"
	}
	if !hidden["avg_burn_rate"] && effectiveBurn > 0 {
		resp.Stats = append(resp.Stats, insightStat{
			Label: burnLabel,
			Value: fmt.Sprintf("%.1f%%/hr", effectiveBurn),
		})
	}

	var globalEta *time.Time

	for _, group := range groups {
		stats := burnRatesByGroup[group.GroupKey]
		groupRate := stats.current
		if groupRate <= 0 && stats.hasCompleted {
			groupRate = stats.avgCompleted
		}

		severity := "info"
		metric := "No burn"
		sublabel := fmt.Sprintf("%.0f%% left", group.RemainingPercent)

		if groupRate > 0 {
			metric = fmt.Sprintf("%.1f%%/hr", groupRate)
			hoursToZero := group.RemainingPercent / groupRate
			if hoursToZero > 0 {
				eta := now.Add(time.Duration(hoursToZero * float64(time.Hour)))

				if group.ResetTime != nil && eta.Before(*group.ResetTime) {
					severity = "critical"
					sublabel = fmt.Sprintf("Exhausts %s", eta.Format("Jan 2 15:04"))
					if globalEta == nil || eta.Before(*globalEta) {
						t := eta
						globalEta = &t
					}
				} else {
					if groupRate >= 5 {
						severity = "warning"
					}
					sublabel = fmt.Sprintf("~%s left", formatDuration(time.Duration(hoursToZero*float64(time.Hour))))
				}
			}
		}

		if !hidden["burn_group_"+group.GroupKey] {
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "burn_group_" + group.GroupKey,
				Title:    group.DisplayName,
				Metric:   metric,
				Sublabel: sublabel,
				Severity: severity,
			})
		}
	}

	// Only show exhaustion warning if there's an impending burndown
	if globalEta != nil && !hidden["exhaustion_warning"] {
		resp.Stats = append(resp.Stats, insightStat{
			Label: "Exhausts By",
			Value: globalEta.Format("Jan 2 15:04"),
		})
	}

	if pollCount >= 2 && !hidden["coverage"] {
		dur := lastPoll.Sub(firstPoll)
		resp.Insights = append(resp.Insights, insightItem{
			Key:      "coverage",
			Title:    "Coverage",
			Metric:   formatDuration(dur),
			Sublabel: fmt.Sprintf("%d polls", pollCount),
			Severity: "info",
		})
	}

	return resp
}

// truncateName truncates a name to maxLen characters with ellipsis.
func truncateName(name string, maxLen int) string {
	if len(name) <= maxLen {
		return name
	}
	return name[:maxLen-1] + "..."
}

// historyAntigravity returns Antigravity usage history with per-model datasets.
func (h *Handler) historyAntigravity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"labels":   []string{},
			"datasets": []interface{}{},
		})
		return
	}

	duration, err := parseTimeRange(r.URL.Query().Get("range"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	end := time.Now().UTC()
	start := end.Add(-duration)

	snapshots, err := h.store.QueryAntigravityRangeSampled(start, end)
	if err != nil {
		h.logger.Error("failed to query antigravity history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load history")
		return
	}

	if len(snapshots) == 0 {
		respondJSON(w, http.StatusOK, map[string]interface{}{
			"labels":   []string{},
			"datasets": []interface{}{},
		})
		return
	}

	step := downsampleStep(len(snapshots), maxChartPoints)
	var labels []string
	for i := 0; i < len(snapshots); i += step {
		labels = append(labels, snapshots[i].CapturedAt.Format(time.RFC3339))
	}

	groupKeys := api.AntigravityQuotaGroupOrder()
	groupedSeries := make(map[string][]float64, len(groupKeys))
	for _, key := range groupKeys {
		groupedSeries[key] = make([]float64, 0, len(labels))
	}

	for i := 0; i < len(snapshots); i += step {
		groups := api.GroupAntigravityModelsByLogicalQuota(snapshots[i].Models)
		valueByGroup := make(map[string]float64, len(groups))
		for _, g := range groups {
			valueByGroup[g.GroupKey] = g.UsagePercent
		}
		for _, key := range groupKeys {
			groupedSeries[key] = append(groupedSeries[key], valueByGroup[key])
		}
	}

	datasets := make([]map[string]interface{}, 0, len(groupKeys))
	for _, key := range groupKeys {
		datasets = append(datasets, map[string]interface{}{
			"modelId":     key,
			"label":       api.AntigravityQuotaGroupDisplayName(key),
			"data":        groupedSeries[key],
			"borderColor": api.AntigravityQuotaGroupColor(key),
			"fill":        false,
		})
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"labels":   labels,
		"datasets": datasets,
	})
}

func codexRemainingStatus(remaining float64) string {
	switch {
	case remaining <= 5:
		return "critical"
	case remaining <= 20:
		return "danger"
	case remaining <= 50:
		return "warning"
	default:
		return "healthy"
	}
}

func (h *Handler) historyCodex(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	accountID := parseCodexAccountID(r)
	duration, err := parseTimeRange(r.URL.Query().Get("range"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	end := time.Now().UTC()
	start := end.Add(-duration)
	snapshots, err := h.store.QueryCodexRangeSampled(accountID, start, end)
	if err != nil {
		h.logger.Error("failed to query Codex history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}
	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snap := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{"capturedAt": snap.CapturedAt.Format(time.RFC3339)}
		for _, q := range snap.Quotas {
			name := codexNormalizedQuotaName(snap.PlanType, q.Name)
			entry[name] = q.Utilization
		}
		response = append(response, entry)
	}
	respondJSON(w, http.StatusOK, response)
}

func (h *Handler) cyclesCodex(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	accountID := parseCodexAccountID(r)
	quotaName := r.URL.Query().Get("type")
	if quotaName == "" {
		quotaName = "five_hour"
	}

	validTypes := map[string]bool{
		"five_hour":   true,
		"seven_day":   true,
		"code_review": true,
	}
	if !validTypes[quotaName] {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid quota type: %s", quotaName))
		return
	}

	response := []map[string]interface{}{}

	active, err := h.store.QueryActiveCodexCycle(accountID, quotaName)
	if err != nil {
		h.logger.Error("failed to query active Codex cycle", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}
	if active != nil {
		response = append(response, codexCycleToMap(active))
	}

	history, err := h.store.QueryCodexCycleHistory(accountID, quotaName, 200)
	if err != nil {
		h.logger.Error("failed to query Codex cycle history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}
	for _, cycle := range history {
		response = append(response, codexCycleToMap(cycle))
	}

	respondJSON(w, http.StatusOK, response)
}

func codexCycleToMap(cycle *store.CodexResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":              cycle.ID,
		"quotaName":       cycle.QuotaName,
		"cycleStart":      cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":        nil,
		"peakUtilization": cycle.PeakUtilization,
		"totalDelta":      cycle.TotalDelta,
	}
	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}
	if cycle.ResetsAt != nil {
		result["resetsAt"] = cycle.ResetsAt.Format(time.RFC3339)
	}
	return result
}

func (h *Handler) cyclesAntigravity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	modelID := r.URL.Query().Get("type")
	if modelID == "" {
		// If no model specified, return empty array
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	response := []map[string]interface{}{}

	active, err := h.store.QueryActiveAntigravityCycle(modelID)
	if err != nil {
		h.logger.Error("failed to query active Antigravity cycle", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}
	if active != nil {
		response = append(response, antigravityCycleToMap(active))
	}

	history, err := h.store.QueryAntigravityCycleHistory(modelID, 200)
	if err != nil {
		h.logger.Error("failed to query Antigravity cycle history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}
	for _, cycle := range history {
		response = append(response, antigravityCycleToMap(cycle))
	}

	respondJSON(w, http.StatusOK, response)
}

func antigravityCycleToMap(cycle *store.AntigravityResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":         cycle.ID,
		"modelId":    cycle.ModelID,
		"cycleStart": cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":   nil,
		"peakUsage":  cycle.PeakUsage,
		"totalDelta": cycle.TotalDelta,
	}
	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}
	if cycle.ResetTime != nil {
		result["resetTime"] = cycle.ResetTime.Format(time.RFC3339)
	}
	return result
}

const (
	minimaxSharedQuotaKey         = "coding_plan"
	minimaxSharedQuotaDisplayName = "Coding"
	minimaxInsightSampleLimit     = 20000
)

// parseMiniMaxAccountID extracts the MiniMax account ID from query params.
// Falls back to the default MiniMax account (looked up from provider_accounts) if not specified.
func (h *Handler) parseMiniMaxAccountID(r *http.Request) int64 {
	accountStr := r.URL.Query().Get("account")
	if accountStr != "" {
		if id, err := strconv.ParseInt(accountStr, 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return h.defaultMiniMaxAccountID()
}

// defaultMiniMaxAccountID returns the provider_accounts.id for the default MiniMax account.
func (h *Handler) defaultMiniMaxAccountID() int64 {
	if h.store == nil {
		return 0
	}
	accounts, err := h.store.QueryActiveProviderAccounts("minimax")
	if err != nil || len(accounts) == 0 {
		return 0
	}
	return accounts[0].ID
}

// minimaxUsageAccounts returns current usage for all active MiniMax accounts.
// Mirrors codexUsageAccounts() pattern.
func (h *Handler) minimaxUsageAccounts() []map[string]interface{} {
	usages, _ := h.minimaxUsageAccountsOK()
	accounts := make([]map[string]interface{}, 0, len(usages))
	for _, usage := range usages {
		accounts = append(accounts, usage.Usage)
	}
	return accounts
}

// minimaxUsageAccountsOK is minimaxUsageAccounts with an explicit enumeration
// outcome and the read outcome of each account's builder. enumerated is false
// only when the account list itself could not be read; callers that cache
// per-account data must then keep their known accounts and prune nothing.
func (h *Handler) minimaxUsageAccountsOK() (accounts []menubarAccountUsage, enumerated bool) {
	if h.store == nil {
		return nil, true
	}

	rows, err := h.store.QueryActiveProviderAccounts("minimax")
	if err != nil {
		h.logger.Error("failed to query MiniMax accounts", "error", err)
		return nil, false
	}
	if len(rows) == 0 {
		defID := h.defaultMiniMaxAccountID()
		if defID > 0 {
			rows = []store.ProviderAccount{
				{ID: defID, Name: "default"},
			}
		}
	}

	accounts = make([]menubarAccountUsage, 0, len(rows))
	for _, acc := range rows {
		usage, readOK, hasData := h.buildMiniMaxCurrentOK(acc.ID)
		usage["accountId"] = acc.ID
		usage["accountName"] = acc.Name
		usage["id"] = acc.ID
		usage["name"] = acc.Name
		accounts = append(accounts, menubarAccountUsage{Usage: usage, ReadOK: readOK, HasData: hasData})
	}
	return accounts, true
}

func minimaxUsageAccountID(usage map[string]interface{}) int64 {
	if usage == nil {
		return 0
	}
	switch v := usage["accountId"].(type) {
	case int64:
		if v > 0 {
			return v
		}
	case int:
		if v > 0 {
			return int64(v)
		}
	case float64:
		if v > 0 {
			return int64(v)
		}
	}
	return 0
}

func minimaxUsageAccountName(usage map[string]interface{}) string {
	if usage == nil {
		return ""
	}
	name, _ := usage["accountName"].(string)
	return name
}

func minimaxAccountTelemetryEnabled(visibility map[string]interface{}, accountID int64) bool {
	accountKey := fmt.Sprintf("minimax:%d", accountID)
	if polling, exists := providerPollingValue(visibility[accountKey]); exists {
		return polling
	}
	return providerTelemetryEnabled(visibility, "minimax")
}

// MiniMaxAccounts handles MiniMax account management.
// GET    /api/minimax/accounts        - list all accounts
// POST   /api/minimax/accounts        - create account  (body: {name, api_key, region})
// PUT    /api/minimax/accounts?id=N   - update account  (body: {name?, api_key?, region?})
// DELETE /api/minimax/accounts?id=N   - soft-delete account
func (h *Handler) MiniMaxAccounts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.minimaxAccountsList(w, r)
	case http.MethodPost:
		h.minimaxAccountCreate(w, r)
	case http.MethodPut:
		h.minimaxAccountUpdate(w, r)
	case http.MethodDelete:
		h.minimaxAccountDelete(w, r)
	default:
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) minimaxAccountsList(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": []interface{}{}})
		return
	}
	accounts, err := h.store.QueryProviderAccounts("minimax")
	if err != nil {
		h.logger.Error("failed to query MiniMax accounts", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query accounts")
		return
	}
	result := make([]map[string]interface{}, 0, len(accounts))
	for _, acc := range accounts {
		entry := map[string]interface{}{
			"id":        acc.ID,
			"name":      acc.Name,
			"createdAt": acc.CreatedAt.Format(time.RFC3339),
			"hasKey":    strings.Contains(acc.Metadata, "api_key"),
		}
		// Parse region from metadata
		var meta map[string]interface{}
		if acc.Metadata != "" {
			if json.Unmarshal([]byte(acc.Metadata), &meta) == nil {
				if r, ok := meta["region"].(string); ok {
					entry["region"] = r
				}
			}
		}
		if acc.DeletedAt != nil {
			entry["deletedAt"] = acc.DeletedAt.Format(time.RFC3339)
		}
		result = append(result, entry)
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": result})
}

func (h *Handler) minimaxAccountCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		APIKey string `json:"api_key"`
		Region string `json:"region"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		respondError(w, http.StatusBadRequest, "account name is required")
		return
	}
	if !validProfileName.MatchString(req.Name) {
		respondError(w, http.StatusBadRequest, "invalid account name: use only letters, numbers, hyphens, and underscores")
		return
	}
	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	acc, err := h.store.CreateOrRestoreProviderAccount("minimax", req.Name)
	if err != nil {
		h.logger.Error("failed to create MiniMax account", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create account")
		return
	}

	// Store metadata (API key + region)
	meta := map[string]string{}
	if req.APIKey != "" {
		meta["api_key"] = req.APIKey
	}
	if req.Region != "" {
		if req.Region != "global" && req.Region != "cn" {
			respondError(w, http.StatusBadRequest, "invalid region: must be 'global' or 'cn'")
			return
		}
		meta["region"] = req.Region
	}
	if len(meta) > 0 {
		metaJSON, _ := json.Marshal(meta)
		if err := h.store.UpdateProviderAccountMetadata(acc.ID, string(metaJSON)); err != nil {
			h.logger.Error("failed to update MiniMax account metadata", "error", err)
		}
	}

	// Hot-reload agents
	if h.minimaxAgentMgr != nil {
		h.minimaxAgentMgr.Reload()
	}
	h.invalidateMenubarSnapshot()

	respondJSON(w, http.StatusCreated, map[string]interface{}{
		"message": "account created",
		"id":      acc.ID,
		"name":    req.Name,
	})
}

func (h *Handler) minimaxAccountUpdate(w http.ResponseWriter, r *http.Request) {
	idStr := r.URL.Query().Get("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		respondError(w, http.StatusBadRequest, "valid account id is required")
		return
	}

	var req struct {
		Name    *string `json:"name"`
		APIKey  *string `json:"api_key"`
		Region  *string `json:"region"`
		Restore *bool   `json:"restore"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	acc, err := h.store.GetProviderAccountByID(id)
	if err != nil || acc == nil || acc.Provider != "minimax" {
		respondError(w, http.StatusNotFound, "account not found")
		return
	}

	// Restore a soft-deleted account
	if req.Restore != nil && *req.Restore {
		if err := h.store.UndeleteProviderAccountByID(id); err != nil {
			h.logger.Error("failed to restore MiniMax account", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to restore account")
			return
		}
	}

	// Update name
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		trimmedName := strings.TrimSpace(*req.Name)
		if !validProfileName.MatchString(trimmedName) {
			respondError(w, http.StatusBadRequest, "invalid account name")
			return
		}
		if err := h.store.RenameProviderAccount(id, trimmedName); err != nil {
			h.logger.Error("failed to rename MiniMax account", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to rename account")
			return
		}
	}

	// Update metadata (merge with existing)
	if req.APIKey != nil || req.Region != nil {
		existing := map[string]string{}
		if acc.Metadata != "" {
			json.Unmarshal([]byte(acc.Metadata), &existing)
		}
		if req.APIKey != nil && *req.APIKey != "" {
			existing["api_key"] = *req.APIKey
		}
		if req.Region != nil {
			if *req.Region != "" && *req.Region != "global" && *req.Region != "cn" {
				respondError(w, http.StatusBadRequest, "invalid region: must be 'global' or 'cn'")
				return
			}
			existing["region"] = *req.Region
		}
		metaJSON, _ := json.Marshal(existing)
		if err := h.store.UpdateProviderAccountMetadata(id, string(metaJSON)); err != nil {
			h.logger.Error("failed to update MiniMax account metadata", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to update account")
			return
		}
	}

	if h.minimaxAgentMgr != nil {
		h.minimaxAgentMgr.Reload()
	}
	h.invalidateMenubarSnapshot()

	respondJSON(w, http.StatusOK, map[string]interface{}{"message": "account updated", "id": id})
}

func (h *Handler) minimaxAccountDelete(w http.ResponseWriter, r *http.Request) {
	idStr := r.URL.Query().Get("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		respondError(w, http.StatusBadRequest, "valid account id is required")
		return
	}
	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	acc, err := h.store.GetProviderAccountByID(id)
	if err != nil || acc == nil || acc.Provider != "minimax" {
		respondError(w, http.StatusNotFound, "account not found")
		return
	}

	if err := h.store.MarkProviderAccountDeletedByID(id); err != nil {
		h.logger.Error("failed to delete MiniMax account", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to delete account")
		return
	}

	if h.minimaxAgentMgr != nil {
		h.minimaxAgentMgr.Reload()
	}
	h.invalidateMenubarSnapshot()

	respondJSON(w, http.StatusOK, map[string]interface{}{"message": "account deleted", "id": id})
}

// MiniMaxAccountsUsage returns current usage for all active MiniMax accounts.
func (h *Handler) MiniMaxAccountsUsage(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": []interface{}{}})
		return
	}
	accounts, err := h.store.QueryActiveProviderAccounts("minimax")
	if err != nil {
		h.logger.Error("failed to query MiniMax accounts", "error", err)
		respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": []interface{}{}})
		return
	}
	result := make([]map[string]interface{}, 0, len(accounts))
	for _, acc := range accounts {
		usage := h.buildMiniMaxCurrent(acc.ID)
		usage["accountId"] = acc.ID
		usage["accountName"] = acc.Name
		result = append(result, usage)
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": result})
}

type minimaxMergedSample struct {
	CapturedAt     time.Time
	Used           int
	Remaining      int
	Total          int
	UsedPercent    float64
	ResetAt        *time.Time
	TimeUntilReset time.Duration
	WindowStart    *time.Time
	WindowEnd      *time.Time
	// Weekly quota data (zero when not available).
	HasWeeklyQuota    bool
	WeeklyUsed        int
	WeeklyRemain      int
	WeeklyTotal       int
	WeeklyUsedPercent float64
	WeeklyResetAt     *time.Time
}

// currentMiniMax returns current MiniMax model usage.
func (h *Handler) currentMiniMax(w http.ResponseWriter, r *http.Request) {
	accountID := h.parseMiniMaxAccountID(r)
	respondJSON(w, http.StatusOK, h.buildMiniMaxCurrent(accountID))
}

// buildMiniMaxCurrent builds current MiniMax response.
func (h *Handler) buildMiniMaxCurrent(accountID int64) map[string]interface{} {
	response, _, _ := h.buildMiniMaxCurrentOK(accountID)
	return response
}

// buildMiniMaxCurrentOK is buildMiniMaxCurrent with an explicit storage
// outcome. readOK is false only when the store read itself failed; the menubar
// then serves the last good card instead of the fallback payload stamped now.
// hasData reports whether a stored snapshot backed the payload.
func (h *Handler) buildMiniMaxCurrentOK(accountID int64) (response map[string]interface{}, readOK bool, hasData bool) {
	now := time.Now().UTC()
	response = map[string]interface{}{
		"capturedAt":  now.Format(time.RFC3339),
		"quotas":      []interface{}{},
		"sharedQuota": false,
	}
	if h.store == nil {
		return response, true, false
	}

	latest, err := h.store.QueryLatestMiniMax(accountID)
	if err != nil {
		h.logger.Error("failed to query latest MiniMax snapshot", "error", err)
		return response, false, false
	}
	if latest == nil {
		return response, true, false
	}
	hasData = true

	response["capturedAt"] = latest.CapturedAt.Format(time.RFC3339)

	buildQuota := func(quota api.MiniMaxModelQuota, summaryModelName string) map[string]interface{} {
		q := map[string]interface{}{
			"name":         quota.ModelName,
			"displayName":  api.MiniMaxDisplayName(quota.ModelName),
			"total":        quota.Total,
			"used":         quota.Used,
			"remaining":    quota.Remain,
			"usagePercent": quota.UsedPercent,
			"status":       minimaxUsageStatus(quota.UsedPercent),
		}
		if quota.ResetAt != nil {
			q["resetAt"] = quota.ResetAt.Format(time.RFC3339)
			putResetCountdown(q, time.Until(*quota.ResetAt))
		}
		if h.minimaxTracker != nil && summaryModelName != "" {
			if summary, err := h.minimaxTracker.UsageSummary(summaryModelName, accountID); err == nil && summary != nil {
				q["currentRate"] = summary.CurrentRate
				q["projectedUsage"] = summary.ProjectedUsage
			}
		}
		return q
	}

	buildWeeklyQuota := func(quota api.MiniMaxModelQuota, displayNameOverride string) map[string]interface{} {
		displayName := "Weekly " + api.MiniMaxDisplayName(quota.ModelName)
		if displayNameOverride != "" {
			displayName = displayNameOverride
		}
		q := map[string]interface{}{
			"name":         "weekly_" + quota.ModelName,
			"displayName":  displayName,
			"total":        quota.WeeklyTotal,
			"used":         quota.WeeklyUsed,
			"remaining":    quota.WeeklyRemain,
			"usagePercent": quota.WeeklyUsedPercent,
			"status":       minimaxUsageStatus(quota.WeeklyUsedPercent),
			"isWeekly":     true,
		}
		if quota.WeeklyResetAt != nil {
			q["resetAt"] = quota.WeeklyResetAt.Format(time.RFC3339)
			putResetCountdown(q, time.Until(*quota.WeeklyResetAt))
		}
		if quota.WeeklyWindowStart != nil {
			q["windowStart"] = quota.WeeklyWindowStart.Format(time.RFC3339)
		}
		if quota.WeeklyWindowEnd != nil {
			q["windowEnd"] = quota.WeeklyWindowEnd.Format(time.RFC3339)
		}
		return q
	}

	groups := latest.GroupByPool()
	dailyQuotas := make([]map[string]interface{}, 0, len(groups))
	weeklyQuotas := make([]map[string]interface{}, 0)
	allShared := len(groups) == 1 && len(groups[0].ModelNames) > 1

	for _, g := range groups {
		displayName := api.MiniMaxGroupDisplayName(g.ModelNames)
		summaryModel := g.ModelNames[0]

		q := buildQuota(g.Quota, summaryModel)
		q["name"] = displayName
		q["displayName"] = displayName
		if len(g.ModelNames) > 1 {
			q["sharedModels"] = g.ModelNames
		}
		dailyQuotas = append(dailyQuotas, q)

		if g.Quota.HasWeeklyQuota && (g.Quota.WeeklyTotal > 0 || g.Quota.WeeklyUsed > 0) {
			weeklyName := "Wkly " + displayName
			wq := buildWeeklyQuota(g.Quota, weeklyName)
			wq["name"] = "wkly_" + displayName
			if len(g.ModelNames) > 1 {
				wq["sharedModels"] = g.ModelNames
			}
			weeklyQuotas = append(weeklyQuotas, wq)
		}
	}

	// All daily quotas first, then all weekly quotas.
	quotas := make([]map[string]interface{}, 0, len(dailyQuotas)+len(weeklyQuotas))
	quotas = append(quotas, dailyQuotas...)
	quotas = append(quotas, weeklyQuotas...)

	response["sharedQuota"] = allShared
	if len(weeklyQuotas) > 0 {
		response["weeklyQuotas"] = weeklyQuotas
	}
	response["quotas"] = quotas
	applyDisplayModeToResponse(response, h.getDisplayMode("minimax"))
	return response, true, hasData
}

func minimaxSharedModelSummary(models []string) string {
	if len(models) == 0 {
		return ""
	}
	short := make([]string, 0, len(models))
	for _, model := range models {
		short = append(short, strings.TrimPrefix(model, "MiniMax-"))
	}
	return strings.Join(short, ", ")
}

func minimaxUsageStatus(usagePercent float64) string {
	switch {
	case usagePercent >= 95:
		return "critical"
	case usagePercent >= 80:
		return "danger"
	case usagePercent >= 50:
		return "warning"
	default:
		return "healthy"
	}
}

func minimaxInsightSeverity(usagePercent float64) string {
	switch minimaxUsageStatus(usagePercent) {
	case "critical":
		return "critical"
	case "danger", "warning":
		return "warning"
	default:
		return "positive"
	}
}

func minimaxStatusLabel(usagePercent float64) string {
	switch minimaxUsageStatus(usagePercent) {
	case "critical":
		return "Critical"
	case "danger":
		return "High"
	case "warning":
		return "Warning"
	default:
		return "Healthy"
	}
}

func minimaxRepresentativeModel(snapshot *api.MiniMaxSnapshot) string {
	if snapshot == nil || len(snapshot.Models) == 0 {
		return ""
	}
	// Prefer a model with an active quota allocation; the response also lists
	// inactive/discontinued models with zero totals that should not represent
	// the account's cycle overview.
	for _, m := range snapshot.Models {
		if m.ModelName != "" && (m.Total > 0 || m.Used > 0) {
			return m.ModelName
		}
	}
	return snapshot.Models[0].ModelName
}

func minimaxIsSharedGroup(groupBy string) bool {
	groupBy = strings.TrimSpace(groupBy)
	if groupBy == "" {
		return false
	}
	return strings.EqualFold(groupBy, minimaxSharedQuotaKey) || strings.EqualFold(groupBy, minimaxSharedQuotaDisplayName)
}

func minimaxSharedCrossQuota(quota *api.MiniMaxModelQuota) store.CrossQuotaEntry {
	if quota == nil {
		return store.CrossQuotaEntry{Name: minimaxSharedQuotaKey}
	}
	return store.CrossQuotaEntry{
		Name:         minimaxSharedQuotaKey,
		Value:        float64(quota.Used),
		Limit:        float64(quota.Total),
		Percent:      quota.UsedPercent,
		StartPercent: 0,
		Delta:        quota.UsedPercent,
	}
}

func minimaxMergedSamplesFromSnapshots(snapshots []*api.MiniMaxSnapshot) []minimaxMergedSample {
	samples := make([]minimaxMergedSample, 0, len(snapshots))
	for _, snap := range snapshots {
		if snap == nil || len(snap.Models) == 0 {
			continue
		}
		var quota *api.MiniMaxModelQuota
		if snap.IsSharedQuota() {
			quota = snap.MergedQuota()
		} else {
			quota = &snap.Models[0]
		}
		if quota == nil {
			continue
		}
		samples = append(samples, minimaxMergedSample{
			CapturedAt:        snap.CapturedAt,
			Used:              quota.Used,
			Remaining:         quota.Remain,
			Total:             quota.Total,
			UsedPercent:       quota.UsedPercent,
			ResetAt:           quota.ResetAt,
			TimeUntilReset:    quota.TimeUntilReset,
			WindowStart:       quota.WindowStart,
			WindowEnd:         quota.WindowEnd,
			HasWeeklyQuota:    quota.HasWeeklyQuota,
			WeeklyUsed:        quota.WeeklyUsed,
			WeeklyRemain:      quota.WeeklyRemain,
			WeeklyTotal:       quota.WeeklyTotal,
			WeeklyUsedPercent: quota.WeeklyUsedPercent,
			WeeklyResetAt:     quota.WeeklyResetAt,
		})
	}
	sort.Slice(samples, func(i, j int) bool {
		return samples[i].CapturedAt.Before(samples[j].CapturedAt)
	})
	return samples
}

func minimaxCurrentWindowSamples(samples []minimaxMergedSample, latest minimaxMergedSample) []minimaxMergedSample {
	if len(samples) == 0 {
		return nil
	}
	filtered := make([]minimaxMergedSample, 0, len(samples))
	for _, sample := range samples {
		if latest.WindowStart != nil && sample.CapturedAt.Before(*latest.WindowStart) {
			continue
		}
		if latest.ResetAt != nil {
			if sample.ResetAt == nil {
				continue
			}
			diff := latest.ResetAt.Sub(*sample.ResetAt)
			if diff < 0 {
				diff = -diff
			}
			if diff > time.Second {
				continue
			}
		}
		filtered = append(filtered, sample)
	}
	if len(filtered) == 0 {
		return samples
	}
	return filtered
}

func minimaxDailyUsage(samples []minimaxMergedSample) []struct {
	day   time.Time
	value float64
} {
	if len(samples) < 2 {
		return nil
	}
	usageByDay := map[time.Time]float64{}
	prev := samples[0]
	for _, sample := range samples[1:] {
		delta := sample.Used - prev.Used
		if delta < 0 {
			prev = sample
			continue
		}
		day := time.Date(sample.CapturedAt.Year(), sample.CapturedAt.Month(), sample.CapturedAt.Day(), 0, 0, 0, 0, time.UTC)
		usageByDay[day] += float64(delta)
		prev = sample
	}
	if len(usageByDay) == 0 {
		return nil
	}
	days := make([]struct {
		day   time.Time
		value float64
	}, 0, len(usageByDay))
	for day, value := range usageByDay {
		days = append(days, struct {
			day   time.Time
			value float64
		}{day: day, value: value})
	}
	sort.Slice(days, func(i, j int) bool { return days[i].day.Before(days[j].day) })
	return days
}

func minimaxTrendDirection(days []struct {
	day   time.Time
	value float64
}) string {
	if len(days) < 2 {
		return "Stable"
	}
	mid := len(days) / 2
	if mid == 0 {
		return "Stable"
	}
	var firstTotal float64
	for _, day := range days[:mid] {
		firstTotal += day.value
	}
	var secondTotal float64
	for _, day := range days[mid:] {
		secondTotal += day.value
	}
	firstAvg := firstTotal / float64(mid)
	secondAvg := secondTotal / float64(len(days)-mid)
	diff := secondAvg - firstAvg
	threshold := 5.0
	if firstAvg > 0 {
		relative := firstAvg * 0.15
		if relative > threshold {
			threshold = relative
		}
	}
	switch {
	case diff > threshold:
		return "Increasing"
	case diff < -threshold:
		return "Decreasing"
	default:
		return "Stable"
	}
}

func minimaxProjectionSummary(projectedUsage, total int) string {
	if total <= 0 {
		return fmt.Sprintf("%d requests", projectedUsage)
	}
	projectedPercent := float64(projectedUsage) / float64(total) * 100
	return fmt.Sprintf("%d/%d (%.1f%%)", projectedUsage, total, projectedPercent)
}

func minimaxUsageRecommendation(projectedUsage, total int, timeToExhaustion, timeUntilReset time.Duration) string {
	if total <= 0 {
		return "Keep collecting data to validate the plan."
	}
	projectedPercent := float64(projectedUsage) / float64(total) * 100
	if timeToExhaustion > 0 && timeUntilReset > 0 && timeToExhaustion < timeUntilReset {
		return "Current rate would exhaust the pool before reset; reduce usage or increase capacity."
	}
	switch {
	case projectedPercent >= 90:
		return "Projected usage is high for this window; monitor closely."
	case projectedPercent >= 60:
		return "Usage is rising but remains within the current plan."
	default:
		return "Current plan remains adequate at the present burn rate."
	}
}

func minimaxBurnStatus(projectedUsage, total int, timeToExhaustion, timeUntilReset time.Duration) string {
	if total <= 0 {
		return "Waiting for enough data to model burn rate."
	}
	projectedPercent := float64(projectedUsage) / float64(total) * 100
	if timeToExhaustion > 0 && timeUntilReset > 0 && timeToExhaustion < timeUntilReset {
		return "Quota exhaustion is projected before the reset window."
	}
	if projectedPercent >= 80 {
		return "Current rate would consume most of the pool before reset."
	}
	if projectedPercent <= 10 {
		return "Current rate is well within the available quota."
	}
	return "Current burn rate remains within the available quota."
}

func (h *Handler) buildMiniMaxCycleOverviewRows(groupBy string, limit int, accountID int64) ([]store.CycleOverviewRow, []string, string, error) {
	if h.store == nil {
		return nil, nil, groupBy, nil
	}
	minimaxAccID := accountID
	if minimaxAccID == 0 {
		minimaxAccID = h.defaultMiniMaxAccountID()
	}
	h.logger.Debug("buildMiniMaxCycleOverviewRows", "groupBy_in", groupBy, "accountID_in", accountID, "minimaxAccID", minimaxAccID)

	isWeeklyView := groupBy == "weekly_all"

	latest, err := h.store.QueryLatestMiniMax(minimaxAccID)
	if err != nil {
		return nil, nil, groupBy, err
	}

	// Resolve the shared display name ("coding_plan") or an empty/weekly request
	// to a concrete representative model. Only prefer the merged "MiniMax-M*"
	// model when the CURRENT plan actually shares a quota pool - otherwise an
	// account that switched to a single percentage-based model (e.g. "general")
	// would keep showing stale cycles from its old per-model plan.
	currentlyShared := latest != nil && latest.IsSharedQuota()
	if groupBy == "" || minimaxIsSharedGroup(groupBy) || isWeeklyView {
		if currentlyShared {
			if cycle, err := h.store.QueryActiveMiniMaxCycle("MiniMax-M*", minimaxAccID); err == nil && cycle != nil {
				groupBy = "MiniMax-M*"
			} else if history, err := h.store.QueryMiniMaxCycleHistory("MiniMax-M*", minimaxAccID, 1); err == nil && len(history) > 0 {
				groupBy = "MiniMax-M*"
			}
		} else if rep := minimaxRepresentativeModel(latest); rep != "" && !isWeeklyView {
			groupBy = rep
		}
	}

	useSharedPath := currentlyShared || groupBy == "MiniMax-M*" || isWeeklyView
	if useSharedPath {
		sourceModel := groupBy // use resolved groupBy (e.g. "MiniMax-M*") as primary
		if sourceModel == "" || minimaxIsSharedGroup(sourceModel) || isWeeklyView {
			// Resolution gave us the shared key ("coding_plan"), the weekly
			// sentinel ("weekly_all"), or nothing. Fall back to a real model
			// name so the cycle query finds data.
			sourceModel = minimaxRepresentativeModel(latest)
		}
		if sourceModel == "" {
			return nil, []string{minimaxSharedQuotaKey}, minimaxSharedQuotaKey, nil
		}
		rows, err := h.store.QueryMiniMaxCycleOverview(sourceModel, limit, minimaxAccID)
		if err != nil {
			return nil, nil, groupBy, err
		}
		mergedRows := make([]store.CycleOverviewRow, 0, len(rows))
		poolNameSet := map[string]bool{}
		for _, row := range rows {
			// Group cross-quota entries by pool (same limit+value = same pool).
			type poolKey struct{ limit, value float64 }
			var poolKeys []poolKey
			pools := map[poolKey]*store.CrossQuotaEntry{}
			poolModels := map[poolKey][]string{}
			for _, cq := range row.CrossQuotas {
				entry := cq
				hasWeeklyPrefix := strings.HasPrefix(strings.ToLower(entry.Name), "weekly_")
				// In 5-hour view, skip weekly entries; in weekly view, skip daily entries.
				if isWeeklyView && !hasWeeklyPrefix {
					continue
				}
				if !isWeeklyView && hasWeeklyPrefix {
					continue
				}
				k := poolKey{entry.Limit, entry.Value}
				if _, ok := pools[k]; !ok {
					poolKeys = append(poolKeys, k)
					pools[k] = &entry
				}
				poolModels[k] = append(poolModels[k], entry.Name)
			}
			crossQuotas := make([]store.CrossQuotaEntry, 0, len(poolKeys))
			var codingQuota *store.CrossQuotaEntry
			for _, k := range poolKeys {
				entry := pools[k]
				displayName := api.MiniMaxGroupDisplayName(poolModels[k])
				entry.Name = displayName
				poolNameSet[displayName] = true
				crossQuotas = append(crossQuotas, *entry)
				if displayName == "Coding" && codingQuota == nil {
					codingQuota = entry
				}
			}
			peakValue := row.PeakValue
			if codingQuota != nil {
				peakValue = codingQuota.Value
			}
			mergedRows = append(mergedRows, store.CycleOverviewRow{
				CycleID:     row.CycleID,
				QuotaType:   minimaxSharedQuotaKey,
				CycleStart:  row.CycleStart,
				CycleEnd:    row.CycleEnd,
				PeakValue:   peakValue,
				TotalDelta:  row.TotalDelta,
				PeakTime:    row.PeakTime,
				CrossQuotas: crossQuotas,
			})
		}
		quotaNames := make([]string, 0, len(poolNameSet))
		for name := range poolNameSet {
			quotaNames = append(quotaNames, name)
		}
		sort.Strings(quotaNames)
		if len(quotaNames) == 0 {
			quotaNames = []string{minimaxSharedQuotaKey}
		}
		return mergedRows, quotaNames, minimaxSharedQuotaKey, nil
	}

	rows, err := h.store.QueryMiniMaxCycleOverview(groupBy, limit, minimaxAccID)
	if err != nil {
		return nil, nil, groupBy, err
	}
	quotaNames := []string{}
	for _, row := range rows {
		if len(row.CrossQuotas) == 0 {
			continue
		}
		for _, cq := range row.CrossQuotas {
			quotaNames = append(quotaNames, cq.Name)
		}
		break
	}
	if len(quotaNames) == 0 {
		quotaNames, _ = h.store.QueryAllMiniMaxModelNames(minimaxAccID)
	}
	return rows, quotaNames, groupBy, nil
}

// historyMiniMax returns MiniMax usage history.
func (h *Handler) historyMiniMax(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	rangeStr := r.URL.Query().Get("range")
	duration, err := parseTimeRange(rangeStr)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	start := now.Add(-duration)
	minimaxAccID := h.parseMiniMaxAccountID(r)
	snapshots, err := h.store.QueryMiniMaxRangeSampled(start, now, minimaxAccID)
	if err != nil {
		h.logger.Error("failed to query MiniMax history", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}

	step := downsampleStep(len(snapshots), maxChartPoints)
	last := len(snapshots) - 1
	response := make([]map[string]interface{}, 0, min(len(snapshots), maxChartPoints))
	for i, snap := range snapshots {
		if step > 1 && i != 0 && i != last && i%step != 0 {
			continue
		}
		entry := map[string]interface{}{
			"capturedAt": snap.CapturedAt.Format(time.RFC3339),
		}
		for _, g := range snap.GroupByPool() {
			displayName := api.MiniMaxGroupDisplayName(g.ModelNames)
			entry[displayName] = g.Quota.UsedPercent
			if g.Quota.HasWeeklyQuota && g.Quota.WeeklyTotal > 0 {
				entry["Wkly "+displayName] = g.Quota.WeeklyUsedPercent
			}
		}
		response = append(response, entry)
	}
	respondJSON(w, http.StatusOK, response)
}

// cyclesMiniMax returns cycle-like series data for one MiniMax model.
func (h *Handler) cyclesMiniMax(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}

	minimaxAccID := h.parseMiniMaxAccountID(r)
	modelName := r.URL.Query().Get("type")
	latest, err := h.store.QueryLatestMiniMax(minimaxAccID)
	if err != nil {
		h.logger.Error("failed to query latest MiniMax snapshot", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	sharedQuota := latest != nil && latest.IsSharedQuota()
	if sharedQuota && (modelName == "" || minimaxIsSharedGroup(modelName)) {
		rangeDur := parseInsightsRange(r.URL.Query().Get("range"))
		since := time.Now().UTC().Add(-rangeDur)
		snapshots, queryErr := h.store.QueryMiniMaxRange(since, time.Now().UTC(), minimaxAccID, minimaxInsightSampleLimit)
		if queryErr != nil {
			h.logger.Error("failed to query MiniMax shared usage series", "error", queryErr)
			respondError(w, http.StatusInternalServerError, "failed to query cycles")
			return
		}
		samples := minimaxMergedSamplesFromSnapshots(snapshots)
		response := make([]map[string]interface{}, 0, len(samples))
		for i, sample := range samples {
			var delta float64
			if i > 0 {
				prev := samples[i-1]
				if d := sample.UsedPercent - prev.UsedPercent; d > 0 {
					delta = d
				}
			}
			var cycleEnd interface{}
			if i < len(samples)-1 {
				cycleEnd = samples[i+1].CapturedAt.Format(time.RFC3339)
			}
			response = append(response, map[string]interface{}{
				"id":              i + 1,
				"modelName":       minimaxSharedQuotaDisplayName,
				"cycleStart":      sample.CapturedAt.Format(time.RFC3339),
				"cycleEnd":        cycleEnd,
				"peakUtilization": sample.UsedPercent,
				"totalDelta":      delta,
			})
		}
		for i, j := 0, len(response)-1; i < j; i, j = i+1, j-1 {
			response[i], response[j] = response[j], response[i]
		}
		respondJSON(w, http.StatusOK, response)
		return
	}

	if modelName == "" {
		models, err := h.store.QueryAllMiniMaxModelNames(minimaxAccID)
		if err != nil || len(models) == 0 {
			respondJSON(w, http.StatusOK, []interface{}{})
			return
		}
		modelName = models[0]
	}

	rangeDur := parseInsightsRange(r.URL.Query().Get("range"))
	since := time.Now().UTC().Add(-rangeDur)

	points, err := h.store.QueryMiniMaxUsageSeries(modelName, since, minimaxAccID)
	if err != nil {
		h.logger.Error("failed to query MiniMax usage series", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycles")
		return
	}

	response := make([]map[string]interface{}, 0, len(points))
	for i, pt := range points {
		usagePercent := 0.0
		if pt.Total > 0 {
			usagePercent = float64(pt.Used) / float64(pt.Total) * 100
		}
		var delta float64
		if i > 0 {
			prev := points[i-1]
			prevPercent := 0.0
			if prev.Total > 0 {
				prevPercent = float64(prev.Used) / float64(prev.Total) * 100
			}
			if d := usagePercent - prevPercent; d > 0 {
				delta = d
			}
		}
		var cycleEnd interface{}
		if i < len(points)-1 {
			cycleEnd = points[i+1].CapturedAt.Format(time.RFC3339)
		}
		response = append(response, map[string]interface{}{
			"id":              i + 1,
			"modelName":       modelName,
			"cycleStart":      pt.CapturedAt.Format(time.RFC3339),
			"cycleEnd":        cycleEnd,
			"peakUtilization": usagePercent,
			"totalDelta":      delta,
		})
	}
	for i, j := 0, len(response)-1; i < j; i, j = i+1, j-1 {
		response[i], response[j] = response[j], response[i]
	}
	respondJSON(w, http.StatusOK, response)
}

func minimaxCycleToMap(cycle *store.MiniMaxResetCycle) map[string]interface{} {
	result := map[string]interface{}{
		"id":         cycle.ID,
		"modelName":  cycle.ModelName,
		"cycleStart": cycle.CycleStart.Format(time.RFC3339),
		"cycleEnd":   nil,
		"peakUsed":   cycle.PeakUsed,
		"totalDelta": cycle.TotalDelta,
	}
	if cycle.CycleEnd != nil {
		result["cycleEnd"] = cycle.CycleEnd.Format(time.RFC3339)
	}
	if cycle.ResetAt != nil {
		result["resetAt"] = cycle.ResetAt.Format(time.RFC3339)
	}
	return result
}

// summaryMiniMax returns MiniMax usage summary.
func (h *Handler) summaryMiniMax(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, h.buildMiniMaxSummaryMap(h.parseMiniMaxAccountID(r)))
}

func (h *Handler) buildMiniMaxSummaryMap(accountID int64) map[string]interface{} {
	response := map[string]interface{}{}
	if h.minimaxTracker == nil || h.store == nil {
		return response
	}
	minimaxAccID := accountID
	if minimaxAccID == 0 {
		minimaxAccID = h.defaultMiniMaxAccountID()
	}
	latest, err := h.store.QueryLatestMiniMax(minimaxAccID)
	if err != nil || latest == nil {
		return response
	}
	if latest.IsSharedQuota() {
		summary, err := h.minimaxTracker.UsageSummary(latest.Models[0].ModelName, minimaxAccID)
		if err != nil || summary == nil {
			return response
		}
		item := buildMiniMaxSummaryResponse(summary)
		item["modelName"] = minimaxSharedQuotaDisplayName
		item["displayName"] = minimaxSharedQuotaDisplayName
		response["coding_plan"] = item
		return response
	}
	for _, model := range latest.Models {
		if summary, err := h.minimaxTracker.UsageSummary(model.ModelName, minimaxAccID); err == nil && summary != nil {
			response[model.ModelName] = buildMiniMaxSummaryResponse(summary)
		}
	}
	return response
}

func buildMiniMaxSummaryResponse(summary *tracker.MiniMaxSummary) map[string]interface{} {
	result := map[string]interface{}{
		"modelName":       summary.ModelName,
		"total":           summary.Total,
		"currentUsed":     summary.CurrentUsed,
		"currentRemain":   summary.CurrentRemain,
		"usagePercent":    summary.UsagePercent,
		"currentRate":     summary.CurrentRate,
		"projectedUsage":  summary.ProjectedUsage,
		"completedCycles": summary.CompletedCycles,
		"avgPerCycle":     summary.AvgPerCycle,
		"peakCycle":       summary.PeakCycle,
		"totalTracked":    summary.TotalTracked,
		"trackingSince":   nil,
	}
	if summary.ResetAt != nil {
		result["resetAt"] = summary.ResetAt.Format(time.RFC3339)
		putResetCountdown(result, summary.TimeUntilReset)
	}
	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}
	return result
}

// insightsMiniMax returns MiniMax insights.
func (h *Handler) insightsMiniMax(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildMiniMaxInsights(h.parseMiniMaxAccountID(r), hidden, rangeDur))
}

func (h *Handler) buildMiniMaxInsights(accountID int64, hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	if h.store == nil {
		return resp
	}
	minimaxAccID := accountID
	if minimaxAccID == 0 {
		minimaxAccID = h.defaultMiniMaxAccountID()
	}
	latest, err := h.store.QueryLatestMiniMax(minimaxAccID)
	markPartial(&resp.partial, err)
	if err != nil || latest == nil || len(latest.Models) == 0 {
		resp.Insights = append(resp.Insights, insightItem{
			Type: "info", Severity: "info", Title: "Getting Started",
			Desc: "Keep onWatch running to collect MiniMax usage data. Insights will appear after a few snapshots.",
		})
		return resp
	}

	if latest.IsSharedQuota() {
		merged := latest.MergedQuota()
		if merged == nil {
			return resp
		}
		rangeWindow := rangeDur
		if rangeWindow < 7*24*time.Hour {
			rangeWindow = 7 * 24 * time.Hour
		}
		now := time.Now().UTC()
		snapshots, err := h.store.QueryMiniMaxRange(now.Add(-rangeWindow), now, minimaxAccID, minimaxInsightSampleLimit)
		markPartial(&resp.partial, err)
		if err != nil {
			h.logger.Error("failed to query MiniMax snapshots for insights", "error", err)
		}
		samples := minimaxMergedSamplesFromSnapshots(snapshots)
		currentSample := minimaxMergedSample{
			CapturedAt:        latest.CapturedAt,
			Used:              merged.Used,
			Remaining:         merged.Remain,
			Total:             merged.Total,
			UsedPercent:       merged.UsedPercent,
			ResetAt:           merged.ResetAt,
			TimeUntilReset:    merged.TimeUntilReset,
			WindowStart:       merged.WindowStart,
			WindowEnd:         merged.WindowEnd,
			HasWeeklyQuota:    merged.HasWeeklyQuota,
			WeeklyUsed:        merged.WeeklyUsed,
			WeeklyRemain:      merged.WeeklyRemain,
			WeeklyTotal:       merged.WeeklyTotal,
			WeeklyUsedPercent: merged.WeeklyUsedPercent,
			WeeklyResetAt:     merged.WeeklyResetAt,
		}
		if len(samples) == 0 {
			samples = append(samples, currentSample)
		}

		windowSamples := minimaxCurrentWindowSamples(samples, currentSample)
		currentRate := 0.0
		if len(windowSamples) >= 2 {
			first := windowSamples[0]
			last := windowSamples[len(windowSamples)-1]
			if deltaUsed := last.Used - first.Used; deltaUsed > 0 {
				if elapsed := last.CapturedAt.Sub(first.CapturedAt); elapsed > 0 {
					currentRate = float64(deltaUsed) / elapsed.Hours()
				}
			}
		}

		projectedUsage := merged.Used
		projectedPercent := merged.UsedPercent
		if merged.Total > 0 && merged.TimeUntilReset > 0 && currentRate > 0 {
			projected := float64(merged.Used) + (currentRate * merged.TimeUntilReset.Hours())
			if projected > float64(merged.Total) {
				projected = float64(merged.Total)
			}
			if projected < 0 {
				projected = 0
			}
			projectedUsage = int(projected + 0.5)
			projectedPercent = (float64(projectedUsage) / float64(merged.Total)) * 100
		}

		timeToExhaustion := time.Duration(0)
		if merged.Remain > 0 && currentRate > 0 {
			hoursToExhaustion := float64(merged.Remain) / currentRate
			if hoursToExhaustion > 0 {
				timeToExhaustion = time.Duration(hoursToExhaustion * float64(time.Hour))
			}
		}

		dailyUsage := minimaxDailyUsage(samples)
		avgDailyUsage := 0.0
		peakUsage := 0
		var peakDate time.Time
		if len(dailyUsage) > 0 {
			totalUsage := 0.0
			for _, day := range dailyUsage {
				totalUsage += day.value
				if int(day.value+0.5) > peakUsage {
					peakUsage = int(day.value + 0.5)
					peakDate = day.day
				}
			}
			avgDailyUsage = totalUsage / float64(len(dailyUsage))
		}
		trendDirection := minimaxTrendDirection(dailyUsage)

		lastCyclePercent := 0.0
		if sourceModel := minimaxRepresentativeModel(latest); sourceModel != "" {
			if history, err := h.store.QueryMiniMaxCycleHistory(sourceModel, minimaxAccID, 1); err == nil && len(history) > 0 && merged.Total > 0 {
				lastCyclePercent = (float64(history[0].TotalDelta) / float64(merged.Total)) * 100
			}
		}

		resetText := "--"
		if merged.TimeUntilReset > 0 {
			resetText = formatDuration(merged.TimeUntilReset)
		}
		burnRateText := fmt.Sprintf("%.1f/hr", currentRate)
		recommendation := minimaxUsageRecommendation(projectedUsage, merged.Total, timeToExhaustion, merged.TimeUntilReset)

		resp.Stats = append(resp.Stats,
			insightStat{Value: fmt.Sprintf("%d / %d", merged.Used, merged.Total), Label: "Current Usage", Sublabel: fmt.Sprintf("%d remaining", merged.Remain)},
			insightStat{Value: burnRateText, Label: "Burn Rate", Sublabel: "Projected " + minimaxProjectionSummary(projectedUsage, merged.Total)},
			insightStat{Value: resetText, Label: "Resets In"},
			insightStat{Value: fmt.Sprintf("%.1f%%", merged.UsedPercent), Label: "Current Status", Sublabel: minimaxStatusLabel(merged.UsedPercent)},
		)

		if !hidden["shared_status"] {
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "shared_status",
				Type:     "factual",
				Severity: minimaxInsightSeverity(merged.UsedPercent),
				Title:    fmt.Sprintf("%s: %s", minimaxSharedQuotaDisplayName, minimaxStatusLabel(merged.UsedPercent)),
				Metric:   fmt.Sprintf("%.1f%% used", merged.UsedPercent),
				Sublabel: "Shared quota pool",
				Desc: fmt.Sprintf(
					"%d of %d requests used, %d remaining. Pool resets in %s.",
					merged.Used,
					merged.Total,
					merged.Remain,
					resetText,
				),
			})
		}
		if !hidden["burn_rate"] {
			exhaustionText := "No exhaustion projected at the current rate."
			if timeToExhaustion > 0 {
				exhaustionText = "Estimated exhaustion in " + formatDuration(timeToExhaustion) + "."
			}
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "burn_rate",
				Type:     "trend",
				Severity: minimaxInsightSeverity(projectedPercent),
				Title:    "Burn Rate Analysis",
				Metric:   burnRateText,
				Sublabel: "Projected " + minimaxProjectionSummary(projectedUsage, merged.Total),
				Desc:     fmt.Sprintf("%s %s", minimaxBurnStatus(projectedUsage, merged.Total, timeToExhaustion, merged.TimeUntilReset), exhaustionText),
			})
		}
		if !hidden["trend"] {
			trendDesc := "Need more historical samples to measure the usage trend."
			if len(dailyUsage) > 0 {
				peakText := "no peak day recorded yet"
				if !peakDate.IsZero() {
					peakText = fmt.Sprintf("peak day %s with %d requests", peakDate.Format("Jan 2"), peakUsage)
				}
				trendDesc = fmt.Sprintf("Average daily usage is %.0f requests, with %s.", avgDailyUsage, peakText)
			}
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "trend",
				Type:     "trend",
				Severity: "info",
				Title:    "Usage Trend (7d)",
				Metric:   trendDirection,
				Sublabel: fmt.Sprintf("%.0f/day average", avgDailyUsage),
				Desc:     trendDesc,
			})
		}
		if !hidden["efficiency"] {
			comparisonText := "No completed prior cycle recorded yet."
			if lastCyclePercent > 0 {
				comparisonText = fmt.Sprintf("Last completed cycle used %.1f%% of the pool.", lastCyclePercent)
			}
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "efficiency",
				Type:     "recommendation",
				Severity: "info",
				Title:    "Quota Efficiency",
				Metric:   fmt.Sprintf("%.1f%% this cycle", merged.UsedPercent),
				Sublabel: recommendation,
				Desc:     comparisonText,
			})
		}
		// Weekly quota insight - only for accounts with weekly limits.
		if !hidden["ratio_5h_weekly"] && merged.HasWeeklyQuota && merged.WeeklyTotal > 0 {
			ratio := 0.0
			if merged.WeeklyUsedPercent > 0 {
				ratio = merged.UsedPercent / merged.WeeklyUsedPercent
			}
			weeklyResetText := "--"
			if merged.WeeklyTimeUntilReset > 0 {
				weeklyResetText = formatDuration(merged.WeeklyTimeUntilReset)
			}
			resp.Insights = append(resp.Insights, insightItem{
				Key:      "ratio_5h_weekly",
				Type:     "factual",
				Severity: minimaxInsightSeverity(merged.WeeklyUsedPercent),
				Title:    "5-Hour vs Weekly",
				Metric:   fmt.Sprintf("%.1f%% weekly", merged.WeeklyUsedPercent),
				Sublabel: fmt.Sprintf("1%% weekly ~ %.0f%% of 5-hr", ratio),
				Desc: fmt.Sprintf(
					"Weekly quota: %d of %d used (%d remaining). Resets in %s. "+
						"Current interval at %.1f%%, weekly at %.1f%%.",
					merged.WeeklyUsed, merged.WeeklyTotal, merged.WeeklyRemain,
					weeklyResetText, merged.UsedPercent, merged.WeeklyUsedPercent,
				),
			})
		}
		return resp
	}

	var totalCap, totalUsed int
	var maxPct float64
	for _, m := range latest.Models {
		totalCap += m.Total
		totalUsed += m.Used
		if m.UsedPercent > maxPct {
			maxPct = m.UsedPercent
		}
	}
	avgPct := 0.0
	if len(latest.Models) > 0 {
		for _, m := range latest.Models {
			avgPct += m.UsedPercent
		}
		avgPct /= float64(len(latest.Models))
	}

	resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%d", len(latest.Models)), Label: "Active Models"})
	resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%.1f%%", avgPct), Label: "Average Utilization"})
	resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%.1f%%", maxPct), Label: "Peak Utilization"})
	if totalCap > 0 {
		resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%d/%d", totalUsed, totalCap), Label: "Total Usage"})
	} else {
		resp.Stats = append(resp.Stats, insightStat{Value: fmt.Sprintf("%d", totalUsed), Label: "Total Usage"})
	}

	if !hidden["trend"] {
		resp.Insights = append(resp.Insights, insightItem{
			Key: "trend", Type: "trend", Severity: "info",
			Title:  "Range",
			Metric: fmt.Sprintf("%dd", int(rangeDur.Hours()/24)),
			Desc:   "Trend analytics are based on recent MiniMax snapshot history.",
		})
	}
	if !hidden["coverage"] {
		resp.Insights = append(resp.Insights, insightItem{
			Key: "coverage", Type: "info", Severity: "info",
			Title:  "Data Coverage",
			Metric: latest.CapturedAt.Format("2006-01-02 15:04"),
			Desc:   "Current insight sample is generated from the latest MiniMax capture.",
		})
	}

	for _, m := range latest.Models {
		if m.UsedPercent < 80 {
			continue
		}
		resp.Insights = append(resp.Insights, insightItem{
			Key:      "model_" + m.ModelName,
			Type:     "recommendation",
			Severity: map[bool]string{true: "critical", false: "warning"}[m.UsedPercent >= 95],
			Title:    "High Utilization: " + api.MiniMaxDisplayName(m.ModelName),
			Metric:   fmt.Sprintf("%.1f%%", m.UsedPercent),
			Desc:     fmt.Sprintf("%s has used %d of %d requests in the current window.", api.MiniMaxDisplayName(m.ModelName), m.Used, m.Total),
		})
	}

	return resp
}

// cycleOverviewMiniMax returns MiniMax cycle overview.
func (h *Handler) cycleOverviewMiniMax(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}
	groupBy := r.URL.Query().Get("groupBy")
	limit := parseCycleOverviewLimit(r)
	rows, quotaNames, resolvedGroupBy, err := h.buildMiniMaxCycleOverviewRows(groupBy, limit, h.parseMiniMaxAccountID(r))
	if err != nil {
		h.logger.Error("failed to query MiniMax cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    resolvedGroupBy,
		"provider":   "minimax",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

func (h *Handler) summaryCodex(w http.ResponseWriter, r *http.Request) {
	accountID := parseCodexAccountID(r)
	respondJSON(w, http.StatusOK, h.buildCodexSummaryMap(accountID))
}

func (h *Handler) buildCodexSummaryMap(accountID int64) map[string]interface{} {
	response := map[string]interface{}{}
	if h.codexTracker == nil || h.store == nil {
		return response
	}
	latest, err := h.store.QueryLatestCodex(accountID)
	if err != nil || latest == nil {
		return response
	}
	for _, q := range latest.Quotas {
		if summary, err := h.codexTracker.UsageSummary(accountID, q.Name); err == nil && summary != nil {
			response[q.Name] = buildCodexSummaryResponse(summary)
		}
	}
	return response
}

func buildCodexSummaryResponse(summary *tracker.CodexSummary) map[string]interface{} {
	result := map[string]interface{}{
		"quotaName":       summary.QuotaName,
		"currentUtil":     summary.CurrentUtil,
		"currentRate":     summary.CurrentRate,
		"projectedUtil":   summary.ProjectedUtil,
		"completedCycles": summary.CompletedCycles,
		"avgPerCycle":     summary.AvgPerCycle,
		"peakCycle":       summary.PeakCycle,
		"totalTracked":    summary.TotalTracked,
		"trackingSince":   nil,
	}
	if summary.ResetsAt != nil {
		result["resetsAt"] = summary.ResetsAt.Format(time.RFC3339)
		// A reset already in the past reads as "reset due" rather than the
		// perpetual "Resetting..." that formatDuration would produce (#147).
		if summary.TimeUntilReset < 0 {
			result["timeUntilReset"] = "reset due"
			result["resetElapsed"] = true
		} else {
			result["timeUntilReset"] = formatDuration(summary.TimeUntilReset)
		}
	}
	if !summary.TrackingSince.IsZero() {
		result["trackingSince"] = summary.TrackingSince.Format(time.RFC3339)
	}
	return result
}

func (h *Handler) insightsCodex(w http.ResponseWriter, r *http.Request, rangeDur time.Duration) {
	accountID := parseCodexAccountID(r)
	hidden := h.getHiddenInsightKeys()
	respondInsights(w, h.buildCodexInsights(accountID, hidden, rangeDur))
}

func (h *Handler) buildCodexInsights(accountID int64, hidden map[string]bool, rangeDur time.Duration) insightsResponse {
	resp := insightsResponse{Stats: []insightStat{}, Insights: []insightItem{}}
	_ = rangeDur
	if h.store == nil {
		return resp
	}
	latest, err := h.store.QueryLatestCodex(accountID)
	markPartial(&resp.partial, err)
	if err != nil || latest == nil {
		resp.Insights = append(resp.Insights, insightItem{Type: "info", Severity: "info", Title: "Getting Started", Desc: "Keep onWatch running to collect Codex usage data. Insights will appear after a few snapshots."})
		return resp
	}
	normalizedLatest := *latest
	normalizedLatest.Quotas = codexNormalizeQuotasForPlan(latest.PlanType, latest.Quotas)

	quotaNames, _ := h.store.QueryAllCodexQuotaNames()
	summaries := map[string]*tracker.CodexSummary{}
	if h.codexTracker != nil {
		for _, name := range quotaNames {
			if s, err := h.codexTracker.UsageSummary(accountID, name); err == nil && s != nil {
				normalizedName := codexNormalizedQuotaName(latest.PlanType, name)
				if existing, exists := summaries[normalizedName]; !exists || existing == nil {
					summaries[normalizedName] = s
				}
			}
		}
	}

	// Stats cards: keep non-duplicate metadata only.
	if latest.PlanType != "" {
		resp.Stats = append(resp.Stats, insightStat{
			Value: codexPlanLabel(latest.PlanType),
			Label: "Plan",
		})
	}

	// Replace "Last Sample" with historical behavior metrics.
	windowStart := time.Now().UTC().Add(-30 * 24 * time.Hour)
	primaryQuotaName := "five_hour"
	primaryQuotaLabel := api.CodexDisplayName(primaryQuotaName)
	if codexIsFreePlan(latest.PlanType) {
		primaryQuotaName = "seven_day"
		primaryQuotaLabel = api.CodexDisplayName(primaryQuotaName)
	}

	primaryCycles, err := h.store.QueryCodexCyclesSince(accountID, primaryQuotaName, windowStart)
	markPartial(&resp.partial, err)
	if codexIsFreePlan(latest.PlanType) && (err != nil || len(primaryCycles) == 0) {
		if legacyCycles, legacyErr := h.store.QueryCodexCyclesSince(accountID, "five_hour", windowStart); legacyErr == nil {
			primaryCycles = legacyCycles
			err = nil
		}
	}
	if err == nil && len(primaryCycles) > 0 {
		var totalDelta float64
		var peak float64
		for _, c := range primaryCycles {
			totalDelta += c.TotalDelta
			if c.PeakUtilization > peak {
				peak = c.PeakUtilization
			}
		}
		resp.Stats = append(resp.Stats, insightStat{
			Value:    fmt.Sprintf("%.1f%%", totalDelta/float64(len(primaryCycles))),
			Label:    fmt.Sprintf("Average %s Usage/Cycle", primaryQuotaLabel),
			Sublabel: fmt.Sprintf("%d cycles (30d)", len(primaryCycles)),
		})
		resp.Stats = append(resp.Stats, insightStat{
			Value: fmt.Sprintf("%.1f%%", peak),
			Label: fmt.Sprintf("%s Peak (30d)", primaryQuotaLabel),
		})
	} else if active, err := h.store.QueryActiveCodexCycle(accountID, primaryQuotaName); err == nil && active != nil {
		resp.Stats = append(resp.Stats, insightStat{
			Value:    fmt.Sprintf("%.1f%%", active.TotalDelta),
			Label:    fmt.Sprintf("%s Delta (Current)", primaryQuotaLabel),
			Sublabel: fmt.Sprintf("peak %.1f%%", active.PeakUtilization),
		})
		resp.Stats = append(resp.Stats, insightStat{
			Value: fmt.Sprintf("%.1f%%", active.PeakUtilization),
			Label: fmt.Sprintf("%s Peak (Current)", primaryQuotaLabel),
		})
	} else if codexIsFreePlan(latest.PlanType) {
		if legacyActive, legacyErr := h.store.QueryActiveCodexCycle(accountID, "five_hour"); legacyErr == nil && legacyActive != nil {
			resp.Stats = append(resp.Stats, insightStat{
				Value:    fmt.Sprintf("%.1f%%", legacyActive.TotalDelta),
				Label:    fmt.Sprintf("%s Delta (Current)", primaryQuotaLabel),
				Sublabel: fmt.Sprintf("peak %.1f%%", legacyActive.PeakUtilization),
			})
			resp.Stats = append(resp.Stats, insightStat{
				Value: fmt.Sprintf("%.1f%%", legacyActive.PeakUtilization),
				Label: fmt.Sprintf("%s Peak (Current)", primaryQuotaLabel),
			})
		}
	}

	quotaByName := map[string]*api.CodexQuota{}
	for i := range normalizedLatest.Quotas {
		quotaByName[normalizedLatest.Quotas[i].Name] = &normalizedLatest.Quotas[i]
	}

	// Keep explicit burn-rate insights using proper display names.
	if !hidden["forecast_five_hour"] && !codexIsFreePlan(latest.PlanType) {
		if q := quotaByName["five_hour"]; q != nil {
			displayName := api.CodexDisplayName("five_hour")
			resp.Insights = append(resp.Insights, buildCodexQuotaBurnRateInsight("forecast_five_hour", displayName+" Burn Rate", q, summaries["five_hour"]))
		}
	}
	if !hidden["forecast_seven_day"] {
		if q := quotaByName["seven_day"]; q != nil {
			displayName := api.CodexDisplayName("seven_day")
			resp.Insights = append(resp.Insights, buildCodexQuotaBurnRateInsight("forecast_seven_day", displayName+" Burn Rate", q, summaries["seven_day"]))
		}
	}

	if !hidden["forecast_code_review"] {
		if reviewInsight, ok := h.buildCodexReviewPaceInsight(&normalizedLatest, summaries); ok {
			resp.Insights = append(resp.Insights, reviewInsight)
		}
	}

	// Weekly pace insight (inspired by CodexBar's "on pace/deficit/reserve" model).
	if !hidden["weekly_pace"] {
		if paceInsight, ok := h.buildCodexWeeklyPaceInsight(&normalizedLatest, summaries); ok {
			resp.Insights = append(resp.Insights, paceInsight)
		}
	}

	if len(resp.Insights) == 0 {
		resp.Insights = append(resp.Insights, insightItem{
			Type:     "info",
			Severity: "info",
			Title:    "Collecting Insights",
			Desc:     "Keep onWatch running to collect enough Codex history for burn-rate and pace analytics.",
		})
	}

	return resp
}

func codexPlanLabel(plan string) string {
	if plan == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "pro":
		return "Pro (More)"
	case "prolite":
		return "Pro"
	case "promax":
		return "Pro (Max)"
	}
	plan = strings.ReplaceAll(plan, "_", " ")
	parts := strings.Fields(plan)
	for i := range parts {
		if len(parts[i]) == 0 {
			continue
		}
		parts[i] = strings.ToUpper(parts[i][:1]) + strings.ToLower(parts[i][1:])
	}
	return strings.Join(parts, " ")
}

const codexProUsageSourceNote = "Pro (More) weekly usage comes from Codex's usage API. Codex CLI /status may show a different effective percentage; onWatch displays the API-reported value unchanged."

func codexUsageSourceNote(planType string) string {
	if strings.EqualFold(strings.TrimSpace(planType), "pro") {
		return codexProUsageSourceNote
	}
	return ""
}

func codexQuotaInsightLabel(name string) string {
	switch name {
	case "five_hour":
		return "Short Window"
	case "seven_day":
		return "Weekly Window"
	default:
		return api.CodexDisplayName(name)
	}
}

func buildCodexQuotaBurnRateInsight(key string, title string, quota *api.CodexQuota, summary *tracker.CodexSummary) insightItem {
	projected := quota.Utilization
	if summary != nil && summary.ProjectedUtil > projected {
		projected = summary.ProjectedUtil
	}
	sublabel := fmt.Sprintf("~%.0f%% by reset", projected)

	if summary != nil && summary.CurrentRate > 0.01 {
		desc := fmt.Sprintf("Currently at %.0f%%. At this rate, projected %.0f%% by reset.", quota.Utilization, projected)
		if summary.ResetsAt != nil && summary.TimeUntilReset > 0 {
			desc = fmt.Sprintf("Currently at %.0f%%. At this rate, projected %.0f%% by reset in %s.", quota.Utilization, projected, formatDuration(summary.TimeUntilReset))
		}
		return insightItem{
			Key:      key,
			Type:     "forecast",
			Severity: codexInsightSeverity(quota.Utilization),
			Title:    title,
			Metric:   fmt.Sprintf("%.1f%%/hr", summary.CurrentRate),
			Sublabel: sublabel,
			Desc:     desc,
		}
	}

	return insightItem{
		Key:      key,
		Type:     "info",
		Severity: "info",
		Title:    title,
		Metric:   "Analyzing...",
		Sublabel: sublabel,
		Desc:     fmt.Sprintf("Currently at %.0f%%. Collecting more snapshots to estimate burn rate and refine reset projection.", quota.Utilization),
	}
}

func (h *Handler) buildCodexReviewPaceInsight(latest *api.CodexSnapshot, summaries map[string]*tracker.CodexSummary) (insightItem, bool) {
	var reviewQuota *api.CodexQuota
	for i := range latest.Quotas {
		if latest.Quotas[i].Name == "code_review" {
			reviewQuota = &latest.Quotas[i]
			break
		}
	}
	if reviewQuota == nil {
		return insightItem{}, false
	}

	remaining := 100 - reviewQuota.Utilization
	if remaining < 0 {
		remaining = 0
	}

	item := insightItem{
		Key:      "forecast_code_review",
		Type:     "forecast",
		Title:    "Review Request Pace",
		Sublabel: fmt.Sprintf("%.0f%% remaining", remaining),
	}

	summary := summaries["code_review"]
	if summary == nil || summary.CurrentRate <= 0.01 {
		item.Severity = "info"
		item.Metric = "Analyzing..."
		item.Desc = fmt.Sprintf("%.0f%% remaining. Collecting more snapshots to estimate review request pace.", remaining)
		return item, true
	}

	projected := reviewQuota.Utilization
	if summary.ProjectedUtil > projected {
		projected = summary.ProjectedUtil
	}
	item.Severity = codexRemainingStatus(remaining)
	item.Metric = fmt.Sprintf("%.1f%%/hr", summary.CurrentRate)
	item.Sublabel = fmt.Sprintf("~%.0f%% by reset", projected)
	item.Desc = fmt.Sprintf("%.0f%% remaining. At this pace, projected %.0f%% used by reset.", remaining, projected)
	if summary.ResetsAt != nil && summary.TimeUntilReset > 0 {
		item.Desc = fmt.Sprintf(
			"%.0f%% remaining. At this pace, projected %.0f%% used by reset in %s.",
			remaining,
			projected,
			formatDuration(summary.TimeUntilReset),
		)
	}

	return item, true
}

// isWorkDay returns whether the given weekday is a work day for the mode.
func isWorkDay(wd time.Weekday, mode string) bool {
	switch mode {
	case "5-day":
		return wd != time.Saturday && wd != time.Sunday
	case "6-day":
		return wd != time.Sunday
	default:
		return true
	}
}

// countWorkTime returns fractional work days in [from, to).
// Full work days contribute 1.0; partial days contribute the elapsed fraction.
// Non-work days contribute 0. Window is always <=7 days.
func countWorkTime(from, to time.Time, mode string) float64 {
	dayDur := 24 * time.Hour
	total := 0.0
	for d := from; d.Before(to); d = d.Add(dayDur) {
		if !isWorkDay(d.Weekday(), mode) {
			continue
		}
		dayEnd := d.Add(dayDur)
		if dayEnd.After(to) {
			total += to.Sub(d).Seconds() / dayDur.Seconds()
		} else {
			total += 1.0
		}
	}
	return total
}

func (h *Handler) buildCodexWeeklyPaceInsight(latest *api.CodexSnapshot, summaries map[string]*tracker.CodexSummary) (insightItem, bool) {
	var weeklyQuota *api.CodexQuota
	for i := range latest.Quotas {
		if latest.Quotas[i].Name == "seven_day" {
			weeklyQuota = &latest.Quotas[i]
			break
		}
	}
	if weeklyQuota == nil || weeklyQuota.ResetsAt == nil {
		return insightItem{}, false
	}

	now := time.Now()
	window := 7 * 24 * time.Hour
	timeUntilReset := weeklyQuota.ResetsAt.Sub(now)
	if timeUntilReset <= 0 || timeUntilReset > window {
		return insightItem{}, false
	}

	// Compute expected pace based on configured mode.
	paceMode := h.getCodexPaceMode()
	var expectedUsed float64
	todayIsOff := false
	if paceMode == "5-day" || paceMode == "6-day" {
		windowStart := weeklyQuota.ResetsAt.Add(-window)
		totalWork := countWorkTime(windowStart, *weeklyQuota.ResetsAt, paceMode)
		elapsedWork := countWorkTime(windowStart, now, paceMode)
		if totalWork > 0 {
			expectedUsed = (elapsedWork / totalWork) * 100
		} else {
			// Fallback to calendar if no work days in window.
			elapsed := window - timeUntilReset
			expectedUsed = (elapsed.Seconds() / window.Seconds()) * 100
		}
		todayIsOff = !isWorkDay(now.Weekday(), paceMode)
	} else {
		elapsed := window - timeUntilReset
		expectedUsed = (elapsed.Seconds() / window.Seconds()) * 100
	}

	delta := weeklyQuota.Utilization - expectedUsed
	if delta < 0 {
		delta = -delta
	}

	item := insightItem{
		Key:      "weekly_pace",
		Type:     "trend",
		Severity: "info",
		Title:    "Weekly Pace",
	}

	// Mode suffix for description clarity.
	modeSuffix := ""
	if paceMode == "5-day" || paceMode == "6-day" {
		modeSuffix = fmt.Sprintf(" [%s]", paceMode)
	}

	rawDelta := weeklyQuota.Utilization - expectedUsed
	switch {
	case rawDelta >= -2 && rawDelta <= 2:
		item.Metric = "On pace"
		item.Severity = "positive"
		item.Desc = fmt.Sprintf("Weekly usage is tracking expected pace (%.0f%% used vs %.0f%% expected by now).%s", weeklyQuota.Utilization, expectedUsed, modeSuffix)
	case rawDelta > 2:
		item.Metric = fmt.Sprintf("%.0f%% over pace", rawDelta)
		item.Severity = "warning"
		item.Desc = fmt.Sprintf("Weekly usage is ahead of pace (%.0f%% used vs %.0f%% expected by now).%s", weeklyQuota.Utilization, expectedUsed, modeSuffix)
	default:
		item.Metric = fmt.Sprintf("%.0f%% in reserve", delta)
		item.Severity = "positive"
		item.Desc = fmt.Sprintf("Weekly usage is below pace (%.0f%% used vs %.0f%% expected by now).%s", weeklyQuota.Utilization, expectedUsed, modeSuffix)
	}

	// Sublabel: weekend/off-day indicator takes priority.
	if todayIsOff {
		item.Sublabel = "off day - pace paused"
	} else if summary := summaries["seven_day"]; summary != nil && summary.CurrentRate > 0 && summary.ResetsAt != nil {
		hoursLeft := summary.TimeUntilReset.Hours()
		if hoursLeft > 0 {
			projected := weeklyQuota.Utilization + (summary.CurrentRate * hoursLeft)
			if projected <= 100 {
				item.Sublabel = "lasts until reset"
			} else {
				item.Sublabel = "risk before reset"
			}
		}
	}

	return item, true
}

func (h *Handler) cycleOverviewCodex(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}
	accountID := parseCodexAccountID(r)
	groupBy := r.URL.Query().Get("groupBy")
	if groupBy == "" {
		groupBy = "five_hour"
	}
	rows, err := h.store.QueryCodexCycleOverview(accountID, groupBy, parseCycleOverviewLimit(r))
	if err != nil {
		h.logger.Error("failed to query Codex cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}
	quotaNames := []string{}
	for _, row := range rows {
		if len(row.CrossQuotas) > 0 {
			for _, cq := range row.CrossQuotas {
				quotaNames = append(quotaNames, cq.Name)
			}
			break
		}
	}
	if len(quotaNames) == 0 {
		quotaNames = []string{"five_hour", "seven_day", "code_review"}
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "codex",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

func normalizeAntigravityGroupBy(groupBy string) string {
	groupBy = api.NormalizeAntigravityQuotaGroup(groupBy)
	switch groupBy {
	case api.AntigravityQuotaGroupClaudeGPT, api.AntigravityQuotaGroupGemini:
		return groupBy
	}

	if groupBy != "" {
		mapped := api.AntigravityQuotaGroupForModel(groupBy, groupBy)
		switch mapped {
		case api.AntigravityQuotaGroupClaudeGPT, api.AntigravityQuotaGroupGemini:
			return mapped
		}
	}

	return api.AntigravityQuotaGroupClaudeGPT
}

// cycleOverviewAntigravity returns Antigravity cycle overview with cross-quota data.
func (h *Handler) cycleOverviewAntigravity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	groupBy := normalizeAntigravityGroupBy(r.URL.Query().Get("groupBy"))
	limit := parseCycleOverviewLimit(r)

	rows, err := h.store.QueryAntigravityCycleOverview(groupBy, limit)
	if err != nil {
		h.logger.Error("failed to query Antigravity cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}

	quotaNames := api.AntigravityQuotaGroupOrder()

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "antigravity",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

type loggingHistoryCrossQuota struct {
	Format   string
	ResetsAt *time.Time
	Name     string
	Value    float64
	Limit    float64
	Percent  float64
	HasValue bool
	HasLimit bool
}

// LoggingHistory returns polling snapshots (logging history) for providers.
// This is separate from cycle-overview which shows reset cycles.
func (h *Handler) LoggingHistory(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	switch provider {
	case "synthetic":
		h.loggingHistorySynthetic(w, r)
	case "zai":
		h.loggingHistoryZai(w, r)
	case "anthropic":
		h.loggingHistoryAnthropic(w, r)
	case "copilot":
		h.loggingHistoryCopilot(w, r)
	case "codex":
		h.loggingHistoryCodex(w, r)
	case "antigravity":
		h.loggingHistoryAntigravity(w, r)
	case "minimax":
		h.loggingHistoryMiniMax(w, r)
	case "openrouter":
		h.loggingHistoryOpenRouter(w, r)
	case "moonshot":
		h.loggingHistoryMoonshot(w, r)
	case "deepseek":
		h.loggingHistoryDeepSeek(w, r)
	case "gemini":
		h.loggingHistoryGemini(w, r)
	case "cursor":
		h.loggingHistoryCursor(w, r)
	case "grok":
		h.loggingHistoryGrok(w, r)
	case "kimi":
		h.loggingHistoryKimi(w, r)
	case "mistral":
		h.loggingHistoryMistral(w, r)
		return
	case "opencode":
		h.loggingHistoryOpenCode(w, r)
	case "ollama":
		h.loggingHistoryOllama(w, r)
	case "muse":
		h.loggingHistoryMuse(w, r)
	case "commandcode":
		h.loggingHistoryCommandCode(w, r)
	case "alibaba":
		h.loggingHistoryAlibaba(w, r)
	default:
		respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider: %s", provider))
	}
}

func (h *Handler) loggingHistoryRangeAndLimit(r *http.Request) (time.Time, time.Time, int) {
	// Parse range parameter (in days, default 30)
	rangeDays := 30
	if rangeStr := r.URL.Query().Get("range"); rangeStr != "" {
		if parsed, err := strconv.Atoi(rangeStr); err == nil && parsed > 0 && parsed <= 30 {
			rangeDays = parsed
		}
	}

	// Parse limit with higher cap for logging history (1-minute polling needs ~1440 records/day)
	// Cap at 50000 to allow up to ~35 days of data while preventing unbounded queries
	const maxLoggingLimit = 50000
	limit := rangeDays * 24 * 60 // Default: enough for the requested range at 1-min polling
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxLoggingLimit {
		limit = maxLoggingLimit
	}
	if limit <= 0 {
		limit = 200
	}

	now := time.Now().UTC()
	start := now.Add(-time.Duration(rangeDays) * 24 * time.Hour)
	return start, now, limit
}

func loggingHistoryRowsFromSnapshots(
	capturedAt []time.Time,
	ids []int64,
	quotaNames []string,
	quotaSeries []map[string]loggingHistoryCrossQuota,
) []map[string]interface{} {
	rows := make([]map[string]interface{}, 0, len(capturedAt))
	prevPercent := map[string]float64{}

	for i := range capturedAt {
		crossQuotas := make([]map[string]interface{}, 0, len(quotaNames))
		for _, qn := range quotaNames {
			cq, ok := quotaSeries[i][qn]
			if !ok {
				continue
			}
			delta := 0.0
			if prev, seen := prevPercent[qn]; seen {
				delta = cq.Percent - prev
			}
			entry := map[string]interface{}{
				"name":    cq.Name,
				"percent": cq.Percent,
				"delta":   delta,
			}
			if cq.Format != "" {
				entry["format"] = cq.Format
			}
			if cq.ResetsAt != nil {
				entry["resetsAt"] = cq.ResetsAt.Format(time.RFC3339)
			}
			if cq.HasValue {
				entry["value"] = cq.Value
			}
			if cq.HasLimit {
				entry["limit"] = cq.Limit
			}
			crossQuotas = append(crossQuotas, entry)
			prevPercent[qn] = cq.Percent
		}

		row := map[string]interface{}{
			"capturedAt":  capturedAt[i].Format(time.RFC3339),
			"crossQuotas": crossQuotas,
		}
		if i < len(ids) {
			row["id"] = ids[i]
		} else {
			row["id"] = i + 1
		}
		rows = append(rows, row)
	}

	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

func (h *Handler) loggingHistorySynthetic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Synthetic snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaNames := []string{"subscription", "search", "toolcall"}
	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)

		row := map[string]loggingHistoryCrossQuota{
			"subscription": {
				Name:     "subscription",
				Value:    snap.Sub.Requests,
				Limit:    snap.Sub.Limit,
				Percent:  percentUsed(snap.Sub.Requests, snap.Sub.Limit),
				HasValue: true,
				HasLimit: true,
			},
			"search": {
				Name:     "search",
				Value:    snap.Search.Requests,
				Limit:    snap.Search.Limit,
				Percent:  percentUsed(snap.Search.Requests, snap.Search.Limit),
				HasValue: true,
				HasLimit: true,
			},
			"toolcall": {
				Name:     "toolcall",
				Value:    snap.ToolCall.Requests,
				Limit:    snap.ToolCall.Limit,
				Percent:  percentUsed(snap.ToolCall.Requests, snap.ToolCall.Limit),
				HasValue: true,
				HasLimit: true,
			},
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "synthetic",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func (h *Handler) loggingHistoryZai(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryZaiRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Z.ai snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaNames := []string{"tokens", "time"}
	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)

		row := map[string]loggingHistoryCrossQuota{
			"tokens": {
				Name:     "tokens",
				Value:    snap.TokensUsage,
				Limit:    float64(snap.TokensLimit),
				Percent:  float64(snap.TokensPercentage),
				HasValue: true,
				HasLimit: true,
			},
			"time": {
				Name:     "time",
				Value:    snap.TimeUsage,
				Limit:    float64(snap.TimeLimit),
				Percent:  float64(snap.TimePercentage),
				HasValue: true,
				HasLimit: true,
			},
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "zai",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func percentUsed(value, limit float64) float64 {
	if limit <= 0 {
		return 0
	}
	pct := (value / limit) * 100
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func anthropicLoggingQuotaOrder(names []string) []string {
	preferred := []string{"five_hour", "seven_day", "seven_day_sonnet", "monthly_limit", "extra_usage"}
	present := make(map[string]bool, len(names))
	for _, n := range names {
		present[n] = true
	}
	ordered := make([]string, 0, len(names))
	for _, n := range preferred {
		if present[n] {
			ordered = append(ordered, n)
			delete(present, n)
		}
	}
	scoped := make([]string, 0, len(present))
	extra := make([]string, 0, len(present))
	for n := range present {
		if api.IsAnthropicScopedQuota(n) {
			scoped = append(scoped, n)
			continue
		}
		extra = append(extra, n)
	}
	sort.Strings(scoped)
	sort.Strings(extra)
	ordered = append(ordered, scoped...)
	ordered = append(ordered, extra...)
	return ordered
}

func (h *Handler) loggingHistoryAnthropic(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryAnthropicRangeForAccount(h.anthropicRequestAccount(r), start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Anthropic snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaSet := map[string]bool{}
	for _, snap := range snapshots {
		for _, q := range snap.Quotas {
			quotaSet[q.Name] = true
		}
	}
	quotaNames := make([]string, 0, len(quotaSet))
	for qn := range quotaSet {
		quotaNames = append(quotaNames, qn)
	}
	if len(quotaNames) == 0 {
		quotaNames = []string{"five_hour", "seven_day", "seven_day_sonnet"}
	} else {
		quotaNames = anthropicLoggingQuotaOrder(quotaNames)
	}

	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)
		row := make(map[string]loggingHistoryCrossQuota, len(snap.Quotas))
		for _, q := range snap.Quotas {
			row[q.Name] = loggingHistoryCrossQuota{
				Name:    q.Name,
				Percent: q.Utilization,
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "anthropic",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func (h *Handler) loggingHistoryCopilot(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryCopilotRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Copilot snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaNames := []string{"premium_interactions", "chat", "completions"}
	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)
		row := make(map[string]loggingHistoryCrossQuota, len(snap.Quotas))
		for _, q := range snap.Quotas {
			usedPercent := 100.0 - q.PercentRemaining
			if usedPercent < 0 {
				usedPercent = 0
			}
			usedValue := float64(q.Entitlement - q.Remaining)
			if usedValue < 0 {
				usedValue = 0
			}
			row[q.Name] = loggingHistoryCrossQuota{
				Name:     q.Name,
				Value:    usedValue,
				Limit:    float64(q.Entitlement),
				Percent:  usedPercent,
				HasValue: true,
				HasLimit: true,
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "copilot",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func (h *Handler) loggingHistoryCodex(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	accountID := parseCodexAccountID(r)
	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryCodexRange(accountID, start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Codex snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaNames := []string{"five_hour", "seven_day", "code_review"}
	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)
		row := make(map[string]loggingHistoryCrossQuota, len(snap.Quotas))
		for _, q := range snap.Quotas {
			row[q.Name] = loggingHistoryCrossQuota{
				Name:    q.Name,
				Percent: q.Utilization,
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "codex",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func (h *Handler) loggingHistoryCursor(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryCursorRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Cursor snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaSet := map[string]bool{}
	for _, snap := range snapshots {
		for _, q := range snap.Quotas {
			quotaSet[q.Name] = true
		}
	}

	quotaNames := make([]string, 0, len(quotaSet))
	for qn := range quotaSet {
		quotaNames = append(quotaNames, qn)
	}
	if len(quotaNames) == 0 {
		quotaNames = []string{"total_usage", "auto_usage", "api_usage"}
	} else {
		sort.SliceStable(quotaNames, func(i, j int) bool {
			left := cursorQuotaOrder(quotaNames[i])
			right := cursorQuotaOrder(quotaNames[j])
			if left != right {
				return left < right
			}
			return quotaNames[i] < quotaNames[j]
		})
	}

	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)
		row := make(map[string]loggingHistoryCrossQuota, len(snap.Quotas))
		for _, q := range snap.Quotas {
			row[q.Name] = loggingHistoryCrossQuota{
				Name:     q.Name,
				Value:    q.Used,
				Limit:    q.Limit,
				Percent:  q.Utilization,
				HasValue: q.Used > 0 || q.Limit > 0,
				HasLimit: q.Limit > 0,
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "cursor",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

// loggingHistoryAntigravity returns Antigravity polling snapshots with deltas.
func (h *Handler) loggingHistoryAntigravity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	snapshots, err := h.store.QueryAntigravityRange(start, end, limit)
	if err != nil {
		h.logger.Error("failed to query Antigravity snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	quotaNames := api.AntigravityQuotaGroupOrder()
	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))

	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)

		groups := api.GroupAntigravityModelsByLogicalQuota(snap.Models)
		groupByName := make(map[string]api.AntigravityGroupedQuota, len(groups))
		for _, group := range groups {
			groupByName[group.GroupKey] = group
		}

		row := make(map[string]loggingHistoryCrossQuota, len(quotaNames))
		for _, qn := range quotaNames {
			group, ok := groupByName[qn]
			if !ok {
				continue
			}
			row[qn] = loggingHistoryCrossQuota{
				Name:    qn,
				Percent: group.UsagePercent,
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "antigravity",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

func (h *Handler) loggingHistoryMiniMax(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"logs": []interface{}{}})
		return
	}

	start, end, limit := h.loggingHistoryRangeAndLimit(r)
	minimaxAccID := h.parseMiniMaxAccountID(r)
	snapshots, err := h.store.QueryMiniMaxRange(start, end, minimaxAccID, limit)
	if err != nil {
		h.logger.Error("failed to query MiniMax snapshots", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query logging history")
		return
	}

	// Build quota names and series using pool-grouped data.
	quotaNameSet := map[string]bool{}
	for _, snap := range snapshots {
		for _, g := range snap.GroupByPool() {
			name := api.MiniMaxGroupDisplayName(g.ModelNames)
			quotaNameSet[name] = true
			if g.Quota.HasWeeklyQuota && (g.Quota.WeeklyTotal > 0 || g.Quota.WeeklyUsed > 0) {
				quotaNameSet["wkly_"+name] = true
			}
		}
	}
	if len(quotaNameSet) == 0 {
		allNames, _ := h.store.QueryAllMiniMaxModelNames(minimaxAccID)
		for _, n := range allNames {
			quotaNameSet[n] = true
		}
	}

	quotaNames := make([]string, 0, len(quotaNameSet))
	for name := range quotaNameSet {
		quotaNames = append(quotaNames, name)
	}
	sort.Strings(quotaNames)

	capturedAt := make([]time.Time, 0, len(snapshots))
	ids := make([]int64, 0, len(snapshots))
	series := make([]map[string]loggingHistoryCrossQuota, 0, len(snapshots))
	for _, snap := range snapshots {
		capturedAt = append(capturedAt, snap.CapturedAt)
		ids = append(ids, snap.ID)
		row := make(map[string]loggingHistoryCrossQuota, len(quotaNames))

		for _, g := range snap.GroupByPool() {
			name := api.MiniMaxGroupDisplayName(g.ModelNames)
			row[name] = loggingHistoryCrossQuota{
				Name:     name,
				Value:    float64(g.Quota.Used),
				Limit:    float64(g.Quota.Total),
				Percent:  g.Quota.UsedPercent,
				HasValue: true,
				HasLimit: true,
			}
			if g.Quota.HasWeeklyQuota && (g.Quota.WeeklyTotal > 0 || g.Quota.WeeklyUsed > 0) {
				wKey := "wkly_" + name
				row[wKey] = loggingHistoryCrossQuota{
					Name:     wKey,
					Value:    float64(g.Quota.WeeklyUsed),
					Limit:    float64(g.Quota.WeeklyTotal),
					Percent:  g.Quota.WeeklyUsedPercent,
					HasValue: true,
					HasLimit: true,
				}
			}
		}
		series = append(series, row)
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"provider":   "minimax",
		"quotaNames": quotaNames,
		"logs":       loggingHistoryRowsFromSnapshots(capturedAt, ids, quotaNames, series),
	})
}

// cycleOverviewCopilot returns Copilot cycle overview with cross-quota data.
func (h *Handler) cycleOverviewCopilot(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"cycles": []interface{}{}})
		return
	}

	groupBy := r.URL.Query().Get("groupBy")
	if groupBy == "" {
		groupBy = "premium_interactions"
	}

	limit := parseCycleOverviewLimit(r)
	rows, err := h.store.QueryCopilotCycleOverview(groupBy, limit)
	if err != nil {
		h.logger.Error("failed to query Copilot cycle overview", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to query cycle overview")
		return
	}

	// Determine quota names from first row with cross-quota data, or default
	quotaNames := []string{}
	for _, row := range rows {
		if len(row.CrossQuotas) > 0 {
			for _, cq := range row.CrossQuotas {
				quotaNames = append(quotaNames, cq.Name)
			}
			break
		}
	}
	if len(quotaNames) == 0 {
		quotaNames = []string{"premium_interactions", "chat", "completions"}
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"groupBy":    groupBy,
		"provider":   "copilot",
		"quotaNames": quotaNames,
		"cycles":     cycleOverviewRowsToJSON(rows),
	})
}

// SystemAlerts returns active system alerts for the notification center.
func (h *Handler) SystemAlerts(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, map[string]interface{}{"alerts": []interface{}{}})
		return
	}

	alerts, err := h.store.GetActiveSystemAlerts()
	if err != nil {
		h.logger.Error("failed to get system alerts", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to get alerts")
		return
	}

	// Convert to JSON-friendly format
	result := make([]map[string]interface{}, 0, len(alerts))
	for _, alert := range alerts {
		result = append(result, map[string]interface{}{
			"id":        alert.ID,
			"type":      alert.AlertType,
			"severity":  alert.Severity,
			"title":     alert.Title,
			"message":   alert.Message,
			"provider":  alert.Provider,
			"createdAt": alert.CreatedAt.Format(time.RFC3339),
		})
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{"alerts": result})
}

// DismissAlert dismisses a single system alert.
func (h *Handler) DismissAlert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := h.store.DismissSystemAlert(req.ID); err != nil {
		h.logger.Error("failed to dismiss alert", "id", req.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to dismiss alert")
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// DismissAllAlerts dismisses all active system alerts.
func (h *Handler) DismissAllAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	if err := h.store.DismissAllSystemAlerts(); err != nil {
		h.logger.Error("failed to dismiss all alerts", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to dismiss alerts")
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// SimulateAlert creates a test alert for UI verification.
func (h *Handler) SimulateAlert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if h.store == nil {
		respondError(w, http.StatusInternalServerError, "store not available")
		return
	}

	var req struct {
		Type     string `json:"type"`
		Severity string `json:"severity"`
		Title    string `json:"title"`
		Message  string `json:"message"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Default values for simulation
	if req.Type == "" {
		req.Type = "test_alert"
	}
	if req.Severity == "" {
		req.Severity = "warning"
	}
	if req.Title == "" {
		req.Title = "Test Notification"
	}
	if req.Message == "" {
		req.Message = "This is a test notification to verify the notification center UI."
	}
	if req.Provider == "" {
		req.Provider = "system"
	}

	id, err := h.store.CreateSystemAlert(req.Provider, req.Type, req.Title, req.Message, req.Severity, "")
	if err != nil {
		h.logger.Error("failed to create simulated alert", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create alert")
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"success":  true,
		"id":       id,
		"type":     req.Type,
		"severity": req.Severity,
		"title":    req.Title,
		"message":  req.Message,
		"provider": req.Provider,
	})
}

// anthropicAccountActiveWindow is how recently an account must have data to
// be offered in the dashboard's account selector. Rows are kept forever.
const anthropicAccountActiveWindow = 30 * 24 * time.Hour

// anthropicActiveAccounts lists the Claude logins worth showing: the System
// default, others with data in the last anthropicAccountActiveWindow. Every
// entry has a display label. The System default is left out only when it has
// no token and no data, as in a setup with profile accounts alone: it would be
// an empty account in their place.
func (h *Handler) anthropicActiveAccounts() ([]store.AnthropicAccount, error) {
	accounts, err := h.store.QueryAnthropicAccounts()
	if err != nil {
		return nil, err
	}
	hasDefaultToken := true
	if h.config != nil {
		h.config.ReadLock()
		hasDefaultToken = strings.TrimSpace(h.config.AnthropicToken) != ""
		h.config.ReadUnlock()
	}
	cutoff := time.Now().Add(-anthropicAccountActiveWindow)
	out := accounts[:0]
	for _, a := range accounts {
		if a.IsDefault && !hasDefaultToken && a.LastSeenAt.IsZero() {
			continue
		}
		if !a.IsDefault && (a.LastSeenAt.IsZero() || a.LastSeenAt.Before(cutoff)) {
			continue
		}
		if a.Label == "" {
			if a.IsDefault {
				a.Label = "System default"
			} else {
				a.Label = "Claude account"
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// AnthropicAccounts lists the Claude logins with recent data, the System
// default first, for the dashboard's account selector.
func (h *Handler) AnthropicAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	out := []map[string]interface{}{}
	if h.store == nil || h.config == nil || !h.config.HasProvider("anthropic") {
		respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": out})
		return
	}
	accounts, err := h.anthropicActiveAccounts()
	if err != nil {
		h.logger.Error("failed to list Anthropic accounts", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to list accounts")
		return
	}
	for _, a := range accounts {
		entry := map[string]interface{}{
			"accountId": a.ID,
			"label":     a.Label,
			"isDefault": a.IsDefault,
			"hasData":   !a.LastSeenAt.IsZero(),
		}
		if !a.LastSeenAt.IsZero() {
			entry["lastSeenAt"] = a.LastSeenAt.UTC().Format(time.RFC3339)
		}
		out = append(out, entry)
	}
	respondJSON(w, http.StatusOK, map[string]interface{}{"accounts": out})
}
