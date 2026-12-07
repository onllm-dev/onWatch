package agent

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// sharedProjectsLogin lays out an orca-style profile whose projects dir is a
// symlink to ~/.claude/projects, so its sessions report transcript paths
// under ~/.claude. It returns the profile dir.
func sharedProjectsLogin(t *testing.T, logins *claudeLogins, uuid string) string {
	t.Helper()
	dir := filepath.Join(logins.home, "Library", "Application Support", "orca", "claude-profiles", "p1", "home")
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(logins.home, ".claude", "projects"), filepath.Join(dir, "projects")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeClaudeJSON(t, filepath.Join(dir, ".claude.json"), uuid, "Ann", "default_claude_max_5x")
	return dir
}

// knowProfile makes the router aware of a profile, as one sample whose
// transcript path names the profile dir (or ANTHROPIC_CONFIG_DIRS) does.
func knowProfile(t *testing.T, r *AnthropicAccountRouter, profile string) {
	t.Helper()
	if _, _, err := r.Resolve(filepath.Join(profile, "projects", "p", "session.jsonl")); err != nil {
		t.Fatalf("profile not resolvable: %v", err)
	}
}

// writeSession records a running session in a config dir, as Claude Code does
// in <dir>/sessions/<pid>.json.
func writeSession(t *testing.T, dir string, pid int, sessionID string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/tmp"}`, pid, sessionID)
	if err := os.WriteFile(filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", pid)), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

var timeZero time.Time

func newRouterForTest(t *testing.T) (*AnthropicAccountRouter, *store.Store) {
	t.Helper()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

// A profile that shares ~/.claude/projects reports transcripts under
// ~/.claude. The session id, listed in the profile's own sessions dir, still
// names the right login.
func TestAnthropicAccountRouter_SessionIDBeatsASharedTranscriptPath(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	profile := sharedProjectsLogin(t, logins, "uuid-max")
	writeSession(t, profile, 4242, "sess-max")
	writeSession(t, filepath.Join(logins.home, ".claude"), 4343, "sess-default")
	r, st := newRouterForTest(t)
	knowProfile(t, r, profile)

	id, isDefault, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript(), SessionID: "sess-max"}, timeZero)
	if err != nil || isDefault || id == st.AnthropicDefaultAccountID() {
		t.Fatalf("profile session = %d, default %v, err %v; want the profile's own account", id, isDefault, err)
	}
	if id2, isDefault, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript(), SessionID: "sess-default"}, timeZero); err != nil || !isDefault || id2 != st.AnthropicDefaultAccountID() {
		t.Fatalf("default session = %d, %v, %v; want the System default", id2, isDefault, err)
	}
}

// When a known login shares ~/.claude/projects and the session cannot be
// found, a transcript under ~/.claude could be either login's: the sample is
// dropped, never stored under a guess.
func TestAnthropicAccountRouter_AmbiguousSharedTranscriptIsDropped(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	profile := sharedProjectsLogin(t, logins, "uuid-max")
	writeSession(t, profile, 4242, "sess-max")
	r, _ := newRouterForTest(t)
	knowProfile(t, r, profile)

	_, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript(), SessionID: "sess-unknown"}, timeZero)
	if !errors.Is(err, errUnattributable) {
		t.Fatalf("err = %v, want an ambiguous sample dropped", err)
	}
}

// A sample without a transcript path or a known session is the System
// default's only while it is the only login onWatch knows.
func TestAnthropicAccountRouter_BareSampleNeedsASingleLogin(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	r, st := newRouterForTest(t)
	if id, isDefault, err := r.ResolveSample(statuslineOrigin{}, timeZero); err != nil || !isDefault || id != st.AnthropicDefaultAccountID() {
		t.Fatalf("single login: %d, %v, %v; want the System default", id, isDefault, err)
	}
	if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.profile(t, "p2", "uuid-other", "default_claude_ai")}, timeZero); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.ResolveSample(statuslineOrigin{}, timeZero); !errors.Is(err, errUnattributable) {
		t.Fatalf("err = %v, want a bare sample dropped once two logins are known", err)
	}
}

// Session records are read only as plain files: a symlink in sessions (for
// example to the *.key file beside it, which holds a peer token) is never
// followed, and an oversized record is skipped.
func TestAnthropicAccountRouter_SessionScanSkipsSymlinksAndHugeFiles(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	profile := sharedProjectsLogin(t, logins, "uuid-max")
	r, _ := newRouterForTest(t)
	knowProfile(t, r, profile)

	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"sessionId":"sess-linked"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(profile, "sessions", "9.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	huge := append([]byte(`{"sessionId":"sess-huge","pad":"`), make([]byte, sessionFileMaxBytes)...)
	for i := range huge[len(`{"sessionId":"sess-huge","pad":"`):] {
		huge[len(`{"sessionId":"sess-huge","pad":"`)+i] = 'x'
	}
	huge = append(huge, `"}`...)
	if err := os.WriteFile(filepath.Join(profile, "sessions", "10.json"), huge, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"sess-linked", "sess-huge"} {
		if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript(), SessionID: id}, timeZero); !errors.Is(err, errUnattributable) {
			t.Fatalf("%s: err = %v, want the record ignored (and the shared transcript left ambiguous)", id, err)
		}
	}
}
