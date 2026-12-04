package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

func TestNewOllamaAgent_Basic(t *testing.T) {
	a := NewOllamaAgent(nil, nil, nil, nil, 60*time.Second, nil, nil)
	if a == nil {
		t.Fatal("nil agent")
	}
	a.SetPollingCheck(func() bool { return true })
	a.SetNotifier(nil)
}

func TestOllamaAgent_Poll_NoClientSafe(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	tr := tracker.NewOllamaTracker(st, nil)
	ag := NewOllamaAgent(nil, st, tr, nil, time.Second, nil, NewSessionManager(st, "ollama", 60*time.Second, nil))
	ag.poll(context.Background())
}

func TestOllamaAgent_Poll_FetchErrorNoInsert(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		OllamaAPIKey: "test-key",
	}
	client := &stubOllamaClient{err: errors.New("fetch failed")}
	tr := tracker.NewOllamaTracker(st, nil)
	ag := NewOllamaAgent(client, st, tr, cfg, time.Second, slog.Default(), NewSessionManager(st, "ollama", 60*time.Second, nil))

	ag.poll(context.Background())

	latest, err := st.QueryLatestOllama()
	if err != nil {
		t.Fatalf("QueryLatestOllama: %v", err)
	}
	if latest != nil {
		t.Fatal("expected no snapshot after fetch failure")
	}
}

func TestOllamaAgent_Poll_SuccessInsertsAndTracks(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	reset := now.Add(2 * time.Hour)
	snapshot := &api.OllamaSnapshot{
		CapturedAt:  now,
		Plan:        "pro",
		AccountName: "Ollama Go",
		Quotas: []api.OllamaQuota{
			{Name: "five_hour", Utilization: 10, Format: api.OllamaQuotaFormatPercent, ResetsAt: &reset},
		},
	}

	client := &stubOllamaClient{snapshot: snapshot}
	tr := tracker.NewOllamaTracker(st, slog.Default())
	ag := NewOllamaAgent(client, st, tr, &config.Config{
		OllamaAPIKey: "test-key",
	}, time.Second, slog.Default(), NewSessionManager(st, "ollama", 60*time.Second, nil))

	ag.poll(context.Background())

	latest, err := st.QueryLatestOllama()
	if err != nil {
		t.Fatalf("QueryLatestOllama: %v", err)
	}
	if latest == nil || len(latest.Quotas) != 1 {
		t.Fatalf("expected inserted snapshot, got %+v", latest)
	}

	cycle, err := st.QueryActiveOllamaCycle("five_hour")
	if err != nil {
		t.Fatalf("QueryActiveOllamaCycle: %v", err)
	}
	if cycle == nil {
		t.Fatal("expected active cycle after tracker.Process")
	}
}

type stubOllamaClient struct {
	snapshot *api.OllamaSnapshot
	err      error
}

func (s *stubOllamaClient) FetchSnapshot(_ context.Context) (*api.OllamaSnapshot, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.snapshot, nil
}

func TestOllamaAgent_Poll_MissingConfig(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	client := api.NewOllamaClient("", nil)
	tr := tracker.NewOllamaTracker(st, nil)
	ag := NewOllamaAgent(client, st, tr, &config.Config{}, time.Second, slog.Default(), nil)

	ag.poll(context.Background())

	latest, err := st.QueryLatestOllama()
	if err != nil {
		t.Fatalf("QueryLatestOllama: %v", err)
	}
	if latest != nil {
		t.Fatal("expected no snapshot when config missing")
	}
}

func TestOllamaAgent_Poll_AuthError(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	client := &stubOllamaClient{err: api.ErrOllamaUnauthorized}
	tr := tracker.NewOllamaTracker(st, nil)
	ag := NewOllamaAgent(client, st, tr, &config.Config{
		OllamaAPIKey: "test-key",
	}, time.Second, slog.Default(), nil)

	ag.poll(context.Background())

	latest, err := st.QueryLatestOllama()
	if err != nil {
		t.Fatalf("QueryLatestOllama: %v", err)
	}
	if latest != nil {
		t.Fatal("expected no snapshot on auth error")
	}
}

var _ interface {
	FetchSnapshot(context.Context) (*api.OllamaSnapshot, error)
} = (*stubOllamaClient)(nil)

