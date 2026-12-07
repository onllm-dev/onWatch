package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// fakeLoginAPI stands in for the usage API and the config dirs' credentials.
type fakeLoginAPI struct {
	mu      sync.Mutex
	tokens  map[string]*api.AnthropicCredentials // by config dir
	calls   []string                             // tokens the API was called with
	err     error
	onFetch func()
}

func (f *fakeLoginAPI) readCreds(dir string) (*api.AnthropicCredentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.tokens[dir]; c != nil {
		cp := *c
		return &cp, nil
	}
	return nil, api.ErrAnthropicConfigDirNoCredentials
}

func (f *fakeLoginAPI) fetch(_ context.Context, token string) (*api.AnthropicQuotaResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, token)
	err, hook := f.err, f.onFetch
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	reset := time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339)
	resp, perr := api.ParseAnthropicResponse([]byte(fmt.Sprintf(`{
		"five_hour": {"utilization": 40, "resets_at": %q},
		"seven_day": {"utilization": 20, "resets_at": %q},
		"limits": [{"kind": "weekly_scoped", "group": "weekly", "percent": 12, "resets_at": %q,
			"is_active": false, "scope": {"model": {"id": null, "display_name": "Fable"}, "surface": null}}]
	}`, reset, reset, reset)))
	return resp, perr
}

func (f *fakeLoginAPI) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type pollerFixture struct {
	logins  *claudeLogins
	st      *store.Store
	router  *AnthropicAccountRouter
	poller  *AnthropicAccountPoller
	fake    *fakeLoginAPI
	now     time.Time
	maxDir  string
	maxID   int64
	maxPath string // its .claude.json
}

// newPollerFixture: the System default plus one orca profile signed in to a
// Max login, which a statusline sample has already made known.
func newPollerFixture(t *testing.T) *pollerFixture {
	t.Helper()
	logins := newClaudeLogins(t, "uuid-default")
	transcript := logins.profile(t, "p1", "uuid-max", "default_claude_max_5x")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := NewAnthropicAccountRouter(st, logger)
	maxID, isDefault, err := router.Resolve(transcript)
	if err != nil || isDefault {
		t.Fatalf("Resolve = %d, %v, %v", maxID, isDefault, err)
	}
	maxDir, _ := claudeConfigDirFromTranscript(transcript)
	fake := &fakeLoginAPI{tokens: map[string]*api.AnthropicCredentials{
		maxDir: {AccessToken: "max-token", RefreshToken: "max-refresh", ExpiresAt: time.Now().Add(6 * time.Hour)},
	}}
	f := &pollerFixture{logins: logins, st: st, router: router, fake: fake, now: time.Now(),
		maxDir: maxDir, maxID: maxID, maxPath: filepath.Join(maxDir, ".claude.json")}
	f.poller = NewAnthropicAccountPoller(router, logger, fake.readCreds, fake.fetch)
	f.poller.now = func() time.Time { return f.now }
	return f
}

