package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/service"
)

const (
	githubReleasesURL     = "https://api.github.com/repos/onllm-dev/onwatch/releases/latest"
	githubReleasesListURL = "https://api.github.com/repos/onllm-dev/onwatch/releases"
	// githubReleasesRedirectURL is the github.com (NOT api.github.com) web
	// endpoint that 302-redirects to the newest release's tag page. It is not
	// subject to the REST API's 60-req/hr unauthenticated rate limit, so it is
	// our fallback when the API returns 403 (see issue #81).
	githubReleasesRedirectURL = "https://github.com/onllm-dev/onwatch/releases/latest"
	downloadBaseURL           = "https://github.com/onllm-dev/onwatch/releases/download"
	defaultCacheTTL           = 1 * time.Hour
	downloadTimeout           = 10 * time.Minute
	downloadRetryBackoff      = 2 * time.Second
	downloadMaxAttempts       = 2
	checkRetryBackoff         = 2 * time.Second
	checkMaxAttempts          = 3
	// maxDownloadBytes caps a downloaded release binary. Release binaries are
	// about 25 MB; the cap only stops a runaway response filling the disk.
	maxDownloadBytes = 200 << 20
	// checksumsAssetName is the release asset listing each binary's SHA-256
	// (sha256sum output). Apply installs nothing that does not match it.
	checksumsAssetName = "SHA256SUMS"
	maxChecksumsBytes  = 64 << 10
)

var (
	execCommand = exec.Command
	sleepFn     = time.Sleep
	exitFn      = os.Exit
	// executablePath resolves the binary Apply replaces. Tests point it at a
	// temp copy so they never overwrite the running test binary.
	executablePath = os.Executable
)

