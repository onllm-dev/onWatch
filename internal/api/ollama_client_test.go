package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// These fixtures are synthetic and use the current documented balance and
// cloud usage formats. The usage interval is deliberately different from the
// included-credit period.
const ollamaBalanceFixture = `{"included":{"balance_usd":72.5,"allowance_usd":100,"period":{"from":"2026-09-15T09:30:00Z","until":"2026-10-15T09:30:00Z"}},"purchased":{"balance_usd":25}}`
const ollamaLegacyBalanceFixture = `{"included":{"session":{"remaining_percent":75,"resets_at":"2026-10-01T07:00:00Z"},"weekly":{"remaining_percent":40,"resets_at":"2026-10-05T00:00:00Z"}},"purchased":{"balance_usd":0}}`
const ollamaUsageFixture = `{"range":"7d","scope":"self","granularity":"day","group_by":"model","from":"2026-09-24T00:00:00Z","until":"2026-10-01T02:30:00Z","totals":{"request_count":13,"usage_usd":4.75,"input_tokens":1000,"cached_input_tokens":250,"output_tokens":200,"groups":[{"model":"model-a","request_count":10,"usage_usd":4.25},{"model":"model-b","request_count":3,"usage_usd":0.5}]},"buckets":[{"from":"2026-09-24T00:00:00Z","until":"2026-09-25T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-25T00:00:00Z","until":"2026-09-26T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-26T00:00:00Z","until":"2026-09-27T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-27T00:00:00Z","until":"2026-09-28T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-28T00:00:00Z","until":"2026-09-29T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-29T00:00:00Z","until":"2026-09-30T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-30T00:00:00Z","until":"2026-10-01T00:00:00Z","request_count":10,"usage_usd":4.25,"groups":[{"model":"model-a","request_count":10,"usage_usd":4.25}]},{"from":"2026-10-01T00:00:00Z","until":"2026-10-01T02:30:00Z","partial":true,"request_count":3,"usage_usd":0.5,"groups":[{"model":"model-b","request_count":3,"usage_usd":0.5}]}]}`
const ollamaLegacyUsageFixture = `{"range":"7d","scope":"self","granularity":"day","group_by":"model","from":"2026-09-24T00:00:00Z","until":"2026-10-01T02:30:00Z","totals":{"request_count":3,"groups":[{"model":"legacy-model","request_count":3}]},"buckets":[{"from":"2026-09-24T00:00:00Z","until":"2026-09-25T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-25T00:00:00Z","until":"2026-09-26T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-26T00:00:00Z","until":"2026-09-27T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-27T00:00:00Z","until":"2026-09-28T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-28T00:00:00Z","until":"2026-09-29T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-29T00:00:00Z","until":"2026-09-30T00:00:00Z","request_count":0,"groups":[]},{"from":"2026-09-30T00:00:00Z","until":"2026-10-01T00:00:00Z","request_count":3,"groups":[{"model":"legacy-model","request_count":3}]},{"from":"2026-10-01T00:00:00Z","until":"2026-10-01T02:30:00Z","partial":true,"request_count":0,"groups":[]}]}`
const ollamaOldUsageFixture = `{"activity":{"cost":"1.25","models":[{"name":"old-model","cost":"1.25"}]},"limits":{"monthly":{"usage":7.5}}}`
const ollamaMeFixture = `{"ID":"00000000-0000-0000-0000-000000000000","CreatedAt":"2026-01-01T00:00:00Z","Email":"synthetic@example.com","Name":"synthetic-user","Plan":"pro"}`

type ollamaTestReply struct {
	status int
	body   string
}

type ollamaTestRequests struct {
	mu     sync.Mutex
	counts map[string]int
}

func (r *ollamaTestRequests) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[path]
}

