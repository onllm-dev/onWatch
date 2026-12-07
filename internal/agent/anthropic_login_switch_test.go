package agent

import (
	"context"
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

// switchClaudeLogin rewrites ~/.claude.json as a /login to uuid would, with a
// later mtime so the identity cache sees the change.
func switchClaudeLogin(t *testing.T, home, uuid, name, tier string, at time.Time) {
	t.Helper()
	path := filepath.Join(home, ".claude.json")
	writeClaudeJSON(t, path, uuid, name, tier)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// A statusline sample from ~/.claude right after a /login switch belongs to
// the account now signed in there, never to the previous one.
func TestAnthropicAccountRouter_LoginSwitchInClaudeDir(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

	a, isDefault, err := r.Resolve(logins.defaultTranscript())
	if err != nil || !isDefault {
		t.Fatalf("A = %d, %v, %v", a, isDefault, err)
	}
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	b, isDefault, err := r.Resolve(logins.defaultTranscript())
	if err != nil || !isDefault || b == a || b != st.AnthropicDefaultAccountID() {
		t.Fatalf("after /login: account %d (default %v, err %v), A = %d, store default %d; want B as the new default",
			b, isDefault, err, a, st.AnthropicDefaultAccountID())
	}
}

// The System default agent polling the usage API stores each account's data
// under that account across a /login switch in ~/.claude, with no statusline.
func TestAnthropicAgent_LoginSwitchKeepsHistoriesApart(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	var util atomic.Int32
	util.Store(30)
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(float64(util.Load()), 1)))
	}))
	defer usage.Close()

	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("token-a", logger, api.WithAnthropicBaseURL(usage.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))

	ag.poll(context.Background())
	a := st.AnthropicDefaultAccountID()

	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	util.Store(90)
	ag.poll(context.Background())
	b := st.AnthropicDefaultAccountID()
	if b == a {
		t.Fatalf("default stayed on A (%d) after the /login switch", a)
	}

	latest := func(id int64) float64 {
		t.Helper()
		snap, err := st.QueryLatestAnthropicForAccount(id)
		if err != nil || snap == nil {
			t.Fatalf("account %d latest = %v, %v", id, snap, err)
		}
		for _, q := range snap.Quotas {
			if q.Name == "five_hour" {
				return q.Utilization
			}
		}
		t.Fatalf("account %d has no five_hour", id)
		return 0
	}
	if got := latest(a); got != 30 {
		t.Fatalf("A's five_hour = %v, want its own 30", got)
	}
	if got := latest(b); got != 90 {
		t.Fatalf("B's five_hour = %v, want its own 90", got)
	}
	if c, _ := st.QueryActiveAnthropicCycleForAccount(a, "five_hour"); c == nil || c.PeakUtilization != 30 {
		t.Fatalf("A's cycle = %+v, want it untouched at 30", c)
	}
}

// A statusline sample written before a /login switch belongs to the previous
// account. It is dropped rather than stored under the account now signed in;
// a sample written after the switch is the new account's.
func TestAnthropicAccountRouter_DropsSamplesFromBeforeASwitch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, time.Now()); err != nil {
		t.Fatal(err)
	}
	switchAt := time.Now().Add(time.Minute)
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", switchAt)

	if id, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, switchAt.Add(-30*time.Second)); err == nil {
		t.Fatalf("sample from before the switch went to account %d, want it dropped", id)
	}
	b, isDefault, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, switchAt.Add(time.Second))
	if err != nil || !isDefault || b != st.AnthropicDefaultAccountID() {
		t.Fatalf("sample after the switch = %d, %v, %v; want the new default", b, isDefault, err)
	}
}

