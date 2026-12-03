package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// TestOllamaHistorySamplesFullRange checks that the Ollama history endpoints
// spread their points over the whole selected range, for the Ollama tab and for
// provider=both, instead of returning only the newest snapshots.
func TestOllamaHistorySamplesFullRange(t *testing.T) {
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	insert := func(at time.Time, utilization float64) {
		t.Helper()
		insertTestOllamaSnapshot(t, s, at, &api.OllamaSnapshot{
			Quotas: []api.OllamaQuota{{Name: "monthly", Used: utilization, Limit: 100, Utilization: utilization}},
		})
	}

	// Whole seconds: the endpoint formats capturedAt with second precision.
	now := time.Now().UTC().Truncate(time.Second)
	// Two rows no range may return: older than 30 days, and in the future.
	insert(now.Add(-31*24*time.Hour), 1)
	insert(now.Add(time.Hour), 3)
	// A row only the 30d range reaches, then 400 rows 25 minutes apart that fill
	// the last 7 days: more points than a chart holds.
	old := now.Add(-29 * 24 * time.Hour)
	insert(old, 2)
	const count = 400
	recent := now.Add(-6*24*time.Hour - 23*time.Hour)
	for i := 0; i < count; i++ {
		insert(recent.Add(time.Duration(i)*25*time.Minute), float64(i+1)/10)
	}
	lastAt := recent.Add((count - 1) * 25 * time.Minute)
	lastUtil := float64(count) / 10

	cfg := createTestConfigWithOllama()
	cfg.SyntheticAPIKey = "syn_test_key" // provider=both needs a second configured provider
	h := NewHandler(s, nil, nil, nil, cfg)

	type point struct {
		CapturedAt time.Time `json:"capturedAt"`
		Monthly    float64   `json:"monthly"` // provider=both
		Quotas     []struct {
			Name string `json:"name"`
		} `json:"quotas"` // provider=ollama
	}
	fetch := func(t *testing.T, provider, span string) []point {
		t.Helper()
		rec := httptest.NewRecorder()
		h.History(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/history?provider=%s&range=%s", provider, span), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
		}
		if provider == "both" {
			var body struct {
				Ollama []point `json:"ollama"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			return body.Ollama
		}
		var points []point
		if err := json.Unmarshal(rec.Body.Bytes(), &points); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return points
	}

	for _, tc := range []struct {
		span      string
		firstAt   time.Time
		firstUtil float64
	}{
		{span: "7d", firstAt: recent, firstUtil: 0.1},
		{span: "30d", firstAt: old, firstUtil: 2},
	} {
		for _, provider := range []string{"ollama", "both"} {
			t.Run(provider+"/"+tc.span, func(t *testing.T) {
				points := fetch(t, provider, tc.span)
				// 400 rows sample down to about 134 points: require a real spread,
				// not just the two ends.
				if len(points) < 50 || len(points) > 200 {
					t.Fatalf("got %d points, want 50 to 200", len(points))
				}
				head, tail := points[0], points[len(points)-1]
				if !head.CapturedAt.Equal(tc.firstAt) || !tail.CapturedAt.Equal(lastAt) {
					t.Fatalf("time range = %s to %s; want %s to %s", head.CapturedAt, tail.CapturedAt, tc.firstAt, lastAt)
				}
				for i := 1; i < len(points); i++ {
					if !points[i].CapturedAt.After(points[i-1].CapturedAt) {
						t.Fatalf("points are not in chronological order at %d", i)
					}
				}
				if provider == "both" {
					if head.Monthly != tc.firstUtil || tail.Monthly != lastUtil {
						t.Fatalf("monthly = %v to %v; want %v to %v", head.Monthly, tail.Monthly, tc.firstUtil, lastUtil)
					}
					return
				}
				for _, p := range []point{head, tail} {
					if len(p.Quotas) != 1 || p.Quotas[0].Name != "monthly" {
						t.Fatalf("quotas at %s = %+v, want one monthly quota", p.CapturedAt, p.Quotas)
					}
				}
			})
		}
	}
}
