package api

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

const testCreditBalance = `{"included":{"balance_usd":72.5,"allowance_usd":100,"period":{"from":"2026-09-15T09:30:00Z","until":"2026-10-15T09:30:00Z"}},"purchased":{"balance_usd":25}}`
const testLegacyBalance = `{"included":{"session":{"remaining_percent":75,"resets_at":"2026-10-01T07:00:00Z"},"weekly":{"remaining_percent":40,"resets_at":"2026-10-05T00:00:00Z"}},"purchased":{"balance_usd":0}}`
const testUsageHistory = `{
  "range":"7d","scope":"self","granularity":"day","group_by":"model",
  "from":"2026-09-24T00:00:00Z","until":"2026-10-01T02:30:00Z",
  "totals":{"request_count":16,"usage_usd":0.0268,"input_tokens":116000,"cached_input_tokens":60000,"output_tokens":15000,
    "groups":[{"model":"alpha","request_count":12,"usage_usd":0.0132,"input_tokens":96000,"cached_input_tokens":60000,"output_tokens":12000},{"model":"legacy","request_count":2}],
    "remainder":{"request_count":2,"usage_usd":0.0036}},
  "buckets":[{"from":"2026-09-30T00:00:00Z","until":"2026-10-01T00:00:00Z","request_count":8,"usage_usd":0.0166,"groups":[{"model":"alpha","request_count":6,"usage_usd":0.0066}]},
    {"from":"2026-10-01T00:00:00Z","until":"2026-10-01T02:30:00Z","partial":true,"request_count":8,"groups":[{"model":"alpha","request_count":6},{"model":"legacy","request_count":2}]}]
}`

func testOllamaTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func closeOllama(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestParseOllamaCreditBalanceAndSnapshot(t *testing.T) {
	balance, err := ParseOllamaBalance([]byte(testCreditBalance))
	if err != nil {
		t.Fatal(err)
	}
	usage, err := ParseOllamaUsage([]byte(testUsageHistory))
	if err != nil {
		t.Fatal(err)
	}
	now := testOllamaTime(t, "2026-10-01T02:30:00Z")
	snap := BuildOllamaSnapshot(balance, usage, &OllamaMeResponse{Plan: " Pro ", Name: " name "}, "raw", now)
	if snap.Plan != "pro" || snap.AccountName != "name" || snap.Balance != balance || snap.Usage != usage || snap.RawJSON != "raw" {
		t.Errorf("snapshot metadata = %+v", snap)
	}
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 25 {
		t.Errorf("purchased = %v", snap.PurchasedBalanceUSD)
	}
	if snap.MonthlyUsedUSD != 27.5 || snap.MonthlyLimitUSD != 100 || snap.ExtraCostUSD != 0 {
		t.Errorf("monthly used/limit and extra = %v/%v/%v", snap.MonthlyUsedUSD, snap.MonthlyLimitUSD, snap.ExtraCostUSD)
	}
	if len(snap.Quotas) != 1 {
		t.Fatalf("quotas = %+v", snap.Quotas)
	}
	q := snap.Quotas[0]
	if q.Name != OllamaQuotaMonthly || q.Format != OllamaQuotaFormatCurrency || q.Used != 27.5 || q.Limit != 100 || !closeOllama(q.Utilization, 27.5) {
		t.Errorf("credit quota = %+v", q)
	}
	if q.ResetsAt == nil || !q.ResetsAt.Equal(testOllamaTime(t, "2026-10-15T09:30:00Z")) {
		t.Errorf("reset = %v", q.ResetsAt)
	}
	if snap.ActivityStart == nil || snap.ActivityEnd == nil || !snap.ActivityStart.Equal(usage.From) || !snap.ActivityEnd.Equal(usage.Until) {
		t.Errorf("activity period = %v - %v", snap.ActivityStart, snap.ActivityEnd)
	}
	if len(snap.Models) != 2 || snap.Models[0].Name != "alpha" || snap.Models[0].RequestCount != 12 || snap.Models[0].Cost != 0.0132 || snap.Models[1].Name != "legacy" || snap.Models[1].Cost != 0 {
		t.Errorf("models = %+v", snap.Models)
	}
}

func TestParseOllamaLegacyBalanceAndSnapshot(t *testing.T) {
	balance, err := ParseOllamaBalance([]byte(testLegacyBalance))
	if err != nil {
		t.Fatal(err)
	}
	usage, err := ParseOllamaUsage([]byte(testUsageHistory))
	if err != nil {
		t.Fatal(err)
	}
	snap := BuildOllamaSnapshot(balance, usage, nil, "", time.Now())
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 0 {
		t.Errorf("purchased zero must be present: %v", snap.PurchasedBalanceUSD)
	}
	if snap.MonthlyUsedUSD != 0 || snap.MonthlyLimitUSD != 0 || snap.ExtraCostUSD != 0 {
		t.Errorf("usage history must not become a monthly or extra cost: %+v", snap)
	}
	if len(snap.Quotas) != 2 {
		t.Fatalf("quotas = %+v", snap.Quotas)
	}
	for i, expected := range []struct {
		name  string
		used  float64
		reset string
	}{{"session", 25, "2026-10-01T07:00:00Z"}, {"weekly", 60, "2026-10-05T00:00:00Z"}} {
		q := snap.Quotas[i]
		if q.Name != expected.name || q.Used != expected.used || q.Limit != 100 || q.Utilization != expected.used || q.Format != OllamaQuotaFormatPercent || q.ResetsAt == nil || !q.ResetsAt.Equal(testOllamaTime(t, expected.reset)) {
			t.Errorf("quota = %+v, want %+v", q, expected)
		}
	}
}

func TestOllamaBalanceZerosAndPercentageUnits(t *testing.T) {
	balance, err := ParseOllamaBalance([]byte(`{"included":{"balance_usd":0,"allowance_usd":0,"period":{"from":"2026-09-15T00:00:00Z","until":"2026-10-15T00:00:00Z"}},"purchased":{"balance_usd":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	snap := BuildOllamaSnapshot(balance, nil, nil, "", time.Now())
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 0 || len(snap.Quotas) != 1 || snap.Quotas[0].Limit != 0 || snap.Quotas[0].Utilization != 0 || math.IsNaN(snap.Quotas[0].Utilization) {
		t.Fatalf("zero balance: %+v", snap)
	}
	// Remaining percent is a percentage, not a 0-1 fraction or used percent.
	balance, err = ParseOllamaBalance([]byte(`{"included":{"session":{"remaining_percent":0.75,"resets_at":"2026-10-01T07:00:00Z"},"weekly":{"remaining_percent":100,"resets_at":"2026-10-05T00:00:00Z"}},"purchased":{"balance_usd":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	snap = BuildOllamaSnapshot(balance, nil, nil, "", time.Now())
	if len(snap.Quotas) != 2 || !closeOllama(snap.Quotas[0].Utilization, 99.25) || snap.Quotas[1].Utilization != 0 {
		t.Fatalf("percentages: %+v", snap.Quotas)
	}
	balance, err = ParseOllamaBalance([]byte(strings.Replace(strings.Replace(testCreditBalance, `"balance_usd":72.5`, `"balance_usd":0.1`, 1), `"allowance_usd":100`, `"allowance_usd":0.3`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	snap = BuildOllamaSnapshot(balance, nil, nil, "", time.Now())
	if !closeOllama(snap.MonthlyUsedUSD, 0.2) || !closeOllama(snap.Quotas[0].Utilization, 200.0/3.0) {
		t.Errorf("fractional dollars / percent: %+v", snap.Quotas)
	}
}

// A refund, grant or negative reported balance must not produce a negative
// spent amount or a utilization outside 0-100.
func TestBuildOllamaSnapshotClampsMonthlyUsage(t *testing.T) {
	cases := []struct {
		name     string
		balance  string
		wantUsed float64
		wantUtil float64
	}{
		{
			name:     "balance above allowance",
			balance:  `{"included":{"balance_usd":120,"allowance_usd":100,"period":{"from":"2026-09-15T00:00:00Z","until":"2026-10-15T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
			wantUsed: 0,
			wantUtil: 0,
		},
		{
			name:     "negative balance",
			balance:  `{"included":{"balance_usd":-20,"allowance_usd":100,"period":{"from":"2026-09-15T00:00:00Z","until":"2026-10-15T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
			wantUsed: 120,
			wantUtil: 100,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			balance, err := ParseOllamaBalance([]byte(tc.balance))
			if err != nil {
				t.Fatal(err)
			}
			snap := BuildOllamaSnapshot(balance, nil, nil, "", time.Now())
			if !closeOllama(snap.MonthlyUsedUSD, tc.wantUsed) {
				t.Errorf("monthly used = %v, want %v", snap.MonthlyUsedUSD, tc.wantUsed)
			}
			if len(snap.Quotas) != 1 {
				t.Fatalf("quotas = %+v", snap.Quotas)
			}
			q := snap.Quotas[0]
			if !closeOllama(q.Used, tc.wantUsed) || !closeOllama(q.Utilization, tc.wantUtil) {
				t.Errorf("quota used/util = %v/%v, want %v/%v", q.Used, q.Utilization, tc.wantUsed, tc.wantUtil)
			}
			if q.Utilization < 0 || q.Utilization > 100 {
				t.Errorf("utilization %v outside 0-100", q.Utilization)
			}
		})
	}
}

// A field that some plan does not return must stay unknown instead of failing
// the whole poll or becoming a reported zero.
func TestParseOllamaBalanceKeepsQuotasWithMissingFields(t *testing.T) {
	const (
		monthly = "monthly 27.5 until 2026-10-15T09:30:00Z"
		session = "session 25 until 2026-10-01T07:00:00Z"
		weekly  = "weekly 60 until 2026-10-05T00:00:00Z"
	)
	cases := map[string]struct {
		body          string
		quotas        []string
		wantPurchased bool
	}{
		"missing purchased":      {strings.Replace(testCreditBalance, `,"purchased":{"balance_usd":25}`, ``, 1), []string{monthly}, false},
		"null purchased balance": {strings.Replace(testCreditBalance, `"balance_usd":25`, `"balance_usd":null`, 1), []string{monthly}, false},
		"missing period":         {strings.Replace(testCreditBalance, `,"period":{"from":"2026-09-15T09:30:00Z","until":"2026-10-15T09:30:00Z"}`, ``, 1), []string{"monthly 27.5 until unknown"}, true},
		"missing period end":     {strings.Replace(testCreditBalance, `,"until":"2026-10-15T09:30:00Z"`, ``, 1), []string{"monthly 27.5 until unknown"}, true},
		"missing weekly window":  {strings.Replace(testLegacyBalance, `,"weekly":{"remaining_percent":40,"resets_at":"2026-10-05T00:00:00Z"}`, ``, 1), []string{session}, true},
		"null session percent":   {strings.Replace(testLegacyBalance, `"remaining_percent":75`, `"remaining_percent":null`, 1), []string{weekly}, true},
		"null session reset":     {strings.Replace(testLegacyBalance, `"resets_at":"2026-10-01T07:00:00Z"`, `"resets_at":null`, 1), []string{"session 25 until unknown", weekly}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			balance, err := ParseOllamaBalance([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseOllamaBalance(%s): %v", tc.body, err)
			}
			snap := BuildOllamaSnapshot(balance, nil, nil, "", time.Now())
			var quotas []string
			for _, q := range snap.Quotas {
				until := "unknown"
				if q.ResetsAt != nil {
					until = q.ResetsAt.Format(time.RFC3339)
				}
				quotas = append(quotas, fmt.Sprintf("%s %v until %s", q.Name, q.Used, until))
			}
			if !slices.Equal(quotas, tc.quotas) {
				t.Errorf("quotas = %q, want %q", quotas, tc.quotas)
			}
			if got := snap.PurchasedBalanceUSD != nil; got != tc.wantPurchased {
				t.Errorf("purchased balance known = %v, want %v", got, tc.wantPurchased)
			}
		})
	}
}

func TestParseOllamaBalanceRejectsInvalidShapes(t *testing.T) {
	cases := map[string]string{
		"invalid json":           `{`,
		"null":                   `null`,
		"empty":                  `{}`,
		"old response":           `{"activity":{"cost":"1"},"limits":{"monthly":{"usage":5}}}`,
		"bad amount type":        `{"included":{"balance_usd":"1","allowance_usd":2,"period":{"from":"2026-01-01T00:00:00Z","until":"2026-02-01T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
		"missing allowance":      `{"included":{"balance_usd":1,"period":{"from":"2026-01-01T00:00:00Z","until":"2026-02-01T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
		"null included balance":  strings.Replace(testCreditBalance, `"balance_usd":72.5`, `"balance_usd":null`, 1),
		"null allowance":         strings.Replace(testCreditBalance, `"allowance_usd":100`, `"allowance_usd":null`, 1),
		"inverted period":        `{"included":{"balance_usd":1,"allowance_usd":2,"period":{"from":"2026-02-01T00:00:00Z","until":"2026-01-01T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
		"invalid date":           `{"included":{"balance_usd":1,"allowance_usd":2,"period":{"from":"bad","until":"2026-02-01T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
		"negative percent":       strings.Replace(testLegacyBalance, `"remaining_percent":75`, `"remaining_percent":-1`, 1),
		"percent above 100":      strings.Replace(testLegacyBalance, `"remaining_percent":75`, `"remaining_percent":101`, 1),
		"only purchased balance": `{"purchased":{"balance_usd":25}}`,
		"mixed shapes":           strings.Replace(testCreditBalance, `"balance_usd":72.5`, `"session":{"remaining_percent":75,"resets_at":"2026-10-01T07:00:00Z"},"balance_usd":72.5`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseOllamaBalance([]byte(body)); err == nil {
				t.Fatalf("accepted invalid balance: %s", body)
			}
		})
	}
}

func TestParseOllamaUsageHistory(t *testing.T) {
	u, err := ParseOllamaUsage([]byte(testUsageHistory))
	if err != nil {
		t.Fatal(err)
	}
	if u.Range != "7d" || u.Scope != "self" || u.Granularity != "day" || u.GroupBy != "model" || !u.From.Equal(testOllamaTime(t, "2026-09-24T00:00:00Z")) || !u.Until.Equal(testOllamaTime(t, "2026-10-01T02:30:00Z")) {
		t.Fatalf("metadata = %+v", u)
	}
	if u.Totals.RequestCount == nil || *u.Totals.RequestCount != 16 || u.Totals.UsageUSD == nil || *u.Totals.UsageUSD != 0.0268 || u.Totals.InputTokens == nil || *u.Totals.InputTokens != 116000 || u.Totals.CachedInputTokens == nil || *u.Totals.CachedInputTokens != 60000 || u.Totals.OutputTokens == nil || *u.Totals.OutputTokens != 15000 {
		t.Errorf("totals = %+v", u.Totals)
	}
	if len(u.Totals.Groups) != 2 || u.Totals.Groups[1].UsageUSD != nil || u.Totals.Groups[1].InputTokens != nil || u.Totals.Remainder == nil || *u.Totals.Remainder.RequestCount != 2 {
		t.Errorf("groups/remainder = %+v / %+v", u.Totals.Groups, u.Totals.Remainder)
	}
	if len(u.Buckets) != 2 || u.Buckets[0].Partial || !u.Buckets[1].Partial || len(u.Buckets[1].Groups) != 2 || u.Buckets[1].Groups[0].UsageUSD != nil {
		t.Errorf("buckets = %+v", u.Buckets)
	}
	// Legacy history omits cost/tokens, while zero cost is a distinct value.
	legacy := `{"range":"7d","scope":"self","granularity":"day","group_by":"model","from":"2026-09-24T00:00:00Z","until":"2026-10-01T00:00:00Z","totals":{"request_count":0,"usage_usd":0,"groups":[]},"buckets":[]}`
	u, err = ParseOllamaUsage([]byte(legacy))
	if err != nil || u.Totals.UsageUSD == nil || *u.Totals.UsageUSD != 0 || u.Totals.InputTokens != nil || u.Totals.Groups == nil {
		t.Fatalf("zero / missing semantics: %+v, %v", u, err)
	}
}

func TestParseOllamaUsageRejectsInvalidHistory(t *testing.T) {
	cases := map[string]string{
		"null":                 `null`,
		"old shape":            `{"activity":{"cost":"1"},"limits":{"monthly":{"usage":5}}}`,
		"missing totals count": strings.Replace(testUsageHistory, `"request_count":16,`, ``, 1),
		"negative count":       strings.Replace(testUsageHistory, `"request_count":16`, `"request_count":-1`, 1),
		"missing grouping":     strings.Replace(testUsageHistory, `"groups":[{"model":"alpha","request_count":6,"usage_usd":0.0066}]`, `"not_groups":[]`, 1),
		"missing model":        strings.Replace(testUsageHistory, `"model":"alpha",`, ``, 1),
		"missing group count":  strings.Replace(testUsageHistory, `"model":"alpha","request_count":12,`, `"model":"alpha",`, 1),
		"invalid remainder":    strings.Replace(testUsageHistory, `"remainder":{"request_count":2,`, `"remainder":{`, 1),
		"missing buckets":      `{"range":"7d","scope":"self","granularity":"day","from":"2026-09-24T00:00:00Z","until":"2026-10-01T02:30:00Z","totals":{"request_count":0}}`,
		"missing bucket time":  strings.Replace(testUsageHistory, `"from":"2026-09-30T00:00:00Z",`, ``, 1),
		"string not number":    strings.Replace(testUsageHistory, `"usage_usd":0.0268`, `"usage_usd":"0.0268"`, 1),
		"unknown range":        strings.Replace(testUsageHistory, `"range":"7d"`, `"range":"90d"`, 1),
		"unknown scope":        strings.Replace(testUsageHistory, `"scope":"self"`, `"scope":"unknown"`, 1),
		"bad granularity":      strings.Replace(testUsageHistory, `"granularity":"day"`, `"granularity":"hour"`, 1),
		"unknown grouping":     strings.Replace(testUsageHistory, `"group_by":"model"`, `"group_by":"key"`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseOllamaUsage([]byte(body)); err == nil {
				t.Fatalf("accepted invalid history: %s", body)
			}
		})
	}
}

func TestOllamaApplyResetAnchorPreservesProviderReset(t *testing.T) {
	balance, err := ParseOllamaBalance([]byte(testCreditBalance))
	if err != nil {
		t.Fatal(err)
	}
	snap := BuildOllamaSnapshot(balance, nil, nil, "", testOllamaTime(t, "2026-10-01T00:00:00Z"))
	anchor := testOllamaTime(t, "2026-09-20T03:04:05Z")
	snap.ApplyResetAnchor(anchor)
	if q := snap.Quotas[0]; q.ResetsAt == nil || !q.ResetsAt.Equal(testOllamaTime(t, "2026-10-15T09:30:00Z")) {
		t.Fatalf("overrode authoritative reset: %+v", q)
	}
	snap.Quotas[0].ResetsAt = nil // historical quota, no official reset
	snap.ApplyResetAnchor(anchor)
	if q := snap.Quotas[0]; q.ResetsAt == nil || !q.ResetsAt.Equal(testOllamaTime(t, "2026-10-20T03:04:05Z")) {
		t.Fatalf("historical fallback reset: %+v", q)
	}
	var nilSnap *OllamaSnapshot
	nilSnap.ApplyResetAnchor(anchor)
}

func TestOllamaResetDayBeyondEndOfMonth(t *testing.T) {
	now := testOllamaTime(t, "2026-09-10T00:00:00Z")
	anchor := OllamaResetAnchor(31, nil, now)
	if anchor == nil {
		t.Fatal("reset day 31 must give an anchor in every month")
	}
	if got := OllamaNextReset(*anchor, now); !got.Equal(testOllamaTime(t, "2026-09-30T00:00:00Z")) {
		t.Errorf("next reset = %v, want the last day of September", got)
	}
}

func TestOllamaNextReset(t *testing.T) {
	cases := []struct{ anchor, now, want string }{
		{"2026-01-15T20:00:00Z", "2026-09-06T22:00:00Z", "2026-09-15T20:00:00Z"},
		{"2026-01-31T00:00:00Z", "2026-09-06T00:00:00Z", "2026-09-30T00:00:00Z"},
		{"2026-01-31T00:00:00Z", "2026-09-30T01:00:00Z", "2026-10-31T00:00:00Z"},
		{"2026-01-29T00:00:00Z", "2027-02-01T00:00:00Z", "2027-02-28T00:00:00Z"},
	}
	for _, tc := range cases {
		got := OllamaNextReset(testOllamaTime(t, tc.anchor), testOllamaTime(t, tc.now))
		if !got.Equal(testOllamaTime(t, tc.want)) {
			t.Errorf("anchor %s, now %s: got %v, want %s", tc.anchor, tc.now, got, tc.want)
		}
	}
}