// A /login that lands while a usage API request is in flight makes the
// response ambiguous: the token used and the account signed in no longer
// match. It is discarded, and the next poll stores the new account's data.
func TestAnthropicAgent_DiscardsAPIResponseAcrossASwitch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	var switchDuring atomic.Bool
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if switchDuring.CompareAndSwap(true, false) {
			switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(40, 1)))
	}))
	defer usage.Close()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("token", logger, api.WithAnthropicBaseURL(usage.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))
	ag.syncDefaultLogin()
	a := st.AnthropicDefaultAccountID()

	switchDuring.Store(true)
	ag.poll(context.Background())
	if snap, _ := st.QueryLatestAnthropicForAccount(a); snap != nil {
		t.Fatalf("A got a response fetched across the switch: %+v", snap)
	}
	b := st.AnthropicDefaultAccountID()
	if b == a {
		t.Fatal("the switch was not noticed after the request")
	}
	if snap, _ := st.QueryLatestAnthropicForAccount(b); snap != nil {
		t.Fatalf("B got a response fetched across the switch: %+v", snap)
	}
	ag.poll(context.Background())
	if snap, _ := st.QueryLatestAnthropicForAccount(b); snap == nil {
		t.Fatal("the next poll stored nothing for B")
	}
}

// With an explicit ANTHROPIC_TOKEN the System default is that token's account,
// not whoever is signed in to ~/.claude, so a local /login must not move it.
func TestAnthropicAccountRouter_FixedDefaultIgnoresLocalSwitch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.SetFollowDefaultLogin(false)
	before := st.AnthropicDefaultAccountID()
	r.SyncDefault()
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	r.SyncDefault()
	if got := st.AnthropicDefaultAccountID(); got != before {
		t.Fatalf("default moved from %d to %d on a local /login with a fixed token", before, got)
	}
}

// A /login inside another config dir is noticed before its sample is judged:
// the first sample after the switch, if written before it, is dropped.
func TestAnthropicAccountRouter_DropsStaleSampleAfterSwitchInOtherDir(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	transcript := logins.profile(t, "p1", "uuid-a", "default_claude_ai")
	dir := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: transcript}, time.Now()); err != nil {
		t.Fatal(err)
	}
	switchAt := time.Now().Add(time.Minute)
	path := filepath.Join(dir, ".claude.json")
	writeClaudeJSON(t, path, "uuid-b", "Bob", "default_claude_max_5x")
	if err := os.Chtimes(path, switchAt, switchAt); err != nil {
		t.Fatal(err)
	}
	if id, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: transcript}, switchAt.Add(-10*time.Second)); err == nil {
		t.Fatalf("pre-switch sample went to account %d, want it dropped", id)
	}
}

// After a restart nothing is cached, so a sample older than the dir's
// identity file cannot be told apart from one written before a /login. It is
// dropped; the next sample is accepted.
func TestAnthropicAccountRouter_DropsSampleOlderThanIdentityAfterRestart(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-default")
	transcript := logins.profile(t, "p1", "uuid-b", "default_claude_ai")
	dir := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
	loginAt := time.Now().Add(-time.Minute)
	if err := os.Chtimes(filepath.Join(dir, ".claude.json"), loginAt, loginAt); err != nil {
		t.Fatal(err)
	}
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if id, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: transcript}, loginAt.Add(-10*time.Second)); err == nil {
		t.Fatalf("sample older than the login went to account %d, want it dropped", id)
	}
	if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: transcript}, time.Now()); err != nil {
		t.Fatalf("fresh sample: %v", err)
	}
}

// With an explicit token the System default keeps the account it first saw
// in ~/.claude. A later /login there gets its own account instead of being
// merged into the token's history.
func TestAnthropicAccountRouter_FixedDefaultSplitsALaterLocalLogin(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.SetFollowDefaultLogin(false)
	def := st.AnthropicDefaultAccountID()
	if id, isDefault, err := r.Resolve(logins.defaultTranscript()); err != nil || !isDefault || id != def {
		t.Fatalf("first sample = %d, %v, %v; want the default %d", id, isDefault, err, def)
	}
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	id, isDefault, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, time.Now().Add(2*time.Minute))
	if err != nil || isDefault || id == def {
		t.Fatalf("B's sample = %d, default %v, err %v; want B's own account, not the token's %d", id, isDefault, err, def)
	}
	if st.AnthropicDefaultAccountID() != def {
		t.Fatal("the System default moved with a fixed token")
	}
}

