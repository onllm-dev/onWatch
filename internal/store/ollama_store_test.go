package store

import (
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

func TestOllamaStore_InsertAndQueryLatest(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(5 * time.Hour)
	snap := &api.OllamaSnapshot{
		CapturedAt:  now,
		Plan:        "pro",
		AccountName: "Ollama Go",
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Used: 10, Limit: 100, Utilization: 10, Format: api.OllamaQuotaFormatPercent, ResetsAt: &reset},
			{Name: "weekly", Used: 20, Limit: 100, Utilization: 20, Format: api.OllamaQuotaFormatPercent, ResetsAt: &reset},
		},
	}
	id, err := s.InsertOllamaSnapshot(snap)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if id == 0 {
		t.Error("expected id > 0")
	}

	latest, err := s.QueryLatestOllama()
	if err != nil {
		t.Fatalf("query latest: %v", err)
	}
	if latest == nil || latest.AccountName != "Ollama Go" || len(latest.Quotas) != 2 {
		t.Errorf("latest mismatch: %+v", latest)
	}
}

func TestOllamaStore_QueryRangeLoadsQuotas(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		snap := &api.OllamaSnapshot{
			CapturedAt: base.Add(time.Duration(i) * time.Minute),
			Quotas: []api.OllamaQuota{
				{Name: "five_hour", Utilization: float64(i+1) * 10, Format: api.OllamaQuotaFormatPercent},
			},
		}
		if _, err := s.InsertOllamaSnapshot(snap); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	snaps, err := s.QueryOllamaRange(base.Add(-time.Minute), time.Now().UTC())
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if len(snaps) != 3 {
		t.Fatalf("snapshots = %d, want 3", len(snaps))
	}
	if len(snaps[0].Quotas) != 1 {
		t.Fatalf("first snapshot quotas = %d, want 1", len(snaps[0].Quotas))
	}
}

func TestOllamaStore_CycleLifecycle(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(5 * time.Hour)
	id, err := s.CreateOllamaCycle("five_hour", now, &reset)
	if err != nil {
		t.Fatalf("CreateOllamaCycle: %v", err)
	}
	if id == 0 {
		t.Fatal("expected cycle id")
	}

	active, err := s.QueryActiveOllamaCycle("five_hour")
	if err != nil {
		t.Fatalf("QueryActiveOllamaCycle: %v", err)
	}
	if active == nil || active.QuotaName != "five_hour" {
		t.Fatalf("active cycle mismatch: %+v", active)
	}

	if err := s.UpdateOllamaCycle("five_hour", 15, 5); err != nil {
		t.Fatalf("UpdateOllamaCycle: %v", err)
	}
	if err := s.CloseOllamaCycle("five_hour", now.Add(time.Hour), 15, 5); err != nil {
		t.Fatalf("CloseOllamaCycle: %v", err)
	}

	history, err := s.QueryOllamaCycleHistory("five_hour")
	if err != nil {
		t.Fatalf("QueryOllamaCycleHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("history = %d, want 1", len(history))
	}
}

// TestOllamaStore_QueryRangeSampledErrors covers each failure branch of the
// chart sampler: the range query, the snapshot scan and the quota lookup.
func TestOllamaStore_QueryRangeSampledErrors(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	insertSnapshot := func(t *testing.T, s *Store, monthlyUsed any) {
		t.Helper()
		if _, err := s.db.Exec(
			`INSERT INTO ollama_snapshots (captured_at, monthly_used) VALUES (?, ?)`,
			at.Format(time.RFC3339Nano), monthlyUsed,
		); err != nil {
			t.Fatalf("insert snapshot: %v", err)
		}
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) *Store
		want  string
	}{
		{
			name:  "closed database",
			setup: closedStore,
			want:  "failed to query sampled ollama range",
		},
		{
			name: "unreadable snapshot row",
			setup: func(t *testing.T) *Store {
				s, err := New(":memory:")
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				insertSnapshot(t, s, "not-a-number")
				return s
			},
			want: "failed to scan ollama snapshot",
		},
		{
			name: "missing quota table",
			setup: func(t *testing.T) *Store {
				s := droppedTableStore(t, "ollama_quota_values")
				insertSnapshot(t, s, 1.5)
				return s
			},
			want: "failed to query ollama quota values",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.setup(t)
			defer s.Close()

			snaps, err := s.QueryOllamaRangeSampled(at.Add(-time.Hour), at.Add(time.Hour))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("QueryOllamaRangeSampled = %d snapshots, err %v; want error containing %q", len(snaps), err, tc.want)
			}
		})
	}
}

