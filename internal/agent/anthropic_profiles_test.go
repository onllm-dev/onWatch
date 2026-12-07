package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

func TestNormalizeAnthropicAccountName(t *testing.T) {
	cases := map[string]struct {
		want string
		ok   bool
	}{
		"WORK":       {"work", true},
		" personal ": {"personal", true},
		"team_2":     {"team_2", true},
		"a-b":        {"a-b", true},
		"":           {"", false},
		"default":    {"", false},
		"DEFAULT":    {"", false},
		"../x":       {"", false},
		"with space": {"", false},
		"_lead":      {"", false},
	}
	for in, tc := range cases {
		got, ok := NormalizeAnthropicAccountName(in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeAnthropicAccountName(%q) = %q,%v want %q,%v", in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSeedAnthropicProfilesFromEnv_WritesAndPreservesRotation(t *testing.T) {
	dir := t.TempDir()
	env := []string{
		"ANTHROPIC_TOKEN=primary-should-be-ignored",
		"ANTHROPIC_TOKEN_WORK=work-access",
		"ANTHROPIC_REFRESH_TOKEN_WORK=work-refresh",
		"ANTHROPIC_TOKEN_SIDE=side-access",
		"ANTHROPIC_TOKEN_BAD NAME=x",
		"ANTHROPIC_TOKEN_EMPTY=",
		"ANTHROPIC_SOURCE=auto",
	}
	names := SeedAnthropicProfilesFromEnv(dir, env, nil)
	if len(names) != 2 || names[0] != "side" || names[1] != "work" {
		t.Fatalf("names = %v, want [side work]", names)
	}

	workPath := filepath.Join(dir, "work.json")
	creds := ReadAnthropicProfileCredentials(workPath)
	if creds == nil || creds.AccessToken != "work-access" || creds.RefreshToken != "work-refresh" {
		t.Fatalf("unexpected work creds: %+v", creds)
	}
	if !creds.ExpiresAt.IsZero() {
		t.Fatalf("seeded expiry should be unknown, got %v", creds.ExpiresAt)
	}
	if side := ReadAnthropicProfileCredentials(filepath.Join(dir, "side.json")); side == nil || side.RefreshToken != "" {
		t.Fatalf("unexpected side creds: %+v", side)
	}
	// Windows has no Unix permission bits; the file is private by its ACL.
	if info, err := os.Stat(workPath); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		t.Fatalf("profile file must be private, got %v (err %v)", info.Mode().Perm(), err)
	}

	// Simulate an OAuth rotation, then a restart with the same env.
	if err := WriteAnthropicProfileCredentials(workPath, "rotated-access", "rotated-refresh", 3600); err != nil {
		t.Fatal(err)
	}
	SeedAnthropicProfilesFromEnv(dir, env, nil)
	creds = ReadAnthropicProfileCredentials(workPath)
	if creds.AccessToken != "rotated-access" || creds.RefreshToken != "rotated-refresh" {
		t.Fatalf("restart must keep rotated tokens, got %+v", creds)
	}
	if creds.ExpiresAt.IsZero() || creds.ExpiresIn <= 0 {
		t.Fatalf("rotated expiry should be set, got %v", creds.ExpiresAt)
	}

	// Changing the env value re-seeds the file.
	env[1] = "ANTHROPIC_TOKEN_WORK=new-access"
	SeedAnthropicProfilesFromEnv(dir, env, nil)
	creds = ReadAnthropicProfileCredentials(workPath)
	if creds.AccessToken != "new-access" || creds.RefreshToken != "work-refresh" {
		t.Fatalf("changed env should re-seed, got %+v", creds)
	}
}

func TestWriteAnthropicProfileCredentials_PreservesOtherFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acct.json")
	orig := `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r","expiresAt":1,"scopes":["user:inference"],"subscriptionType":"max"},"other":42}`
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteAnthropicProfileCredentials(path, "a2", "r2", 60); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["other"].(float64) != 42 {
		t.Fatalf("top-level field lost: %s", data)
	}
	oauth := raw["claudeAiOauth"].(map[string]interface{})
	if oauth["accessToken"] != "a2" || oauth["refreshToken"] != "r2" || oauth["subscriptionType"] != "max" {
		t.Fatalf("oauth not updated correctly: %s", data)
	}
}

