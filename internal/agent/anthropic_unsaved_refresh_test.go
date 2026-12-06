package agent

import (
	"context"
	"encoding/json"
	"io"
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
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// TestAnthropicAgent_UnsavedRefreshNeverReusesStoredRefreshToken covers the
// case where a successful OAuth refresh cannot be persisted (test mode skips
// the Keychain and the sandbox home has no credentials file). The stored
// refresh token is the already-consumed predecessor. A later refresh must:
//   - not run again immediately (back off instead),
//   - and when it does run, send the refresh token kept in memory, never the
//     stored one, which the server would reject as invalid_grant.
func TestAnthropicAgent_UnsavedRefreshNeverReusesStoredRefreshToken(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir())

	var oauthCalls atomic.Int32
	var mu sync.Mutex
	var sent []string
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := oauthCalls.Add(1)
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		sent = append(sent, body.RefreshToken)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "fresh-1",
				"refresh_token": "fresh-refresh-1",
				"expires_in":    3600,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-2",
			"refresh_token": "fresh-refresh-2",
			"expires_in":    3600,
		})
	}))
	t.Cleanup(oauthServer.Close)
	api.SetOAuthURLForTest(oauthServer.URL)
	t.Cleanup(func() { api.SetOAuthURLForTest(api.AnthropicOAuthTokenURL) })

	// Only the second refresh's access token is accepted, so the first poll's
	// retry still sees a 429 and the unsaved refresh stays the current state.
	usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") != "fresh-2" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(20, 10)))
	}))
	t.Cleanup(usageServer.Close)

	str, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { str.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("stale-access", logger, api.WithAnthropicBaseURL(usageServer.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, str, tracker.NewAnthropicTracker(str, logger), time.Minute, logger, nil)
	ag.isClaudeCodeRunning = func() bool { return false }
	ag.SetTokenRefresh(func() string { return "stale-access" })
	ag.SetCredentialsRefresh(func() *api.AnthropicCredentials {
		return &api.AnthropicCredentials{
			AccessToken:  "stale-access",
			RefreshToken: "stored-refresh",
			ExpiresIn:    8 * time.Hour,
			ExpiresAt:    time.Now().Add(8 * time.Hour),
		}
	})

	// First poll: 429 -> OAuth refresh -> the write fails -> retry still 429.
	ag.poll(context.Background())
	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("first poll OAuth calls = %d, want 1", got)
	}
	if ag.supersededToken != "stale-access" {
		t.Fatalf("supersededToken = %q, want the stored stale token", ag.supersededToken)
	}
	if !ag.rateLimitPaused {
		t.Fatal("an unsaved refresh must enter the OAuth backoff instead of refreshing again")
	}

	// While backed off, another 429 must not spend another one-time token.
	ag.poll(context.Background())
	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("OAuth calls during backoff = %d, want 1", got)
	}

	// Let the backoff expire. The next refresh must use the in-memory refresh
	// token, never the stored predecessor the server already consumed.
	ag.rateLimitPaused = false
	ag.rateLimitResumeAt = time.Time{}
	ag.poll(context.Background())

	if got := oauthCalls.Load(); got != 2 {
		t.Fatalf("OAuth calls after backoff = %d, want 2", got)
	}
	mu.Lock()
	gotSent := append([]string(nil), sent...)
	mu.Unlock()
	if len(gotSent) != 2 || gotSent[0] != "stored-refresh" || gotSent[1] != "fresh-refresh-1" {
		t.Fatalf("refresh tokens sent = %v, want [stored-refresh fresh-refresh-1]", gotSent)
	}
	if ag.lastToken != "fresh-2" {
		t.Fatalf("lastToken = %q, want fresh-2", ag.lastToken)
	}
	if _, err := str.QueryLatestAnthropic(); err != nil {
		t.Fatalf("QueryLatestAnthropic: %v", err)
	}
}