func TestOllamaStore_BalanceAndUsageRoundTrip(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	const balanceJSON = `{"included":{"balance_usd":75,"allowance_usd":100,"period":{"from":"2026-11-15T09:30:00Z","until":"2026-12-15T09:30:00Z"}},"purchased":{"balance_usd":7.5}}`
	const usageJSON = `{"range":"7d","scope":"self","granularity":"day","group_by":"model","from":"2026-11-27T00:00:00Z","until":"2026-12-04T00:00:00Z","totals":{"request_count":8,"usage_usd":42,"groups":[{"model":"example","request_count":8,"usage_usd":3}]},"buckets":[]}`
	balance, err := api.ParseOllamaBalance([]byte(balanceJSON))
	if err != nil {
		t.Fatalf("parse balance: %v", err)
	}
	usage, err := api.ParseOllamaUsage([]byte(usageJSON))
	if err != nil {
		t.Fatalf("parse usage: %v", err)
	}
	raw := `{"balance":` + balanceJSON + `,"usage":` + usageJSON + `}`
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	snap := api.BuildOllamaSnapshot(balance, usage, nil, raw, now)
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}

	latest, err := s.QueryLatestOllama()
	if err != nil || latest == nil {
		t.Fatalf("QueryLatestOllama = %+v, %v", latest, err)
	}
	if latest.RawJSON != raw || latest.Balance == nil || latest.Usage == nil {
		t.Fatalf("balance, usage or raw JSON not restored: %+v", latest)
	}
	if latest.PurchasedBalanceUSD == nil || *latest.PurchasedBalanceUSD != 7.5 {
		t.Fatalf("purchased balance = %v, want 7.5", latest.PurchasedBalanceUSD)
	}
	if latest.MonthlyUsedUSD != 25 || latest.MonthlyLimitUSD != 100 || latest.ExtraCostUSD != 0 {
		t.Fatalf("monthly/extra amounts = %v/%v/%v", latest.MonthlyUsedUSD, latest.MonthlyLimitUSD, latest.ExtraCostUSD)
	}
	if latest.ActivityStart == nil || !latest.ActivityStart.Equal(usage.From) || latest.ActivityEnd == nil || !latest.ActivityEnd.Equal(usage.Until) {
		t.Fatalf("activity period not restored: %v to %v", latest.ActivityStart, latest.ActivityEnd)
	}
	if latest.Usage.Totals.UsageUSD == nil || *latest.Usage.Totals.UsageUSD != 42 || len(latest.Models) != 1 || latest.Models[0].Cost != 3 {
		t.Fatalf("7-day usage/models not restored: %+v / %+v", latest.Usage, latest.Models)
	}
	if len(latest.Quotas) != 1 || latest.Quotas[0].Used != 25 || latest.Quotas[0].ResetsAt == nil || !latest.Quotas[0].ResetsAt.Equal(balance.Included.Period.Until) {
		t.Fatalf("monthly quota not restored: %+v", latest.Quotas)
	}

	for _, query := range []func(time.Time, time.Time) ([]*api.OllamaSnapshot, error){
		func(start, end time.Time) ([]*api.OllamaSnapshot, error) { return s.QueryOllamaRange(start, end) },
		s.QueryOllamaRangeSampled,
	} {
		history, err := query(now.Add(-time.Hour), now.Add(time.Hour))
		if err != nil || len(history) != 1 || len(history[0].Quotas) != 1 || history[0].Quotas[0].Used != 25 {
			t.Fatalf("history lost monthly quota: %+v, %v", history, err)
		}
	}
}

