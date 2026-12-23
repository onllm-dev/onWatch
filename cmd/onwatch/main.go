package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/agent"
	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/menubar"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/service"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
	"github.com/onllm-dev/onwatch/v2/internal/update"
	"github.com/onllm-dev/onwatch/v2/internal/web"
)

// version is stamped at build time via -ldflags "-X main.version=...".
// The root VERSION file remains the single source of truth: app.sh, flake.nix,
// the Dockerfile and the release workflows all read it and pass it through.
// A bare `go build ./cmd/onwatch` with no ldflags reports "dev".
var version = "dev"

// dualHandler fans out log records to two slog handlers:
// a file handler (full verbosity) and a stdout handler (warn/error only).
// Used in --debug mode so systemd/journald stays clean while .onwatch.log gets everything.
type dualHandler struct {
	file   slog.Handler
	stdout slog.Handler
}

func (d dualHandler) Enabled(_ context.Context, level slog.Level) bool {
	return d.file.Enabled(context.Background(), level) || d.stdout.Enabled(context.Background(), level)
}

func (d dualHandler) Handle(ctx context.Context, r slog.Record) error {
	if d.file.Enabled(ctx, r.Level) {
		_ = d.file.Handle(ctx, r)
	}
	if d.stdout.Enabled(ctx, r.Level) {
		_ = d.stdout.Handle(ctx, r)
	}
	return nil
}

func (d dualHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return dualHandler{file: d.file.WithAttrs(attrs), stdout: d.stdout.WithAttrs(attrs)}
}

func (d dualHandler) WithGroup(name string) slog.Handler {
	return dualHandler{file: d.file.WithGroup(name), stdout: d.stdout.WithGroup(name)}
}

func main() {
	if err := runWithCrashCapture(); err != nil {
		if !errors.Is(err, errCodexProfileRefreshAborted) {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}

		// On Windows, if the error is about missing configuration and we're likely
		// running from a double-click (no arguments), show installation instructions
		// and wait for user input before closing the window.
		if runtime.GOOS == "windows" && len(os.Args) == 1 {
			if strings.Contains(err.Error(), "provider must be configured") {
				fmt.Fprintln(os.Stderr, "")
				fmt.Fprintln(os.Stderr, "To set up onWatch, run the PowerShell installer:")
				fmt.Fprintln(os.Stderr, "  irm https://raw.githubusercontent.com/onllm-dev/onwatch/main/install.ps1 | iex")
				fmt.Fprintln(os.Stderr, "")
				fmt.Fprintln(os.Stderr, "Or download install.bat from GitHub releases and double-click it.")
				fmt.Fprintln(os.Stderr, "")
				fmt.Fprint(os.Stderr, "Press Enter to exit...")
				bufio.NewReader(os.Stdin).ReadBytes('\n')
			}
		}
		os.Exit(1)
	}
}

var (
	pidDir  = defaultPIDDir()
	pidFile = filepath.Join(pidDir, "onwatch.pid")

	// initialPIDFilePath records the real installation's PID file as resolved
	// at startup. Tests move HOME around, so it must be captured once here
	// rather than recomputed later from a HOME a test has already changed.
	initialPIDFilePath = filepath.Join(defaultPIDDir(), "onwatch.pid")
)

// shouldHandOffToLaunchd reports whether a CLI start on macOS should go through
// the installed LaunchAgent instead of starting a daemon of its own. The
// launchd job itself and foreground runs (--debug, --debugstdout) start
// normally: a foreground run is an explicit request for a process attached to
// this terminal.
func shouldHandOffToLaunchd(testMode, underLaunchd bool) bool {
	if runtime.GOOS != "darwin" || testMode || underLaunchd {
		return false
	}
	if hasFlag("--debug") || hasFlag("--debugstdout") {
		return false
	}
	return autostartInstalled()
}

// handOffToLaunchd restarts the LaunchAgent job, so a plain `onwatch` replaces
// a running daemon just as it does without launchd.
func handOffToLaunchd() error {
	if err := autostartRestart(); err != nil {
		return fmt.Errorf("restart via launchd: %w", err)
	}
	fmt.Println("onWatch restarted (managed by launchd)")
	return nil
}

// hasFlag checks if a flag exists anywhere in os.Args[1:].
func hasFlag(flag string) bool {
	for _, arg := range os.Args[1:] {
		if arg == flag {
			return true
		}
	}
	return false
}

// hasCommand checks if any of the given commands/flags exist in os.Args[1:].
func hasCommand(cmds ...string) bool {
	for _, arg := range os.Args[1:] {
		for _, cmd := range cmds {
			if arg == cmd {
				return true
			}
		}
	}
	return false
}

func printMenubarHelp() {
	fmt.Print(menubarHelpText())
}

func menubarHelpText() string {
	return "" +
		"onWatch Menubar Companion\n\n" +
		"Native tray icon for macOS, Linux (StatusNotifierItem) and Windows.\n" +
		"The daemon starts it automatically in a desktop session; run it by\n" +
		"hand when the daemon runs as a system service or on another host.\n\n" +
		"Usage: onwatch menubar [OPTIONS]\n\n" +
		"Options:\n" +
		"  --port PORT    Dashboard port to connect to (default: 9211)\n" +
		"  --debug        Run in foreground (logs to file, stdout gets warn/error)\n" +
		"  --debugstdout  Run in foreground with all logs to stdout\n" +
		"  --help         Show this help message\n"
}

// stopPreviousInstance stops any running onwatch instance using PID file + port check.
// In test mode, only PID file is used (no port scanning) to avoid killing production.
func stopPreviousInstance(port int, testMode bool) {
	myPID := os.Getpid()
	stopped := false
	var stoppedPIDs []int

	if productionPIDFileOffLimits() {
		return
	}

	// Method 1: PID file (handles both "PID" and "PID:PORT" formats)
	if data, err := os.ReadFile(pidFile); err == nil {
		content := strings.TrimSpace(string(data))
		var pid, filePort int

		// Parse PID:PORT format (new) or just PID (legacy)
		if strings.Contains(content, ":") {
			parts := strings.Split(content, ":")
			if len(parts) >= 2 {
				pid, _ = strconv.Atoi(parts[0])
				filePort, _ = strconv.Atoi(parts[1])
			}
		} else {
			pid, _ = strconv.Atoi(content)
		}

		if pid > 0 && pid != myPID {
			if stopProcess(pid) {
				fmt.Printf("Stopped previous instance (PID %d) via PID file\n", pid)
				stopped = true
				stoppedPIDs = append(stoppedPIDs, pid)
			}
		}
		os.Remove(pidFile)

		// If PID file had a port and we didn't stop it, try that specific port.
		// Skipped in test mode: this function documents that test mode uses the
		// PID file only, and without the guard a test whose PID file names port
		// 9211 scans it and SIGTERMs the developer's real running onWatch.
		if !testMode && !stopped && filePort > 0 {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", filePort), 500*time.Millisecond)
			if err == nil {
				conn.Close()
				if pids := findOnwatchOnPortFn(filePort); len(pids) > 0 {
					for _, foundPID := range pids {
						if foundPID == myPID {
							continue
						}
						if stopProcess(foundPID) {
							fmt.Printf("Stopped previous instance (PID %d) on port %d\n", foundPID, filePort)
							stopped = true
							stoppedPIDs = append(stoppedPIDs, foundPID)
						}
					}
				}
			}
		}
	}

	// Method 2: Check if the port is in use and kill the occupying onwatch process
	// Skip in test mode to avoid accidentally killing production instances
	if !testMode && !stopped && port > 0 && scanningDefaultPortsAllowed() {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
		if err == nil {
			conn.Close()
			// Port is occupied - find which process holds it
			if pids := findOnwatchOnPortFn(port); len(pids) > 0 {
				for _, pid := range pids {
					if pid == myPID {
						continue
					}
					if stopProcess(pid) {
						fmt.Printf("Stopped previous instance (PID %d) on port %d\n", pid, port)
						stopped = true
						stoppedPIDs = append(stoppedPIDs, pid)
					}
				}
			}
		}
	}

	if stopped {
		// Termination is asynchronous: on Windows the port stays bound until
		// the process is really gone, and binding it any earlier fails the
		// new daemon's startup.
		for _, pid := range stoppedPIDs {
			waitForExit(pid, 5*time.Second)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// findOnwatchOnPortFn is the seam used to observe port scanning in tests.
var findOnwatchOnPortFn = findOnwatchOnPort

// findOnwatchOnPort uses lsof (macOS/Linux) to find onwatch processes on a port.
func findOnwatchOnPort(port int) []int {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil
	}

	// lsof -ti :PORT gives PIDs listening on that port
	out, err := exec.Command("lsof", "-ti", fmt.Sprintf(":%d", port)).Output()
	if err != nil {
		return nil
	}

	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if pid, err := strconv.Atoi(line); err == nil && pid > 0 {
			// Verify it's an onwatch process by checking the command name
			if isOnwatchProcess(pid) {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

// executableBaseName returns this binary's normalized base name. It is a
// variable so tests can simulate a renamed build.
var executableBaseName = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return normalizeExecutableName(filepath.Base(exe))
}

// normalizeExecutableName lowercases a binary base name and drops the .exe
// suffix on Windows, so comparisons are case-insensitive and extension-free.
func normalizeExecutableName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if runtime.GOOS == "windows" {
		name = strings.TrimSuffix(name, ".exe")
	}
	return name
}

// isOnwatchProcess checks if a PID belongs to an onwatch (or legacy syntrack)
// binary. processCommandName is per-platform: ps on Unix, the process image
// path on Windows, which has no ps.
func isOnwatchProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	name := normalizeExecutableName(processCommandName(pid))
	if name == "" {
		return false
	}
	// A renamed build (for example a user-built binary) must still be
	// recognised, or stop and the menubar sweep never touch it.
	if own := executableBaseName(); own != "" && name == own {
		return true
	}
	return strings.Contains(name, "onwatch") || strings.Contains(name, "syntrack")
}

func ensurePIDDir() error {
	return os.MkdirAll(pidDir, 0755)
}

// stopProcess asks the process to exit: SIGTERM on Unix, TerminateProcess on
// Windows, where Go cannot deliver signals and proc.Signal(SIGTERM) always
// fails. Returns false when the process is gone or cannot be reached.
func stopProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return terminateProcess(proc) == nil
}

// defaultAdminPass mirrors config.DefaultAdminPass for the helpers below.
const defaultAdminPass = config.DefaultAdminPass

// passSource says where the effective dashboard password came from.
type passSource int

const (
	// passFromDB: the stored password wins (it was set from the dashboard, or
	// the .env value is the default too).
	passFromDB passSource = iota
	// passFromEnvInitial: nothing stored yet - first start, store .env value.
	passFromEnvInitial
	// passFromEnvReplacesDefault: the stored password is still the default
	// and .env carries a real one - adopt it instead of locking the user out.
	passFromEnvReplacesDefault
)

// resolveAdminPassHash picks the effective password hash. dbHash is the hash
// stored in the database ("" when none), envPass the ONWATCH_ADMIN_PASS value.
func resolveAdminPassHash(dbHash, envPass string) (string, passSource) {
	if dbHash == "" {
		return sha256hex(envPass), passFromEnvInitial
	}
	if dbHash == sha256hex(defaultAdminPass) && envPass != defaultAdminPass {
		return sha256hex(envPass), passFromEnvReplacesDefault
	}
	return dbHash, passFromDB
}

// dashboardExposedToNetwork reports whether the bind address accepts
// connections from other machines.
func dashboardExposedToNetwork(host string) bool {
	switch strings.Trim(host, "[]") {
	case "127.0.0.1", "localhost", "::1":
		return false
	}
	return true
}

// loginHint is printed by the foreground parent on the very first start so a
// new user knows how to get into the dashboard. Once a database exists the
// password may have been changed, so nothing is printed.
func loginHint(defaultPass, dbExists bool, user string) string {
	if !defaultPass || dbExists {
		return ""
	}
	return fmt.Sprintf("Login: %s / %s (default - change it in Settings > Security or set ONWATCH_ADMIN_PASS in .env)", user, defaultAdminPass)
}

// startupNotices are the console lines the foreground parent prints after a
// successful start. The login hint is first-start only; the network exposure
// warning does not depend on the password or on an existing database, since
// neither makes an all-interfaces bind any less exposed. The daemon child
// logs the same exposure warning.
func startupNotices(defaultPass, dbExists bool, user, host string) []string {
	var lines []string
	if hint := loginHint(defaultPass, dbExists, user); hint != "" {
		lines = append(lines, hint)
	}
	if warn := networkHint(host); warn != "" {
		lines = append(lines, warn)
	}
	return lines
}

// networkHint warns that the dashboard accepts connections from other
// machines. Empty when the bind address is loopback.
func networkHint(host string) string {
	if !dashboardExposedToNetwork(host) {
		return ""
	}
	bind := host
	if bind == "" {
		bind = "0.0.0.0"
	}
	return "Dashboard is reachable from your network (bind address " + bind + ") - set ONWATCH_HOST=127.0.0.1 to keep it local"
}

// sha256hex returns the SHA-256 hex hash of a string.
func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h)
}

// deriveEncryptionKey derives the runtime encryption key for sensitive settings.
// It must stay aligned with the web layer, which encrypts SMTP passwords using
// HKDF with the stored encryption salt when available.
func deriveEncryptionKey(passwordHash string) string {
	return web.DeriveEncryptionKey(passwordHash, nil)
}

// deriveLegacyEncryptionKey returns the pre-salt legacy key derivation used by
// older releases, for migration of previously encrypted SMTP passwords.
func deriveLegacyEncryptionKey(passwordHash string) string {
	if len(passwordHash) == 64 {
		return passwordHash
	}
	h := sha256.Sum256([]byte(passwordHash))
	return fmt.Sprintf("%x", h)
}

// migrateDBLocation moves the database from old default locations to the new one.
// Only runs when no explicit --db or ONWATCH_DB_PATH was set.
func migrateDBLocation(newPath string, logger *slog.Logger) {
	oldPaths := []string{
		"./onwatch.db",
	}
	// os.UserHomeDir, not $HOME: Windows keeps the profile in USERPROFILE.
	if oldHome, err := os.UserHomeDir(); err == nil && oldHome != "" {
		oldPaths = append(oldPaths,
			filepath.Join(oldHome, ".onwatch", "onwatch.db"),
		)
	}

	for _, oldPath := range oldPaths {
		if oldPath == newPath {
			continue
		}
		if _, err := os.Stat(oldPath); err != nil {
			continue
		}
		if _, err := os.Stat(newPath); err == nil {
			break // new already exists, skip
		}

		// Ensure target directory exists
		if err := os.MkdirAll(filepath.Dir(newPath), 0700); err != nil {
			logger.Warn("Failed to create data directory", "path", filepath.Dir(newPath), "error", err)
			continue
		}

		// Move DB + WAL/SHM files
		if err := os.Rename(oldPath, newPath); err != nil {
			logger.Warn("Failed to migrate database", "from", oldPath, "to", newPath, "error", err)
			continue
		}
		os.Rename(oldPath+"-wal", newPath+"-wal")
		os.Rename(oldPath+"-shm", newPath+"-shm")
		logger.Info("Migrated database", "from", oldPath, "to", newPath)
		break
	}
}

