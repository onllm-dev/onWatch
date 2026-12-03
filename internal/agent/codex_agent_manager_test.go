package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

type codexManagerFixture struct {
	manager     *CodexAgentManager
	store       *store.Store
	logger      *slog.Logger
	profilesDir string
}

func newCodexManagerFixture(t *testing.T) *codexManagerFixture {
	t.Helper()

	home := t.TempDir()
	testhome.SetTestHome(t, home)
	t.Setenv("CODEX_HOME", "")
	// Pin OpenCode detection under the temp HOME so DetectCodexCredentials never
	// reads the host's real ~/.local/share/opencode/auth.json (issue #78 path).
	t.Setenv("OPENCODE_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	str, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { str.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := tracker.NewCodexTracker(str, logger)
	manager := NewCodexAgentManager(str, tr, time.Hour, logger)
	manager.profilesDir = filepath.Join(home, ".onwatch", "codex-profiles")
	if err := os.MkdirAll(manager.profilesDir, 0o700); err != nil {
		t.Fatalf("mkdir profiles dir: %v", err)
	}
	manager.SetPollingCheck(func() bool { return false })
	manager.ctx, manager.cancel = context.WithCancel(context.Background())
	t.Cleanup(func() {
		manager.stopAllAgents()
		if manager.cancel != nil {
			manager.cancel()
		}
	})

	return &codexManagerFixture{
		manager:     manager,
		store:       str,
		logger:      logger,
		profilesDir: manager.profilesDir,
	}
}

func (f *codexManagerFixture) writeProfile(t *testing.T, profile CodexProfile) string {
	t.Helper()

	filename := profile.Name
	if filename == "" {
		filename = "unnamed"
	}
	path := filepath.Join(f.profilesDir, filename+".json")
	data, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	return path
}

func (f *codexManagerFixture) instance(profile string) *CodexAgentInstance {
	f.manager.mu.RLock()
	defer f.manager.mu.RUnlock()
	return f.manager.instances[profile]
}

func makeCodexIDToken(t *testing.T, exp time.Time, accountID, userID string) string {
	t.Helper()

	claims := map[string]interface{}{
		"exp": exp.Unix(),
	}
	authClaims := map[string]interface{}{}
	if accountID != "" {
		authClaims["chatgpt_account_id"] = accountID
	}
	if userID != "" {
		authClaims["chatgpt_user_id"] = userID
		authClaims["user_id"] = userID
	}
	if len(authClaims) > 0 {
		claims["https://api.openai.com/auth"] = authClaims
	}

	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal id token claims: %v", err)
	}

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	body := base64.RawURLEncoding.EncodeToString(payload)
	return header + "." + body + "."
}

func TestNewCodexAgentManager_Defaults(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)

	manager := NewCodexAgentManager(nil, nil, 15*time.Second, nil)
	if manager.logger == nil {
		t.Fatal("expected default logger")
	}
	if manager.interval != 15*time.Second {
		t.Fatalf("interval = %v, want 15s", manager.interval)
	}
	// profilesDir is no longer set by constructor - must be set via SetProfilesDir
	if manager.profilesDir != "" {
		t.Fatalf("profilesDir = %q, want empty (set via SetProfilesDir)", manager.profilesDir)
	}
	if manager.scanInterval != 30*time.Second {
		t.Fatalf("scanInterval = %v, want 30s", manager.scanInterval)
	}
	if manager.instances == nil || manager.lastScanProfiles == nil {
		t.Fatal("expected manager maps to be initialized")
	}
}

