package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// insightsFixture is a store with one Anthropic snapshot holding the given
// quotas, and a handler over it.
func insightsFixture(t *testing.T, quotas ...api.AnthropicQuota) (*Handler, *store.Store) {
	t.Helper()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: time.Now().UTC(), RawJSON: `{}`, Quotas: quotas}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(s, nil, nil, nil, createTestConfigWithAnthropic())
	h.SetAnthropicTracker(tracker.NewAnthropicTracker(s, nil))
	return h, s
}

func quota(name string, util float64, resetsIn time.Duration) api.AnthropicQuota {
	reset := time.Now().UTC().Add(resetsIn)
	return api.AnthropicQuota{Name: name, Utilization: util, ResetsAt: &reset}
}

func insightByKey(t *testing.T, resp insightsResponse, key string) insightItem {
	t.Helper()
	for _, it := range resp.Insights {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("no insight %q in %+v", key, resp.Insights)
	return insightItem{}
}

// The 5-hour window card answers "will I hit the limit before it resets?".
// 60% used 2h into the window is 30%/hr: the limit comes in 1h 20m, before
// the reset in 3h.
func TestAnthropicInsights_FiveHourWindowRunsOut(t *testing.T) {
	h, _ := insightsFixture(t, quota("five_hour", 60, 3*time.Hour), quota("seven_day", 10, 6*24*time.Hour))
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_five_hour")
	if card.Title != "5-hour window" || card.Severity != "negative" {
		t.Fatalf("card = %+v, want a red 5-hour window card", card)
	}
	if !strings.HasPrefix(card.Metric, "Limit in 1h 2") || !strings.HasPrefix(card.Sublabel, "resets in 2h 5") {
		t.Fatalf("metric %q / sublabel %q, want the limit in ~1h 20m and the reset in ~3h", card.Metric, card.Sublabel)
	}
	if !strings.Contains(card.Desc, "%/hr") {
		t.Fatalf("desc %q should give the pace", card.Desc)
	}
}

// The weekly card projects where the week ends at the pace so far: 20% after
// 2 of 7 days is 10% a day, about 70% at the reset.
func TestAnthropicInsights_WeeklyLimitProjection(t *testing.T) {
	h, _ := insightsFixture(t, quota("five_hour", 0, 0), quota("seven_day", 20, 5*24*time.Hour))
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_seven_day")
	if card.Title != "Weekly limit" || card.Metric != "~70% at reset" || card.Severity != "info" {
		t.Fatalf("card = %+v, want Weekly limit ~70%% at reset (neutral)", card)
	}
	if !strings.HasPrefix(card.Sublabel, "resets in 4d") || !strings.Contains(card.Desc, "%/day") {
		t.Fatalf("sublabel %q / desc %q", card.Sublabel, card.Desc)
	}

	// Heading above 80% at the reset is a warning, not yet red: 44% after
	// half the week is ~88% at the reset.
	h, _ = insightsFixture(t, quota("seven_day", 44, 84*time.Hour))
	card = insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_seven_day")
	if card.Severity != "warning" || card.Metric != "~88% at reset" {
		t.Fatalf("card = %+v, want a warning at ~88%%", card)
	}
}

// "5-hour windows this week" counts the windows since the weekly limit last
// reset, with their average and busiest use. Mini-cycles from reset-time
// jitter are one window; a window from before the week does not count.
func TestAnthropicInsights_FiveHourWindowsThisWeek(t *testing.T) {
	now := time.Now().UTC()
	weekStart := now.Add(-2 * 24 * time.Hour)
	h, s := insightsFixture(t, quota("five_hour", 20, 4*time.Hour), quota("seven_day", 30, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	window := func(start, reset time.Time, peak float64) {
		t.Helper()
		if _, err := s.CreateAnthropicCycleForAccount(acct, "five_hour", start, &reset); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseAnthropicCycleForAccount(acct, "five_hour", start.Add(time.Hour), peak, 0); err != nil {
			t.Fatal(err)
		}
	}
	window(weekStart.Add(-10*time.Hour), weekStart.Add(-5*time.Hour), 90) // last week
	window(weekStart.Add(time.Hour), weekStart.Add(6*time.Hour), 40)
	// The reset time moved by 12 minutes: the same window, recorded twice.
	window(weekStart.Add(2*time.Hour), weekStart.Add(6*time.Hour+12*time.Minute), 35)
	window(weekStart.Add(10*time.Hour), weekStart.Add(15*time.Hour), 80)
	activeReset := now.Add(4 * time.Hour)
	if _, err := s.CreateAnthropicCycleForAccount(acct, "five_hour", now.Add(-time.Hour), &activeReset); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAnthropicCycleForAccount(acct, "five_hour", 20, 0); err != nil {
		t.Fatal(err)
	}

	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "windows_this_week")
	if card.Title != "5-hour windows this week" || card.Metric != "3 used" || card.Sublabel != "avg 47%, busiest 80%" {
		t.Fatalf("card = %+v, want 3 used, avg 47%%, busiest 80%%", card)
	}
}

// The cards come in a fixed order, and the old statistics cards are gone.
func TestAnthropicInsights_FixedOrderAndNoStatisticsJargon(t *testing.T) {
	h, _ := insightsFixture(t, quota("seven_day_scoped_fable", 12, 5*24*time.Hour), quota("seven_day", 30, 5*24*time.Hour), quota("five_hour", 20, 4*time.Hour))
	resp := h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour)
	var keys []string
	for _, it := range resp.Insights {
		keys = append(keys, it.Key)
		for _, jargon := range []string{"Variance", "Spread", "Consistent", "Trend", "vs Weekly"} {
			if strings.Contains(it.Title, jargon) {
				t.Fatalf("insight %q still uses %q", it.Title, jargon)
			}
		}
	}
	want := []string{"forecast_five_hour", "forecast_seven_day", "windows_this_week", "forecast_seven_day_scoped_fable"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", keys, want)
	}
}

// A per-model quota that has stayed at 0% for three weeks is not shown at
// all; one that is used again, or tracked for less long, still is. The
// 5-hour and weekly limits always show.
func TestAnthropicIdleQuotasAreHidden(t *testing.T) {
	now := time.Now().UTC()
	h, s := insightsFixture(t,
		quota("five_hour", 0, 0), quota("seven_day", 10, 5*24*time.Hour),
		quota("seven_day_sonnet", 0, 5*24*time.Hour), quota("seven_day_scoped_fable", 0, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	start := func(name string, ago time.Duration, peak float64) {
		t.Helper()
		if _, err := s.CreateAnthropicCycleForAccount(acct, name, now.Add(-ago), nil); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateAnthropicCycleForAccount(acct, name, peak, 0); err != nil {
			t.Fatal(err)
		}
	}
	start("seven_day_sonnet", 30*24*time.Hour, 0)       // idle for a month
	start("seven_day_scoped_fable", 10*24*time.Hour, 0) // tracked for less than three weeks
	start("five_hour", 30*24*time.Hour, 0)

	shown := map[string]bool{}
	resp, _, _ := h.buildAnthropicCurrentForAccountOK(0)
	for _, q := range resp["quotas"].([]map[string]interface{}) {
		shown[q["name"].(string)] = true
	}
	if shown["seven_day_sonnet"] || !shown["seven_day_scoped_fable"] || !shown["five_hour"] || !shown["seven_day"] {
		t.Fatalf("shown quotas = %v, want Sonnet hidden and the rest kept", shown)
	}
	for _, it := range h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour).Insights {
		if it.Key == "forecast_seven_day_sonnet" {
			t.Fatal("an idle quota still has an insight")
		}
	}
	rr := httptest.NewRecorder()
	h.History(rr, httptest.NewRequest(http.MethodGet, "/api/history?provider=anthropic&range=24h", nil))
	if body := rr.Body.String(); strings.Contains(body, "seven_day_sonnet") || !strings.Contains(body, "seven_day_scoped_fable") {
		t.Fatalf("history = %s, want no line for the idle quota", body)
	}

	// Used again: shown again at once.
	if err := s.UpdateAnthropicCycleForAccount(acct, "seven_day_sonnet", 3, 3); err != nil {
		t.Fatal(err)
	}
	shown = map[string]bool{}
	resp, _, _ = h.buildAnthropicCurrentForAccountOK(0)
	for _, q := range resp["quotas"].([]map[string]interface{}) {
		shown[q["name"].(string)] = true
	}
	if !shown["seven_day_sonnet"] {
		t.Fatal("a quota used again must show again")
	}
}

// History merged from two logins before they were kept apart alternates
// between two reset times every few minutes. That is two windows, not one per
// alternation.
func TestAnthropicInsights_AlternatingResetTimesAreTwoWindows(t *testing.T) {
	now := time.Now().UTC()
	weekStart := now.Add(-2 * 24 * time.Hour)
	h, s := insightsFixture(t, quota("five_hour", 0, 0), quota("seven_day", 30, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	resetA := weekStart.Add(6 * time.Hour)
	resetB := weekStart.Add(9*time.Hour + 40*time.Minute)
	for i := 0; i < 10; i++ {
		reset := resetA
		if i%2 == 1 {
			reset = resetB
		}
		start := weekStart.Add(2*time.Hour + time.Duration(i)*time.Minute)
		if _, err := s.CreateAnthropicCycleForAccount(acct, "five_hour", start, &reset); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseAnthropicCycleForAccount(acct, "five_hour", start.Add(time.Minute), 81, 0); err != nil {
			t.Fatal(err)
		}
	}
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "windows_this_week")
	if card.Metric != "2 used" {
		t.Fatalf("card = %+v, want 2 windows", card)
	}
}

// A limit already reached says so; a pace so small that the limit is far
// beyond the reset is never a red "Limit in".
func TestAnthropicInsights_PaceEdgeCases(t *testing.T) {
	h, _ := insightsFixture(t, quota("five_hour", 100, 2*time.Hour), quota("seven_day", 30, 5*24*time.Hour))
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_five_hour")
	if card.Metric != "Limit reached" || card.Severity != "negative" {
		t.Fatalf("card = %+v, want Limit reached", card)
	}

	// A rise of a millionth of a percent in the last few minutes: the limit
	// is far beyond any reset.
	var st *store.Store
	h, st = insightsFixture(t, quota("five_hour", 50.000001, 2*time.Hour))
	reset := time.Now().UTC().Add(2 * time.Hour)
	if _, err := st.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: time.Now().UTC().Add(-6 * time.Minute), RawJSON: `{}`,
		Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 50, ResetsAt: &reset}}}); err != nil {
		t.Fatal(err)
	}
	card = insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_five_hour")
	if card.Severity == "negative" || strings.HasPrefix(card.Metric, "Limit in") {
		t.Fatalf("card = %+v, want no limit warning for a tiny pace", card)
	}
}

