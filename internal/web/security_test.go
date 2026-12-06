package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/config"
)

// testLogger implements the logger interface used by the IP whitelist middleware.
type testLogger struct {
	mu       sync.Mutex
	messages []string
}

func (l *testLogger) Info(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, msg)
}

// --- IPWhitelistMiddleware tests ---

func TestIPWhitelist_AllowsCIDR(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{"192.168.1.0/24"}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("allowed"))
	})
	wrapped := wl.Middleware(handler)

	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.RemoteAddr = "192.168.1.50:12345"
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 for IP in CIDR range, got %d", rr.Code)
	}
	if rr.Body.String() != "allowed" {
		t.Errorf("expected body 'allowed', got %q", rr.Body.String())
	}
}

func TestIPWhitelist_AllowsSingleIP(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{"10.0.0.5"}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("allowed"))
	})
	wrapped := wl.Middleware(handler)

	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.RemoteAddr = "10.0.0.5:12345"
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 for exact IP match, got %d", rr.Code)
	}
}

func TestIPWhitelist_BlocksUnlisted(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{"192.168.1.0/24"}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called for blocked IP")
	})
	wrapped := wl.Middleware(handler)

	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.RemoteAddr = "10.0.0.1:12345"
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 for unlisted IP, got %d", rr.Code)
	}
}

func TestIPWhitelist_EmptyList_AllowsAll(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("allowed"))
	})
	wrapped := wl.Middleware(handler)

	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.RemoteAddr = "1.2.3.4:12345"
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 when whitelist is empty (passthrough), got %d", rr.Code)
	}
	if rr.Body.String() != "allowed" {
		t.Errorf("expected body 'allowed', got %q", rr.Body.String())
	}
}

func TestIPWhitelist_MultipleCIDRs(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{"192.168.1.0/24", "10.0.0.0/8"}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := wl.Middleware(handler)

	tests := []struct {
		name   string
		ip     string
		expect int
	}{
		{"first CIDR", "192.168.1.100:1234", http.StatusOK},
		{"second CIDR", "10.5.3.2:1234", http.StatusOK},
		{"neither CIDR", "172.16.0.1:1234", http.StatusForbidden},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.ip
			rr := httptest.NewRecorder()
			wrapped.ServeHTTP(rr, req)
			if rr.Code != tc.expect {
				t.Errorf("expected %d for %s, got %d", tc.expect, tc.ip, rr.Code)
			}
		})
	}
}

func TestIPWhitelist_InvalidIP(t *testing.T) {
	t.Parallel()
	logger := &testLogger{}
	wl := NewIPWhitelistMiddleware([]string{"192.168.1.0/24"}, logger)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called for invalid IP")
	})
	wrapped := wl.Middleware(handler)

	// net.ParseIP returns nil for invalid IP, which causes isAllowed to return false
	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.RemoteAddr = "not-an-ip"
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 for invalid client IP, got %d", rr.Code)
	}
}

// --- getClientIP tests ---

func TestGetClientIP_XForwardedFor(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.50, 70.41.3.18, 150.172.238.178")
	req.RemoteAddr = "127.0.0.1:12345"

	// Walked right to left: the value nearest the proxy is the client, and a
	// client-supplied prefix cannot spoof it.
	ip := getClientIP(req)
	if ip != "150.172.238.178" {
		t.Errorf("expected right-most IP from X-Forwarded-For, got %q", ip)
	}
}

func TestGetClientIP_XForwardedFor_SingleIP(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.50")
	req.RemoteAddr = "127.0.0.1:12345"

	ip := getClientIP(req)
	if ip != "203.0.113.50" {
		t.Errorf("expected IP from X-Forwarded-For, got %q", ip)
	}
}

func TestGetClientIP_XRealIP(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Real-Ip", "198.51.100.25")
	req.RemoteAddr = "127.0.0.1:12345"

	ip := getClientIP(req)
	if ip != "198.51.100.25" {
		t.Errorf("expected X-Real-Ip value, got %q", ip)
	}
}

func TestGetClientIP_RemoteAddr(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.1:54321"

	ip := getClientIP(req)
	if ip != "192.168.1.1" {
		t.Errorf("expected IP from RemoteAddr, got %q", ip)
	}
}

func TestGetClientIP_RemoteAddrWithoutPort(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.1" // no port

	ip := getClientIP(req)
	if ip != "192.168.1.1" {
		t.Errorf("expected raw RemoteAddr when no port, got %q", ip)
	}
}