func TestCodexAgentManager_LoadAndStartProfiles(t *testing.T) {
	fx := newCodexManagerFixture(t)

	work := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	work.Tokens.AccessToken = "work-token"
	personal := CodexProfile{Name: "personal", AccountID: "acct-personal", SavedAt: time.Now().UTC()}
	personal.Tokens.AccessToken = "personal-token"
	fx.writeProfile(t, work)
	fx.writeProfile(t, personal)

	if err := fx.manager.loadAndStartProfiles(); err != nil {
		t.Fatalf("loadAndStartProfiles: %v", err)
	}

	waitUntil(t, time.Second, func() bool {
		return fx.instance("work") != nil && fx.instance("personal") != nil
	}, "profiles to start")

	if len(fx.manager.GetRunningProfiles()) != 2 {
		t.Fatalf("running profiles = %d, want 2", len(fx.manager.GetRunningProfiles()))
	}
	if len(fx.manager.lastScanProfiles) != 2 {
		t.Fatalf("tracked scan profiles = %d, want 2", len(fx.manager.lastScanProfiles))
	}

	accounts, err := fx.store.QueryProviderAccounts("codex")
	if err != nil {
		t.Fatalf("QueryProviderAccounts: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("provider account count = %d, want 2", len(accounts))
	}
}

func TestCodexAgentManager_ProfileUsageRequests_KeepAccountIDsIsolated(t *testing.T) {
	fx := newCodexManagerFixture(t)
	type usageRequest struct {
		authorization string
		accountID     string
	}
	requests := make(chan usageRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- usageRequest{
			authorization: r.Header.Get("Authorization"),
			accountID:     r.Header.Get("ChatGPT-Account-Id"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":25,"reset_at":1766000000,"limit_window_seconds":18000}}}`)
	}))
	t.Cleanup(server.Close)

	profiles := []CodexProfile{
		{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()},
		{Name: "personal", AccountID: "acct-personal", SavedAt: time.Now().UTC()},
	}
	for i := range profiles {
		profiles[i].Tokens.AccessToken = profiles[i].Name + "-token"
		fx.writeProfile(t, profiles[i])
	}
	if err := fx.manager.loadAndStartProfiles(); err != nil {
		t.Fatalf("loadAndStartProfiles: %v", err)
	}
	for _, profile := range profiles {
		instance := fx.instance(profile.Name)
		if instance == nil {
			t.Fatalf("missing agent for profile %q", profile.Name)
		}
		// Background polling is disabled by the fixture. Redirect each real
		// manager-created client before exercising its usage request.
		api.WithCodexBaseURL(server.URL)(instance.Agent.client)
	}

	// Return to the first profile after the second to detect shared account
	// metadata as well as missing account headers.
	for _, profile := range []CodexProfile{profiles[0], profiles[1], profiles[0]} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := fx.instance(profile.Name).Agent.client.FetchUsage(ctx)
		cancel()
		if err != nil {
			t.Fatalf("FetchUsage(%s): %v", profile.Name, err)
		}
		request := <-requests
		if request.accountID != profile.AccountID {
			t.Errorf("profile %s account header = %q, want %q", profile.Name, request.accountID, profile.AccountID)
		}
		if request.authorization != "Bearer "+profile.Tokens.AccessToken {
			t.Errorf("profile %s authorization did not use its own token", profile.Name)
		}
	}
}

