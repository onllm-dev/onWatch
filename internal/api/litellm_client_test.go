package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const litellmTestKey = "sk-virtual-test-value"

const litellmKeyBody = `{"key":"538f087c","info":{"key_name":"sk-...yYIA","key_alias":"ci-agent","spend":1.25,"max_budget":5.0,"budget_duration":"30d","budget_reset_at":"2027-01-01T00:00:00+00:00","team_id":"team-1","blocked":null,"models":["gpt-4.1-mini"],"token":"538f087c"}}`
const litellmTeamBody = `{"team_id":"team-1","team_info":{"team_alias":"platform","spend":12.5,"max_budget":20.0,"budget_duration":"7d","budget_reset_at":"2026-12-28T00:00:00Z"},"keys":[{"token":"other"}]}`

type litellmSeen struct {
	path, query, auth string
}

func litellmServer(t *testing.T, handler func(path string) (int, string)) (*httptest.Server, *[]litellmSeen) {
	t.Helper()
	var seen []litellmSeen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, litellmSeen{r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")})
		status, body := handler(r.URL.Path)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestLiteLLMFetchSnapshotKeyAndTeam(t *testing.T) {
	srv, seen := litellmServer(t, func(path string) (int, string) {
		switch path {
		case "/key/info":
			return http.StatusOK, litellmKeyBody
		case "/team/info":
			return http.StatusOK, litellmTeamBody
		}
		return http.StatusNotFound, ""
	})
	snap, err := NewLiteLLMClient(srv.URL+"/v1/", litellmTestKey).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.KeyAlias != "ci-agent" || snap.KeyName != "sk-...yYIA" || snap.Blocked {
		t.Fatalf("key identity: %+v", snap)
	}
	if snap.Key.Spend != 1.25 || snap.Key.MaxBudget == nil || *snap.Key.MaxBudget != 5 {
		t.Fatalf("key budget: %+v", snap.Key)
	}
	if snap.Key.BudgetResetAt == nil || !snap.Key.BudgetResetAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("key reset: %v", snap.Key.BudgetResetAt)
	}
	if snap.Team == nil || snap.Team.Alias != "platform" || snap.Team.Spend != 12.5 || *snap.Team.MaxBudget != 20 {
		t.Fatalf("team budget: %+v", snap.Team)
	}
	if pct, ok := snap.Key.Utilization(); !ok || pct != 25 {
		t.Fatalf("key utilization %v %v", pct, ok)
	}
	if len(*seen) != 2 || (*seen)[1].query != "team_id=team-1" {
		t.Fatalf("requests: %+v", *seen)
	}
	for _, r := range *seen {
		if r.auth != "Bearer "+litellmTestKey {
			t.Fatalf("auth header %q", r.auth)
		}
	}
}

func TestLiteLLMTeamWithoutAccessIsNotAFailure(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		srv, _ := litellmServer(t, func(path string) (int, string) {
			if path == "/key/info" {
				return http.StatusOK, litellmKeyBody
			}
			return status, ""
		})
		snap, err := NewLiteLLMClient(srv.URL, litellmTestKey).FetchSnapshot(context.Background())
		if err != nil || snap.Team != nil {
			t.Fatalf("team status %d: %+v %v", status, snap, err)
		}
	}
}

func TestLiteLLMKeyWithoutTeamMakesOneRequest(t *testing.T) {
	srv, seen := litellmServer(t, func(string) (int, string) {
		return http.StatusOK, `{"info":{"key_alias":null,"spend":0.5,"max_budget":null,"team_id":null}}`
	})
	snap, err := NewLiteLLMClient(srv.URL, litellmTestKey).FetchSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap.Key.Utilization(); ok || snap.Team != nil || len(*seen) != 1 {
		t.Fatalf("unlimited key: %+v, %d requests", snap, len(*seen))
	}
}

func TestLiteLLMFetchErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"master key", http.StatusNotFound, `{"error":{"message":"Key not found in database"}}`, ErrLiteLLMNoBudget},
		{"rejected", http.StatusUnauthorized, "", ErrLiteLLMUnauthorized},
		{"forbidden", http.StatusForbidden, "", ErrLiteLLMUnauthorized},
		{"rate limited", http.StatusTooManyRequests, "", ErrLiteLLMRateLimited},
		{"server", http.StatusBadGateway, "", ErrLiteLLMServerError},
		{"malformed", http.StatusOK, `{"info":{"spend":"` + litellmTestKey + `"}}`, ErrLiteLLMInvalidResponse},
		{"no info", http.StatusOK, `{}`, ErrLiteLLMInvalidResponse},
		{"echoed key", http.StatusOK, `{"info":{"key_name":"` + litellmTestKey + `","spend":0}}`, ErrLiteLLMInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := litellmServer(t, func(string) (int, string) { return tc.status, tc.body })
			_, err := NewLiteLLMClient(srv.URL, litellmTestKey).FetchSnapshot(context.Background())
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), litellmTestKey) {
				t.Fatalf("error leaks the key: %v", err)
			}
		})
	}
}

