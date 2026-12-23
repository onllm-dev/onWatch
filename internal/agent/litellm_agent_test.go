package agent

import (
	"context"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

type litellmStub struct {
	calls     int
	snapshots []*api.LiteLLMSnapshot
	err       error
}

func (s *litellmStub) FetchSnapshot(context.Context) (*api.LiteLLMSnapshot, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.snapshots[s.calls-1], nil
}

type litellmNotifyRecorder struct{ statuses []notify.QuotaStatus }

func (r *litellmNotifyRecorder) Check(status notify.QuotaStatus) {
	r.statuses = append(r.statuses, status)
}

func litellmSnapshot(keySpend float64, keyReset time.Time, team *api.LiteLLMBudget) *api.LiteLLMSnapshot {
	budget := 5.0
	return &api.LiteLLMSnapshot{CapturedAt: time.Now().UTC(), KeyAlias: "ci-agent",
		Key: api.LiteLLMBudget{Spend: keySpend, MaxBudget: &budget, BudgetResetAt: &keyReset}, Team: team}
}

func newLiteLLMAgentDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestLiteLLMAgentPausedDoesNotPoll(t *testing.T) {
	client := &litellmStub{}
	ag := NewLiteLLMAgent(client, newLiteLLMAgentDB(t), time.Minute, nil, nil)
	ag.SetPollingCheck(func() bool { return false })
	ag.poll(context.Background())
	if client.calls != 0 {
		t.Fatal("poll ran while disabled")
	}
}

func TestLiteLLMAgentStoresSnapshotAndNotifies(t *testing.T) {
	db := newLiteLLMAgentDB(t)
	registry := NewPollStatusRegistry()
	SetPollStatusRegistry(registry)
	t.Cleanup(func() { SetPollStatusRegistry(nil) })

	reset := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	teamBudget := 20.0
	team := &api.LiteLLMBudget{Alias: "platform", Spend: 15, MaxBudget: &teamBudget, BudgetResetAt: &reset}
	unlimitedTeam := &api.LiteLLMBudget{Spend: 3}
	next := reset.Add(30 * 24 * time.Hour)
	client := &litellmStub{snapshots: []*api.LiteLLMSnapshot{
		litellmSnapshot(4, reset, team),
		// The proxy closed the key's budget period: spend is zero and the
		// reset moved forward. The team now has no budget.
		litellmSnapshot(0, next, unlimitedTeam),
	}}
	recorder := &litellmNotifyRecorder{}
	ag := NewLiteLLMAgent(client, db, time.Minute, nil, recorder)

	ag.poll(context.Background())
	got, err := db.QueryLatestLiteLLM()
	if err != nil || got == nil || got.Key.Spend != 4 || got.Team == nil || got.Team.Alias != "platform" {
		t.Fatalf("poll not stored: %+v %v", got, err)
	}
	if outcome, ok := registry.Get("litellm", ""); ok {
		t.Fatalf("successful poll left a failure status: %q", outcome)
	}
	if len(recorder.statuses) != 2 {
		t.Fatalf("statuses: %+v", recorder.statuses)
	}
	key, teamStatus := recorder.statuses[0], recorder.statuses[1]
	if key.QuotaKey != "key_budget" || key.Utilization != 80 || key.Limit != 5 || !key.ResetAt.Equal(reset) {
		t.Fatalf("key status: %+v", key)
	}
	if teamStatus.QuotaKey != "team_budget" || teamStatus.Utilization != 75 || teamStatus.Limit != 20 {
		t.Fatalf("team status: %+v", teamStatus)
	}

	recorder.statuses = nil
	ag.poll(context.Background())
	if len(recorder.statuses) != 2 || !recorder.statuses[0].ResetOccurred || recorder.statuses[0].QuotaKey != "key_budget" {
		t.Fatalf("reset not reported: %+v", recorder.statuses)
	}
	if recorder.statuses[1].ResetOccurred || recorder.statuses[1].Utilization != 0 {
		t.Fatalf("after reset: %+v", recorder.statuses[1])
	}
}

func TestLiteLLMAgentFailedPollIsRecorded(t *testing.T) {
	registry := NewPollStatusRegistry()
	SetPollStatusRegistry(registry)
	t.Cleanup(func() { SetPollStatusRegistry(nil) })
	db := newLiteLLMAgentDB(t)
	NewLiteLLMAgent(&litellmStub{err: api.ErrLiteLLMNoBudget}, db, time.Minute, nil, nil).poll(context.Background())
	if outcome, ok := registry.Get("litellm", ""); !ok || outcome != PollOutcomeAuth {
		t.Fatalf("outcome %q %v", outcome, ok)
	}
	if got, _ := db.QueryLatestLiteLLM(); got != nil {
		t.Fatal("failed poll stored a snapshot")
	}
}