func TestGetClientIP_XForwardedFor_Precedence(t *testing.T) {
	t.Parallel()
	// XFF takes precedence over X-Real-Ip
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.50")
	req.Header.Set("X-Real-Ip", "198.51.100.25")
	req.RemoteAddr = "127.0.0.1:12345"

	ip := getClientIP(req)
	if ip != "203.0.113.50" {
		t.Errorf("X-Forwarded-For should take precedence, got %q", ip)
	}
}

// --- isEncryptedValue tests ---

func TestIsEncryptedValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{
			name:  "empty string",
			value: "",
			want:  false,
		},
		{
			name:  "short plaintext",
			value: "hello",
			want:  false,
		},
		{
			name:  "too short for encrypted",
			value: "abc123",
			want:  false,
		},
		{
			name:  "plaintext with special chars",
			value: "my-password!@#$%^&*()",
			want:  false,
		},
		{
			name:  "valid base64 long enough",
			value: "SGVsbG8gV29ybGQgdGhpcyBpcyBhIHRlc3Q=",
			want:  true,
		},
		{
			name:  "base64 with plus and slash",
			value: "SGVsbG8rV29ybGQvdGhpcw==",
			want:  true, // valid base64 chars including + and /
		},
		{
			name:  "contains literal space",
			value: "AAAAAAA BBBBBBBCCCCCCCC=",
			want:  false, // space is not a base64 char
		},
		{
			name:  "pure base64 no space",
			value: "SGVsbG8rV29ybGQvdGhpcw==",
			want:  true,
		},
		{
			name:  "exactly 24 chars base64",
			value: "AAAAAAAABBBBBBBBCCCCCCCC",
			want:  true,
		},
		{
			name:  "23 chars too short",
			value: "AAAAAAAABBBBBBBBCCCCCCC",
			want:  false,
		},
		{
			name:  "contains hyphen not base64",
			value: "AAAA-AAABBBBBBBBCCCCCCCC",
			want:  false,
		},
		{
			name:  "contains underscore not base64",
			value: "AAAA_AAABBBBBBBBCCCCCCCC",
			want:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isEncryptedValue(tc.value)
			if got != tc.want {
				t.Errorf("isEncryptedValue(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

// --- getClientIP trust tests ---

// setTrustedProxyNetworksForTest installs the forwarding-header trust list for
// one test and restores an empty list afterwards. Tests using it must not call
// t.Parallel.
func setTrustedProxyNetworksForTest(t *testing.T, cidrs string) {
	t.Helper()
	var entries []string
	for _, part := range strings.Split(cidrs, ",") {
		if p := strings.TrimSpace(part); p != "" {
			entries = append(entries, p)
		}
	}
	nets, err := config.ParseTrustedProxyCIDRs(entries)
	if err != nil {
		t.Fatalf("ParseTrustedProxyCIDRs(%q): %v", cidrs, err)
	}
	SetTrustedProxyNetworks(nets)
	t.Cleanup(func() { SetTrustedProxyNetworks(nil) })
}

// TestGetClientIP_ReadsEveryXFFHeaderLine covers a proxy that appends its own
// X-Forwarded-For line instead of extending the client's. Only reading the
// first line would let the client-supplied value win.
func TestGetClientIP_ReadsEveryXFFHeaderLine(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Add("X-Forwarded-For", "1.2.3.4")
	req.Header.Add("X-Forwarded-For", "203.0.113.9")

	if got := getClientIP(req); got != "203.0.113.9" {
		t.Errorf("expected the proxy-appended line to win, got %q", got)
	}
}

// TestSetTrustedProxyNetworks_RemotePeerNeedsExplicitTrust verifies that a
// non-loopback peer may only assert forwarding headers once its network is
// configured, and loses that trust when the list is cleared.
func TestSetTrustedProxyNetworks_RemotePeerNeedsExplicitTrust(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	if got := getClientIP(req); got != "10.1.2.3" {
		t.Fatalf("unconfigured remote peer must not be trusted, got %q", got)
	}
	setTrustedProxyNetworksForTest(t, "10.0.0.0/8")
	if got := getClientIP(req); got != "203.0.113.9" {
		t.Fatalf("configured remote peer should be trusted, got %q", got)
	}
	SetTrustedProxyNetworks(nil)
	if got := getClientIP(req); got != "10.1.2.3" {
		t.Fatalf("cleared trust list must stop trusting the peer, got %q", got)
	}
}

func TestGetClientIP_IgnoresForwardedFromUntrustedPeer(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	req.Header.Set("X-Real-Ip", "198.51.100.8")

	if got := getClientIP(req); got != "203.0.113.10" {
		t.Errorf("spoofed forwarding headers from an untrusted peer must be ignored, got %q", got)
	}
}

// A same-host proxy is trusted without configuration, so the login limiter
// keys on the forwarded client rather than on the proxy's loopback address.
// The tray's loopback trust is a separate check (isLoopbackRequest), covered
// in menubar_loopback_test.go.
func TestGetClientIP_LoopbackProxyResolvesToForwardedClient(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	if got := getClientIP(req); got != "203.0.113.9" {
		t.Errorf("expected forwarded remote client, got %q", got)
	}
}

func TestGetClientIP_WalksXFFRightToLeft(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	// A client-supplied left-most value must not win over the value the
	// trusted proxy appended.
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.9")

	if got := getClientIP(req); got != "203.0.113.9" {
		t.Errorf("expected right-to-left client IP, got %q", got)
	}
}

func TestGetClientIP_SkipsTrustedProxyHops(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "10.0.0.0/8, 192.168.0.0/16")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 192.168.1.5, 10.9.9.9")

	if got := getClientIP(req); got != "203.0.113.9" {
		t.Errorf("expected trusted proxy hops to be skipped, got %q", got)
	}
}

func TestGetClientIP_TrustedCIDRHonorsForwarded(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "10.0.0.0/8")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:12345"
	req.Header.Set("X-Real-Ip", "198.51.100.25")

	if got := getClientIP(req); got != "198.51.100.25" {
		t.Errorf("expected X-Real-Ip from trusted peer, got %q", got)
	}
}

func TestGetClientIP_AllHopsTrustedFallsBackToPeer(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "127.0.0.1, ::1")

	if got := getClientIP(req); got != "127.0.0.1" {
		t.Errorf("expected direct peer when every hop is trusted, got %q", got)
	}
}

