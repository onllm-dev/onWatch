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