// ~/.claude.json can name the new account before Claude Code has written the
// new token. Until the token changes, a response is the previous account's
// and is not stored under the new one.
func TestAnthropicAgent_WaitsForTheNewTokenAfterASwitch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(40, 1)))
	}))
	defer usage.Close()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("tok-a", logger, api.WithAnthropicBaseURL(usage.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))
	var token atomic.Value
	token.Store("tok-a")
	ag.SetTokenRefresh(func() string { return token.Load().(string) })

	ag.poll(context.Background())
	a := st.AnthropicDefaultAccountID()
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	ag.poll(context.Background())
	b := st.AnthropicDefaultAccountID()
	if b == a {
		t.Fatal("switch not noticed")
	}
	if snap, _ := st.QueryLatestAnthropicForAccount(b); snap != nil {
		t.Fatal("B got a response fetched with A's token")
	}
	token.Store("tok-b")
	ag.poll(context.Background())                                                 // the new token must stand a moment first
	ag.externalTokenAt = time.Now().Add(-anthropicLoginSwitchGrace - time.Second) // ...and has now
	ag.poll(context.Background())
	if snap, _ := st.QueryLatestAnthropicForAccount(b); snap == nil {
		t.Fatal("B got nothing once its token was in place")
	}
}

// While waiting for a new login's token, a token onWatch rotates itself is
// still the previous account's: only a token Claude Code writes ends the wait.
func TestAnthropicAgent_OwnRefreshDoesNotEndTheWait(t *testing.T) {
	ag := NewAnthropicAgent(api.NewAnthropicClient("tok-a", slog.Default()), nil, nil, time.Minute, nil, nil)
	ag.SetCredentialsWriter(func(string, string, int) error { return nil })
	ag.lastToken = "tok-a"
	ag.awaitingToken = true
	ag.switchedFromToken = "tok-a"

	ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "tok-a2", RefreshToken: "r2", ExpiresIn: 3600}, "tok-a")

	if !ag.awaitingToken || ag.switchedFromToken != ag.lastToken {
		t.Fatalf("awaiting=%v from=%q last=%q; an own refresh must keep waiting", ag.awaitingToken, ag.switchedFromToken, ag.lastToken)
	}
}

// A normal restart with one login: ~/.claude.json is rewritten by Claude Code
// all the time, so its mtime is no switch boundary. A sample older than it is
// still the System default's when the login there is the one recorded.
func TestAnthropicAccountRouter_RestartKeepsDefaultSamplesWithoutASwitch(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.EnsureAnthropicAccount("uuid-a", "Ann (Pro)", true); err != nil {
		t.Fatal(err)
	}
	touched := time.Now()
	if err := os.Chtimes(filepath.Join(logins.home, ".claude.json"), touched, touched); err != nil {
		t.Fatal(err)
	}
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	id, isDefault, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, touched.Add(-time.Minute))
	if err != nil || !isDefault || id != st.AnthropicDefaultAccountID() {
		t.Fatalf("sample = %d, %v, %v; want the System default kept after a plain restart", id, isDefault, err)
	}
}

// A /login made while onWatch was stopped is a switch: a sample older than it
// is the previous account's and is dropped.
func TestAnthropicAccountRouter_RestartDropsSamplesFromBeforeASwitchWhileStopped(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-b")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.EnsureAnthropicAccount("uuid-a", "Ann (Pro)", true); err != nil {
		t.Fatal(err)
	}
	switchedAt := time.Now()
	if err := os.Chtimes(filepath.Join(logins.home, ".claude.json"), switchedAt, switchedAt); err != nil {
		t.Fatal(err)
	}
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if id, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, switchedAt.Add(-time.Minute)); err == nil {
		t.Fatalf("pre-switch sample went to account %d, want it dropped", id)
	}
}