func newOllamaTestServer(t *testing.T, balance, usage, me ollamaTestReply) (*httptest.Server, *ollamaTestRequests) {
	t.Helper()
	requests := &ollamaTestRequests{counts: make(map[string]int)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.mu.Lock()
		requests.counts[r.URL.Path]++
		requests.mu.Unlock()

		if got := r.Header.Get("Authorization"); got != "Bearer synthetic-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "onWatch" {
			t.Errorf("User-Agent = %q", got)
		}

		var reply ollamaTestReply
		var method string
		var query url.Values
		switch r.URL.Path {
		case "/api/balance":
			method, reply = http.MethodGet, balance
		case "/api/usage":
			method, reply = http.MethodGet, usage
			query = url.Values{"range": {"7d"}, "group_by": {"model"}}
		case "/api/me":
			method, reply = http.MethodPost, me
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != method {
			t.Errorf("%s method = %s, want %s", r.URL.Path, r.Method, method)
		}
		if query == nil {
			query = url.Values{}
		}
		if got := r.URL.Query(); !reflect.DeepEqual(got, query) {
			t.Errorf("%s query = %v, want %v", r.URL.Path, got, query)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	}))
	t.Cleanup(srv.Close)
	return srv, requests
}

func ollamaOK(body string) ollamaTestReply {
	return ollamaTestReply{status: http.StatusOK, body: body}
}

func newOllamaSyntheticClient(baseURL string, opts ...OllamaClientOption) *OllamaClient {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewOllamaClient(" synthetic-key ", logger, append([]OllamaClientOption{WithOllamaBaseURL(baseURL)}, opts...)...)
}

func fixedOllamaNow() time.Time {
	return time.Date(2026, 10, 1, 2, 30, 0, 0, time.UTC)
}

func ollamaTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	got, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func assertOllamaTime(t *testing.T, name string, got *time.Time, want string) {
	t.Helper()
	if got == nil || !got.Equal(ollamaTestTime(t, want)) {
		t.Errorf("%s = %v, want %s", name, got, want)
	}
}

func assertOllamaRawJSON(t *testing.T, raw, balance, usage string) {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("RawJSON is not a JSON object: %v", err)
	}
	wantCount := 1
	if usage != "" {
		wantCount++
	}
	if len(envelope) != wantCount {
		t.Errorf("RawJSON contains %d fields, want %d", len(envelope), wantCount)
	}
	for key, want := range map[string]string{"balance": balance, "usage": usage} {
		got, ok := envelope[key]
		if want == "" {
			if ok {
				t.Errorf("RawJSON unexpectedly includes %s", key)
			}
			continue
		}
		if !ok {
			t.Errorf("RawJSON missing %s", key)
			continue
		}
		var gotJSON, wantJSON any
		if err := json.Unmarshal(got, &gotJSON); err != nil {
			t.Errorf("RawJSON %s is invalid: %v", key, err)
			continue
		}
		if err := json.Unmarshal([]byte(want), &wantJSON); err != nil {
			t.Fatalf("invalid fixture %s: %v", key, err)
		}
		// Snapshot storage drops the unused per-day buckets; their absence is
		// asserted in TestOllamaClient_FetchSnapshotTrimsStoredUsageBuckets.
		normalizeOllamaBuckets(gotJSON)
		normalizeOllamaBuckets(wantJSON)
		if !reflect.DeepEqual(gotJSON, wantJSON) {
			t.Errorf("RawJSON %s differs from response", key)
		}
	}
}

func normalizeOllamaBuckets(v any) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	if _, ok := m["buckets"]; ok {
		m["buckets"] = []any{}
	}
}

func ollamaQuotaByName(t *testing.T, snap *OllamaSnapshot, name string) OllamaQuota {
	t.Helper()
	for _, quota := range snap.Quotas {
		if quota.Name == name {
			return quota
		}
	}
	t.Fatalf("quota %q missing", name)
	return OllamaQuota{}
}

