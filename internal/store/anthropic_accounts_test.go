package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

// A database from before multi-account: Anthropic tables without account_id,
// and Codex already owning provider_accounts id 1. Opening it must move every
// existing Anthropic row to the real default Anthropic account, whose id is
// not 1. Rows an older build writes later (account_id left at 0) are adopted
// by the default account on the next open, since older builds track only it.
func TestAnthropicAccountMigrationBackfillsToRealDefaultID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE provider_accounts (id INTEGER PRIMARY KEY AUTOINCREMENT, provider TEXT NOT NULL, name TEXT NOT NULL, created_at TEXT NOT NULL, metadata TEXT, UNIQUE(provider, name))`,
		`INSERT INTO provider_accounts (id, provider, name, created_at) VALUES (1, 'codex', 'default', '2026-01-01T00:00:00Z')`,
		`CREATE TABLE anthropic_snapshots (id INTEGER PRIMARY KEY AUTOINCREMENT, captured_at TEXT NOT NULL, raw_json TEXT NOT NULL DEFAULT '', quota_count INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE anthropic_quota_values (id INTEGER PRIMARY KEY AUTOINCREMENT, snapshot_id INTEGER NOT NULL, quota_name TEXT NOT NULL, utilization REAL NOT NULL, resets_at TEXT)`,
		`CREATE TABLE anthropic_reset_cycles (id INTEGER PRIMARY KEY AUTOINCREMENT, quota_name TEXT NOT NULL, cycle_start TEXT NOT NULL, cycle_end TEXT, resets_at TEXT, peak_utilization REAL NOT NULL DEFAULT 0, total_delta REAL NOT NULL DEFAULT 0)`,
		`INSERT INTO anthropic_snapshots (captured_at, raw_json, quota_count) VALUES ('` + time.Now().UTC().Format(time.RFC3339Nano) + `', '{}', 1)`,
		`INSERT INTO anthropic_quota_values (snapshot_id, quota_name, utilization) VALUES (1, 'five_hour', 42)`,
		`INSERT INTO anthropic_reset_cycles (quota_name, cycle_start) VALUES ('five_hour', '` + time.Now().UTC().Format(time.RFC3339Nano) + `')`,
	} {
		if _, err := old.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	old.Close()

	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defaultID := s.AnthropicDefaultAccountID()
	if defaultID <= 1 {
		t.Fatalf("default anthropic account id = %d, want a real row other than Codex's 1", defaultID)
	}
	for _, table := range []string{"anthropic_snapshots", "anthropic_reset_cycles"} {
		var other int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE account_id <> ?`, defaultID).Scan(&other); err != nil {
			t.Fatal(err)
		}
		if other != 0 {
			t.Errorf("%s: %d rows not on the default account", table, other)
		}
	}
	latest, err := s.QueryLatestAnthropic()
	if err != nil || latest == nil || len(latest.Quotas) != 1 || latest.Quotas[0].Utilization != 42 {
		t.Fatalf("latest after migration = %+v, %v", latest, err)
	}
	if latest.AccountID != defaultID {
		t.Errorf("latest.AccountID = %d, want %d", latest.AccountID, defaultID)
	}

	// An older build run against this database after the upgrade writes rows
	// without account_id (the column default, 0). Reopening with this build
	// must not hide them.
	if _, err := s.db.Exec(`INSERT INTO anthropic_snapshots (captured_at, raw_json, quota_count) VALUES (?, '{}', 0)`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO anthropic_reset_cycles (quota_name, cycle_start) VALUES ('seven_day', ?)`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.AnthropicDefaultAccountID() != defaultID {
		t.Fatalf("default id changed across opens: %d -> %d", defaultID, s.AnthropicDefaultAccountID())
	}
	for _, table := range []string{"anthropic_snapshots", "anthropic_reset_cycles"} {
		var placeholder int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE account_id = 0`).Scan(&placeholder); err != nil {
			t.Fatal(err)
		}
		if placeholder != 0 {
			t.Errorf("%s: %d rows from an older build left on account 0 after reopen", table, placeholder)
		}
	}
	if c, _ := s.QueryActiveAnthropicCycle("seven_day"); c == nil {
		t.Error("the older build's seven_day cycle is not on the default account")
	}
}

