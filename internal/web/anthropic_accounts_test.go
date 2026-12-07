package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/menubar"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// Two Claude logins: a Pro System default and a Max profile that also has
// Weekly Fable. ?account= picks which one the Anthropic endpoints describe,
// no account means the System default, and neither leaks into the other.
func TestAnthropicEndpointsAreScopedByAccount(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pro, _ := s.EnsureAnthropicAccount("uuid-pro", "Ann (Pro)", true)
	maxID, err := s.EnsureAnthropicAccount("uuid-max", "Ann (Max 5x)", false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reset := now.Add(3 * time.Hour)
	for _, snap := range []*api.AnthropicSnapshot{
		{AccountID: pro, CapturedAt: now.Add(-2 * time.Minute), Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 39, ResetsAt: &reset}}},
		{AccountID: maxID, CapturedAt: now.Add(-time.Minute), Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: 96, ResetsAt: &reset},
			{Name: "seven_day_scoped_fable", Utilization: 12, ResetsAt: &reset},
		}},
	} {
		if _, err := s.InsertAnthropicSnapshot(snap); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(s, nil, nil, nil, createTestConfigWithAnthropic())
	h.SetAnthropicTracker(tracker.NewAnthropicTracker(s, nil))

	current := func(query string) map[string]float64 {
		rr := httptest.NewRecorder()
		h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=anthropic"+query, nil))
		var body struct {
			Quotas []struct {
				Name        string  `json:"name"`
				Utilization float64 `json:"utilization"`
			} `json:"quotas"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v: %s", query, err, rr.Body.String())
		}
		out := map[string]float64{}
		for _, q := range body.Quotas {
			out[q.Name] = q.Utilization
		}
		return out
	}
	if got := current(""); len(got) != 1 || got["five_hour"] != 39 {
		t.Errorf("default account = %v, want only five_hour at 39", got)
	}
	if got := current("&account=" + itoa(maxID)); got["five_hour"] != 96 || got["seven_day_scoped_fable"] != 12 {
		t.Errorf("Max account = %v, want five_hour 96 and Fable 12", got)
	}
	if got := current("&account=" + itoa(pro)); got["seven_day_scoped_fable"] != 0 || got["five_hour"] != 39 {
		t.Errorf("Pro account = %v, must not show Max's Fable", got)
	}

	rr := httptest.NewRecorder()
	h.AnthropicAccounts(rr, httptest.NewRequest(http.MethodGet, "/api/anthropic/accounts", nil))
	var accounts struct {
		Accounts []struct {
			AccountID int64  `json:"accountId"`
			Label     string `json:"label"`
			IsDefault bool   `json:"isDefault"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &accounts); err != nil {
		t.Fatal(err)
	}
	if len(accounts.Accounts) != 2 || !accounts.Accounts[0].IsDefault || accounts.Accounts[0].AccountID != pro ||
		accounts.Accounts[1].AccountID != maxID || accounts.Accounts[1].Label != "Ann (Max 5x)" {
		t.Fatalf("accounts = %+v", accounts.Accounts)
	}
}

// The menubar shows a card per Claude login, like Codex: the System default
// keeps the plain "anthropic" card (and its cache), every other login gets
// "anthropic:<id>" with its own numbers. With one login it stays one card.
func TestMenubarShowsEveryClaudeLogin(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pro, _ := s.EnsureAnthropicAccount("uuid-pro", "Ann (Pro)", true)
	now := time.Now().UTC()
	reset := now.Add(3 * time.Hour)
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{AccountID: pro, CapturedAt: now.Add(-time.Minute), RawJSON: `{}`,
		Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 39, ResetsAt: &reset}}}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(s, nil, nil, nil, createTestConfigWithAnthropic())
	h.SetAnthropicTracker(tracker.NewAnthropicTracker(s, nil))

	cards := func() map[string]string {
		providers, _, _ := h.buildMenubarProviders(menubar.DefaultSettings(), true)
		out := map[string]string{}
		for _, c := range providers {
			if strings.HasPrefix(c.ID, "anthropic") {
				out[c.ID] = c.Label
			}
		}
		return out
	}
	if got := cards(); len(got) != 1 || got["anthropic"] != "Anthropic" {
		t.Fatalf("one login: cards = %v, want the single Anthropic card", got)
	}

	maxID, _ := s.EnsureAnthropicAccount("uuid-max", "Ann (Max 5x)", false)
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{AccountID: maxID, CapturedAt: now, RawJSON: `{}`,
		Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 96, ResetsAt: &reset}}}); err != nil {
		t.Fatal(err)
	}
	got := cards()
	maxKey := "anthropic:" + itoa(maxID)
	if len(got) != 2 || got["anthropic"] != "Anthropic - Ann (Pro)" || got[maxKey] != "Anthropic - Ann (Max 5x)" {
		t.Fatalf("two logins: cards = %v, want the Pro card and %s", got, maxKey)
	}
	providers, _, _ := h.buildMenubarProviders(menubar.DefaultSettings(), true)
	for _, c := range providers {
		if c.ID == maxKey && (len(c.Quotas) == 0 || c.Quotas[0].Percent != 96) {
			t.Errorf("Max card quotas = %+v, want its own 96%%", c.Quotas)
		}
	}
}