// fixExplicitDBPath migrates a legacy relative DB_PATH default left in a user's
// .env (e.g., ./onwatch.db or ./syntrack.db) to the canonical data/ path when
// that path holds the real historical data, so the dashboard shows existing
// data instead of appearing empty.
//
// It must never redirect a path the user chose deliberately. A --db flag is
// always honoured, and any absolute ONWATCH_DB_PATH is kept as-is. Redirecting
// an isolated instance to the production database makes two daemons poll and
// refresh the same one-time OAuth tokens, logging the user out of Claude Code.
func fixExplicitDBPath(cfg *config.Config, logger *slog.Logger) {
	// A --db flag is an explicit operator choice - never redirect it.
	for _, arg := range os.Args[1:] {
		if arg == "--db" || strings.HasPrefix(arg, "--db=") {
			return
		}
	}

	// Only the legacy relative defaults are candidates for migration. An
	// absolute path (e.g. from ONWATCH_DB_PATH) is deliberate and is kept.
	if filepath.IsAbs(cfg.DBPath) {
		return
	}
	switch filepath.Clean(cfg.DBPath) {
	case "onwatch.db", "syntrack.db":
		// legacy relative default - may be migrated below
	default:
		return
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}

	canonicalPath := filepath.Join(home, ".onwatch", "data", "onwatch.db")

	// Check if canonical path exists and has data
	canInfo, err := os.Stat(canonicalPath)
	if err != nil || canInfo.Size() == 0 {
		return // canonical doesn't exist or is empty
	}

	// Check if the explicit path exists
	expInfo, err := os.Stat(cfg.DBPath)
	if err != nil {
		// Explicit path doesn't even exist - use canonical
		logger.Info("Explicit DB path not found, redirecting to canonical",
			"explicit", cfg.DBPath, "canonical", canonicalPath)
		cfg.DBPath = canonicalPath
		return
	}

	// Both exist - use whichever is larger (has more data)
	if canInfo.Size() > expInfo.Size() {
		logger.Warn("Explicit DB path has less data than canonical path, redirecting",
			"explicit", cfg.DBPath, "explicitSize", expInfo.Size(),
			"canonical", canonicalPath, "canonicalSize", canInfo.Size())
		cfg.DBPath = canonicalPath
	}
}

func writePIDFile(port int) error {
	if err := ensurePIDDir(); err != nil {
		return fmt.Errorf("failed to create PID directory: %w", err)
	}
	// Store both PID and port for reliable stopping
	content := fmt.Sprintf("%d:%d", os.Getpid(), port)
	return os.WriteFile(pidFile, []byte(content), 0644)
}

// removePIDFile deletes the PID file only if it still names this process.
//
// During a takeover the new instance writes the PID file while the old one is
// still shutting down (stopPreviousInstance waits 500ms; a graceful shutdown
// takes longer). An unconditional remove there deletes the new instance's
// entry, leaving a running daemon that `onwatch update` cannot find.
func removePIDFile() {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	if parsePIDContent(string(data)) != os.Getpid() {
		return
	}
	os.Remove(pidFile)
}

// shouldDaemonize reports whether this process must fork itself into the
// background. A launchd-supervised process must not: launchd tracks the PID it
// started, so forking and exiting looks like a crash and it relaunches in a
// loop.
func shouldDaemonize(debugMode, isDaemonChild, underLaunchd, inDocker bool) bool {
	return !debugMode && !isDaemonChild && !underLaunchd && !inDocker
}

// shouldWriteOwnPIDFile reports whether this process writes its own PID file.
// The daemonize parent writes it for its child; a launchd job has no such
// parent, so without this `onwatch status`/`stop`/`update` would not find it.
func shouldWriteOwnPIDFile(debugMode, underLaunchd bool) bool {
	return debugMode || underLaunchd
}

// testDaemonIsolationEnv returns environment overrides that confine a spawned
// test-binary daemon to throwaway state. It is empty for real onWatch builds,
// so production behaviour is unchanged.
func testDaemonIsolationEnv(exe string) []string {
	if !isTestBinary(exe) {
		return nil
	}
	dir, err := os.MkdirTemp("", "onwatch-test-daemon")
	if err != nil {
		return nil
	}
	_ = os.MkdirAll(filepath.Join(dir, ".onwatch", "data"), 0o755)
	// HOME is the home directory on Unix, USERPROFILE on Windows, and
	// LOCALAPPDATA holds the Windows PID directory.
	env := []string{
		"HOME=" + dir,
		"USERPROFILE=" + dir,
		"LOCALAPPDATA=" + dir,
		"ONWATCH_DB_PATH=" + filepath.Join(dir, "onwatch.db"),
	}
	if port, err := freeLocalPort(); err == nil {
		env = append(env, fmt.Sprintf("ONWATCH_PORT=%d", port))
	}
	return env
}

// freeLocalPort reserves and releases an ephemeral port, returning its number.
func freeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// scanningDefaultPortsAllowed gates the "kill whatever onwatch listens on the
// default port" fallbacks.
//
// Under `go test` that fallback SIGTERMs the developer's real running onWatch,
// because the production binary passes isOnwatchProcess. Tests that need the
// fallback bind their own random port and reach it through the PID-file path,
// which stays available. Always true for real onWatch builds.
var scanningDefaultPortsAllowed = func() bool {
	exe, err := os.Executable()
	if err != nil {
		return true
	}
	return !isTestBinary(exe)
}

// usingProductionPIDFile reports whether the PID file in effect is the real
// installation's. Tests that isolate pidFile into a temp dir are unaffected.
func usingProductionPIDFile() bool {
	return pidFile == initialPIDFilePath || pidFile == filepath.Join(defaultPIDDir(), "onwatch.pid")
}

// productionPIDFileOffLimits reports whether this process must ignore the real
// PID file.
//
// Under `go test`, a test that calls runStop/stopPreviousInstance without
// overriding the pidFile global reads the developer's real PID file and
// SIGTERMs their running onWatch. Always false for real onWatch builds.
var productionPIDFileOffLimits = func() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return isTestBinary(exe) && usingProductionPIDFile()
}

// isTestBinary reports whether the executable is a `go test` binary rather than
// a real onWatch build.
func isTestBinary(exe string) bool {
	base := filepath.Base(exe)
	return strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe")
}

// daemonize re-executes the current binary as a detached background process.
// The parent writes the child's PID to .onwatch.pid and exits.
func daemonize(cfg *config.Config) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	// Resolve symlinks so re-exec works correctly
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}

	// Open log file for child's stdout/stderr
	logName := ".onwatch.log"
	if cfg.TestMode {
		logName = ".onwatch-test.log"
	}
	logPath := filepath.Join(filepath.Dir(cfg.DBPath), logName)
	logFile, err := config.OpenRotatingLogFile(logPath)
	if err != nil {
		return fmt.Errorf("failed to open log file for daemon: %w", err)
	}

	// Build child command with same args
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), "_ONWATCH_DAEMON=1")
	// Under `go test` os.Executable() is the test binary, and the child is
	// re-executed with the process-global os.Args that tests mutate. Such a
	// child has been observed reaching full daemon startup against the real
	// installation - production .env, port 9211, the production database, a
	// menubar companion - replacing the developer's running onWatch with a
	// stale test binary. Pin it to a scratch home, database and port so it
	// cannot reach production no matter which test spawned it. Duplicate keys
	// resolve to the last value, so these override the inherited ones.
	cmd.Env = append(cmd.Env, testDaemonIsolationEnv(exe)...)
	cmd.SysProcAttr = daemonSysProcAttr()

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return fmt.Errorf("failed to start daemon: %w", err)
	}

	// Write child PID and port
	childPID := cmd.Process.Pid
	if err := ensurePIDDir(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not create PID directory: %v\n", err)
	}
	pidContent := fmt.Sprintf("%d:%d", childPID, cfg.Port)
	if err := os.WriteFile(pidFile, []byte(pidContent), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not write PID file: %v\n", err)
	}

	logFile.Close()

	fmt.Printf("Daemon started (PID %d), logs: %s\n", childPID, logPath)
	fmt.Printf("Dashboard: http://localhost:%d\n", cfg.Port)
	_, dbErr := os.Stat(cfg.DBPath)
	for _, line := range startupNotices(cfg.IsDefaultPassword(), dbErr == nil, cfg.AdminUser, cfg.Host) {
		fmt.Println(line)
	}
	return nil
}

func runWithCrashCapture() (err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := string(debug.Stack())
			slog.Error("Fatal panic", "panic", r, "stack", stack)
			fmt.Fprintf(os.Stderr, "Fatal panic: %v\n%s\n", r, stack)
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return run()
}

