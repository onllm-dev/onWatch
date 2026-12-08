// Package agent provides the background polling agent for onWatch.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// TokenRefreshFunc is called before each poll to get a fresh token.
// Returns the new token, or empty string if refresh is not needed/available.
type TokenRefreshFunc func() string

// CredentialsRefreshFunc returns the full credentials for proactive OAuth refresh.
type CredentialsRefreshFunc func() *api.AnthropicCredentials

// maxAuthFailures is the number of consecutive auth failures before pausing polling.
const maxAuthFailures = 3

// maxRateLimitFailures is the number of consecutive OAuth 429s before entering extended backoff.
const maxRateLimitFailures = 5

// rateLimitBaseBackoff is the initial backoff duration after an OAuth 429.
const rateLimitBaseBackoff = 5 * time.Minute

// rateLimitMaxBackoff is the maximum backoff duration for OAuth 429 errors.
const rateLimitMaxBackoff = 6 * time.Hour

// unsavedRefreshBackoff is how long the agent waits after a successful OAuth
// refresh whose new token pair could not be persisted before it may refresh
// again. Refreshing again immediately would rotate another one-time token that
// also cannot be saved, so the in-memory access token is reused instead. It
// doubles for each consecutive unsaved refresh (see unsavedRefreshBackoffFor).
const unsavedRefreshBackoff = 5 * time.Minute

// tokenRefreshThreshold is how soon before expiry we proactively refresh the token.
// Kept wide (compare: Codex uses 6h) so the refresh is not racing a narrow window
// that a single skipped poll - or a short-lived Claude Code session - can close.
const tokenRefreshThreshold = 1 * time.Hour

// authPausedRetryInterval is the first delay before a paused agent re-attempts
// OAuth recovery on its own, without waiting for Claude Code to rewrite the
// stored credentials. Doubles per attempt up to authPausedRetryMaxInterval.
const authPausedRetryInterval = 15 * time.Minute

// authPausedRetryMaxInterval caps the escalating paused-state retry delay.
const authPausedRetryMaxInterval = 6 * time.Hour

// AnthropicAgent manages the background polling loop for Anthropic quota tracking.
type AnthropicAgent struct {
	client       *api.AnthropicClient
	store        *store.Store
	tracker      *tracker.AnthropicTracker
	interval     time.Duration
	logger       *slog.Logger
	sm           *SessionManager
	tokenRefresh TokenRefreshFunc
	credsRefresh CredentialsRefreshFunc
	lastToken    string
	notifier     *notify.NotificationEngine
	pollingCheck func() bool

	// Auth failure rate limiting
	authFailCount   int    // consecutive auth failures (401 or 403)
	authPaused      bool   // true when polling is paused due to auth failures
	lastFailedToken string // token that caused the failures (to detect credential refresh)

	// Bounded self-recovery while authPaused: without it the only way out is
	// Claude Code rewriting credentials on its own schedule (issue #111).
	authRetryAt    time.Time // next OAuth recovery attempt while paused
	authRetryCount int       // consecutive paused-state recovery attempts

	// supersededToken is an access token known to be stale because an OAuth
	// refresh replaced it but persisting the new pair failed. The pre-poll
	// credential re-read must not downgrade back to it. Empty when the stored
	// credentials are known good.
	supersededToken string

	// pendingRefreshToken is the refresh token from a successful OAuth refresh
	// whose new pair could not be persisted. The stored refresh token is the
	// already-consumed predecessor and is rejected as invalid_grant, so a later
	// refresh must use this in-memory token instead.
	pendingRefreshToken string

	// pendingAccessToken and pendingExpiresAt complete the unsaved pair, so each
	// poll can retry saving it without another OAuth refresh.
	pendingAccessToken string
	pendingExpiresAt   time.Time

	// unsavedRefreshCount counts consecutive OAuth refreshes whose pair could
	// not be saved. It escalates the backoff so a persistently broken store
	// cannot rotate a one-time token every unsavedRefreshBackoff.
	unsavedRefreshCount int

	// OAuth rate limit backoff (429 from the OAuth refresh endpoint)
	rateLimitFailCount int       // consecutive OAuth 429 failures
	rateLimitPaused    bool      // true when OAuth refresh is in backoff
	rateLimitResumeAt  time.Time // when to next attempt OAuth refresh

	// isClaudeCodeRunning checks if Claude Code is executing. If nil, uses the
	// package-level IsClaudeCodeRunning. Override in tests to control behavior.
	isClaudeCodeRunning func() bool

	// Statusline bridge: reads Anthropic rate limits from Claude Code's statusline
	// output file, avoiding the rate-limited usage API entirely.
	statuslinePath string // path to statusline JSON file
	// accounts attributes statusline samples to Claude logins. Samples from a
	// login other than the System default are stored under that account and
	// never treated as this agent's data. nil keeps single-account behavior.
	accounts            *AnthropicAccountRouter
	statuslineStaleness time.Duration // max age before falling back to API
	// lastStatuslineMtime is the mtime of the last statusline snapshot this
	// agent stored. The bridge rewrites the file only when Claude Code has new
	// data, so an unchanged mtime must not insert another identical row on
	// every poll.
	lastStatuslineMtime time.Time

	// Hybrid polling: in auto mode, do a full API poll every N cycles to get
	// supplementary quotas (seven_day_sonnet, per-model weekly, extra_usage)
	// that the statusline doesn't provide. 0 = disabled.
	apiPollCycleInterval int // API poll every N cycles (default: 10)
	pollCycleCount       int // current cycle counter

	// lastAPIPoll is when the OAuth usage API was last called. It is seeded
	// from the newest stored API snapshot on first use, so the schedule
	// survives a restart instead of starting over from zero.
	lastAPIPoll     time.Time
	lastAPIPollRead bool // lastAPIPoll has been seeded from the store

	// apiPollingDisabled is set in "statusline only" mode. When true the agent
	// never calls the OAuth usage API - not even as a fallback when the
	// statusline file is stale or missing. Default false preserves API polling
	// for "auto" and "api" modes.
	apiPollingDisabled bool

	// starter is the auto quota-starter (Beta, issue #162). Off unless
	// SetAutoStartCheck wires an enablement callback.
	starter anthropicStarterState

	// accountID is the provider_accounts id this agent polls; 0 is the System
	// default. A profile account (see NewAnthropicProfileAgent) sets it, with
	// a display label and the re-authentication hint its alerts give.
	accountID    int64
	accountLabel string
	reauthHint   string

	// defaultSeen is the System default account id at the previous poll; a
	// change means ~/.claude was signed in to another account.
	defaultSeen int64
	// awaitingToken is set by such a switch until the stored token differs
	// from switchedFromToken: ~/.claude.json can name the new account before
	// Claude Code has written its token, and until then a response is the
	// previous account's.
	awaitingToken     bool
	switchedFromToken string
	// externalTokenAt is when another writer (Claude Code, or a /login)
	// last put a new token in ~/.claude's credentials. A /login can write
	// the token before the identity file, so a reading made with a token
	// younger than anthropicLoginSwitchGrace is not stored.
	externalTokenAt time.Time
	// storedToken is the token of the last reading stored. After a switch,
	// readings wait until the token differs from it: the last token known
	// to be the previous account's (lastToken may already be the new one's,
	// when a /login wrote the token before the identity file).
	storedToken string

	// credsWriter persists a rotated OAuth pair. nil writes Claude Code's
	// credentials (api.WriteAnthropicCredentials); a profile account writes
	// its own file, so one account's one-time refresh tokens never land in
	// another's store.
	credsWriter func(accessToken, refreshToken string, expiresIn int) error

	// refreshGuard, when set, must allow every OAuth refresh, given the
	// refresh token about to be spent ("" for the stored one).
	refreshGuard func(refreshToken string) bool
}

// defaultReauthHint is what the System default's auth alerts tell the user.
const defaultReauthHint = "Re-authenticate with 'claude auth' to resume polling."