func TestCodexAgentManager_LoadAndStartProfile_DerivesNameAndSkipsDuplicate(t *testing.T) {
	fx := newCodexManagerFixture(t)

	path := filepath.Join(fx.profilesDir, "derived.json")
	if err := os.WriteFile(path, []byte(`{"account_id":"acct-derived","tokens":{"access_token":"first-token"}}`), 0o600); err != nil {
		t.Fatalf("write derived profile: %v", err)
	}

	if err := fx.manager.loadAndStartProfile(path); err != nil {
		t.Fatalf("loadAndStartProfile: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("derived") != nil }, "derived profile to start")

	if got := fx.instance("derived").Profile.Name; got != "derived" {
		t.Fatalf("derived profile name = %q, want derived", got)
	}

	if err := fx.manager.loadAndStartProfile(path); err != nil {
		t.Fatalf("second loadAndStartProfile: %v", err)
	}
	if len(fx.manager.GetRunningProfiles()) != 1 {
		t.Fatalf("running profiles after duplicate load = %d, want 1", len(fx.manager.GetRunningProfiles()))
	}
}

func TestCodexAgentManager_StartAgentForProfile_WiresNotifierChecksAndRefresh(t *testing.T) {
	fx := newCodexManagerFixture(t)

	defaultAccount, err := fx.store.GetOrCreateProviderAccount("codex", "default")
	if err != nil {
		t.Fatalf("GetOrCreateProviderAccount(default): %v", err)
	}

	profile := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	profile.Tokens.AccessToken = "token-one"
	fx.writeProfile(t, profile)

	notifier := notify.New(fx.store, fx.logger)
	fx.manager.SetNotifier(notifier)

	var globalEnabled atomic.Bool
	var accountEnabled atomic.Bool
	globalEnabled.Store(true)
	accountEnabled.Store(true)
	fx.manager.SetPollingCheck(func() bool { return globalEnabled.Load() })
	fx.manager.SetAccountPollingCheck(func(accountID int64) bool {
		return accountEnabled.Load() && accountID == defaultAccount.ID
	})

	if err := fx.manager.startAgentForProfile(profile); err != nil {
		t.Fatalf("startAgentForProfile: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("work") != nil }, "work profile to start")

	instance := fx.instance("work")
	if instance.DBAccountID != defaultAccount.ID {
		t.Fatalf("db account id = %d, want %d", instance.DBAccountID, defaultAccount.ID)
	}
	if instance.Agent.notifier != notifier {
		t.Fatal("expected notifier to be propagated to agent")
	}
	if !instance.Agent.pollingCheck() {
		t.Fatal("expected polling to be enabled when both gates allow it")
	}

	globalEnabled.Store(false)
	if instance.Agent.pollingCheck() {
		t.Fatal("expected global polling check to disable polling")
	}
	globalEnabled.Store(true)
	accountEnabled.Store(false)
	if instance.Agent.pollingCheck() {
		t.Fatal("expected per-account polling check to disable polling")
	}
	accountEnabled.Store(true)

	profile.Tokens.AccessToken = "token-two"
	fx.writeProfile(t, profile)
	if got := instance.Agent.tokenRefresh(); got != "token-two" {
		t.Fatalf("tokenRefresh() = %q, want token-two", got)
	}

	accounts, err := fx.store.QueryProviderAccounts("codex")
	if err != nil {
		t.Fatalf("QueryProviderAccounts: %v", err)
	}
	if len(accounts) != 1 || accounts[0].Name != "work" || accounts[0].ID != defaultAccount.ID {
		t.Fatalf("provider accounts = %+v, want renamed default account", accounts)
	}
}

func TestCodexAgentManager_StartDefaultAgent(t *testing.T) {
	fx := newCodexManagerFixture(t)

	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	authPath := filepath.Join(authDir, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"default-token","refresh_token":"refresh","id_token":"id","account_id":"acct-default"}}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	if err := fx.manager.startDefaultAgent(); err != nil {
		t.Fatalf("startDefaultAgent: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("default") != nil }, "default profile to start")

	instance := fx.instance("default")
	if instance.Profile.Name != "default" {
		t.Fatalf("default profile name = %q, want default", instance.Profile.Name)
	}
	if instance.Profile.AccountID != "acct-default" {
		t.Fatalf("default profile account = %q, want acct-default", instance.Profile.AccountID)
	}
}

func TestCodexAgentManager_DefaultProfileRejectsChangedIdentity(t *testing.T) {
	for _, test := range []struct {
		name             string
		trackedAccountID string
		trackedUserID    string
		accountID        string
		userID           string
	}{
		{name: "different account", trackedAccountID: "acct-default", trackedUserID: "user-default", accountID: "acct-other", userID: "user-other"},
		{name: "different workspace user", trackedAccountID: "acct-default", trackedUserID: "user-default", accountID: "acct-default", userID: "user-other"},
		{name: "metadata-free default with known foreign account", accountID: "acct-other", userID: "user-other"},
		{name: "missing account with different user", trackedUserID: "user-default", userID: "user-other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fx := newCodexManagerFixture(t)
			authDir := filepath.Join(testHomeDir(t), ".codex")
			if err := os.MkdirAll(authDir, 0o700); err != nil {
				t.Fatalf("mkdir .codex: %v", err)
			}
			authPath := filepath.Join(authDir, "auth.json")
			originalIDToken := makeCodexIDToken(t, time.Now().Add(24*time.Hour), test.trackedAccountID, test.trackedUserID)
			originalAuth := `{"tokens":{"access_token":"original-token","refresh_token":"original-refresh","id_token":"` + originalIDToken + `","account_id":"` + test.trackedAccountID + `"}}`
			if err := os.WriteFile(authPath, []byte(originalAuth), 0o600); err != nil {
				t.Fatalf("write original auth.json: %v", err)
			}
			if err := fx.manager.startDefaultAgent(); err != nil {
				t.Fatalf("startDefaultAgent: %v", err)
			}
			instance := fx.instance("default")
			if instance == nil {
				t.Fatal("missing default agent")
			}

			rotatedAuth := strings.ReplaceAll(originalAuth, "original-token", "rotated-token")
			if err := os.WriteFile(authPath, []byte(rotatedAuth), 0o600); err != nil {
				t.Fatalf("write rotated auth.json: %v", err)
			}
			if token := instance.Agent.tokenRefresh(); token != "rotated-token" {
				t.Error("default agent rejected its own rotated access token")
			} else {
				instance.Agent.client.SetToken(token)
			}

			foreignIDToken := makeCodexIDToken(t, time.Now().Add(48*time.Hour), test.accountID, test.userID)
			foreignAuth := `{"tokens":{"access_token":"foreign-token","refresh_token":"foreign-refresh","id_token":"` + foreignIDToken + `","account_id":"` + test.accountID + `"}}`
			if err := os.WriteFile(authPath, []byte(foreignAuth), 0o600); err != nil {
				t.Fatalf("write switched auth.json: %v", err)
			}
			if instance.Agent.tokenRefresh() != "" {
				t.Error("foreign credentials should leave the current access token unchanged")
			}
			if instance.Agent.credsRefresh() != nil {
				t.Error("default agent accepted another identity's refresh credentials")
			}
			if err := instance.Agent.tokenSave("refreshed-token", "refreshed-refresh", originalIDToken, 604800, "original-refresh"); err == nil {
				t.Error("default agent saved refreshed credentials over another identity")
			}
			data, err := os.ReadFile(authPath)
			if err != nil {
				t.Fatalf("read auth.json: %v", err)
			}
			if string(data) != foreignAuth {
				t.Error("another identity's auth.json was modified")
			}
		})
	}
}

func TestCodexAgentManager_DefaultProfileAcceptsOwnTokenRotation(t *testing.T) {
	for _, test := range []struct {
		name      string
		accountID string
		userID    string
	}{
		{name: "known identity", accountID: "acct-default", userID: "user-default"},
		{name: "no identity metadata"},
		{name: "missing account with known user", userID: "user-default"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fx := newCodexManagerFixture(t)
			authDir := filepath.Join(testHomeDir(t), ".codex")
			if err := os.MkdirAll(authDir, 0o700); err != nil {
				t.Fatalf("mkdir .codex: %v", err)
			}
			authPath := filepath.Join(authDir, "auth.json")
			idToken := makeCodexIDToken(t, time.Now().Add(24*time.Hour), test.accountID, test.userID)
			originalAuth := `{"tokens":{"access_token":"original-token","refresh_token":"original-refresh","id_token":"` + idToken + `","account_id":"` + test.accountID + `"}}`
			if err := os.WriteFile(authPath, []byte(originalAuth), 0o600); err != nil {
				t.Fatalf("write original auth.json: %v", err)
			}
			if err := fx.manager.startDefaultAgent(); err != nil {
				t.Fatalf("startDefaultAgent: %v", err)
			}
			instance := fx.instance("default")
			if instance == nil {
				t.Fatal("missing default agent")
			}

			rotatedAuth := `{"tokens":{"access_token":"rotated-token","refresh_token":"rotated-refresh","id_token":"` + idToken + `","account_id":"` + test.accountID + `"}}`
			if err := os.WriteFile(authPath, []byte(rotatedAuth), 0o600); err != nil {
				t.Fatalf("write rotated auth.json: %v", err)
			}
			if instance.Agent.tokenRefresh() != "rotated-token" {
				t.Error("default agent rejected its own rotated access token")
			}
			creds := instance.Agent.credsRefresh()
			if creds == nil || creds.AccessToken != "rotated-token" || creds.RefreshToken != "rotated-refresh" {
				t.Error("default agent rejected its own rotated refresh credentials")
			}
			if err := instance.Agent.tokenSave("refreshed-token", "refreshed-refresh", idToken, 604800, ""); err != nil {
				t.Fatalf("tokenSave: %v", err)
			}
			updated := api.DetectCodexCredentials(fx.logger)
			if updated == nil || updated.AccessToken != "refreshed-token" || updated.RefreshToken != "refreshed-refresh" {
				t.Error("default agent did not persist its own refreshed credentials")
			}
			if updated == nil || updated.AccountID != test.accountID || updated.UserID != test.userID {
				t.Error("saving refreshed credentials changed the default profile identity")
			}
		})
	}
}

func TestCodexAgentManager_ErrorAndFallbackPaths(t *testing.T) {
	fx := newCodexManagerFixture(t)

	t.Run("loadAndStartProfiles without configured dir", func(t *testing.T) {
		fx.manager.profilesDir = ""
		err := fx.manager.loadAndStartProfiles()
		if err == nil || !strings.Contains(err.Error(), "profiles directory not set") {
			t.Fatalf("loadAndStartProfiles() error = %v", err)
		}
		fx.manager.profilesDir = fx.profilesDir
	})

	t.Run("loadAndStartProfiles missing directory returns nil", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "missing")
		fx.manager.profilesDir = missingDir
		if err := fx.manager.loadAndStartProfiles(); err != nil {
			t.Fatalf("loadAndStartProfiles(missing dir) = %v", err)
		}
		fx.manager.profilesDir = fx.profilesDir
	})

	t.Run("loadAndStartProfile invalid json", func(t *testing.T) {
		badPath := filepath.Join(fx.profilesDir, "broken.json")
		if err := os.WriteFile(badPath, []byte("{invalid"), 0o600); err != nil {
			t.Fatalf("write broken profile: %v", err)
		}
		if err := fx.manager.loadAndStartProfile(badPath); err == nil {
			t.Fatal("expected invalid JSON profile to fail")
		}
	})

	t.Run("startDefaultAgent without credentials", func(t *testing.T) {
		if err := fx.manager.startDefaultAgent(); err == nil || !strings.Contains(err.Error(), "no Codex credentials found") {
			t.Fatalf("startDefaultAgent() error = %v", err)
		}
	})
}

func TestCodexAgentManager_Run_LoadsProfilesAndStopsOnCancel(t *testing.T) {
	fx := newCodexManagerFixture(t)

	profile := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	profile.Tokens.AccessToken = "run-token"
	fx.writeProfile(t, profile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- fx.manager.Run(ctx)
	}()

	waitUntil(t, time.Second, func() bool { return fx.instance("work") != nil }, "run() to start work profile")

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after cancellation")
	}

	if len(fx.manager.GetRunningProfiles()) != 0 {
		t.Fatalf("running profiles after Run exit = %d, want 0", len(fx.manager.GetRunningProfiles()))
	}
}

