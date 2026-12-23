package agent

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

type litellmFetcher interface {
	FetchSnapshot(context.Context) (*api.LiteLLMSnapshot, error)
}

type litellmNotifier interface {
	Check(notify.QuotaStatus)
}

// LiteLLMAgent polls a LiteLLM proxy for a virtual key's budget, and its team's.
type LiteLLMAgent struct {
	client       litellmFetcher
	store        *store.Store
	interval     time.Duration
	logger       *slog.Logger
	notifier     litellmNotifier
	pollingCheck func() bool
}

func NewLiteLLMAgent(client litellmFetcher, store *store.Store, interval time.Duration, logger *slog.Logger, notifier litellmNotifier) *LiteLLMAgent {
	if logger == nil {
		logger = slog.Default()
	}
	return &LiteLLMAgent{client: client, store: store, interval: interval, logger: logger, notifier: notifier}
}

func (a *LiteLLMAgent) SetPollingCheck(check func() bool) { a.pollingCheck = check }

func (a *LiteLLMAgent) Run(ctx context.Context) error {
	a.poll(ctx)
	ticker := time.NewTicker(a.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			a.poll(ctx)
		}
	}
}

func (a *LiteLLMAgent) poll(ctx context.Context) {
	if a.client == nil || a.store == nil || (a.pollingCheck != nil && !a.pollingCheck()) {
		return
	}
	snap, err := a.client.FetchSnapshot(ctx)
	if err != nil {
		if ctx.Err() == nil {
			if errors.Is(err, api.ErrLiteLLMRateLimited) {
				a.logger.Warn("LiteLLM rate-limited")
			} else {
				a.logger.Error("LiteLLM polling failed", "error", err)
			}
			pollFailed("litellm", "", err)
		}
		return
	}
	var previous *api.LiteLLMSnapshot
	if a.notifier != nil {
		previous, err = a.store.QueryLatestLiteLLM()
		if err != nil {
			a.logger.Warn("Could not read previous LiteLLM snapshot", "error", err)
		}
	}
	if _, err := a.store.InsertLiteLLMSnapshot(snap); err != nil {
		a.logger.Error("LiteLLM snapshot storage failed", "error", err)
		// Nothing was stored, so the dashboard must not treat this poll as fresh.
		pollFailed("litellm", "", err)
		return
	}
	pollSucceeded("litellm", "")
	if a.notifier == nil {
		return
	}
	var oldKey, oldTeam *api.LiteLLMBudget
	if previous != nil {
		oldKey, oldTeam = &previous.Key, previous.Team
	}
	for _, item := range []struct {
		name     string
		budget   *api.LiteLLMBudget
		previous *api.LiteLLMBudget
	}{{"key_budget", &snap.Key, oldKey}, {"team_budget", snap.Team, oldTeam}} {
		if item.budget == nil {
			continue
		}
		pct, ok := item.budget.Utilization()
		if !ok {
			continue
		}
		// The proxy moves budget_reset_at forward and zeroes spend when a
		// budget period ends.
		if item.previous != nil && item.previous.BudgetResetAt != nil && item.budget.BudgetResetAt != nil &&
			item.budget.BudgetResetAt.After(*item.previous.BudgetResetAt) {
			a.notifier.Check(notify.QuotaStatus{Provider: "litellm", QuotaKey: item.name, ResetOccurred: true})
		}
		a.notifier.Check(notify.QuotaStatus{Provider: "litellm", QuotaKey: item.name, Utilization: pct,
			Limit: *item.budget.MaxBudget, ResetAt: derefTime(item.budget.BudgetResetAt)})
	}
}