// SetAccount scopes the agent to a profile account: snapshots, alerts and the
// poll status carry that account. reauthHint replaces the 'claude auth'
// advice in its auth alerts. Call before Run.
func (a *AnthropicAgent) SetAccount(accountID int64, label, reauthHint string) {
	a.accountID = accountID
	a.accountLabel = label
	a.reauthHint = reauthHint
}

// AccountID returns the account this agent polls (0 for the System default).
func (a *AnthropicAgent) AccountID() int64 { return a.accountID }

// AccountLabel returns the account's display label ("" for the System default).
func (a *AnthropicAgent) AccountLabel() string { return a.accountLabel }

// SetCredentialsWriter overrides where rotated OAuth tokens are persisted.
func (a *AnthropicAgent) SetCredentialsWriter(fn func(accessToken, refreshToken string, expiresIn int) error) {
	a.credsWriter = fn
}

// writeCredentials persists a rotated pair to this account's store.
func (a *AnthropicAgent) writeCredentials(accessToken, refreshToken string, expiresIn int) error {
	if a.credsWriter != nil {
		return a.credsWriter(accessToken, refreshToken, expiresIn)
	}
	return api.WriteAnthropicCredentials(accessToken, refreshToken, expiresIn)
}

// accountKey is the account part of this agent's alert and poll-status keys:
// empty for the System default, so its existing keys are unchanged.
func (a *AnthropicAgent) accountKey() string {
	if a.accountID <= 0 {
		return ""
	}
	return fmt.Sprint(a.accountID)
}

// reauthAdvice is how the user restores this account's credentials.
func (a *AnthropicAgent) reauthAdvice() string {
	if a.reauthHint != "" {
		return a.reauthHint
	}
	return defaultReauthHint
}

// SetPollingCheck sets a function that is called before each poll.
// If it returns false, the poll is skipped (provider polling disabled).
func (a *AnthropicAgent) SetPollingCheck(fn func() bool) {
	a.pollingCheck = fn
}

// SetNotifier sets the notification engine for sending alerts.
func (a *AnthropicAgent) SetNotifier(n *notify.NotificationEngine) {
	a.notifier = n
}

// sendAuthErrorNotification sends an auth error notification via the notifier.
func (a *AnthropicAgent) sendAuthErrorNotification(title, message string, isRecoverable bool) {
	if a.notifier == nil {
		return
	}
	if a.accountLabel != "" {
		title = fmt.Sprintf("%s (%s)", title, a.accountLabel)
	}
	a.notifier.SendAuthErrorNotification(notify.AuthErrorAlert{
		Provider:    "anthropic",
		AccountID:   a.accountKey(),
		Title:       title,
		Message:     message,
		IsRecovable: isRecoverable,
	})
}

// NewAnthropicAgent creates a new AnthropicAgent with the given dependencies.
func NewAnthropicAgent(client *api.AnthropicClient, store *store.Store, tr *tracker.AnthropicTracker, interval time.Duration, logger *slog.Logger, sm *SessionManager) *AnthropicAgent {
	if logger == nil {
		logger = slog.Default()
	}
	return &AnthropicAgent{
		client:   client,
		store:    store,
		tracker:  tr,
		interval: interval,
		logger:   logger,
		sm:       sm,
	}
}

// SetTokenRefresh sets a function that will be called before each poll to
// refresh the Anthropic OAuth token. This enables automatic token rotation
// when Claude Code refreshes credentials on disk.
func (a *AnthropicAgent) SetTokenRefresh(fn TokenRefreshFunc) {
	a.tokenRefresh = fn
}

// SetCredentialsRefresh sets a function that returns full credentials for
// proactive OAuth token refresh before expiry.
func (a *AnthropicAgent) SetCredentialsRefresh(fn CredentialsRefreshFunc) {
	a.credsRefresh = fn
}

// EnableStatuslineBridge activates the statusline file bridge for zero-429
// Anthropic monitoring. When enabled, the agent checks a shared file written
// by Claude Code's statusline before falling back to the OAuth usage API.
// Must be called explicitly - not enabled by default to avoid test interference.
func (a *AnthropicAgent) EnableStatuslineBridge() {
	a.statuslinePath = StatuslineDataPath()
	a.SetStatuslineStaleness(statuslineStalenessDefault)
	a.apiPollCycleInterval = 10 // default: full API poll every 10 cycles
}

// SetAPIPollCycleInterval sets how often (in cycles) a full API poll is done
// alongside statusline data to get supplementary quotas like seven_day_sonnet.
// 0 disables periodic API polling. Default is 10 (every 10th cycle).
func (a *AnthropicAgent) SetAPIPollCycleInterval(n int) {
	a.apiPollCycleInterval = n
}

// apiPollInterval is how long a stored API reading stays fresh enough to skip
// the next supplementary poll.
func (a *AnthropicAgent) apiPollInterval() time.Duration {
	if a.apiPollCycleInterval <= 0 {
		return 0
	}
	return time.Duration(a.apiPollCycleInterval) * a.interval
}

// beginSupplementalAPIPoll reports whether the OAuth usage API is due, and
// claims the slot when it is.
//
// The schedule is driven by the age of the newest stored API reading rather
// than by a counter held in memory. A counter restarts at zero on every daemon
// start, which used to leave per-model weekly quotas - often the binding limit
// - unreachable for a full interval after any restart or upgrade.
//
// The slot is claimed on the attempt, not on success: a failing API must not be
// retried on every poll, because the usage API answers repeated calls with 429.
func (a *AnthropicAgent) beginSupplementalAPIPoll() bool {
	interval := a.apiPollInterval()
	if interval <= 0 {
		return false
	}
	a.seedLastAPIPoll()
	if !a.lastAPIPoll.IsZero() && time.Since(a.lastAPIPoll) < interval {
		return false
	}
	a.noteAPIPoll()
	return true
}

// seedLastAPIPoll reads the newest stored API snapshot once per process. A zero
// lastAPIPoll afterwards means no API reading exists at all, which counts as
// infinitely stale.
func (a *AnthropicAgent) seedLastAPIPoll() {
	if a.lastAPIPollRead {
		return
	}
	a.lastAPIPollRead = true
	if a.store == nil {
		return
	}
	at, ok, err := a.store.LastAnthropicAPISnapshot()
	if err != nil {
		a.logger.Warn("Could not read last Anthropic API snapshot time", "error", err)
		return
	}
	if ok {
		a.lastAPIPoll = at
	}
}

// noteAPIPoll records that the usage API has just been called.
func (a *AnthropicAgent) noteAPIPoll() {
	a.lastAPIPollRead = true
	a.lastAPIPoll = time.Now().UTC()
}

// SetAPIPollingDisabled controls whether the agent may call the OAuth usage API.
// Set true for "statusline only" mode so a stale or missing statusline file
// never silently falls through to the rate-limited usage API. Default (false)
// keeps API polling enabled for "auto" and "api" modes.
func (a *AnthropicAgent) SetAPIPollingDisabled(disabled bool) {
	a.apiPollingDisabled = disabled
}

// SetAccountRouter makes the agent attribute statusline samples by Claude
// login. Call before Run.
func (a *AnthropicAgent) SetAccountRouter(r *AnthropicAccountRouter) {
	a.accounts = r
	if r != nil {
		r.SetReorderWindow(a.statuslineStaleness)
	}
}