func TestOllamaClient_FetchSnapshot(t *testing.T) {
	srv, requests := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture))
	client := newOllamaSyntheticClient(srv.URL+"/", withOllamaNow(fixedOllamaNow))
	snap, err := client.FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	for _, path := range []string{"/api/balance", "/api/usage", "/api/me"} {
		if got := requests.count(path); got != 1 {
			t.Errorf("%s requests = %d, want 1", path, got)
		}
	}
	if !snap.CapturedAt.Equal(fixedOllamaNow()) {
		t.Errorf("captured at = %v", snap.CapturedAt)
	}
	if snap.Plan != "pro" || snap.AccountName != "synthetic-user" || snap.AccountEmail != "synthetic@example.com" {
		t.Errorf("account fields = %q, %q, %q", snap.Plan, snap.AccountName, snap.AccountEmail)
	}
	if snap.Balance == nil || snap.Balance.Included.BalanceUSD == nil || *snap.Balance.Included.BalanceUSD != 72.5 || snap.Balance.Included.AllowanceUSD == nil || *snap.Balance.Included.AllowanceUSD != 100 {
		t.Errorf("included balance not preserved")
	}
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 25 {
		t.Errorf("purchased balance = %v, want 25", snap.PurchasedBalanceUSD)
	}
	if snap.MonthlyUsedUSD != 27.5 || snap.MonthlyLimitUSD != 100 || snap.ExtraCostUSD != 0 {
		t.Errorf("monthly used/limit/extra = %v/%v/%v", snap.MonthlyUsedUSD, snap.MonthlyLimitUSD, snap.ExtraCostUSD)
	}
	if len(snap.Quotas) != 1 {
		t.Fatalf("quota count = %d, want 1", len(snap.Quotas))
	}
	quota := ollamaQuotaByName(t, snap, "monthly")
	if quota.Format != OllamaQuotaFormatCurrency || quota.Used != 27.5 || quota.Limit != 100 || math.Abs(quota.Utilization-27.5) > 1e-9 {
		t.Errorf("monthly quota = %+v", quota)
	}
	assertOllamaTime(t, "monthly reset", quota.ResetsAt, "2026-10-15T09:30:00Z")
	assertOllamaTime(t, "activity start", snap.ActivityStart, "2026-09-24T00:00:00Z")
	assertOllamaTime(t, "activity end", snap.ActivityEnd, "2026-10-01T02:30:00Z")
	wantModels := []OllamaModelUsage{{Name: "model-a", RequestCount: 10, Cost: 4.25}, {Name: "model-b", RequestCount: 3, Cost: 0.5}}
	if !reflect.DeepEqual(snap.Models, wantModels) {
		t.Errorf("models = %+v, want %+v", snap.Models, wantModels)
	}
	if snap.Usage == nil || snap.Usage.Range != "7d" || snap.Usage.Scope != "self" || snap.Usage.Granularity != "day" || snap.Usage.Totals.UsageUSD == nil || *snap.Usage.Totals.UsageUSD != 4.75 || len(snap.Usage.Buckets) != 8 {
		t.Errorf("usage history not preserved")
	}
	assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, ollamaUsageFixture)
}

func TestApplyOllamaOverridesClampsUtilization(t *testing.T) {
	snap := &OllamaSnapshot{
		CapturedAt: fixedOllamaNow(),
		Quotas: []OllamaQuota{{
			Name: OllamaQuotaMonthly, Used: 50, Limit: 100, Utilization: 50, Format: OllamaQuotaFormatCurrency,
		}},
	}
	applyOllamaOverrides(snap, 10, 0)
	q := snap.Quotas[0]
	if q.Limit != 10 || snap.MonthlyLimitUSD != 10 || q.Utilization != 100 {
		t.Errorf("override quota = %+v, monthly limit = %v", q, snap.MonthlyLimitUSD)
	}
}

