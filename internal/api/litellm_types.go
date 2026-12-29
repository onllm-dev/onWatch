package api

import "time"

// LiteLLMSnapshot is the budget state of one LiteLLM proxy virtual key, and of
// its team when the key belongs to one. Spend and budgets are US dollars as the
// proxy reports them. Pointers distinguish an absent budget from a zero one.
type LiteLLMSnapshot struct {
	ID         int64          `json:"-"`
	CapturedAt time.Time      `json:"captured_at"`
	KeyAlias   string         `json:"key_alias,omitempty"`
	KeyName    string         `json:"key_name,omitempty"`
	Blocked    bool           `json:"blocked,omitempty"`
	Key        LiteLLMBudget  `json:"key"`
	Team       *LiteLLMBudget `json:"team,omitempty"`
}

// LiteLLMBudget is one spend counter with its optional cap and reset schedule.
type LiteLLMBudget struct {
	Alias          string     `json:"alias,omitempty"`
	Spend          float64    `json:"spend"`
	MaxBudget      *float64   `json:"max_budget"`
	BudgetDuration *string    `json:"budget_duration,omitempty"`
	BudgetResetAt  *time.Time `json:"budget_reset_at,omitempty"`
}

// Utilization returns spend as a percent of the budget, or false when the
// budget is unlimited. A zero budget blocks every paid request, so it reads
// as fully used.
func (b LiteLLMBudget) Utilization() (float64, bool) {
	if b.MaxBudget == nil {
		return 0, false
	}
	if *b.MaxBudget <= 0 {
		return 100, true
	}
	return b.Spend / *b.MaxBudget * 100, true
}