// recordOtherAccountSample stores a statusline sample under its Claude login
// when that login is not the System default. It reports whether the sample
// was handled here, so the caller must not treat it as the default's: either
// it was stored under another login, or its login could not be determined and
// it was skipped. Only a System default sample returns false.
//
// The session layout names a login (ResolveSample); the sample's reset times
// confirm it, or name the login it really belongs to (AttributeSample).
func (a *AnthropicAgent) recordOtherAccountSample(rl *StatuslineRateLimits, origin statuslineOrigin, now time.Time) bool {
	if a.accounts == nil {
		return false
	}
	rawMtime, _ := readStatuslineMtime(a.statuslinePath)
	snapshot := statuslineToSnapshot(rl, readStatuslineCapturedAt(a.statuslinePath, now))
	named, _, err := a.accounts.ResolveSample(origin, rawMtime)
	if err != nil && !errors.Is(err, errUnattributable) {
		a.logger.Error("Failed to attribute statusline sample to a Claude account", "error", err)
		return true
	}
	accountID, ok := a.accounts.AttributeSample(snapshot, named)
	if !ok {
		// Storing it under a guess could put one login's usage in another's
		// history, so the sample is dropped.
		a.logger.Debug("Skipping statusline sample no Claude account can be shown to own", "named", named)
		return true
	}
	if accountID != named {
		a.logger.Debug("Statusline sample carries another Claude account's reset times", "named", named, "account", accountID)
	}
	if accountID == a.store.AnthropicDefaultAccountID() {
		return false
	}
	snapshot.AccountID = accountID
	inserted, err := a.accounts.Record(snapshot, rawMtime)
	if err != nil {
		a.logger.Error("Failed to store statusline sample for Claude account", "account", accountID, "error", err)
	} else if inserted {
		a.logger.Info("Anthropic poll complete", "source", "statusline", "account", accountID, "quota_count", len(snapshot.Quotas))
	}
	return true
}

// SetStatuslineStaleness sets the maximum age of the statusline file before
// falling back to API polling. Overrides the default (5 minutes).
//
// The staleness window also bounds how late a statusline sample can arrive,
// so it becomes the tracker's reorder window. Call it before Run.
func (a *AnthropicAgent) SetStatuslineStaleness(d time.Duration) {
	a.statuslineStaleness = d
	if a.tracker != nil {
		a.tracker.SetReorderWindow(d)
	}
	if a.accounts != nil {
		a.accounts.SetReorderWindow(d)
	}
}

// SetCCDetectionEnabled controls whether the agent checks if Claude Code is
// running before attempting OAuth token refresh. When disabled, OAuth refresh
// is always attempted regardless of CC state.
func (a *AnthropicAgent) SetCCDetectionEnabled(enabled bool) {
	if enabled {
		a.isClaudeCodeRunning = IsClaudeCodeRunning
	} else {
		a.isClaudeCodeRunning = func() bool { return false }
	}
}

// Run starts the Anthropic agent's polling loop. It polls immediately,
// then continues at the configured interval until the context is cancelled.
func (a *AnthropicAgent) Run(ctx context.Context) error {
	a.logger.Info("Anthropic agent started", "interval", a.interval)

	// Ensure any active session is closed on exit
	defer func() {
		if a.sm != nil {
			a.sm.Close()
		}
		a.logger.Info("Anthropic agent stopped")
	}()

	// Poll immediately on start
	a.poll(ctx)

	// Create ticker for periodic polling
	ticker := time.NewTicker(a.interval)
	defer ticker.Stop()

	// Main polling loop
	for {
		select {
		case <-ticker.C:
			// Periodic statusline bridge health check (only when bridge is enabled)
			if a.statuslinePath != "" {
				EnsureStatuslineBridge(a.logger)
			}
			a.poll(ctx)
		case <-ctx.Done():
			// The cancelled context kills a starter ping's CLI; wait a
			// bounded time for that, so stopping onWatch does not leave a
			// claude turn running.
			if !a.starter.waitForPings(anthropicStarterShutdownWait) {
				a.logger.Warn("Anthropic auto quota-starter ping still running at shutdown")
			}
			return nil
		}
	}
}

// insertStatuslineSnapshot stores a statusline snapshot unless this agent has
// already stored one from the same file mtime. It reports whether a row was
// inserted.
//
// The statusline bridge rewrites its file only when Claude Code has new rate
// limit data; polling reads the same file every interval. Re-inserting it each
// time adds rows with an identical captured_at and inflates the history
// without new information.
//
// Dedupe compares the raw filesystem mtime, never the snapshot's CapturedAt:
// a future mtime is clamped for display, so the clamped value would differ on
// every poll and re-insert forever.
func (a *AnthropicAgent) insertStatuslineSnapshot(snapshot *api.AnthropicSnapshot, rawMtime time.Time) (bool, error) {
	if snapshot == nil {
		return false, nil
	}
	if rawMtime.IsZero() {
		rawMtime = snapshot.CapturedAt
	}
	if !a.lastStatuslineMtime.IsZero() && rawMtime.Equal(a.lastStatuslineMtime) {
		return false, nil
	}
	if _, err := a.store.InsertAnthropicSnapshot(snapshot); err != nil {
		return false, err
	}
	a.lastStatuslineMtime = rawMtime
	return true, nil
}

// pollStatuslineOnly is the statusline-only path used by tests and by the
// agent itself: read, validate, and insert unless the file is unchanged. It
// reports whether a row was inserted.
func (a *AnthropicAgent) pollStatuslineOnly() bool {
	if a.statuslinePath == "" {
		return false
	}
	rl, err := readStatuslineData(a.statuslinePath)
	if err != nil || !isValidStatuslineData(rl) {
		return false
	}
	now := time.Now().UTC()
	rawMtime, _ := readStatuslineMtime(a.statuslinePath)
	snapshot := statuslineToSnapshot(rl, readStatuslineCapturedAt(a.statuslinePath, now))
	inserted, err := a.insertStatuslineSnapshot(snapshot, rawMtime)
	return err == nil && inserted
}

// isAuthError returns true if the error is an authentication/authorization error.
func isAuthError(err error) bool {
	return errors.Is(err, api.ErrAnthropicUnauthorized) || errors.Is(err, api.ErrAnthropicForbidden)
}

// rateLimitBackoff calculates the exponential backoff duration for OAuth 429 errors.
// Formula: min(base * 2^(n-1), max) where n is the failure count.
func rateLimitBackoff(failCount int) time.Duration {
	if failCount <= 0 {
		return rateLimitBaseBackoff
	}
	shift := failCount - 1
	if shift > 10 {
		shift = 10 // prevent overflow
	}
	backoff := rateLimitBaseBackoff * (1 << shift)
	if backoff > rateLimitMaxBackoff {
		return rateLimitMaxBackoff
	}
	return backoff
}

// unsavedRefreshBackoffFor returns the wait after the nth consecutive refresh
// whose pair could not be saved: unsavedRefreshBackoff doubled per attempt and
// capped at rateLimitMaxBackoff, the same shape as rateLimitBackoff.
func unsavedRefreshBackoffFor(count int) time.Duration {
	if count <= 0 {
		return unsavedRefreshBackoff
	}
	shift := count - 1
	if shift > 10 {
		shift = 10 // prevent overflow
	}
	backoff := unsavedRefreshBackoff * (1 << shift)
	if backoff > rateLimitMaxBackoff {
		return rateLimitMaxBackoff
	}
	return backoff
}

// autoRefreshAllowed reports whether OAuth refresh-and-write is enabled in
// settings, and the account's refresh guard (see SetRefreshGuard) agrees.
func (a *AnthropicAgent) autoRefreshAllowed() bool {
	if a.refreshGuard != nil && !a.refreshGuard("") {
		return false
	}
	if a.store == nil {
		return true
	}
	return a.store.AutoRefreshTokensEnabled()
}

// SetRefreshGuard adds a check that every OAuth refresh must pass, such as
// AnthropicProfileRefreshGuard for a profile account.
func (a *AnthropicAgent) SetRefreshGuard(fn func(refreshToken string) bool) { a.refreshGuard = fn }

// errRefreshRefused is returned when the refresh guard refuses the exact
// refresh token about to be spent.
var errRefreshRefused = errors.New("anthropic: OAuth refresh refused by the account's refresh guard")

// refreshOAuth spends refreshToken at the OAuth endpoint, after the refresh
// guard has checked that exact token. Every refresh goes through here.
func (a *AnthropicAgent) refreshOAuth(ctx context.Context, refreshToken string) (*api.OAuthTokenResponse, error) {
	if a.refreshGuard != nil && !a.refreshGuard(refreshToken) {
		return nil, errRefreshRefused
	}
	return api.RefreshAnthropicToken(ctx, refreshToken)
}