// A quota only one plan has (Weekly Fable on Max) stays on that account: the
// other account's latest-per-quota, latest snapshot and cycles never show it.
func TestAnthropicPlanOnlyQuotaStaysOnItsAccount(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pro, err := s.EnsureAnthropicAccount("uuid-pro", "Pro", true)
	if err != nil {
		t.Fatal(err)
	}
	maxID, err := s.EnsureAnthropicAccount("uuid-max", "Max", false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reset := now.Add(3 * time.Hour)
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: now.Add(-time.Minute), AccountID: pro, Quotas: []api.AnthropicQuota{
		{Name: "five_hour", Utilization: 10, ResetsAt: &reset},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: now, AccountID: maxID, Quotas: []api.AnthropicQuota{
		{Name: "five_hour", Utilization: 70, ResetsAt: &reset},
		{Name: "seven_day_scoped_fable", Utilization: 30, ResetsAt: &reset},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAnthropicCycleForAccount(maxID, "seven_day_scoped_fable", now, &reset); err != nil {
		t.Fatal(err)
	}

	names := func(accountID int64) map[string]float64 {
		latest, err := s.QueryAnthropicLatestPerQuotaForAccount(accountID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]float64{}
		for _, q := range latest {
			out[q.Name] = q.Utilization
		}
		return out
	}
	if got := names(pro); len(got) != 1 || got["five_hour"] != 10 {
		t.Errorf("Pro latest per quota = %v, want only five_hour at 10", got)
	}
	if got := names(maxID); got["five_hour"] != 70 || got["seven_day_scoped_fable"] != 30 {
		t.Errorf("Max latest per quota = %v", got)
	}
	// The default-account wrapper is the Pro account, even though Max wrote last.
	if latest, _ := s.QueryLatestAnthropic(); latest == nil || latest.Quotas[0].Utilization != 10 {
		t.Errorf("QueryLatestAnthropic = %+v, want Pro's 10%%", latest)
	}
	if c, _ := s.QueryActiveAnthropicCycleForAccount(pro, "seven_day_scoped_fable"); c != nil {
		t.Error("Pro has a Fable cycle")
	}
	if c, _ := s.QueryActiveAnthropicCycleForAccount(maxID, "seven_day_scoped_fable"); c == nil {
		t.Error("Max lost its Fable cycle")
	}
}

// The login behind an account can change plan (or ~/.claude can be signed in
// to another login). A quota the newest API poll no longer reports, whose own
// window has already ended, is gone: it must not linger as a card. A quota
// the newest poll merely omits while its window still runs is kept.
func TestAnthropicLatestPerQuotaDropsQuotaTheNewestAPIPollNoLongerReports(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	ended := now.Add(-20 * time.Hour)
	running := now.Add(2 * 24 * time.Hour)
	fiveReset := now.Add(2 * time.Hour)
	for _, snap := range []*api.AnthropicSnapshot{
		{CapturedAt: now.Add(-30 * time.Hour), RawJSON: `{}`, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: 50, ResetsAt: &fiveReset},
			{Name: "seven_day_scoped_fable", Utilization: 0, ResetsAt: &ended},
			{Name: "seven_day_sonnet", Utilization: 12, ResetsAt: &running},
		}},
		{CapturedAt: now.Add(-time.Hour), RawJSON: `{}`, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: 30, ResetsAt: &fiveReset},
		}},
		// A statusline sample never carries API-only quotas, so it says
		// nothing about them.
		{CapturedAt: now.Add(-time.Minute), RawJSON: `{"_source":"statusline"}`, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: 31, ResetsAt: &fiveReset},
		}},
	} {
		if _, err := s.InsertAnthropicSnapshot(snap); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := s.QueryAnthropicLatestPerQuota()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, q := range latest {
		got[q.Name] = q.Utilization
	}
	if _, ok := got["seven_day_scoped_fable"]; ok {
		t.Errorf("Weekly Fable is still shown after the newest API poll dropped it and its window ended: %v", got)
	}
	if got["seven_day_sonnet"] != 12 || got["five_hour"] != 31 {
		t.Errorf("latest = %v, want five_hour 31 and the still-running Sonnet bucket", got)
	}
}