func TestLiteLLMFailedTeamReadFailsThePoll(t *testing.T) {
	srv, _ := litellmServer(t, func(path string) (int, string) {
		if path == "/key/info" {
			return http.StatusOK, litellmKeyBody
		}
		return http.StatusInternalServerError, ""
	})
	if _, err := NewLiteLLMClient(srv.URL, litellmTestKey).FetchSnapshot(context.Background()); !errors.Is(err, ErrLiteLLMServerError) {
		t.Fatalf("got %v", err)
	}
}

func TestLiteLLMDoesNotFollowRedirects(t *testing.T) {
	other, seen := litellmServer(t, func(string) (int, string) { return http.StatusOK, litellmKeyBody })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/key/info", http.StatusFound)
	}))
	defer srv.Close()
	if _, err := NewLiteLLMClient(srv.URL, litellmTestKey).FetchSnapshot(context.Background()); err == nil {
		t.Fatal("redirect accepted")
	}
	if len(*seen) != 0 {
		t.Fatal("key was sent to the redirect target")
	}
}

func TestLiteLLMUnreachableAndMissingKey(t *testing.T) {
	c := NewLiteLLMClient("http://127.0.0.1:9", litellmTestKey, WithLiteLLMTimeout(2*time.Second))
	if _, err := c.FetchSnapshot(context.Background()); !errors.Is(err, ErrLiteLLMNetwork) {
		t.Fatalf("got %v", err)
	}
	if _, err := NewLiteLLMClient("", " ").FetchSnapshot(context.Background()); !errors.Is(err, ErrLiteLLMMissingKey) {
		t.Fatalf("got %v", err)
	}
	if _, err := NewLiteLLMClient("localhost:4000", litellmTestKey).FetchSnapshot(context.Background()); !errors.Is(err, ErrLiteLLMInvalidBaseURL) {
		t.Fatalf("got %v", err)
	}
}

func TestLiteLLMProxyUnderPathPrefix(t *testing.T) {
	srv, seen := litellmServer(t, func(path string) (int, string) {
		if path == "/litellm/key/info" {
			return http.StatusOK, `{"info":{"spend":0,"max_budget":1}}`
		}
		return http.StatusNotFound, ""
	})
	if _, err := NewLiteLLMClient(srv.URL+"/litellm/v1", litellmTestKey).FetchSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].path != "/litellm/key/info" {
		t.Fatalf("path %q", (*seen)[0].path)
	}
}

func TestNormalizeLiteLLMBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		"":                            LiteLLMDefaultBaseURL,
		"http://localhost:4000":       "http://localhost:4000",
		"http://localhost:4000/":      "http://localhost:4000",
		"https://llm.example.com/v1":  "https://llm.example.com",
		"https://llm.example.com/v1/": "https://llm.example.com",
		"https://example.com/proxy":   "https://example.com/proxy",
	} {
		got, err := NormalizeLiteLLMBaseURL(raw)
		if err != nil || got != want {
			t.Fatalf("%q: got %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"localhost:4000", "ftp://llm.example.com", "https://user:pass@llm.example.com", "https://llm.example.com/?key=1"} {
		if _, err := NormalizeLiteLLMBaseURL(raw); !errors.Is(err, ErrLiteLLMInvalidBaseURL) {
			t.Fatalf("%q accepted", raw)
		}
	}
}

func TestLiteLLMBudgetUtilization(t *testing.T) {
	zero, ten := 0.0, 10.0
	if pct, ok := (LiteLLMBudget{Spend: 0, MaxBudget: &zero}).Utilization(); !ok || pct != 100 {
		t.Fatalf("zero budget %v %v", pct, ok)
	}
	if pct, ok := (LiteLLMBudget{Spend: 10.25, MaxBudget: &ten}).Utilization(); !ok || pct <= 100 {
		t.Fatalf("overspent %v %v", pct, ok)
	}
}
