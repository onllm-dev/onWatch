package store

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// seedSyntheticAnthropic fills the store with days of 1-minute polls carrying
// quotas quota values each, every tenth one an API snapshot. It writes rows
// directly in one transaction so the full 8-day set stays fast to build.
func seedSyntheticAnthropic(t testing.TB, s *Store, days, quotas int) {
	t.Helper()
	names := []string{"five_hour", "seven_day", "seven_day_sonnet", "monthly_limit", "extra_usage",
		"q6", "q7", "q8", "q9", "q10"}[:quotas]
	now := time.Now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	snapStmt, err := tx.Prepare(`INSERT INTO anthropic_snapshots (captured_at, raw_json, quota_count, account_id) VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	qvStmt, err := tx.Prepare(`INSERT INTO anthropic_quota_values (snapshot_id, quota_name, utilization, resets_at) VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	n := days * 24 * 60
	for i := 0; i < n; i++ {
		at := now.Add(-time.Duration(n-i) * time.Minute).Format(time.RFC3339Nano)
		raw := `{"_source":"statusline","rate_limits":{}}`
		if i%10 == 0 {
			raw = `{"five_hour":{"utilization":12}}`
		}
		res, err := snapStmt.Exec(at, raw, len(names), s.AnthropicDefaultAccountID())
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		for _, q := range names {
			if _, err := qvStmt.Exec(id, q, float64(i%100), at); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// baseTableScan matches plan steps that scan a whole base table.
var baseTableScan = regexp.MustCompile(`^SCAN (s|qv|anthropic_snapshots|anthropic_quota_values)\b`)

// explainAnthropicLatestPerQuota returns the plan steps of the latest-per-quota query.
func explainAnthropicLatestPerQuota(t *testing.T, s *Store) []string {
	t.Helper()
	cutoff := time.Now().UTC().Add(-anthropicLatestPerQuotaLookback).Format(time.RFC3339Nano)
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+anthropicLatestPerQuotaSQL, cutoff, s.AnthropicDefaultAccountID())
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan = append(plan, detail)
	}
	return plan
}

// Regression test: the latest-per-quota read runs on every dashboard refresh.
// Measured on 8 days of 1-minute polls with 10 quotas (115k value rows), the
// ROW_NUMBER() form sorted every row in the window and scanned the snapshots
// table, taking 0.5-0.8s per call. The plan must use index searches only.
//
// Without ANALYZE statistics the plan does not depend on table size, so one
// day of polls keeps this test fast; it is checked again after ANALYZE.
func TestAnthropicStore_LatestPerQuota_PlanDoesNotSortOrScan(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "plan.db"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()
	seedSyntheticAnthropic(t, s, 1, 10)

	check := func(label string) {
		plan := explainAnthropicLatestPerQuota(t, s)
		walks := 0
		for i, step := range plan {
			if strings.HasPrefix(step, "SEARCH qv EXISTS") {
				walks++
			}
			if baseTableScan.MatchString(step) {
				t.Fatalf("%s: plan step %q scans a whole table; full plan:\n%q", label, step, plan)
			}
			// Only the final ORDER BY may sort: it sees one row per quota name.
			if strings.Contains(step, "TEMP B-TREE") && i != len(plan)-1 {
				t.Fatalf("%s: plan step %q sorts window rows; full plan:\n%q", label, step, plan)
			}
		}
		if walks != 1 {
			t.Fatalf("%s: the per-name walk appears %d times, want 1; full plan:\n%q", label, walks, plan)
		}
	}
	check("default statistics")
	if _, err := s.db.Exec("ANALYZE"); err != nil {
		t.Fatalf("ANALYZE: %v", err)
	}
	check("after ANALYZE")

	latest := latestAnthropicByName(t, s)
	if len(latest) != 5 { // q6..q10 are not known quota names and are hidden
		t.Fatalf("latest quotas = %d, want 5", len(latest))
	}
}

// "Latest" means the newest captured_at, not the newest insert. After a
// restart the agent re-inserts the statusline file it already stored, which
// is older than the API sample stored before the restart.
func TestAnthropicStore_LatestPerQuota_NewestCapturedAtBeatsNewestInsert(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Second)
	insertAnthropicSnapshotAt(t, s, now, `{"api":true}`, map[string]float64{"five_hour": 60})
	insertAnthropicSnapshotAt(t, s, now.Add(-2*time.Minute), `{"_source":"statusline"}`, map[string]float64{"five_hour": 55})

	got := latestAnthropicByName(t, s)["five_hour"]
	if got.Utilization != 60 || got.Source != "api" {
		t.Fatalf("five_hour = %+v, want the newer API sample (60, api)", got)
	}
}

// The source marker must match exactly: in a LIKE pattern "_" matches any
// character, so "Xsource" was read as a statusline marker.
func TestAnthropicStore_StatuslineSourceMarkerMatchesExactly(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	at := time.Now().UTC().Truncate(time.Second)
	insertAnthropicSnapshotAt(t, s, at, `{"Xsource":"statusline"}`, map[string]float64{"five_hour": 10})

	if got := latestAnthropicByName(t, s)["five_hour"]; got.Source != "api" {
		t.Fatalf("source = %q, want api for a snapshot without the exact marker", got.Source)
	}
	if _, ok, err := s.LastAnthropicAPISnapshot(); err != nil || !ok {
		t.Fatalf("LastAnthropicAPISnapshot = %v, %v; want the snapshot counted as API", ok, err)
	}

	// A real statusline snapshot is still recognised by both queries.
	insertAnthropicSnapshotAt(t, s, at.Add(time.Minute), `{"_source":"statusline","rate_limits":{}}`,
		map[string]float64{"five_hour": 20})
	if got := latestAnthropicByName(t, s)["five_hour"]; got.Source != "statusline" || got.Utilization != 20 {
		t.Fatalf("five_hour = %+v, want the statusline sample (20, statusline)", got)
	}
	last, ok, err := s.LastAnthropicAPISnapshot()
	if err != nil || !ok || !last.Equal(at) {
		t.Fatalf("LastAnthropicAPISnapshot = %v, %v, %v; want %v (the statusline row is not an API poll)", last, ok, err, at)
	}
}