func TestRememberAnthropicConfigDir(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < maxAnthropicConfigDirs+2; i++ {
		if err := s.RememberAnthropicConfigDir("/p/" + itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RememberAnthropicConfigDir("/p/" + itoa(maxAnthropicConfigDirs+1)); err != nil {
		t.Fatal(err)
	}
	dirs, err := s.AnthropicConfigDirs()
	if err != nil || len(dirs) != maxAnthropicConfigDirs {
		t.Fatalf("dirs = %d, %v; want the newest %d", len(dirs), err, maxAnthropicConfigDirs)
	}
	if dirs[0] != "/p/2" || dirs[len(dirs)-1] != "/p/"+itoa(maxAnthropicConfigDirs+1) {
		t.Errorf("dirs = %v..%v: the oldest must go first and a repeat must not be added", dirs[0], dirs[len(dirs)-1])
	}
}

func itoa(n int) string { return fmt.Sprint(n) }

func TestEnsureAnthropicAccountIdentity(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	def, err := s.EnsureAnthropicAccount("uuid-a", "Alice", true)
	if err != nil || def != s.AnthropicDefaultAccountID() {
		t.Fatalf("default = %d, %v", def, err)
	}
	// Another config dir signed in to the System default's account maps to it.
	if id, err := s.EnsureAnthropicAccount("uuid-a", "Alice", false); err != nil || id != def {
		t.Errorf("same login as default = %d, %v; want %d", id, err, def)
	}
	b1, err := s.EnsureAnthropicAccount("uuid-b", "Bob", false)
	if err != nil || b1 == def {
		t.Fatalf("second login = %d, %v", b1, err)
	}
	// Two dirs with one login share a row; a new label updates it.
	b2, err := s.EnsureAnthropicAccount("uuid-b", "Bob Max", false)
	if err != nil || b2 != b1 {
		t.Fatalf("same login again = %d, %v; want %d", b2, err, b1)
	}
	if _, err := s.EnsureAnthropicAccount("", "", false); err == nil {
		t.Error("an empty identity must be refused, never merged into an arbitrary account")
	}
	accounts, err := s.QueryAnthropicAccounts()
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	if !accounts[0].IsDefault || accounts[0].Name != "default" || accounts[0].Label != "Alice" {
		t.Errorf("first account = %+v, want the System default", accounts[0])
	}
	if accounts[1].ID != b1 || accounts[1].Label != "Bob Max" || accounts[1].Name == "default" {
		t.Errorf("second account = %+v", accounts[1])
	}
	// Codex's default row is untouched and still id 1.
	var codexName string
	if err := s.db.QueryRow(`SELECT name FROM provider_accounts WHERE id = 1`).Scan(&codexName); err != nil || codexName != "default" {
		t.Errorf("provider_accounts id 1 = %q, %v", codexName, err)
	}
}

// A /login to another account in ~/.claude must not merge that account's
// usage into the first one's history. The System default follows whoever is
// signed in to ~/.claude, each account keeps its own row, and switching back
// returns to the first row. The choice survives a restart.
func TestAnthropicDefaultFollowsTheLoginInClaudeDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "onwatch.db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.EnsureAnthropicAccount("uuid-a", "Ann (Pro)", true)
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Now().UTC().Add(3 * time.Hour)
	insert := func(util float64) {
		t.Helper()
		if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: time.Now().UTC(), RawJSON: `{}`,
			Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: util, ResetsAt: &reset}}}); err != nil {
			t.Fatal(err)
		}
	}
	insert(10)

	b, err := s.EnsureAnthropicAccount("uuid-b", "Bob (Max 5x)", true)
	if err != nil {
		t.Fatal(err)
	}
	if b == a || s.AnthropicDefaultAccountID() != b {
		t.Fatalf("after /login to B: default = %d, B = %d, A = %d; want B as its own default row", s.AnthropicDefaultAccountID(), b, a)
	}
	insert(70)
	if got, _ := s.QueryLatestAnthropicForAccount(a); got == nil || got.Quotas[0].Utilization != 10 {
		t.Fatalf("A's latest = %+v, want its own 10%%", got)
	}
	if got, _ := s.QueryLatestAnthropicForAccount(b); got == nil || got.Quotas[0].Utilization != 70 {
		t.Fatalf("B's latest = %+v, want its own 70%%", got)
	}
	accounts, _ := s.QueryAnthropicAccounts()
	if len(accounts) != 2 || accounts[0].ID != b || !accounts[0].IsDefault || accounts[1].ID != a || accounts[1].IsDefault {
		t.Fatalf("accounts = %+v, want B (default) first, then A", accounts)
	}
	if accounts[1].Label != "Ann (Pro)" {
		t.Fatalf("A's label = %q, the switch must not relabel it", accounts[1].Label)
	}

	s.Close()
	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.AnthropicDefaultAccountID() != b {
		t.Fatalf("after restart default = %d, want B %d", s.AnthropicDefaultAccountID(), b)
	}
	if back, err := s.EnsureAnthropicAccount("uuid-a", "Ann (Pro)", true); err != nil || back != a || s.AnthropicDefaultAccountID() != a {
		t.Fatalf("switching back = %d (err %v), default %d; want A %d", back, err, s.AnthropicDefaultAccountID(), a)
	}
}

