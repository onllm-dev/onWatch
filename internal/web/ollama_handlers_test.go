package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

func createTestConfigWithOllama() *config.Config {
	return &config.Config{
		OllamaAPIKey: "sk-ollama-test",
		PollInterval: 60 * time.Second,
		Port:         9212,
		AdminUser:    "admin",
		AdminPass:    "test",
		DBPath:       "./test.db",
	}
}

func insertTestOllamaSnapshot(t *testing.T, s *store.Store, capturedAt time.Time, snap *api.OllamaSnapshot) {
	t.Helper()
	snap.CapturedAt = capturedAt
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("failed to insert test Ollama snapshot: %v", err)
	}
}

func TestBuildOllamaCurrent_UsesLatestSnapshot(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	insertTestOllamaSnapshot(t, s, now, &api.OllamaSnapshot{
		Plan:            "pro",
		AccountName:     "Ada Lovelace",
		AccountEmail:    "ada@example.com",
		MonthlyUsedUSD:  12,
		MonthlyLimitUSD: 60,
		ExtraCostUSD:    3.5,
		Models: []api.OllamaModelUsage{
			{Name: "qwen3-coder", RequestCount: 120, Cost: 2.0},
			{Name: "gpt-oss", RequestCount: 30, Cost: 1.5},
		},
		Quotas: []api.OllamaQuota{
			{Name: "monthly", Used: 12, Limit: 60, Utilization: 20, Format: api.OllamaQuotaFormatCurrency, ResetsAt: &reset},
		},
	})

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	current := h.buildOllamaCurrent()

	if got := current["plan"]; got != "pro" {
		t.Fatalf("plan = %v, want pro", got)
	}
	if got := current["accountName"]; got != "Ada Lovelace" {
		t.Fatalf("accountName = %v, want Ada Lovelace", got)
	}
	if _, ok := current["extraCostUsd"]; ok {
		t.Fatal("legacy activity cost must not be presented as extra spend")
	}

	models, ok := current["models"].([]interface{})
	if !ok || len(models) != 2 {
		t.Fatalf("models = %#v, want two models", current["models"])
	}

	quotas, ok := current["quotas"].([]interface{})
	if !ok || len(quotas) != 1 {
		t.Fatalf("quotas = %#v, want one quota", current["quotas"])
	}
	q := quotas[0].(map[string]interface{})
	if _, hasLimit := q["limit"]; !hasLimit {
		t.Fatalf("quota map missing 'limit' key: %v", q)
	}
	if _, unknown := q["limitUnknown"]; unknown {
		t.Fatalf("quota with a known cap must not set limitUnknown: %v", q)
	}
	if got := q["displayName"]; got != "Monthly Included Usage" {
		t.Fatalf("displayName = %v, want Monthly Included Usage", got)
	}
}

func TestBuildOllamaCurrent_LimitUnknown(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	insertTestOllamaSnapshot(t, s, now, &api.OllamaSnapshot{
		Plan:            "free",
		AccountName:     "Grace Hopper",
		MonthlyUsedUSD:  4.25,
		MonthlyLimitUSD: 0,
		Quotas: []api.OllamaQuota{
			{Name: "monthly", Used: 4.25, Limit: 0, Utilization: 0, Format: api.OllamaQuotaFormatCurrency},
		},
	})

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	current := h.buildOllamaCurrent()

	quotas, ok := current["quotas"].([]interface{})
	if !ok || len(quotas) != 1 {
		t.Fatalf("quotas = %#v, want one quota", current["quotas"])
	}
	q := quotas[0].(map[string]interface{})
	unknown, ok := q["limitUnknown"].(bool)
	if !ok || !unknown {
		t.Fatalf("limitUnknown = %v, want true when cap is unknown", q["limitUnknown"])
	}
	if got := q["used"]; got != 4.25 {
		t.Fatalf("used = %v, want 4.25", got)
	}
}

func TestCyclesOllama_DefaultsToMonthly(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	if _, err := s.CreateOllamaCycle("monthly", now, &reset); err != nil {
		t.Fatalf("CreateOllamaCycle: %v", err)
	}

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	req := httptest.NewRequest(http.MethodGet, "/api/ollama/cycles", nil)
	rec := httptest.NewRecorder()
	h.cyclesOllama(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var cycles []map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &cycles); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(cycles) != 1 {
		t.Fatalf("cycles = %d, want 1", len(cycles))
	}
	if got := cycles[0]["quotaName"]; got != "monthly" {
		t.Fatalf("quotaName = %v, want monthly", got)
	}
}