// Before the default agent has noticed a /login in ~/.claude, another dir
// signed in to the new account is not the System default's: the default is
// still the previous account until the switch is recorded.
func TestAnthropicAccountRouter_OtherDirBeforeTheSwitchIsRecorded(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	other := logins.profile(t, "p1", "uuid-b", "default_claude_max_5x")
	r, st := newRouterForTest(t)
	r.SyncDefault()
	a := st.AnthropicDefaultAccountID()
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))

	id, isDefault, err := r.ResolveDir(filepath.Dir(filepath.Dir(filepath.Dir(other))))
	if err != nil || isDefault || id == a {
		t.Fatalf("other dir = %d, default %v, err %v; want B's own account, not A %d", id, isDefault, err, a)
	}
}

// If recording the switch fails, samples are dropped rather than stored under
// the account that was the System default before it.
func TestAnthropicAccountRouter_FailedSwitchFailsClosed(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	r, st := newRouterForTest(t)
	r.SyncDefault()
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	st.Close() // every store write now fails

	if _, _, err := r.ResolveSample(statuslineOrigin{TranscriptPath: logins.defaultTranscript()}, time.Now().Add(2*time.Minute)); err == nil {
		t.Fatal("a sample was attributed although the switch could not be recorded")
	}
	if err := r.SyncDefault(); err == nil {
		t.Fatal("SyncDefault reported success although the switch could not be recorded")
	}
}

// A new token in ~/.claude's credentials can be a /login whose identity file
// is not written yet. The System default does not store a reading made with
// it until it has stood for the grace period with the login unchanged.
func TestAnthropicAgent_HoldsANewStoredTokenForTheGrace(t *testing.T) {
	newClaudeLogins(t, "uuid-a")
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(40, 1)))
	}))
	defer usage.Close()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("tok-a", logger, api.WithAnthropicBaseURL(usage.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))
	var token atomic.Value
	token.Store("tok-a")
	ag.SetTokenRefresh(func() string { return token.Load().(string) })

	count := func() int {
		points, _ := st.QueryAnthropicUtilizationSeriesForAccount(st.AnthropicDefaultAccountID(), "five_hour", time.Now().Add(-time.Hour))
		return len(points)
	}
	ag.poll(context.Background())
	if count() != 1 {
		t.Fatalf("first poll stored %d snapshots, want 1 (the first token read is not a change)", count())
	}
	token.Store("tok-b")
	ag.poll(context.Background())
	if count() != 1 {
		t.Fatalf("stored a reading made with a token that just appeared (%d snapshots)", count())
	}
	ag.externalTokenAt = time.Now().Add(-anthropicLoginSwitchGrace - time.Second)
	ag.poll(context.Background())
	if count() != 2 {
		t.Fatalf("after the grace the reading was not stored (%d snapshots)", count())
	}
}

// Token first, then identity: B's token appears while ~/.claude still names
// A, then the identity follows. B's readings are stored under B once its
// token has stood for the grace, not held until some later refresh.
func TestAnthropicAgent_TokenFirstLoginIsNotStarved(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicResponse(40, 1)))
	}))
	defer usage.Close()
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := api.NewAnthropicClient("tok-a", logger, api.WithAnthropicBaseURL(usage.URL+"/api/oauth/usage"))
	ag := NewAnthropicAgent(client, st, tracker.NewAnthropicTracker(st, logger), time.Minute, logger, nil)
	ag.SetAccountRouter(NewAnthropicAccountRouter(st, logger))
	var token atomic.Value
	token.Store("tok-a")
	ag.SetTokenRefresh(func() string { return token.Load().(string) })

	ag.poll(context.Background()) // A, stored
	token.Store("tok-b")          // B's token first
	ag.poll(context.Background()) // held: the token is new
	switchClaudeLogin(t, logins.home, "uuid-b", "Bob", "default_claude_max_5x", time.Now().Add(time.Minute))
	ag.poll(context.Background()) // the switch is recorded
	ag.externalTokenAt = time.Now().Add(-anthropicLoginSwitchGrace - time.Second)
	ag.poll(context.Background())

	b := st.AnthropicDefaultAccountID()
	if points, _ := st.QueryAnthropicUtilizationSeriesForAccount(b, "five_hour", time.Now().Add(-time.Hour)); len(points) == 0 {
		t.Fatal("B got no readings: waiting for a token other than its own")
	}
}