// A setup with only profile accounts (ANTHROPIC_TOKEN_<NAME> in Docker, no
// ANTHROPIC_TOKEN and no local Claude Code) has no System default login. The
// empty default must not be offered or shown in its place: the account list,
// the All view and the menubar show the profile.
func TestAnthropicProfileOnlySetupShowsTheProfile(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	work, err := s.EnsureAnthropicAccount("profile:work", "work (Max 5x)", false)
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Now().UTC().Add(3 * time.Hour)
	if _, err := s.InsertAnthropicSnapshot(&api.AnthropicSnapshot{AccountID: work, CapturedAt: time.Now().UTC().Add(-time.Minute), RawJSON: `{}`,
		Quotas: []api.AnthropicQuota{{Name: "five_hour", Utilization: 42, ResetsAt: &reset}}}); err != nil {
		t.Fatal(err)
	}
	cfg := createTestConfigWithAnthropic()
	cfg.AnthropicToken = ""
	cfg.AnthropicHasAccounts = true
	cfg.SyntheticAPIKey = "syn_test" // the All view needs two providers
	h := NewHandler(s, nil, nil, nil, cfg)
	h.SetAnthropicTracker(tracker.NewAnthropicTracker(s, nil))

	accountIDs := func() []int64 {
		rr := httptest.NewRecorder()
		h.AnthropicAccounts(rr, httptest.NewRequest(http.MethodGet, "/api/anthropic/accounts", nil))
		var body struct {
			Accounts []struct {
				AccountID int64 `json:"accountId"`
			} `json:"accounts"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("%v: %s", err, rr.Body.String())
		}
		var ids []int64
		for _, a := range body.Accounts {
			ids = append(ids, a.AccountID)
		}
		return ids
	}
	if got := accountIDs(); len(got) != 1 || got[0] != work {
		t.Fatalf("accounts = %v, want only the profile %d", got, work)
	}

	rr := httptest.NewRecorder()
	h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=both", nil))
	var both struct {
		Anthropic struct {
			Quotas []struct {
				Name        string  `json:"name"`
				Utilization float64 `json:"utilization"`
			} `json:"quotas"`
		} `json:"anthropic"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &both); err != nil {
		t.Fatalf("%v: %s", err, rr.Body.String())
	}
	if q := both.Anthropic.Quotas; len(q) != 1 || q[0].Utilization != 42 {
		t.Fatalf("All view Anthropic quotas = %+v, want the profile's 42%%", q)
	}
	// The Anthropic page before it knows the account list asks without one.
	rr = httptest.NewRecorder()
	h.Current(rr, httptest.NewRequest(http.MethodGet, "/api/current?provider=anthropic", nil))
	if !strings.Contains(rr.Body.String(), `"utilization":42`) {
		t.Fatalf("Anthropic page without ?account= = %s, want the profile's 42%%", rr.Body.String())
	}

	// The All view's insights describe the profile too.
	for _, it := range h.buildAnthropicInsights(map[string]bool{}, 7*24*time.Hour).Insights {
		if it.Title == "Getting Started" {
			t.Fatalf("All view insights = %+v, want the profile's", it)
		}
	}

	providers, _, _ := h.buildMenubarProviders(menubar.DefaultSettings(), true)
	var shown []menubar.ProviderCard
	for _, c := range providers {
		if strings.HasPrefix(c.ID, "anthropic") {
			shown = append(shown, c)
		}
	}
	if len(shown) != 1 || len(shown[0].Quotas) == 0 || shown[0].Quotas[0].Percent != 42 {
		t.Fatalf("menubar Anthropic cards = %+v, want one card with the profile's 42%%", shown)
	}

	// Once a System default login is configured it is offered again, even
	// before it has data.
	cfg.AnthropicToken = "local-token"
	if got := accountIDs(); len(got) != 2 || got[0] != s.AnthropicDefaultAccountID() {
		t.Fatalf("accounts with a default token = %v, want the default first, then the profile", got)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// A response describes one account from start to end: the summary tracker is
// bound to the account resolved when the request began, even if ~/.claude is
// signed in to another account meanwhile.
func TestAnthropicSummaryTrackerIsBoundToOneAccount(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := s.EnsureAnthropicAccount("uuid-a", "A", true)
	h := NewHandler(s, nil, nil, nil, createTestConfigWithAnthropic())
	h.SetAnthropicTracker(tracker.NewAnthropicTracker(s, nil))

	tr := h.anthropicTrackerFor(0)
	if tr == nil || tr.AccountID() != a {
		t.Fatalf("tracker for the default = %v, want one for A %d", tr, a)
	}
	if _, err := s.EnsureAnthropicAccount("uuid-b", "B", true); err != nil {
		t.Fatal(err)
	}
	if tr.AccountID() != a {
		t.Fatalf("summary tracker moved to %d during the request, want it fixed on A %d", tr.AccountID(), a)
	}
	if got := h.anthropicResolveAccount(0); got != s.AnthropicDefaultAccountID() || got == a {
		t.Fatalf("resolved default = %d, want B %d", got, s.AnthropicDefaultAccountID())
	}
}
