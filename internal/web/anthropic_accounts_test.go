package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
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

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
