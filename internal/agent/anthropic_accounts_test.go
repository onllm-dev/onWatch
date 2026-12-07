package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// claudeLogins lays out a fake machine: the System default config dir
// (~/.claude, identity in ~/.claude.json) and orca-style profile dirs, each
// with its own .claude.json and a session transcript.
type claudeLogins struct {
	home string
}

func newClaudeLogins(t *testing.T, defaultUUID string) *claudeLogins {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude", "projects", "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeClaudeJSON(t, filepath.Join(home, ".claude.json"), defaultUUID, "Ann", "default_claude_ai")
	return &claudeLogins{home: home}
}

func writeClaudeJSON(t *testing.T, path, uuid, name, tier string) {
	t.Helper()
	body := `{"numStartups":3}`
	if uuid != "" {
		body = fmt.Sprintf(`{"numStartups":3,"oauthAccount":{"accountUuid":%q,"displayName":%q,"emailAddress":"ann@example.com","organizationRateLimitTier":%q}}`, uuid, name, tier)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// profile creates a config dir signed in to uuid ("" for none) and returns a
// transcript path inside it.
func (c *claudeLogins) profile(t *testing.T, id, uuid, tier string) string {
	t.Helper()
	dir := filepath.Join(c.home, "Library", "Application Support", "orca", "claude-profiles", id, "home")
	if err := os.MkdirAll(filepath.Join(dir, "projects", "-Users-me-proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if uuid != "" {
		writeClaudeJSON(t, filepath.Join(dir, ".claude.json"), uuid, "Ann", tier)
	}
	return filepath.Join(dir, "projects", "-Users-me-proj", "session.jsonl")
}

func (c *claudeLogins) defaultTranscript() string {
	return filepath.Join(c.home, ".claude", "projects", "p", "session.jsonl")
}

func TestClaudeConfigDirFromTranscript(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	transcript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")
	dir, ok := claudeConfigDirFromTranscript(transcript)
	want := canonicalDir(filepath.Dir(filepath.Dir(filepath.Dir(transcript))))
	if !ok || dir != want {
		t.Fatalf("dir = %q, %v; want %q", dir, ok, want)
	}
	if dir, ok := claudeConfigDirFromTranscript(logins.defaultTranscript()); !ok || dir != canonicalDir(filepath.Join(logins.home, ".claude")) {
		t.Fatalf("default transcript dir = %q, %v", dir, ok)
	}
	for _, bad := range []string{"", "/tmp/no-projects-ancestor/x.jsonl", filepath.Join(logins.home, "gone", "projects", "p", "x.jsonl")} {
		if dir, ok := claudeConfigDirFromTranscript(bad); ok {
			t.Errorf("%q: got %q, want unattributable", bad, dir)
		}
	}
}

func TestAnthropicAccountRouterResolve(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	maxTranscript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")
	sameAsDefault := logins.profile(t, "p2", "uuid-default", "default_claude_ai")
	noIdentity := logins.profile(t, "p3", "", "")

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defaultID := st.AnthropicDefaultAccountID()

	if id, isDefault, err := r.Resolve(logins.defaultTranscript()); err != nil || !isDefault || id != defaultID {
		t.Fatalf("default transcript = %d, %v, %v", id, isDefault, err)
	}
	maxID, isDefault, err := r.Resolve(maxTranscript)
	if err != nil || isDefault || maxID == defaultID {
		t.Fatalf("Max profile = %d, %v, %v", maxID, isDefault, err)
	}
	if id, _, _ := r.Resolve(maxTranscript); id != maxID {
		t.Fatalf("Max profile resolved to %d then %d", maxID, id)
	}
	if id, isDefault, _ := r.Resolve(sameAsDefault); !isDefault || id != defaultID {
		t.Errorf("profile signed in to the default login = %d, %v; want the default account", id, isDefault)
	}
	dirID, isDefault, err := r.Resolve(noIdentity)
	if err != nil || isDefault || dirID == maxID || dirID == defaultID {
		t.Errorf("profile without oauthAccount = %d, %v, %v; want its own account", dirID, isDefault, err)
	}
	// No transcript_path and no session: with other logins known it could be
	// any of them, so it is dropped (a single login keeps it, see
	// TestAnthropicAccountRouter_BareSampleNeedsASingleLogin).
	if id, _, err := r.Resolve(""); !errors.Is(err, errUnattributable) {
		t.Errorf("payload without transcript = %d, %v; want it dropped", id, err)
	}
	// A transcript under a removed profile dir cannot be placed: never the
	// default, never a guess.
	gone := filepath.Join(logins.home, "removed-profile", "projects", "p", "s.jsonl")
	if id, _, err := r.Resolve(gone); !errors.Is(err, errUnattributable) {
		t.Errorf("removed profile dir = %d, %v; want errUnattributable", id, err)
	}

	accounts, err := st.QueryAnthropicAccounts()
	if err != nil {
		t.Fatal(err)
	}
	labels := map[int64]string{}
	for _, a := range accounts {
		labels[a.ID] = a.Label
	}
	if labels[defaultID] != "Ann (Pro)" || labels[maxID] != "Ann (Max 5x)" {
		t.Errorf("labels = %v, want Ann (Pro) and Ann (Max 5x)", labels)
	}
	for _, l := range labels {
		if l == "" || filepath.IsAbs(l) || containsAt(l) {
			t.Errorf("label %q must be a plain name, never an email or path", l)
		}
	}
}

// A /login switch inside one profile dir is seen by the very next sample. A
// .claude.json caught mid-write keeps the identity already known; one that was
// never readable creates no account.
func TestAnthropicAccountRouterIdentityChanges(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	transcript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")
	identityPath := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(transcript))), ".claude.json")

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	maxID, _, err := r.Resolve(transcript)
	if err != nil {
		t.Fatal(err)
	}

	touch := func(path string, at time.Time) {
		t.Helper()
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeClaudeJSON(t, identityPath, "uuid-team", "Ann", "default_claude_team")
	touch(identityPath, time.Now().Add(time.Minute))
	teamID, isDefault, err := r.Resolve(transcript)
	if err != nil || isDefault || teamID == maxID {
		t.Fatalf("after /login in the same dir = %d, %v, %v; want a new account, not Max %d", teamID, isDefault, err, maxID)
	}

	if err := os.WriteFile(identityPath, []byte(`{"oauthAccount":{"accountUu`), 0o600); err != nil {
		t.Fatal(err)
	}
	touch(identityPath, time.Now().Add(2*time.Minute))
	if id, _, err := r.Resolve(transcript); err != nil || id != teamID {
		t.Errorf("half-written .claude.json = %d, %v; want the known account %d", id, err, teamID)
	}

	before, _ := st.QueryAnthropicAccounts()
	broken := logins.profile(t, "p2", "", "")
	brokenIdentity := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(broken))), ".claude.json")
	if err := os.WriteFile(brokenIdentity, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, _, err := r.Resolve(broken); !errors.Is(err, errUnattributable) {
		t.Errorf("never-readable .claude.json = %d, %v; want errUnattributable", id, err)
	}
	if after, _ := st.QueryAnthropicAccounts(); len(after) != len(before) {
		t.Errorf("accounts %d -> %d: an unreadable login must not create an account", len(before), len(after))
	}
}

