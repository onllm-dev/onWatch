package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// OAuth lets a token response omit refresh_token, which means "keep using the
// current one". Returning "" instead would get persisted everywhere and leave
// Claude Code with no refresh token, logging it out when the access token
// expires.
func TestRefreshAnthropicToken_OmittedRefreshTokenKeepsInput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token_type":"Bearer","access_token":"new-access","expires_in":28800}`))
	}))
	defer server.Close()

	origURL := anthropicOAuthTokenURL
	defer func() { resetOAuthURL(origURL) }()
	setOAuthURL(server.URL)

	resp, err := RefreshAnthropicToken(context.Background(), "input-refresh")
	if err != nil {
		t.Fatalf("RefreshAnthropicToken() error = %v", err)
	}
	if resp.AccessToken != "new-access" {
		t.Fatalf("access token = %q, want new-access", resp.AccessToken)
	}
	if resp.RefreshToken != "input-refresh" {
		t.Fatalf("refresh token = %q, want the input token when the response omits it", resp.RefreshToken)
	}
}
