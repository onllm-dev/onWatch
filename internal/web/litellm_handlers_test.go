package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

func newLiteLLMFixture(t *testing.T, team *api.LiteLLMBudget) (*Handler, *config.Config) {
	t.Helper()
	db, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	budget := 5.0
	reset := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	duration := "30d"
	_, err = db.InsertLiteLLMSnapshot(&api.LiteLLMSnapshot{CapturedAt: time.Now().UTC(), KeyAlias: "ci-agent", KeyName: "sk-...yYIA",
		Key: api.LiteLLMBudget{Spend: 1.25, MaxBudget: &budget, BudgetDuration: &duration, BudgetResetAt: &reset}, Team: team})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LiteLLMAPIKey: "sk-virtual-test-value", PollInterval: time.Minute}
	return NewHandler(db, nil, nil, nil, cfg), cfg
}

func litellmQuotasByName(t *testing.T, raw []byte) (map[string]interface{}, map[string]map[string]interface{}) {
	t.Helper()
	var body map[string]interface{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	byName := map[string]map[string]interface{}{}
	quotas, _ := body["quotas"].([]interface{})
	for _, q := range quotas {
		m := q.(map[string]interface{})
		byName[m["name"].(string)] = m
	}
	return body, byName
}

func TestLiteLLMCurrentKeyAndTeam(t *testing.T) {
	teamBudget := 20.0
	h, _ := newLiteLLMFixture(t, &api.LiteLLMBudget{Alias: "platform", Spend: 15, MaxBudget: &teamBudget})
	rr := httptest.NewRecorder()
	h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=litellm", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	body, byName := litellmQuotasByName(t, rr.Body.Bytes())
	if body["keyAlias"] != "ci-agent" || body["keyName"] != "sk-...yYIA" || body["blocked"] != false {
		t.Fatalf("identity: %+v", body)
	}
	key := byName["key_budget"]
	if key["utilization"] != float64(25) || key["used"] != 1.25 || key["limit"] != float64(5) || key["remaining"] != 3.75 ||
		key["budgetDuration"] != "30d" || key["resetsAt"] == nil || key["unit"] != "usd" {
		t.Fatalf("key quota: %+v", key)
	}
	team := byName["team_budget"]
	if team["utilization"] != float64(75) || team["displayName"] != "Team Budget (platform)" {
		t.Fatalf("team quota: %+v", team)
	}
	if strings.Contains(rr.Body.String(), "sk-virtual-test-value") {
		t.Fatal("response leaks the key")
	}
}

func TestLiteLLMUnlimitedKeyAndTeamWithoutBudget(t *testing.T) {
	db, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.InsertLiteLLMSnapshot(&api.LiteLLMSnapshot{CapturedAt: time.Now().UTC(),
		Key: api.LiteLLMBudget{Spend: 2}, Team: &api.LiteLLMBudget{Spend: 9}}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(db, nil, nil, nil, &config.Config{LiteLLMAPIKey: "k"})
	rr := httptest.NewRecorder()
	h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=litellm", nil))
	_, byName := litellmQuotasByName(t, rr.Body.Bytes())
	if len(byName) != 1 || byName["key_budget"]["utilizationUnknown"] != true || byName["key_budget"]["used"] != float64(2) {
		t.Fatalf("quotas: %+v", byName)
	}
	for _, k := range []string{"utilization", "remaining", "resetsAt"} {
		if v, ok := byName["key_budget"][k]; ok && v != nil {
			t.Fatalf("invented %s for an unlimited key", k)
		}
	}
}

func TestLiteLLMHistoryAndAggregate(t *testing.T) {
	h, cfg := newLiteLLMFixture(t, nil)
	hist := httptest.NewRecorder()
	h.History(hist, httptest.NewRequest(http.MethodGet, "/api/history?provider=litellm&range=6h", nil))
	var history []struct {
		Quotas []map[string]interface{} `json:"quotas"`
	}
	if hist.Code != http.StatusOK || json.Unmarshal(hist.Body.Bytes(), &history) != nil || len(history) != 1 ||
		history[0].Quotas[0]["utilization"] != float64(25) {
		t.Fatalf("history: %d %s", hist.Code, hist.Body.String())
	}

	cfg.SyntheticAPIKey = "synthetic-provider"
	for _, path := range []string{"/api/current?provider=both", "/api/history?provider=both&range=6h"} {
		rr := httptest.NewRecorder()
		if strings.HasPrefix(path, "/api/current") {
			h.Current(rr, httptest.NewRequest(http.MethodGet, path, nil))
		} else {
			h.History(rr, httptest.NewRequest(http.MethodGet, path, nil))
		}
		var aggregate map[string]json.RawMessage
		if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &aggregate) != nil || aggregate["litellm"] == nil {
			t.Fatalf("%s omitted LiteLLM", path)
		}
	}
}

func TestLiteLLMDashboardAndDisplayMode(t *testing.T) {
	h, cfg := newLiteLLMFixture(t, nil)
	// A second provider makes the page render its provider switcher.
	cfg.SyntheticAPIKey = "synthetic-provider"
	dash := httptest.NewRecorder()
	h.Dashboard(dash, httptest.NewRequest(http.MethodGet, "/?provider=litellm", nil))
	page := dash.Body.String()
	if dash.Code != http.StatusOK || !strings.Contains(page, `id="quota-grid-litellm"`) || !strings.Contains(page, "static/icons/litellm.svg") {
		t.Fatal("LiteLLM dashboard unavailable")
	}
	// LiteLLM has no cycles or sessions to list.
	if strings.Contains(page, `id="cycles-section"`) || strings.Contains(page, `id="sessions-section"`) {
		t.Fatal("LiteLLM page shows cycle or session tables")
	}

	cfg.DisplayMode = "available"
	rr := httptest.NewRecorder()
	h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=litellm", nil))
	_, byName := litellmQuotasByName(t, rr.Body.Bytes())
	if pct, ok := byName["key_budget"]["cardPercent"].(float64); !ok || pct != 75 {
		t.Fatalf("available mode: %+v", byName["key_budget"])
	}
}

func TestLiteLLMProviderSettings(t *testing.T) {
	db, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetSetting("provider_settings", `{"litellm":{"api_key":"sk-from-settings","base_url":" https://llm.example.com/v1 "}}`); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	applyProviderSettingsFromDBLocked(db, cfg, nil)
	if cfg.LiteLLMAPIKey != "sk-from-settings" || cfg.LiteLLMBaseURL != "https://llm.example.com/v1" || !cfg.HasProvider("litellm") {
		t.Fatalf("settings not applied: %+v", cfg.LiteLLMBaseURL)
	}
	cfg.LiteLLMDisabled = true
	if cfg.HasProvider("litellm") {
		t.Fatal("LITELLM_ENABLED=false ignored")
	}
}

func TestLiteLLMCardsRender(t *testing.T) {
	source, err := frontendSource()
	if err != nil {
		t.Fatal(err)
	}
	script := `
const assert=require('node:assert/strict');
const document={getElementById:()=>null,querySelector:()=>null,querySelectorAll:()=>[],addEventListener:()=>{},documentElement:{}};
const window={addEventListener:()=>{},location:{},matchMedia:()=>({matches:false,addEventListener:()=>{}})};
const localStorage={getItem:()=>null,setItem:()=>{}};const sessionStorage=localStorage;const navigator={};
` + string(source) + `
const future=new Date(Date.now()+3600000).toISOString();
const rows=[{name:'key_budget',displayName:'Key Budget',utilization:92,used:4.6,limit:5,remaining:0.4,budgetDuration:'30d',resetsAt:future},
  {name:'team_budget',displayName:'Team Budget (platform)',utilizationUnknown:true,used:3}];
for (const html of [litellmCardsHTML(rows),renderProviderKPIHTML(normalizeBothQuotas('litellm',{quotas:rows}),'litellm')]) {
  assert(html.includes('92.0% Used')); assert(html.includes('$4.60 / $5.00')); assert(html.includes('$0.40 remaining'));
  assert(html.includes('Resets every 30d')); assert(html.includes('data-status="critical"'));
  assert(html.includes('class="countdown litellm-countdown"')); assert(html.includes('Team Budget (platform)'));
  assert(html.includes('No budget')); assert(html.includes('$3.00 spent'));
}
assert(litellmCardsHTML([]).includes('No LiteLLM data'));
const datasets=litellmHistoryDatasets([{capturedAt:future,quotas:rows}],'6h');
assert.equal(datasets.length,1); assert.equal(datasets[0].label,'Key Budget');
`
	runNodeScript(t, script)
}