// claudeCodeRunning reports whether the Claude Code CLI is executing, using the
// agent's override when set and the package-level detector otherwise. The
// auto quota-starter's own `claude -p` turn always counts, even with
// detection switched off: it can refresh the shared OAuth token itself, so
// onWatch must not spend the same refresh token meanwhile.
func (a *AnthropicAgent) claudeCodeRunning() bool {
	if a.starter.pingInFlight() {
		return true
	}
	if a.isClaudeCodeRunning != nil {
		return a.isClaudeCodeRunning()
	}
	return IsClaudeCodeRunning()
}

// pauseAuth stops polling after unrecoverable auth failures and schedules the
// first bounded self-recovery attempt.
func (a *AnthropicAgent) pauseAuth(failedToken string) {
	a.authPaused = true
	a.lastFailedToken = failedToken
	if a.authRetryAt.IsZero() {
		a.authRetryAt = time.Now().Add(authPausedRetryInterval)
	}
}

// resumeAuth clears all auth pause state after credentials are known good.
func (a *AnthropicAgent) resumeAuth() {
	a.authPaused = false
	a.authFailCount = 0
	a.lastFailedToken = ""
	a.authRetryAt = time.Time{}
	a.authRetryCount = 0
}

// authRetryBackoff returns the delay before the nth paused-state recovery attempt.
func authRetryBackoff(attempt int) time.Duration {
	if attempt <= 0 {
		return authPausedRetryInterval
	}
	shift := attempt - 1
	if shift > 10 {
		shift = 10 // prevent overflow
	}
	backoff := authPausedRetryInterval * (1 << shift)
	if backoff > authPausedRetryMaxInterval {
		return authPausedRetryMaxInterval
	}
	return backoff
}

// storedTokenIsNewer reports whether stored credentials hold an access token
// other than the one this poll used, so something else (Claude Code) rotated
// them after the pre-poll re-read. A stored token superseded by an unsaved
// onWatch refresh is older, not newer.
func (a *AnthropicAgent) storedTokenIsNewer(creds *api.AnthropicCredentials) bool {
	return a.lastToken != "" && creds.AccessToken != "" &&
		creds.AccessToken != a.lastToken && creds.AccessToken != a.supersededToken
}

// refreshTokenFor returns the refresh token to send to the OAuth endpoint. A
// token minted by an unsaved refresh takes precedence over the stored one: the
// stored token is its already-consumed predecessor, and reusing it returns
// invalid_grant, which pauses polling and can log Claude Code out.
func (a *AnthropicAgent) refreshTokenFor(creds *api.AnthropicCredentials) string {
	if a.pendingRefreshToken != "" {
		return a.pendingRefreshToken
	}
	if creds == nil {
		return ""
	}
	return creds.RefreshToken
}

// applyRefreshedTokens persists a rotated OAuth token pair and installs the new
// access token on the client.
//
// The tokens are applied in memory even when the write fails: the refresh token
// has already been consumed server-side, so the in-memory access token is the
// only usable credential at that point. The superseded on-disk access token is
// recorded so the pre-poll credential re-read does not immediately downgrade
// back to it - that downgrade would leave the agent polling with a dead token
// and a dead refresh token, an unrecoverable state (issue #111).
//
// The new refresh token is kept in memory too (pendingRefreshToken), because
// the stored one is now the consumed predecessor. The agent then backs off:
// minting another one-time token while this pair is unsaved only risks losing
// more of them.
func (a *AnthropicAgent) applyRefreshedTokens(newTokens *api.OAuthTokenResponse, supersededToken string) {
	// Another writer may have stored a different login while the refresh was
	// in flight (a /login, or a replaced profile file). Writing the refreshed
	// pair would overwrite it; that login wins, and the refreshed pair, which
	// belongs to the login just replaced, is dropped.
	if a.credsRefresh != nil {
		if cur := a.credsRefresh(); cur != nil && cur.AccessToken != "" &&
			cur.AccessToken != supersededToken && cur.AccessToken != a.pendingAccessToken {
			a.logger.Info("Stored Anthropic credentials changed during an OAuth refresh; keeping them")
			a.clearPendingTokens()
			a.client.SetToken(cur.AccessToken)
			a.lastToken = cur.AccessToken
			return
		}
	}
	if err := a.writeCredentials(newTokens.AccessToken, newTokens.RefreshToken, newTokens.ExpiresIn); err != nil {
		a.unsavedRefreshCount++
		backoff := unsavedRefreshBackoffFor(a.unsavedRefreshCount)
		a.logger.Error("Failed to save refreshed credentials",
			"error", err,
			"unsaved_count", a.unsavedRefreshCount,
			"backoff", backoff)
		a.supersededToken = supersededToken
		a.pendingRefreshToken = newTokens.RefreshToken
		a.pendingAccessToken = newTokens.AccessToken
		a.pendingExpiresAt = time.Now().Add(time.Duration(newTokens.ExpiresIn) * time.Second)
		a.rateLimitPaused = true
		a.rateLimitResumeAt = time.Now().Add(backoff)
	} else {
		a.clearPendingTokens()
	}
	a.client.SetToken(newTokens.AccessToken)
	a.lastToken = newTokens.AccessToken
	if a.awaitingToken {
		// Rotated from the previous login's refresh token, so still that
		// account's: only a token Claude Code writes ends the wait.
		a.switchedFromToken = newTokens.AccessToken
	}
}

// clearPendingTokens forgets an unsaved token pair once it is saved or
// obsolete, and resets the unsaved-refresh escalation.
func (a *AnthropicAgent) clearPendingTokens() {
	a.supersededToken = ""
	a.pendingRefreshToken = ""
	a.pendingAccessToken = ""
	a.pendingExpiresAt = time.Time{}
	a.unsavedRefreshCount = 0
}

// retryPendingSave tries again to persist a token pair from an earlier OAuth
// refresh that could not be saved. No OAuth call is made: the pair is already
// in memory, and until it is saved Claude Code only has the consumed refresh
// token. If another writer (for example a new `claude auth` login) stored a
// different pair meanwhile, that pair wins and the pending one is dropped.
func (a *AnthropicAgent) retryPendingSave() {
	if a.pendingRefreshToken == "" {
		return
	}
	if a.credsRefresh != nil {
		if creds := a.credsRefresh(); creds != nil && creds.AccessToken != "" &&
			creds.AccessToken != a.supersededToken && creds.AccessToken != a.pendingAccessToken {
			a.logger.Info("Stored Anthropic credentials changed - dropping the unsaved refreshed pair")
			a.clearPendingTokens()
			return
		}
	}
	expiresIn := int(time.Until(a.pendingExpiresAt).Seconds())
	if err := a.writeCredentials(a.pendingAccessToken, a.pendingRefreshToken, expiresIn); err != nil {
		a.logger.Warn("Still cannot save refreshed credentials", "error", err)
		return
	}
	a.logger.Info("Saved previously unsaved refreshed credentials")
	a.clearPendingTokens()
}

// noteOAuthRefreshFailure classifies a failed OAuth refresh and updates backoff
// state. source identifies the calling path for logs.
func (a *AnthropicAgent) noteOAuthRefreshFailure(err error, source string) {
	switch {
	case errors.Is(err, api.ErrOAuthRateLimited):
		a.rateLimitFailCount++
		backoff := api.RetryAfter(err)
		if backoff <= 0 {
			backoff = rateLimitBackoff(a.rateLimitFailCount)
		}
		a.rateLimitPaused = true
		a.rateLimitResumeAt = time.Now().Add(backoff)
		a.logger.Warn("OAuth refresh rate limited - backing off",
			"source", source,
			"fail_count", a.rateLimitFailCount,
			"backoff", backoff,
			"resume_at", a.rateLimitResumeAt)
	case errors.Is(err, api.ErrOAuthInvalidGrant):
		a.authFailCount = maxAuthFailures
		a.pauseAuth(a.lastToken)
		a.logger.Error("OAuth refresh token invalid (invalid_grant) - polling PAUSED",
			"source", source,
			"error", err,
			"action", a.reauthAdvice())
		a.sendAuthErrorNotification(
			"OAuth refresh token expired",
			"Refresh token is invalid or revoked. "+a.reauthAdvice(),
			false,
		)
	default:
		a.logger.Error("OAuth refresh failed", "source", source, "error", err)
	}
}