func run() error {
	// Phase 1: Detect test mode early and configure PID file for isolation
	testMode := hasFlag("--test")
	if testMode {
		pidFile = filepath.Join(pidDir, "onwatch-test.pid")
	}

	// Phase 2: Handle subcommands (both with and without -- prefix)
	// Note: "codex" must be checked before "status" because "codex profile status" contains "status"
	if hasCommand("codex") {
		return runCodexCommand()
	}
	if hasCommand("menubar") {
		if hasFlag("--help") || hasFlag("-h") {
			printMenubarHelp()
			return nil
		}
		return runMenubarCommand()
	}
	if hasCommand("service", "--service", "autostart") {
		return runService()
	}
	if hasCommand("stop", "--stop") {
		return runStop(testMode)
	}
	if hasCommand("status", "--status") {
		return runStatus(testMode)
	}
	if hasCommand("--version", "-v", "version") {
		fmt.Printf("onWatch v%s\n", version)
		fmt.Println("github.com/onllm-dev/onwatch")
		fmt.Println("Powered by onllm.dev")
		return nil
	}
	if hasCommand("update", "--update") {
		return runUpdate()
	}
	if hasCommand("setup", "--setup") {
		return runSetup()
	}
	if hasCommand("--help", "-h") {
		printHelp()
		return nil
	}

	// Before loading provider credentials or taking over the PID file, hand
	// production starts to the installed LaunchAgent. The launchd job itself
	// still takes over from a previous standalone instance.
	underLaunchd := service.UnderSupervisor()
	if shouldHandOffToLaunchd(testMode, underLaunchd) {
		return handOffToLaunchd()
	}

	// Memory tuning: GOMEMLIMIT triggers MADV_DONTNEED which actually shrinks RSS.
	// Without this, Go uses MADV_FREE on macOS - pages are reclaimable but still
	// counted in RSS, causing a permanent ratchet effect.
	debug.SetMemoryLimit(40 * 1024 * 1024) // 40 MiB soft limit
	debug.SetGCPercent(50)                 // GC at 50% heap growth (default 100)

	// Phase 3: Parse flags and load config
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// Resolve auth tokens before any banner output so displayed providers
	// match the providers that will actually start.
	preflightLogger := slog.Default()
	if cfg.AnthropicToken == "" {
		if token := api.DetectAnthropicToken(preflightLogger); token != "" {
			cfg.AnthropicToken = token
			cfg.AnthropicAutoToken = true
		}
	}
	if cfg.CodexToken == "" {
		if creds := api.DetectCodexCredentials(preflightLogger); creds != nil && creds.AccessToken != "" {
			cfg.CodexToken = creds.AccessToken
			cfg.CodexAutoToken = true
			if creds.Source == api.CredentialSourceOpenCode {
				cfg.CodexAutoSource = "opencode"
				cfg.OpenCodeEnabled = true
			} else {
				cfg.CodexAutoSource = "codex"
			}
		}
	}

	// If no global Codex token, check if saved profiles exist to bootstrap the provider.
	// This allows Docker containers to start Codex polling from saved profiles alone.
	if !cfg.HasProvider("codex") {
		profilesDir := codexProfilesDirWithDataDir(filepath.Dir(cfg.DBPath))
		if hasSavedCodexProfiles(profilesDir) {
			cfg.CodexHasProfiles = true
			preflightLogger.Info("Codex saved profiles detected, enabling provider", "dir", profilesDir)
		}
	}

	// Anthropic profile accounts: seed <data dir>/anthropic-profiles from
	// ANTHROPIC_TOKEN_<NAME>, then load every profile file. They are polled
	// next to the System default login (or alone, as in Docker).
	anthropicProfilesDir := agent.AnthropicProfilesDir(filepath.Dir(cfg.DBPath))
	agent.SeedAnthropicProfilesFromEnv(anthropicProfilesDir, os.Environ(), preflightLogger)
	anthropicProfiles := agent.LoadAnthropicProfiles(anthropicProfilesDir, preflightLogger)
	cfg.AnthropicHasAccounts = len(anthropicProfiles) > 0

	isDaemonChild := os.Getenv("_ONWATCH_DAEMON") == "1"
	// Write early diagnostic to stderr (inherited log file fd) BEFORE slog is configured.
	// If the daemon child crashes during init, this ensures the log file isn't empty.
	if isDaemonChild {
		fmt.Fprintf(os.Stderr, "daemon child started (PID %d)\n", os.Getpid())
	}

	// Auto-fix systemd unit file BEFORE stopping the previous instance.
	// When a post-update child runs this, the daemon-reload completes while
	// the parent is still alive (systemd tracks it). After the child kills
	// the parent below, systemd sees Restart=always and auto-starts the new binary.
	// No-op if not under systemd or already up to date.
	update.MigrateSystemdUnit(slog.Default())

	// Stop any previous instance (parent does this, daemon child skips it).
	if !isDaemonChild {
		stopPreviousInstance(cfg.Port, testMode)
		_ = stopMenubarProcess(testMode)
	}

	// Early Gemini auto-detection for banner display
	if os.Getenv("GEMINI_ENABLED") != "false" && !cfg.GeminiEnabled {
		if creds := api.DetectGeminiCredentials(nil); creds != nil {
			cfg.GeminiEnabled = true
		}
	}

	if cfg.CursorToken == "" {
		if token := api.DetectCursorToken(preflightLogger); token != "" {
			cfg.CursorToken = token
			cfg.CursorAutoToken = true
		}
	}

	// Grok provider auto-detect from ~/.grok/auth.json (or $GROK_HOME). Explicit GROK_TOKEN wins in config.
	if os.Getenv("GROK_ENABLED") != "false" {
		if creds := api.DetectGrokCredentials(preflightLogger); creds != nil && creds.AccessToken != "" {
			if cfg.GrokToken == "" {
				cfg.GrokToken = creds.AccessToken
				cfg.GrokAutoToken = true
			}
			cfg.GrokEnabled = true
		}
	}

	// Kimi Code provider auto-detect from ~/.kimi-code credentials. Explicit KIMI_TOKEN wins.
	kimiEnabledEnv := os.Getenv("KIMI_ENABLED")
	if kimiEnabledEnv == "" {
		kimiEnabledEnv = os.Getenv("KIMI_CODE_ENABLED")
	}
	if kimiEnabledEnv != "false" {
		if creds := api.DetectKimiCredentials(preflightLogger); creds != nil && (creds.AccessToken != "" || creds.RefreshToken != "") {
			if cfg.KimiToken == "" && creds.AccessToken != "" {
				cfg.KimiToken = creds.AccessToken
				cfg.KimiAutoToken = true
			}
			cfg.KimiEnabled = true
		}
	}

	// Muse coding-plan credential resolution from `muse login`. Explicit
	// META_API_KEY wins. Unlike every other auto-detected provider, a Muse poll
	// is a real inference request against the user's own 5h prompt window, so
	// finding credentials resolves the key for an opt-in but never enables
	// tracking on its own.
	if !cfg.MuseDisabled {
		if creds := api.DetectMuseCredentials(preflightLogger); creds != nil && creds.APIKey != "" {
			if cfg.MuseAPIKey == "" {
				cfg.MuseAPIKey = creds.APIKey
				cfg.MuseAutoToken = true
			}
			if cfg.MuseModel == "" {
				cfg.MuseModel = creds.Model
			}
			if !cfg.MuseEnabled {
				preflightLogger.Info("Muse credentials detected but tracking is off - set MUSE_ENABLED=true to opt in (each poll spends one prompt from your 5h window)")
			}
		}
	}

	// Command Code credentials from the Command Code CLI auth file or the pi /
	// OMP agent stores. Explicit COMMAND_CODE_API_KEY wins. Every poll is a
	// read-only billing GET that spends no credits, so a detected key enables
	// tracking directly, matching Grok and Kimi.
	if !cfg.CommandCodeDisabled {
		if creds := api.DetectCommandCodeCredentials(preflightLogger); creds != nil && creds.APIKey != "" {
			if cfg.CommandCodeAPIKey == "" {
				cfg.CommandCodeAPIKey = creds.APIKey
				cfg.CommandCodeAutoToken = true
			}
			cfg.CommandCodeEnabled = true
		}
	}

	// Daemonize: if not in debug mode, not already the daemon child, not
	// supervised by launchd, and NOT in Docker, fork.
	// Docker containers should always run in foreground mode (logs to stdout)
	if shouldDaemonize(cfg.DebugMode, isDaemonChild, underLaunchd, cfg.IsDockerEnvironment()) {
		printBanner(cfg, version)
		return daemonize(cfg)
	}

	// From here on, we are either the daemon child or running in --debug mode.

	// In daemon mode, the parent already wrote the PID file with our PID.
	// In debug mode - and under launchd, where there is no parent - we write
	// our own, so `onwatch status`, `onwatch stop` and `onwatch update` can
	// find the running instance.
	if shouldWriteOwnPIDFile(cfg.DebugMode, underLaunchd) {
		if err := writePIDFile(cfg.Port); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not write PID file: %v\n", err)
		}
	}
	defer removePIDFile()

	// Setup logging
	logWriter, err := cfg.LogWriter()
	if err != nil {
		return fmt.Errorf("failed to setup logging: %w", err)
	}
	defer func() {
		if closer, ok := logWriter.(interface{ Close() error }); ok {
			closer.Close()
		}
	}()

	// Parse log level
	var logLevel slog.Level
	switch cfg.LogLevel {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		logLevel = slog.LevelInfo
	}

	// Primary handler: writes to log file (or stdout for --debugstdout/Docker)
	handlerOpts := &slog.HandlerOptions{Level: logLevel}
	var fileHandler slog.Handler
	if cfg.LogFormat == "json" {
		fileHandler = slog.NewJSONHandler(logWriter, handlerOpts)
	} else {
		fileHandler = slog.NewTextHandler(logWriter, handlerOpts)
	}

	var logger *slog.Logger
	if cfg.DebugMode && !cfg.DebugStdout && !cfg.IsDockerEnvironment() {
		// --debug mode: file gets full logs, stdout gets only warn/error
		stdoutOpts := &slog.HandlerOptions{Level: slog.LevelWarn}
		var stdoutHandler slog.Handler
		if cfg.LogFormat == "json" {
			stdoutHandler = slog.NewJSONHandler(os.Stdout, stdoutOpts)
		} else {
			stdoutHandler = slog.NewTextHandler(os.Stdout, stdoutOpts)
		}
		logger = slog.New(dualHandler{file: fileHandler, stdout: stdoutHandler})
	} else {
		logger = slog.New(fileHandler)
	}
	slog.SetDefault(logger)

	logger.Info("Runtime startup",
		"pid", os.Getpid(),
		"port", cfg.Port,
		"db_path", cfg.DBPath,
		"debug", cfg.DebugMode,
		"test_mode", cfg.TestMode,
		"log_format", cfg.LogFormat,
	)

	// Print startup banner (only in debug/foreground mode)
	if cfg.DebugMode {
		printBanner(cfg, version)
	}

	// Ensure data directory exists and migrate DB if needed
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0700); err != nil {
		logger.Warn("Failed to create database directory", "error", err)
	}
	if !cfg.DBPathExplicit {
		migrateDBLocation(cfg.DBPath, logger)
	} else {
		// Fix for misconfigured DB_PATH: if the user's .env has a relative path
		// like ./onwatch.db or ./syntrack.db but the canonical data/ path has
		// existing data, redirect to the canonical path to avoid empty dashboard.
		fixExplicitDBPath(cfg, logger)
	}

	// Migrate Codex profiles from legacy ~/.onwatch/codex-profiles/ to data directory
	migrateCodexProfiles()

	// Open database
	db, err := store.New(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer db.Close()

	logger.Info("Database opened", "path", cfg.DBPath)

	// Initialize or load encryption salt for HKDF key derivation
	if err := initEncryptionSalt(db, logger); err != nil {
		logger.Warn("Failed to initialize encryption salt", "error", err)
	}

	// Password precedence: a password set from the dashboard (stored in the
	// DB) wins over .env. While the stored one is still the default, a real
	// ONWATCH_ADMIN_PASS replaces it so nobody is locked out (issue #117).
	dbHash, hashErr := db.GetUser(cfg.AdminUser)
	if hashErr != nil {
		dbHash = ""
	}
	hash, src := resolveAdminPassHash(dbHash, cfg.AdminPass)
	cfg.AdminPassHash = hash
	switch src {
	case passFromDB:
		logger.Info("Using database-stored password for auth")
	case passFromEnvInitial:
		if storeErr := db.UpsertUser(cfg.AdminUser, cfg.AdminPassHash); storeErr != nil {
			logger.Warn("Failed to store initial password hash", "error", storeErr)
		}
		logger.Info("Stored initial password hash in database")
	case passFromEnvReplacesDefault:
		if storeErr := db.UpsertUser(cfg.AdminUser, cfg.AdminPassHash); storeErr != nil {
			logger.Warn("Failed to store password hash from ONWATCH_ADMIN_PASS", "error", storeErr)
		}
		logger.Info("Replaced default dashboard password with ONWATCH_ADMIN_PASS")
	}
	if cfg.AdminPassHash == sha256hex(defaultAdminPass) {
		logger.Warn("USING DEFAULT PASSWORD - dashboard login is " + cfg.AdminUser + " / " + defaultAdminPass +
			" - set ONWATCH_ADMIN_PASS in .env or change it in Settings > Security")
	}
	// Independent of the password: a real password does not make an
	// all-interfaces bind any less exposed.
	if hint := networkHint(cfg.Host); hint != "" {
		logger.Warn(hint)
	}

	// Close any orphaned sessions from previous runs (e.g., process was killed)
	if closed, err := db.CloseOrphanedSessions(); err != nil {
		logger.Warn("Failed to close orphaned sessions", "error", err)
	} else if closed > 0 {
		logger.Info("Closed orphaned sessions", "count", closed)
	}

	// Migrate existing sessions to usage-based detection (runs once)
	if err := db.MigrateSessionsToUsageBased(cfg.SessionIdleTimeout); err != nil {
		logger.Error("Session migration failed", "error", err)
	}

	// Run cycle migration to fix historical cycles with incorrect durations (runs once)
	if results, err := db.RunCycleMigrationIfNeeded(logger); err != nil {
		logger.Error("Cycle migration failed", "error", err)
	} else if len(results) > 0 {
		for _, r := range results {
			logger.Info("Cycle migration result",
				"provider", r.Provider,
				"quotaType", r.QuotaType,
				"cyclesFixed", r.CyclesFixed,
				"cyclesCreated", r.CyclesCreated,
				"snapshotsUsed", r.SnapshotsUsed,
			)
		}
	}

	if cfg.AnthropicAutoToken {
		logger.Info("Auto-detected Anthropic token from Claude Code credentials")
	}
	if cfg.CodexAutoToken {
		if cfg.CodexAutoSource == "opencode" {
			logger.Info("Auto-detected ChatGPT token from OpenCode credentials")
		} else {
			logger.Info("Auto-detected Codex token from Codex credentials")
		}
	}

	// Apply provider_settings from DB (UI-configured keys/regions override .env)
	if db != nil {
		web.ApplyProviderSettingsFromDB(db, cfg, logger)
	}

	// Create API clients based on configured providers
	var syntheticClient *api.Client
	var zaiClient *api.ZaiClient

	if cfg.HasProvider("synthetic") {
		syntheticClient = api.NewClient(cfg.SyntheticAPIKey, logger)
		logger.Info("Synthetic API client configured")
	}

	if cfg.HasProvider("zai") {
		zaiBaseURL := cfg.ZaiBaseURL + "/monitor/usage/quota/limit"
		zaiClient = api.NewZaiClient(cfg.ZaiAPIKey, logger, api.WithZaiBaseURL(zaiBaseURL))
		logger.Info("Z.ai API client configured", "base_url", cfg.ZaiBaseURL, "region", cfg.ZaiRegion)
	}

	var anthropicClient *api.AnthropicClient
	if cfg.AnthropicToken != "" {
		anthropicClient = api.NewAnthropicClient(cfg.AnthropicToken, logger)
		logger.Info("Anthropic API client configured")
	}

	var copilotClient *api.CopilotClient
	if cfg.HasProvider("copilot") {
		copilotClient = api.NewCopilotClient(cfg.CopilotToken, logger)
		logger.Info("Copilot API client configured")
	}

	var codexClient *api.CodexClient
	if cfg.CodexToken != "" {
		codexCreds := api.DetectCodexCredentials(logger)
		codexClient = api.NewCodexClient(cfg.CodexToken, logger)
		if codexCreds != nil && codexCreds.AccountID != "" {
			codexClient.SetAccountID(codexCreds.AccountID)
		}
		logger.Info("Codex API client configured")
	}

	var antigravityClient *api.AntigravityClient
	if cfg.HasProvider("antigravity") {
		if cfg.AntigravityBaseURL != "" {
			// Manual configuration (Docker mode)
			conn := &api.AntigravityConnection{
				BaseURL:   cfg.AntigravityBaseURL,
				CSRFToken: cfg.AntigravityCSRFToken,
				Protocol:  "https",
			}
			antigravityClient = api.NewAntigravityClient(logger, api.WithAntigravityConnection(conn))
			logger.Info("Antigravity API client configured (manual)", "baseURL", cfg.AntigravityBaseURL)
		} else {
			// Auto-detection mode
			antigravityClient = api.NewAntigravityClient(logger)
			logger.Info("Antigravity API client configured (auto-detect)")
		}
	}

	// Note: MiniMax clients are now created per-account by MiniMaxAgentManager.
	// The legacy MINIMAX_API_KEY is seeded into the default provider account at startup.

	var openrouterClient *api.OpenRouterClient
	if cfg.HasProvider("openrouter") {
		openrouterClient = api.NewOpenRouterClient(cfg.OpenRouterAPIKey, logger)
		logger.Info("OpenRouter API client configured")
	}

	var moonshotClient *api.MoonshotClient
	if cfg.HasProvider("moonshot") {
		var moonshotOpts []api.MoonshotOption
		if cfg.MoonshotBaseURL != "" {
			moonshotOpts = append(moonshotOpts, api.WithMoonshotBaseURL(strings.TrimRight(cfg.MoonshotBaseURL, "/")))
		}
		moonshotClient = api.NewMoonshotClient(cfg.MoonshotAPIKey, logger, moonshotOpts...)
		logger.Info("Moonshot API client configured", "base_url_override", cfg.MoonshotBaseURL != "")
	}

	var deepseekClient *api.DeepSeekClient
	if cfg.HasProvider("deepseek") {
		var deepseekOpts []api.DeepSeekOption
		if cfg.DeepSeekBaseURL != "" {
			deepseekOpts = append(deepseekOpts, api.WithDeepSeekBaseURL(strings.TrimRight(cfg.DeepSeekBaseURL, "/")))
		}
		deepseekClient = api.NewDeepSeekClient(cfg.DeepSeekAPIKey, logger, deepseekOpts...)
		logger.Info("DeepSeek API client configured", "base_url_override", cfg.DeepSeekBaseURL != "")
	}

	// Gemini provider - env vars or auto-detect from ~/.gemini/oauth_creds.json
	var geminiClient *api.GeminiClient
	var geminiCreds *api.GeminiCredentials
	if os.Getenv("GEMINI_ENABLED") != "false" {
		geminiCreds = api.DetectGeminiCredentials(logger, db)
		if geminiCreds != nil {
			cfg.GeminiEnabled = true
			cfg.GeminiAutoToken = true
			token := geminiCreds.AccessToken
			// If only refresh token available (no access token), agent will refresh on first poll
			if token == "" && geminiCreds.RefreshToken != "" {
				token = "pending-refresh"
			}
			if token != "" {
				geminiClient = api.NewGeminiClient(token, logger)
				source := "auto-detected"
				if os.Getenv("GEMINI_REFRESH_TOKEN") != "" || os.Getenv("GEMINI_ACCESS_TOKEN") != "" {
					source = "environment variables"
				}
				logger.Info("Gemini API client configured", "source", source)
			}
		}
	}

	var cursorClient *api.CursorClient
	if cfg.HasProvider("cursor") {
		cursorClient = api.NewCursorClient(cfg.CursorToken, logger)
		logger.Info("Cursor API client configured")
	}

	var grokClient *api.GrokClient
	if cfg.HasProvider("grok") {
		grokClient = api.NewGrokClient(cfg.GrokToken, logger)
		logger.Info("Grok API client configured")
	}

	var museClient *api.MuseClient
	if cfg.HasProvider("muse") && strings.TrimSpace(cfg.MuseAPIKey) == "" {
		// MUSE_ENABLED alone is enough for HasProvider, and the setup wizard
		// writes it whenever the user picks auto-detect. If preflight
		// detection then found nothing (no keychain item, or the approval
		// dialog timed out), polling with an empty key would log an error
		// every interval forever and still show an empty tab.
		logger.Warn("Muse enabled but no API key resolved; skipping Muse polling (run `muse login` or set META_API_KEY)")
	} else if cfg.HasProvider("muse") {
		museModel := cfg.MuseModel
		if museModel == "" {
			museModel = api.ResolveMuseModel()
		}
		museOpts := []api.MuseClientOption{}
		if cfg.MuseBaseURL != "" {
			museOpts = append(museOpts, api.WithMuseBaseURL(cfg.MuseBaseURL))
		}
		museClient = api.NewMuseClient(cfg.MuseAPIKey, museModel, logger, museOpts...)
		logger.Info("Muse API client configured", "auto_token", cfg.MuseAutoToken, "model", museModel,
			"base_url_override", cfg.MuseBaseURL != "")
	}

	var commandCodeClient *api.CommandCodeClient
	if cfg.HasProvider("commandcode") && strings.TrimSpace(cfg.CommandCodeAPIKey) == "" {
		// COMMANDCODE_ENABLED=true alone is enough for HasProvider. Polling
		// with an empty key would log a 401 every interval forever, so the
		// client is skipped and the tab shows nothing until a key resolves.
		logger.Warn("Command Code enabled but no API key resolved; skipping polling (set COMMAND_CODE_API_KEY or log in with the cmd CLI binary)")
	} else if cfg.HasProvider("commandcode") {
		commandCodeOpts := []api.CommandCodeClientOption{}
		if cfg.CommandCodeBaseURL != "" {
			commandCodeOpts = append(commandCodeOpts, api.WithCommandCodeBaseURL(cfg.CommandCodeBaseURL))
		}
		commandCodeClient = api.NewCommandCodeClient(cfg.CommandCodeAPIKey, logger, commandCodeOpts...)
		logger.Info("Command Code API client configured",
			"auto_token", cfg.CommandCodeAutoToken,
			"base_url_override", cfg.CommandCodeBaseURL != "")
	}

	var kimiClient *api.KimiClient
	if cfg.HasProvider("kimi") {
		// Auto-detected OAuth access tokens expire quickly (~15m). Never freeze
		// them as a static client token — that skips disk re-read + refresh and
		// produces permanent 401s after the first expiry (kimi-code store only).
		// Only explicit KIMI_TOKEN / KIMI_CODE_TOKEN (Docker/CI) use staticToken.
		kimiToken := ""
		if !cfg.KimiAutoToken {
			kimiToken = cfg.KimiToken
		}
		kimiClient = api.NewKimiClient(kimiToken, logger)
		logger.Info("Kimi Code API client configured",
			"auto_token", cfg.KimiAutoToken,
			"static_token", kimiToken != "",
		)
	}

	// Create components
	tr := tracker.New(db, logger)

	// Create agents with usage-based session managers
	idleTimeout := cfg.SessionIdleTimeout

	var ag *agent.Agent
	if syntheticClient != nil {
		sm := agent.NewSessionManager(db, "synthetic", idleTimeout, logger)
		ag = agent.New(syntheticClient, db, tr, cfg.PollInterval, logger, sm)
	}

	// Create Z.ai tracker
	var zaiTr *tracker.ZaiTracker
	if cfg.HasProvider("zai") {
		zaiTr = tracker.NewZaiTracker(db, logger)
	}

	var zaiAg *agent.ZaiAgent
	if zaiClient != nil {
		zaiSm := agent.NewSessionManager(db, "zai", idleTimeout, logger)
		zaiAg = agent.NewZaiAgent(zaiClient, db, zaiTr, cfg.PollInterval, logger, zaiSm)
	}

	// Create Anthropic tracker
	var anthropicTr *tracker.AnthropicTracker
	if cfg.HasProvider("anthropic") {
		anthropicTr = tracker.NewAnthropicTracker(db, logger)
	}

	var anthropicAg *agent.AnthropicAgent
	var anthropicLogins *agent.AnthropicAccountPoller
	if anthropicClient != nil {
		// Load provider settings from DB (overrides .env)
		if db != nil {
			if provJSON, _ := db.GetSetting("provider_settings"); provJSON != "" {
				var provSettings map[string]map[string]interface{}
				if json.Unmarshal([]byte(provJSON), &provSettings) == nil {
					if anthSettings, ok := provSettings["anthropic"]; ok {
						if src, ok := anthSettings["source"].(string); ok && src != "" {
							cfg.AnthropicSource = src
						}
					}
				}
			}
		}

		// ANTHROPIC_SOURCE controls how onWatch gets Anthropic usage data:
		//   "auto"       - statusline when fresh, API polling as fallback (default)
		//   "statusline" - statusline only, no API polling
		//   "api"        - API polling only, no statusline
		anthropicSource := cfg.AnthropicSource
		logger.Info("Anthropic data source configured", "source", anthropicSource)

		// Claude logins in other config dirs (ANTHROPIC_CONFIG_DIRS) get the
		// statusline hook too, so their sessions report like ~/.claude's.
		anthropicConfigDirs := agent.ValidAnthropicConfigDirs(cfg.AnthropicConfigDirs, logger)

		// Set up statusline bridge for "auto" and "statusline" modes
		if anthropicSource == "auto" || anthropicSource == "statusline" {
			agent.SetStatuslineBridgeConfigDirs(anthropicConfigDirs)
			agent.SetupStatuslineBridge(logger)
		} else if len(anthropicConfigDirs) > 0 {
			logger.Warn("ANTHROPIC_CONFIG_DIRS needs ANTHROPIC_SOURCE=auto or statusline; ignored in api mode")
		}

		anthropicSm := agent.NewSessionManager(db, "anthropic", idleTimeout, logger)
		anthropicAg = agent.NewAnthropicAgent(anthropicClient, db, anthropicTr, cfg.PollInterval, logger, anthropicSm)

		// Enable API polling for "auto" and "api" modes
		if anthropicSource == "auto" || anthropicSource == "api" {
			anthropicAg.SetTokenRefresh(func() string {
				return api.DetectAnthropicToken(logger)
			})
			anthropicAg.SetCredentialsRefresh(func() *api.AnthropicCredentials {
				return api.DetectAnthropicCredentials(logger)
			})
		}

		// In "api" mode the router only notices a /login switch in ~/.claude,
		// so each account keeps its own history. That needs the token to be
		// ~/.claude's own, so an explicit ANTHROPIC_TOKEN skips it.
		if anthropicSource == "api" && cfg.AnthropicAutoToken {
			anthropicAg.SetAccountRouter(agent.NewAnthropicAccountRouter(db, logger))
		}

		// Enable statusline bridge for "auto" and "statusline" modes
		if anthropicSource == "auto" || anthropicSource == "statusline" {
			anthropicAg.EnableStatuslineBridge()
			// Every Claude login's sessions write the statusline; keep each
			// login's samples on its own account (read-only for non-default).
			anthropicRouter := agent.NewAnthropicAccountRouter(db, logger)
			// An explicit ANTHROPIC_TOKEN polled through the API is that
			// token's account whoever is signed in to ~/.claude; statusline
			// data is always ~/.claude's own login.
			anthropicRouter.SetFollowDefaultLogin(cfg.AnthropicAutoToken || anthropicSource == "statusline")
			anthropicAg.SetAccountRouter(anthropicRouter)
			agent.RegisterAnthropicConfigDirs(anthropicRouter, anthropicConfigDirs, logger)
			// Quotas only the usage API reports (Weekly Fable on Max) need
			// API polls for those logins too. Their tokens are only read,
			// never refreshed or written; "statusline" mode makes no API
			// calls at all, so this runs in "auto" only.
			if anthropicSource == "auto" {
				loginClient := api.NewAnthropicClient("", logger)
				anthropicLogins = agent.NewAnthropicAccountPoller(anthropicRouter, logger,
					api.ReadAnthropicConfigDirCredentials,
					func(ctx context.Context, token string) (*api.AnthropicQuotaResponse, error) {
						loginClient.SetToken(token)
						return loginClient.FetchQuotas(ctx)
					})
			}
			// In "statusline" mode, disable hybrid API polling since no API
			// credentials are configured. Hybrid only works in "auto" mode.
			// SetAPIPollingDisabled(true) also blocks the stale-statusline
			// fallback so "statusline only" never hits the usage API (issue #82
			// follow-up: headless usage leaves the statusline file stale).
			if anthropicSource == "statusline" {
				anthropicAg.SetAPIPollCycleInterval(0)
				anthropicAg.SetAPIPollingDisabled(true)
			}
			// Apply DB-configured cycle interval (overrides default 10)
			if db != nil {
				if provJSON, _ := db.GetSetting("provider_settings"); provJSON != "" {
					var provSettings map[string]map[string]interface{}
					if json.Unmarshal([]byte(provJSON), &provSettings) == nil {
						if anthSettings, ok := provSettings["anthropic"]; ok {
							if interval, ok := anthSettings["api_poll_cycle_interval"].(float64); ok && int(interval) > 0 {
								anthropicAg.SetAPIPollCycleInterval(int(interval))
							}
							if sm, ok := anthSettings["staleness_minutes"].(float64); ok && sm > 0 {
								anthropicAg.SetStatuslineStaleness(time.Duration(sm) * time.Minute)
							}
							if cc, ok := anthSettings["cc_detection"].(string); ok {
								anthropicAg.SetCCDetectionEnabled(cc != "off")
							}
						}
					}
				}
			}
		}
	}

	// One agent per Anthropic profile account, each with its own client,
	// tracker and credentials file. A profile holding a token of a Claude
	// login on this machine, or the same tokens as another profile, is
	// skipped: refreshing it would sign that login out or break the other.
	// The same check runs again before every refresh, since an overlap can
	// appear after startup. Local credentials are only read here.
	localAnthropicTokens := func() []string {
		toks := []string{cfg.AnthropicToken}
		if c := api.DetectAnthropicCredentials(logger); c != nil {
			toks = append(toks, c.AccessToken, c.RefreshToken)
		}
		if dirs, err := db.AnthropicConfigDirs(); err == nil {
			for _, dir := range dirs {
				if c, err := api.ReadAnthropicConfigDirCredentials(dir); err == nil && c != nil {
					toks = append(toks, c.AccessToken, c.RefreshToken)
				}
			}
		}
		return toks
	}
	if len(anthropicProfiles) > 0 {
		anthropicProfiles = agent.SkipLocalLoginProfiles(anthropicProfiles, localAnthropicTokens(), logger)
		anthropicProfiles = agent.DropDuplicateAnthropicProfiles(anthropicProfiles, logger)
	}
	var anthropicProfileAgs []*agent.AnthropicAgent
	var anthropicProfileTrs []*tracker.AnthropicTracker
	for _, prof := range anthropicProfiles {
		profAg, profTr, err := agent.NewAnthropicProfileAgent(prof, db, cfg.PollInterval, logger)
		if err != nil {
			logger.Error("Failed to set up Anthropic profile account", "account", prof.Name, "error", err)
			continue
		}
		profAg.SetRefreshGuard(agent.AnthropicProfileRefreshGuard(prof, anthropicProfiles, localAnthropicTokens, logger))
		anthropicProfileAgs = append(anthropicProfileAgs, profAg)
		anthropicProfileTrs = append(anthropicProfileTrs, profTr)
		logger.Info("Anthropic profile account configured", "account", prof.Name, "account_id", profAg.AccountID())
	}
	if cfg.AnthropicHasAccounts && len(anthropicProfileAgs) == 0 {
		cfg.WithWrite(func() { cfg.AnthropicHasAccounts = false })
	}

	// Create Copilot tracker
	var copilotTr *tracker.CopilotTracker
	if cfg.HasProvider("copilot") {
		copilotTr = tracker.NewCopilotTracker(db, logger)
	}

	var copilotAg *agent.CopilotAgent
	if copilotClient != nil {
		copilotSm := agent.NewSessionManager(db, "copilot", idleTimeout, logger)
		copilotAg = agent.NewCopilotAgent(copilotClient, db, copilotTr, cfg.PollInterval, logger, copilotSm)
	}

	// Create Codex tracker
	var codexTr *tracker.CodexTracker
	if cfg.HasProvider("codex") {
		codexTr = tracker.NewCodexTracker(db, logger)
	}

	// Create Codex agent manager for multi-account support
	var codexMgr *agent.CodexAgentManager
	if cfg.HasProvider("codex") {
		codexMgr = agent.NewCodexAgentManager(db, codexTr, cfg.PollInterval, logger)
		codexMgr.SetProfilesDir(codexProfilesDirWithDataDir(filepath.Dir(cfg.DBPath)))
		// Override profiles dir from DB if configured via UI
		if db != nil {
			if provJSON, _ := db.GetSetting("provider_settings"); provJSON != "" {
				var provSettings map[string]map[string]interface{}
				if json.Unmarshal([]byte(provJSON), &provSettings) == nil {
					if s := provSettings["codex"]; s != nil {
						if dir, _ := s["profiles_dir"].(string); dir != "" {
							codexMgr.SetProfilesDir(dir)
							logger.Info("Codex profiles directory overridden from UI", "dir", dir)
						}
					}
				}
			}
		}
	}

	// Create Antigravity tracker
	var antigravityTr *tracker.AntigravityTracker
	if cfg.HasProvider("antigravity") {
		antigravityTr = tracker.NewAntigravityTracker(db, logger)
	}

	var minimaxTr *tracker.MiniMaxTracker
	if cfg.HasProvider("minimax") {
		minimaxTr = tracker.NewMiniMaxTracker(db, logger)
	}

	// Alibaba accounts can live only in the database (added from the dashboard),
	// so start the tracker and manager for those too. Marking the provider
	// enabled makes the dashboard, menubar and API list it.
	if !cfg.HasProvider("alibaba") && !cfg.AlibabaDisabled && hasAlibabaAccounts(db) {
		cfg.WithWrite(func() { cfg.AlibabaEnabled = true })
	}
	var alibabaTr *tracker.AlibabaTracker
	if cfg.HasProvider("alibaba") {
		alibabaTr = tracker.NewAlibabaTracker(db, logger)
	}

	var openrouterTr *tracker.OpenRouterTracker
	if cfg.HasProvider("openrouter") {
		openrouterTr = tracker.NewOpenRouterTracker(db, logger)
	}

	var moonshotTr *tracker.MoonshotTracker
	if cfg.HasProvider("moonshot") {
		moonshotTr = tracker.NewMoonshotTracker(db, logger)
	}

	var deepseekTr *tracker.DeepSeekTracker
	if cfg.HasProvider("deepseek") {
		deepseekTr = tracker.NewDeepSeekTracker(db, logger)
	}

	var geminiTr *tracker.GeminiTracker
	if cfg.HasProvider("gemini") {
		geminiTr = tracker.NewGeminiTracker(db, logger)
	}

	var cursorTr *tracker.CursorTracker
	if cfg.HasProvider("cursor") {
		cursorTr = tracker.NewCursorTracker(db, logger)
	}

	var grokTr *tracker.GrokTracker
	if cfg.HasProvider("grok") {
		grokTr = tracker.NewGrokTracker(db, logger)
	}

	var kimiTr *tracker.KimiTracker
	if cfg.HasProvider("kimi") {
		kimiTr = tracker.NewKimiTracker(db, logger)
	}
	// Always constructed: OpenCode can be enabled at runtime from Settings, so
	// the tracker and its agent factory must exist even when no key is set at
	// startup.
	opencodeTr := tracker.NewOpenCodeTracker(db, logger)
	var ollamaTr *tracker.OllamaTracker
	if cfg.HasProvider("ollama") {
		ollamaTr = tracker.NewOllamaTracker(db, logger)
	}
	var museTr *tracker.MuseTracker
	if cfg.HasProvider("muse") {
		museTr = tracker.NewMuseTracker(db, logger)
	}
	var commandCodeTr *tracker.CommandCodeTracker
	if cfg.HasProvider("commandcode") {
		commandCodeTr = tracker.NewCommandCodeTracker(db, logger)
	}

	var antigravityAg *agent.AntigravityAgent
	if antigravityClient != nil {
		antigravitySm := agent.NewSessionManager(db, "antigravity", idleTimeout, logger)
		antigravityAg = agent.NewAntigravityAgent(antigravityClient, db, antigravityTr, cfg.PollInterval, logger, antigravitySm)
	}

	// Create MiniMax agent manager for multi-account support.
	// If a legacy MINIMAX_API_KEY is configured, seed the default account metadata.
	var minimaxMgr *agent.MiniMaxAgentManager
	if cfg.HasProvider("minimax") || minimaxTr != nil {
		minimaxMgr = agent.NewMiniMaxAgentManager(db, minimaxTr, cfg.PollInterval, logger)
		minimaxMgr.SetRegion(cfg.MiniMaxRegion)
		// Seed the default account with the legacy API key if it has no metadata yet
		if cfg.MiniMaxAPIKey != "" {
			if accounts, err := db.QueryActiveProviderAccounts("minimax"); err == nil {
				for _, acc := range accounts {
					if acc.Name == "default" && (acc.Metadata == "" || acc.Metadata == "{}") {
						meta := fmt.Sprintf(`{"api_key":%q,"region":%q}`, cfg.MiniMaxAPIKey, cfg.MiniMaxRegion)
						db.UpdateProviderAccountMetadata(acc.ID, meta)
						logger.Info("Seeded default MiniMax account with legacy API key", "id", acc.ID)
						break
					}
				}
			}
		}
	}

	// Create Alibaba agent manager for multi-account support. Cookies from
	// ALIBABA_COOKIES / ALIBABA_COOKIES_FILE seed the default account.
	var alibabaMgr *agent.AlibabaAgentManager
	if cfg.HasProvider("alibaba") || alibabaTr != nil {
		alibabaMgr = agent.NewAlibabaAgentManager(db, alibabaTr, cfg.PollInterval, logger)
		alibabaMgr.SetRegion(cfg.AlibabaRegion)
		seedAlibabaDefaultAccount(db, cfg, logger)
	}

	var openrouterAg *agent.OpenRouterAgent
	if openrouterClient != nil {
		openrouterSm := agent.NewSessionManager(db, "openrouter", idleTimeout, logger)
		openrouterAg = agent.NewOpenRouterAgent(openrouterClient, db, openrouterTr, cfg.PollInterval, logger, openrouterSm)
	}

	var moonshotAg *agent.MoonshotAgent
	if moonshotClient != nil {
		moonshotSm := agent.NewSessionManager(db, "moonshot", idleTimeout, logger)
		moonshotAg = agent.NewMoonshotAgent(moonshotClient, db, moonshotTr, cfg.PollInterval, logger, moonshotSm)
	}

	var deepseekAg *agent.DeepSeekAgent
	if deepseekClient != nil {
		deepseekSm := agent.NewSessionManager(db, "deepseek", idleTimeout, logger)
		deepseekAg = agent.NewDeepSeekAgent(deepseekClient, db, deepseekTr, cfg.PollInterval, logger, deepseekSm)
	}

	var geminiAg *agent.GeminiAgent
	if geminiClient != nil {
		geminiSm := agent.NewSessionManager(db, "gemini", idleTimeout, logger)
		geminiAg = agent.NewGeminiAgent(geminiClient, db, geminiTr, cfg.PollInterval, logger, geminiSm)
		geminiAg.SetCredentialsRefresh(func() *api.GeminiCredentials {
			return api.DetectGeminiCredentials(logger, db)
		})
		geminiAg.SetClientCredentials(api.DetectGeminiClientCredentials())
	}

	var cursorAg *agent.CursorAgent
	if cursorClient != nil {
		cursorSm := agent.NewSessionManager(db, "cursor", idleTimeout, logger)
		cursorAg = agent.NewCursorAgent(cursorClient, db, cursorTr, cfg.PollInterval, logger, cursorSm)
		cursorAg.SetTokenRefresh(func() string {
			return api.DetectCursorToken(logger)
		})
		cursorAg.SetCredentialsRefresh(func() *api.CursorCredentials {
			return api.DetectCursorCredentials(logger)
		})
		cursorAg.SetTokenSave(func(accessToken, refreshToken, source, previousRefreshToken string) error {
			return api.WriteCursorCredentials(accessToken, refreshToken, source, previousRefreshToken)
		})
	}

	var grokAg *agent.GrokAgent
	if grokClient != nil {
		grokSm := agent.NewSessionManager(db, "grok", idleTimeout, logger)
		grokAg = agent.NewGrokAgent(grokClient, db, grokTr, cfg.PollInterval, logger, grokSm)
	}

	var kimiAg *agent.KimiAgent
	if kimiClient != nil {
		kimiSm := agent.NewSessionManager(db, "kimi", idleTimeout, logger)
		kimiAg = agent.NewKimiAgent(kimiClient, db, kimiTr, cfg.PollInterval, logger, kimiSm)
	}
	var ollamaAg *agent.OllamaAgent
	if cfg.HasProvider("ollama") {
		ollamaClient := api.NewOllamaClient(cfg.OllamaAPIKey, logger, api.WithOllamaMonthlyLimit(cfg.OllamaMonthlyLimit), api.WithOllamaResetDay(cfg.OllamaResetDay))
		ollamaSm := agent.NewSessionManager(db, "ollama", idleTimeout, logger)
		ollamaAg = agent.NewOllamaAgent(ollamaClient, db, ollamaTr, cfg, cfg.PollInterval, logger, ollamaSm)
		logger.Info("Ollama API client configured")
	}
	var museAg *agent.MuseAgent
	if museClient != nil {
		museSm := agent.NewSessionManager(db, "muse", idleTimeout, logger)
		museAg = agent.NewMuseAgent(museClient, db, museTr, cfg.PollInterval, logger, museSm)
	}
	var commandCodeAg *agent.CommandCodeAgent
	if commandCodeClient != nil {
		commandCodeSm := agent.NewSessionManager(db, "commandcode", idleTimeout, logger)
		commandCodeAg = agent.NewCommandCodeAgent(commandCodeClient, db, commandCodeTr, cfg.PollInterval, logger, commandCodeSm)
	}

	var apiIntegrationsAg *agent.APIIntegrationsIngestAgent
	if cfg.APIIntegrationsEnabled {
		apiIntegrationsAg = agent.NewAPIIntegrationsIngestAgent(db, cfg.APIIntegrationsDir, cfg.APIIntegrationsRetention, logger)
	}

	// Create notification engine
	notifier := notify.New(db, logger)
	notifier.SetEncryptionKey(deriveEncryptionKey(cfg.AdminPassHash))
	notifier.SetLegacyEncryptionKey(deriveLegacyEncryptionKey(cfg.AdminPassHash))
	notifier.Reload()
	notifier.ConfigureSMTP()
	notifier.ConfigurePush()
	notifier.ConfigureWebhook()

	// Wire notifier to agents
	if ag != nil {
		ag.SetNotifier(notifier)
	}
	if zaiAg != nil {
		zaiAg.SetNotifier(notifier)
	}
	if anthropicAg != nil {
		anthropicAg.SetNotifier(notifier)
	}
	if anthropicLogins != nil {
		anthropicLogins.SetNotifier(notifier)
	}
	for _, profAg := range anthropicProfileAgs {
		profAg.SetNotifier(notifier)
	}
	if copilotAg != nil {
		copilotAg.SetNotifier(notifier)
	}
	if codexMgr != nil {
		codexMgr.SetNotifier(notifier)
	}
	if antigravityAg != nil {
		antigravityAg.SetNotifier(notifier)
	}
	if minimaxMgr != nil {
		minimaxMgr.SetNotifier(notifier)
	}
	if alibabaMgr != nil {
		alibabaMgr.SetNotifier(notifier)
	}
	if openrouterAg != nil {
		openrouterAg.SetNotifier(notifier)
	}
	if moonshotAg != nil {
		moonshotAg.SetNotifier(notifier)
	}
	if deepseekAg != nil {
		deepseekAg.SetNotifier(notifier)
	}
	if geminiAg != nil {
		geminiAg.SetNotifier(notifier)
	}
	if cursorAg != nil {
		cursorAg.SetNotifier(notifier)
	}
	if grokAg != nil {
		grokAg.SetNotifier(notifier)
	}
	if kimiAg != nil {
		kimiAg.SetNotifier(notifier)
	}
	if ollamaAg != nil {
		ollamaAg.SetNotifier(notifier)
	}
	if museAg != nil {
		museAg.SetNotifier(notifier)
	}
	if commandCodeAg != nil {
		commandCodeAg.SetNotifier(notifier)
	}

	// Wire polling checks - agents skip poll when telemetry disabled
	isPollingEnabled := func(providerKey string) bool {
		v, err := db.GetSetting("provider_visibility")
		if err != nil || v == "" {
			return true // default: polling enabled
		}
		var vis map[string]map[string]bool
		if json.Unmarshal([]byte(v), &vis) != nil {
			return true
		}
		if pv, ok := vis[providerKey]; ok {
			if polling, exists := pv["polling"]; exists {
				return polling
			}
		}
		return true
	}
	if ag != nil {
		ag.SetPollingCheck(func() bool { return isPollingEnabled("synthetic") })
	}
	if zaiAg != nil {
		zaiAg.SetPollingCheck(func() bool { return isPollingEnabled("zai") })
	}
	if anthropicAg != nil {
		anthropicAg.SetPollingCheck(func() bool { return isPollingEnabled("anthropic") })
		if anthropicLogins != nil {
			anthropicLogins.SetPollingCheck(func() bool { return isPollingEnabled("anthropic") })
		}
		// Auto quota-starter (Beta, issue #162): read fresh from provider_settings
		// each poll so the dashboard toggle needs no restart; falls back to
		// ANTHROPIC_AUTO_START_5H.
		anthropicAg.SetAutoStartCheck(anthropicAutoStartCheck(cfg, db))
	}
	for _, profAg := range anthropicProfileAgs {
		profAg.SetPollingCheck(func() bool { return isPollingEnabled("anthropic") })
	}
	if copilotAg != nil {
		copilotAg.SetPollingCheck(func() bool { return isPollingEnabled("copilot") })
	}
	if codexMgr != nil {
		codexMgr.SetPollingCheck(func() bool { return isPollingEnabled("codex") })
		// Per-account polling check for Codex multi-account support
		// Uses flat keys like "codex:1", "codex:2" for per-account settings
		codexMgr.SetAccountPollingCheck(func(accountID int64) bool {
			v, err := db.GetSetting("provider_visibility")
			if err != nil || v == "" {
				return true // default: polling enabled
			}
			var vis map[string]interface{}
			if json.Unmarshal([]byte(v), &vis) != nil {
				return true
			}
			// Check for per-account key first (e.g., "codex:1")
			accountKey := fmt.Sprintf("codex:%d", accountID)
			if accountVis, ok := vis[accountKey].(map[string]interface{}); ok {
				if polling, exists := accountVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			// Fallback to global codex setting
			if codexVis, ok := vis["codex"].(map[string]interface{}); ok {
				if polling, exists := codexVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			return true
		})
		// Auto quota-starter (Beta): enablement is read fresh from provider_settings
		// each poll, so a dashboard toggle takes effect without a daemon restart.
		// Falls back to the env defaults. The agent fires when it observes a window
		// in the unstarted state (reset countdown pinned at ~the full window).
		codexMgr.SetAutoStartCheck(codexAutoStartCheck(cfg, db))
	}
	if antigravityAg != nil {
		antigravityAg.SetPollingCheck(func() bool { return isPollingEnabled("antigravity") })
		// Source preference is read fresh each poll so a settings-UI change
		// (ide/cli/both) takes effect without a daemon restart.
		antigravityAg.SetSourceCheck(func() string {
			v, err := db.GetSetting("provider_settings")
			if err == nil && v != "" {
				var ps map[string]map[string]interface{}
				if json.Unmarshal([]byte(v), &ps) == nil {
					if ag, ok := ps["antigravity"]; ok {
						if src, ok := ag["source"].(string); ok && src != "" {
							return src
						}
					}
				}
			}
			return cfg.AntigravitySource
		})
	}
	if minimaxMgr != nil {
		minimaxMgr.SetPollingCheck(func() bool { return isPollingEnabled("minimax") })
		minimaxMgr.SetAccountPollingCheck(func(accountID int64) bool {
			v, err := db.GetSetting("provider_visibility")
			if err != nil || v == "" {
				return true
			}
			var vis map[string]interface{}
			if json.Unmarshal([]byte(v), &vis) != nil {
				return true
			}
			accountKey := fmt.Sprintf("minimax:%d", accountID)
			if accountVis, ok := vis[accountKey].(map[string]interface{}); ok {
				if polling, exists := accountVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			if minimaxVis, ok := vis["minimax"].(map[string]interface{}); ok {
				if polling, exists := minimaxVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			return true
		})
	}
	if alibabaMgr != nil {
		alibabaMgr.SetPollingCheck(func() bool { return isPollingEnabled("alibaba") })
		alibabaMgr.SetAccountPollingCheck(func(accountID int64) bool {
			v, err := db.GetSetting("provider_visibility")
			if err != nil || v == "" {
				return true
			}
			var vis map[string]interface{}
			if json.Unmarshal([]byte(v), &vis) != nil {
				return true
			}
			accountKey := fmt.Sprintf("alibaba:%d", accountID)
			if accountVis, ok := vis[accountKey].(map[string]interface{}); ok {
				if polling, exists := accountVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			if alibabaVis, ok := vis["alibaba"].(map[string]interface{}); ok {
				if polling, exists := alibabaVis["polling"]; exists {
					if p, ok := polling.(bool); ok {
						return p
					}
				}
			}
			return true
		})
	}
	if openrouterAg != nil {
		openrouterAg.SetPollingCheck(func() bool { return isPollingEnabled("openrouter") })
	}
	if moonshotAg != nil {
		moonshotAg.SetPollingCheck(func() bool { return isPollingEnabled("moonshot") })
	}
	if deepseekAg != nil {
		deepseekAg.SetPollingCheck(func() bool { return isPollingEnabled("deepseek") })
	}
	if geminiAg != nil {
		geminiAg.SetPollingCheck(func() bool { return isPollingEnabled("gemini") })
	}
	if cursorAg != nil {
		cursorAg.SetPollingCheck(func() bool { return isPollingEnabled("cursor") })
	}
	if grokAg != nil {
		grokAg.SetPollingCheck(func() bool { return isPollingEnabled("grok") })
	}
	if kimiAg != nil {
		kimiAg.SetPollingCheck(func() bool { return isPollingEnabled("kimi") })
	}
	if ollamaAg != nil {
		ollamaAg.SetPollingCheck(func() bool { return isPollingEnabled("ollama") })
	}
	if museAg != nil {
		museAg.SetPollingCheck(func() bool { return isPollingEnabled("muse") })
	}
	if commandCodeAg != nil {
		commandCodeAg.SetPollingCheck(func() bool { return isPollingEnabled("commandcode") })
	}

	// Wire reset callbacks to trackers
	tr.SetOnReset(func(quotaName string) {
		notifier.Check(notify.QuotaStatus{Provider: "synthetic", QuotaKey: quotaName, ResetOccurred: true})
	})
	if zaiTr != nil {
		zaiTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "zai", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if anthropicTr != nil {
		anthropicTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "anthropic", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	for i, profTr := range anthropicProfileTrs {
		accountKey := fmt.Sprint(anthropicProfileAgs[i].AccountID())
		label := anthropicProfileAgs[i].AccountLabel()
		profTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "anthropic", QuotaKey: quotaName, AccountID: accountKey, AccountLabel: label, ResetOccurred: true})
		})
	}
	if copilotTr != nil {
		copilotTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "copilot", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if codexTr != nil {
		codexTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "codex", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if antigravityTr != nil {
		antigravityTr.SetOnReset(func(modelID string) {
			notifier.Check(notify.QuotaStatus{Provider: "antigravity", QuotaKey: modelID, ResetOccurred: true})
		})
	}
	if minimaxTr != nil {
		minimaxTr.SetOnReset(func(modelName string) {
			notifier.Check(notify.QuotaStatus{Provider: "minimax", QuotaKey: modelName, ResetOccurred: true})
		})
	}
	if alibabaTr != nil {
		alibabaTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "alibaba", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if openrouterTr != nil {
		openrouterTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "openrouter", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if moonshotTr != nil {
		moonshotTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "moonshot", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if deepseekTr != nil {
		deepseekTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "deepseek", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if geminiTr != nil {
		geminiTr.SetOnReset(func(modelID string) {
			notifier.Check(notify.QuotaStatus{Provider: "gemini", QuotaKey: modelID, ResetOccurred: true})
		})
	}
	if cursorTr != nil {
		cursorTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "cursor", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if grokTr != nil {
		grokTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "grok", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if kimiTr != nil {
		kimiTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "kimi", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if opencodeTr != nil {
		opencodeTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "opencode", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if ollamaTr != nil {
		ollamaTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "ollama", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if museTr != nil {
		museTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "muse", QuotaKey: quotaName, ResetOccurred: true})
		})
	}
	if commandCodeTr != nil {
		commandCodeTr.SetOnReset(func(quotaName string) {
			notifier.Check(notify.QuotaStatus{Provider: "commandcode", QuotaKey: quotaName, ResetOccurred: true})
		})
	}

	// One in-memory registry of last-poll outcome classes (network, auth,
	// rate_limit, ...) so a stale menubar card can say why. Agents publish to
	// the process-wide instance; the handler reads the same one.
	pollStatus := agent.NewPollStatusRegistry()
	agent.SetPollStatusRegistry(pollStatus)

	handler := web.NewHandler(db, tr, logger, nil, cfg, zaiTr)
	handler.SetPollStatusRegistry(pollStatus)
	handler.SetVersion(version)
	handler.SetNotifier(notifier)
	if anthropicTr != nil {
		handler.SetAnthropicTracker(anthropicTr)
	}
	if copilotTr != nil {
		handler.SetCopilotTracker(copilotTr)
	}
	if codexTr != nil {
		handler.SetCodexTracker(codexTr)
	}
	if antigravityTr != nil {
		handler.SetAntigravityTracker(antigravityTr)
	}
	if minimaxTr != nil {
		handler.SetMiniMaxTracker(minimaxTr)
	}
	if alibabaTr != nil {
		handler.SetAlibabaTracker(alibabaTr)
	}
	if openrouterTr != nil {
		handler.SetOpenRouterTracker(openrouterTr)
	}
	if moonshotTr != nil {
		handler.SetMoonshotTracker(moonshotTr)
	}
	if deepseekTr != nil {
		handler.SetDeepSeekTracker(deepseekTr)
	}
	if geminiTr != nil {
		handler.SetGeminiTracker(geminiTr)
	}
	if cursorTr != nil {
		handler.SetCursorTracker(cursorTr)
	}
	if grokTr != nil {
		handler.SetGrokTracker(grokTr)
	}
	if kimiTr != nil {
		handler.SetKimiTracker(kimiTr)
	}
	if opencodeTr != nil {
		handler.SetOpenCodeTracker(opencodeTr)
	}
	if ollamaTr != nil {
		handler.SetOllamaTracker(ollamaTr)
	}
	if museTr != nil {
		handler.SetMuseTracker(museTr)
	}
	if commandCodeTr != nil {
		handler.SetCommandCodeTracker(commandCodeTr)
	}
	agentMgr := agent.NewAgentManager(logger)
	if ag != nil {
		agentMgr.RegisterFactory("synthetic", func() (agent.AgentRunner, error) { return ag, nil })
	}
	if zaiAg != nil {
		agentMgr.RegisterFactory("zai", func() (agent.AgentRunner, error) { return zaiAg, nil })
	}
	if anthropicAg != nil || len(anthropicProfileAgs) > 0 {
		runner := &agent.AnthropicRunner{Logins: anthropicLogins}
		if anthropicAg != nil {
			runner.Agent = anthropicAg
		}
		for _, profAg := range anthropicProfileAgs {
			runner.Profiles = append(runner.Profiles, profAg)
		}
		agentMgr.RegisterFactory("anthropic", func() (agent.AgentRunner, error) { return runner, nil })
	}
	if copilotAg != nil {
		agentMgr.RegisterFactory("copilot", func() (agent.AgentRunner, error) { return copilotAg, nil })
	}
	if codexMgr != nil {
		agentMgr.RegisterFactory("codex", func() (agent.AgentRunner, error) { return codexMgr, nil })
	}
	if antigravityAg != nil {
		agentMgr.RegisterFactory("antigravity", func() (agent.AgentRunner, error) { return antigravityAg, nil })
	}
	if minimaxMgr != nil {
		agentMgr.RegisterFactory("minimax", func() (agent.AgentRunner, error) { return minimaxMgr, nil })
	}
	if alibabaMgr != nil {
		agentMgr.RegisterFactory("alibaba", func() (agent.AgentRunner, error) { return alibabaMgr, nil })
	}
	if openrouterAg != nil {
		agentMgr.RegisterFactory("openrouter", func() (agent.AgentRunner, error) { return openrouterAg, nil })
	}
	if moonshotAg != nil {
		agentMgr.RegisterFactory("moonshot", func() (agent.AgentRunner, error) { return moonshotAg, nil })
	}
	if deepseekAg != nil {
		agentMgr.RegisterFactory("deepseek", func() (agent.AgentRunner, error) { return deepseekAg, nil })
	}
	if geminiAg != nil {
		agentMgr.RegisterFactory("gemini", func() (agent.AgentRunner, error) { return geminiAg, nil })
	}
	if cursorAg != nil {
		agentMgr.RegisterFactory("cursor", func() (agent.AgentRunner, error) { return cursorAg, nil })
	}
	if grokAg != nil {
		agentMgr.RegisterFactory("grok", func() (agent.AgentRunner, error) { return grokAg, nil })
	}
	if kimiAg != nil {
		agentMgr.RegisterFactory("kimi", func() (agent.AgentRunner, error) { return kimiAg, nil })
	}
	// Mistral and OpenCode are the only providers whose factory builds a FRESH
	// agent and client on every start, so they can be restarted at runtime
	// (a saved key or enable flag takes effect without a daemon restart) and
	// never read the mutable shared config. They are registered unconditionally
	// so a provider first enabled from Settings can be started; every other
	// provider shares one instance built at startup and keeps the old behaviour
	// (changes apply on daemon restart). Mistral's config is copied by value at
	// build time (NewMistralAgent already copies), OpenCode's credentials are
	// snapshotted by NewOpenCodeAgent.
	agentMgr.RegisterFactory("mistral", func() (agent.AgentRunner, error) {
		// Snapshot the shared config under its read lock, so a concurrent
		// settings save cannot mutate it mid-copy (the factory reads several
		// fields, and NewMistralAgent copies the whole struct).
		snapshot := cfg.Snapshot()
		if !snapshot.HasProvider("mistral") {
			return nil, fmt.Errorf("mistral: enable it and set credentials in Settings -> Providers")
		}
		mistralAg := agent.NewMistralAgent(db, &snapshot, logger)
		mistralAg.SetNotifier(notifier)
		mistralAg.SetPollingCheck(func() bool { return isPollingEnabled("mistral") })
		return mistralAg, nil
	})
	agentMgr.RegisterFactory("opencode", func() (agent.AgentRunner, error) {
		snapshot := cfg.Snapshot()
		if !snapshot.OpenCodeGoConfigured() {
			// The settings reconcile path logs this as a warning when the user
			// enables the provider without a credential; keep the startup pass
			// quiet for users who never touch OpenCode.
			logger.Debug("OpenCode Go not configured; skipping polling")
			return nil, fmt.Errorf("opencode: set the Usage API Key (or workspace ID + session cookie) in Settings -> Providers -> OpenCode Go")
		}
		var opencodeOpts []api.OpenCodeClientOption
		if snapshot.OpenCodeGoBaseURL != "" {
			opencodeOpts = append(opencodeOpts, api.WithOpenCodeBaseURL(snapshot.OpenCodeGoBaseURL))
		}
		opencodeClient := api.NewOpenCodeClient(logger, opencodeOpts...)
		opencodeSm := agent.NewSessionManager(db, "opencode", idleTimeout, logger)
		ag := agent.NewOpenCodeAgent(opencodeClient, db, opencodeTr, &snapshot, snapshot.PollInterval, logger, opencodeSm)
		ag.SetNotifier(notifier)
		ag.SetPollingCheck(func() bool { return isPollingEnabled("opencode") })
		return ag, nil
	})
	if ollamaAg != nil {
		agentMgr.RegisterFactory("ollama", func() (agent.AgentRunner, error) { return ollamaAg, nil })
	}
	if museAg != nil {
		agentMgr.RegisterFactory("muse", func() (agent.AgentRunner, error) { return museAg, nil })
	}
	if commandCodeAg != nil {
		agentMgr.RegisterFactory("commandcode", func() (agent.AgentRunner, error) { return commandCodeAg, nil })
	}

	agentMgr.RegisterFactory("zenmux", func() (agent.AgentRunner, error) {
		snapshot := cfg.Snapshot()
		if !snapshot.HasProvider("zenmux") {
			return nil, fmt.Errorf("zenmux: set a Management API Key in Settings -> Providers")
		}
		ag := agent.NewZenmuxAgent(api.NewZenmuxClient(snapshot.ZenmuxManagementAPIKey), db, snapshot.PollInterval, logger, notifier)
		ag.SetPollingCheck(func() bool { return isPollingEnabled("zenmux") })
		return ag, nil
	})

	agentMgr.RegisterFactory("litellm", func() (agent.AgentRunner, error) {
		snapshot := cfg.Snapshot()
		if !snapshot.HasProvider("litellm") {
			return nil, fmt.Errorf("litellm: set a virtual key in Settings -> Providers")
		}
		ag := agent.NewLiteLLMAgent(api.NewLiteLLMClient(snapshot.LiteLLMBaseURL, snapshot.LiteLLMAPIKey), db, snapshot.PollInterval, logger, notifier)
		ag.SetPollingCheck(func() bool { return isPollingEnabled("litellm") })
		return ag, nil
	})

	if apiIntegrationsAg != nil {
		agentMgr.RegisterFactory("api_integrations", func() (agent.AgentRunner, error) { return apiIntegrationsAg, nil })
	}
	handler.SetAgentManager(agentMgr)
	if minimaxMgr != nil {
		handler.SetMiniMaxAgentManager(minimaxMgr)
	}
	if alibabaMgr != nil {
		handler.SetAlibabaAgentManager(alibabaMgr)
	}
	if codexMgr != nil {
		handler.SetCodexPauseReporter(codexMgr)
	}
	updater := update.NewUpdater(version, logger)
	handler.SetUpdater(updater)

	// Create login rate limiter for brute force protection
	loginRateLimiter := web.NewLoginRateLimiter(1000)
	handler.SetRateLimiter(loginRateLimiter)

	// The login rate limiter keys on the client IP. X-Forwarded-For/X-Real-Ip
	// are honored only from loopback or ONWATCH_TRUSTED_PROXY_CIDRS peers, in
	// either auth mode. An invalid list trusts no remote proxy (fail closed).
	if len(cfg.TrustedProxyCIDRs) > 0 {
		if nets, err := config.ParseTrustedProxyCIDRs(cfg.TrustedProxyCIDRs); err != nil {
			logger.Warn("ignoring invalid ONWATCH_TRUSTED_PROXY_CIDRS for client IP detection", "error", err)
		} else {
			web.SetTrustedProxyNetworks(nets)
		}
	}

	// Trusted reverse-proxy auth mode (issue #83): validated at config load,
	// re-checked here so a parse failure can never silently disable auth.
	var trustedProxy *web.TrustedProxyAuth
	if cfg.AuthMode == config.AuthModeTrustedProxy {
		nets, err := config.ParseTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
		if err != nil {
			logger.Error("invalid trusted proxy configuration", "error", err)
			os.Exit(1)
		}
		trustedProxy = web.NewTrustedProxyAuth(nets, cfg.TrustedUserHeader)
		if trustedProxy == nil {
			logger.Error("trusted_proxy auth mode requires ONWATCH_TRUSTED_PROXY_CIDRS and ONWATCH_TRUSTED_USER_HEADER")
			os.Exit(1)
		}
		logger.Info("dashboard auth mode: trusted_proxy",
			"trusted_cidrs", strings.Join(cfg.TrustedProxyCIDRs, ","),
			"user_header", cfg.TrustedUserHeader)
	}

	server := web.NewServer(cfg.Port, handler, logger, cfg.AdminUser, cfg.AdminPassHash, cfg.Host, cfg.BasePath, cfg.MetricsToken, trustedProxy)

	// Setup signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Start configured agents through the manager.
	startedAny := false
	for _, providerKey := range []string{"synthetic", "zai", "anthropic", "copilot", "codex", "antigravity", "minimax", "openrouter", "gemini", "cursor", "grok", "kimi", "moonshot", "deepseek", "opencode", "mistral", "ollama", "muse", "commandcode", "zenmux", "litellm", "alibaba"} {
		if !isPollingEnabled(providerKey) {
			continue
		}
		if err := agentMgr.Start(providerKey); err == nil {
			startedAny = true
			continue
		}
	}
	if apiIntegrationsAg != nil {
		if err := agentMgr.Start("api_integrations"); err == nil {
			startedAny = true
		}
	}
	if !startedAny {
		logger.Info("No agents configured")
	}

	// Start web server in goroutine
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("Starting web server", "port", cfg.Port)
		if err := server.Start(); err != nil {
			serverErr <- fmt.Errorf("server error: %w", err)
		}
	}()

	go func() {
		if !waitForServerReady(cfg.Port, 10*time.Second) {
			return
		}
		if !cfg.TestMode {
			if err := writePortFile(cfg.Port); err != nil {
				logger.Debug("failed to write port discovery file", "error", err)
			}
		}
		if menubar.IsSupported() && menubar.SessionAvailable() {
			if err := startMenubarCompanion(cfg, logger); err != nil {
				logger.Warn("failed to start menubar companion", "error", err)
			}
		}
	}()

	// Periodically return freed memory to the OS. On macOS, MADV_FREE pages
	// are reclaimable but still counted in RSS. FreeOSMemory forces MADV_DONTNEED.
	// Also evict stale rate limiter entries and expired session tokens to prevent memory growth.
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				debug.FreeOSMemory()
				loginRateLimiter.EvictStaleEntries(5 * time.Minute)
				// Evict expired session tokens
				if sessions := server.GetSessionStore(); sessions != nil {
					sessions.EvictExpiredTokens()
				}
			}
		}
	}()

	// Wait for signal or error
	select {
	case sig := <-sigChan:
		logger.Info("Received signal, shutting down gracefully", "signal", sig)
	case err := <-serverErr:
		logger.Error("Server failed", "error", err)
		cancel()
	}

	// Graceful shutdown sequence
	logger.Info("Shutting down...")

	// Cancel context to stop agent
	cancel()
	agentMgr.StopAll()
	_ = stopMenubarProcess(cfg.TestMode)

	// Give agent a moment to clean up
	time.Sleep(100 * time.Millisecond)

	// Shutdown server with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("Server shutdown error", "error", err)
	}

	// Close database
	if err := db.Close(); err != nil {
		logger.Error("Database close error", "error", err)
	}

	logger.Info("Shutdown complete")
	return nil
}

// runStop stops any running onwatch instance.
// In test mode, only the test PID file is used (no port scanning) to avoid killing production.
func runStop(testMode bool) error {
	myPID := os.Getpid()
	stopped := false
	label := "onwatch"
	if testMode {
		label = "onwatch (test)"
	}

	if productionPIDFileOffLimits() {
		fmt.Printf("No running %s instance found\n", label)
		return nil
	}

	if runtime.GOOS == "darwin" && !testMode && autostartInstalled() {
		loaded, err := probeLaunchAgent()
		if err != nil {
			return fmt.Errorf("stop via launchd: %w", err)
		}
		if loaded {
			if err := stopLaunchAgent(); err != nil {
				return fmt.Errorf("stop via launchd: %w", err)
			}
			fmt.Println("Stopped onwatch via launchd")
			// A standalone instance started outside launchd can run next to a
			// loaded but idle job. Bootout leaves it alone, so stop it too.
			if pid, running := orphanDaemonPID(); running {
				if !stopOrphanDaemon(pid) {
					return fmt.Errorf("could not stop standalone onwatch (PID %d)", pid)
				}
				fmt.Printf("Stopped standalone onwatch (PID %d)\n", pid)
			}
		} else if pid, running := orphanDaemonPID(); running {
			if !stopOrphanDaemon(pid) {
				return fmt.Errorf("could not stop standalone onwatch (PID %d)", pid)
			}
			fmt.Printf("Stopped standalone onwatch (PID %d)\n", pid)
		} else {
			fmt.Println("No running onwatch instance found")
		}
		return nil
	}

	// End the Windows auto-start supervisor first: a stop that lands while it
	// waits to restart a crashed daemon would otherwise be undone.
	if !testMode {
		if err := autostartStopSupervisor(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not end the auto-start task: %v\n", err)
		}
	}

	// Method 1: PID file (handles both "PID" and "PID:PORT" formats)
	if data, err := os.ReadFile(pidFile); err == nil {
		content := strings.TrimSpace(string(data))
		var pid, port int

		// Parse PID:PORT format (new) or just PID (legacy)
		if strings.Contains(content, ":") {
			parts := strings.Split(content, ":")
			if len(parts) >= 2 {
				pid, _ = strconv.Atoi(parts[0])
				port, _ = strconv.Atoi(parts[1])
			}
		} else {
			pid, _ = strconv.Atoi(content)
		}

		if pid > 0 && pid != myPID {
			if stopProcess(pid) {
				if port > 0 {
					fmt.Printf("Stopped %s (PID %d) on port %d\n", label, pid, port)
				} else {
					fmt.Printf("Stopped %s (PID %d)\n", label, pid)
				}
				stopped = true
			} else {
				fmt.Printf("Process %d not running (stale PID file)\n", pid)
			}
		}
		os.Remove(pidFile)

		// If we have a port from PID file, try port-based detection on that specific port first
		// Skip in test mode to avoid killing production instances
		if !testMode && !stopped && port > 0 {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
			if err == nil {
				conn.Close()
				if pids := findOnwatchOnPortFn(port); len(pids) > 0 {
					for _, foundPID := range pids {
						if foundPID == myPID {
							continue
						}
						if stopProcess(foundPID) {
							fmt.Printf("Stopped %s (PID %d) on port %d\n", label, foundPID, port)
							stopped = true
						}
					}
				}
			}
		}
	}

	// Method 2: Port-based fallback - check default ports
	// Skip in test mode to avoid killing production instances
	if !testMode && !stopped && scanningDefaultPortsAllowed() {
		// Check both old (8932) and new (9211) default ports for backwards compatibility
		for _, port := range []int{9211, 8932} {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
			if err != nil {
				continue
			}
			conn.Close()
			if pids := findOnwatchOnPortFn(port); len(pids) > 0 {
				for _, pid := range pids {
					if pid == myPID {
						continue
					}
					if stopProcess(pid) {
						fmt.Printf("Stopped %s (PID %d) on port %d\n", label, pid, port)
						stopped = true
					}
				}
			}
		}
	}

	if !stopped {
		fmt.Printf("No running %s instance found\n", label)
	}
	if menubarPID := readRuntimePID(menubarPIDPath(testMode)); menubarPID > 0 {
		_ = stopMenubarProcess(testMode)
		fmt.Printf("Stopped %s menubar companion (PID %d)\n", label, menubarPID)
	}
	// The agent stays stopped now (KeepAlive only covers crashes), but launchd
	// starts it again at the next login - say so rather than surprise the user.
	if stopped && !testMode && autostartSupported() && autostartInstalled() {
		fmt.Println("Auto-start is enabled: onWatch will start again at your next login.")
		fmt.Println("  Disable with: onwatch service uninstall")
	}
	return nil
}

// runStatus reports the status of any running onwatch instance.
// In test mode, only the test PID file is checked (no port scanning).
func statusLogCandidates(dbPath string, names ...string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names)*3)
	paths := make([]string, 0, len(names)*3)
	appendPath := func(path string) {
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}

	if dbPath != "" {
		dir := filepath.Dir(dbPath)
		for _, name := range names {
			appendPath(filepath.Join(dir, name))
		}
	}

	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		for _, name := range names {
			appendPath(filepath.Join(home, ".onwatch", name))
		}
	}

	if dbPath == "" {
		for _, name := range names {
			appendPath(filepath.Join(pidDir, name))
		}
	}

	for _, name := range names {
		appendPath(filepath.Join(".", name))
	}

	return paths
}

func firstExistingFile(paths []string) (string, int64, bool) {
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			return path, info.Size(), true
		}
	}
	return "", 0, false
}

