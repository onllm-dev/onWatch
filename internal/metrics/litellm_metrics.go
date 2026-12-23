package metrics

import (
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/prometheus/client_golang/prometheus"
)

func (m *Metrics) scrapeLiteLLM(s *store.Store, staleThreshold time.Duration) {
	snap, err := s.QueryLatestLiteLLM()
	if err != nil {
		m.scrapeErrorsTotal.WithLabelValues("litellm", "query_failed").Inc()
		return
	}
	if snap == nil {
		return
	}
	m.recordLastCycleAge("litellm", defaultAccountID, snap.CapturedAt, staleThreshold)
	for _, item := range []struct {
		name   string
		budget *api.LiteLLMBudget
	}{{"key_budget", &snap.Key}, {"team_budget", snap.Team}} {
		if item.budget == nil {
			continue
		}
		pct, ok := item.budget.Utilization()
		if !ok {
			continue
		}
		labels := prometheus.Labels{"provider": "litellm", "quota_type": item.name, "account_id": defaultAccountID}
		m.quotaUtilization.With(labels).Set(pct)
		if item.budget.BudgetResetAt != nil && item.budget.BudgetResetAt.After(time.Now()) {
			m.quotaResetTimestamp.With(labels).Set(float64(item.budget.BudgetResetAt.Unix()))
		}
	}
}
