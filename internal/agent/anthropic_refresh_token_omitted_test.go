package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

// Regression test: when the token endpoint omits refresh_token (OAuth's "keep
// using the current one"), the refresh token onWatch sent must be what gets
// persisted. Persisting "" would leave Claude Code with no refresh token and
// log it out once its access token expires.
func TestAnthropicAgent_OmittedRefreshTokenPersistsInputToken(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(claudeDir, ".credentials.json")
	if err := os.WriteFile(credPath, []byte(`{"claudeAiOauth":{"accessToken":"old-access","refreshToken":"input-refresh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token_type":"Bearer","access_token":"new-access","expires_in":28800}`))
	}))
	t.Cleanup(oauthServer.Close)
	api.SetOAuthURLForTest(oauthServer.URL)
	t.Cleanup(func() { api.SetOAuthURLForTest(api.AnthropicOAuthTokenURL) })

	usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	client := api.NewAnthropicClient("old-access", logger, api.WithAnthropicBaseURL(usageServer.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, str, nil, time.Minute, logger, nil)
	ag.isClaudeCodeRunning = func() bool { return false }
	ag.SetCredentialsRefresh(func() *api.AnthropicCredentials {
		// Expiring soon, so the poll refreshes proactively.
		return &api.AnthropicCredentials{
			AccessToken:  "old-access",
			RefreshToken: "input-refresh",
			ExpiresIn:    10 * time.Minute,
			ExpiresAt:    time.Now().Add(10 * time.Minute),
		}
	})

	ag.poll(context.Background())

	data, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatalf("read credentials: %v", err)
	}
	var saved struct {
		ClaudeAiOauth struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("parse credentials: %v", err)
	}
	if saved.ClaudeAiOauth.AccessToken != "new-access" {
		t.Fatalf("saved access token = %q, want new-access (the refresh must have run)", saved.ClaudeAiOauth.AccessToken)
	}
	if saved.ClaudeAiOauth.RefreshToken != "input-refresh" {
		t.Fatalf("saved refresh token = %q, want input-refresh when the response omits it", saved.ClaudeAiOauth.RefreshToken)
	}
	if ag.pendingRefreshToken != "" {
		t.Fatalf("pendingRefreshToken = %q, want empty after a successful save", ag.pendingRefreshToken)
	}
}