func runStatus(testMode bool) error {
	myPID := os.Getpid()
	label := "onwatch"
	if testMode {
		label = "onwatch (test)"
	}

	// Check PID file (handles both "PID" and "PID:PORT" formats)
	if data, err := os.ReadFile(pidFile); err == nil {
		content := strings.TrimSpace(string(data))
		var pid, port int

		// Parse PID:PORT format (new) or just PID (legacy)
		if strings.Contains(content, ":") {
			parts := strings.Split(content, ":")
			if len(parts) >= 2 {
				pid, _ = strconv.Atoi(parts[0])
				port, _ = strconv.Atoi(parts[1])
			}
		} else {
			pid, _ = strconv.Atoi(content)
		}

		if pid > 0 && pid != myPID {
			// processAlive is per platform: signal 0 on Unix, an open process
			// handle on Windows (where Go cannot send signals at all).
			if processAlive(pid) {
				fmt.Printf("%s is running (PID %d)\n", label, pid)

				// If we have port from PID file, show it directly
				if port > 0 {
					fmt.Printf("  Dashboard: http://localhost:%d\n", port)
				} else if !testMode {
					// Check which port it's listening on (skip in test mode)
					for _, checkPort := range []int{9211, 8932, 8080, 9000} {
						if pids := findOnwatchOnPortFn(checkPort); len(pids) > 0 {
							for _, p := range pids {
								if p == pid {
									fmt.Printf("  Dashboard: http://localhost:%d\n", checkPort)
									break
								}
							}
						}
					}
				}

				fmt.Printf("  PID file:  %s\n", pidFile)
				menubarPID := readRuntimePID(menubarPIDPath(testMode))
				if processRunning(menubarPID) {
					fmt.Printf("  Menubar:   running (PID %d)\n", menubarPID)
				}

				home, _ := os.UserHomeDir()
				dbCandidates := []string{}
				if home != "" {
					dbCandidates = append(dbCandidates, filepath.Join(home, ".onwatch", "data", "onwatch.db"))
				}
				dbCandidates = append(dbCandidates, "./onwatch.db")
				dbPath := ""
				var dbSize int64
				for _, candidate := range dbCandidates {
					if info, err := os.Stat(candidate); err == nil {
						dbPath = candidate
						dbSize = info.Size()
						break
					}
				}

				mainLogName := ".onwatch.log"
				menubarNames := menubarLogNames(false)
				if testMode {
					mainLogName = ".onwatch-test.log"
					menubarNames = menubarLogNames(true)
				}
				if logPath, logSize, ok := firstExistingFile(statusLogCandidates(dbPath, mainLogName)); ok {
					fmt.Printf("  Log file:  %s (%s)\n", logPath, humanSize(logSize))
				}
				if logPath, logSize, ok := firstExistingFile(statusLogCandidates(dbPath, menubarNames...)); ok {
					fmt.Printf("  Menubar log: %s (%s)\n", logPath, humanSize(logSize))
				}
				if dbPath != "" {
					fmt.Printf("  Database:  %s (%s)\n", dbPath, humanSize(dbSize))
				}
				printAutostartLine()

				return nil
			}
			// Stale PID file
			fmt.Printf("%s is not running (stale PID file for PID %d)\n", label, pid)
			printAutostartLine()
			return nil
		}
	}

	// No PID file - try port check (skip in test mode to avoid confusion with production)
	if !testMode {
		for _, port := range []int{9211, 8932} {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
			if err != nil {
				continue
			}
			conn.Close()
			if pids := findOnwatchOnPortFn(port); len(pids) > 0 {
				for _, pid := range pids {
					if pid == myPID {
						continue
					}
					fmt.Printf("%s is running (PID %d) on port %d\n", label, pid, port)
					fmt.Printf("  Dashboard: http://localhost:%d\n", port)
					return nil
				}
			}
		}
	}

	fmt.Printf("%s is not running\n", label)
	printAutostartLine()
	return nil
}