func TestLoadAnthropicProfiles_FiltersInvalid(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("work.json", `{"claudeAiOauth":{"accessToken":"x"}}`)
	write("alpha.json", `{"claudeAiOauth":{"accessToken":"y"}}`)
	write("empty.json", `{"claudeAiOauth":{"accessToken":""}}`)
	write("Upper.json", `{"claudeAiOauth":{"accessToken":"z"}}`)
	write("default.json", `{"claudeAiOauth":{"accessToken":"z"}}`)
	write("broken.json", `{`)
	write("notes.txt", `x`)

	profiles := LoadAnthropicProfiles(dir, nil)
	if len(profiles) != 2 || profiles[0].Name != "alpha" || profiles[1].Name != "work" {
		t.Fatalf("profiles = %+v", profiles)
	}
	if LoadAnthropicProfiles(filepath.Join(dir, "missing"), nil) != nil {
		t.Fatal("missing dir should yield nil")
	}
}

// A profile symlinked to a Claude login's own credentials would let a profile
// agent spend that login's one-time refresh token and sign Claude Code out.
// Only regular files are profiles.
func TestLoadAnthropicProfiles_SkipsSymlinks(t *testing.T) {
	login := filepath.Join(t.TempDir(), ".credentials.json")
	if err := os.WriteFile(login, []byte(`{"claudeAiOauth":{"accessToken":"cc","refreshToken":"cc-r"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(login, filepath.Join(dir, "linked.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := LoadAnthropicProfiles(dir, nil); len(got) != 0 {
		t.Fatalf("profiles = %+v, want the symlinked file ignored", got)
	}
}

// A copied credentials file is often world-readable; the tokens in it must not
// stay readable by other local users.
func TestLoadAnthropicProfiles_MakesProfilesPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	dir := filepath.Join(t.TempDir(), AnthropicProfilesDirName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "work.json")
	if err := os.WriteFile(path, []byte(`{"claudeAiOauth":{"accessToken":"x"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadAnthropicProfiles(dir, nil); len(got) != 1 {
		t.Fatalf("profiles = %+v, want work", got)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s mode = %v (err %v), want %v", filepath.Base(p), info.Mode().Perm(), err, want)
		}
	}
}

// A profile copied from a Claude login on this machine holds that login's
// current token. onWatch refreshing it would sign Claude Code out of the login,
// and the login is tracked already, so the profile is skipped.
func TestSkipLocalLoginProfiles(t *testing.T) {
	dir := t.TempDir()
	for name, token := range map[string]string{"copied": "cc-access", "orca": "orca-access", "work": "work-access"} {
		body := `{"claudeAiOauth":{"accessToken":"` + token + `"}}`
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := SkipLocalLoginProfiles(LoadAnthropicProfiles(dir, nil), []string{"cc-access", "", "orca-access"}, nil)
	if len(got) != 1 || got[0].Name != "work" {
		t.Fatalf("profiles = %+v, want only work", got)
	}
}

// Two people's logins usually share a display name; the plan in a copied
// Claude Code credentials file tells them apart in the account picker.
func TestAnthropicProfileLabel_AddsThePlan(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"max5":  `{"claudeAiOauth":{"accessToken":"a","subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`,
		"pro":   `{"claudeAiOauth":{"accessToken":"a","subscriptionType":"pro"}}`,
		"plain": `{"claudeAiOauth":{"accessToken":"a"}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"max5": "max5 (Max 5x)", "pro": "pro (Pro)", "plain": "plain"}
	for _, prof := range LoadAnthropicProfiles(dir, nil) {
		if got := anthropicProfileLabel(prof); got != want[prof.Name] {
			t.Errorf("label(%s) = %q, want %q", prof.Name, got, want[prof.Name])
		}
	}
}

// profileFixture writes one profile file and returns it with a store.
func profileFixture(t *testing.T, body string) (AnthropicAccountProfile, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "work.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return AnthropicAccountProfile{Name: "work", Path: path}, st
}

func TestAnthropicProfileAgent_StoresUnderItsOwnAccount(t *testing.T) {
	testhome.SetTestHome(t, t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer work-access" {
			t.Errorf("usage API called with %q, want the profile's token", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":42,"resets_at":"2099-01-01T00:00:00Z"}}`))
	}))
	defer srv.Close()

	prof, st := profileFixture(t, `{"claudeAiOauth":{"accessToken":"work-access","subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}}`)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ag, tr, err := NewAnthropicProfileAgent(prof, st, time.Minute, logger, api.WithAnthropicBaseURL(srv.URL))
	if err != nil {
		t.Fatalf("NewAnthropicProfileAgent: %v", err)
	}
	if tr == nil {
		t.Fatal("profile agent has no tracker")
	}
	if ag.interval < anthropicLoginPollInterval {
		t.Fatalf("interval = %v, want at least %v to stay inside the usage API's per-token limit", ag.interval, anthropicLoginPollInterval)
	}
	if ag.statuslinePath != "" || ag.sm != nil || ag.claudeCodeRunning() {
		t.Fatal("a profile agent must not use the statusline, sessions or the Claude Code guard")
	}
	ag.poll(context.Background())

	id := ag.AccountID()
	if id <= 0 || id == st.AnthropicDefaultAccountID() {
		t.Fatalf("profile account id = %d, want its own row", id)
	}
	got, err := st.QueryLatestAnthropicForAccount(id)
	if err != nil || got == nil || len(got.Quotas) != 1 || got.Quotas[0].Utilization != 42 {
		t.Fatalf("profile snapshot = %+v, err %v", got, err)
	}
	if def, _ := st.QueryLatestAnthropicForAccount(st.AnthropicDefaultAccountID()); def != nil {
		t.Fatalf("System default got the profile's snapshot: %+v", def)
	}
	if c, _ := st.QueryActiveAnthropicCycleForAccount(id, "five_hour"); c == nil {
		t.Fatal("profile account has no cycle")
	}
	accounts, _ := st.QueryAnthropicAccounts()
	var label string
	for _, a := range accounts {
		if a.ID == id {
			label = a.Label
		}
	}
	if label != "work (Max 20x)" {
		t.Fatalf("account label = %q, want %q", label, "work (Max 20x)")
	}

	// Building it again (a restart) reuses the same account row.
	again, _, err := NewAnthropicProfileAgent(prof, st, time.Minute, logger)
	if err != nil || again.AccountID() != id {
		t.Fatalf("restart account id = %d (err %v), want %d", again.AccountID(), err, id)
	}
}

