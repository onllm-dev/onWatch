package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

type savedOAuth struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
}

// readSavedOAuth reads the sandboxed credentials file; ok is false when absent.
func readSavedOAuth(t *testing.T, path string) (savedOAuth, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return savedOAuth{}, false
	}
	if err != nil {
		t.Fatalf("read credentials: %v", err)
	}
	var raw struct {
		ClaudeAiOauth savedOAuth `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse credentials: %v", err)
	}
	return raw.ClaudeAiOauth, true
}

func writeSavedOAuth(t *testing.T, path, access, refresh string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `"}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unsavedRetryFixture builds an agent whose first poll refreshes via OAuth
// (429 bypass) while the sandbox home has no credentials file, so the new pair
// cannot be saved. The credential readers read the sandboxed file, falling
// back to the stale stored pair while it is absent.
func unsavedRetryFixture(t *testing.T) (*AnthropicAgent, string, *atomic.Int32) {
	t.Helper()
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	credPath := filepath.Join(home, ".claude", ".credentials.json")

	var oauthCalls atomic.Int32
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oauthCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh-1","refresh_token":"fresh-refresh-1","expires_in":28800}`))
	}))
	t.Cleanup(oauthServer.Close)
	api.SetOAuthURLForTest(oauthServer.URL)
	t.Cleanup(func() { api.SetOAuthURLForTest(api.AnthropicOAuthTokenURL) })

	usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer stale-access" {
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
	ag := NewAnthropicAgent(client, str, nil, time.Minute, logger, nil)
	ag.isClaudeCodeRunning = func() bool { return false }
	stored := func() savedOAuth {
		if s, ok := readSavedOAuth(t, credPath); ok {
			return s
		}
		return savedOAuth{AccessToken: "stale-access", RefreshToken: "stored-refresh"}
	}
	ag.SetTokenRefresh(func() string { return stored().AccessToken })
	ag.SetCredentialsRefresh(func() *api.AnthropicCredentials {
		s := stored()
		return &api.AnthropicCredentials{
			AccessToken:  s.AccessToken,
			RefreshToken: s.RefreshToken,
			ExpiresIn:    8 * time.Hour,
			ExpiresAt:    time.Now().Add(8 * time.Hour),
		}
	})

	ag.poll(context.Background())
	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("first poll OAuth calls = %d, want 1", got)
	}
	if ag.pendingRefreshToken != "fresh-refresh-1" {
		t.Fatalf("pendingRefreshToken = %q, want fresh-refresh-1 after an unsaved refresh", ag.pendingRefreshToken)
	}
	return ag, credPath, &oauthCalls
}

// Regression test: once the store works again, the next poll must save the
// pending pair by itself. Before the fix it was only retried on the next OAuth
// refresh, so Claude Code stayed stuck with the consumed refresh token.
func TestAnthropicAgent_UnsavedPairIsSavedOnNextPollWithoutRefresh(t *testing.T) {
	ag, credPath, oauthCalls := unsavedRetryFixture(t)

	// The store becomes writable again but still holds the consumed pair.
	writeSavedOAuth(t, credPath, "stale-access", "stored-refresh")

	ag.poll(context.Background())

	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("OAuth calls = %d, want 1: saving the pending pair needs no refresh", got)
	}
	saved, _ := readSavedOAuth(t, credPath)
	if saved.AccessToken != "fresh-1" || saved.RefreshToken != "fresh-refresh-1" {
		t.Fatalf("saved pair = %+v, want the pending fresh-1/fresh-refresh-1", saved)
	}
	if ag.pendingRefreshToken != "" || ag.supersededToken != "" {
		t.Fatalf("pending state not cleared: pending=%q superseded=%q", ag.pendingRefreshToken, ag.supersededToken)
	}
	if ag.lastToken != "fresh-1" {
		t.Fatalf("lastToken = %q, want fresh-1", ag.lastToken)
	}
}

// If another writer (a fresh `claude auth` login) stored a different pair
// meanwhile, the retry must not overwrite it with onWatch's pending pair.
func TestAnthropicAgent_UnsavedPairRetryDoesNotOverwriteNewerStoredPair(t *testing.T) {
	ag, credPath, oauthCalls := unsavedRetryFixture(t)

	writeSavedOAuth(t, credPath, "relogin-access", "relogin-refresh")

	ag.poll(context.Background())

	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("OAuth calls = %d, want 1", got)
	}
	saved, _ := readSavedOAuth(t, credPath)
	if saved.AccessToken != "relogin-access" || saved.RefreshToken != "relogin-refresh" {
		t.Fatalf("saved pair = %+v, want the newer relogin pair left untouched", saved)
	}
	if ag.pendingRefreshToken != "" {
		t.Fatalf("pendingRefreshToken = %q, want it dropped in favour of the newer stored pair", ag.pendingRefreshToken)
	}
}

// Repeated refreshes that cannot be saved must back off further each time, so
// a persistently broken store does not rotate a one-time token every 5 minutes.
func TestAnthropicAgent_UnsavedRefreshBackoffEscalates(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir()) // no credentials file: every save fails
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ag := NewAnthropicAgent(api.NewAnthropicClient("a", logger), nil, nil, time.Minute, logger, nil)

	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute}
	for i, w := range want {
		before := time.Now()
		ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "acc", RefreshToken: "ref", ExpiresIn: 3600}, "old")
		got := ag.rateLimitResumeAt.Sub(before)
		if !ag.rateLimitPaused || got < w || got > w+5*time.Second {
			t.Fatalf("unsaved refresh %d: backoff = %v (paused=%v), want %v", i+1, got, ag.rateLimitPaused, w)
		}
	}

	// The cap matches the OAuth rate-limit backoff.
	for i := 0; i < 20; i++ {
		ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "acc", RefreshToken: "ref", ExpiresIn: 3600}, "old")
	}
	if got := time.Until(ag.rateLimitResumeAt); got > rateLimitMaxBackoff {
		t.Fatalf("backoff = %v, want at most %v", got, rateLimitMaxBackoff)
	}

	// A save that works resets the escalation.
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	writeSavedOAuth(t, filepath.Join(home, ".claude", ".credentials.json"), "old", "old-ref")
	ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "acc", RefreshToken: "ref", ExpiresIn: 3600}, "old")
	testhome.SetTestHome(t, t.TempDir())
	before := time.Now()
	ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "acc", RefreshToken: "ref", ExpiresIn: 3600}, "old")
	if got := ag.rateLimitResumeAt.Sub(before); got < 5*time.Minute || got > 5*time.Minute+5*time.Second {
		t.Fatalf("backoff after a successful save = %v, want it back at 5m", got)
	}
}