// printAutostartLine reports whether anything will bring onWatch back after a
// reboot. Only meaningful where auto-start is managed by onWatch (macOS).
func printAutostartLine() {
	if !autostartSupported() {
		return
	}
	if autostartInstalled() {
		fmt.Println("  Auto-start: enabled (launchd, starts at login)")
		return
	}
	fmt.Println("  Auto-start: disabled - onWatch will not return after a reboot")
	fmt.Println("              enable with: onwatch service install")
}

// humanSize returns a human-readable file size.
func humanSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1fKB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(bytes)/(1024*1024))
}

type cliUpdater interface {
	Check() (update.UpdateInfo, error)
	Apply() error
}

var newCLIUpdater = func(v string, logger *slog.Logger) cliUpdater {
	return update.NewUpdater(v, logger)
}

func runUpdate() error {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	u := newCLIUpdater(version, logger)

	fmt.Printf("onWatch v%s - checking for updates...\n", version)

	info, err := u.Check()
	if err != nil {
		return fmt.Errorf("update check failed: %w", err)
	}

	if !info.Available {
		fmt.Printf("Already at the latest version (v%s)\n", version)
		return nil
	}

	fmt.Printf("Update available: v%s → v%s\n", info.CurrentVersion, info.LatestVersion)
	fmt.Printf("Downloading from %s\n", info.DownloadURL)

	if err := u.Apply(); err != nil {
		return fmt.Errorf("update failed: %w", err)
	}

	fmt.Printf("Updated successfully to v%s\n", info.LatestVersion)

	// Always leave onWatch running the new binary - including when it was not
	// running before, which is the common case after a reboot.
	if err := restartAfterUpdate(); err != nil {
		return fmt.Errorf("update installed, but restart failed: %w", err)
	}

	// An update is also the moment to notice that nothing would have brought
	// onWatch back after that reboot.
	offerAutostart(bufio.NewReader(os.Stdin))

	return nil
}

