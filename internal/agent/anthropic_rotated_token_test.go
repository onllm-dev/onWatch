package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// fakeAnthropicStorage stands in for the Keychain/credentials file that the
// Claude Code CLI (for example the auto-starter's `claude -p` turn) rotates.
type fakeAnthropicStorage struct {
	mu      sync.Mutex
	access  string
	refresh string
}

func (s *fakeAnthropicStorage) set(access, refresh string) {
	s.mu.Lock()
	s.access, s.refresh = access, refresh
	s.mu.Unlock()
}

func (s *fakeAnthropicStorage) creds() *api.AnthropicCredentials {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &api.AnthropicCredentials{
		AccessToken:  s.access,
		RefreshToken: s.refresh,
		ExpiresIn:    time.Hour,
		ExpiresAt:    time.Now().Add(time.Hour),
	}
}

func (s *fakeAnthropicStorage) token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access
}

// rotatedTokenAgent builds an agent whose usage API answers 429 for every
// access token except the ones in ok, and whose OAuth endpoint records the
// refresh tokens it is sent. onBlocked runs when a 429 is served.
func rotatedTokenAgent(t *testing.T, storage *fakeAnthropicStorage, ok map[string]bool, onBlocked func()) (*AnthropicAgent, *[]string) {
	t.Helper()
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok[tok] {
			if onBlocked != nil {
				onBlocked()
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(30, 10)))
	}))
	t.Cleanup(apiServer.Close)

	var mu sync.Mutex
	var sent []string
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		sent = append(sent, body.RefreshToken)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type":    "bearer",
			"access_token":  "onwatch-refreshed-access",
			"refresh_token": "onwatch-refreshed-refresh",
			"expires_in":    3600,
		})
	}))
	t.Cleanup(oauthServer.Close)
	api.SetOAuthURLForTest(oauthServer.URL)
	t.Cleanup(func() { api.SetOAuthURLForTest(api.AnthropicOAuthTokenURL) })

	str, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { str.Close() })
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	client := api.NewAnthropicClient(storage.token(), logger, api.WithAnthropicBaseURL(apiServer.URL+"/api/oauth/usage"))
	a := NewAnthropicAgent(client, str, tracker.NewAnthropicTracker(str, logger), time.Minute, logger, nil)
	a.isClaudeCodeRunning = func() bool { return false }
	a.SetTokenRefresh(storage.token)
	a.SetCredentialsRefresh(storage.creds)
	return a, &sent
}

// The Claude Code CLI rotated the stored tokens after this poll read them
// (the auto-starter's ping finished in between). The 429 bypass must use the
// stored access token rather than spend the stored refresh token: refreshing
// would rotate Claude Code's brand-new session for nothing.
func TestAnthropicAgent_RateLimitUsesNewerStoredTokenInsteadOfRefreshing(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "claude_running", true: "auto_refresh_disabled"}[disabled], func(t *testing.T) {
			storage := &fakeAnthropicStorage{access: "access-1", refresh: "refresh-1"}
			var rotated atomic.Bool
			a, sent := rotatedTokenAgent(t, storage, map[string]bool{"access-2": true}, func() {
				if rotated.CompareAndSwap(false, true) {
					storage.set("access-2", "refresh-2")
				}
			})

			a.isClaudeCodeRunning = func() bool { return !disabled }
			if disabled {
				if err := a.store.SetSetting(store.SettingAutoRefreshTokens, "false"); err != nil {
					t.Fatal(err)
				}
				if a.autoRefreshAllowed() {
					t.Fatal("auto refresh still enabled")
				}
			}
			a.poll(context.Background())

			if len(*sent) != 0 {
				t.Fatalf("OAuth refresh sent %v, want none: storage already held a newer token", *sent)
			}
			if a.lastToken != "access-2" {
				t.Fatalf("lastToken = %q, want the stored access-2", a.lastToken)
			}
			latest, err := a.store.QueryLatestAnthropic()
			if err != nil || latest == nil {
				t.Fatalf("no snapshot stored after the retry with the stored token (err %v)", err)
			}
		})
	}
}

// When storage still holds the token that was rate limited, the refresh uses
// the refresh token read from storage now, never one remembered from an
// earlier read: the CLI may have rotated it since.
func TestAnthropicAgent_RateLimitRefreshUsesStoredRefreshToken(t *testing.T) {
	storage := &fakeAnthropicStorage{access: "access-1", refresh: "refresh-old"}
	a, sent := rotatedTokenAgent(t, storage, map[string]bool{"onwatch-refreshed-access": true}, func() {
		// Same access token, but the refresh token on disk changed.
		storage.set("access-1", "refresh-rotated")
	})
	// An earlier read saw the old refresh token.
	_ = storage.creds()

	a.poll(context.Background())

	if len(*sent) != 1 || (*sent)[0] != "refresh-rotated" {
		t.Fatalf("OAuth refresh sent %v, want exactly [refresh-rotated]", *sent)
	}
}
