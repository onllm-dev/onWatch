package web

import (
	"net/http"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

// litellmQuotas lists the key budget and, when the key's team has a budget,
// the team budget. Amounts are US dollars as the proxy reports them.
func litellmQuotas(s *api.LiteLLMSnapshot) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, 2)
	for _, item := range []struct {
		name, label string
		budget      *api.LiteLLMBudget
	}{{"key_budget", "Key Budget", &s.Key}, {"team_budget", "Team Budget", s.Team}} {
		b := item.budget
		// A team without a budget only caps rate, which is not a quota.
		if b == nil || (item.name == "team_budget" && b.MaxBudget == nil) {
			continue
		}
		q := map[string]interface{}{"name": item.name, "displayName": item.label, "used": b.Spend,
			"limit": b.MaxBudget, "budgetDuration": b.BudgetDuration, "unit": "usd"}
		if item.name == "team_budget" && b.Alias != "" {
			q["displayName"] = "Team Budget (" + b.Alias + ")"
		}
		if pct, ok := b.Utilization(); ok {
			q["utilization"] = pct
			q["remaining"] = *b.MaxBudget - b.Spend
			q["resetsAt"] = b.BudgetResetAt
		} else {
			// Unlimited: the card shows spend only, and the menubar omits the
			// meter rather than draw a 0% bar.
			q["utilizationUnknown"] = true
		}
		result = append(result, q)
	}
	return result
}

func (h *Handler) buildLiteLLMCurrent() map[string]interface{} {
	response, _, _ := h.buildLiteLLMCurrentOK()
	return response
}

func (h *Handler) buildLiteLLMCurrentOK() (response map[string]interface{}, readOK bool, hasData bool) {
	response = map[string]interface{}{"quotas": []interface{}{}}
	if h.store == nil {
		return response, true, false
	}
	snap, err := h.store.QueryLatestLiteLLM()
	if err != nil {
		return response, false, false
	}
	if snap == nil {
		return response, true, false
	}
	response["capturedAt"] = snap.CapturedAt
	response["keyAlias"] = snap.KeyAlias
	response["keyName"] = snap.KeyName
	response["blocked"] = snap.Blocked
	response["quotas"] = litellmQuotas(snap)
	applyDisplayModeToResponse(response, h.getDisplayMode("litellm"))
	return response, true, true
}

func litellmHistoryRows(snaps []*api.LiteLLMSnapshot) []map[string]interface{} {
	rows := make([]map[string]interface{}, 0, len(snaps))
	for _, snap := range snaps {
		rows = append(rows, map[string]interface{}{"capturedAt": snap.CapturedAt, "quotas": litellmQuotas(snap)})
	}
	return rows
}

func (h *Handler) historyLiteLLM(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		respondJSON(w, http.StatusOK, []interface{}{})
		return
	}
	start, end := parseProviderHistoryRange(r.URL.Query().Get("range"))
	snaps, err := h.store.QueryLiteLLMChartRange(start, end)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to query history")
		return
	}
	respondJSON(w, http.StatusOK, litellmHistoryRows(snaps))
}
