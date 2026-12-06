package store

import (
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

func insertAnthropicSnapshotAt(t *testing.T, s *Store, at time.Time, rawJSON string, quotas map[string]float64) {
	t.Helper()
	snap := &api.AnthropicSnapshot{CapturedAt: at, RawJSON: rawJSON}
	for name, utilization := range quotas {
		snap.Quotas = append(snap.Quotas, api.AnthropicQuota{Name: name, Utilization: utilization})
	}
	if _, err := s.InsertAnthropicSnapshot(snap); err != nil {
		t.Fatalf("InsertAnthropicSnapshot: %v", err)
	}
}

func latestAnthropicByName(t *testing.T, s *Store) map[string]AnthropicLatestQuota {
	t.Helper()
	latest, err := s.QueryAnthropicLatestPerQuota()
	if err != nil {
		t.Fatalf("QueryAnthropicLatestPerQuota: %v", err)
	}
	byName := make(map[string]AnthropicLatestQuota, len(latest))
	for _, q := range latest {
		byName[q.Name] = q
	}
	return byName
}

// Regression test: API-only quotas (sonnet, scoped models, extra usage) arrive
// only on hybrid API polls. A long statusline-only stretch must not push their
// last value out of the read window.
func TestAnthropicStore_LatestPerQuota_KeepsAPIOnlyQuotaOutsideSnapshotWindow(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Second)
	// Oldest insert: the only snapshot carrying the API-only quota.
	insertAnthropicSnapshotAt(t, s, now.Add(-time.Hour), `{"api":true}`,
		map[string]float64{"five_hour": 10, "seven_day_sonnet": 42})
	// More than 50 newer statusline snapshots follow. The old MAX(id)-50 window
	// dropped the API-only quota above.
	for i := 0; i < 60; i++ {
		insertAnthropicSnapshotAt(t, s, now.Add(-time.Duration(60-i)*time.Minute),
			`{"_source":"statusline"}`,
			map[string]float64{"five_hour": float64(20 + i), "seven_day": float64(i)})
	}

	byName := latestAnthropicByName(t, s)
	got, ok := byName["seven_day_sonnet"]
	if !ok {
		t.Fatal("API-only quota seven_day_sonnet was dropped by the statusline snapshot window")
	}
	if got.Utilization != 42 {
		t.Fatalf("seven_day_sonnet utilization = %v, want 42", got.Utilization)
	}
	if got.Source != "api" {
		t.Fatalf("seven_day_sonnet source = %q, want api", got.Source)
	}
	if five, ok := byName["five_hour"]; !ok || five.Utilization != 79 {
		t.Fatalf("five_hour = %+v, want the newest statusline value 79", five)
	}
}

// A quota that disappears after a plan change must not ghost forever. The
// recency bound is the longest Anthropic window (7 days) plus a margin.
func TestAnthropicStore_LatestPerQuota_DropsQuotaOlderThanRecencyWindow(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Second)
	insertAnthropicSnapshotAt(t, s, now.Add(-9*24*time.Hour), `{"api":true}`,
		map[string]float64{"extra_usage": 55})
	insertAnthropicSnapshotAt(t, s, now, `{"api":true}`,
		map[string]float64{"five_hour": 30})

	byName := latestAnthropicByName(t, s)
	if _, ok := byName["extra_usage"]; ok {
		t.Fatal("extra_usage older than the recency window must not be returned")
	}
	if five, ok := byName["five_hour"]; !ok || five.Utilization != 30 {
		t.Fatalf("five_hour = %+v, want 30", five)
	}
}

// With equal captured_at, the later insert (higher id) must win deterministically.
func TestAnthropicStore_LatestPerQuota_EqualCapturedAtUsesLatestInsert(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	at := time.Now().UTC().Truncate(time.Second)
	insertAnthropicSnapshotAt(t, s, at, `{"api":true}`, map[string]float64{"five_hour": 40})
	insertAnthropicSnapshotAt(t, s, at, `{"api":true}`, map[string]float64{"five_hour": 55})

	byName := latestAnthropicByName(t, s)
	if got := byName["five_hour"].Utilization; got != 55 {
		t.Fatalf("five_hour = %v, want the later insert 55", got)
	}
}