func TestGetClientIP_InvalidXFFHopFallsBackToPeer(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "not-an-ip, 203.0.113.9")

	// The untrusted hop nearest the proxy is valid, so it wins; the invalid
	// hop to its left is never reached.
	if got := getClientIP(req); got != "203.0.113.9" {
		t.Errorf("expected nearest untrusted hop, got %q", got)
	}

	req.Header.Set("X-Forwarded-For", "203.0.113.9, not-an-ip")
	if got := getClientIP(req); got != "127.0.0.1" {
		t.Errorf("expected fallback to direct peer for invalid nearest hop, got %q", got)
	}
}

// Azure Application Gateway and IIS ARR write X-Forwarded-For hops as ip:port
// or [v6]:port. Failing to parse them collapsed every client onto the proxy
// address, so one attacker could exhaust the login limiter for everyone.
func TestGetClientIP_XFFHopWithPort(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "10.0.0.0/8")

	cases := []struct {
		name   string
		remote string
		xff    string
		want   string
	}{
		{"ipv4 hop with port", "127.0.0.1:12345", "203.0.113.9:4711", "203.0.113.9"},
		{"ipv6 hop with port", "127.0.0.1:12345", "[2001:db8::7]:4711", "2001:db8::7"},
		{"ipv6 peer, ipv4 hop with port", "[::1]:5000", "198.51.100.4:51000", "198.51.100.4"},
		{"ipv6 peer, ipv6 hop with port", "[::1]:5000", "[2001:db8::9]:443", "2001:db8::9"},
		{"trusted hop with port is skipped", "10.1.2.3:12345", "203.0.113.9:1, 10.9.9.9:80", "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Forwarded-For", tc.xff)
			if got := getClientIP(req); got != tc.want {
				t.Errorf("getClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

// X-Real-Ip is set, not appended, so two values mean a client supplied one and
// the proxy added another; neither can be trusted over the direct peer.
func TestGetClientIP_DuplicateXRealIPFallsBackToPeer(t *testing.T) {
	setTrustedProxyNetworksForTest(t, "")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Add("X-Real-Ip", "1.2.3.4")
	req.Header.Add("X-Real-Ip", "203.0.113.9")

	if got := getClientIP(req); got != "127.0.0.1" {
		t.Errorf("duplicate X-Real-Ip must fall back to the direct peer, got %q", got)
	}
}