// A rate-limited profile account is refreshed with its own refresh token, and
// the rotated pair lands in its profile file only. Claude Code's credentials
// must stay untouched: writing another account's tokens there would sign the
// local Claude Code into that account.
func TestAnthropicProfileAgent_RotatesTokensIntoItsProfileOnly(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	ccPath := filepath.Join(home, ".claude", ".credentials.json")
	writeSavedOAuth(t, ccPath, "cc-access", "cc-refresh")

	var gotRefresh atomic.Value
	oauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]string
		if json.Unmarshal(body, &req) != nil {
			if v, err := url.ParseQuery(string(body)); err == nil {
				req = map[string]string{"refresh_token": v.Get("refresh_token")}
			}
		}
		gotRefresh.Store(req["refresh_token"])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"work-new","refresh_token":"work-refresh-new","expires_in":28800}`))
	}))
	defer oauth.Close()
	api.SetOAuthURLForTest(oauth.URL)
	t.Cleanup(func() { api.SetOAuthURLForTest(api.AnthropicOAuthTokenURL) })

	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer work-old" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":7,"resets_at":"2099-01-01T00:00:00Z"}}`))
	}))
	defer usage.Close()

	prof, st := profileFixture(t, `{"claudeAiOauth":{"accessToken":"work-old","refreshToken":"work-refresh-old","subscriptionType":"pro"},"keep":true}`)
	ag, _, err := NewAnthropicProfileAgent(prof, st, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)), api.WithAnthropicBaseURL(usage.URL))
	if err != nil {
		t.Fatal(err)
	}
	ag.poll(context.Background())

	if got, _ := gotRefresh.Load().(string); got != "work-refresh-old" {
		t.Fatalf("OAuth refresh used %q, want the profile's own refresh token", got)
	}
	creds := ReadAnthropicProfileCredentials(prof.Path)
	if creds == nil || creds.AccessToken != "work-new" || creds.RefreshToken != "work-refresh-new" {
		t.Fatalf("profile after rotation = %+v, want the new pair", creds)
	}
	if cc, _ := readSavedOAuth(t, ccPath); cc.AccessToken != "cc-access" || cc.RefreshToken != "cc-refresh" {
		t.Fatalf("Claude Code credentials changed to %+v", cc)
	}
	if snap, _ := st.QueryLatestAnthropicForAccount(ag.AccountID()); snap == nil {
		t.Fatal("no snapshot after the refreshed retry")
	}
}

