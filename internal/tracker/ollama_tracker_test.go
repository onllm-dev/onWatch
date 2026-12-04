package tracker

import (
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

func newTestOllamaStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOllamaTracker_Process_FirstSnapshot(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	resetsAt := now.Add(5 * time.Hour)

	snapshot := &api.OllamaSnapshot{
		CapturedAt:  now,
		Plan:        "pro",
		AccountName: "Ollama Go",
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Utilization: 12.5, Format: api.OllamaQuotaFormatPercent, ResetsAt: &resetsAt},
		},
	}

	if err := tr.Process(snapshot); err != nil {
		t.Fatalf("Process: %v", err)
	}

	cycle, err := s.QueryActiveOllamaCycle("five_hour")
	if err != nil {
		t.Fatalf("QueryActiveOllamaCycle: %v", err)
	}
	if cycle == nil {
		t.Fatal("expected active cycle after first snapshot")
	}
	if cycle.PeakUtilization != 12.5 {
		t.Errorf("PeakUtilization = %f, want 12.5", cycle.PeakUtilization)
	}
}

func TestOllamaTracker_Process_UsageIncrease(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	resetsAt := now.Add(5 * time.Hour)

	snap1 := &api.OllamaSnapshot{
		CapturedAt: now,
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Utilization: 12.5, Format: api.OllamaQuotaFormatPercent, ResetsAt: &resetsAt},
		},
	}
	if err := tr.Process(snap1); err != nil {
		t.Fatalf("Process snap1: %v", err)
	}

	snap2 := &api.OllamaSnapshot{
		CapturedAt: now.Add(time.Minute),
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Utilization: 25.0, Format: api.OllamaQuotaFormatPercent, ResetsAt: &resetsAt},
		},
	}
	if err := tr.Process(snap2); err != nil {
		t.Fatalf("Process snap2: %v", err)
	}

	cycle, err := s.QueryActiveOllamaCycle("five_hour")
	if err != nil {
		t.Fatalf("QueryActiveOllamaCycle: %v", err)
	}
	if cycle == nil {
		t.Fatal("expected active cycle")
	}
	if cycle.PeakUtilization != 25.0 {
		t.Errorf("PeakUtilization = %f, want 25.0", cycle.PeakUtilization)
	}
	if cycle.TotalDelta != 12.5 {
		t.Errorf("TotalDelta = %f, want 12.5", cycle.TotalDelta)
	}
}

func TestOllamaTracker_Process_ResetDetection(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	oldReset := now.Add(1 * time.Hour)
	newReset := now.Add(6 * time.Hour)

	snap1 := &api.OllamaSnapshot{
		CapturedAt: now,
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 40, Format: api.OllamaQuotaFormatPercent, ResetsAt: &oldReset},
		},
	}
	if err := tr.Process(snap1); err != nil {
		t.Fatalf("Process snap1: %v", err)
	}

	snap2 := &api.OllamaSnapshot{
		CapturedAt: now.Add(2 * time.Hour),
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 5, Format: api.OllamaQuotaFormatPercent, ResetsAt: &newReset},
		},
	}
	if err := tr.Process(snap2); err != nil {
		t.Fatalf("Process snap2: %v", err)
	}

	history, err := s.QueryOllamaCycleHistory("weekly")
	if err != nil {
		t.Fatalf("QueryOllamaCycleHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("completed cycles = %d, want 1", len(history))
	}

	active, err := s.QueryActiveOllamaCycle("weekly")
	if err != nil {
		t.Fatalf("QueryActiveOllamaCycle: %v", err)
	}
	if active == nil {
		t.Fatal("expected new active cycle after reset")
	}
}

func TestOllamaTracker_Process_IgnoresFallbackResetTimeDrift(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	resetsAt := now.Add(7 * 24 * time.Hour)
	snap1 := &api.OllamaSnapshot{
		CapturedAt: now,
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 30, Format: api.OllamaQuotaFormatPercent, ResetsAt: &resetsAt},
		},
	}
	if err := tr.Process(snap1); err != nil {
		t.Fatalf("Process snap1: %v", err)
	}

	driftedReset := resetsAt.Add(-59 * time.Minute)
	snap2 := &api.OllamaSnapshot{
		CapturedAt: now.Add(time.Minute),
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 31, Format: api.OllamaQuotaFormatPercent, ResetsAt: &driftedReset},
		},
	}
	if err := tr.Process(snap2); err != nil {
		t.Fatalf("Process snap2: %v", err)
	}

	history, err := s.QueryOllamaCycleHistory("weekly")
	if err != nil {
		t.Fatalf("QueryOllamaCycleHistory: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("completed cycles = %d, want 0", len(history))
	}
}

