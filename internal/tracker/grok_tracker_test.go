package tracker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

func TestGrokTracker_ProcessAndSummary(t *testing.T) {
	dir := t.TempDir()
	dbp := filepath.Join(dir, "t.db")
	s, _ := store.New(dbp)
	defer s.Close()
	defer os.Remove(dbp)

	tr := NewGrokTracker(s, nil)

	now := time.Now().UTC()
	snap := &api.GrokSnapshot{
		CapturedAt: now,
		Quotas: []api.GrokQuota{
			{Name: "credits", Utilization: 10.0, Status: "healthy"},
		},
	}
	if err := tr.Process(snap); err != nil {
		t.Fatalf("process1: %v", err)
	}

	// second higher
	snap2 := &api.GrokSnapshot{
		CapturedAt: now.Add(time.Minute),
		Quotas: []api.GrokQuota{
			{Name: "credits", Utilization: 15.0},
		},
	}
	_ = tr.Process(snap2)

	sum := tr.GetGrokSummary(1, "credits", snap2)
	if sum == nil || sum.CurrentUtil != 15.0 {
		t.Errorf("summary util: %v", sum)
	}
	if sum.CompletedCycles != 0 {
		t.Errorf("CompletedCycles = %d, want 0 while the only cycle is open", sum.CompletedCycles)
	}
}

// A closed cycle keeps the peak and the usage it saw while open, and only
// closed cycles count as completed.
func TestGrokTracker_ClosedCycleKeepsItsPeakAndDelta(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	tr := NewGrokTracker(s, nil)
	now := time.Now().UTC()
	var last *api.GrokSnapshot
	for i, util := range []float64{10, 15, 20, 2} {
		last = &api.GrokSnapshot{CapturedAt: now.Add(time.Duration(i) * time.Minute), Quotas: []api.GrokQuota{{Name: "credits", Utilization: util}}}
		if err := tr.Process(last); err != nil {
			t.Fatalf("process %v: %v", util, err)
		}
	}

	sum := tr.GetGrokSummary(1, "credits", last)
	if sum.CompletedCycles != 1 {
		t.Fatalf("CompletedCycles = %d, want 1", sum.CompletedCycles)
	}
	if sum.AvgPerCycle != 10 {
		t.Errorf("AvgPerCycle = %v, want 10 (10%% -> 20%%)", sum.AvgPerCycle)
	}
	if sum.PeakCycle != 20 {
		t.Errorf("PeakCycle = %v, want 20", sum.PeakCycle)
	}
}
