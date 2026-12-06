// Package service manages the OS-level auto-start integration for onWatch.
//
// On macOS this is a per-user launchd agent (~/Library/LaunchAgents), which is
// what makes onWatch come back after a reboot or logout. On Windows it is a
// per-user Task Scheduler task running a small supervisor (taskscheduler.go).
// Linux uses systemd units created by install.sh (see internal/update for unit
// migration), so Supported() reports false there.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const runtimeGOOS = runtime.GOOS

// Label is the launchd job label for the onWatch agent.
const Label = "dev.onllm.onwatch"

// envLaunchd is set by the plist to distinguish launchd from CLI starts.
const envLaunchd = "_ONWATCH_LAUNCHD"

// Indirection points, swapped in tests so no real launchctl call is made.
var (
	runCommand  = execRun
	userHomeDir = os.UserHomeDir
)

func execRun(name string, args ...string) error {
	if name == "launchctl" {
		return runLaunchctl(args...)
	}
	return exec.Command(name, args...).Run()
}

func runLaunchctl(args ...string) error {
	timeout := 5 * time.Second
	if len(args) > 0 && args[0] == "kickstart" {
		timeout = 4 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "launchctl", args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run()
}

// Options describes the launchd job to be written.
type Options struct {
	BinPath string // absolute path to the onwatch binary launchd should run
	WorkDir string // working directory for the job (usually ~/.onwatch)
	LogPath string // stdout/stderr destination
	Home    string // HOME for the job's environment
}

// Supported reports whether auto-start is managed here on this platform.
func Supported() bool { return goos == "darwin" || goos == "windows" }

// UnderLaunchd reports whether this process was started by the launchd agent.
// The agent runs onWatch in the foreground - launchd owns the lifecycle, so the
// process must not fork itself into the background.
func UnderLaunchd() bool { return os.Getenv(envLaunchd) == "1" }

// PlistPath returns the location of the user's LaunchAgent plist.
func PlistPath() (string, error) {
	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("service: cannot determine home directory: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist"), nil
}

// IsInstalled reports whether the LaunchAgent plist exists on disk, or on
// Windows whether the task is registered.
func IsInstalled() bool {
	if goos == "windows" {
		return taskInstalled()
	}
	path, err := PlistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// DefaultOptions derives the job description from the running binary and the
// standard install layout.
func DefaultOptions() (Options, error) {
	home, err := userHomeDir()
	if err != nil {
		return Options{}, fmt.Errorf("service: cannot determine home directory: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return Options{}, fmt.Errorf("service: cannot determine executable path: %w", err)
	}
	installDir := filepath.Join(home, ".onwatch")
	return Options{
		BinPath: resolveExe(exe),
		WorkDir: installDir,
		LogPath: filepath.Join(installDir, "data", ".onwatch.log"),
		Home:    home,
	}, nil
}

// resolveExe picks the path the plist should record.
//
// It deliberately does NOT follow symlinks when the invoked path exists: a
// Homebrew install is reached through the stable /opt/homebrew/bin/onwatch
// symlink, and resolving it would bake a versioned Cellar path into the plist
// that `brew upgrade` deletes - leaving launchd retrying a missing binary
// forever. Symlinks are only resolved as a fallback, e.g. for the "(deleted)"
// path Linux reports after the self-updater replaces the binary.
func resolveExe(exe string) string {
	exe = strings.TrimSuffix(exe, " (deleted)")
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	if _, err := os.Stat(exe); err == nil {
		return exe
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

func currentUID() string { return strconv.Itoa(os.Getuid()) }

func domain() string  { return "gui/" + currentUID() }
func service() string { return domain() + "/" + Label }

// RenderPlist builds the LaunchAgent property list.
//
// KeepAlive is deliberately {SuccessfulExit: false} rather than true: onWatch
// exits 0 on SIGTERM, so `onwatch stop` (and the takeover a manual `onwatch`
// run performs) stays stopped, while a crash still gets relaunched. RunAtLoad
// covers boot and login.
func RenderPlist(o Options) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	writeKeyString(&b, "Label", Label)

	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	b.WriteString("\t\t<string>" + escapeXML(o.BinPath) + "</string>\n")
	b.WriteString("\t</array>\n")

	writeKeyString(&b, "WorkingDirectory", o.WorkDir)

	b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	b.WriteString("\t\t<key>" + envLaunchd + "</key>\n\t\t<string>1</string>\n")
	b.WriteString("\t\t<key>HOME</key>\n\t\t<string>" + escapeXML(o.Home) + "</string>\n")
	b.WriteString("\t\t<key>PATH</key>\n\t\t<string>/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n")
	b.WriteString("\t</dict>\n")

	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	b.WriteString("\t<key>ThrottleInterval</key>\n\t<integer>10</integer>\n")
	writeKeyString(&b, "StandardOutPath", o.LogPath)
	writeKeyString(&b, "StandardErrorPath", o.LogPath)
	writeKeyString(&b, "ProcessType", "Background")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func writeKeyString(b *strings.Builder, key, value string) {
	b.WriteString("\t<key>" + key + "</key>\n\t<string>" + escapeXML(value) + "</string>\n")
}

func escapeXML(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

// Install writes the LaunchAgent plist and loads it into the user's launchd
// domain. It returns the plist path. Safe to call when already installed - the
// job is booted out and re-bootstrapped so the new plist takes effect.
func Install(o Options) (string, error) {
	if goos == "windows" {
		return installTask(o)
	}
	path, err := PlistPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("service: create LaunchAgents dir: %w", err)
	}

	// launchd does not create missing directories: a WorkingDirectory or a
	// StandardOutPath parent that does not exist makes the job fail to spawn
	// with no obvious error anywhere the user would look.
	if o.WorkDir != "" {
		if err := os.MkdirAll(o.WorkDir, 0o755); err != nil {
			return "", fmt.Errorf("service: create working directory %s: %w", o.WorkDir, err)
		}
	}
	if o.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(o.LogPath), 0o700); err != nil {
			return "", fmt.Errorf("service: create log directory %s: %w", filepath.Dir(o.LogPath), err)
		}
	}

	if err := os.WriteFile(path, []byte(RenderPlist(o)), 0o644); err != nil {
		return "", fmt.Errorf("service: write %s: %w", path, err)
	}

	// Not-loaded is the common case; its failure is expected and ignored.
	_ = runCommand("launchctl", "bootout", service())

	// enable must precede bootstrap: bootstrapping a label that a previous
	// `launchctl disable` left disabled fails outright.
	_ = runCommand("launchctl", "enable", service())

	if err := runCommand("launchctl", "bootstrap", domain(), path); err != nil {
		return "", fmt.Errorf("service: launchctl bootstrap %s: %w", path, err)
	}
	return path, waitAfterBootstrap()
}

func waitAfterBootstrap() error {
	// Let RunAtLoad (and the first KeepAlive retry) do its work before
	// issuing any kickstart.
	if waitForLaunchAgent(0, 13) {
		return nil
	}
	err := kickstartLaunchAgent(false)
	if waitForLaunchAgent(0, 4) {
		return nil
	}
	return fmt.Errorf("service: launchd did not start a stable job after bootstrap (kickstart: %v)", err)
}

// Uninstall unloads the agent and removes the plist. It is a no-op when no
// agent is installed.
func Uninstall() error {
	if goos == "windows" {
		return uninstallTask()
	}
	path, err := PlistPath()
	if err != nil {
		return err
	}
	_ = runCommand("launchctl", "bootout", service())
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("service: remove %s: %w", path, err)
	}
	return nil
}

// Restart asks launchd to stop and respawn the agent, so launchd stays the
// owner of the process across an update.
func Restart() error {
	if goos == "windows" {
		return restartTask()
	}
	return ensureLaunchAgent(true)
}

var (
	launchdSleep = time.Sleep
	launchdPrint = func() ([]byte, error) {
		// Generous: a timeout counts as a failed probe, and under load
		// launchctl can take far longer than its usual few milliseconds.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, "launchctl", "print", service()).CombinedOutput()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && missingLaunchAgent(exit.ExitCode(), string(output)) {
			return nil, errLaunchAgentAbsent
		}
		return output, err
	}
)

var errLaunchAgentAbsent = errors.New("LaunchAgent not loaded")

func missingLaunchAgent(code int, output string) bool {
	return code == 113 && strings.Contains(output, `Could not find service "`+Label+`"`)
}

type launchAgentState struct {
	loaded  bool
	running bool
	pid     int
}

// LaunchAgentLoaded distinguishes a missing job from a failed probe.
func LaunchAgentLoaded() (bool, error) {
	job, err := probeLaunchAgent()
	return job.loaded, err
}

func probeLaunchAgent() (launchAgentState, error) {
	output, err := launchdPrint()
	if errors.Is(err, errLaunchAgentAbsent) {
		return launchAgentState{}, nil
	}
	if err != nil {
		return launchAgentState{}, fmt.Errorf("launchctl print %s: %w", service(), err)
	}

	var state string
	var pid int
	for _, line := range strings.Split(string(output), "\n") {
		// Only top-level job properties, not nested endpoints or services.
		line, ok := strings.CutPrefix(line, "\t")
		if !ok || strings.HasPrefix(line, "\t") {
			continue
		}
		if value, ok := strings.CutPrefix(line, "state = "); ok {
			state = value
		}
		if value, ok := strings.CutPrefix(line, "pid = "); ok {
			pid, _ = strconv.Atoi(value)
		}
	}
	if state == "" || (state == "running" && pid <= 0) {
		return launchAgentState{}, errors.New("launchctl print returned incomplete job state")
	}
	// Preserve a reported PID even in transitional states for restart comparison.
	return launchAgentState{loaded: true, running: state == "running", pid: pid}, nil
}

func kickstartLaunchAgent(replace bool) error {
	args := []string{"kickstart"}
	if replace {
		args = append(args, "-k")
	}
	return runCommand("launchctl", append(args, service())...)
}

// Wait for the same new PID in consecutive samples. A successful kickstart
// does not mean the spawned image survived launch constraints.
func waitForLaunchAgent(oldPID, samples int) bool {
	lastPID := 0
	for i := range samples {
		job, err := probeLaunchAgent()
		pid := 0
		if err == nil && job.running {
			pid = job.pid
		}
		if pid > 0 && pid != oldPID && pid == lastPID {
			return true
		}
		lastPID = pid
		if i+1 < samples {
			launchdSleep(time.Second)
		}
	}
	return false
}

// StartLaunchAgent hands off to launchd without killing an already running job.
func StartLaunchAgent() error { return ensureLaunchAgent(false) }

func ensureLaunchAgent(replace bool) error {
	job, probeErr := probeLaunchAgent()
	var err error
	switch {
	case probeErr == nil && !job.loaded:
		err = bootstrapLaunchAgent()
	case probeErr != nil && !replace:
		err = probeErr
	default:
		err = recoverLaunchAgent(replace, job.pid, probeErr)
	}
	if err != nil {
		return fmt.Errorf("service: launchd recovery failed: %w; run onwatch service install or launchctl kickstart -k %s", err, service())
	}
	return nil
}

func recoverLaunchAgent(replace bool, oldPID int, probeErr error) error {
	firstErr := kickstartLaunchAgent(replace)
	if !replace {
		oldPID = 0
	}
	// An unknown baseline can never prove replacement. Observe launchd, but
	// use a fresh baseline before retrying rather than accepting the old PID.
	if waitForLaunchAgent(oldPID, 13) && probeErr == nil {
		return nil
	}
	current, err := probeLaunchAgent()
	if err != nil || !current.loaded {
		return fmt.Errorf("cannot verify launchd job for retry (initial probe: %v; kickstart: %v; retry probe: %v)", probeErr, firstErr, err)
	}
	retryReplace := replace && (probeErr != nil || (oldPID != 0 && current.pid == oldPID))
	if probeErr != nil {
		oldPID = current.pid
	}
	retryErr := kickstartLaunchAgent(retryReplace)
	if waitForLaunchAgent(oldPID, 3) {
		return nil
	}
	return fmt.Errorf("launchd did not report a stable replacement (initial probe: %v; kickstart: %v; retry: %v)", probeErr, firstErr, retryErr)
}

func bootstrapLaunchAgent() error {
	path, err := PlistPath()
	if err != nil {
		return err
	}
	if err := runCommand("launchctl", "bootstrap", domain(), path); err != nil {
		return fmt.Errorf("service: launchctl bootstrap: %w", err)
	}
	return waitAfterBootstrap()
}

// StopLaunchAgent also cancels a pending KeepAlive retry. The plist stays installed.
func StopLaunchAgent() error {
	return runCommand("launchctl", "bootout", service())
}

// Loaded reports whether launchd currently knows about the agent. A registered
// Windows task is always loaded: Task Scheduler runs it at every logon.
func Loaded() bool {
	if goos == "windows" {
		return taskInstalled()
	}
	return runCommand("launchctl", "print", service()) == nil
}