func TestOllamaTracker_Process_IgnoresExpiredStoredResetWithinDriftTolerance(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	storedReset := now.Add(time.Hour)
	snap1 := &api.OllamaSnapshot{
		CapturedAt: now,
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 30, Format: api.OllamaQuotaFormatPercent, ResetsAt: &storedReset},
		},
	}
	if err := tr.Process(snap1); err != nil {
		t.Fatalf("Process snap1: %v", err)
	}

	currentReset := storedReset.Add(59 * time.Minute)
	snap2 := &api.OllamaSnapshot{
		CapturedAt: storedReset.Add(3 * time.Minute),
		Quotas: []api.OllamaQuota{
			{Name: "weekly", Utilization: 31, Format: api.OllamaQuotaFormatPercent, ResetsAt: &currentReset},
		},
	}
	if err := tr.Process(snap2); err != nil {
		t.Fatalf("Process snap2: %v", err)
	}

	history, err := s.QueryOllamaCycleHistory("weekly")
	if err != nil {
		t.Fatalf("QueryOllamaCycleHistory: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("completed cycles = %d, want 0", len(history))
	}
}

func TestOllamaTracker_UsageSummary(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, slog.Default())

	now := time.Now().UTC()
	resetsAt := now.Add(5 * time.Hour)
	snap := &api.OllamaSnapshot{
		CapturedAt:  now,
		Plan:        "pro",
		AccountName: "Ollama Go",
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Utilization: 20, Format: api.OllamaQuotaFormatPercent, ResetsAt: &resetsAt},
		},
	}
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("InsertOllamaSnapshot: %v", err)
	}
	if err := tr.Process(snap); err != nil {
		t.Fatalf("Process: %v", err)
	}

	summary, err := tr.UsageSummary("five_hour")
	if err != nil {
		t.Fatalf("UsageSummary: %v", err)
	}
	if summary == nil {
		t.Fatal("expected summary")
	}
	if summary.CurrentUtil != 20 {
		t.Errorf("CurrentUtil = %f, want 20", summary.CurrentUtil)
	}
}

// The raw envelopes represent snapshots from the old /api/usage client and
// the new /api/balance client. No account information is needed in fixtures.
const ollamaOldRaw = `{"limits":{"monthly":{"usage":5}}}`
const ollamaCreditRaw = `{"balance":{"included":{"balance_usd":40,"allowance_usd":60,"period":{"from":"2026-09-01T00:00:00Z","until":"2026-10-01T00:00:00Z"}},"purchased":{"balance_usd":0}}}`
const ollamaWindowsRaw = `{"balance":{"included":{"session":{"remaining_percent":80,"resets_at":"2026-09-01T05:00:00Z"},"weekly":{"remaining_percent":70,"resets_at":"2026-09-08T00:00:00Z"}},"purchased":{"balance_usd":0}}}`

func ollamaTrackerSnapshot(at time.Time, raw string, balance bool, quotas ...api.OllamaQuota) *api.OllamaSnapshot {
	snapshot := &api.OllamaSnapshot{CapturedAt: at, RawJSON: raw, Quotas: quotas}
	if balance {
		snapshot.Balance = &api.OllamaBalanceResponse{}
	}
	return snapshot
}

func saveAndTrackOllama(t *testing.T, s *store.Store, tr *OllamaTracker, snap *api.OllamaSnapshot) {
	t.Helper()
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := tr.Process(snap); err != nil {
		t.Fatalf("process: %v", err)
	}
}