// An unsaved refreshed pair is saved later by retryPendingSave. For a profile
// account that save must go to its own writer, never to Claude Code's
// credentials.
func TestAnthropicAgent_PendingSaveUsesTheAccountsWriter(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	ccPath := filepath.Join(home, ".claude", ".credentials.json")
	writeSavedOAuth(t, ccPath, "cc-access", "cc-refresh")

	ag := NewAnthropicAgent(api.NewAnthropicClient("old", slog.Default()), nil, nil, time.Minute, nil, nil)
	var saved []string
	ag.SetCredentialsWriter(func(access, refresh string, _ int) error {
		saved = append(saved, access+"/"+refresh)
		return nil
	})
	ag.pendingAccessToken = "pending-access"
	ag.pendingRefreshToken = "pending-refresh"
	ag.pendingExpiresAt = time.Now().Add(time.Hour)

	ag.retryPendingSave()

	if len(saved) != 1 || saved[0] != "pending-access/pending-refresh" {
		t.Fatalf("writer got %v, want the pending pair once", saved)
	}
	if cc, _ := readSavedOAuth(t, ccPath); cc.AccessToken != "cc-access" {
		t.Fatalf("Claude Code credentials changed to %+v", cc)
	}
	if ag.pendingRefreshToken != "" {
		t.Fatal("pending pair not cleared after a successful save")
	}
}

func TestAnthropicAgent_AccountKey(t *testing.T) {
	ag := NewAnthropicAgent(api.NewAnthropicClient("t", slog.Default()), nil, nil, time.Minute, nil, nil)
	if got := ag.accountKey(); got != "" {
		t.Fatalf("System default account key = %q, want empty so its alerts and poll status keep their keys", got)
	}
	ag.SetAccount(7, "work (Max)", "")
	if got := ag.accountKey(); got != "7" {
		t.Fatalf("account key = %q, want 7", got)
	}
}

type countingRunner struct{ runs atomic.Int32 }

func (c *countingRunner) Run(ctx context.Context) error {
	c.runs.Add(1)
	<-ctx.Done()
	return nil
}

// Profile-only setups (for example Docker with ANTHROPIC_TOKEN_<NAME>) have no
// System default agent; the runner still runs every profile agent.
func TestAnthropicRunner_RunsProfilesWithoutADefaultAgent(t *testing.T) {
	a, b := &countingRunner{}, &countingRunner{}
	r := &AnthropicRunner{Profiles: []AgentRunner{a, b}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for a.runs.Load() == 0 || b.runs.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("profile agents were not started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop")
	}
}