// Early in the week the pace so far is not yet meaningful: the card shows
// the use so far rather than a projection from a short burst.
func TestAnthropicInsights_EarlyWeekShowsUseSoFar(t *testing.T) {
	h, _ := insightsFixture(t, quota("seven_day", 10, 7*24*time.Hour-2*time.Hour))
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_seven_day")
	if card.Metric != "10% used" || card.Severity != "info" {
		t.Fatalf("card = %+v, want 10%% used while the week is young", card)
	}
}

// A per-model card does not depend on which sample came last: a statusline
// sample (5-hour and weekly only) newer than the API poll that reported
// Weekly Fable still leaves the Fable card in place.
func TestAnthropicInsights_PerModelCardSurvivesAStatuslineSample(t *testing.T) {
	h, s := insightsFixture(t, quota("five_hour", 20, 4*time.Hour), quota("seven_day", 30, 5*24*time.Hour), quota("seven_day_scoped_fable", 12, 5*24*time.Hour))
	reset5, reset7 := time.Now().UTC().Add(4*time.Hour), time.Now().UTC().Add(5*24*time.Hour)
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: time.Now().UTC().Add(time.Second), RawJSON: `{"_source":"statusline"}`,
		Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 21, ResetsAt: &reset5}, {Name: "seven_day", Utilization: 30, ResetsAt: &reset7}}}); err != nil {
		t.Fatal(err)
	}
	insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_seven_day_scoped_fable")
}