func TestOllamaTracker_MigratesLegacyCycleWithoutResetNotification(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, nil)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	guessedReset := start.Add(15 * 24 * time.Hour)
	officialReset := start.Add(25 * 24 * time.Hour)
	legacy := ollamaTrackerSnapshot(start, ollamaOldRaw, false, api.OllamaQuota{
		Name: "monthly", Utilization: 25, ResetsAt: &guessedReset,
	})
	saveAndTrackOllama(t, s, tr, legacy)
	oldCycle, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || oldCycle == nil {
		t.Fatalf("legacy cycle = %v, %v", oldCycle, err)
	}

	newSnap := ollamaTrackerSnapshot(start.Add(time.Hour), ollamaCreditRaw, true, api.OllamaQuota{
		Name: "monthly", Utilization: 7, ResetsAt: &officialReset,
	})
	// Simulate a restart after inserting the first new-format snapshot but
	// before the tracker had a chance to process it.
	if _, err := s.InsertOllamaSnapshot(newSnap); err != nil {
		t.Fatal(err)
	}
	tr = NewOllamaTracker(s, nil)
	var notifications []string
	tr.SetOnReset(func(q string) { notifications = append(notifications, q) })
	if err := tr.Process(newSnap); err != nil {
		t.Fatal(err)
	}
	cycle, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil || cycle.ID == oldCycle.ID || !cycle.ResetsAt.Equal(officialReset) {
		t.Fatalf("new cycle = %+v, %v", cycle, err)
	}
	if cycle.PeakUtilization != 7 || cycle.TotalDelta != 0 {
		t.Fatalf("new cycle should start from authoritative data, got %+v", cycle)
	}
	history, err := s.QueryOllamaCycleHistory("monthly")
	if err != nil || len(history) != 1 || history[0].ID != oldCycle.ID || history[0].PeakUtilization != 25 {
		t.Fatalf("legacy history = %+v, %v", history, err)
	}
	if len(notifications) != 0 {
		t.Fatalf("migration reported a reset: %v", notifications)
	}

	nextReset := officialReset.AddDate(0, 1, 0)
	next := ollamaTrackerSnapshot(officialReset.Add(time.Minute), ollamaCreditRaw, true, api.OllamaQuota{
		Name: "monthly", Utilization: 2, ResetsAt: &nextReset,
	})
	saveAndTrackOllama(t, s, tr, next)
	if len(notifications) != 1 || notifications[0] != "monthly" {
		t.Fatalf("real reset notifications = %v, want [monthly]", notifications)
	}
}

func TestOllamaTracker_PlanChangesRetireAbsentQuotas(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, nil)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	monthlyReset := start.Add(30 * 24 * time.Hour)
	sessionReset := start.Add(5 * time.Hour)
	weeklyReset := start.Add(7 * 24 * time.Hour)
	var notifications []string
	tr.SetOnReset(func(q string) { notifications = append(notifications, q) })

	if _, err := s.CreateAnthropicCycle("monthly", start, &monthlyReset); err != nil {
		t.Fatal(err)
	}
	monthly := ollamaTrackerSnapshot(start, ollamaCreditRaw, true, api.OllamaQuota{Name: "monthly", Utilization: 40, ResetsAt: &monthlyReset})
	saveAndTrackOllama(t, s, tr, monthly)
	firstMonthly, _ := s.QueryActiveOllamaCycle("monthly")
	windows := ollamaTrackerSnapshot(start.Add(time.Hour), ollamaWindowsRaw, true,
		api.OllamaQuota{Name: "session", Utilization: 20, ResetsAt: &sessionReset},
		api.OllamaQuota{Name: "weekly", Utilization: 30, ResetsAt: &weeklyReset})
	saveAndTrackOllama(t, s, tr, windows)
	oldMonthly, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || oldMonthly != nil {
		t.Fatalf("monthly should be retired: %+v, %v", oldMonthly, err)
	}
	// A fresh tracker simulates the application restarting on the new plan.
	tr = NewOllamaTracker(s, nil)
	tr.SetOnReset(func(q string) { notifications = append(notifications, q) })
	restored := ollamaTrackerSnapshot(start.Add(2*time.Hour), ollamaCreditRaw, true,
		api.OllamaQuota{Name: "monthly", Utilization: 50, ResetsAt: &monthlyReset})
	saveAndTrackOllama(t, s, tr, restored)
	newMonthly, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || newMonthly == nil || newMonthly.ID == firstMonthly.ID || newMonthly.TotalDelta != 0 {
		t.Fatalf("monthly resumed stale cycle: %+v, %v", newMonthly, err)
	}
	for _, name := range []string{"session", "weekly"} {
		cycle, err := s.QueryActiveOllamaCycle(name)
		if err != nil || cycle != nil {
			t.Errorf("%s should be retired: %+v, %v", name, cycle, err)
		}
	}
	anthropic, err := s.QueryActiveAnthropicCycle("monthly")
	if err != nil || anthropic == nil {
		t.Fatalf("other provider cycle was modified: %+v, %v", anthropic, err)
	}
	if len(notifications) != 0 {
		t.Fatalf("plan change reported reset: %v", notifications)
	}
}