func TestOllamaClient_MonthlyOverrides(t *testing.T) {
	srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture))
	client := newOllamaSyntheticClient(srv.URL, withOllamaNow(fixedOllamaNow), WithOllamaMonthlyLimit(40), WithOllamaResetDay(5))
	snap, err := client.FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	q := ollamaQuotaByName(t, snap, "monthly")
	if q.Used != 27.5 || q.Limit != 40 || math.Abs(q.Utilization-68.75) > 1e-9 || snap.MonthlyUsedUSD != 27.5 || snap.MonthlyLimitUSD != 40 {
		t.Errorf("monthly override quota = %+v, snapshot used/limit = %v/%v", q, snap.MonthlyUsedUSD, snap.MonthlyLimitUSD)
	}
	assertOllamaTime(t, "overridden reset", q.ResetsAt, "2026-10-05T00:00:00Z")
	if snap.Balance == nil || snap.Balance.Included.AllowanceUSD == nil || *snap.Balance.Included.AllowanceUSD != 100 {
		t.Error("override changed original API balance")
	}
	assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, ollamaUsageFixture)
}

// The per-day buckets are never read back, so they must not be persisted with
// every snapshot. The range, activity window and model totals must survive.
func TestOllamaClient_FetchSnapshotTrimsStoredUsageBuckets(t *testing.T) {
	srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture))
	snap, err := newOllamaSyntheticClient(srv.URL, withOllamaNow(fixedOllamaNow)).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	var envelope struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal([]byte(snap.RawJSON), &envelope); err != nil {
		t.Fatalf("stored raw JSON is invalid: %v", err)
	}
	var stored OllamaUsageResponse
	if err := json.Unmarshal(envelope.Usage, &stored); err != nil {
		t.Fatalf("stored usage is invalid: %v", err)
	}
	if len(stored.Buckets) != 0 {
		t.Errorf("stored usage buckets = %d, want 0", len(stored.Buckets))
	}
	if stored.Range != "7d" || len(stored.Totals.Groups) != 2 || !stored.From.Equal(ollamaTestTime(t, "2026-09-24T00:00:00Z")) {
		t.Errorf("stored usage lost restorable fields: %+v", stored)
	}
	if len(snap.RawJSON) >= len(ollamaUsageFixture)+len(ollamaBalanceFixture) {
		t.Errorf("stored raw JSON = %d bytes, expected the bucket payload to be dropped", len(snap.RawJSON))
	}
}

func TestOllamaClient_LegacyBalanceAndUnpricedUsage(t *testing.T) {
	srv, _ := newOllamaTestServer(t, ollamaOK(ollamaLegacyBalanceFixture), ollamaOK(ollamaLegacyUsageFixture), ollamaTestReply{http.StatusForbidden, `{"error":"no profile access"}`})
	snap, err := newOllamaSyntheticClient(srv.URL, WithOllamaMonthlyLimit(60), WithOllamaResetDay(1)).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	if len(snap.Quotas) != 2 {
		t.Fatalf("quota count = %d, want session and weekly", len(snap.Quotas))
	}
	for _, tc := range []struct {
		name  string
		used  float64
		reset string
	}{
		{"session", 25, "2026-10-01T07:00:00Z"},
		{"weekly", 60, "2026-10-05T00:00:00Z"},
	} {
		quota := ollamaQuotaByName(t, snap, tc.name)
		if quota.Format != OllamaQuotaFormatPercent || quota.Used != tc.used || quota.Limit != 100 || quota.Utilization != tc.used {
			t.Errorf("%s quota = %+v", tc.name, quota)
		}
		assertOllamaTime(t, tc.name+" reset", quota.ResetsAt, tc.reset)
	}
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 0 {
		t.Errorf("purchased zero must be present, got %v", snap.PurchasedBalanceUSD)
	}
	if snap.MonthlyUsedUSD != 0 || snap.MonthlyLimitUSD != 0 || snap.ExtraCostUSD != 0 {
		t.Errorf("legacy balances produced monthly/extra values: %v/%v/%v", snap.MonthlyUsedUSD, snap.MonthlyLimitUSD, snap.ExtraCostUSD)
	}
	if snap.Usage == nil || snap.Usage.Totals.UsageUSD != nil {
		t.Errorf("missing usage cost must remain missing")
	}
	wantModels := []OllamaModelUsage{{Name: "legacy-model", RequestCount: 3}}
	if !reflect.DeepEqual(snap.Models, wantModels) {
		t.Errorf("models = %+v, want %+v", snap.Models, wantModels)
	}
	if snap.Plan != "" || snap.AccountName != "" || snap.AccountEmail != "" {
		t.Errorf("profile must be absent after permission error")
	}
	assertOllamaRawJSON(t, snap.RawJSON, ollamaLegacyBalanceFixture, ollamaLegacyUsageFixture)
}