func printBanner(cfg *config.Config, version string) {
	fmt.Println()
	fmt.Println("╔══════════════════════════════════════╗")
	fmt.Printf("║  onWatch v%-26s ║\n", version)
	fmt.Println("╠══════════════════════════════════════╣")

	// Show configured providers
	providers := cfg.AvailableProviders()
	if len(providers) > 0 {
		fmt.Printf("║  Providers: %-24s ║\n", strings.Join(providers, ", "))
	}

	if cfg.HasProvider("synthetic") {
		fmt.Println("║  API:       synthetic.new/v2/quotas  ║")
	}
	if cfg.HasProvider("zai") {
		fmt.Println("║  API:       z.ai/api                ║")
	}
	if cfg.HasProvider("anthropic") {
		if cfg.AnthropicAutoToken {
			fmt.Println("║  API:       anthropic (auto-detect)  ║")
		} else {
			fmt.Println("║  API:       anthropic.com/usage      ║")
		}
	}
	if cfg.HasProvider("copilot") {
		fmt.Println("║  API:       github.com/copilot (β)   ║")
	}
	if cfg.HasProvider("codex") {
		if cfg.CodexAutoSource == "opencode" {
			fmt.Println("║  API:       chatgpt.com/wham (oc)    ║")
		} else if cfg.CodexAutoToken {
			fmt.Println("║  API:       chatgpt.com/wham (auto)  ║")
		} else {
			fmt.Println("║  API:       chatgpt.com/wham         ║")
		}
	}
	if cfg.HasProvider("minimax") {
		fmt.Println("║  API:       minimax.io/coding_plan   ║")
	}
	if cfg.HasProvider("alibaba") {
		fmt.Println("║  API:       modelstudio.console      ║")
	}
	if cfg.HasProvider("openrouter") {
		fmt.Println("║  API:       openrouter.ai/api         ║")
	}
	if cfg.HasProvider("gemini") {
		fmt.Println("║  API:       cloudcode-pa.google.com  ║")
	}

	fmt.Printf("║  Polling:   every %s              ║\n", cfg.PollInterval)
	fmt.Printf("║  Dashboard: http://localhost:%d    ║\n", cfg.Port)
	fmt.Printf("║  Database:  %-24s ║\n", cfg.DBPath)
	fmt.Printf("║  Auth:      %s / ****             ║\n", cfg.AdminUser)
	if cfg.TestMode {
		fmt.Println("║  Mode:      TEST (isolated)          ║")
	}
	fmt.Println("╚══════════════════════════════════════╝")
	fmt.Println()

	// Show API keys
	if cfg.HasProvider("synthetic") {
		fmt.Printf("Synthetic API Key: %s\n", redactAPIKey(cfg.SyntheticAPIKey))
	}
	if cfg.HasProvider("zai") {
		fmt.Printf("Z.ai API Key:      %s\n", redactAPIKey(cfg.ZaiAPIKey))
	}
	if cfg.AnthropicToken != "" {
		label := "Anthropic Token:   "
		if cfg.AnthropicAutoToken {
			label = "Anthropic (auto):  "
		}
		fmt.Printf("%s%s\n", label, redactAPIKey(cfg.AnthropicToken))
	}
	if cfg.HasProvider("copilot") {
		fmt.Printf("Copilot Token:     %s\n", redactAPIKey(cfg.CopilotToken))
	}
	if cfg.HasProvider("codex") {
		label := "Codex Token:       "
		if cfg.CodexAutoSource == "opencode" {
			label = "Codex (OpenCode):  "
		} else if cfg.CodexAutoToken {
			label = "Codex (auto):      "
		}
		fmt.Printf("%s%s\n", label, redactAPIKey(cfg.CodexToken))
	}
	if cfg.HasProvider("antigravity") {
		fmt.Printf("Antigravity:       %s\n", "auto-detect")
	}
	if cfg.HasProvider("minimax") {
		fmt.Printf("MiniMax API Key:   %s\n", redactAPIKey(cfg.MiniMaxAPIKey))
	}
	if cfg.HasProvider("alibaba") {
		source := "console accounts"
		switch {
		case cfg.AlibabaCookiesFile != "":
			source = "file " + cfg.AlibabaCookiesFile
		case cfg.AlibabaCookies != "":
			source = "env var (redacted)"
		}
		fmt.Printf("Alibaba Cookies:   %s (region %s)\n", source, cfg.AlibabaRegion)
	}
	if cfg.HasProvider("openrouter") {
		fmt.Printf("OpenRouter Key:    %s\n", redactAPIKey(cfg.OpenRouterAPIKey))
	}
	if cfg.HasProvider("ollama") {
		fmt.Printf("Ollama API Key:    %s\n", redactAPIKey(cfg.OllamaAPIKey))
	}
	if cfg.HasProvider("muse") {
		source := "auto-detect"
		if !cfg.MuseAutoToken {
			source = "env var"
		}
		fmt.Printf("Muse:              %s\n", source)
	}
	if cfg.HasProvider("commandcode") {
		source := "auto-detect"
		if !cfg.CommandCodeAutoToken {
			source = "env var"
		}
		fmt.Printf("Command Code:      %s\n", source)
	}
	if cfg.HasProvider("gemini") {
		source := "auto-detect"
		if cfg.GeminiRefreshToken != "" || cfg.GeminiAccessToken != "" {
			source = "env vars"
		}
		fmt.Printf("Gemini:            %s\n", source)
	}
	fmt.Println()
}

