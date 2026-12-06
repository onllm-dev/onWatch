package tracker

import (
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// Statusline snapshots are stamped with the file mtime, API snapshots with the
// poll time, and the agent hands the unchanged statusline snapshot to the
// tracker on every poll. After a hybrid API poll, the next statusline poll
// therefore replays a sample OLDER than the one the tracker just processed.
//
// Regression test: a replayed pre-reset sample must not be read as another
// reset. Before the fix it closed the new cycle at a time before its own start
// and reopened a cycle with the old resets_at (a reset ping-pong, with a
// duplicate reset notification).
func TestAnthropicTracker_Process_OlderSampleAfterResetIsIgnored(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(time.Second)
	oldResets := base.Add(30 * time.Minute)
	newResets := oldResets.Add(5 * time.Hour)

	tr := NewAnthropicTracker(s, nil)
	resets := 0
	tr.SetOnReset(func(string) { resets++ })

	// Pre-reset statusline sample, then an API poll that sees the new window.
	if err := tr.Process(makeAnthropicSnapshot(base, "five_hour", 80, &oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	apiAt := base.Add(2 * time.Minute)
	if err := tr.Process(makeAnthropicSnapshot(apiAt, "five_hour", 1, &newResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 1 {
		t.Fatalf("resets after API poll = %d, want 1", resets)
	}

	// The next poll replays the unchanged, older statusline sample.
	if err := tr.Process(makeAnthropicSnapshot(base, "five_hour", 80, &oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 1 {
		t.Fatalf("resets after replaying an older sample = %d, want 1", resets)
	}

	cycle, err := s.QueryActiveAnthropicCycle("five_hour")
	if err != nil || cycle == nil {
		t.Fatalf("QueryActiveAnthropicCycle = %v, %v", cycle, err)
	}
	if cycle.ResetsAt == nil || !cycle.ResetsAt.Equal(newResets) {
		t.Fatalf("active cycle resets_at = %v, want %v", cycle.ResetsAt, newResets)
	}
	if cycle.PeakUtilization != 1 {
		t.Fatalf("active cycle peak = %v, want 1 (the older sample must not count)", cycle.PeakUtilization)
	}
	history, err := s.QueryAnthropicCycleHistory("five_hour")
	if err != nil {
		t.Fatalf("QueryAnthropicCycleHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("closed cycles = %d, want 1", len(history))
	}
}

// The same guard must hold across a restart, when the tracker has no memory of
// what it processed: a sample older than the active cycle's start predates the
// cycle and must be skipped.
func TestAnthropicTracker_Process_SampleBeforeActiveCycleStartIsIgnoredAfterRestart(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(time.Second)
	oldResets := base.Add(30 * time.Minute)
	newResets := oldResets.Add(5 * time.Hour)

	before := NewAnthropicTracker(s, nil)
	if err := before.Process(makeAnthropicSnapshot(base, "five_hour", 80, &oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if err := before.Process(makeAnthropicSnapshot(base.Add(2*time.Minute), "five_hour", 1, &newResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}

	// Restart: a fresh tracker sees the re-read statusline file first.
	after := NewAnthropicTracker(s, nil)
	resets := 0
	after.SetOnReset(func(string) { resets++ })
	if err := after.Process(makeAnthropicSnapshot(base, "five_hour", 80, &oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 0 {
		t.Fatalf("resets after restart replay = %d, want 0", resets)
	}
	cycle, err := s.QueryActiveAnthropicCycle("five_hour")
	if err != nil || cycle == nil {
		t.Fatalf("QueryActiveAnthropicCycle = %v, %v", cycle, err)
	}
	if cycle.ResetsAt == nil || !cycle.ResetsAt.Equal(newResets) {
		t.Fatalf("active cycle resets_at = %v, want %v", cycle.ResetsAt, newResets)
	}
	if cycle.PeakUtilization != 1 {
		t.Fatalf("active cycle peak = %v, want 1", cycle.PeakUtilization)
	}
}

// Replaying an older sample within one cycle must not inflate the tracked
// delta: 30 -> 42 (API) -> replayed 40 -> 43 is 13 points of real usage, not
// 12 + 3 counted against the stale 40.
func TestAnthropicTracker_Process_OlderSampleDoesNotInflateDelta(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(time.Second)
	resetsAt := base.Add(4 * time.Hour)
	tr := NewAnthropicTracker(s, nil)

	steps := []struct {
		at   time.Time
		util float64
	}{
		{base, 30},                      // statusline
		{base.Add(5 * time.Minute), 42}, // hybrid API poll
		{base.Add(4 * time.Minute), 40}, // unchanged statusline, replayed
		{base.Add(6 * time.Minute), 43}, // new statusline write
	}
	for _, st := range steps {
		if err := tr.Process(makeAnthropicSnapshot(st.at, "five_hour", st.util, &resetsAt)); err != nil {
			t.Fatalf("Process: %v", err)
		}
	}

	cycle, err := s.QueryActiveAnthropicCycle("five_hour")
	if err != nil || cycle == nil {
		t.Fatalf("QueryActiveAnthropicCycle = %v, %v", cycle, err)
	}
	if cycle.TotalDelta != 13 {
		t.Fatalf("total delta = %v, want 13", cycle.TotalDelta)
	}
	if cycle.PeakUtilization != 43 {
		t.Fatalf("peak = %v, want 43", cycle.PeakUtilization)
	}
}

// A legitimately late sample lags the newest one by at most the statusline
// staleness window. A larger lag means the wall clock stepped backward (NTP or
// RTC correction): skipping those samples would freeze tracking, and reset
// detection, until real time caught up with the pre-step clock.
func TestAnthropicTracker_Process_BackwardClockStepDoesNotSuppressSamples(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Second)
	ahead := now.Add(2 * time.Hour) // the clock ran 2h fast, then was corrected
	resetsAt := now.Add(3 * time.Hour)
	nextResetsAt := resetsAt.Add(5 * time.Hour)

	tr := NewAnthropicTracker(s, nil)
	resets := 0
	tr.SetOnReset(func(string) { resets++ })

	if err := tr.Process(makeAnthropicSnapshot(ahead, "five_hour", 10, &resetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	// After the correction, samples carry real time again.
	if err := tr.Process(makeAnthropicSnapshot(now, "five_hour", 25, &resetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	cycle, err := s.QueryActiveAnthropicCycle("five_hour")
	if err != nil || cycle == nil {
		t.Fatalf("QueryActiveAnthropicCycle = %v, %v", cycle, err)
	}
	if cycle.PeakUtilization != 25 || cycle.TotalDelta != 15 {
		t.Fatalf("after the step: peak=%v delta=%v, want 25 and 15", cycle.PeakUtilization, cycle.TotalDelta)
	}
	// A real reset right after the step is still detected.
	if err := tr.Process(makeAnthropicSnapshot(now.Add(time.Minute), "five_hour", 2, &nextResetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 1 {
		t.Fatalf("resets = %d, want 1", resets)
	}

	// Restart variant: a fresh tracker must not keep a cycle created under the
	// fast clock (cycle_start in the future) open against current samples.
	s2, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s2.Close()
	if err := NewAnthropicTracker(s2, nil).Process(makeAnthropicSnapshot(ahead, "five_hour", 10, &resetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	restarted := NewAnthropicTracker(s2, nil)
	restartResets := 0
	restarted.SetOnReset(func(string) { restartResets++ })
	if err := restarted.Process(makeAnthropicSnapshot(now, "five_hour", 30, &resetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if err := restarted.Process(makeAnthropicSnapshot(now.Add(time.Minute), "five_hour", 3, &nextResetsAt)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if restartResets != 1 {
		t.Fatalf("resets after restart = %d, want 1", restartResets)
	}
	history, err := s2.QueryAnthropicCycleHistory("five_hour")
	if err != nil || len(history) != 1 {
		t.Fatalf("closed cycles after restart = %v (%v), want 1", len(history), err)
	}
	if history[0].PeakUtilization != 30 {
		t.Fatalf("closed cycle peak = %v, want 30", history[0].PeakUtilization)
	}
}

// The reorder window follows the configured statusline staleness: with a 30
// minute window, a sample 10 minutes behind is still a late replay.
func TestAnthropicTracker_Process_ReorderWindowIsConfigurable(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(time.Second)
	oldResets := base.Add(30 * time.Minute)
	newResets := oldResets.Add(5 * time.Hour)

	tr := NewAnthropicTracker(s, nil)
	tr.SetReorderWindow(30 * time.Minute)
	resets := 0
	tr.SetOnReset(func(string) { resets++ })

	if err := tr.Process(makeAnthropicSnapshot(base.Add(10*time.Minute), "five_hour", 1, &newResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if err := tr.Process(makeAnthropicSnapshot(base, "five_hour", 80, &oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 0 {
		t.Fatalf("resets = %d, want 0 for a replay inside the window", resets)
	}
}
