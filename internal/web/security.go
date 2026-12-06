package web

import (
	"net"
	"net/http"
	"strings"
	"sync"
)

// trustedProxyNets holds ONWATCH_TRUSTED_PROXY_CIDRS, the same setting the
// trusted_proxy auth mode uses. A request may only assert its origin through
// forwarding headers when its direct TCP peer is loopback or inside one of
// these networks. Empty until SetTrustedProxyNetworks runs, which fails closed.
var (
	trustedProxyNetsMu sync.RWMutex
	trustedProxyNets   []*net.IPNet
)

// SetTrustedProxyNetworks sets the reverse-proxy networks whose X-Forwarded-For
// and X-Real-Ip headers getClientIP honors. Loopback is always trusted.
func SetTrustedProxyNetworks(nets []*net.IPNet) {
	cp := append([]*net.IPNet(nil), nets...)
	trustedProxyNetsMu.Lock()
	trustedProxyNets = cp
	trustedProxyNetsMu.Unlock()
}

func trustedProxyNetworks() []*net.IPNet {
	trustedProxyNetsMu.RLock()
	defer trustedProxyNetsMu.RUnlock()
	return trustedProxyNets
}

// isTrustedProxyPeer reports whether ip (the direct TCP peer) is allowed to
// supply X-Forwarded-For / X-Real-Ip. Loopback is trusted so a same-host
// reverse proxy keeps working; remote peers must be configured explicitly.
func isTrustedProxyPeer(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	for _, n := range trustedProxyNetworks() {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func remoteIP(r *http.Request) net.IP {
	return net.ParseIP(remoteHost(r))
}

// getClientIP extracts the client IP from the request. Forwarding headers are
// honored only from a trusted peer, and X-Forwarded-For is walked right to
// left so a client-supplied prefix cannot spoof the address. Untrusted peers
// always resolve to their own RemoteAddr.
func getClientIP(r *http.Request) string {
	if !isTrustedProxyPeer(remoteIP(r)) {
		return remoteHost(r)
	}

	// Join every header line: a proxy may append its own line instead of
	// extending the client's, and only the last value is the proxy's.
	if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); strings.TrimSpace(xff) != "" {
		ips := strings.Split(xff, ",")
		for i := len(ips) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(ips[i])
			if candidate == "" {
				continue
			}
			ip := net.ParseIP(candidate)
			if ip == nil {
				// Azure Application Gateway and IIS ARR write ip:port or
				// [v6]:port hops.
				if host, _, err := net.SplitHostPort(candidate); err == nil {
					candidate = host
					ip = net.ParseIP(candidate)
				}
			}
			if ip == nil {
				// An unparseable hop makes everything to its left suspect.
				return remoteHost(r)
			}
			if isTrustedProxyPeer(ip) {
				continue
			}
			return candidate
		}
		// Every hop was a trusted proxy; fall back to the direct peer.
		return remoteHost(r)
	}

	// X-Real-Ip is set, not appended, so more than one value is ambiguous.
	if xri := r.Header.Values("X-Real-Ip"); len(xri) == 1 {
		if v := strings.TrimSpace(xri[0]); net.ParseIP(v) != nil {
			return v
		}
	}

	return remoteHost(r)
}

// IPWhitelistMiddleware creates a middleware that restricts access by IP
type IPWhitelistMiddleware struct {
	allowed []string // CIDR notation
	logger  interface{ Info(msg string, args ...any) }
}

// NewIPWhitelistMiddleware creates a new IP whitelist middleware
func NewIPWhitelistMiddleware(allowed []string, logger interface{ Info(msg string, args ...any) }) *IPWhitelistMiddleware {
	return &IPWhitelistMiddleware{
		allowed: allowed,
		logger:  logger,
	}
}

// Middleware returns the middleware handler
func (m *IPWhitelistMiddleware) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(m.allowed) == 0 {
			next.ServeHTTP(w, r)
			return
		}

		clientIP := getClientIP(r)
		if !m.isAllowed(clientIP) {
			m.logger.Info("IP not in whitelist", "ip", clientIP, "path", r.URL.Path)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// isAllowed checks if an IP is in the whitelist
func (m *IPWhitelistMiddleware) isAllowed(clientIP string) bool {
	// Parse client IP
	ip := net.ParseIP(clientIP)
	if ip == nil {
		return false
	}

	// Check against each CIDR in whitelist
	for _, cidr := range m.allowed {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			// Try as single IP
			allowedIP := net.ParseIP(cidr)
			if allowedIP != nil && allowedIP.Equal(ip) {
				return true
			}
			continue
		}

		if ipNet.Contains(ip) {
			return true
		}
	}

	return false
}

// isEncryptedValue checks if a string looks like an encrypted value
// (base64 encoded with minimum length for nonce + ciphertext)
func isEncryptedValue(value string) bool {
	if value == "" {
		return false
	}

	// Encrypted values are base64 encoded and typically longer than plaintext
	// Minimum: 12 bytes nonce + 1 byte ciphertext + base64 overhead
	if len(value) < 24 {
		return false
	}

	// Check if it looks like base64 (contains only base64 chars)
	base64Chars := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/="
	for _, c := range value {
		if !strings.ContainsRune(base64Chars, c) {
			return false
		}
	}

	return true
}