func TestOllamaAgent_Poll_FetchErrorTyped(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	client := &stubOllamaClient{err: errors.Join(api.ErrOllamaInvalidResponse, errors.New("details"))}
	tr := tracker.NewOllamaTracker(st, nil)
	ag := NewOllamaAgent(client, st, tr, &config.Config{
		OllamaAPIKey: "test-key",
	}, time.Second, slog.Default(), nil)

	ag.poll(context.Background())
}

func ollamaSnapAt(captured time.Time, used float64, resetsAt time.Time) *api.OllamaSnapshot {
	r := resetsAt
	return &api.OllamaSnapshot{
		CapturedAt:     captured,
		Plan:           "pro",
		MonthlyUsedUSD: used,
		Quotas: []api.OllamaQuota{{
			Name: "monthly", Used: used, Limit: 60, Utilization: used / 60 * 100,
			Format: api.OllamaQuotaFormatCurrency, ResetsAt: &r,
		}},
	}
}

// A settings save mutates the shared config while Ollama polls. Polling must
// not read that shared config; run under -race to check for a regression.
func TestOllamaAgent_DoesNotReadLiveConfigDuringPoll(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	shared := &config.Config{OllamaAPIKey: "k"}
	snapshot := ollamaSnapAt(time.Now().UTC(), 1.0, time.Now().UTC().Add(24*time.Hour))
	ag := NewOllamaAgent(&stubOllamaClient{snapshot: snapshot}, st, tracker.NewOllamaTracker(st, nil), shared, time.Second, slog.Default(), nil)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			shared.OllamaResetDay = i % 28
		}
	}()

	for i := 0; i < 200; i++ {
		ag.poll(context.Background())
	}
	close(stop)
	wg.Wait()
}

func assertOllamaReset(t *testing.T, name string, got, want *time.Time) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && !got.Equal(*want)) {
		t.Errorf("%s reset = %v, want %v", name, got, want)
	}
}

func TestOllamaAgent_Poll_PreservesSnapshotResets(t *testing.T) {
	monthlyReset := time.Date(2026, 10, 6, 20, 0, 0, 0, time.UTC)
	sessionReset := time.Date(2026, 9, 20, 6, 0, 0, 0, time.UTC)
	weeklyReset := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		plan   string
		config *config.Config
		quotas []api.OllamaQuota
		want   map[string]*time.Time
	}{
		{
			name: "monthly credits",
			plan: "pro",
			quotas: []api.OllamaQuota{{
				Name: "monthly", Format: api.OllamaQuotaFormatCurrency, ResetsAt: &monthlyReset,
			}},
			want: map[string]*time.Time{"monthly": &monthlyReset},
		},
		{
			name: "monthly reset unknown",
			plan: "pro",
			quotas: []api.OllamaQuota{{
				Name: "monthly", Format: api.OllamaQuotaFormatCurrency,
			}},
			want: map[string]*time.Time{"monthly": nil},
		},
		{
			name:   "monthly with configured day",
			plan:   "pro",
			config: &config.Config{OllamaResetDay: 1},
			quotas: []api.OllamaQuota{{
				Name: "monthly", Format: api.OllamaQuotaFormatCurrency, ResetsAt: &monthlyReset,
			}},
			want: map[string]*time.Time{"monthly": &monthlyReset},
		},
		{
			name: "percentage quotas",
			plan: "free",
			quotas: []api.OllamaQuota{
				{Name: "session", Format: api.OllamaQuotaFormatPercent, ResetsAt: &sessionReset},
				{Name: "weekly", Format: api.OllamaQuotaFormatPercent, ResetsAt: &weeklyReset},
			},
			want: map[string]*time.Time{"session": &sessionReset, "weekly": &weeklyReset},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.New(":memory:")
			if err != nil {
				t.Fatalf("store.New: %v", err)
			}
			defer st.Close()

			// A stale anchor from an older version must not override the API.
			const oldAnchor = "2026-09-20T00:04:00Z"
			if err := st.SetSetting("ollama_reset_anchor", oldAnchor); err != nil {
				t.Fatalf("SetSetting: %v", err)
			}
			snapshot := &api.OllamaSnapshot{
				CapturedAt: time.Date(2026, 9, 20, 0, 5, 0, 0, time.UTC),
				Plan:       tc.plan,
				Quotas:     tc.quotas,
			}
			ag := NewOllamaAgent(&stubOllamaClient{snapshot: snapshot}, st, tracker.NewOllamaTracker(st, nil), tc.config, time.Second, nil, nil)
			ag.poll(context.Background())

			latest, err := st.QueryLatestOllama()
			if err != nil {
				t.Fatalf("QueryLatestOllama: %v", err)
			}
			if latest == nil || len(latest.Quotas) != len(tc.want) {
				t.Fatalf("stored snapshot = %+v, want %d quotas", latest, len(tc.want))
			}
			for _, q := range snapshot.Quotas {
				assertOllamaReset(t, "input "+q.Name, q.ResetsAt, tc.want[q.Name])
			}
			for _, q := range latest.Quotas {
				want, ok := tc.want[q.Name]
				if !ok {
					t.Errorf("unexpected quota %q", q.Name)
					continue
				}
				assertOllamaReset(t, "stored "+q.Name, q.ResetsAt, want)
				cycle, err := st.QueryActiveOllamaCycle(q.Name)
				if err != nil || cycle == nil {
					t.Fatalf("QueryActiveOllamaCycle(%q) = %v, %v", q.Name, cycle, err)
				}
				assertOllamaReset(t, "cycle "+q.Name, cycle.ResetsAt, want)
			}
			anchor, err := st.GetSetting("ollama_reset_anchor")
			if err != nil || anchor != oldAnchor {
				t.Errorf("old anchor = %q, %v; want unchanged %q", anchor, err, oldAnchor)
			}
		})
	}
}

