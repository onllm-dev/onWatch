package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// Regression test: the agent re-reads the same statusline file every poll. An
// unchanged file (same mtime) is already stored and processed, so it must not
// reach the tracker again. Here Claude Code rewrote the file with a resets_at
// that had already passed; replaying it made the tracker detect a time-based
// reset on every poll, closing and reopening the cycle and notifying each time.
func TestAnthropicAgent_UnchangedStatuslineIsNotReprocessed(t *testing.T) {
	pastReset := time.Now().Add(-10 * time.Minute).Unix()
	path := writeStatusline(t, fmt.Sprintf(
		`{"rate_limits":{"five_hour":{"used_percentage":40,"resets_at":%d}}}`, pastReset))

	str, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { str.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := tracker.NewAnthropicTracker(str, logger)
	resets := 0
	tr.SetOnReset(func(string) { resets++ })

	ag := NewAnthropicAgent(api.NewAnthropicClient("unused", logger), str, tr, time.Minute, logger, nil)
	ag.statuslinePath = path
	ag.statuslineStaleness = statuslineStalenessDefault
	ag.SetAPIPollCycleInterval(0)
	ag.SetAPIPollingDisabled(true)

	for i := 0; i < 3; i++ {
		ag.poll(context.Background())
	}

	if resets != 0 {
		t.Fatalf("resets = %d, want 0: the unchanged statusline sample was replayed into the tracker", resets)
	}
	history, err := str.QueryAnthropicCycleHistory("five_hour")
	if err != nil {
		t.Fatalf("QueryAnthropicCycleHistory: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("closed cycles = %d, want 0", len(history))
	}
}

// A configured statusline staleness widens how late a legitimate statusline
// sample can be (after a restart, for example), so the tracker's reorder
// window must follow it. Otherwise a replay 10 minutes behind, allowed by a
// 30 minute staleness, is read as current and reopens the previous window.
func TestAnthropicAgent_StatuslineStalenessSetsTrackerReorderWindow(t *testing.T) {
	str, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { str.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := tracker.NewAnthropicTracker(str, logger)
	resets := 0
	tr.SetOnReset(func(string) { resets++ })
	ag := NewAnthropicAgent(api.NewAnthropicClient("unused", logger), str, tr, time.Minute, logger, nil)
	ag.SetStatuslineStaleness(30 * time.Minute)

	base := time.Now().UTC().Truncate(time.Second)
	oldResets := base.Add(30 * time.Minute)
	newResets := oldResets.Add(5 * time.Hour)
	snap := func(at time.Time, util float64, resetsAt time.Time) *api.AnthropicSnapshot {
		return &api.AnthropicSnapshot{CapturedAt: at, Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: util, ResetsAt: &resetsAt}}}
	}
	if err := tr.Process(snap(base.Add(10*time.Minute), 1, newResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if err := tr.Process(snap(base, 80, oldResets)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resets != 0 {
		t.Fatalf("resets = %d, want 0: a replay inside the configured staleness is late, not current", resets)
	}
}