// A 5-hour reset inside the last 30 minutes is not "nothing used": readings
// from before the reset are left out of the current pace.
func TestAnthropicInsights_RecentPaceIgnoresTheLastWindow(t *testing.T) {
	now := time.Now().UTC()
	h, s := insightsFixture(t, quota("five_hour", 20, 5*time.Hour-12*time.Minute))
	oldReset, newReset := now.Add(-12*time.Minute), now.Add(5*time.Hour-12*time.Minute)
	for _, p := range []struct {
		ago   time.Duration
		util  float64
		reset time.Time
	}{{25 * time.Minute, 90, oldReset}, {15 * time.Minute, 92, oldReset}, {10 * time.Minute, 5, newReset}, {time.Minute, 19, newReset}} {
		reset := p.reset
		if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{CapturedAt: now.Add(-p.ago), RawJSON: `{}`,
			Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: p.util, ResetsAt: &reset}}}); err != nil {
			t.Fatal(err)
		}
	}
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_five_hour")
	if strings.Contains(card.Desc, "Nothing used") || card.Metric == "~20% at reset" {
		t.Fatalf("card = %+v, want a pace from this window's readings", card)
	}
}

// A limit with no reset time never gets a forecast; it says so instead of
// asking the user to wait.
func TestAnthropicInsights_NoResetTimeSaysSo(t *testing.T) {
	h, _ := insightsFixture(t, api.AnthropicQuota{Name: "extra_usage", Utilization: 40})
	card := insightByKey(t, h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour), "forecast_extra_usage")
	if card.Metric != "40% used" || !strings.Contains(card.Desc, "No reset time") {
		t.Fatalf("card = %+v, want 40%% used and no forecast", card)
	}
}