func containsAt(s string) bool {
	for _, r := range s {
		if r == '@' {
			return true
		}
	}
	return false
}

// A fresh statusline written by another login's session is stored under that
// account. The System default keeps its own history, gets no sample it did
// not produce, and no extra API poll is made for it.
func TestAnthropicAgentStoresOtherLoginStatuslineUnderItsAccount(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	maxTranscript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")

	var apiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(anthropicResponse(12, 5)))
	}))
	defer server.Close()

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("test-token", logger, api.WithAnthropicBaseURL(server.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.statuslineStaleness = statuslineStalenessDefault
	ag.SetAPIPollCycleInterval(0) // the hybrid API poll is never due here
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))

	reset := time.Now().Add(2 * time.Hour).Unix()
	ag.statuslinePath = writeStatusline(t, fmt.Sprintf(
		`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":81,"resets_at":%d}}}`, maxTranscript, reset))
	ag.poll(context.Background())
	ag.poll(context.Background()) // unchanged file: stored once

	if n := apiCalls.Load(); n != 0 {
		t.Errorf("API calls = %d, want 0: another login's statusline must not trigger a poll for the default", n)
	}
	if latest, _ := st.QueryLatestAnthropic(); latest != nil {
		t.Fatalf("default account got %+v from another login's statusline", latest)
	}
	accounts, _ := st.QueryAnthropicAccounts()
	var maxID int64
	for _, a := range accounts {
		if !a.IsDefault {
			maxID = a.ID
		}
	}
	latest, err := st.QueryLatestAnthropicForAccount(maxID)
	if err != nil || latest == nil || len(latest.Quotas) != 1 || latest.Quotas[0].Utilization != 81 {
		t.Fatalf("Max account latest = %+v, %v", latest, err)
	}
	if c, _ := st.QueryActiveAnthropicCycleForAccount(maxID, "five_hour"); c == nil {
		t.Error("Max account has no five_hour cycle: its tracker did not run")
	}
	count, _, _, _ := st.QueryAnthropicRangeStatsForAccount(maxID, time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour))
	if count != 1 {
		t.Errorf("Max account snapshots = %d, want 1 (the unchanged file is stored once)", count)
	}

	// A sample from a profile dir that no longer exists is dropped: it lands
	// on no account and does not count as the default's statusline.
	gone := filepath.Join(logins.home, "removed-profile", "projects", "p", "s.jsonl")
	ag.statuslinePath = writeStatusline(t, fmt.Sprintf(
		`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":55,"resets_at":%d}}}`, gone, reset))
	ag.poll(context.Background())
	if latest, _ := st.QueryLatestAnthropic(); latest != nil {
		t.Fatalf("default account got %+v from an unattributable sample", latest)
	}
	if after, _ := st.QueryAnthropicAccounts(); len(after) != len(accounts) {
		t.Errorf("accounts %d -> %d after an unattributable sample", len(accounts), len(after))
	}
	if n := apiCalls.Load(); n != 0 {
		t.Errorf("API calls = %d after an unattributable sample, want 0", n)
	}

	// The default login's own session still lands on the default account.
	ag.statuslinePath = writeStatusline(t, fmt.Sprintf(
		`{"transcript_path":%q,"rate_limits":{"five_hour":{"used_percentage":9,"resets_at":%d}}}`, logins.defaultTranscript(), reset))
	ag.poll(context.Background())
	if latest, _ := st.QueryLatestAnthropic(); latest == nil || latest.Quotas[0].Utilization != 9 {
		t.Fatalf("default account latest = %+v, want 9%%", latest)
	}
	if latest, _ := st.QueryLatestAnthropicForAccount(maxID); latest.Quotas[0].Utilization != 81 {
		t.Errorf("Max account changed to %+v by the default login's sample", latest.Quotas)
	}
}