func TestCycleOverviewOllama_DefaultsToMonthly(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	if _, err := s.CreateOllamaCycle("monthly", now, &reset); err != nil {
		t.Fatalf("CreateOllamaCycle: %v", err)
	}

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	req := httptest.NewRequest(http.MethodGet, "/api/ollama/cycle-overview", nil)
	rec := httptest.NewRecorder()
	h.cycleOverviewOllama(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var overview []map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(overview) != 1 {
		t.Fatalf("overview = %d, want 1", len(overview))
	}
	if got := overview[0]["QuotaType"]; got != "monthly" {
		t.Fatalf("QuotaType = %v, want monthly", got)
	}
}

func TestBuildOllamaSummary_WithTracker(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	snap := &api.OllamaSnapshot{
		CapturedAt:      now,
		Plan:            "pro",
		MonthlyUsedUSD:  18,
		MonthlyLimitUSD: 60,
		Quotas: []api.OllamaQuota{
			{Name: "monthly", Used: 18, Limit: 60, Utilization: 30, Format: api.OllamaQuotaFormatCurrency, ResetsAt: &reset},
		},
	}
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("insert: %v", err)
	}

	tr := tracker.NewOllamaTracker(s, slog.Default())
	if err := tr.Process(snap); err != nil {
		t.Fatalf("Process: %v", err)
	}

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	h.SetOllamaTracker(tr)

	summary := h.buildOllamaSummaryMap()
	entry, ok := summary["monthly"].(map[string]interface{})
	if !ok {
		t.Fatalf("summary missing monthly: %#v", summary)
	}
	if got := entry["currentUtil"]; got != 30.0 {
		t.Fatalf("currentUtil = %v, want 30", got)
	}
}

func TestBuildOllamaInsights_StatsFromSnapshot(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	insertTestOllamaSnapshot(t, s, now, &api.OllamaSnapshot{
		Plan:            "max",
		AccountName:     "Alan Turing",
		MonthlyUsedUSD:  40,
		MonthlyLimitUSD: 300,
		ExtraCostUSD:    5,
		Models: []api.OllamaModelUsage{
			{Name: "qwen3-coder", RequestCount: 200, Cost: 4},
		},
		Quotas: []api.OllamaQuota{
			{Name: "monthly", Used: 40, Limit: 300, Utilization: 13.3, Format: api.OllamaQuotaFormatCurrency, ResetsAt: &reset},
		},
	})

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	resp := h.buildOllamaInsights(map[string]bool{}, 24*time.Hour)

	var hasPlan, hasAccount, hasModel bool
	for _, st := range resp.Stats {
		switch st.Label {
		case "Plan":
			hasPlan = st.Value == "Max"
		case "Account":
			hasAccount = st.Value == "Alan Turing"
		case "Extra Usage":
			t.Fatal("legacy activity cost must not be presented as extra spend")
		case "qwen3-coder":
			hasModel = st.Value == "200 req"
		}
	}
	if !hasPlan {
		t.Fatalf("missing title-cased Plan stat: %#v", resp.Stats)
	}
	if !hasAccount {
		t.Fatalf("missing Account stat: %#v", resp.Stats)
	}
	if !hasModel {
		t.Fatalf("missing per-model breakdown stat: %#v", resp.Stats)
	}
}