// Equal captured_at values must be ordered by id (ascending here).
func TestAnthropicStore_QueryAnthropicRange_EqualCapturedAtOrderedByID(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	at := time.Now().UTC().Truncate(time.Second)
	insertAnthropicSnapshotAt(t, s, at, `{}`, map[string]float64{"five_hour": 1})
	insertAnthropicSnapshotAt(t, s, at, `{}`, map[string]float64{"five_hour": 2})

	snaps, err := s.QueryAnthropicRange(at.Add(-time.Minute), at.Add(time.Minute))
	if err != nil {
		t.Fatalf("QueryAnthropicRange: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("len(snapshots) = %d, want 2", len(snaps))
	}
	if snaps[0].ID >= snaps[1].ID {
		t.Fatalf("snapshots not ordered by id ASC: %d then %d", snaps[0].ID, snaps[1].ID)
	}
}

// A peak reached more than once in a cycle must resolve deterministically to
// the first time it was reached (same convention as the Alibaba overview).
func TestAnthropicStore_CycleOverview_EqualPeakUsesEarliestSnapshot(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	resets := start.Add(5 * time.Hour)
	if _, err := s.CreateAnthropicCycle("five_hour", start, &resets); err != nil {
		t.Fatalf("CreateAnthropicCycle: %v", err)
	}
	firstPeak := start.Add(20 * time.Minute)
	// Insert the later equal peak first, so id order and time order disagree.
	insertAnthropicSnapshotAt(t, s, start.Add(40*time.Minute), `{}`, map[string]float64{"five_hour": 90})
	insertAnthropicSnapshotAt(t, s, start.Add(10*time.Minute), `{}`, map[string]float64{"five_hour": 50})
	insertAnthropicSnapshotAt(t, s, firstPeak, `{}`, map[string]float64{"five_hour": 90})

	rows, err := s.QueryAnthropicCycleOverview("five_hour", 10)
	if err != nil {
		t.Fatalf("QueryAnthropicCycleOverview: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1", len(rows))
	}
	if !rows[0].PeakTime.Equal(firstPeak) {
		t.Fatalf("PeakTime = %v, want the first time the peak was reached %v", rows[0].PeakTime, firstPeak)
	}
}

// Equal cycle_start values must be ordered by id descending (newest first).
func TestAnthropicStore_CycleHistory_EqualStartOrderedByIDDesc(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	start := time.Now().UTC().Truncate(time.Second)
	resets := start.Add(5 * time.Hour)

	if _, err := s.CreateAnthropicCycle("five_hour", start, &resets); err != nil {
		t.Fatalf("CreateAnthropicCycle: %v", err)
	}
	if err := s.CloseAnthropicCycle("five_hour", start.Add(time.Minute), 10, 1); err != nil {
		t.Fatalf("CloseAnthropicCycle: %v", err)
	}
	if _, err := s.CreateAnthropicCycle("five_hour", start, &resets); err != nil {
		t.Fatalf("CreateAnthropicCycle: %v", err)
	}
	if err := s.CloseAnthropicCycle("five_hour", start.Add(2*time.Minute), 20, 2); err != nil {
		t.Fatalf("CloseAnthropicCycle: %v", err)
	}

	history, err := s.QueryAnthropicCycleHistory("five_hour")
	if err != nil {
		t.Fatalf("QueryAnthropicCycleHistory: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("len(history) = %d, want 2", len(history))
	}
	if history[0].ID <= history[1].ID {
		t.Fatalf("history not ordered by id DESC: %d then %d", history[0].ID, history[1].ID)
	}
	if history[0].PeakUtilization != 20 {
		t.Fatalf("first cycle peak = %v, want the later insert 20", history[0].PeakUtilization)
	}
}