func TestOllamaClient_LegacyPercentageBoundaries(t *testing.T) {
	const balance = `{"included":{"session":{"remaining_percent":0,"resets_at":"2026-10-01T07:00:00Z"},"weekly":{"remaining_percent":100,"resets_at":"2026-10-05T00:00:00Z"}},"purchased":{"balance_usd":0}}`
	srv, _ := newOllamaTestServer(t, ollamaOK(balance), ollamaOK(ollamaLegacyUsageFixture), ollamaOK(ollamaMeFixture))
	snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	if len(snap.Quotas) != 2 {
		t.Fatalf("quota count = %d", len(snap.Quotas))
	}
	for _, tc := range []struct {
		name string
		used float64
	}{{"session", 100}, {"weekly", 0}} {
		q := ollamaQuotaByName(t, snap, tc.name)
		if q.Format != OllamaQuotaFormatPercent || q.Used != tc.used || q.Limit != 100 || q.Utilization != tc.used {
			t.Errorf("boundary quota = %+v", q)
		}
	}
}

func TestOllamaClient_ZeroBalances(t *testing.T) {
	const balance = `{"included":{"balance_usd":0,"allowance_usd":0,"period":{"from":"2026-09-15T09:30:00Z","until":"2026-10-15T09:30:00Z"}},"purchased":{"balance_usd":0}}`
	srv, _ := newOllamaTestServer(t, ollamaOK(balance), ollamaOK(ollamaLegacyUsageFixture), ollamaOK(ollamaMeFixture))
	snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	if len(snap.Quotas) != 1 {
		t.Fatalf("quota count = %d", len(snap.Quotas))
	}
	q := ollamaQuotaByName(t, snap, "monthly")
	if q.Format != OllamaQuotaFormatCurrency || q.Used != 0 || q.Limit != 0 || q.Utilization != 0 {
		t.Errorf("zero quota = %+v", q)
	}
	assertOllamaTime(t, "zero quota reset", q.ResetsAt, "2026-10-15T09:30:00Z")
	if snap.PurchasedBalanceUSD == nil || *snap.PurchasedBalanceUSD != 0 {
		t.Errorf("zero purchased balance is absent")
	}
	if snap.MonthlyUsedUSD != 0 || snap.MonthlyLimitUSD != 0 || snap.ExtraCostUSD != 0 {
		t.Errorf("zero balance snapshot has nonzero monetary values")
	}
}

func TestOllamaClient_BalanceErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unauthorized", http.StatusUnauthorized, `{"error":"denied"}`, ErrOllamaUnauthorized},
		{"forbidden", http.StatusForbidden, `{"error":"denied"}`, ErrOllamaUnauthorized},
		{"rate limited", http.StatusTooManyRequests, `{}`, ErrOllamaRateLimited},
		{"server error", http.StatusServiceUnavailable, `{}`, ErrOllamaServerError},
		{"unexpected status", http.StatusTeapot, `{}`, ErrOllamaInvalidResponse},
		{"malformed json", http.StatusOK, `not json`, ErrOllamaInvalidResponse},
		{"null", http.StatusOK, `null`, ErrOllamaInvalidResponse},
		{"empty object", http.StatusOK, `{}`, ErrOllamaInvalidResponse},
		{"old usage shape", http.StatusOK, ollamaOldUsageFixture, ErrOllamaInvalidResponse},
		{"wrong included type", http.StatusOK, `{"included":"not an object","purchased":{"balance_usd":0}}`, ErrOllamaInvalidResponse},
		{"oversized body", http.StatusOK, ollamaBalanceFixture + strings.Repeat(" ", ollamaMaxBodyBytes), ErrOllamaInvalidResponse},
		{"invalid timestamp", http.StatusOK, `{"included":{"balance_usd":1,"allowance_usd":2,"period":{"from":"bad","until":"2026-10-15T09:30:00Z"}},"purchased":{"balance_usd":0}}`, ErrOllamaInvalidResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, requests := newOllamaTestServer(t, ollamaTestReply{tc.status, tc.body}, ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture))
			snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
			if !errors.Is(err, tc.want) || snap != nil {
				t.Fatalf("snapshot = %v, error = %v; want nil and %v", snap != nil, err, tc.want)
			}
			if requests.count("/api/usage") != 0 || requests.count("/api/me") != 0 {
				t.Error("optional endpoints called after mandatory balance failure")
			}
		})
	}
}