func TestOllamaCurrentPlanSwitchAndUsageRange(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Second)
	tr := tracker.NewOllamaTracker(s, slog.Default())
	add := func(snap *api.OllamaSnapshot) {
		t.Helper()
		if _, err := s.InsertOllamaSnapshot(snap); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if err := tr.Process(snap); err != nil {
			t.Fatalf("tracker.Process: %v", err)
		}
	}
	old := &api.OllamaSnapshot{
		CapturedAt: now.Add(-time.Hour), Plan: "pro", MonthlyUsedUSD: 5, MonthlyLimitUSD: 100,
		Quotas: []api.OllamaQuota{{Name: "monthly", Used: 5, Limit: 100, Utilization: 5, Format: api.OllamaQuotaFormatCurrency}},
	}
	add(old)

	const legacyJSON = `{"included":{"session":{"remaining_percent":75,"resets_at":"2026-12-04T05:00:00Z"},"weekly":{"remaining_percent":40,"resets_at":"2026-12-08T00:00:00Z"}},"purchased":{"balance_usd":0}}`
	legacyBalance, err := api.ParseOllamaBalance([]byte(legacyJSON))
	if err != nil {
		t.Fatalf("parse legacy balance: %v", err)
	}
	legacy := api.BuildOllamaSnapshot(legacyBalance, nil, nil, `{"balance":`+legacyJSON+`,"usage":null}`, now.Add(-10*time.Minute))
	legacy.Plan = "legacy"
	add(legacy)
	// An older backfill inserted after the current snapshot must not supply cards.
	if _, err := s.InsertOllamaSnapshot(&api.OllamaSnapshot{
		CapturedAt: now.Add(-30 * time.Minute), Plan: "old", Quotas: []api.OllamaQuota{{Name: "monthly", Used: 8, Limit: 100}},
	}); err != nil {
		t.Fatalf("insert backfill: %v", err)
	}

	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	h.SetOllamaTracker(tr)
	current := h.buildOllamaCurrent()
	if current["plan"] != "legacy" || current["purchasedBalanceUsd"] != 0.0 {
		t.Fatalf("legacy plan/purchased balance = %v/%v", current["plan"], current["purchasedBalanceUsd"])
	}
	for _, key := range []string{"monthlyUsedUsd", "monthlyLimitUsd", "extraCostUsd", "modelsRange"} {
		if _, ok := current[key]; ok {
			t.Fatalf("legacy payload should omit %s: %#v", key, current)
		}
	}
	quotas := current["quotas"].([]interface{})
	if len(quotas) != 2 {
		t.Fatalf("legacy quotas = %#v", quotas)
	}
	for i, want := range []struct {
		name, reset string
		used        float64
	}{
		{"session", "2026-12-04T05:00:00Z", 25},
		{"weekly", "2026-12-08T00:00:00Z", 60},
	} {
		q := quotas[i].(map[string]interface{})
		if q["name"] != want.name || q["used"] != want.used || q["format"] != "percent" || q["resetsAt"] != want.reset {
			t.Fatalf("quota %d = %#v, want %+v", i, q, want)
		}
	}
	summary := h.buildOllamaSummaryMap()
	if _, ok := summary["monthly"]; ok || len(summary) != 2 {
		t.Fatalf("summary contains obsolete quota: %#v", summary)
	}

	const balanceJSON = `{"included":{"balance_usd":75,"allowance_usd":100,"period":{"from":"2026-11-15T09:30:00Z","until":"2026-12-15T09:30:00Z"}},"purchased":{"balance_usd":7.5}}`
	const usageJSON = `{"range":"7d","scope":"self","granularity":"day","group_by":"model","from":"2026-11-27T00:00:00Z","until":"2026-12-04T00:00:00Z","totals":{"request_count":8,"usage_usd":42,"groups":[{"model":"example","request_count":8,"usage_usd":3},{"model":"unknown-cost","request_count":0},{"model":"zero-cost","request_count":0,"usage_usd":0}]},"buckets":[]}`
	balance, err := api.ParseOllamaBalance([]byte(balanceJSON))
	if err != nil {
		t.Fatalf("parse balance: %v", err)
	}
	usage, err := api.ParseOllamaUsage([]byte(usageJSON))
	if err != nil {
		t.Fatalf("parse usage: %v", err)
	}
	monthly := api.BuildOllamaSnapshot(balance, usage, nil, `{"balance":`+balanceJSON+`,"usage":`+usageJSON+`}`, now.Add(-time.Minute))
	monthly.Plan = "pro"
	add(monthly)
	current = h.buildOllamaCurrent()
	if current["monthlyUsedUsd"] != 25.0 || current["monthlyLimitUsd"] != 100.0 || current["purchasedBalanceUsd"] != 7.5 {
		t.Fatalf("monthly/purchased values = %#v", current)
	}
	if current["modelsRange"] != "7d" || current["activityStart"] != "2026-11-27T00:00:00Z" || current["activityEnd"] != "2026-12-04T00:00:00Z" {
		t.Fatalf("usage range = %#v", current)
	}
	modelsByName := map[string]map[string]interface{}{}
	for _, item := range current["models"].([]interface{}) {
		model := item.(map[string]interface{})
		modelsByName[model["name"].(string)] = model
	}
	if _, present := modelsByName["unknown-cost"]["cost"]; present {
		t.Fatalf("missing model cost was presented as zero: %#v", modelsByName)
	}
	if cost, present := modelsByName["zero-cost"]["cost"]; !present || cost != 0.0 {
		t.Fatalf("reported zero model cost was lost: %#v", modelsByName)
	}
	if _, ok := current["extraCostUsd"]; ok {
		t.Fatalf("7-day usage must not be presented as extra spend: %#v", current)
	}
	quotas = current["quotas"].([]interface{})
	if len(quotas) != 1 || quotas[0].(map[string]interface{})["name"] != "monthly" {
		t.Fatalf("monthly quotas = %#v", quotas)
	}
	summary = h.buildOllamaSummaryMap()
	if _, ok := summary["session"]; ok {
		t.Fatalf("summary retains session after switch: %#v", summary)
	}
	if _, ok := summary["weekly"]; ok {
		t.Fatalf("summary retains weekly after switch: %#v", summary)
	}
	insights := h.buildOllamaInsights(nil, 24*time.Hour)
	foundModel, foundPurchased := false, false
	for _, stat := range insights.Stats {
		if stat.Label == "Purchased Credits" {
			foundPurchased = stat.Value == "$7.50"
		}
		if stat.Label == "Extra Usage" {
			t.Fatalf("insights mislabel historical cost as extra: %#v", insights.Stats)
		}
		if stat.Label == "example" {
			foundModel = stat.Value == "8 req" && stat.Sublabel == "Last 7 days - $3.00"
		}
	}
	if !foundModel || !foundPurchased {
		t.Fatalf("model range or purchased balance missing in insights: %#v", insights.Stats)
	}
}