func printHelp() {
	fmt.Println("onWatch - Multi-Provider API Usage Tracker")
	fmt.Println()
	fmt.Println("Usage: onwatch [COMMAND] [OPTIONS]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  setup, --setup     Interactive setup wizard (configure providers and .env)")
	fmt.Println("  stop, --stop       Stop the running onwatch instance")
	fmt.Println("  status, --status   Show status of the running instance")
	fmt.Println("  update, --update   Check for updates and self-update")
	fmt.Println("  service <action>   Manage auto-start at login (macOS): install, uninstall, status")
	fmt.Println()
	fmt.Println("Codex Profile Management:")
	fmt.Println("  codex profile save <name>    Save current Codex credentials as a named profile")
	fmt.Println("  codex profile refresh <name> Refresh a saved profile from current Codex auth session")
	fmt.Println("  codex profile list           List saved Codex profiles")
	fmt.Println("  codex profile delete <name>  Delete a saved Codex profile")
	fmt.Println("  codex profile status         Show polling status for all profiles")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Println("  version, --version Print version and exit")
	fmt.Println("  --help             Print this help message")
	fmt.Println("  --interval SEC     Polling interval in seconds (default: 120)")
	fmt.Println("  --port PORT        Dashboard HTTP port (default: 9211)")
	fmt.Println("  --db PATH          SQLite database file path (default: ~/.onwatch/data/onwatch.db)")
	fmt.Println("  --debug            Run in foreground mode (logs to file, stdout gets warn/error)")
	fmt.Println("  --debugstdout      Run in foreground mode with all logs to stdout")
	fmt.Println("  --test             Test mode: isolated PID/log files, won't affect production")
	fmt.Println("  --log-format FMT   Log output format: text, txt, fmt, or json (default: text)")
	fmt.Println()
	fmt.Println("Environment Variables:")
	fmt.Println("  SYNTHETIC_API_KEY       Synthetic API key")
	fmt.Println("  ZAI_API_KEY            Z.ai API key")
	fmt.Println("  ZAI_BASE_URL           Z.ai base URL (default: https://api.z.ai/api)")
	fmt.Println("  ZAI_REGION             Z.ai region: global or cn (default: global)")
	fmt.Println("  ANTHROPIC_TOKEN         Anthropic token (auto-detected if not set)")
	fmt.Println("  ANTHROPIC_TOKEN_<NAME>  Extra Anthropic account (optional ANTHROPIC_REFRESH_TOKEN_<NAME>)")
	fmt.Println("  ANTHROPIC_CONFIG_DIRS   Extra Claude config dirs (CLAUDE_CONFIG_DIR logins), comma-separated")
	fmt.Println("  COPILOT_TOKEN           GitHub Copilot token (PAT with copilot scope)")
	fmt.Println("  CODEX_TOKEN             Codex OAuth token (recommended; required for Codex-only)")
	fmt.Println("  MINIMAX_API_KEY         MiniMax API key")
	fmt.Println("  MINIMAX_REGION          MiniMax region: global or cn (default: global)")
	fmt.Println("  OPENROUTER_API_KEY      OpenRouter API key")
	fmt.Println("  ALIBABA_COOKIES         Alibaba Token Plan console cookies (Cookie header or Netscape text; keep private)")
	fmt.Println("  ALIBABA_COOKIES_FILE    Path to an Alibaba cookies export (cookies.txt or Cookie header)")
	fmt.Println("  ALIBABA_REGION          Alibaba console region (default: ap-southeast-1)")
	fmt.Println("  ALIBABA_ENABLED         Set true to enable (accounts added in the dashboard) or false to disable")
	fmt.Println("  MISTRAL_ENABLED        Enable Mistral subscription and pay-as-you-go tracking")
	fmt.Println("  MISTRAL_AUTH_COOKIE    Manual Mistral Cookie header (keep private)")
	fmt.Println("  MISTRAL_BROWSER        auto, chrome, firefox, safari, or edge")
	fmt.Println("  MISTRAL_BROWSER_PROFILE Browser profile path/name; optional ::container=ID")
	fmt.Println("  MISTRAL_RETENTION      How long Mistral history is kept (default 2160h; 0 disables)")
	fmt.Println("  OLLAMA_API_KEY          Ollama Cloud API key (ollama.com/settings/keys)")
	fmt.Println("  OLLAMA_MONTHLY_LIMIT    Override monthly included-credit limit in USD (0 = API; legacy windows unaffected)")
	fmt.Println("  OLLAMA_RESET_DAY        Override monthly credit reset day, 1-31, 00:00 UTC (0 = API; legacy unaffected)")
	fmt.Println("  META_API_KEY            Meta Muse API key (auto-detected from `muse login` if unset)")
	fmt.Println("  META_MUSE_MODEL         Muse usage-probe model (default: muse-spark-1.3)")
	fmt.Println("  MUSE_BASE_URL           Muse API base URL (default: https://api.meta.ai)")
	fmt.Println("  MUSE_ENABLED            Set false to disable the Muse provider")
	fmt.Println("  COMMAND_CODE_API_KEY    Command Code API key (auto-detected from the cmd CLI login if unset)")
	fmt.Println("  COMMANDCODE_ENABLED     Set false to disable the Command Code provider")
	fmt.Println("  COMMANDCODE_BASE_URL    Command Code API base URL (default: https://api.commandcode.ai)")
	fmt.Println("  COMMANDCODE_AUTH_PATH   Override the commandcode auth.json path")
	fmt.Println("  ZENMUX_MANAGEMENT_API_KEY  Zenmux Management API Key for subscription quota")
	fmt.Println("  ZENMUX_ENABLED          Set false to disable Zenmux polling")
	fmt.Println("  LITELLM_PROXY_API_KEY   LiteLLM proxy virtual key for key and team budgets")
	fmt.Println("  LITELLM_PROXY_API_BASE  LiteLLM proxy address (default: http://localhost:4000)")
	fmt.Println("  LITELLM_ENABLED         Set false to disable LiteLLM polling")
	fmt.Println("  CODEX_HOME              Optional Codex auth directory (uses CODEX_HOME/auth.json)")
	fmt.Println("  ONWATCH_POLL_INTERVAL   Polling interval in seconds")
	fmt.Println("  ONWATCH_PORT            Dashboard HTTP port")
	fmt.Println("  ONWATCH_ADMIN_USER      Dashboard admin username")
	fmt.Println("  ONWATCH_ADMIN_PASS      Dashboard admin password")
	fmt.Println("  ONWATCH_DB_PATH         SQLite database file path")
	fmt.Println("  ONWATCH_LOG_LEVEL       Log level: debug, info, warn, error")
	fmt.Println("  ONWATCH_LOG_FORMAT      Log output format: text, txt, fmt, or json (default: text)")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  onwatch setup                     # Interactive setup wizard")
	fmt.Println("  onwatch                           # Run in background mode")
	fmt.Println("  onwatch --debug                   # Run in foreground mode")
	fmt.Println("  onwatch --interval 30 --port 8080 # Custom interval and port")
	fmt.Println("  onwatch stop                      # Stop running instance")
	fmt.Println("  onwatch --stop                    # Same as 'stop'")
	fmt.Println("  onwatch status                    # Check if running")
	fmt.Println("  onwatch --status                  # Same as 'status'")
	fmt.Println("  onwatch update                    # Check for updates and self-update")
	fmt.Println("  onwatch service install           # Start automatically at login (macOS)")
	fmt.Println("  onwatch service status            # Show auto-start state")
	fmt.Println("  onwatch --test --debug            # Run test instance (isolated)")
	fmt.Println("  onwatch --test stop               # Stop only test instance")
	fmt.Println("  onwatch --test status             # Check test instance status")
	fmt.Println()
	fmt.Println("Test Mode (--test):")
	fmt.Println("  Uses separate PID file (onwatch-test.pid) and log file (.onwatch-test.log).")
	fmt.Println("  Test instances never kill production instances and vice versa.")
	fmt.Println("  Use --db and --port to further isolate test from production.")
	fmt.Println()
	fmt.Println("Anthropic and Codex tokens can be auto-detected from local auth when another provider is already configured.")
	fmt.Println("Configure providers in .env file or environment variables (or enable via Settings).")
}

