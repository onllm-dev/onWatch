package metrics

import (
	"math"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

func TestScrapeOpenCode_WindowsStatusAndFreshness(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := New()
	labels := func(window string) map[string]string {
		return map[string]string{"provider": "opencode", "quota_type": window, "account_id": "default"}
	}
	health := map[string]string{"provider": "opencode", "account_id": "default"}
	m.Scrape(s, 2*time.Minute)
	f, err := m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	if hasGaugeMetric(f, "onwatch_agent_healthy", health) {
		t.Fatal("no snapshot must not fabricate health")
	}
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	if _, err := s.InsertOpenCodeSnapshot(&api.OpenCodeSnapshot{
		CapturedAt: now.Add(-10 * time.Minute),
		Quotas: []api.OpenCodeQuota{
			{Name: "five_hour", Utilization: 25, Format: api.OpenCodeQuotaFormatPercent, Status: "exhausted", ResetsAt: &reset},
			{Name: "weekly", Utilization: 0, Format: api.OpenCodeQuotaFormatCurrency},
			{Name: "monthly", Utilization: 50, Format: api.OpenCodeQuotaFormatPercent, Status: "OK"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	m.Scrape(s, 2*time.Minute)
	f, err = m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent", labels("five_hour"), 25)
	assertGaugeValue(t, f, "onwatch_quota_blocked", labels("five_hour"), 1)
	assertGaugeValue(t, f, "onwatch_quota_reset_timestamp_seconds", labels("five_hour"), float64(reset.Unix()))
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent", labels("weekly"), 0)
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent", labels("monthly"), 50)
	assertGaugeValue(t, f, "onwatch_quota_blocked", labels("monthly"), 0)
	assertGaugeValue(t, f, "onwatch_agent_healthy", health, 0)
	if hasGaugeMetric(f, "onwatch_quota_blocked", labels("weekly")) {
		t.Fatal("unknown status must not be explicit ok")
	}
	if _, err := s.InsertOpenCodeSnapshot(&api.OpenCodeSnapshot{
		CapturedAt: now,
		Quotas: []api.OpenCodeQuota{
			{Name: "five_hour", Utilization: 17, Format: api.OpenCodeQuotaFormatPercent, Status: "ok"},
			{Name: "weekly", Utilization: 125, Format: api.OpenCodeQuotaFormatCurrency, ResetsAt: &reset},
		},
	}); err != nil {
		t.Fatal(err)
	}
	m.Scrape(s, 2*time.Minute)
	f, err = m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent", labels("five_hour"), 17)
	assertGaugeValue(t, f, "onwatch_quota_blocked", labels("five_hour"), 0)
	assertGaugeValue(t, f, "onwatch_agent_healthy", health, 1)
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent", labels("weekly"), 125)
	assertGaugeValue(t, f, "onwatch_quota_reset_timestamp_seconds", labels("weekly"), float64(reset.Unix()))
	if hasGaugeMetric(f, "onwatch_quota_utilization_percent", labels("monthly")) ||
		hasGaugeMetric(f, "onwatch_quota_blocked", labels("monthly")) ||
		hasGaugeMetric(f, "onwatch_quota_reset_timestamp_seconds", labels("five_hour")) {
		t.Fatal("removed window/reset must not retain stale series")
	}
}

// A quota with a NaN, infinite or negative utilization, or no name, exports
// no series, while the valid quotas beside it still do.
func TestRecordOpenCode_SkipsInvalidQuotas(t *testing.T) {
	m := New()
	now := time.Now().UTC()
	m.recordOpenCode(&api.OpenCodeSnapshot{
		CapturedAt: now,
		Quotas: []api.OpenCodeQuota{
			{Name: "five_hour", Utilization: math.NaN(), Status: "ok"},
			{Name: "weekly", Utilization: math.Inf(1), Status: "ok"},
			{Name: "monthly", Utilization: -1, Status: "ok"},
			{Name: "", Utilization: 10, Status: "ok"},
			{Name: "rolling", Utilization: 40, Status: "ok"},
		},
	}, 2*time.Minute)
	f, err := m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range []string{"five_hour", "weekly", "monthly", ""} {
		labels := map[string]string{"provider": "opencode", "quota_type": window, "account_id": "default"}
		for _, name := range []string{"onwatch_quota_utilization_percent", "onwatch_quota_blocked", "onwatch_quota_reset_timestamp_seconds"} {
			if hasGaugeMetric(f, name, labels) {
				t.Errorf("%s exported for invalid quota %q", name, window)
			}
		}
	}
	assertGaugeValue(t, f, "onwatch_quota_utilization_percent",
		map[string]string{"provider": "opencode", "quota_type": "rolling", "account_id": "default"}, 40)
}

// A snapshot that carries no quotas still proves the agent polled, so the
// last-cycle age and health are exported.
func TestScrapeOpenCode_EmptyQuotasStillRecordsAge(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.InsertOpenCodeSnapshot(&api.OpenCodeSnapshot{CapturedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	m := New()
	m.Scrape(s, 2*time.Minute)
	f, err := m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	health := map[string]string{"provider": "opencode", "account_id": "default"}
	assertGaugeValue(t, f, "onwatch_agent_healthy", health, 1)
	if !hasGaugeMetric(f, "onwatch_agent_last_cycle_age_seconds", health) {
		t.Fatal("no last-cycle age for a snapshot without quotas")
	}
	if hasGaugeMetric(f, "onwatch_quota_utilization_percent", map[string]string{"provider": "opencode", "quota_type": "five_hour", "account_id": "default"}) {
		t.Fatal("a quota series appeared for a snapshot without quotas")
	}
}

// A store query that fails counts one OpenCode query_failed scrape error per
// scrape and exports nothing for OpenCode.
func TestScrapeOpenCode_QueryFailureCounts(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s.Close() // every query now fails
	m := New()
	m.Scrape(s, 2*time.Minute)
	m.Scrape(s, 2*time.Minute)
	f, err := m.Gather().Gather()
	if err != nil {
		t.Fatal(err)
	}
	metric := findMetric(t, f, "onwatch_scrape_errors_total", map[string]string{"provider": "opencode", "error_type": "query_failed"})
	if got := metric.GetCounter().GetValue(); got != 2 {
		t.Fatalf("opencode query_failed = %v, want 2", got)
	}
	if hasGaugeMetric(f, "onwatch_agent_healthy", map[string]string{"provider": "opencode", "account_id": "default"}) {
		t.Fatal("health exported although the query failed")
	}
}