// UpdateInfo holds the result of a version check.
type UpdateInfo struct {
	Available      bool   `json:"available"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	DownloadURL    string `json:"download_url,omitempty"`
}

// Updater checks for and applies self-updates from GitHub releases.
type Updater struct {
	currentVersion string
	logger         *slog.Logger
	httpClient     *http.Client

	mu            sync.Mutex
	cachedVersion string
	cachedAt      time.Time
	cacheTTL      time.Duration

	// Set by Apply() for Restart() to use (avoids /proc/self/exe issues)
	lastAppliedPath string

	// For testing: override the GitHub API URL and download base URL
	apiURL      string
	listURL     string
	redirectURL string
	downloadURL string

	downloadTimeout      time.Duration
	downloadRetryBackoff time.Duration
	downloadMaxAttempts  int
	maxDownloadBytes     int64

	checkRetryBackoff time.Duration
	checkMaxAttempts  int
}

// NewUpdater creates a new Updater with the given version and logger.
func NewUpdater(version string, logger *slog.Logger) *Updater {
	if logger == nil {
		logger = slog.Default()
	}
	return &Updater{
		currentVersion: version,
		logger:         logger,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        1,
				MaxIdleConnsPerHost: 1,
				IdleConnTimeout:     30 * time.Second,
			},
		},
		cacheTTL:             defaultCacheTTL,
		apiURL:               githubReleasesURL,
		listURL:              githubReleasesListURL,
		redirectURL:          githubReleasesRedirectURL,
		downloadURL:          downloadBaseURL,
		downloadTimeout:      downloadTimeout,
		downloadRetryBackoff: downloadRetryBackoff,
		downloadMaxAttempts:  downloadMaxAttempts,
		maxDownloadBytes:     maxDownloadBytes,
		checkRetryBackoff:    checkRetryBackoff,
		checkMaxAttempts:     checkMaxAttempts,
	}
}

// githubRelease is a minimal struct for parsing the GitHub API response.
type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// Check queries GitHub for the latest release and compares with current version.
// Results are cached for cacheTTL duration.
func (u *Updater) Check() (UpdateInfo, error) {
	info := UpdateInfo{
		CurrentVersion: u.currentVersion,
	}

	// Dev builds can't update
	if u.currentVersion == "dev" || u.currentVersion == "" {
		return info, nil
	}

	// Check cache
	u.mu.Lock()
	if u.cachedVersion != "" && time.Since(u.cachedAt) < u.cacheTTL {
		latest := u.cachedVersion
		u.mu.Unlock()

		info.LatestVersion = latest
		info.Available = compareVersions(latest, u.currentVersion) > 0
		if info.Available {
			info.DownloadURL = u.binaryDownloadURL(latest)
		}
		return info, nil
	}
	u.mu.Unlock()

	// Fetch from GitHub (with retry on transient 5xx and a list-endpoint fallback)
	tagName, err := u.fetchLatestTag()
	if err != nil {
		return info, err
	}

	latest := strings.TrimPrefix(tagName, "v")

	// Update cache
	u.mu.Lock()
	u.cachedVersion = latest
	u.cachedAt = time.Now()
	u.mu.Unlock()

	info.LatestVersion = latest
	info.Available = compareVersions(latest, u.currentVersion) > 0
	if info.Available {
		info.DownloadURL = u.binaryDownloadURL(latest)
	}

	u.logger.Info("Version check complete",
		"current", u.currentVersion,
		"latest", latest,
		"available", info.Available)

	return info, nil
}

// fetchLatestTag resolves the latest release tag. It first queries the
// dedicated releases/latest endpoint, retrying on transient 5xx/network
// failures. On failure it falls back to endpoints that do not share the REST
// API's rate limit / availability characteristics:
//
//   - The github.com web redirect (/releases/latest -> /releases/tag/vX.Y.Z).
//     This is NOT api.github.com and is not subject to the 60-req/hr
//     unauthenticated REST rate limit, so it rescues the common 403 case where
//     many machines share an egress IP (NAT/CGNAT) - see issue #81.
//   - The cheaper releases list API endpoint, which helps when releases/latest
//     intermittently 504s (GitHub's edge then caches that 504 for ~60s). It
//     shares the REST rate limit, so it only helps for transient failures.
func (u *Updater) fetchLatestTag() (string, error) {
	tag, retryable, err := u.fetchTagFromLatest()
	if err == nil {
		return tag, nil
	}

	// Fallback 1: the github.com web redirect. Tried for every API failure
	// (including 403 rate limiting) because it does not touch api.github.com.
	u.logger.Warn("releases/latest API failed, trying github.com redirect fallback", "error", err)
	redirTag, redirErr := u.fetchTagFromRedirect()
	if redirErr == nil {
		return redirTag, nil
	}
	u.logger.Warn("releases/latest redirect fallback failed", "error", redirErr)

	// Fallback 2: the releases list API endpoint. Only worth trying when the
	// original failure was transient - on a 4xx (e.g. rate limit) it 403s too.
	if retryable {
		if listTag, listErr := u.fetchTagFromList(); listErr == nil {
			return listTag, nil
		} else {
			return "", fmt.Errorf("%w (redirect fallback: %v; releases list fallback: %v)", err, redirErr, listErr)
		}
	}

	return "", fmt.Errorf("%w (redirect fallback also failed: %v)", err, redirErr)
}

// fetchTagFromLatest queries releases/latest, retrying on transient failures.
// The returned bool reports whether the final error (if any) was transient.
func (u *Updater) fetchTagFromLatest() (tag string, retryable bool, err error) {
	attempts := u.checkMaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		if i > 0 {
			sleepFn(u.checkRetryBackoff)
		}
		var rel githubRelease
		retryable, err = u.getJSON(u.apiURL, &rel)
		if err == nil {
			return rel.TagName, false, nil
		}
		if !retryable {
			return "", false, err
		}
	}
	return "", true, err
}

// fetchTagFromList queries the releases list endpoint and returns the tag of
// the newest published release (releases are returned newest-first).
func (u *Updater) fetchTagFromList() (string, error) {
	var releases []githubRelease
	if _, err := u.getJSON(u.listURL, &releases); err != nil {
		return "", err
	}
	for _, rel := range releases {
		if rel.Draft || rel.Prerelease || rel.TagName == "" {
			continue
		}
		return rel.TagName, nil
	}
	return "", fmt.Errorf("update.Check: no published release found")
}

// fetchTagFromRedirect resolves the latest tag via the github.com web redirect
// instead of the REST API. GET /releases/latest returns a 3xx whose Location
// header points at /releases/tag/vX.Y.Z; we extract the tag from it. This path
// avoids api.github.com entirely, so it works even when the REST API is rate
// limiting the client with 403 (issue #81).
func (u *Updater) fetchTagFromRedirect() (string, error) {
	req, err := http.NewRequest("GET", u.redirectURL, nil)
	if err != nil {
		return "", fmt.Errorf("update.Check: %w", err)
	}
	req.Header.Set("User-Agent", "onwatch/"+u.currentVersion)

	// Capture the redirect target rather than following it (no need to fetch
	// the release HTML page, which would be a wasted download).
	client := &http.Client{
		Timeout: u.httpClient.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("update.Check: %w", err)
	}
	defer resp.Body.Close()

	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("update.Check: releases/latest redirect returned no Location (HTTP %d)", resp.StatusCode)
	}

	// Location looks like https://github.com/onllm-dev/onwatch/releases/tag/v2.12.4
	const marker = "/releases/tag/"
	idx := strings.LastIndex(loc, marker)
	if idx < 0 {
		return "", fmt.Errorf("update.Check: unexpected redirect Location %q", loc)
	}
	tag := strings.Trim(loc[idx+len(marker):], "/")
	if tag == "" {
		return "", fmt.Errorf("update.Check: empty tag in redirect Location %q", loc)
	}
	return tag, nil
}

// getJSON performs a GET against the GitHub API and decodes the JSON body into
// dst. The returned bool reports whether a failure is transient (5xx or a
// network error) and therefore worth retrying.
func (u *Updater) getJSON(url string, dst any) (retryable bool, err error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return false, fmt.Errorf("update.Check: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "onwatch/"+u.currentVersion)
	// A token (if present) raises the unauthenticated 60-req/hr/IP limit to
	// 5000-req/hr, sidestepping the 403 rate-limit case entirely.
	if token := githubToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := u.httpClient.Do(req)
	if err != nil {
		return true, fmt.Errorf("update.Check: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// GitHub signals rate limiting with 403 (or 429) plus a zeroed
		// X-RateLimit-Remaining header. Surface a clearer message for it.
		if (resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0") ||
			resp.StatusCode == http.StatusTooManyRequests {
			return false, fmt.Errorf("update.Check: GitHub API rate limit exceeded (HTTP %d); set GITHUB_TOKEN to raise the limit", resp.StatusCode)
		}
		return resp.StatusCode >= 500, fmt.Errorf("update.Check: GitHub API returned %d", resp.StatusCode)
	}

	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		return false, fmt.Errorf("update.Check: %w", err)
	}
	return false, nil
}

// Apply downloads the latest binary and replaces the current one.
// The download must match the release's SHA256SUMS. On Unix it is renamed
// over the running binary (the kernel keeps the old inode alive); Windows
// falls back to backup-rename.
func (u *Updater) Apply() error {
	if u.currentVersion == "dev" || u.currentVersion == "" {
		return fmt.Errorf("update.Apply: cannot update dev build")
	}

	// Force a fresh check (bypass cache) to avoid stale version data
	u.mu.Lock()
	u.cachedVersion = ""
	u.cachedAt = time.Time{}
	u.mu.Unlock()

	info, err := u.Check()
	if err != nil {
		return fmt.Errorf("update.Apply: %w", err)
	}
	if !info.Available {
		return fmt.Errorf("update.Apply: already at latest version %s", u.currentVersion)
	}

	// Get current binary path
	exePath, err := executablePath()
	if err != nil {
		return fmt.Errorf("update.Apply: os.Executable: %w", err)
	}
	exePath, err = filepath.EvalSymlinks(exePath)
	if err != nil {
		return fmt.Errorf("update.Apply: EvalSymlinks(%s): %w", exePath, err)
	}

	// Check write permission
	exeDir := filepath.Dir(exePath)
	if err := checkWritable(exeDir); err != nil {
		return fmt.Errorf("update.Apply: directory %s not writable: %w", exeDir, err)
	}

	u.logger.Info("Applying update",
		"from", u.currentVersion,
		"to", info.LatestVersion,
		"binary", exePath,
		"url", info.DownloadURL)

	// The release's SHA256SUMS first: a release without a checksum for this
	// platform is refused before the binary is fetched.
	wantSum, err := u.expectedSHA256(info.LatestVersion)
	if err != nil {
		return fmt.Errorf("update.Apply: %w", err)
	}

	// Download to temp file in same directory (required for atomic rename)
	tmpFile, err := os.CreateTemp(exeDir, "onwatch.tmp.*")
	if err != nil {
		return fmt.Errorf("update.Apply: CreateTemp in %s: %w", exeDir, err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath) // cleanup on error

	written, err := u.downloadWithRetry(info.DownloadURL, tmpFile)
	if err != nil {
		tmpFile.Close()
		return fmt.Errorf("update.Apply: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("update.Apply: close temp file: %w", err)
	}

	if written == 0 {
		return fmt.Errorf("update.Apply: downloaded file is empty")
	}

	u.logger.Info("Download complete", "bytes", written, "path", tmpPath)

	// Validate: check magic bytes (ELF, Mach-O, or PE)
	if err := validateBinary(tmpPath); err != nil {
		return fmt.Errorf("update.Apply: %w", err)
	}

	// The download must match SHA256SUMS before it can replace anything.
	if err := verifySHA256(tmpPath, wantSum); err != nil {
		return fmt.Errorf("update.Apply: %w", err)
	}
	u.logger.Info("Download checksum verified", "asset", binaryAssetName())

	// Set executable permission
	if err := os.Chmod(tmpPath, 0755); err != nil {
		return fmt.Errorf("update.Apply: chmod: %w", err)
	}

	// Replace the binary.
	// Strategy 1 (Unix): rename temp over the current binary. The running
	// process keeps the old inode until it exits.
	// Strategy 2 (Windows fallback): rename current to .old, rename temp to current.
	if err := replaceBinary(exePath, tmpPath, u.logger); err != nil {
		return fmt.Errorf("update.Apply: %w", err)
	}

	// Store path for Restart() - after Apply, /proc/self/exe may show "(deleted)"
	u.mu.Lock()
	u.lastAppliedPath = exePath
	u.mu.Unlock()

	u.logger.Info("Update applied successfully",
		"from", u.currentVersion,
		"to", info.LatestVersion)

	// Fix systemd unit file NOW, while we're still alive and before Restart().
	// This ensures the unit has Restart=always before the process exits,
	// so systemd will restart the service regardless of how Restart() works.
	MigrateSystemdUnit(u.logger)

	return nil
}

func (u *Updater) downloadWithRetry(url string, dst *os.File) (int64, error) {
	attempts := u.downloadMaxAttempts
	if attempts <= 0 {
		attempts = 1
	}

	backoff := u.downloadRetryBackoff
	if backoff <= 0 {
		backoff = downloadRetryBackoff
	}

	timeout := u.downloadTimeout
	if timeout <= 0 {
		timeout = downloadTimeout
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if _, err := dst.Seek(0, 0); err != nil {
			return 0, fmt.Errorf("download seek failed: %w", err)
		}
		if err := dst.Truncate(0); err != nil {
			return 0, fmt.Errorf("download truncate failed: %w", err)
		}

		written, err := u.downloadOnce(url, dst, timeout, u.downloadLimit())
		if err == nil {
			return written, nil
		}
		lastErr = err
		if attempt < attempts && isRetryableDownloadError(err) {
			u.logger.Warn("Download attempt failed, retrying",
				"attempt", attempt,
				"maxAttempts", attempts,
				"error", err,
				"backoff", backoff)
			time.Sleep(backoff)
			continue
		}
		break
	}

	return 0, fmt.Errorf("download failed: %w", lastErr)
}

func (u *Updater) downloadLimit() int64 {
	if u.maxDownloadBytes > 0 {
		return u.maxDownloadBytes
	}
	return maxDownloadBytes
}

// refuseHTTPSDowngrade follows redirects (release assets redirect to a CDN)
// but never from https to plain http.
func refuseHTTPSDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect from https to %s", req.URL.Scheme)
	}
	return nil
}

// downloadOnce copies url into dst, refusing a body over limit bytes.
func (u *Updater) downloadOnce(url string, dst io.Writer, timeout time.Duration, limit int64) (int64, error) {
	dlClient := &http.Client{Timeout: timeout, CheckRedirect: refuseHTTPSDowngrade}
	resp, err := dlClient.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return 0, fmt.Errorf("download is %d bytes, over the %d-byte size limit", resp.ContentLength, limit)
	}

	written, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, fmt.Errorf("download write failed: %w", err)
	}
	if written > limit {
		return 0, fmt.Errorf("download exceeds the %d-byte size limit", limit)
	}
	return written, nil
}

// expectedSHA256 fetches the release's SHA256SUMS and returns the digest it
// lists for this platform's binary. A release without SHA256SUMS, or without
// an entry for this platform, is refused. SHA256SUMS comes from the same
// release as the binary, so it catches corruption and truncation, not a
// tampered release.
func (u *Updater) expectedSHA256(version string) ([]byte, error) {
	attempts := u.downloadMaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	backoff := u.downloadRetryBackoff
	if backoff <= 0 {
		backoff = downloadRetryBackoff
	}
	timeout := u.downloadTimeout
	if timeout <= 0 {
		timeout = downloadTimeout
	}
	url := fmt.Sprintf("%s/v%s/%s", u.downloadURL, version, checksumsAssetName)

	var sums bytes.Buffer
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		sums.Reset()
		if _, err = u.downloadOnce(url, &sums, timeout, maxChecksumsBytes); err == nil {
			return parseSHA256Sums(sums.Bytes(), binaryAssetName())
		}
		if attempt < attempts && isRetryableDownloadError(err) {
			time.Sleep(backoff)
			continue
		}
		break
	}
	return nil, fmt.Errorf("fetch %s: %w", checksumsAssetName, err)
}

// verifySHA256 checks the file at path against want.
func verifySHA256(path string, want []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open download: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash download: %w", err)
	}
	if got := h.Sum(nil); !bytes.Equal(got, want) {
		return fmt.Errorf("checksum mismatch for %s: got %x, %s lists %x", binaryAssetName(), got, checksumsAssetName, want)
	}
	return nil
}

// parseSHA256Sums returns the digest that sha256sum output lists for asset,
// in text ("digest  name") or binary ("digest *name") mode.
func parseSHA256Sums(data []byte, asset string) ([]byte, error) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != asset {
			continue
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != sha256.Size {
			return nil, fmt.Errorf("%s has a malformed entry for %s", checksumsAssetName, asset)
		}
		return sum, nil
	}
	return nil, fmt.Errorf("%s has no entry for %s", checksumsAssetName, asset)
}

func isRetryableDownloadError(err error) bool {
	if err == nil {
		return false
	}

	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	return strings.Contains(strings.ToLower(err.Error()), "context deadline exceeded")
}

// replaceBinary replaces the binary at exePath with the one at tmpPath.
// Tries an atomic rename over the old binary first (Unix), and falls back to
// backup-rename (Windows, where a running binary cannot be replaced).
func replaceBinary(exePath, tmpPath string, logger *slog.Logger) error {
	// Clean up any leftover .old file from a previous failed update
	backupPath := exePath + ".old"
	os.Remove(backupPath)

	// Strategy 1: rename over the current binary. On Unix this swaps the
	// directory entry atomically: the running process keeps its inode, and
	// there is never a moment with no binary at exePath.
	err := os.Rename(tmpPath, exePath)
	if err == nil {
		return nil
	}

	// Strategy 2: Backup rename (required on Windows where running binaries can't be replaced)
	logger.Info("Rename over the binary failed, trying backup-rename strategy", "path", exePath, "error", err)
	if err := renameWithRetry(exePath, backupPath, logger); err != nil {
		return fmt.Errorf("backup rename %s → %s: %w", exePath, backupPath, err)
	}
	if err := renameWithRetry(tmpPath, exePath, logger); err != nil {
		// Try to restore backup
		renameWithRetry(backupPath, exePath, logger)
		return fmt.Errorf("swap rename %s → %s: %w", tmpPath, exePath, err)
	}
	// Best-effort cleanup
	os.Remove(backupPath)
	return nil
}

// launchd hooks, indirected so tests never shell out to launchctl or restart a
// developer's real onWatch agent.
var (
	launchdSupported     = service.Supported
	launchdInstalled     = service.IsInstalled
	launchdLoaded        = service.Loaded
	launchdRestart       = service.Restart
	detachLaunchdRestart = startDetachedRestart
)

// IsSystemd returns true if the process is managed by systemd.
// Detected via INVOCATION_ID environment variable which systemd sets for all services.
func IsSystemd() bool {
	return os.Getenv("INVOCATION_ID") != ""
}

var readCgroupFile = func() ([]byte, error) {
	return os.ReadFile("/proc/self/cgroup")
}

// DetectServiceName reads /proc/self/cgroup to find the systemd service name.
// Falls back to "onwatch.service" if detection fails.
func DetectServiceName() string {
	data, err := readCgroupFile()
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			// cgroup v2 line: "0::/system.slice/onwatch.service"
			if idx := strings.LastIndex(line, "/"); idx >= 0 {
				unit := strings.TrimSpace(line[idx+1:])
				if strings.HasSuffix(unit, ".service") {
					return unit
				}
			}
		}
	}
	return "onwatch.service"
}

// findUnitFile locates the systemd unit file on disk.
// Checks system-level first (/etc/systemd/system/), then user-level (~/.config/systemd/user/).
func findUnitFile(serviceName string) string {
	systemPath := filepath.Join("/etc/systemd/system", serviceName)
	if _, err := os.Stat(systemPath); err == nil {
		return systemPath
	}

	if home, err := os.UserHomeDir(); err == nil {
		userPath := filepath.Join(home, ".config", "systemd", "user", serviceName)
		if _, err := os.Stat(userPath); err == nil {
			return userPath
		}
	}

	return ""
}

// MigrateSystemdUnit auto-fixes the systemd unit file with current best practices.
//
// IMPORTANT: Must be called BEFORE stopPreviousInstance() in main.go.
// When a post-update child process runs this before killing the parent,
// the daemon-reload completes while systemd still tracks the parent PID.
// After the child kills the parent, systemd uses the UPDATED Restart=always
// policy and automatically starts a fresh instance of the new binary.
//
// This is the mechanism that makes self-updates work under systemd with
// zero manual intervention - even when the OLD binary's Restart() code
// used the broken spawn-and-kill approach.
//
// Safe to call on every startup - no-op if already up to date or not under systemd.
func MigrateSystemdUnit(logger *slog.Logger) {
	if !IsSystemd() {
		return
	}

	serviceName := DetectServiceName()
	unitPath := findUnitFile(serviceName)
	if unitPath == "" {
		return
	}

	content, err := os.ReadFile(unitPath)
	if err != nil {
		logger.Warn("Could not read systemd unit file", "path", unitPath, "error", err)
		return
	}

	original := string(content)
	updated := original

	// Migration 1: Restart=on-failure → Restart=always
	// Ensures service restarts after self-update (old code exited with 0)
	updated = strings.Replace(updated, "Restart=on-failure", "Restart=always", 1)

	// Migration 2: RestartSec=10 → RestartSec=5
	// Faster restart after update
	updated = strings.Replace(updated, "RestartSec=10", "RestartSec=5", 1)

	if updated == original {
		return // already up to date
	}

	if err := os.WriteFile(unitPath, []byte(updated), 0644); err != nil {
		logger.Warn("Could not update systemd unit file", "path", unitPath, "error", err)
		return
	}

	// Reload systemd configuration synchronously - MUST complete before
	// stopPreviousInstance() kills the parent, so systemd sees the new
	// Restart=always policy when the parent PID dies.
	var cmd *exec.Cmd
	if strings.HasPrefix(unitPath, "/etc/systemd/system") {
		cmd = execCommand("systemctl", "daemon-reload")
	} else {
		cmd = execCommand("systemctl", "--user", "daemon-reload")
	}
	if err := cmd.Run(); err != nil {
		logger.Warn("systemctl daemon-reload failed", "error", err)
		return
	}

	logger.Info("Migrated systemd unit file",
		"path", unitPath,
		"changes", "Restart=always, RestartSec=5")
}

// Restart handles restarting after an update.
// Under systemd: triggers `systemctl restart` so systemd manages the full lifecycle.
// Standalone: spawns the new binary which will stop the old instance via PID file.
func (u *Updater) Restart() error {
	// A supervised daemon cannot observe its replacement: kickstart kills it.
	// Start the recovery helper in a separate session so it survives the job.
	if runtime.GOOS == "darwin" && launchdInstalled() {
		if !service.UnderSupervisor() {
			return launchdRestart()
		}
		path, err := u.restartExecutable()
		if err != nil {
			return err
		}
		cmd := execCommand(path, "service", LaunchdRestartAction)
		cmd.Env = daemonSpawnEnv(os.Environ())
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return detachLaunchdRestart(cmd, u.logger)
	}

	if IsSystemd() {
		serviceName := DetectServiceName()
		u.logger.Info("Running under systemd - triggering service restart", "service", serviceName)

		// Run systemctl restart in a detached process.
		// systemctl will SIGTERM us, then start the new binary.
		cmd := execCommand("systemctl", "restart", serviceName)
		if err := cmd.Start(); err != nil {
			u.logger.Warn("systemctl restart failed, falling back to exit", "error", err)
			exitFn(0)
		}

		// Wait for systemd to kill us (it sends SIGTERM which our signal handler catches)
		u.logger.Info("Waiting for systemd to restart us...")
		sleepFn(30 * time.Second)

		// Fallback: if systemd didn't kill us within 30s, exit anyway
		exitFn(0)
		return nil // unreachable
	}

	// launchd (macOS) or the auto-start task (Windows) owns the process when
	// auto-start is installed. Spawning a replacement ourselves would orphan
	// the job: nothing would restart onWatch after a crash. Hand the restart
	// to the service manager instead.
	if runtime.GOOS != "darwin" && launchdSupported() && launchdInstalled() && launchdLoaded() {
		u.logger.Info("Running under launchd - triggering agent restart", "label", service.Label)
		err := launchdRestart()
		if err == nil {
			// kickstart -k kills this process; the signal handler exits 0 and
			// launchd starts the new binary. Wait, then exit as a fallback.
			sleepFn(30 * time.Second)
			exitFn(0)
			return nil
		}
		u.logger.Warn("Service restart failed, falling back to spawn", "error", err)
	}

	// Standalone mode: spawn new process
	exePath, err := u.restartExecutable()
	if err != nil {
		return err
	}

	args := filterArgs(os.Args[1:])
	cmd := execCommand(exePath, args...)
	// The daemon that applies a dashboard-triggered update carries
	// _ONWATCH_DAEMON=1. Inheriting it tells the replacement it is already the
	// daemon child, so it neither stops the old instance nor backgrounds
	// itself - it just loses the port fight and dies, leaving the old binary
	// running with nothing to exit it.
	spawnEnv := cmd.Env
	if spawnEnv == nil {
		spawnEnv = os.Environ()
	}
	cmd.Env = daemonSpawnEnv(spawnEnv)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		u.logger.Warn("Spawn failed, trying systemctl restart as fallback", "error", err)
		return u.fallbackSystemctlRestart()
	}

	u.logger.Info("Spawned new process", "pid", cmd.Process.Pid, "path", exePath, "args", args)
	return nil
}

// LaunchdRestartAction is the private service command used by the restart helper.
const LaunchdRestartAction = "restart-after-update"

func (u *Updater) restartExecutable() (string, error) {
	u.mu.Lock()
	exePath := u.lastAppliedPath
	u.mu.Unlock()

	if exePath == "" {
		var err error
		exePath, err = executablePath()
		if err != nil {
			return "", fmt.Errorf("update.Restart: %w", err)
		}
		exePath = strings.TrimSuffix(exePath, " (deleted)")
	}
	return exePath, nil
}

// fallbackSystemctlRestart attempts to restart via systemctl when the primary
// restart method fails. Tries the detected service name first, then "onwatch.service".
func (u *Updater) fallbackSystemctlRestart() error {
	for _, name := range []string{DetectServiceName(), "onwatch.service"} {
		cmd := execCommand("systemctl", "restart", name)
		if err := cmd.Start(); err == nil {
			u.logger.Info("Fallback: triggered systemctl restart", "service", name)
			sleepFn(30 * time.Second)
			exitFn(0)
		}
		// Also try user-level
		cmd = execCommand("systemctl", "--user", "restart", name)
		if err := cmd.Start(); err == nil {
			u.logger.Info("Fallback: triggered systemctl --user restart", "service", name)
			sleepFn(30 * time.Second)
			exitFn(0)
		}
	}
	return fmt.Errorf("update.Restart: all restart methods failed")
}

// filterArgs removes "update" and "--update" from args so the new process
// starts as a server, not as another update command.
// daemonSpawnEnv strips the markers that tell a process it is already running
// as the daemon, so a spawned replacement backgrounds itself properly.
func daemonSpawnEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "_ONWATCH_DAEMON=") || strings.HasPrefix(kv, "_ONWATCH_LAUNCHD=") ||
			strings.HasPrefix(kv, service.EnvSupervised+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func filterArgs(args []string) []string {
	var filtered []string
	for _, a := range args {
		if a != "update" && a != "--update" {
			filtered = append(filtered, a)
		}
	}
	return filtered
}

// githubToken returns a GitHub token from the environment, if any. Both
// GITHUB_TOKEN and GH_TOKEN are checked (the latter is what the gh CLI sets).
func githubToken() string {
	if t := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); t != "" {
		return t
	}
	return strings.TrimSpace(os.Getenv("GH_TOKEN"))
}

// binaryAssetName is the release asset name of the current platform's binary.
func binaryAssetName() string {
	name := fmt.Sprintf("onwatch-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// binaryDownloadURL constructs the download URL for the current platform.
func (u *Updater) binaryDownloadURL(version string) string {
	return fmt.Sprintf("%s/v%s/%s", u.downloadURL, version, binaryAssetName())
}

// compareVersions compares two semver strings.
// Returns: 1 if a > b, -1 if a < b, 0 if equal.
// A pre-release sorts below the release it leads to ("2.14.0-beta.3" is older
// than "2.14.0"), so an update is offered to anyone running a beta build.
func compareVersions(a, b string) int {
	coreA, preA := splitVersion(a)
	coreB, preB := splitVersion(b)
	for i := 0; i < len(coreA); i++ {
		if coreA[i] > coreB[i] {
			return 1
		}
		if coreA[i] < coreB[i] {
			return -1
		}
	}
	return comparePreRelease(preA, preB)
}

// splitVersion parses "v2.14.0-beta.3+build" into its numeric parts and its
// pre-release suffix. Build metadata carries no ordering and is dropped.
func splitVersion(v string) ([3]int, string) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	var core [3]int
	for i, part := range strings.Split(v, ".") {
		if i >= len(core) {
			break
		}
		core[i] = extractLeadingInt(part)
	}
	return core, pre
}

// comparePreRelease orders pre-release suffixes the way semver does: an empty
// suffix (the real release) wins, dot-separated identifiers compare one by
// one, numeric ones numerically and below alphanumeric ones, and a shorter
// suffix loses to a longer one that shares its prefix.
func comparePreRelease(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	partsA := strings.Split(a, ".")
	partsB := strings.Split(b, ".")
	for i := 0; i < len(partsA) && i < len(partsB); i++ {
		if c := comparePreReleaseIdent(partsA[i], partsB[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(partsA) > len(partsB):
		return 1
	case len(partsA) < len(partsB):
		return -1
	}
	return 0
}

func comparePreReleaseIdent(a, b string) int {
	numA, okA := numericIdent(a)
	numB, okB := numericIdent(b)
	switch {
	case okA && okB:
		switch {
		case numA > numB:
			return 1
		case numA < numB:
			return -1
		}
		return 0
	case okA:
		return -1
	case okB:
		return 1
	}
	return strings.Compare(a, b)
}

// numericIdent reports whether an identifier is all digits, and its value.
func numericIdent(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// extractLeadingInt parses the leading integer from a string like "5-test" -> 5.
func extractLeadingInt(s string) int {
	// Split on hyphen first (pre-release suffix)
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		s = s[:idx]
	}
	n, _ := strconv.Atoi(s)
	return n
}

// checkWritable tests if the directory is writable by creating a temp file.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".onwatch-write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return nil
}

// validateBinary checks if the file starts with valid executable magic bytes.
func validateBinary(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open downloaded binary: %w", err)
	}
	defer f.Close()

	magic := make([]byte, 4)
	n, err := f.Read(magic)
	if err != nil || n < 4 {
		return fmt.Errorf("downloaded file too small to be a valid binary")
	}

	// ELF: 0x7f 'E' 'L' 'F'
	if magic[0] == 0x7f && magic[1] == 'E' && magic[2] == 'L' && magic[3] == 'F' {
		return nil
	}
	// Mach-O: 0xFE 0xED 0xFA 0xCE (32-bit) or 0xFE 0xED 0xFA 0xCF (64-bit)
	// or fat binary: 0xCA 0xFE 0xBA 0xBE
	if magic[0] == 0xFE && magic[1] == 0xED && magic[2] == 0xFA && (magic[3] == 0xCE || magic[3] == 0xCF) {
		return nil
	}
	if magic[0] == 0xCA && magic[1] == 0xFE && magic[2] == 0xBA && magic[3] == 0xBE {
		return nil
	}
	// Mach-O reverse byte order (little-endian)
	if (magic[0] == 0xCE || magic[0] == 0xCF) && magic[1] == 0xFA && magic[2] == 0xED && magic[3] == 0xFE {
		return nil
	}
	// PE (Windows): 'M' 'Z'
	if magic[0] == 'M' && magic[1] == 'Z' {
		return nil
	}

	return fmt.Errorf("downloaded file is not a valid executable (magic: %x)", magic)
}