// A profile is read as a plain file every time, not only when it is first
// found: replacing it later with a symlink (say, to a Claude login's own
// credentials) does not hand that login's tokens to the profile agent.
func TestReadAnthropicProfileCredentials_RefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	login := filepath.Join(dir, "login.json")
	if err := os.WriteFile(login, []byte(`{"claudeAiOauth":{"accessToken":"cc","refreshToken":"cc-r"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "work.json")
	if err := os.Symlink(login, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if creds := ReadAnthropicProfileCredentials(path); creds != nil {
		t.Fatalf("read %+v through a symlink", creds)
	}
}

// A profiles dir that is itself a symlink is not used.
func TestLoadAnthropicProfiles_RefusesASymlinkedDir(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "work.json"), []byte(`{"claudeAiOauth":{"accessToken":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), AnthropicProfilesDirName)
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := LoadAnthropicProfiles(link, nil); len(got) != 0 {
		t.Fatalf("profiles = %+v, want none from a symlinked dir", got)
	}
}

// Two profiles holding the same tokens would each spend the same one-time
// refresh token. Only the first (by name) is kept.
func TestDropDuplicateAnthropicProfiles(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"alpha": `{"claudeAiOauth":{"accessToken":"a1","refreshToken":"shared"}}`,
		"beta":  `{"claudeAiOauth":{"accessToken":"b1","refreshToken":"shared"}}`,
		"gamma": `{"claudeAiOauth":{"accessToken":"a1","refreshToken":"g"}}`,
		"delta": `{"claudeAiOauth":{"accessToken":"d1","refreshToken":"d"}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := DropDuplicateAnthropicProfiles(LoadAnthropicProfiles(dir, nil), nil)
	var names []string
	for _, p := range got {
		names = append(names, p.Name)
	}
	if len(names) != 2 || names[0] != "alpha" || names[1] != "delta" {
		t.Fatalf("profiles = %v, want alpha and delta", names)
	}
}

// A profile sharing a refresh token with a Claude login on this machine is
// skipped at startup, and the refresh guard refuses to spend it later (the
// overlap can appear after startup).
func TestAnthropicProfileRefreshTokenOverlap(t *testing.T) {
	dir := t.TempDir()
	write := func(name, access, refresh string) {
		t.Helper()
		body := `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `"}}`
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("work", "w-access", "cc-refresh")
	write("solo", "s-access", "s-refresh")
	profiles := LoadAnthropicProfiles(dir, nil)
	kept := SkipLocalLoginProfiles(profiles, []string{"cc-access", "cc-refresh"}, nil)
	if len(kept) != 1 || kept[0].Name != "solo" {
		t.Fatalf("kept = %+v, want only solo", kept)
	}

	var solo AnthropicAccountProfile
	for _, p := range profiles {
		if p.Name == "solo" {
			solo = p
		}
	}
	local := []string{"cc-access", "cc-refresh"}
	guard := AnthropicProfileRefreshGuard(solo, profiles, func() []string { return local }, nil)
	if !guard("") {
		t.Fatal("guard refused a profile that shares nothing")
	}
	local = append(local, "s-refresh") // a local login now holds the same token
	if guard("") {
		t.Fatal("guard allowed spending a refresh token a local login holds")
	}
	write("other", "o-access", "s-refresh2")
	local = []string{"cc-access"}
	write("work", "w-access", "s-refresh") // another profile now holds it
	if guard("") {
		t.Fatal("guard allowed spending a refresh token another profile holds")
	}
}

// A refresh that finishes after another writer stored a different login (a
// /login, or a replaced profile file) does not overwrite it: the stored pair
// wins and the agent switches to it.
func TestAnthropicAgent_RefreshDoesNotOverwriteANewerLogin(t *testing.T) {
	ag := NewAnthropicAgent(api.NewAnthropicClient("access-a", slog.Default()), nil, nil, time.Minute, nil, nil)
	var writes int
	ag.SetCredentialsWriter(func(string, string, int) error { writes++; return nil })
	ag.SetCredentialsRefresh(func() *api.AnthropicCredentials {
		return &api.AnthropicCredentials{AccessToken: "access-b", RefreshToken: "refresh-b"}
	})
	ag.lastToken = "access-a"

	ag.applyRefreshedTokens(&api.OAuthTokenResponse{AccessToken: "access-a2", RefreshToken: "refresh-a2", ExpiresIn: 3600}, "access-a")

	if writes != 0 {
		t.Fatalf("writer called %d times, want the newer stored login left alone", writes)
	}
	if ag.lastToken != "access-b" {
		t.Fatalf("lastToken = %q, want the stored login's", ag.lastToken)
	}
}

// Seeding never writes through a symlinked profiles dir.
func TestSeedAnthropicProfilesFromEnv_RefusesASymlinkedDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), AnthropicProfilesDirName)
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if names := SeedAnthropicProfilesFromEnv(link, []string{"ANTHROPIC_TOKEN_WORK=secret"}, nil); len(names) != 0 {
		t.Fatalf("seeded %v through a symlinked dir", names)
	}
	if entries, _ := os.ReadDir(real); len(entries) != 0 {
		t.Fatalf("seeding wrote %d files into the symlink's target", len(entries))
	}
}

// The guard checks the exact refresh token about to be spent, and refuses
// when the profile cannot be read.
func TestAnthropicProfileRefreshGuard_ChecksTheTokenSpent(t *testing.T) {
	dir := t.TempDir()
	write := func(name, access, refresh string) {
		t.Helper()
		body := `{"claudeAiOauth":{"accessToken":"` + access + `","refreshToken":"` + refresh + `"}}`
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("work", "w-access", "w-refresh")
	write("other", "o-access", "o-refresh")
	profiles := LoadAnthropicProfiles(dir, nil)
	var work AnthropicAccountProfile
	for _, p := range profiles {
		if p.Name == "work" {
			work = p
		}
	}
	guard := AnthropicProfileRefreshGuard(work, profiles, func() []string { return []string{"cc-refresh"} }, nil)
	if !guard("w-refresh") || !guard("") {
		t.Fatal("guard refused the profile's own token")
	}
	if guard("cc-refresh") {
		t.Fatal("guard allowed spending a local login's refresh token")
	}
	if guard("o-access") {
		t.Fatal("guard allowed a token another profile holds as its access token")
	}
	if err := os.Remove(work.Path); err != nil {
		t.Fatal(err)
	}
	if guard("") {
		t.Fatal("guard allowed a refresh although the profile could not be read")
	}
}

// Without ANTHROPIC_TOKEN_<NAME> nothing is created.
func TestSeedAnthropicProfilesFromEnv_NoSeedCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), AnthropicProfilesDirName)
	SeedAnthropicProfilesFromEnv(dir, []string{"ANTHROPIC_TOKEN=x", "HOME=/tmp"}, nil)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("profiles dir created without a seed (err %v)", err)
	}
}