func (f *pollerFixture) latest(t *testing.T, accountID int64) map[string]float64 {
	t.Helper()
	quotas, err := f.st.QueryAnthropicLatestPerQuotaForAccount(accountID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, q := range quotas {
		out[q.Name] = q.Utilization
	}
	return out
}

// The Max login's API-only quota (Weekly Fable) is recorded under the Max
// account, never under the System default, at the poller's own cadence.
func TestAnthropicAccountPollerRecordsAPIQuotasUnderTheirLogin(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()

	f.poller.pollDue(ctx)
	if f.fake.callCount() != 1 || f.fake.calls[0] != "max-token" {
		t.Fatalf("API calls = %v, want one with the Max login's token", f.fake.calls)
	}
	got := f.latest(t, f.maxID)
	if got["seven_day_scoped_fable"] != 12 || got["five_hour"] != 40 {
		t.Errorf("Max account = %v, want Fable 12 and five_hour 40", got)
	}
	if def := f.latest(t, f.st.AnthropicDefaultAccountID()); len(def) != 0 {
		t.Errorf("System default got %v from another login's API poll", def)
	}
	if c, _ := f.st.QueryActiveAnthropicCycleForAccount(f.maxID, "seven_day_scoped_fable"); c == nil {
		t.Error("the Max account's tracker did not open a Fable cycle")
	}

	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 1 {
		t.Errorf("API calls = %d before the interval passed, want 1", n)
	}
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 2 {
		t.Errorf("API calls = %d after the interval, want 2", n)
	}
}

// A token the API refuses or that has expired is waited out: onWatch never
// refreshes another login's token, and does not retry the same one.
func TestAnthropicAccountPollerWaitsOutBadTokens(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()

	f.fake.err = api.ErrAnthropicUnauthorized
	f.poller.pollDue(ctx)
	f.fake.err = nil
	for i := 0; i < 3; i++ {
		f.now = f.now.Add(anthropicLoginPollInterval)
		f.poller.pollDue(ctx)
	}
	if n := f.fake.callCount(); n != 1 {
		t.Fatalf("API calls = %d, want 1: a rejected token must not be retried", n)
	}
	// Claude Code refreshed the login: the new token is used.
	f.fake.mu.Lock()
	f.fake.tokens[f.maxDir] = &api.AnthropicCredentials{AccessToken: "max-token-2", ExpiresAt: f.now.Add(6 * time.Hour)}
	f.fake.mu.Unlock()
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 2 || f.fake.calls[1] != "max-token-2" {
		t.Fatalf("API calls = %v, want the refreshed token used once", f.fake.calls)
	}

	f.fake.mu.Lock()
	f.fake.tokens[f.maxDir] = &api.AnthropicCredentials{AccessToken: "max-token-3", ExpiresAt: f.now.Add(-time.Minute)}
	f.fake.mu.Unlock()
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 2 {
		t.Errorf("API calls = %d with an expired token, want none", n)
	}
}

func TestAnthropicAccountPollerBacksOffOnRateLimit(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()
	f.fake.err = api.ErrAnthropicRateLimited
	f.poller.pollDue(ctx)
	f.fake.err = nil
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 1 {
		t.Fatalf("API calls = %d one interval after a 429, want 1 (backing off)", n)
	}
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(ctx)
	if n := f.fake.callCount(); n != 2 {
		t.Errorf("API calls = %d after the backoff, want 2", n)
	}
}

// The response does not name its login. If the profile dir switched login
// while the request ran, the result is dropped rather than stored under
// either account.
func TestAnthropicAccountPollerDropsAResponseAcrossALoginSwitch(t *testing.T) {
	f := newPollerFixture(t)
	f.fake.onFetch = func() {
		writeClaudeJSON(t, f.maxPath, "uuid-other", "Ann", "default_claude_ai")
		later := time.Now().Add(time.Minute)
		os.Chtimes(f.maxPath, later, later)
	}
	f.poller.pollDue(context.Background())
	if got := f.latest(t, f.maxID); len(got) != 0 {
		t.Errorf("Max account got %v from a poll that finished after a login switch", got)
	}
	accounts, _ := f.st.QueryAnthropicAccounts()
	for _, a := range accounts {
		if a.ID != f.maxID && !a.IsDefault {
			if got := f.latest(t, a.ID); len(got) != 0 {
				t.Errorf("new login %d got %v from a request made with the old login's token", a.ID, got)
			}
		}
	}
}

// After a restart the login is still polled from the remembered dir, before
// any new statusline sample. A dir signed in to the System default's login,
// a removed dir and disabled polling are never polled.
func TestAnthropicAccountPollerAfterRestartAndSkips(t *testing.T) {
	f := newPollerFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	restarted := NewAnthropicAccountPoller(NewAnthropicAccountRouter(f.st, logger), logger, f.fake.readCreds, f.fake.fetch)
	restarted.pollingCheck = func() bool { return false }
	restarted.pollDue(context.Background())
	if n := f.fake.callCount(); n != 0 {
		t.Fatalf("API calls = %d with Anthropic polling disabled, want 0", n)
	}
	restarted.pollingCheck = nil
	restarted.pollDue(context.Background())
	if n := f.fake.callCount(); n != 1 {
		t.Fatalf("API calls = %d after a restart, want 1 from the remembered dir", n)
	}

	// The profile signs in to the System default's login: the main agent
	// polls that one, so the poller must not.
	writeClaudeJSON(t, f.maxPath, "uuid-default", "Ann", "default_claude_ai")
	later := time.Now().Add(time.Minute)
	os.Chtimes(f.maxPath, later, later)
	f.now = f.now.Add(anthropicLoginPollInterval)
	f.poller.pollDue(context.Background())
	if n := f.fake.callCount(); n != 1 {
		t.Errorf("API calls = %d for a dir signed in to the default login, want none", n)
	}

	if err := os.RemoveAll(f.maxDir); err != nil {
		t.Fatal(err)
	}
	if dirs := f.router.ConfigDirs(); len(dirs) != 0 {
		t.Errorf("ConfigDirs = %v after the profile was removed", dirs)
	}
}

type stoppingRunner struct{}

func (stoppingRunner) Run(context.Context) error { return fmt.Errorf("stopped") }

// Turning Anthropic off (or the default agent stopping) stops the poller too.
func TestAnthropicRunnerStopsThePollerWithTheAgent(t *testing.T) {
	f := newPollerFixture(t)
	f.poller.tick = time.Hour
	done := make(chan error, 1)
	go func() {
		done <- (&AnthropicRunner{Agent: stoppingRunner{}, Logins: f.poller}).Run(context.Background())
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "stopped" {
			t.Errorf("Run = %v, want the agent's error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the runner did not return after the default agent stopped: the poller kept it alive")
	}
}

// The poller is read-only by construction: it has no path to refresh, rotate
// or write another login's credentials.
func TestAnthropicAccountPollerHasNoTokenWritePath(t *testing.T) {
	src, err := os.ReadFile("anthropic_account_poller.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"RefreshAnthropicToken", "WriteAnthropicCredentials", "credsWriter", "SetToken", "add-generic-password", "delete-generic-password"} {
		if strings.Contains(string(src), forbidden) {
			t.Errorf("anthropic_account_poller.go mentions %s: other logins' tokens must only be read", forbidden)
		}
	}
}

// A /login to another account inside a profile dir can rewrite its identity
// before its token. Until the token changes too, a response is the previous
// account's and is not stored under the new one.
func TestAnthropicAccountPollerWaitsForTheNewTokenAfterASwitch(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()
	f.poller.pollDue(ctx) // the Max login, as before

	switchedAt := time.Now().Add(time.Minute)
	writeClaudeJSON(t, f.maxPath, "uuid-team", "Ann", "default_claude_team")
	if err := os.Chtimes(f.maxPath, switchedAt, switchedAt); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	f.poller.pollDue(ctx) // identity says Team, the token is still Max's
	teamID, _, err := f.router.ResolveDir(f.maxDir)
	if err != nil || teamID == f.maxID {
		t.Fatalf("team account = %d, %v", teamID, err)
	}
	if got := f.latest(t, teamID); len(got) != 0 {
		t.Fatalf("Team account got %v, polled with the Max login's token", got)
	}

	f.fake.mu.Lock()
	f.fake.tokens[f.maxDir] = &api.AnthropicCredentials{AccessToken: "team-token", ExpiresAt: time.Now().Add(6 * time.Hour)}
	f.fake.mu.Unlock()
	f.now = f.now.Add(time.Hour)
	f.poller.pollDue(ctx) // the new token is new: it must stand a moment first
	if got := f.latest(t, teamID); len(got) != 0 {
		t.Fatalf("Team account got %v the moment its token appeared", got)
	}
	f.now = f.now.Add(anthropicLoginSwitchGrace + time.Second)
	f.poller.pollDue(ctx)
	if got := f.latest(t, teamID); got["five_hour"] != 40 {
		t.Fatalf("Team account = %v, want its data once its token is in place", got)
	}
}

// A /login can write the new token before the identity file. A new token is
// used only after it has stood a moment with the login unchanged, so the
// next account's usage never lands under the previous one.
func TestAnthropicAccountPollerHoldsANewTokenUntilTheLoginSettles(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()
	f.poller.pollDue(ctx)
	before := f.fake.callCount()

	// Token first: B's token, identity still Max.
	f.fake.mu.Lock()
	f.fake.tokens[f.maxDir] = &api.AnthropicCredentials{AccessToken: "b-token", ExpiresAt: time.Now().Add(6 * time.Hour)}
	f.fake.mu.Unlock()
	f.now = f.now.Add(time.Hour)
	f.poller.pollDue(ctx)
	if f.fake.callCount() != before {
		t.Fatal("polled with a token that appeared under an unchanged login without waiting")
	}

	// The identity follows within the grace: B gets its own account.
	switchedAt := time.Now().Add(time.Minute)
	writeClaudeJSON(t, f.maxPath, "uuid-b", "Bea", "default_claude_ai")
	if err := os.Chtimes(f.maxPath, switchedAt, switchedAt); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(anthropicLoginSwitchGrace + time.Second)
	f.poller.pollDue(ctx)
	f.now = f.now.Add(anthropicLoginSwitchGrace + time.Second)
	f.poller.pollDue(ctx)
	bID, _, _ := f.router.ResolveDir(f.maxDir)
	if got := f.latest(t, bID); got["five_hour"] != 40 || bID == f.maxID {
		t.Fatalf("B account %d = %v, want its own data", bID, got)
	}
	calls := f.fake.calls
	for _, tok := range calls[before:] {
		if tok != "b-token" {
			t.Fatalf("calls after the switch = %v", calls[before:])
		}
	}
}

// A plain token refresh by Claude Code (same login) is stored once the new
// token has stood for the grace period.
func TestAnthropicAccountPollerAcceptsARefreshedTokenAfterTheGrace(t *testing.T) {
	f := newPollerFixture(t)
	ctx := context.Background()
	f.poller.pollDue(ctx)
	f.fake.mu.Lock()
	f.fake.tokens[f.maxDir] = &api.AnthropicCredentials{AccessToken: "max-token-2", ExpiresAt: time.Now().Add(6 * time.Hour)}
	f.fake.mu.Unlock()
	f.now = f.now.Add(time.Hour)
	f.poller.pollDue(ctx)
	n := f.fake.callCount()
	f.now = f.now.Add(anthropicLoginSwitchGrace + time.Second)
	f.poller.pollDue(ctx)
	if f.fake.callCount() != n+1 || f.fake.calls[n] != "max-token-2" {
		t.Fatalf("calls = %v, want the refreshed token used after the grace", f.fake.calls)
	}
}
