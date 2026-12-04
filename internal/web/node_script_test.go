package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// nodeScriptTimeout bounds a script once node has begun running it. A
	// script that asserts correctly finishes in well under a second.
	nodeScriptTimeout = 15 * time.Second

	// nodeStartupTimeout bounds process start plus parsing up to the first
	// executed line. On Windows the first node processes of a run can be held
	// up by the Defender filter driver while it scans the executable and the
	// freshly written script. That cold-start cost is environmental, not a
	// failure of the assertions, so it must not consume their budget; a
	// healthy start is milliseconds. Once the start marker arrives, the short
	// nodeScriptTimeout above applies.
	nodeStartupTimeout = 60 * time.Second

	// nodeStartMarker is written to stderr by the generated script's first
	// statement, before any assertion runs.
	nodeStartMarker = "onwatch-node-start"
)

// nodeScriptMaxConcurrent caps how many node processes the package runs at
// once. These tests currently run one at a time, but parallelizing any of them
// would spawn a fresh, tens-of-megabytes process per test that the Windows
// Defender filter driver scans on start. Keep a ceiling so that cannot starve a
// small CI runner. Waiting for a slot happens before either timeout starts, so
// queueing never fails a test.
const nodeScriptMaxConcurrent = 4

var nodeScriptSlots = make(chan struct{}, nodeScriptMaxConcurrent)

// nodeOutput collects one stream and, for stderr, signals when the script's
// start marker arrives.
type nodeOutput struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	started chan struct{}
	once    sync.Once
}

func newNodeOutput(watchMarker bool) *nodeOutput {
	o := &nodeOutput{}
	if watchMarker {
		o.started = make(chan struct{})
	}
	return o
}

func (o *nodeOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.started != nil && bytes.Contains(p, []byte(nodeStartMarker)) {
		o.once.Do(func() { close(o.started) })
	}
	return o.buf.Write(p)
}

func (o *nodeOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// runNodeScript executes script with node and fails the test with the exit
// error, stdout and stderr if it does not succeed.
//
// The script is written to a temp file and passed as an argument instead of
// being piped through stdin. Node reads a stdin script until EOF before it
// executes anything, so a child that never sees EOF produces no output and no
// assertion failure - it just sits there until the harness kills it, which on
// Windows surfaces as a bare "exit status 1" after the full timeout. A file
// needs no EOF handshake and runs the same on every platform.
func runNodeScript(t testing.TB, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node required")
	}
	path := filepath.Join(t.TempDir(), "script.js")
	// The first line reports to stderr so a timeout can tell "node never got
	// to the script" apart from "the assertions blocked".
	payload := "process.stderr.write('" + nodeStartMarker + " ' + process.version + ' ' + process.execPath + '\\n');\n" + script
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("write node script: %v", err)
	}

	nodeScriptSlots <- struct{}{}
	defer func() { <-nodeScriptSlots }()

	stdout := newNodeOutput(false)
	stderr := newNodeOutput(true)
	cmd := exec.Command(node, path)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start node: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	startupTimer := time.NewTimer(nodeStartupTimeout)
	defer startupTimer.Stop()
	var execTimer *time.Timer
	var execC <-chan time.Time
	started := stderr.started
	for {
		select {
		case err := <-done:
			if execTimer != nil {
				execTimer.Stop()
			}
			if err == nil {
				return
			}
			t.Fatalf("node script failed: %v\nscript: %s\nstdout:\n%s\nstderr:\n%s",
				err, path, stdout.String(), stderr.String())
		case <-started:
			started = nil
			execTimer = time.NewTimer(nodeScriptTimeout)
			execC = execTimer.C
		case <-startupTimer.C:
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("node did not start the script within %s: %v\nscript: %s\nstdout:\n%s\nstderr:\n%s%s",
				nodeStartupTimeout, cmd.ProcessState, path, stdout.String(), stderr.String(), nodeTimeoutDetails(node, path))
		case <-execC:
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("node script started but did not finish within %s: %v\nscript: %s\nstdout:\n%s\nstderr:\n%s",
				nodeScriptTimeout, cmd.ProcessState, path, stdout.String(), stderr.String())
		}
	}
}

// nodeTimeoutDetails collects bounded, side-channel facts about a timed-out
// node run: whether node starts at all and whether the script even parses.
func nodeTimeoutDetails(node, path string) string {
	var b strings.Builder
	if info, err := os.Stat(path); err == nil {
		fmt.Fprintf(&b, "\nscript size: %d bytes", info.Size())
	}

	versionCtx, cancelVersion := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelVersion()
	version, versionErr := exec.CommandContext(versionCtx, node, "--version").CombinedOutput()
	fmt.Fprintf(&b, "\nnode --version: %q (err=%v)", strings.TrimSpace(string(version)), versionErr)

	checkCtx, cancelCheck := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelCheck()
	check, checkErr := exec.CommandContext(checkCtx, node, "--check", path).CombinedOutput()
	fmt.Fprintf(&b, "\nnode --check: %q (err=%v)", strings.TrimSpace(string(check)), checkErr)
	return b.String()
}

// jsStringLiteral renders s as a JavaScript string literal. Node tests that
// require() a file interpolate a filesystem path into the script source; a
// Windows path such as C:\a\b\peak-hours.js contains backslashes, so embedding
// it between raw quotes makes JavaScript read escape sequences (\a, \b) and the
// require fails with a mangled module name. JSON string quoting is valid
// JavaScript and leaves the path intact on every platform.
func jsStringLiteral(t testing.TB, s string) string {
	t.Helper()
	quoted, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("quote %q: %v", s, err)
	}
	return string(quoted)
}

func TestJSStringLiteralKeepsWindowsPathIntact(t *testing.T) {
	path := `C:\Users\runneradmin\AppData\Local\onWatch\internal\web\static\peak-hours.js`
	literal := jsStringLiteral(t, path)

	// JavaScript reads a lone backslash as an escape, so every one in the path
	// must appear doubled inside the literal.
	if got, want := strings.Count(literal, `\`), 2*strings.Count(path, `\`); got != want {
		t.Fatalf("literal %s has %d backslashes, want %d", literal, got, want)
	}
	var roundTrip string
	if err := json.Unmarshal([]byte(literal), &roundTrip); err != nil {
		t.Fatalf("literal %s is not a quoted string: %v", literal, err)
	}
	if roundTrip != path {
		t.Fatalf("round trip = %q, want %q", roundTrip, path)
	}
}