func TestOllamaTracker_ResetTimeCorrectionAndStaleDeadline(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, nil)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	oldReset := start.Add(24 * time.Hour)
	correctedReset := start.Add(36 * time.Hour)
	var notifications []string
	tr.SetOnReset(func(q string) { notifications = append(notifications, q) })
	makeSnap := func(at time.Time, reset *time.Time) *api.OllamaSnapshot {
		return &api.OllamaSnapshot{CapturedAt: at, Quotas: []api.OllamaQuota{{Name: "monthly", Utilization: 12, ResetsAt: reset}}}
	}
	if err := tr.Process(makeSnap(start, &oldReset)); err != nil {
		t.Fatal(err)
	}
	old, _ := s.QueryActiveOllamaCycle("monthly")
	// A correction to a still-future deadline is not a reset.
	if err := tr.Process(makeSnap(start.Add(time.Hour), &correctedReset)); err != nil {
		t.Fatal(err)
	}
	cycle, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil || cycle.ID != old.ID || !cycle.ResetsAt.Equal(correctedReset) {
		t.Fatalf("corrected cycle = %+v, %v", cycle, err)
	}
	// An expired but unchanged deadline must not create repeated resets.
	if err := tr.Process(makeSnap(correctedReset.Add(time.Hour), &correctedReset)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Process(makeSnap(correctedReset.Add(2*time.Hour), &correctedReset)); err != nil {
		t.Fatal(err)
	}
	cycle, err = s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil || cycle.ID != old.ID || len(notifications) != 0 {
		t.Fatalf("stale reset changed cycle or notified: %+v, %v, %v", cycle, err, notifications)
	}
	nextReset := correctedReset.AddDate(0, 1, 0)
	if err := tr.Process(makeSnap(correctedReset.Add(3*time.Hour), &nextReset)); err != nil {
		t.Fatal(err)
	}
	if len(notifications) != 1 {
		t.Fatalf("expected one confirmed reset, got %v", notifications)
	}
}

// Session and weekly windows end at fixed times, whatever the usage. The times
// come from a real /api/balance response.
func TestOllamaTracker_SessionClosesAtItsFixedBoundary(t *testing.T) {
	s := newTestOllamaStore(t)
	tr := NewOllamaTracker(s, nil)
	var notifications []string
	tr.SetOnReset(func(q string) { notifications = append(notifications, q) })
	boundary := time.Date(2026, 10, 8, 19, 0, 0, 0, time.UTC)
	nextBoundary := boundary.Add(5 * time.Hour)
	weeklyReset := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	weekly := api.OllamaQuota{Name: "weekly", Utilization: 41, ResetsAt: &weeklyReset}

	saveAndTrackOllama(t, s, tr, ollamaTrackerSnapshot(boundary.Add(-time.Minute), ollamaWindowsRaw, true,
		api.OllamaQuota{Name: "session", Utilization: 60, ResetsAt: &boundary}, weekly))
	saveAndTrackOllama(t, s, tr, ollamaTrackerSnapshot(boundary.Add(time.Minute), ollamaWindowsRaw, true,
		api.OllamaQuota{Name: "session", Utilization: 0, ResetsAt: &nextBoundary}, weekly))

	if len(notifications) != 1 || notifications[0] != "session" {
		t.Errorf("reset notifications = %v, want [session]", notifications)
	}
	sessions, err := s.QueryOllamaCycleHistory("session")
	if err != nil || len(sessions) != 1 || !sessions[0].CycleEnd.Equal(boundary) || sessions[0].PeakUtilization != 60 {
		t.Errorf("closed sessions = %+v, %v; want one ending at %v", sessions, err, boundary)
	}
	weeks, err := s.QueryOllamaCycleHistory("weekly")
	if err != nil || len(weeks) != 0 {
		t.Errorf("closed weeks = %+v, %v; want none", weeks, err)
	}
}