func TestOllamaStore_LegacyBalanceAndOldRawHistory(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	old := &api.OllamaSnapshot{
		CapturedAt: now.Add(-time.Hour), RawJSON: `{"activity":{"cost":9},"limits":{"monthly":{"usage":5}}}`,
		MonthlyUsedUSD: 5, MonthlyLimitUSD: 100, ExtraCostUSD: 9,
		Models: []api.OllamaModelUsage{{Name: "old-model", RequestCount: 1}},
		Quotas: []api.OllamaQuota{{Name: "monthly", Used: 5, Limit: 100, Utilization: 5, Format: api.OllamaQuotaFormatCurrency}},
	}
	if _, err := s.InsertOllamaSnapshot(old); err != nil {
		t.Fatalf("insert old snapshot: %v", err)
	}
	previous, err := s.QueryLatestOllama()
	if err != nil || previous == nil || previous.Balance != nil || previous.Usage != nil || previous.PurchasedBalanceUSD != nil || len(previous.Models) != 1 {
		t.Fatalf("old raw snapshot changed: %+v, %v", previous, err)
	}

	const balanceJSON = `{"included":{"session":{"remaining_percent":75,"resets_at":"2026-12-04T05:00:00Z"},"weekly":{"remaining_percent":40,"resets_at":"2026-12-08T00:00:00Z"}},"purchased":{"balance_usd":0}}`
	balance, err := api.ParseOllamaBalance([]byte(balanceJSON))
	if err != nil {
		t.Fatalf("parse legacy balance: %v", err)
	}
	legacy := api.BuildOllamaSnapshot(balance, nil, nil, `{"balance":`+balanceJSON+`,"usage":null}`, now)
	if _, err := s.InsertOllamaSnapshot(legacy); err != nil {
		t.Fatalf("insert legacy snapshot: %v", err)
	}
	// A backfilled older row must not become the current one just because it
	// was inserted later than the latest capture.
	if _, err := s.InsertOllamaSnapshot(&api.OllamaSnapshot{
		CapturedAt: now.Add(-30 * time.Minute), Quotas: []api.OllamaQuota{{Name: "monthly", Used: 8, Limit: 100}},
	}); err != nil {
		t.Fatalf("insert backfill: %v", err)
	}

	latest, err := s.QueryLatestOllama()
	if err != nil || latest == nil || latest.PurchasedBalanceUSD == nil || *latest.PurchasedBalanceUSD != 0 || latest.Usage != nil || latest.ActivityStart != nil || latest.ActivityEnd != nil {
		t.Fatalf("legacy current = %+v, %v", latest, err)
	}
	if len(latest.Quotas) != 2 || latest.Quotas[0].Name != "session" || latest.Quotas[0].Used != 25 || latest.Quotas[1].Name != "weekly" || latest.Quotas[1].Used != 60 {
		t.Fatalf("legacy quotas = %+v", latest.Quotas)
	}
	perQuota, err := s.QueryOllamaLatestPerQuota()
	if err != nil || len(perQuota) != 2 || perQuota[0].Name != "session" || perQuota[1].Name != "weekly" {
		t.Fatalf("latest per quota = %+v, %v", perQuota, err)
	}
	history, err := s.QueryOllamaRange(now.Add(-2*time.Hour), now.Add(time.Hour))
	if err != nil || len(history) != 3 || history[0].Quotas[0].Name != "monthly" || len(history[2].Quotas) != 2 {
		t.Fatalf("history after switch = %+v, %v", history, err)
	}
}