func TestCodexAgentManager_Run_UsesDefaultCredentialsWhenNoProfiles(t *testing.T) {
	fx := newCodexManagerFixture(t)

	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(`{"tokens":{"access_token":"default-run-token","account_id":"acct-run-default"}}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- fx.manager.Run(ctx)
	}()

	waitUntil(t, time.Second, func() bool { return fx.instance("default") != nil }, "default profile to start from Run")
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after default-profile cancellation")
	}
}

func TestCodexAgentManager_ProfileScanner_DetectsNewProfiles(t *testing.T) {
	fx := newCodexManagerFixture(t)
	fx.manager.scanInterval = 10 * time.Millisecond

	done := make(chan struct{})
	go func() {
		fx.manager.profileScanner()
		close(done)
	}()

	profile := CodexProfile{Name: "scanner", AccountID: "acct-scan", SavedAt: time.Now().UTC()}
	profile.Tokens.AccessToken = "scanner-token"
	fx.writeProfile(t, profile)

	waitUntil(t, time.Second, func() bool { return fx.instance("scanner") != nil }, "scanner profile to start")

	fx.manager.cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("profileScanner did not stop after cancellation")
	}
}

func TestCodexAgentManager_ScanForProfileChanges_RestartsAndDeletesProfiles(t *testing.T) {
	fx := newCodexManagerFixture(t)

	work := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	work.Tokens.AccessToken = "old-token"
	workPath := fx.writeProfile(t, work)

	if err := fx.manager.loadAndStartProfiles(); err != nil {
		t.Fatalf("loadAndStartProfiles: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("work") != nil }, "initial work profile to start")
	oldInstance := fx.instance("work")

	personal := CodexProfile{Name: "personal", AccountID: "acct-personal", SavedAt: time.Now().UTC()}
	personal.Tokens.AccessToken = "personal-token"
	fx.writeProfile(t, personal)
	fx.manager.scanForProfileChanges()
	waitUntil(t, time.Second, func() bool { return fx.instance("personal") != nil }, "new profile to start")

	work.Tokens.AccessToken = "new-token"
	fx.writeProfile(t, work)
	modTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(workPath, modTime, modTime); err != nil {
		t.Fatalf("chtimes profile: %v", err)
	}
	fx.manager.scanForProfileChanges()
	waitUntil(t, time.Second, func() bool {
		instance := fx.instance("work")
		return instance != nil && instance != oldInstance
	}, "modified work profile to restart")
	if got := fx.instance("work").Agent.tokenRefresh(); got != "new-token" {
		t.Fatalf("restarted tokenRefresh() = %q, want new-token", got)
	}

	if err := os.Remove(filepath.Join(fx.profilesDir, "personal.json")); err != nil {
		t.Fatalf("remove personal profile: %v", err)
	}
	fx.manager.scanForProfileChanges()
	waitUntil(t, time.Second, func() bool { return fx.instance("personal") == nil }, "deleted profile to stop")

	if _, exists := fx.manager.lastScanProfiles["personal"]; exists {
		t.Fatal("expected deleted profile to be removed from scan tracking")
	}
}

func TestCodexAgentManager_RemoveStoppedInstance_PreservesReplacement(t *testing.T) {
	// Deterministically model a restart: stopAgent removes the old entry, the
	// replacement starts, then the cancelled old polling goroutine exits.
	old := &CodexAgentInstance{}
	replacement := &CodexAgentInstance{}
	manager := &CodexAgentManager{
		instances: map[string]*CodexAgentInstance{"work": old},
	}
	manager.stopAgent("work")
	manager.instances["work"] = replacement

	manager.removeStoppedInstance("work", old)
	if got := manager.instances["work"]; got != replacement {
		t.Fatalf("old agent exit removed replacement: got %p, want %p", got, replacement)
	}

	manager.removeStoppedInstance("work", replacement)
	if _, exists := manager.instances["work"]; exists {
		t.Fatal("exiting current agent should remove its own entry")
	}
}

func TestCodexAgentManager_StopAgentAndStopAllAgents(t *testing.T) {
	fx := newCodexManagerFixture(t)

	work := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	work.Tokens.AccessToken = "work-token"
	personal := CodexProfile{Name: "personal", AccountID: "acct-personal", SavedAt: time.Now().UTC()}
	personal.Tokens.AccessToken = "personal-token"

	if err := fx.manager.startAgentForProfile(work); err != nil {
		t.Fatalf("start work profile: %v", err)
	}
	if err := fx.manager.startAgentForProfile(personal); err != nil {
		t.Fatalf("start personal profile: %v", err)
	}
	waitUntil(t, time.Second, func() bool {
		return fx.instance("work") != nil && fx.instance("personal") != nil
	}, "profiles to start for stop tests")

	fx.manager.stopAgent("work")
	waitUntil(t, time.Second, func() bool { return fx.instance("work") == nil }, "work profile to stop")
	if fx.instance("personal") == nil {
		t.Fatal("expected personal profile to keep running after stopping work")
	}

	fx.manager.stopAllAgents()
	waitUntil(t, time.Second, func() bool { return len(fx.manager.GetRunningProfiles()) == 0 }, "all profiles to stop")
}

// TestCodexAgentManager_StartAgentForProfile_UsesAuthJSONWhenProfileTokenStale
// verifies that named profiles auto-detect fresher credentials from global
// auth.json when the account_id matches (e.g., user ran 'codex login').
// This is safe because proactive refresh writes to the profile file, not
// global auth.json (issue #55).
func TestCodexAgentManager_StartAgentForProfile_UsesAuthJSONWhenProfileTokenStale(t *testing.T) {
	fx := newCodexManagerFixture(t)

	staleToken := makeCodexIDToken(t, time.Now().Add(-2*time.Hour), "acct-work", "user-work")
	freshToken := makeCodexIDToken(t, time.Now().Add(24*time.Hour), "acct-work", "user-work")
	profile := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	profile.Tokens.AccessToken = "stale-token"
	profile.Tokens.RefreshToken = "stale-refresh"
	profile.Tokens.IDToken = staleToken
	profilePath := fx.writeProfile(t, profile)

	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	authJSON := `{"tokens":{"access_token":"fresh-token","refresh_token":"fresh-refresh","id_token":"` + freshToken + `","account_id":"acct-work"}}`
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	if err := fx.manager.startAgentForProfile(profile); err != nil {
		t.Fatalf("startAgentForProfile: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("work") != nil }, "work profile to start")

	instance := fx.instance("work")
	if got := instance.Agent.tokenRefresh(); got != "fresh-token" {
		t.Fatalf("tokenRefresh() = %q, want fresh-token", got)
	}

	freshCreds := instance.Agent.credsRefresh()
	if freshCreds == nil {
		t.Fatal("credsRefresh() returned nil")
	}
	if freshCreds.AccessToken != "fresh-token" {
		t.Fatalf("credsRefresh().AccessToken = %q, want fresh-token", freshCreds.AccessToken)
	}

	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	var updated CodexProfile
	if err := json.Unmarshal(data, &updated); err != nil {
		t.Fatalf("unmarshal updated profile: %v", err)
	}
	if updated.Tokens.AccessToken != "fresh-token" {
		t.Fatalf("updated profile token = %q, want fresh-token", updated.Tokens.AccessToken)
	}
}

// TestCodexAgentManager_StartAgentForProfile_TokenSaveScopedToProfile verifies
// that proactive refresh saves tokens to the profile file, NOT global auth.json.
// This is the core fix for auth contamination (issue #55).
func TestCodexAgentManager_StartAgentForProfile_TokenSaveScopedToProfile(t *testing.T) {
	fx := newCodexManagerFixture(t)

	idToken := makeCodexIDToken(t, time.Now().Add(24*time.Hour), "acct-work", "user-work")
	profile := CodexProfile{Name: "work", AccountID: "acct-work", SavedAt: time.Now().UTC()}
	profile.Tokens.AccessToken = "original-token"
	profile.Tokens.RefreshToken = "original-refresh"
	profile.Tokens.IDToken = idToken
	profilePath := fx.writeProfile(t, profile)

	// Write something to global auth.json so we can verify it's NOT modified
	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	origAuthJSON := `{"tokens":{"access_token":"global-token","refresh_token":"global-refresh","account_id":"acct-other"}}`
	authPath := filepath.Join(authDir, "auth.json")
	if err := os.WriteFile(authPath, []byte(origAuthJSON), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	if err := fx.manager.startAgentForProfile(profile); err != nil {
		t.Fatalf("startAgentForProfile: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("work") != nil }, "work profile to start")

	instance := fx.instance("work")

	// Simulate proactive refresh saving new tokens via tokenSave
	err := instance.Agent.tokenSave("refreshed-token", "refreshed-refresh", idToken, 604800, "")
	if err != nil {
		t.Fatalf("tokenSave: %v", err)
	}

	// Verify profile file was updated
	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	var updated CodexProfile
	if err := json.Unmarshal(data, &updated); err != nil {
		t.Fatalf("unmarshal updated profile: %v", err)
	}
	if updated.Tokens.AccessToken != "refreshed-token" {
		t.Fatalf("profile access_token = %q, want refreshed-token", updated.Tokens.AccessToken)
	}
	if updated.Tokens.RefreshToken != "refreshed-refresh" {
		t.Fatalf("profile refresh_token = %q, want refreshed-refresh", updated.Tokens.RefreshToken)
	}

	// Verify global auth.json was NOT modified
	authData, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("read auth.json: %v", err)
	}
	if string(authData) != origAuthJSON {
		t.Fatalf("global auth.json was modified by named profile tokenSave:\ngot: %s\nwant: %s", authData, origAuthJSON)
	}
}

func TestCodexAgentManager_LoadAndStartProfiles_TeamUsersGetDistinctAccounts(t *testing.T) {
	fx := newCodexManagerFixture(t)

	sharedAccount := "acct-team"
	work := CodexProfile{Name: "work", AccountID: sharedAccount, SavedAt: time.Now().UTC()}
	work.Tokens.AccessToken = "token-work"
	work.Tokens.IDToken = makeCodexIDToken(t, time.Now().Add(12*time.Hour), sharedAccount, "user-work")
	personal := CodexProfile{Name: "personal", AccountID: sharedAccount, SavedAt: time.Now().UTC()}
	personal.Tokens.AccessToken = "token-personal"
	personal.Tokens.IDToken = makeCodexIDToken(t, time.Now().Add(12*time.Hour), sharedAccount, "user-personal")
	fx.writeProfile(t, work)
	fx.writeProfile(t, personal)

	if err := fx.manager.loadAndStartProfiles(); err != nil {
		t.Fatalf("loadAndStartProfiles: %v", err)
	}

	waitUntil(t, time.Second, func() bool {
		return fx.instance("work") != nil && fx.instance("personal") != nil
	}, "team profiles to start")

	accounts, err := fx.store.QueryProviderAccounts("codex")
	if err != nil {
		t.Fatalf("QueryProviderAccounts: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("provider account count = %d, want 2", len(accounts))
	}

	externalIDs := map[string]bool{}
	for _, acc := range accounts {
		externalIDs[acc.ExternalID] = true
	}
	if !externalIDs["acct-team:user-work"] {
		t.Fatalf("missing external_id acct-team:user-work: %+v", accounts)
	}
	if !externalIDs["acct-team:user-personal"] {
		t.Fatalf("missing external_id acct-team:user-personal: %+v", accounts)
	}
}

func TestCodexAgentManager_StartDefaultAgent_UsesCompositeExternalID(t *testing.T) {
	fx := newCodexManagerFixture(t)

	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	idToken := makeCodexIDToken(t, time.Now().Add(24*time.Hour), "acct-default", "user-default")
	authJSON := `{"tokens":{"access_token":"default-token","refresh_token":"refresh","id_token":"` + idToken + `","account_id":"acct-default"}}`
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	if err := fx.manager.startDefaultAgent(); err != nil {
		t.Fatalf("startDefaultAgent: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("default") != nil }, "default profile to start")

	accounts, err := fx.store.QueryProviderAccounts("codex")
	if err != nil {
		t.Fatalf("QueryProviderAccounts: %v", err)
	}
	if len(accounts) != 1 {
		t.Fatalf("provider account count = %d, want 1", len(accounts))
	}
	if accounts[0].ExternalID != "acct-default:user-default" {
		t.Fatalf("external_id = %q, want acct-default:user-default", accounts[0].ExternalID)
	}
}

func TestCodexAgentManager_TeamProfileRejectsSystemCredsFromDifferentUser(t *testing.T) {
	fx := newCodexManagerFixture(t)

	sharedAccount := "acct-team"
	userA := "user-alice"
	userB := "user-bob"

	tokenA := makeCodexIDToken(t, time.Now().Add(2*time.Hour), sharedAccount, userA)
	tokenB := makeCodexIDToken(t, time.Now().Add(24*time.Hour), sharedAccount, userB)

	profile := CodexProfile{
		Name: "alice", AccountID: sharedAccount, UserID: userA,
		SavedAt: time.Now().UTC(),
	}
	profile.Tokens.AccessToken = "alice-token"
	profile.Tokens.RefreshToken = "alice-refresh"
	profile.Tokens.IDToken = tokenA
	fx.writeProfile(t, profile)

	authDir := filepath.Join(testHomeDir(t), ".codex")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	authJSON := `{"tokens":{"access_token":"bob-token","refresh_token":"bob-refresh","id_token":"` + tokenB + `","account_id":"` + sharedAccount + `"}}`
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	if err := fx.manager.startAgentForProfile(profile); err != nil {
		t.Fatalf("startAgentForProfile: %v", err)
	}
	waitUntil(t, time.Second, func() bool { return fx.instance("alice") != nil }, "alice profile to start")

	instance := fx.instance("alice")
	got := instance.Agent.tokenRefresh()
	if got == "bob-token" {
		t.Fatal("tokenRefresh returned bob's token - cross-contamination")
	}
	if got != "alice-token" {
		t.Fatalf("tokenRefresh = %q, want alice-token", got)
	}

	creds := instance.Agent.credsRefresh()
	if creds == nil {
		t.Fatal("credsRefresh returned nil")
	}
	if creds.AccessToken == "bob-token" {
		t.Fatal("credsRefresh returned bob's token - cross-contamination")
	}
}