func TestOllamaAgent_Poll_UsageDropDoesNotInferReset(t *testing.T) {
	originalReset := time.Date(2026, 10, 6, 20, 0, 0, 0, time.UTC)
	nextReset := time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		plan   string
		quota  string
		format api.OllamaQuotaFormat
	}{
		{name: "monthly credits", plan: "pro", quota: "monthly", format: api.OllamaQuotaFormatCurrency},
		{name: "percentage quota", plan: "free", quota: "session", format: api.OllamaQuotaFormatPercent},
	}
	for _, tc := range cases {
		for _, oldAnchor := range []string{"", "2026-09-02T01:00:00Z"} {
			name := tc.name + "/without old anchor"
			if oldAnchor != "" {
				name = tc.name + "/with old anchor"
			}
			t.Run(name, func(t *testing.T) {
				st, err := store.New(":memory:")
				if err != nil {
					t.Fatalf("store.New: %v", err)
				}
				defer st.Close()
				if oldAnchor != "" {
					if err := st.SetSetting("ollama_reset_anchor", oldAnchor); err != nil {
						t.Fatalf("SetSetting: %v", err)
					}
				}

				makeSnapshot := func(at time.Time, used float64, reset time.Time) *api.OllamaSnapshot {
					snapshot := &api.OllamaSnapshot{
						CapturedAt: at, Plan: tc.plan, MonthlyUsedUSD: used,
						Quotas: []api.OllamaQuota{{
							Name: tc.quota, Format: tc.format, Used: used,
							Limit: 60, Utilization: used / 60 * 100, ResetsAt: &reset,
						}},
					}
					if tc.format == api.OllamaQuotaFormatCurrency {
						allowance, remaining, purchased := 60.0, 60-used, 0.0
						snapshot.Balance = &api.OllamaBalanceResponse{
							Included: api.OllamaIncludedBalance{
								AllowanceUSD: &allowance, BalanceUSD: &remaining,
								Period: &api.OllamaBalancePeriod{From: reset.AddDate(0, -1, 0), Until: reset},
							},
							Purchased: api.OllamaPurchasedBalance{BalanceUSD: &purchased},
						}
						raw, err := json.Marshal(struct {
							Balance *api.OllamaBalanceResponse `json:"balance"`
						}{Balance: snapshot.Balance})
						if err != nil {
							t.Fatalf("marshal balance: %v", err)
						}
						snapshot.RawJSON = string(raw)
					}
					return snapshot
				}
				client := &stubOllamaClient{}
				tr := tracker.NewOllamaTracker(st, nil)
				var resets []string
				tr.SetOnReset(func(quota string) { resets = append(resets, quota) })
				ag := NewOllamaAgent(client, st, tr, nil, time.Second, nil, nil)

				client.snapshot = makeSnapshot(time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC), 5, originalReset)
				ag.poll(context.Background())
				initialCycle, err := st.QueryActiveOllamaCycle(tc.quota)
				if err != nil || initialCycle == nil {
					t.Fatalf("initial cycle = %v, %v", initialCycle, err)
				}

				client.snapshot = makeSnapshot(time.Date(2026, 9, 20, 0, 4, 0, 0, time.UTC), 0.2, originalReset)
				ag.poll(context.Background())
				anchor, err := st.GetSetting("ollama_reset_anchor")
				if err != nil || anchor != oldAnchor {
					t.Errorf("anchor after USD drop = %q, %v; want %q", anchor, err, oldAnchor)
				}
				latest, err := st.QueryLatestOllama()
				if err != nil || latest == nil || len(latest.Quotas) != 1 {
					t.Fatalf("latest snapshot = %v, %v", latest, err)
				}
				assertOllamaReset(t, "after USD drop", latest.Quotas[0].ResetsAt, &originalReset)
				cycle, err := st.QueryActiveOllamaCycle(tc.quota)
				if err != nil || cycle == nil || cycle.ID != initialCycle.ID {
					t.Fatalf("cycle after USD drop = %v, %v; want original cycle %v", cycle, err, initialCycle)
				}
				if len(resets) != 0 {
					t.Errorf("unexpected reset notifications after USD drop: %v", resets)
				}
				history, err := st.QueryOllamaCycleHistory(tc.quota)
				if err != nil || len(history) != 0 {
					t.Errorf("cycle history after USD drop = %v, %v; want none", history, err)
				}

				// An actual change to the API reset still advances the tracker.
				client.snapshot = makeSnapshot(originalReset.Add(time.Minute), 0.4, nextReset)
				ag.poll(context.Background())
				cycle, err = st.QueryActiveOllamaCycle(tc.quota)
				if err != nil || cycle == nil || cycle.ID == initialCycle.ID {
					t.Fatalf("cycle after API reset = %v, %v", cycle, err)
				}
				assertOllamaReset(t, "new cycle", cycle.ResetsAt, &nextReset)
				history, err = st.QueryOllamaCycleHistory(tc.quota)
				if err != nil || len(history) != 1 {
					t.Errorf("cycle history after API reset = %v, %v; want one", history, err)
				}
				if len(resets) != 1 || resets[0] != tc.quota {
					t.Errorf("reset callbacks = %v, want [%s]", resets, tc.quota)
				}
			})
		}
	}
}