// A quota is idle when every cycle overlapping the period was at 0% and the
// earliest of them started before the period: it has been tracked, unused,
// for at least that long.
func TestQueryAnthropicIdleQuotas(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	acct := s.AnthropicDefaultAccountID()
	now := time.Now().UTC()
	cycle := func(name string, start time.Time, end *time.Time, peak float64) {
		t.Helper()
		if _, err := s.CreateAnthropicCycleForAccount(acct, name, start, nil); err != nil {
			t.Fatal(err)
		}
		if end != nil {
			if err := s.CloseAnthropicCycleForAccount(acct, name, *end, peak, 0); err != nil {
				t.Fatal(err)
			}
		} else if err := s.UpdateAnthropicCycleForAccount(acct, name, peak, 0); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-40 * 24 * time.Hour)
	mid := now.Add(-25 * 24 * time.Hour)
	cycle("idle", old, &mid, 0)
	cycle("idle", mid, nil, 0)
	usedEnd := now.Add(-30 * 24 * time.Hour)
	cycle("used_long_ago", old, &usedEnd, 50) // used, but before the period
	cycle("used_long_ago", usedEnd, nil, 0)
	cycle("used_lately", old, nil, 4)
	cycle("new", now.Add(-5*24*time.Hour), nil, 0)

	idle, err := s.QueryAnthropicIdleQuotasForAccount(acct, 21*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !idle["idle"] || !idle["used_long_ago"] || idle["used_lately"] || idle["new"] {
		t.Fatalf("idle = %v, want idle and used_long_ago only", idle)
	}
}

// The period boundary is compared as time, not as text: a used cycle that
// ended a fraction of a second before the period does not keep the quota
// visible, and one that ended inside it does.
func TestQueryAnthropicIdleQuotas_ExactBoundary(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	acct := s.AnthropicDefaultAccountID()
	now := time.Date(2026, 12, 7, 10, 0, 0, 500_000_000, time.UTC)
	cutoff := now.Add(-21 * 24 * time.Hour) // ...T10:00:00.5Z
	add := func(name string, start, end time.Time, peak float64) {
		t.Helper()
		if _, err := s.CreateAnthropicCycleForAccount(acct, name, start, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseAnthropicCycleForAccount(acct, name, end, peak, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateAnthropicCycleForAccount(acct, name, end, nil); err != nil {
			t.Fatal(err)
		}
	}
	longAgo := cutoff.Add(-10 * 24 * time.Hour)
	add("before", longAgo, cutoff.Truncate(time.Second), 50) // ends at ...T10:00:00Z, before the cutoff
	add("inside", longAgo, cutoff.Add(time.Second), 50)

	idle, err := s.queryAnthropicIdleQuotasAt(acct, now, 21*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !idle["before"] || idle["inside"] {
		t.Fatalf("idle = %v, want before idle and inside visible", idle)
	}
}

// Rows an older onWatch writes after a downgrade have no account; they are
// the login signed in to ~/.claude, which is the saved System default, not
// necessarily the row named "default".
func TestAnthropicDowngradeRowsGoToTheSavedDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "onwatch.db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureAnthropicAccount("uuid-a", "A", true); err != nil {
		t.Fatal(err)
	}
	b, err := s.EnsureAnthropicAccount("uuid-b", "B", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO anthropic_snapshots (captured_at, raw_json, quota_count, account_id) VALUES (?, '{}', 0, 0)`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var owner int64
	if err := s.db.QueryRow(`SELECT account_id FROM anthropic_snapshots ORDER BY id DESC LIMIT 1`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != b {
		t.Fatalf("downgrade row went to %d, want the saved default B %d", owner, b)
	}
}