func TestOllamaClient_UsageFailureIsNonFatal(t *testing.T) {
	cases := []struct {
		name  string
		reply ollamaTestReply
	}{
		{"unauthorized", ollamaTestReply{http.StatusUnauthorized, `{}`}},
		{"forbidden", ollamaTestReply{http.StatusForbidden, `{}`}},
		{"rate limited", ollamaTestReply{http.StatusTooManyRequests, `{}`}},
		{"unavailable", ollamaTestReply{http.StatusServiceUnavailable, `{}`}},
		{"malformed json", ollamaOK(`not json`)},
		{"old usage shape", ollamaOK(ollamaOldUsageFixture)},
		{"other range", ollamaOK(strings.Replace(ollamaUsageFixture, `"range":"7d"`, `"range":"30d"`, 1))},
		{"not grouped by model", ollamaOK(strings.Replace(ollamaUsageFixture, `"group_by":"model",`, ``, 1))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), tc.reply, ollamaOK(ollamaMeFixture))
			snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
			if err != nil {
				t.Fatalf("FetchSnapshot: %v", err)
			}
			q := ollamaQuotaByName(t, snap, "monthly")
			if q.Used != 27.5 || q.Limit != 100 || snap.MonthlyUsedUSD != 27.5 || snap.ExtraCostUSD != 0 {
				t.Errorf("balance quota altered after usage failure")
			}
			if snap.Usage != nil || snap.ActivityStart != nil || snap.ActivityEnd != nil || len(snap.Models) != 0 {
				t.Errorf("failed usage should not populate history")
			}
			if snap.AccountName != "synthetic-user" {
				t.Error("profile should still be attempted")
			}
			assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, "")
		})
	}
}

// Team members share one balance, so team-wide history is as valid as their own.
func TestOllamaClient_AcceptsTeamUsage(t *testing.T) {
	usage := strings.Replace(ollamaUsageFixture, `"scope":"self"`, `"scope":"team"`, 1)
	srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(usage), ollamaOK(ollamaMeFixture))
	snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatalf("FetchSnapshot: %v", err)
	}
	if snap.Usage == nil || snap.Usage.Scope != "team" || len(snap.Models) != 2 {
		t.Errorf("team usage was dropped: usage %+v, models %+v", snap.Usage, snap.Models)
	}
	assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, usage)
}

func TestOllamaClient_MeFailureIsNonFatal(t *testing.T) {
	cases := []struct {
		name  string
		reply ollamaTestReply
	}{
		{"unauthorized", ollamaTestReply{http.StatusUnauthorized, `{}`}},
		{"forbidden", ollamaTestReply{http.StatusForbidden, `{}`}},
		{"rate limited", ollamaTestReply{http.StatusTooManyRequests, `{}`}},
		{"unavailable", ollamaTestReply{http.StatusServiceUnavailable, `{}`}},
		{"malformed json", ollamaOK(`not json`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), tc.reply)
			snap, err := newOllamaSyntheticClient(srv.URL).FetchSnapshot(context.Background())
			if err != nil {
				t.Fatalf("FetchSnapshot: %v", err)
			}
			if snap.Plan != "" || snap.AccountName != "" || snap.AccountEmail != "" {
				t.Error("profile should be absent")
			}
			q := ollamaQuotaByName(t, snap, "monthly")
			if q.Used != 27.5 || q.Limit != 100 || snap.Usage == nil || len(snap.Models) != 2 {
				t.Error("profile failure must not discard balance or history")
			}
			assertOllamaTime(t, "monthly reset", q.ResetsAt, "2026-10-15T09:30:00Z")
			assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, ollamaUsageFixture)
		})
	}
}