// A quota missing from one response is not proof that the plan dropped it.
func TestOllamaTracker_MissingQuotaKeepsItsCycle(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	reset := start.Add(5 * time.Hour)
	monthly := api.OllamaQuota{Name: "monthly", Utilization: 10, ResetsAt: &reset}
	session := api.OllamaQuota{Name: "session", Utilization: 20, ResetsAt: &reset}
	weekly := api.OllamaQuota{Name: "weekly", Utilization: 30, ResetsAt: &reset}

	for _, tc := range []struct {
		missing     string
		first, next []api.OllamaQuota
	}{
		{"monthly", []api.OllamaQuota{monthly}, nil},
		{"weekly", []api.OllamaQuota{session, weekly}, []api.OllamaQuota{session}},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			s := newTestOllamaStore(t)
			tr := NewOllamaTracker(s, nil)
			saveAndTrackOllama(t, s, tr, ollamaTrackerSnapshot(start, ollamaWindowsRaw, true, tc.first...))
			before, err := s.QueryActiveOllamaCycle(tc.missing)
			if err != nil || before == nil {
				t.Fatalf("first cycle = %+v, %v", before, err)
			}
			saveAndTrackOllama(t, s, tr, ollamaTrackerSnapshot(start.Add(time.Minute), ollamaWindowsRaw, true, tc.next...))
			after, err := s.QueryActiveOllamaCycle(tc.missing)
			if err != nil || after == nil || after.ID != before.ID {
				t.Errorf("cycle = %+v, %v; want cycle %d still open", after, err, before.ID)
			}
		})
	}
}

// Every database failure must reach the caller, and none may announce a reset.
func TestOllamaTracker_StoreErrors(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	boundary, nextBoundary := start.Add(5*time.Hour), start.Add(10*time.Hour)
	session := func(at time.Time, used float64, reset time.Time) *api.OllamaSnapshot {
		return ollamaTrackerSnapshot(at, ollamaWindowsRaw, true, api.OllamaQuota{Name: "session", Utilization: used, ResetsAt: &reset})
	}
	monthly := func(at time.Time, raw string, balance bool) *api.OllamaSnapshot {
		return ollamaTrackerSnapshot(at, raw, balance, api.OllamaQuota{Name: "monthly", Utilization: 10, ResetsAt: &boundary})
	}
	refuse := func(event string) string {
		return `CREATE TRIGGER refuse BEFORE ` + event + ` ON ollama_reset_cycles BEGIN SELECT RAISE(ABORT, 'refused'); END`
	}
	first, later := session(start, 10, boundary), start.Add(time.Minute)

	for _, tc := range []struct {
		name  string
		saved *api.OllamaSnapshot // processed before the database breaks
		fault string
		next  *api.OllamaSnapshot
		want  string
	}{
		{"list quotas", nil, `ALTER TABLE ollama_reset_cycles RENAME TO gone`, first, "list quotas"},
		{"read previous plan", monthly(start, ollamaCreditRaw, true), `ALTER TABLE ollama_reset_cycles RENAME COLUMN resets_at TO gone`, session(later, 10, boundary), "monthly: query active cycle"},
		{"close previous plan", monthly(start, ollamaCreditRaw, true), refuse("UPDATE OF cycle_end"), session(later, 10, boundary), "monthly: close unavailable quota"},
		{"create first cycle", nil, refuse("INSERT"), first, "failed to create cycle"},
		{"set initial peak", nil, refuse("UPDATE OF peak_utilization"), first, "failed to set initial peak"},
		{"read cycle origin", first, `ALTER TABLE ollama_quota_values RENAME TO gone`, session(later, 20, boundary), "failed to query cycle origin"},
		{"close old-format cycle", monthly(start, ollamaOldRaw, false), refuse("UPDATE OF cycle_end"), monthly(later, ollamaCreditRaw, true), "failed to close legacy cycle"},
		{"close finished window", first, refuse("UPDATE OF cycle_end"), session(boundary.Add(time.Minute), 0, nextBoundary), "failed to close cycle"},
		{"open next window", first, refuse("INSERT"), session(boundary.Add(time.Minute), 0, nextBoundary), "failed to create cycle"},
		{"correct reset time", first, refuse("UPDATE OF resets_at"), session(later, 10, boundary.Add(time.Minute)), "failed to update reset time"},
		{"update usage", first, refuse("UPDATE OF peak_utilization"), session(later, 20, boundary), "failed to update cycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ollama.db")
			s, err := store.New(path)
			if err != nil {
				t.Fatalf("store.New: %v", err)
			}
			defer s.Close()
			tr := NewOllamaTracker(s, nil)
			tr.SetOnReset(func(q string) { t.Errorf("reset of %s announced despite the failure", q) })
			if tc.saved != nil {
				saveAndTrackOllama(t, s, tr, tc.saved)
			}

			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatalf("sql.Open: %v", err)
			}
			defer db.Close()
			if _, err := db.Exec(tc.fault); err != nil {
				t.Fatalf("%s: %v", tc.fault, err)
			}
			if err := tr.Process(tc.next); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Process error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
