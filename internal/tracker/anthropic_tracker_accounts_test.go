package tracker

import (
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// Two Claude logins report the same quota with different windows. Fed through
// one tracker per account, alternating samples keep one cycle each and count
// only each account's own climb. Fed through a single tracker (the pre-fix
// wiring), every alternation reads as a reset.
func TestAnthropicTrackerPerAccountSurvivesInterleaving(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := s.EnsureAnthropicAccount("uuid-a", "A", true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.EnsureAnthropicAccount("uuid-b", "B", false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	resetA := now.Add(2 * time.Hour)
	resetB := now.Add(4 * time.Hour)
	stream := []*api.AnthropicSnapshot{
		{AccountID: a, CapturedAt: now, Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 10, ResetsAt: &resetA}}},
		{AccountID: b, CapturedAt: now.Add(time.Minute), Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 20, ResetsAt: &resetB}}},
		{AccountID: a, CapturedAt: now.Add(2 * time.Minute), Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 30, ResetsAt: &resetA}}},
		{AccountID: b, CapturedAt: now.Add(3 * time.Minute), Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 40, ResetsAt: &resetB}}},
	}
	trackers := map[int64]*AnthropicTracker{
		a: NewAnthropicTrackerForAccount(s, nil, a),
		b: NewAnthropicTrackerForAccount(s, nil, b),
	}
	for _, snap := range stream {
		if err := trackers[snap.AccountID].Process(snap); err != nil {
			t.Fatal(err)
		}
	}
	for account, wantDelta := range map[int64]float64{a: 20, b: 20} {
		active, err := s.QueryActiveAnthropicCycleForAccount(account, "five_hour")
		if err != nil || active == nil {
			t.Fatalf("account %d: active cycle %+v, %v", account, active, err)
		}
		if active.TotalDelta != wantDelta {
			t.Errorf("account %d: delta %.0f, want %.0f", account, active.TotalDelta, wantDelta)
		}
		if closed, _ := s.QueryAnthropicCycleHistoryForAccount(account, "five_hour"); len(closed) != 0 {
			t.Errorf("account %d: %d cycles closed by interleaving", account, len(closed))
		}
	}

	// A sample for one account must never land in another account's tracker.
	if err := trackers[a].Process(stream[1]); err == nil {
		t.Error("tracker for A accepted a sample for B")
	}

	// Negative control: one shared tracker splits cycles on every alternation.
	shared, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	single := NewAnthropicTracker(shared, nil)
	for _, snap := range stream {
		copy := *snap
		copy.AccountID = 0
		if err := single.Process(&copy); err != nil {
			t.Fatal(err)
		}
	}
	if closed, _ := shared.QueryAnthropicCycleHistory("five_hour"); len(closed) < 3 {
		t.Errorf("negative control: %d closed cycles, expected the shared tracker to split on each alternation", len(closed))
	}
}

// The System default's tracker follows a /login switch in ~/.claude: B's
// samples open B's own cycle, A's cycle is left as it was, and A's last values
// are not used as B's baseline.
func TestAnthropicDefaultTrackerFollowsTheLoginSwitch(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := s.EnsureAnthropicAccount("uuid-a", "A", true)
	tr := NewAnthropicTracker(s, nil)
	now := time.Now().UTC()
	reset := now.Add(3 * time.Hour)
	if err := tr.Process(makeAnthropicSnapshot(now, "five_hour", 80, &reset)); err != nil {
		t.Fatal(err)
	}

	b, _ := s.EnsureAnthropicAccount("uuid-b", "B", true)
	if tr.AccountID() != b {
		t.Fatalf("tracker account = %d, want the new default %d", tr.AccountID(), b)
	}
	if err := tr.Process(makeAnthropicSnapshot(now.Add(time.Minute), "five_hour", 5, &reset)); err != nil {
		t.Fatal(err)
	}
	ca, _ := s.QueryActiveAnthropicCycleForAccount(a, "five_hour")
	cb, _ := s.QueryActiveAnthropicCycleForAccount(b, "five_hour")
	if ca == nil || ca.PeakUtilization != 80 {
		t.Fatalf("A's cycle = %+v, want it untouched at 80", ca)
	}
	if cb == nil || cb.PeakUtilization != 5 || cb.TotalDelta != 0 {
		t.Fatalf("B's cycle = %+v, want its own cycle at 5 with no delta from A", cb)
	}
	if hist, _ := s.QueryAnthropicCycleHistoryForAccount(a, "five_hour", 10); len(hist) != 0 {
		t.Fatalf("A's cycle was closed by B's sample: %+v", hist)
	}
}