func TestOllamaClient_HTTPErrorBodiesAreNotLoggedOrReturned(t *testing.T) {
	const sentinel = "SYNTHETIC_ACCOUNT_DETAIL_DO_NOT_LOG"
	for _, target := range []string{"/api/balance", "/api/usage", "/api/me"} {
		t.Run(target, func(t *testing.T) {
			balance, usage, me := ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture)
			reply := ollamaTestReply{http.StatusTeapot, sentinel}
			switch target {
			case "/api/balance":
				balance = reply
			case "/api/usage":
				usage = reply
			case "/api/me":
				me = reply
			}
			srv, _ := newOllamaTestServer(t, balance, usage, me)
			var logs strings.Builder
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			client := NewOllamaClient("synthetic-key", logger, WithOllamaBaseURL(srv.URL))
			_, err := client.FetchSnapshot(context.Background())
			if target == "/api/balance" && !errors.Is(err, ErrOllamaInvalidResponse) {
				t.Errorf("balance error = %v", err)
			}
			if target != "/api/balance" && err != nil {
				t.Errorf("optional endpoint error = %v", err)
			}
			if err != nil && strings.Contains(err.Error(), sentinel) {
				t.Error("HTTP response body leaked in error")
			}
			if strings.Contains(logs.String(), sentinel) {
				t.Error("HTTP response body leaked in log")
			}
		})
	}
}

func TestOllamaClient_InvalidResponseDataIsNotLoggedOrReturned(t *testing.T) {
	const sentinel = "SYNTHETIC_ACCOUNT_DETAIL_DO_NOT_LOG"
	for _, target := range []string{"/api/balance", "/api/usage", "/api/me"} {
		t.Run(target, func(t *testing.T) {
			balance, usage, me := ollamaBalanceFixture, ollamaUsageFixture, ollamaMeFixture
			switch target {
			case "/api/balance":
				balance = strings.Replace(balance, "2026-09-15T09:30:00Z", sentinel, 1)
			case "/api/usage":
				usage = strings.Replace(usage, "2026-09-24T00:00:00Z", sentinel, 1)
			case "/api/me":
				me = strings.Replace(me, "2026-01-01T00:00:00Z", sentinel, 1)
			}
			srv, _ := newOllamaTestServer(t, ollamaOK(balance), ollamaOK(usage), ollamaOK(me))
			var logs strings.Builder
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			client := NewOllamaClient("synthetic-key", logger, WithOllamaBaseURL(srv.URL))
			_, err := client.FetchSnapshot(context.Background())
			if target == "/api/balance" && !errors.Is(err, ErrOllamaInvalidResponse) {
				t.Errorf("balance error = %v", err)
			}
			if target != "/api/balance" && err != nil {
				t.Errorf("optional endpoint error = %v", err)
			}
			if err != nil && strings.Contains(err.Error(), sentinel) {
				t.Error("invalid response data leaked in error")
			}
			if strings.Contains(logs.String(), sentinel) {
				t.Error("invalid response data leaked in log")
			}
		})
	}
}

type ollamaRoundTripFunc func(*http.Request) (*http.Response, error)