// tryOAuthRecovery attempts a single OAuth refresh to recover from repeated
// 401/403 responses, where the stored access token has simply expired and no
// Claude Code session is around to rotate it (issue #111).
//
// It applies the same guards as the 429 bypass: auto-refresh must be enabled,
// Claude Code must not be running (refreshing burns its one-time-use refresh
// token and logs the user out), and the OAuth backoff must not be active.
// Returns true when new credentials were obtained and installed on the client.
func (a *AnthropicAgent) tryOAuthRecovery(ctx context.Context, source string) bool {
	if a.credsRefresh == nil {
		a.logger.Debug("Skipping auth-failure OAuth refresh - no credentials refresh configured", "source", source)
		return false
	}
	if !a.autoRefreshAllowed() {
		a.logger.Debug("Skipping auth-failure OAuth refresh - auto_refresh_tokens disabled", "source", source)
		return false
	}
	if a.claudeCodeRunning() {
		a.logger.Debug("Skipping auth-failure OAuth refresh - Claude Code is running", "source", source)
		return false
	}
	if a.rateLimitPaused && time.Now().Before(a.rateLimitResumeAt) {
		a.logger.Debug("Skipping auth-failure OAuth refresh - OAuth backoff active",
			"source", source, "resume_at", a.rateLimitResumeAt)
		return false
	}

	creds := a.credsRefresh()
	refreshToken := a.refreshTokenFor(creds)
	if creds == nil || refreshToken == "" {
		a.logger.Warn("Auth-failure OAuth refresh unavailable - no refresh token", "source", source)
		return false
	}

	a.logger.Info("Attempting OAuth refresh to recover from auth failures", "source", source)
	newTokens, err := a.refreshOAuth(ctx, refreshToken)
	if err != nil {
		a.noteOAuthRefreshFailure(err, source)
		return false
	}

	// Refresh succeeded - reset OAuth backoff state
	a.rateLimitFailCount = 0
	a.rateLimitPaused = false
	a.rateLimitResumeAt = time.Time{}

	// CRITICAL: refresh tokens are one-time use, persist the new pair immediately.
	a.applyRefreshedTokens(newTokens, creds.AccessToken)
	a.logger.Info("OAuth token refreshed after auth failures",
		"source", source,
		"expires_in_hours", newTokens.ExpiresIn/3600)
	return true
}

// tryPausedAuthRecovery makes a bounded attempt to leave the auth-paused state.
// Without it the only exit is Claude Code independently rewriting credentials,
// which can leave polling dead for hours or days (issue #111). Returns true when
// polling may resume this cycle.
func (a *AnthropicAgent) tryPausedAuthRecovery(ctx context.Context) bool {
	now := time.Now()
	if a.authRetryAt.IsZero() || now.Before(a.authRetryAt) {
		return false
	}

	a.authRetryCount++
	a.authRetryAt = now.Add(authRetryBackoff(a.authRetryCount))
	a.logger.Info("Attempting recovery from paused Anthropic polling",
		"attempt", a.authRetryCount,
		"next_retry_at", a.authRetryAt)

	if !a.tryOAuthRecovery(ctx, "auth pause retry") {
		return false
	}

	// Keep the escalating schedule until a poll actually succeeds - the fresh
	// token may still be rejected, and retries must not restart at 15m forever.
	nextRetry, attempts := a.authRetryAt, a.authRetryCount
	a.resumeAuth()
	a.authRetryAt, a.authRetryCount = nextRetry, attempts
	a.logger.Info("Auth failure pause lifted - token refreshed via OAuth")
	return true
}

// proactiveRefresh attempts to refresh the OAuth token before it expires.
// Respects rate limit backoff to avoid burning refresh tokens.
// Skips proactive refresh if Claude Code is running to avoid competing for the
// same refresh token (onWatch refreshes would invalidate Claude Code's pending
// refresh and cause re-authentication).
func (a *AnthropicAgent) proactiveRefresh(ctx context.Context, creds *api.AnthropicCredentials) {
	if !a.autoRefreshAllowed() {
		a.logger.Debug("Skipping proactive OAuth refresh - auto_refresh_tokens disabled")
		return
	}
	// Skip if these are credentials we already refreshed away from but could
	// not persist. They still look expiring on disk, so without this guard the
	// agent would mint - and burn - a new one-time-use refresh token on every
	// single poll, which invalidates Claude Code's session.
	if creds.AccessToken != "" && creds.AccessToken == a.supersededToken {
		a.logger.Debug("Skipping proactive OAuth refresh - stored credentials already superseded by an unsaved refresh")
		return
	}
	// Skip if Claude Code is running - avoid competing for the same refresh token.
	// onWatch refreshing burns Claude Code's scheduled refresh, causing invalid_grant.
	if a.claudeCodeRunning() {
		a.logger.Debug("Skipping proactive OAuth refresh - Claude Code is running",
			"expires_in", creds.ExpiresIn.Round(time.Second))
		return
	}

	// Skip if in rate limit backoff
	if a.rateLimitPaused && time.Now().Before(a.rateLimitResumeAt) {
		a.logger.Debug("Skipping proactive OAuth refresh - in rate limit backoff",
			"resume_at", a.rateLimitResumeAt)
		return
	}

	a.logger.Info("Token expiring soon, attempting proactive OAuth refresh",
		"expires_in", creds.ExpiresIn.Round(time.Second))

	newTokens, err := a.refreshOAuth(ctx, a.refreshTokenFor(creds))
	if err != nil {
		if errors.Is(err, api.ErrOAuthRateLimited) {
			a.rateLimitFailCount++
			backoff := api.RetryAfter(err)
			if backoff > 0 {
				a.rateLimitPaused = true
				a.rateLimitResumeAt = time.Now().Add(backoff)
				a.logger.Warn("Proactive OAuth refresh rate limited - using server Retry-After",
					"fail_count", a.rateLimitFailCount,
					"retry_after", backoff)
			} else {
				backoff = rateLimitBackoff(a.rateLimitFailCount)
				a.rateLimitPaused = true
				a.rateLimitResumeAt = time.Now().Add(backoff)
				a.logger.Warn("Proactive OAuth refresh rate limited - backing off",
					"fail_count", a.rateLimitFailCount,
					"backoff", backoff)
			}
		} else if errors.Is(err, api.ErrOAuthInvalidGrant) {
			a.authFailCount = maxAuthFailures
			a.pauseAuth(a.lastToken)
			a.logger.Error("Proactive OAuth refresh - invalid_grant, polling PAUSED",
				"error", err,
				"action", a.reauthAdvice())
		} else {
			a.logger.Error("Proactive OAuth refresh failed", "error", err)
		}
		return
	}

	// Proactive refresh succeeded - reset all backoff state
	a.rateLimitFailCount = 0
	a.rateLimitPaused = false
	a.rateLimitResumeAt = time.Time{}

	// CRITICAL: Save new tokens to disk IMMEDIATELY
	a.applyRefreshedTokens(newTokens, creds.AccessToken)
	a.logger.Info("Proactively refreshed OAuth token",
		"expires_in_hours", newTokens.ExpiresIn/3600)

	// Reset auth failures since we have fresh credentials
	if a.authPaused {
		a.resumeAuth()
		a.logger.Info("Auth failure pause lifted - token refreshed via OAuth")
	}
}

