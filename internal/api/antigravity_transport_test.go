package api

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// redirectTarget counts requests and records whether any carried the CSRF
// token, standing in for a host the language server must never send it to.
type redirectTarget struct {
	hits     atomic.Int32
	sawToken atomic.Bool
}

func (rt *redirectTarget) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.hits.Add(1)
		if r.Header.Get("X-Codeium-Csrf-Token") != "" {
			rt.sawToken.Store(true)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// redirectingLanguageServer answers every request with a redirect to target.
func redirectingLanguageServer(t *testing.T, target string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The quota request carries the CSRF token. A redirect, to any host, must not
// be followed: the token would go with it, and an off-loopback target would
// also be reached with certificate checks off.
func TestAntigravityFetchQuotas_DoesNotFollowRedirects(t *testing.T) {
	var target redirectTarget
	dest := target.server(t)
	for _, to := range []string{dest.URL, "http://onwatch-redirect.invalid"} {
		ls := redirectingLanguageServer(t, to)
		client := NewAntigravityClient(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
			WithAntigravityConnection(&AntigravityConnection{BaseURL: ls.URL, CSRFToken: "csrf-secret", Protocol: "https"}))
		if _, err := client.FetchQuotas(context.Background()); err == nil {
			t.Fatalf("redirect to %s: FetchQuotas succeeded, want an error", to)
		}
	}
	if n := target.hits.Load(); n != 0 || target.sawToken.Load() {
		t.Fatalf("redirect target got %d requests (token seen: %v), want none", n, target.sawToken.Load())
	}
}

// The port probe sends the CSRF token too, so it must not follow a redirect
// either.
func TestAntigravityProbeRoute_DoesNotFollowRedirects(t *testing.T) {
	var target redirectTarget
	dest := target.server(t)
	ls := redirectingLanguageServer(t, dest.URL)
	client := quietAntigravityClient()
	status, _, err := client.probeRoute(context.Background(), ls.URL+"/exa.language_server_pb.LanguageServerService/GetUnleashData", `{}`, "csrf-secret", 2*time.Second)
	if err == nil && status == http.StatusOK {
		t.Fatalf("probe followed the redirect (status %d)", status)
	}
	if n := target.hits.Load(); n != 0 || target.sawToken.Load() {
		t.Fatalf("redirect target got %d requests (token seen: %v), want none", n, target.sawToken.Load())
	}
}

// The language server's certificate is self-signed, so verification is
// skipped, but only for loopback hosts (and a host the user configured by
// hand, see TestAntigravityTLS_ManualHostKeepsSelfSignedCert). Any other host
// gets a verified TLS connection.
func TestAntigravityTLS_SkipVerifyOnlyForLoopback(t *testing.T) {
	ls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ls.Close)
	lsAddr := strings.TrimPrefix(ls.URL, "https://")
	_, port, _ := net.SplitHostPort(lsAddr)

	client := quietAntigravityClient()
	tr, ok := client.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport", client.httpClient.Transport)
	}
	// Every dial lands on the self-signed test server, whatever host the URL
	// names, so only the TLS policy decides the outcome.
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, lsAddr)
	}

	get := func(host string) error {
		req, err := http.NewRequest(http.MethodGet, "https://"+net.JoinHostPort(host, port)+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.httpClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		if err := get(host); err != nil {
			t.Errorf("loopback host %s: %v, want the self-signed certificate accepted", host, err)
		}
	}
	for _, host := range []string{"language-server.example", "10.0.0.5"} {
		if err := get(host); err == nil {
			t.Errorf("host %s: self-signed certificate accepted, want verification", host)
		}
	}
}

// ANTIGRAVITY_BASE_URL (Docker) names a host such as host.docker.internal
// that serves the same self-signed certificate; the user chose it, so it
// keeps working.
func TestAntigravityTLS_ManualHostKeepsSelfSignedCert(t *testing.T) {
	ls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ls.Close)
	lsAddr := strings.TrimPrefix(ls.URL, "https://")
	_, port, _ := net.SplitHostPort(lsAddr)

	client := NewAntigravityClient(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
		WithAntigravityConnection(&AntigravityConnection{BaseURL: "https://host.docker.internal:" + port, Protocol: "https"}))
	tr := client.httpClient.Transport.(*http.Transport)
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, lsAddr)
	}
	for host, wantOK := range map[string]bool{"host.docker.internal": true, "other.example": false} {
		resp, err := client.httpClient.Get("https://" + net.JoinHostPort(host, port) + "/")
		if err == nil {
			resp.Body.Close()
		}
		if (err == nil) != wantOK {
			t.Errorf("host %s: err = %v, want ok = %v", host, err, wantOK)
		}
	}
}