func redactAPIKey(key string) string {
	if key == "" {
		return "(not set)"
	}
	if len(key) < 8 {
		return "***"
	}

	// Handle "syn_" prefix for Synthetic keys
	prefix := ""
	if strings.HasPrefix(key, "syn_") {
		prefix = "syn_"
		key = key[4:]
	}

	if len(key) <= 8 {
		return prefix + key[:4] + "***"
	}
	return prefix + key[:4] + "***" + key[len(key)-4:]
}

// initEncryptionSalt loads or generates the encryption salt for HKDF key derivation.
// If no salt exists in the database, a new one is generated and stored.
func initEncryptionSalt(db *store.Store, logger *slog.Logger) error {
	// Try to load existing salt
	saltHex, err := db.GetSetting("encryption_salt")
	if err == nil && saltHex != "" {
		// Decode and use existing salt
		salt, err := hex.DecodeString(saltHex)
		if err == nil && len(salt) == 16 {
			web.SetEncryptionSalt(salt)
			logger.Debug("Loaded encryption salt from database")
			return nil
		}
	}

	// Generate new salt
	salt, err := web.GenerateEncryptionSalt()
	if err != nil {
		return fmt.Errorf("failed to generate encryption salt: %w", err)
	}

	// Store salt in database
	if err := db.SetSetting("encryption_salt", hex.EncodeToString(salt)); err != nil {
		return fmt.Errorf("failed to store encryption salt: %w", err)
	}

	web.SetEncryptionSalt(salt)
	logger.Info("Generated and stored new encryption salt")
	return nil
}

// hasAlibabaAccounts reports whether the database holds an active Alibaba
// account with session cookies, so accounts added from the dashboard start
// polling even when no ALIBABA_* environment variable is set.
func hasAlibabaAccounts(db *store.Store) bool {
	if db == nil {
		return false
	}
	accounts, err := db.QueryActiveProviderAccounts("alibaba")
	if err != nil {
		return false
	}
	for _, acc := range accounts {
		var meta struct {
			Cookies string `json:"cookies"`
		}
		if acc.Metadata == "" || json.Unmarshal([]byte(acc.Metadata), &meta) != nil {
			continue
		}
		if strings.TrimSpace(meta.Cookies) != "" {
			return true
		}
	}
	return false
}

// seedAlibabaDefaultAccount stores cookies from ALIBABA_COOKIES (or
// ALIBABA_COOKIES_FILE) on the default Alibaba account when that account has
// no cookies yet. Cookies already saved from the dashboard are never replaced.
func seedAlibabaDefaultAccount(db *store.Store, cfg *config.Config, logger *slog.Logger) {
	// Keep the raw Netscape export (or Cookie header) so the client can send
	// domain-scoped cookies. Flattening here would break the Zelda gateway.
	cookies := strings.TrimSpace(cfg.AlibabaCookies)
	if cookies == "" && cfg.AlibabaCookiesFile != "" {
		loaded, err := api.LoadAlibabaCookiesFile(cfg.AlibabaCookiesFile)
		if err != nil {
			logger.Warn("failed to load ALIBABA_COOKIES_FILE", "path", cfg.AlibabaCookiesFile, "error", err)
			return
		}
		cookies = loaded
	}
	// Drop cookies for unrelated sites before they are stored in plaintext.
	filtered, err := api.FilterAlibabaCookies(cookies)
	if err != nil {
		logger.Warn("Ignoring Alibaba cookies: no alibabacloud.com cookies found")
		return
	}
	cookies = filtered
	if api.ParseAlibabaCookies(cookies) == "" {
		return
	}

	accounts, err := db.QueryActiveProviderAccounts("alibaba")
	if err != nil {
		logger.Warn("failed to query Alibaba accounts for seeding", "error", err)
		return
	}
	for _, acc := range accounts {
		if acc.Name != "default" {
			continue
		}
		var meta struct {
			Cookies string `json:"cookies"`
		}
		if acc.Metadata != "" {
			_ = json.Unmarshal([]byte(acc.Metadata), &meta)
		}
		if strings.TrimSpace(meta.Cookies) != "" {
			return
		}
		metaJSON, err := json.Marshal(map[string]string{"cookies": cookies, "region": cfg.AlibabaRegion})
		if err != nil {
			return
		}
		if err := db.UpdateProviderAccountMetadata(acc.ID, string(metaJSON)); err != nil {
			logger.Warn("failed to seed default Alibaba account", "error", err)
			return
		}
		logger.Info("Seeded default Alibaba account with configured cookies", "id", acc.ID)
		return
	}
}