// syncDefaultLogin makes the System default follow the account signed in to
// ~/.claude, so a /login to another account starts that account's own history
// instead of continuing the previous one's. The open usage session belongs to
// the previous account and is closed, and the API schedule is read again for
// the new one.
//
// It reports false when a changed login could not be recorded; the poll then
// stores nothing, since the System default still names the previous account.
func (a *AnthropicAgent) syncDefaultLogin() bool {
	if a.accountID != 0 || a.accounts == nil || a.store == nil {
		return true
	}
	if err := a.accounts.SyncDefault(); err != nil {
		return false
	}
	id := a.store.AnthropicDefaultAccountID()
	if a.defaultSeen != 0 && id != a.defaultSeen {
		if a.sm != nil {
			a.sm.Close()
		}
		a.lastAPIPoll = time.Time{}
		a.lastAPIPollRead = false
		if a.tokenRefresh != nil && a.storedToken != "" {
			a.awaitingToken = true
			a.switchedFromToken = a.storedToken
		}
		a.forgetAlertState()
	}
	a.defaultSeen = id
	return true
}

// forgetAlertState clears the System default's alert history after a /login
// switch: the alerts sent were the previous account's, and must not keep the
// new account's from firing.
func (a *AnthropicAgent) forgetAlertState() {
	names, err := a.store.QueryAllAnthropicQuotaNamesForAccount(a.defaultSeen)
	if err != nil {
		return
	}
	if cur, err := a.store.QueryAllAnthropicQuotaNamesForAccount(a.store.AnthropicDefaultAccountID()); err == nil {
		names = append(names, cur...)
	}
	for _, name := range names {
		if err := a.store.ClearNotificationLog("anthropic", name); err != nil {
			a.logger.Warn("Failed to clear Anthropic alert history after a login switch", "quota", name, "error", err)
		}
	}
}

// tokenTooNew reports, for the System default, whether the stored token is
// younger than anthropicLoginSwitchGrace: it may belong to a /login whose
// identity file is not written yet, so the usage API is not asked with it
// and nothing made with it is stored. The next API poll is then due at once
// rather than in N cycles.
func (a *AnthropicAgent) tokenTooNew() bool {
	if a.accountID != 0 || a.accounts == nil || a.externalTokenAt.IsZero() ||
		time.Since(a.externalTokenAt) >= anthropicLoginSwitchGrace {
		return false
	}
	a.logger.Debug("Stored Anthropic token is new; waiting before using it")
	a.lastAPIPoll, a.lastAPIPollRead = time.Time{}, true
	return true
}

// snapshotAccount is the account this poll's snapshots are stored under: the
// agent's own, or for the System default the account it was checked to be at
// the start of the poll (never "whatever the default is at insert time").
func (a *AnthropicAgent) snapshotAccount() int64 {
	if a.accountID == 0 && a.accounts != nil && a.defaultSeen > 0 {
		return a.defaultSeen
	}
	return a.accountID
}

// defaultLoginUnchanged reports whether ~/.claude is still signed in to the
// account this poll started with. Always true for a profile account or
// without a router.
func (a *AnthropicAgent) defaultLoginUnchanged() bool {
	if a.accountID != 0 || a.accounts == nil || a.store == nil {
		return true
	}
	if err := a.accounts.SyncDefault(); err != nil {
		return false
	}
	return a.store.AnthropicDefaultAccountID() == a.defaultSeen
}

