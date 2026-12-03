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
