package web

import (
	"encoding/json"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultRateLimiterMaxEntries bounds the per-IP maps so a flood of distinct
// client IPs cannot grow them without limit (the daemon has a 40-50MB budget).
const defaultRateLimiterMaxEntries = 10000

// RateLimiter implements simple IP-based rate limiting
type RateLimiter struct {
	attempts    map[string]int       // IP -> attempt count
	lastAttempt map[string]time.Time // IP -> last attempt time
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	maxEntries  int       // hard cap on tracked IPs
	lastSweep   time.Time // last expired-entry sweep
}

// NewRateLimiter creates a new rate limiter
func NewRateLimiter(maxAttempts int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		attempts:    make(map[string]int),
		lastAttempt: make(map[string]time.Time),
		maxAttempts: maxAttempts,
		window:      window,
		maxEntries:  defaultRateLimiterMaxEntries,
	}
}

// Allow checks if a request from the given IP should be allowed
func (rl *RateLimiter) Allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()

	// Keep the maps bounded: an attacker can connect from many source IPs,
	// and nothing else prunes them. Sweep expired entries lazily, at most
	// once per window, and evict the oldest tracked IP at the hard cap.
	if now.Sub(rl.lastSweep) > rl.window {
		rl.sweepExpiredLocked(now)
		rl.lastSweep = now
	}
	if _, exists := rl.attempts[ip]; !exists {
		for len(rl.attempts) > 0 && len(rl.attempts) >= rl.maxEntries {
			rl.evictOldestLocked()
		}
	}

	lastTime, exists := rl.lastAttempt[ip]

	// Reset counter if window has passed
	if exists && now.Sub(lastTime) > rl.window {
		rl.attempts[ip] = 0
	}

	// Check if over limit
	if rl.attempts[ip] >= rl.maxAttempts {
		return false
	}

	// Increment counter
	rl.attempts[ip]++
	rl.lastAttempt[ip] = now

	return true
}

// sweepExpiredLocked removes IPs whose window has elapsed. Caller holds mu.
func (rl *RateLimiter) sweepExpiredLocked(now time.Time) {
	for ip, last := range rl.lastAttempt {
		if now.Sub(last) > rl.window {
			delete(rl.attempts, ip)
			delete(rl.lastAttempt, ip)
		}
	}
}

// evictOldestLocked removes the least recently seen IP. Caller holds mu.
// The hard cap guarantees progress even when no entries have expired.
func (rl *RateLimiter) evictOldestLocked() {
	var oldestIP string
	var oldest time.Time
	for ip, last := range rl.lastAttempt {
		if oldestIP == "" || last.Before(oldest) {
			oldestIP = ip
			oldest = last
		}
	}
	if oldestIP == "" {
		return
	}
	delete(rl.attempts, oldestIP)
	delete(rl.lastAttempt, oldestIP)
}

// GetRemaining returns remaining attempts and time until reset
func (rl *RateLimiter) GetRemaining(ip string) (int, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	lastTime, exists := rl.lastAttempt[ip]
	if !exists {
		return rl.maxAttempts, 0
	}

	// If window passed, full reset
	if time.Since(lastTime) > rl.window {
		return rl.maxAttempts, 0
	}

	remaining := rl.maxAttempts - rl.attempts[ip]
	if remaining < 0 {
		remaining = 0
	}

	resetIn := rl.window - time.Since(lastTime)
	return remaining, resetIn
}

// RateLimitMiddleware creates a middleware that rate limits specific endpoints
func RateLimitMiddleware(limiter *RateLimiter, logger interface{ Warn(msg string, args ...any) }) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := getClientIP(r)

			if !limiter.Allow(ip) {
				remaining, resetIn := limiter.GetRemaining(ip)
				logger.Warn("rate limit exceeded", "ip", ip, "path", r.URL.Path, "remaining", remaining, "reset_in", resetIn)

				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", formatDurationSeconds(resetIn))
				w.WriteHeader(http.StatusTooManyRequests)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"error":          "rate limit exceeded",
					"retry_after":    formatDurationSeconds(resetIn),
					"retry_after_ms": int(resetIn.Milliseconds()),
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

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

// formatDurationSeconds formats a duration as integer seconds, rounded up, for
// the Retry-After header. It always returns at least "1".
func formatDurationSeconds(d time.Duration) string {
	secs := int64(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.FormatInt(secs, 10)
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