func TestOllamaAgent_Poll_NotifiesWithSnapshotReset(t *testing.T) {
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st.Close()

	delivered := make(chan notify.WebhookPayload, 1)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload notify.WebhookPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			delivered <- payload
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()
	if err := st.SetSetting("ollama_reset_anchor", "2026-09-20T00:04:00Z"); err != nil {
		t.Fatalf("SetSetting anchor: %v", err)
	}
	if err := st.SetSetting("webhook", fmt.Sprintf(`{"url":%q,"events":{"warning":true}}`, hook.URL)); err != nil {
		t.Fatalf("SetSetting webhook: %v", err)
	}
	if err := st.SetSetting("notifications", `{"notify_warning":true,"channels":{"webhook":true}}`); err != nil {
		t.Fatalf("SetSetting notifications: %v", err)
	}
	engine := notify.New(st, slog.Default())
	if err := engine.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if err := engine.ConfigureWebhook(); err != nil {
		t.Fatalf("ConfigureWebhook: %v", err)
	}

	reset := time.Date(2026, 10, 6, 20, 0, 0, 0, time.UTC)
	snapshot := ollamaSnapAt(time.Date(2026, 9, 20, 0, 5, 0, 0, time.UTC), 54, reset)
	ag := NewOllamaAgent(&stubOllamaClient{snapshot: snapshot}, st, tracker.NewOllamaTracker(st, nil), nil, time.Second, nil, nil)
	ag.SetNotifier(engine)
	ag.SetPollingCheck(func() bool { return false })
	ag.poll(context.Background())
	latest, err := st.QueryLatestOllama()
	if err != nil || latest != nil {
		t.Fatalf("polling disabled: snapshot = %v, %v; want none", latest, err)
	}
	select {
	case payload := <-delivered:
		t.Fatalf("polling disabled: unexpected notification %+v", payload)
	default:
	}

	ag.SetPollingCheck(func() bool { return true })
	ag.poll(context.Background())
	select {
	case payload := <-delivered:
		if payload.Provider != "ollama" || payload.QuotaKey != "monthly" || payload.Event != notify.EventWarning || payload.ResetAt != reset.Format(time.RFC3339) {
			t.Errorf("notification = %+v, want monthly warning with reset %s", payload, reset.Format(time.RFC3339))
		}
	default:
		t.Fatal("enabled poll did not send notification")
	}
}
