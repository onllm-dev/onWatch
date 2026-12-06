package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// OllamaQuotaFormat mirrors the other quota-list providers.
type OllamaQuotaFormat string

const (
	OllamaQuotaFormatCurrency OllamaQuotaFormat = "currency"
	OllamaQuotaFormatPercent  OllamaQuotaFormat = "percent"
)

const (
	OllamaQuotaMonthly = "monthly"
	OllamaQuotaSession = "session"
	OllamaQuotaWeekly  = "weekly"
)

// OllamaQuota is one tracked quota window. Used and Limit are in USD when
// Format is currency, and in percentage points when Format is percent.
type OllamaQuota struct {
	Name        string
	Used        float64
	Limit       float64
	Utilization float64 // percentage of the quota consumed
	Format      OllamaQuotaFormat
	ResetsAt    *time.Time
}

// OllamaModelUsage describes a model in the usage history's selected range,
// not necessarily a billing month. Cost is zero if the API omitted usage_usd;
// Usage retains the distinction between an omitted value and a reported zero.
type OllamaModelUsage struct {
	Name         string
	RequestCount int
	Cost         float64
}

// OllamaSnapshot is a point-in-time capture of Ollama Cloud usage.
type OllamaSnapshot struct {
	ID         int64
	CapturedAt time.Time
	RawJSON    string

	Plan         string
	AccountName  string
	AccountEmail string

	// Monthly values are known only for a credit-based included balance.
	// Their zero values on legacy plans do not indicate monthly usage.
	MonthlyUsedUSD  float64
	MonthlyLimitUSD float64
	// ExtraCostUSD is kept for older snapshots. The current usage API reports
	// total request value, not extra charges, so new snapshots leave it zero.
	ExtraCostUSD  float64
	ActivityStart *time.Time
	ActivityEnd   *time.Time

	PurchasedBalanceUSD *float64 // remaining unexpired purchased credits
	Balance             *OllamaBalanceResponse
	Usage               *OllamaUsageResponse
	Models              []OllamaModelUsage
	Quotas              []OllamaQuota
}

// OllamaBalanceResponse is the response to GET /api/balance. Included is
// either a monthly credit balance or a pair of legacy percentage windows.
type OllamaBalanceResponse struct {
	Included  OllamaIncludedBalance  `json:"included"`
	Purchased OllamaPurchasedBalance `json:"purchased"`
}

type OllamaIncludedBalance struct {
	BalanceUSD   *float64             `json:"balance_usd,omitempty"`
	AllowanceUSD *float64             `json:"allowance_usd,omitempty"`
	Period       *OllamaBalancePeriod `json:"period,omitempty"`
	Session      *OllamaLegacyBalance `json:"session,omitempty"`
	Weekly       *OllamaLegacyBalance `json:"weekly,omitempty"`
}

type OllamaBalancePeriod struct {
	From  time.Time `json:"from"`  // inclusive
	Until time.Time `json:"until"` // exclusive
}

// OllamaLegacyBalance is a session or weekly window. Windows end at fixed times
// (every 5 hours, and Monday 00:00 UTC), so ResetsAt does not move with usage.
type OllamaLegacyBalance struct {
	RemainingPercent *float64  `json:"remaining_percent"`
	ResetsAt         time.Time `json:"resets_at"`
}

type OllamaPurchasedBalance struct {
	BalanceUSD *float64 `json:"balance_usd"`
}

// ParseOllamaBalance accepts both documented shapes. Only the amounts that make
// up a quota are required: any other missing field stays unknown, so it neither
// fails the poll nor becomes a reported zero.
func ParseOllamaBalance(data []byte) (*OllamaBalanceResponse, error) {
	var resp OllamaBalanceResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	i := resp.Included
	credits := i.BalanceUSD != nil && i.AllowanceUSD != nil
	windows := false
	for name, window := range map[string]*OllamaLegacyBalance{"session": i.Session, "weekly": i.Weekly} {
		if window == nil || window.RemainingPercent == nil {
			continue
		}
		if *window.RemainingPercent < 0 || *window.RemainingPercent > 100 {
			return nil, fmt.Errorf("included.%s.remaining_percent outside 0-100", name)
		}
		windows = true
	}
	if credits == windows {
		return nil, fmt.Errorf("included must contain either credits or usage windows")
	}
	if p := i.Period; p != nil && !p.Until.IsZero() && !p.Until.After(p.From) {
		return nil, fmt.Errorf("included period ends before it starts")
	}
	return &resp, nil
}