// A hidden idle quota has no column in the logging table and no summary.
func TestAnthropicIdleQuotaHiddenFromLoggingAndSummary(t *testing.T) {
	now := time.Now().UTC()
	h, s := insightsFixture(t, quota("five_hour", 10, 4*time.Hour), quota("seven_day", 10, 5*24*time.Hour), quota("seven_day_sonnet", 0, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	if _, err := s.CreateAnthropicCycleForAccount(acct, "seven_day_sonnet", now.Add(-30*24*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	h.LoggingHistory(rr, httptest.NewRequest(http.MethodGet, "/api/logging-history?provider=anthropic&range=24h", nil))
	if strings.Contains(rr.Body.String(), "seven_day_sonnet") {
		t.Fatalf("logging history = %s, want no column for the idle quota", rr.Body.String())
	}
	if _, ok := h.buildAnthropicSummaryMapForAccount(0)["seven_day_sonnet"]; ok {
		t.Fatal("summary still has the idle quota")
	}
}

// The "Typical 5-hour window" tile counts windows by reset time, like the
// windows-this-week card. Peaks of 85, 70, 49 and 98 never halve, but they
// are three windows (the 49 and 98 records share a reset: one window
// recorded twice), averaging 84%, not one window at 98%.
func TestAnthropicInsights_TypicalWindowCountsWindowsByReset(t *testing.T) {
	now := time.Now().UTC()
	h, s := insightsFixture(t, quota("five_hour", 7, 4*time.Hour), quota("seven_day", 57, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	base := now.Add(-20 * time.Hour)
	for _, c := range []struct {
		start, reset time.Duration
		peak         float64
	}{
		{0, 5 * time.Hour, 85},
		{5 * time.Hour, 10 * time.Hour, 70},
		{10 * time.Hour, 15 * time.Hour, 49},
		{11 * time.Hour, 15 * time.Hour, 98},
	} {
		reset := base.Add(c.reset)
		start := base.Add(c.start)
		if _, err := s.CreateAnthropicCycleForAccount(acct, "five_hour", start, &reset); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseAnthropicCycleForAccount(acct, "five_hour", start.Add(time.Hour), c.peak, 0); err != nil {
			t.Fatal(err)
		}
	}
	resp := h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour)
	for _, st := range resp.Stats {
		if st.Label == "Typical 5-hour window" {
			if st.Value != "84%" || st.Sublabel != "avg of 3 windows" {
				t.Fatalf("tile = %+v, want 84%% avg of 3 windows", st)
			}
			return
		}
	}
	t.Fatalf("no 5-hour tile in %+v", resp.Stats)
}

// Old cycles with no reset time are one window while they start within a
// window length of each other.
func TestAnthropicWindows_CyclesWithoutResetTime(t *testing.T) {
	base := time.Now().UTC().Add(-48 * time.Hour)
	cyc := func(start time.Duration, peak float64) *store.AnthropicResetCycle {
		return &store.AnthropicResetCycle{CycleStart: base.Add(start), PeakUtilization: peak}
	}
	got := anthropicWindows([]*store.AnthropicResetCycle{
		cyc(0, 30), cyc(time.Hour, 50), cyc(6*time.Hour, 40), cyc(20*time.Hour, 0),
	}, 5*time.Hour)
	if len(got) != 3 || got[0].peak != 50 || got[1].peak != 40 || got[2].peak != 0 {
		t.Fatalf("windows = %+v, want peaks 50, 40, 0", got)
	}
}

// Each window can be recorded many times (reset-time jitter, history merged
// from two logins). The typical-window tile still sees enough history: 20
// windows recorded 3 times each are 20 windows, not the few that fit in the
// newest 50 records.
func TestAnthropicInsights_TypicalWindowSeesEnoughHistory(t *testing.T) {
	now := time.Now().UTC()
	h, s := insightsFixture(t, quota("five_hour", 7, 4*time.Hour), quota("seven_day", 57, 5*24*time.Hour))
	acct := s.AnthropicDefaultAccountID()
	for w := 0; w < 20; w++ {
		reset := now.Add(-time.Duration(w+1) * 6 * time.Hour)
		for r := 0; r < 3; r++ {
			start := reset.Add(-5*time.Hour + time.Duration(r)*time.Minute)
			if _, err := s.CreateAnthropicCycleForAccount(acct, "five_hour", start, &reset); err != nil {
				t.Fatal(err)
			}
			if err := s.CloseAnthropicCycleForAccount(acct, "five_hour", start.Add(time.Minute), 50, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, st := range h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour).Stats {
		if st.Label == "Typical 5-hour window" {
			if st.Sublabel != "avg of 20 windows" {
				t.Fatalf("tile = %+v, want avg of 20 windows", st)
			}
			return
		}
	}
	t.Fatal("no 5-hour tile")
}
