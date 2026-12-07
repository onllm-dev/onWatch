package tracker

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// Only closed cycles count as completed, and a closed cycle keeps the peak
// and the usage it saw while open.
func TestKimiTracker_SummaryCountsClosedCyclesOnly(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	tr := NewKimiTracker(s, nil)
	now := time.Now().UTC()
	process := func(i int, util float64) *api.KimiSnapshot {
		snap := &api.KimiSnapshot{CapturedAt: now.Add(time.Duration(i) * time.Minute), Quotas: []api.KimiQuota{{Name: "usage", Utilization: util}}}
		if err := tr.Process(snap); err != nil {
			t.Fatalf("process %v: %v", util, err)
		}
		return snap
	}

	snap := process(0, 10)
	snap = process(1, 15)
	if sum := tr.GetKimiSummary(1, "usage", snap); sum.CompletedCycles != 0 {
		t.Fatalf("CompletedCycles = %d while the only cycle is open, want 0", sum.CompletedCycles)
	}

	snap = process(2, 30)
	snap = process(3, 4)
	sum := tr.GetKimiSummary(1, "usage", snap)
	if sum.CompletedCycles != 1 {
		t.Fatalf("CompletedCycles = %d, want 1", sum.CompletedCycles)
	}
	if sum.AvgPerCycle != 20 {
		t.Errorf("AvgPerCycle = %v, want 20 (10%% -> 30%%)", sum.AvgPerCycle)
	}
	if sum.PeakCycle != 30 {
		t.Errorf("PeakCycle = %v, want 30", sum.PeakCycle)
	}
}