// poll performs a single Anthropic poll cycle: fetch quotas, store snapshot, process with tracker.
func (a *AnthropicAgent) poll(ctx context.Context) {
	if a.pollingCheck != nil && !a.pollingCheck() {
		return // polling disabled for this provider
	}

	// Notice a /login switch in ~/.claude before anything is stored.
	if !a.syncDefaultLogin() {
		return
	}

	// Save a refreshed pair that an earlier poll could not persist.
	a.retryPendingSave()

	// Statusline bridge: try to read rate limit data from Claude Code's statusline
	// output file. If fresh and valid, use it and skip the rate-limited OAuth usage API.
	// Falls back to API polling if data is stale, missing, corrupt, or out of range.
	if a.statuslinePath != "" && isStatuslineFresh(a.statuslinePath, a.statuslineStaleness) {
		rl, origin, err := readStatuslineSample(a.statuslinePath)
		if err != nil {
			a.logger.Info("Statusline read error, falling back to API polling", "error", err)
		} else if !isValidStatuslineData(rl) {
			a.logger.Warn("Statusline data invalid, falling back to API polling")
		} else if now := time.Now().UTC(); a.recordOtherAccountSample(rl, origin, now) {
			// The fresh sample is another Claude login's (stored under that
			// account) or an unidentified one's (skipped). It says nothing
			// about the System default account,
			// so none of the default's statusline steps run. The default keeps
			// the hybrid API cadence it has whenever a statusline is fresh, so
			// this never adds API calls.
			if a.apiPollingDisabled || !a.beginSupplementalAPIPoll() {
				return
			}
		} else {
			// Stamp the snapshot with the file's mtime, not the poll time: the
			// payload has no timestamp and may be up to the staleness window old.
			// Dedupe uses the raw mtime so a future (clamped) mtime still dedupes.
			rawMtime, _ := readStatuslineMtime(a.statuslinePath)
			snapshot := statuslineToSnapshot(rl, readStatuslineCapturedAt(a.statuslinePath, now))
			if !a.defaultLoginUnchanged() {
				// Resolving this sample noticed a /login in ~/.claude: the
				// next poll records the switch and stores the new account's
				// samples under it.
				return
			}
			snapshot.AccountID = a.snapshotAccount()
			var inserted bool
			var err error
			if olderThanStored(a.store, snapshot.AccountID, snapshot) {
				// An idle session's last reading: the account has moved on.
				a.logger.Debug("Skipping statusline sample older than the stored usage")
			} else {
				inserted, err = a.insertStatuslineSnapshot(snapshot, rawMtime)
			}
			if err != nil {
				a.logger.Error("Failed to insert statusline snapshot", "error", err)
				return // don't fall through to API polling on DB error
			}
			if !inserted {
				// Same file, same mtime: the data is already stored. Still a
				// successful refresh for freshness purposes.
				a.logger.Debug("Statusline unchanged, skipping duplicate snapshot",
					"captured_at", snapshot.CapturedAt.Format(time.RFC3339))
			}
			// The statusline path is a successful refresh even when the OAuth
			// API later fails this cycle: freshness is what the record means.
			pollSucceeded("anthropic", a.accountKey())
			// Only new data goes to the tracker. The unchanged sample was
			// processed when it was stored; replaying it is older than any API
			// sample since, and re-runs reset detection on stale data.
			if a.tracker != nil && inserted {
				if err := a.tracker.Process(snapshot); err != nil {
					a.logger.Error("Anthropic tracker processing failed", "error", err)
				}
			}
			// Hybrid: periodically do a full API poll for supplementary quotas
			// (seven_day_sonnet, extra_usage, etc.) that statusline doesn't
			// provide. On such a cycle the API snapshot decides about the
			// auto-starter: the statusline file only changes on interactive
			// replies, so it can miss a session started elsewhere.
			apiDue := a.beginSupplementalAPIPoll()
			if !apiDue {
				a.maybeAutoStartSessionFromStatusline(ctx, snapshot)
			}
			a.pollCycleCount++
			a.logger.Info("Anthropic poll complete",
				"source", "statusline",
				"quota_count", len(snapshot.Quotas),
				"cycle", a.pollCycleCount)
			if a.rateLimitFailCount > 0 {
				a.rateLimitFailCount--
			}
			if apiDue {
				a.logger.Info("Hybrid API poll triggered",
					"cycle", a.pollCycleCount,
					"interval", a.apiPollInterval())
				// Fall through to the API polling path below
			} else {
				return // Statusline only - skip API polling this cycle
			}
		}
	}

	// "Statusline only" mode: never touch the OAuth usage API, even when the
	// statusline file is stale or missing. Everything below is the API path,
	// which serves only "auto" (hybrid) and "api" modes. Without this guard a
	// stale or absent statusline silently falls through to FetchQuotas, breaking
	// the documented contract of statusline-only mode - common in headless usage
	// (SDK/--print/remote-control) where no interactive TUI refreshes the file.
	if a.apiPollingDisabled {
		// Statusline-only mode. The file is either absent or older than the
		// staleness window: the card's data cannot advance, and the reason is
		// the source itself rather than a network/auth failure.
		if a.statuslinePath != "" && !isStatuslineFresh(a.statuslinePath, a.statuslineStaleness) {
			if registry := GetPollStatusRegistry(); registry != nil {
				registry.Report("anthropic", a.accountKey(), PollOutcomeSourceStale)
			}
		}
		return
	}

	// Proactive OAuth refresh. Skipped while paused: an expired token is always
	// "expiring soon", so this would retry on every single poll. Recovery from
	// the paused state is owned by tryPausedAuthRecovery, which is bounded.
	if a.credsRefresh != nil && !a.authPaused {
		if creds := a.credsRefresh(); creds != nil {
			// Check if token is expiring soon or already expired
			if creds.IsExpiringSoon(tokenRefreshThreshold) && a.refreshTokenFor(creds) != "" {
				a.proactiveRefresh(ctx, creds)
			}
		}
	}

	// Refresh token before each poll (picks up rotated credentials from disk)
	var newToken string
	if a.tokenRefresh != nil {
		newToken = a.tokenRefresh()
		if newToken != "" && newToken == a.supersededToken {
			// Stored credentials are behind an OAuth refresh we could not
			// persist - keep the in-memory token rather than downgrading.
			a.logger.Debug("Ignoring stored credentials superseded by an unsaved OAuth refresh")
			newToken = a.lastToken
		}
		if newToken != "" && newToken != a.lastToken {
			if a.lastToken != "" {
				a.externalTokenAt = time.Now()
			}
			a.client.SetToken(newToken)
			a.lastToken = newToken
			// A genuinely different stored token means Claude Code or another
			// writer rotated the credentials. Any unsaved refresh state is now
			// obsolete, so stop preferring the in-memory refresh token.
			a.clearPendingTokens()
			a.logger.Info("Anthropic token refreshed from credentials")

			// If we were paused due to auth failures and credentials changed, resume
			if a.authPaused && newToken != a.lastFailedToken {
				a.resumeAuth()
				a.logger.Info("Auth failure pause lifted - new credentials detected")
			}

			// If we were in rate limit backoff and credentials changed, resume
			if a.rateLimitPaused {
				a.rateLimitPaused = false
				a.rateLimitFailCount = 0
				a.rateLimitResumeAt = time.Time{}
				a.logger.Info("Rate limit backoff lifted - new credentials detected")
			}
		}
	}

	// If auth is paused, skip polling until credentials change or a bounded
	// OAuth recovery attempt succeeds.
	if a.authPaused && !a.tryPausedAuthRecovery(ctx) {
		return
	}

	if a.tokenTooNew() {
		return
	}

	resp, err := a.client.FetchQuotas(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Rate limited (429) - attempt token refresh to get fresh rate limit window.
		//
		// WORKAROUND for Anthropic API rate limiting (GitHub issue #16):
		// Anthropic's /api/oauth/usage endpoint has aggressive rate limits (~5 requests
		// per token before 429). However, each NEW access token gets a fresh rate limit
		// window. By refreshing the OAuth token when rate limited, we can bypass the
		// limit and continue polling without waiting 5+ minutes.
		//
		// Key insight: Rate limits are per-access-token, not per-account. Refresh tokens
		// are one-time use (OAuth refresh token rotation), so we MUST save both the new
		// access token AND new refresh token after each refresh.
		//
		// See: https://github.com/anthropics/claude-code/issues/31021
		if errors.Is(err, api.ErrAnthropicRateLimited) {
			a.logger.Warn("Anthropic rate limited (429), attempting token refresh bypass")

			// If in rate limit backoff, skip the OAuth refresh to avoid burning tokens
			if a.rateLimitPaused {
				if time.Now().Before(a.rateLimitResumeAt) {
					a.logger.Warn("OAuth refresh in backoff, skipping token refresh attempt",
						"resume_at", a.rateLimitResumeAt,
						"fail_count", a.rateLimitFailCount)
					return
				}
				// Backoff expired - decay failCount so retries don't escalate forever.
				// If retry succeeds, failCount resets to 0. If retry fails,
				// failCount stays flat (decremented here, incremented below).
				if a.rateLimitFailCount > 0 {
					a.rateLimitFailCount--
				}
				a.rateLimitPaused = false
				a.logger.Info("OAuth rate limit backoff expired, retrying refresh",
					"fail_count", a.rateLimitFailCount)
			}

			if a.credsRefresh != nil {
				// creds is read from storage now, never from memory: Claude
				// Code (for example the auto-starter's `claude -p` turn) may
				// have rotated the tokens since this poll began.
				if creds := a.credsRefresh(); creds != nil && a.refreshTokenFor(creds) != "" {
					if a.storedTokenIsNewer(creds) {
						// Storage already holds a newer access token, which has
						// its own fresh rate-limit window. Use it rather than
						// spend the refresh token Claude Code just received.
						a.logger.Info("Stored Anthropic token changed during this poll, retrying with it instead of refreshing")
						a.client.SetToken(creds.AccessToken)
						a.lastToken = creds.AccessToken
						a.externalTokenAt = time.Now()
						resp, err = a.client.FetchQuotas(ctx)
						if err != nil {
							if ctx.Err() != nil {
								return
							}
							a.logger.Warn("Retry with the stored token failed, will retry next poll", "error", err)
							pollFailed("anthropic", a.accountKey(), err)
							return
						}
						goto processResponse
					}
					// Reusing a stored access token above spends no refresh token.
					// Only an OAuth refresh needs these safety guards.
					if !a.autoRefreshAllowed() {
						a.logger.Debug("Skipping 429 bypass refresh - auto_refresh_tokens disabled")
						return
					}
					if a.claudeCodeRunning() {
						a.logger.Debug("Claude Code running, skipping 429 bypass refresh")
						return
					}
					newTokens, refreshErr := a.refreshOAuth(ctx, a.refreshTokenFor(creds))
					if refreshErr != nil {
						// Classify the OAuth refresh failure
						if errors.Is(refreshErr, api.ErrOAuthRateLimited) {
							// OAuth endpoint itself is rate limited - apply backoff.
							// Prefer server-provided Retry-After header if available.
							a.rateLimitFailCount++
							backoff := api.RetryAfter(refreshErr)
							if backoff > 0 {
								a.rateLimitPaused = true
								a.rateLimitResumeAt = time.Now().Add(backoff)
								a.logger.Warn("OAuth refresh rate limited - using server Retry-After",
									"fail_count", a.rateLimitFailCount,
									"retry_after", backoff,
									"resume_at", a.rateLimitResumeAt)
							} else {
								backoff = rateLimitBackoff(a.rateLimitFailCount)
								a.rateLimitResumeAt = time.Now().Add(backoff)
								if a.rateLimitFailCount >= maxRateLimitFailures {
									a.rateLimitPaused = true
									a.logger.Error("OAuth refresh rate limited - entering extended backoff",
										"fail_count", a.rateLimitFailCount,
										"backoff", backoff,
										"resume_at", a.rateLimitResumeAt)
								} else {
									a.rateLimitPaused = true
									a.logger.Warn("OAuth refresh rate limited - backing off",
										"fail_count", a.rateLimitFailCount,
										"backoff", backoff,
										"resume_at", a.rateLimitResumeAt)
								}
							}
						} else if errors.Is(refreshErr, api.ErrOAuthInvalidGrant) {
							// Terminal: refresh token revoked/expired - pause like auth errors
							a.authFailCount = maxAuthFailures
							a.pauseAuth(a.lastToken)
							a.logger.Error("OAuth refresh token invalid (invalid_grant) - polling PAUSED",
								"error", refreshErr,
								"action", a.reauthAdvice())
							a.sendAuthErrorNotification(
								"OAuth refresh token expired",
								"Refresh token is invalid or revoked. "+a.reauthAdvice(),
								false,
							)
						} else {
							// Transient OAuth error - apply mild backoff
							a.rateLimitFailCount++
							if a.rateLimitFailCount >= maxRateLimitFailures {
								backoff := rateLimitBackoff(a.rateLimitFailCount)
								a.rateLimitPaused = true
								a.rateLimitResumeAt = time.Now().Add(backoff)
								a.logger.Warn("OAuth refresh failed repeatedly - backing off",
									"error", refreshErr,
									"fail_count", a.rateLimitFailCount,
									"backoff", backoff)
							} else {
								a.logger.Warn("Rate limit bypass failed - token refresh error",
									"error", refreshErr,
									"fail_count", a.rateLimitFailCount)
							}
						}
						return
					}

					// OAuth refresh succeeded - reset backoff state
					a.rateLimitFailCount = 0
					a.rateLimitPaused = false
					a.rateLimitResumeAt = time.Time{}

					// Save new tokens immediately (refresh tokens are one-time use!)
					a.applyRefreshedTokens(newTokens, creds.AccessToken)
					a.logger.Info("Token refreshed to bypass rate limit, retrying...")

					// Retry with fresh token
					resp, err = a.client.FetchQuotas(ctx)
					if err != nil {
						if ctx.Err() != nil {
							return
						}
						if errors.Is(err, api.ErrAnthropicRateLimited) {
							a.logger.Warn("Still rate limited after token refresh, will retry next poll")
						} else {
							a.logger.Error("Retry after token refresh failed", "error", err)
						}
						pollFailed("anthropic", a.accountKey(), err)
						return
					}
					// Success! Fall through to process the response
					a.logger.Info("Rate limit bypassed successfully with refreshed token")
				} else {
					a.logger.Warn("Rate limit bypass unavailable - no refresh token")
					return
				}
			} else {
				a.logger.Warn("Rate limit bypass unavailable - no credentials refresh configured")
				return
			}
		}

		// Skip remaining error handling if rate limit was successfully bypassed (err is now nil)
		if err == nil {
			goto processResponse
		}

		// On auth error (401 or 403), force token re-read and retry once
		if isAuthError(err) && a.tokenRefresh != nil {
			a.logger.Warn("Anthropic auth error, forcing credential re-read", "error", err)
			a.lastToken = "" // force re-read even if token hasn't changed on disk
			if retryToken := a.tokenRefresh(); retryToken != "" {
				a.client.SetToken(retryToken)
				a.lastToken = retryToken
				a.logger.Info("Retrying with refreshed token")
				resp, err = a.client.FetchQuotas(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					// Retry also failed - count this as an auth failure
					if isAuthError(err) {
						a.authFailCount++
						a.logger.Error("Anthropic auth retry failed",
							"error", err,
							"failure_count", a.authFailCount,
							"max_failures", maxAuthFailures)

						if a.authFailCount >= maxAuthFailures {
							// Before pausing, try one OAuth refresh: the stored
							// access token may simply have expired with no Claude
							// Code session around to rotate it (issue #111).
							// Re-reading the same expired credentials, which is
							// all tokenRefresh does, can never fix that.
							if a.tryOAuthRecovery(ctx, "auth failure") {
								resp, err = a.client.FetchQuotas(ctx)
								if err == nil {
									a.authFailCount = 0
									a.lastFailedToken = ""
									a.logger.Info("Auth recovered via OAuth refresh")
									goto processResponse
								}
								if ctx.Err() != nil {
									return
								}
								a.logger.Error("Poll after OAuth recovery refresh failed", "error", err)
							}
							if a.authPaused {
								// Already paused by the refresh attempt (invalid_grant)
								return
							}
							a.pauseAuth(retryToken)
							a.logger.Error("Anthropic polling PAUSED due to repeated auth failures",
								"failure_count", a.authFailCount,
								"action", a.reauthAdvice())
							a.sendAuthErrorNotification(
								"Anthropic polling paused",
								fmt.Sprintf("Repeated auth failures (%d). %s", a.authFailCount, a.reauthAdvice()),
								false,
							)
						}
					} else {
						a.logger.Error("Anthropic retry failed with non-auth error", "error", err)
					}
					return
				}
				// Retry succeeded - reset auth failure count and fall through
				a.authFailCount = 0
			} else {
				a.logger.Error("No Anthropic token available after re-read")
				return
			}
		} else {
			a.logger.Error("Failed to fetch Anthropic quotas", "error", err)
			pollFailed("anthropic", a.accountKey(), err)
			return
		}
	} else {
		// Success - decay rate limit backoff. Auth state is reset below, at
		// processResponse, so the recovery paths that jump straight there
		// clear it too.
		if a.rateLimitFailCount > 0 {
			a.rateLimitFailCount--
		}
	}

processResponse:
	if !a.defaultLoginUnchanged() {
		// ~/.claude was signed in to another account while the request was
		// in flight: the token used and the account signed in may differ, so
		// the response could belong to either. The next poll starts clean.
		a.logger.Info("Claude login in ~/.claude changed during the poll; discarding the response")
		return
	}
	if a.awaitingToken {
		if a.lastToken == a.switchedFromToken {
			a.logger.Info("Waiting for the new Claude login's token; discarding a response made with the previous one")
			return
		}
		a.awaitingToken = false
		a.switchedFromToken = ""
	}
	if a.tokenTooNew() {
		return
	}
	pollSucceeded("anthropic", a.accountKey())
	// Reaching here means a poll succeeded, whether directly or via one of the
	// recovery paths that goto here. Clear all auth failure and retry
	// scheduling so a later pause starts from a fresh backoff rather than
	// inheriting a stale, already-elapsed deadline.
	a.authFailCount = 0
	a.authRetryCount = 0
	a.authRetryAt = time.Time{}

	// Convert to snapshot and store
	now := time.Now().UTC()
	snapshot := resp.ToSnapshot(now)
	snapshot.AccountID = a.snapshotAccount()

	if _, err := a.store.InsertAnthropicSnapshot(snapshot); err != nil {
		a.logger.Error("Failed to insert Anthropic snapshot", "error", err)
		return
	}
	a.storedToken = a.lastToken

	// Process with tracker (log error but don't stop)
	if a.tracker != nil {
		if err := a.tracker.Process(snapshot); err != nil {
			a.logger.Error("Anthropic tracker processing failed", "error", err)
		}
	}

	a.maybeAutoStartSession(ctx, snapshot)

	// Check notification thresholds
	if a.notifier != nil {
		for _, q := range snapshot.Quotas {
			a.notifier.Check(notify.QuotaStatus{
				Provider:     "anthropic",
				QuotaKey:     q.Name,
				Utilization:  q.Utilization,
				ResetAt:      derefTime(q.ResetsAt),
				AccountID:    a.accountKey(),
				AccountLabel: a.accountLabel,
			})
		}
	}

	// Report to session manager - extract utilization values for change detection.
	// Use fixed order matching UI columns: five_hour, seven_day, seven_day_sonnet
	// (alphabetical sort would put monthly_limit between them, breaking the mapping).
	if a.sm != nil {
		// Build a map for O(1) lookup
		quotaMap := make(map[string]float64, len(snapshot.Quotas))
		for _, q := range snapshot.Quotas {
			quotaMap[q.Name] = q.Utilization
		}
		// Report in fixed order matching session columns (sub, search, tool)
		values := []float64{
			quotaMap["five_hour"],        // Column 0: 5-Hour %
			quotaMap["seven_day"],        // Column 1: Weekly %
			quotaMap["seven_day_sonnet"], // Column 2: Sonnet %
		}
		a.sm.ReportPoll(values)
	}

	// Log poll completion
	quotaCount := len(snapshot.Quotas)
	var maxUtil float64
	for _, q := range snapshot.Quotas {
		if q.Utilization > maxUtil {
			maxUtil = q.Utilization
		}
	}

	// Any completed API poll resets the supplementary schedule, including one
	// reached because the statusline was stale rather than because the hybrid
	// slot came due.
	a.noteAPIPoll()

	a.logger.Info("Anthropic poll complete",
		"source", "api",
		"quota_count", quotaCount,
		"max_utilization", maxUtil,
	)
}