func TestOllamaCurrent_KnownZeroAllowance(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	const balanceJSON = `{"included":{"balance_usd":0,"allowance_usd":0,"period":{"from":"2026-11-15T09:30:00Z","until":"2026-12-15T09:30:00Z"}},"purchased":{"balance_usd":0}}`
	balance, err := api.ParseOllamaBalance([]byte(balanceJSON))
	if err != nil {
		t.Fatalf("parse balance: %v", err)
	}
	snap := api.BuildOllamaSnapshot(balance, nil, nil, `{"balance":`+balanceJSON+`,"usage":null}`, time.Now().UTC().Add(-time.Minute))
	if _, err := s.InsertOllamaSnapshot(snap); err != nil {
		t.Fatalf("insert: %v", err)
	}
	h := NewHandler(s, nil, nil, nil, createTestConfigWithOllama())
	current := h.buildOllamaCurrent()
	quotas := current["quotas"].([]interface{})
	if len(quotas) != 1 {
		t.Fatalf("quotas = %#v", quotas)
	}
	q := quotas[0].(map[string]interface{})
	if q["limitUnknown"] != false || q["utilizationUnknown"] != true || q["limit"] != 0.0 {
		t.Fatalf("known zero allowance must have unknown utilization: %#v", q)
	}

	insights := h.buildOllamaInsights(nil, 24*time.Hour)
	foundPurchased := false
	for _, stat := range insights.Stats {
		if stat.Label == "Purchased Credits" && stat.Value == "$0.00" {
			foundPurchased = true
		}
		if stat.Key == "forecast_monthly" {
			t.Fatalf("zero allowance cannot have a burn forecast: %#v", insights.Stats)
		}
	}
	if !foundPurchased {
		t.Fatalf("known zero purchased credits missing: %#v", insights.Stats)
	}

	rec := httptest.NewRecorder()
	h.historyOllama(rec, httptest.NewRequest(http.MethodGet, "/api/history?provider=ollama&range=1h", nil))
	var history []struct {
		Quotas []map[string]interface{} `json:"quotas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &history); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(history) != 1 || len(history[0].Quotas) != 1 || history[0].Quotas[0]["utilizationUnknown"] != true {
		t.Fatalf("zero allowance history = %#v", history)
	}
}

func TestOllamaSummary_SnapshotReadFailure(t *testing.T) {
	h, s, dsn := newSharedMemoryMenubarHandler(t, createTestConfigWithOllama())
	tr := tracker.NewOllamaTracker(s, nil)
	h.SetOllamaTracker(tr)
	snap := &api.OllamaSnapshot{Quotas: []api.OllamaQuota{{Name: "monthly", Used: 5, Limit: 100, Utilization: 5}}}
	insertTestOllamaSnapshot(t, s, time.Now().UTC(), snap)
	if err := tr.Process(snap); err != nil {
		t.Fatalf("tracker.Process: %v", err)
	}
	if summary := h.buildOllamaSummaryMap(); len(summary) != 1 {
		t.Fatalf("summary = %#v, want the monthly quota", summary)
	}

	var logs strings.Builder
	h.logger = slog.New(slog.NewTextHandler(&logs, nil))
	execSQLOnDSN(t, dsn, "ALTER TABLE ollama_snapshots RENAME TO ollama_snapshots_broken")
	if summary := h.buildOllamaSummaryMap(); len(summary) != 0 || !strings.Contains(logs.String(), "failed to query latest Ollama snapshot") {
		t.Fatalf("read failure: summary = %#v, logs = %q; want none and the error logged", summary, logs.String())
	}
}