// OllamaUsageMetrics uses pointers for optional amounts and for request_count
// so a missing value cannot be mistaken for a measured zero. InputTokens
// already includes CachedInputTokens.
type OllamaUsageMetrics struct {
	RequestCount      *int     `json:"request_count"`
	UsageUSD          *float64 `json:"usage_usd,omitempty"`
	InputTokens       *int64   `json:"input_tokens,omitempty"`
	CachedInputTokens *int64   `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int64   `json:"output_tokens,omitempty"`
}

type OllamaUsageGroup struct {
	Model string `json:"model"`
	OllamaUsageMetrics
}

type OllamaUsageSummary struct {
	OllamaUsageMetrics
	Groups    []OllamaUsageGroup  `json:"groups"`
	Remainder *OllamaUsageMetrics `json:"remainder,omitempty"`
}

type OllamaUsageBucket struct {
	From    time.Time `json:"from"`
	Until   time.Time `json:"until"`
	Partial bool      `json:"partial,omitempty"`
	OllamaUsageSummary
}

// OllamaUsageResponse is the current GET /api/usage history response. The
// selected range is separate from the included balance's billing period.
type OllamaUsageResponse struct {
	Range       string              `json:"range"`
	Scope       string              `json:"scope"`
	Granularity string              `json:"granularity"`
	GroupBy     string              `json:"group_by,omitempty"`
	From        time.Time           `json:"from"`
	Until       time.Time           `json:"until"`
	Totals      OllamaUsageSummary  `json:"totals"`
	Buckets     []OllamaUsageBucket `json:"buckets"`
}

func validateOllamaMetrics(m OllamaUsageMetrics) error {
	if m.RequestCount == nil || *m.RequestCount < 0 {
		return fmt.Errorf("missing or invalid request_count")
	}
	return nil
}

func validateOllamaSummary(s OllamaUsageSummary, grouped bool) error {
	if err := validateOllamaMetrics(s.OllamaUsageMetrics); err != nil {
		return err
	}
	if grouped && s.Groups == nil {
		return fmt.Errorf("missing model groups")
	}
	for _, g := range s.Groups {
		if g.Model == "" {
			return fmt.Errorf("missing group model")
		}
		if err := validateOllamaMetrics(g.OllamaUsageMetrics); err != nil {
			return err
		}
	}
	if s.Remainder != nil {
		if err := validateOllamaMetrics(*s.Remainder); err != nil {
			return err
		}
	}
	return nil
}

// ParseOllamaUsage decodes the documented usage history, including groups,
// buckets and the remainder. Legacy usage may contain only request counts.
func ParseOllamaUsage(data []byte) (*OllamaUsageResponse, error) {
	var resp OllamaUsageResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if resp.From.IsZero() || resp.Until.IsZero() || resp.Until.Before(resp.From) || resp.Buckets == nil {
		return nil, fmt.Errorf("incomplete usage history")
	}
	if (resp.Range != "24h" && resp.Range != "7d" && resp.Range != "30d") ||
		(resp.Scope != "self" && resp.Scope != "team") ||
		(resp.Range == "24h" && resp.Granularity != "hour") ||
		(resp.Range != "24h" && resp.Granularity != "day") ||
		(resp.GroupBy != "" && resp.GroupBy != "model") {
		return nil, fmt.Errorf("unsupported usage range, scope, granularity or grouping")
	}
	grouped := resp.GroupBy == "model"
	if err := validateOllamaSummary(resp.Totals, grouped); err != nil {
		return nil, fmt.Errorf("totals: %w", err)
	}
	for i, b := range resp.Buckets {
		if b.From.IsZero() || b.Until.IsZero() || b.Until.Before(b.From) {
			return nil, fmt.Errorf("bucket %d: invalid period", i)
		}
		if err := validateOllamaSummary(b.OllamaUsageSummary, grouped); err != nil {
			return nil, fmt.Errorf("bucket %d: %w", i, err)
		}
	}
	return &resp, nil
}

// OllamaMeResponse is the best-effort account response from POST /api/me.
type OllamaMeResponse struct {
	Email     string     `json:"Email"`
	Name      string     `json:"Name"`
	Plan      string     `json:"Plan"`
	CreatedAt *time.Time `json:"CreatedAt"`
}

func ParseOllamaMe(data []byte) (*OllamaMeResponse, error) {
	var resp OllamaMeResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// clampOllamaPercent keeps a utilization percentage within the range the
// dashboard and cycle tracker expect.
func clampOllamaPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// ollamaReportedReset returns nil when the API did not report a reset time.
func ollamaReportedReset(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// BuildOllamaSnapshot combines current balance with optional usage history
// and account information. Usage costs are not necessarily extra charges.
func BuildOllamaSnapshot(balance *OllamaBalanceResponse, usage *OllamaUsageResponse, me *OllamaMeResponse, rawJSON string, capturedAt time.Time) *OllamaSnapshot {
	snap := &OllamaSnapshot{CapturedAt: capturedAt.UTC(), RawJSON: rawJSON, Balance: balance, Usage: usage}
	if me != nil {
		snap.Plan = strings.ToLower(strings.TrimSpace(me.Plan))
		snap.AccountName = strings.TrimSpace(me.Name)
		snap.AccountEmail = strings.TrimSpace(me.Email)
	}
	if balance != nil {
		snap.PurchasedBalanceUSD = balance.Purchased.BalanceUSD
		i := balance.Included
		if i.BalanceUSD != nil && i.AllowanceUSD != nil {
			snap.MonthlyLimitUSD = *i.AllowanceUSD
			// A refund or grant can push the remaining balance above the
			// allowance, and a negative balance can push spend past it. Keep
			// the reported spend non-negative and clamp the percentage.
			snap.MonthlyUsedUSD = *i.AllowanceUSD - *i.BalanceUSD
			if snap.MonthlyUsedUSD < 0 {
				snap.MonthlyUsedUSD = 0
			}
			util := 0.0
			if snap.MonthlyLimitUSD > 0 {
				util = clampOllamaPercent(snap.MonthlyUsedUSD / snap.MonthlyLimitUSD * 100)
			}
			var reset *time.Time
			if i.Period != nil {
				reset = ollamaReportedReset(i.Period.Until)
			}
			snap.Quotas = append(snap.Quotas, OllamaQuota{
				Name: OllamaQuotaMonthly, Used: snap.MonthlyUsedUSD, Limit: snap.MonthlyLimitUSD,
				Utilization: util, Format: OllamaQuotaFormatCurrency, ResetsAt: reset,
			})
		} else {
			for _, item := range []struct {
				name   string
				window *OllamaLegacyBalance
			}{{OllamaQuotaSession, i.Session}, {OllamaQuotaWeekly, i.Weekly}} {
				if item.window == nil || item.window.RemainingPercent == nil {
					continue
				}
				used := 100 - *item.window.RemainingPercent
				snap.Quotas = append(snap.Quotas, OllamaQuota{
					Name: item.name, Used: used, Limit: 100, Utilization: used,
					Format: OllamaQuotaFormatPercent, ResetsAt: ollamaReportedReset(item.window.ResetsAt),
				})
			}
		}
	}
	if usage != nil {
		snap.ActivityStart = &usage.From
		snap.ActivityEnd = &usage.Until
		for _, group := range usage.Totals.Groups {
			model := OllamaModelUsage{Name: group.Model}
			if group.RequestCount != nil {
				model.RequestCount = *group.RequestCount
			}
			if group.UsageUSD != nil {
				model.Cost = *group.UsageUSD
			}
			snap.Models = append(snap.Models, model)
		}
	}
	return snap
}

// OllamaNextReset and OllamaResetAnchor remain for compatibility with older
// snapshots. Current quota resets come from /api/balance instead.
func OllamaNextReset(anchor, now time.Time) time.Time {
	anchor = anchor.UTC()
	now = now.UTC()
	day := anchor.Day()
	h, m, s := anchor.Clock()
	candidate := ollamaAnchoredDate(now.Year(), now.Month(), day, h, m, s)
	if !candidate.After(now) {
		firstOfNext := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		candidate = ollamaAnchoredDate(firstOfNext.Year(), firstOfNext.Month(), day, h, m, s)
	}
	return candidate
}

func ollamaAnchoredDate(year int, month time.Month, day, h, m, s int) time.Time {
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, h, m, s, 0, time.UTC)
}

func OllamaResetAnchor(resetDay int, createdAt *time.Time, now time.Time) *time.Time {
	if resetDay >= 1 && resetDay <= 31 {
		t := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, resetDay-1)
		if t.Day() != resetDay {
			t = time.Date(2000, time.January, resetDay, 0, 0, 0, 0, time.UTC)
		}
		return &t
	}
	if createdAt != nil && !createdAt.IsZero() {
		return createdAt
	}
	return nil
}

// ApplyResetAnchor fills a missing reset on a historical monthly quota. It
// must never replace an authoritative reset returned by /api/balance.
func (s *OllamaSnapshot) ApplyResetAnchor(anchor time.Time) {
	if s == nil || anchor.IsZero() {
		return
	}
	next := OllamaNextReset(anchor, s.CapturedAt)
	for i := range s.Quotas {
		if s.Quotas[i].Name == OllamaQuotaMonthly && s.Quotas[i].ResetsAt == nil {
			t := next
			s.Quotas[i].ResetsAt = &t
		}
	}
}