func (f ollamaRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type ollamaReadFunc func([]byte) (int, error)

func (f ollamaReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestOllamaClient_NetworkFailures(t *testing.T) {
	for _, target := range []string{"/api/balance", "/api/usage", "/api/me"} {
		t.Run(target, func(t *testing.T) {
			srv, _ := newOllamaTestServer(t, ollamaOK(ollamaBalanceFixture), ollamaOK(ollamaUsageFixture), ollamaOK(ollamaMeFixture))
			transport := ollamaRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == target {
					return nil, errors.New("synthetic network failure")
				}
				return http.DefaultTransport.RoundTrip(req)
			})
			snap, err := newOllamaSyntheticClient(srv.URL, WithOllamaHTTPTransport(transport)).FetchSnapshot(context.Background())
			if target == "/api/balance" {
				if !errors.Is(err, ErrOllamaNetworkError) || snap != nil {
					t.Fatalf("balance network error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("optional network error must not fail snapshot: %v", err)
			}
			if snap.MonthlyUsedUSD != 27.5 || snap.MonthlyLimitUSD != 100 {
				t.Error("balance lost after optional network failure")
			}
			if target == "/api/usage" {
				assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, "")
			} else {
				assertOllamaRawJSON(t, snap.RawJSON, ollamaBalanceFixture, ollamaUsageFixture)
			}
		})
	}
}

func TestOllamaClient_MissingKey(t *testing.T) {
	called := false
	transport := ollamaRoundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("unexpected request")
	})
	client := NewOllamaClient("   ", nil, WithOllamaHTTPTransport(transport))
	if _, err := client.FetchSnapshot(context.Background()); !errors.Is(err, ErrOllamaMissingAPIKey) {
		t.Fatalf("error = %v", err)
	}
	if called {
		t.Error("missing key made a request")
	}
	if !IsOllamaAuthError(fmt.Errorf("wrapped: %w", ErrOllamaUnauthorized)) || IsOllamaAuthError(ErrOllamaRateLimited) {
		t.Error("IsOllamaAuthError misclassified")
	}
}

func TestOllamaClient_CancelledDuringBodyRead(t *testing.T) {
	for _, target := range []string{"/api/balance", "/api/usage", "/api/me"} {
		t.Run(target, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			transport := ollamaRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body io.ReadCloser
				if req.URL.Path == target {
					body = io.NopCloser(ollamaReadFunc(func([]byte) (int, error) {
						cancel()
						return 0, req.Context().Err()
					}))
				} else {
					var data string
					switch req.URL.Path {
					case "/api/balance":
						data = ollamaBalanceFixture
					case "/api/usage":
						data = ollamaUsageFixture
					case "/api/me":
						data = ollamaMeFixture
					default:
						return nil, fmt.Errorf("unexpected path: %s", req.URL.Path)
					}
					body = io.NopCloser(strings.NewReader(data))
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, Request: req}, nil
			})
			snap, err := newOllamaSyntheticClient("http://synthetic.invalid", WithOllamaHTTPTransport(transport)).FetchSnapshot(ctx)
			if !errors.Is(err, context.Canceled) || snap != nil {
				t.Fatalf("snapshot = %v, error = %v, want cancellation", snap != nil, err)
			}
		})
	}
}

func TestOllamaClient_ContextCancelledAtEveryEndpoint(t *testing.T) {
	for _, target := range []string{"/api/balance", "/api/usage", "/api/me"} {
		t.Run(target, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			transport := ollamaRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == target {
					cancel()
					return nil, req.Context().Err()
				}
				var body string
				switch req.URL.Path {
				case "/api/balance":
					body = ollamaBalanceFixture
				case "/api/usage":
					body = ollamaUsageFixture
				case "/api/me":
					body = ollamaMeFixture
				default:
					return nil, fmt.Errorf("unexpected path: %s", req.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			snap, err := newOllamaSyntheticClient("http://synthetic.invalid", WithOllamaHTTPTransport(transport)).FetchSnapshot(ctx)
			if !errors.Is(err, context.Canceled) || snap != nil {
				t.Fatalf("snapshot = %v, error = %v, want cancellation", snap != nil, err)
			}
		})
	}
}