func TestOllamaStore_CycleOriginAndReset(t *testing.T) {
	s, err := New(":memory:")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	base := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	old := &api.OllamaSnapshot{CapturedAt: base, RawJSON: `{"limits":{"monthly":{"usage":5}}}`, Quotas: []api.OllamaQuota{{Name: "monthly"}}}
	if _, err := s.InsertOllamaSnapshot(old); err != nil {
		t.Fatalf("insert old: %v", err)
	}
	if _, err := s.CreateOllamaCycle("monthly", base, nil); err != nil {
		t.Fatalf("create old cycle: %v", err)
	}
	cycle, err := s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil {
		t.Fatalf("active old cycle: %+v, %v", cycle, err)
	}
	if modern, found, err := s.QueryOllamaCycleOrigin(cycle); err != nil || !found || modern {
		t.Fatalf("old origin = %v, %v, %v", modern, found, err)
	}
	reset := base.Add(2 * time.Hour)
	if err := s.UpdateOllamaCycleReset("monthly", &reset); err != nil {
		t.Fatalf("set reset: %v", err)
	}
	cycle, err = s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil || cycle.ResetsAt == nil || !cycle.ResetsAt.Equal(reset) {
		t.Fatalf("reset not stored: %+v, %v", cycle, err)
	}
	if err := s.CloseOllamaCycle("monthly", base.Add(time.Hour), 5, 0); err != nil {
		t.Fatalf("close old cycle: %v", err)
	}

	const raw = `{"balance":{"included":{"balance_usd":75,"allowance_usd":100,"period":{"from":"2026-11-15T09:30:00Z","until":"2026-12-15T09:30:00Z"}},"purchased":{"balance_usd":0}},"usage":null}`
	if _, err := s.InsertOllamaSnapshot(&api.OllamaSnapshot{
		CapturedAt: base.Add(2 * time.Hour), RawJSON: raw, Quotas: []api.OllamaQuota{{Name: "monthly"}},
	}); err != nil {
		t.Fatalf("insert new: %v", err)
	}
	if _, err := s.CreateOllamaCycle("monthly", base.Add(2*time.Hour), &reset); err != nil {
		t.Fatalf("create new cycle: %v", err)
	}
	cycle, err = s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil {
		t.Fatalf("active new cycle: %+v, %v", cycle, err)
	}
	if modern, found, err := s.QueryOllamaCycleOrigin(cycle); err != nil || !found || !modern {
		t.Fatalf("new origin = %v, %v, %v", modern, found, err)
	}
	if modern, found, err := s.QueryOllamaCycleOrigin(&OllamaResetCycle{QuotaName: "weekly", CycleStart: base}); err != nil || found || modern {
		t.Fatalf("missing origin = %v, %v, %v", modern, found, err)
	}
	if err := s.UpdateOllamaCycleReset("monthly", nil); err != nil {
		t.Fatalf("clear reset: %v", err)
	}
	cycle, err = s.QueryActiveOllamaCycle("monthly")
	if err != nil || cycle == nil || cycle.ResetsAt != nil {
		t.Fatalf("reset not cleared: %+v, %v", cycle, err)
	}
	oldCycles, err := s.QueryOllamaCycleHistory("monthly")
	if err != nil || len(oldCycles) != 1 || oldCycles[0].ResetsAt == nil || !oldCycles[0].ResetsAt.Equal(reset) {
		t.Fatalf("closed cycle was changed: %+v, %v", oldCycles, err)
	}
}

func TestOllamaStore_CycleErrors(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	defer s.Close()

	if _, _, err := s.QueryOllamaCycleOrigin(&OllamaResetCycle{QuotaName: "monthly"}); err == nil || !strings.Contains(err.Error(), "failed to query ollama cycle origin") {
		t.Errorf("QueryOllamaCycleOrigin error = %v", err)
	}
	if err := s.UpdateOllamaCycleReset("monthly", nil); err == nil || !strings.Contains(err.Error(), "failed to update ollama cycle reset") {
		t.Errorf("UpdateOllamaCycleReset error = %v", err)
	}
}
