package web

import (
	"context"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// TestDashboardUIPreview renders the dashboard on seeded fake data and saves
// screenshots for design review. It runs only when ONWATCH_UI_PREVIEW_DIR is
// set and needs python3 with Playwright's Chromium. The in-process server has
// no agents and HOME points at a temp dir, so nothing reaches a provider or a
// real credential; the browser blocks every non-loopback request.
//
//	ONWATCH_UI_PREVIEW_DIR=/tmp/ui go test ./internal/web -run TestDashboardUIPreview -v
//
// ONWATCH_UI_PREVIEW_PAGES picks the providers (default anthropic,codex,both)
// and ONWATCH_UI_PREVIEW_BROWSER a Chromium binary for Playwright to launch.
func TestDashboardUIPreview(t *testing.T) {
	outDir := os.Getenv("ONWATCH_UI_PREVIEW_DIR")
	if outDir == "" {
		t.Skip("set ONWATCH_UI_PREVIEW_DIR to render dashboard screenshots")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	db, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	anthropicTracker := tracker.NewAnthropicTracker(db, logger)
	codexTracker := tracker.NewCodexTracker(db, logger)
	seedPreviewAnthropic(t, db, anthropicTracker)
	seedPreviewAnthropicSecondLogin(t, db, logger)
	seedPreviewCodex(t, db, codexTracker)

	cfg := &config.Config{
		AnthropicToken:   "preview-not-a-token",
		CodexToken:       "preview-not-a-token",
		OpenRouterAPIKey: "preview-not-a-key",
		DeepSeekAPIKey:   "preview-not-a-key",
		MoonshotAPIKey:   "preview-not-a-key",
		PollInterval:     time.Minute,
	}
	h := NewHandler(db, nil, nil, nil, cfg)
	h.SetVersion("preview")
	h.SetAnthropicTracker(anthropicTracker)
	h.SetCodexTracker(codexTracker)
	hash, err := HashPassword("preview-password")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(0, h, logger, "admin", hash, "", "", "", nil)
	token, ok := srv.GetSessionStore().Authenticate("admin", "preview-password")
	if !ok {
		t.Fatal("preview session")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{Handler: srv.httpServer.Handler}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	script, err := filepath.Abs("testdata/ui_preview.py")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "python3", script, "http://"+ln.Addr().String(), token, outDir)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}

// Anthropic: seven days at ten-minute samples. The 5-hour window refills every
// five hours to a varying peak, the weekly windows climb through the week.
func seedPreviewAnthropic(t *testing.T, db *store.Store, tr *tracker.AnthropicTracker) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Add(-7 * 24 * time.Hour)
	weekStart := now.Add(-4*24*time.Hour - 7*time.Hour)
	for ts := start; !ts.After(now); ts = ts.Add(10 * time.Minute) {
		win := ts.Sub(start) / (5 * time.Hour)
		winStart := start.Add(win * 5 * time.Hour)
		fiveReset := winStart.Add(5 * time.Hour)
		progress := ts.Sub(winStart).Hours() / 5
		peak := 35 + 55*math.Abs(math.Sin(float64(win)*1.7))
		five := math.Round(peak*progress*10) / 10

		ws := weekStart
		for ws.After(ts) {
			ws = ws.Add(-7 * 24 * time.Hour)
		}
		weekReset := ws.Add(7 * 24 * time.Hour)
		weekProgress := ts.Sub(ws).Hours() / (7 * 24)
		weekly := math.Round(62*weekProgress*10) / 10
		sonnet := math.Round(28*weekProgress*10) / 10

		snap := &api.AnthropicSnapshot{CapturedAt: ts, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: five, ResetsAt: &fiveReset},
			{Name: "seven_day", Utilization: weekly, ResetsAt: &weekReset},
			{Name: "seven_day_sonnet", Utilization: sonnet, ResetsAt: &weekReset},
		}}
		if _, err := db.InsertAnthropicSnapshot(snap); err != nil {
			t.Fatal(err)
		}
		if err := tr.Process(snap); err != nil {
			t.Fatal(err)
		}
	}
}

func seedPreviewCodex(t *testing.T, db *store.Store, tr *tracker.CodexTracker) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Add(-3 * 24 * time.Hour)
	weekReset := now.Add(2*24*time.Hour + 5*time.Hour)
	for ts := start; !ts.After(now); ts = ts.Add(15 * time.Minute) {
		win := ts.Sub(start) / (5 * time.Hour)
		winStart := start.Add(win * 5 * time.Hour)
		fiveReset := winStart.Add(5 * time.Hour)
		progress := ts.Sub(winStart).Hours() / 5
		five := math.Round((20+50*math.Abs(math.Cos(float64(win))))*progress*10) / 10
		weekly := math.Round(48*ts.Sub(start).Hours()/(3*24)*10) / 10
		snap := &api.CodexSnapshot{CapturedAt: ts, AccountID: store.DefaultCodexAccountID, PlanType: "plus", Quotas: []api.CodexQuota{
			{Name: "five_hour", Utilization: five, ResetsAt: &fiveReset},
			{Name: "seven_day", Utilization: weekly, ResetsAt: &weekReset},
		}}
		if _, err := db.InsertCodexSnapshot(snap); err != nil {
			t.Fatal(err)
		}
		if err := tr.Process(snap); err != nil {
			t.Fatal(err)
		}
	}
}

// A second Claude login (an orca profile on a Max plan) with its own windows
// and the Max-only Weekly Fable quota, so the account picker has two entries.
func seedPreviewAnthropicSecondLogin(t *testing.T, db *store.Store, logger *slog.Logger) {
	t.Helper()
	if _, err := db.EnsureAnthropicAccount("preview-uuid-pro", "Ann (Pro)", true); err != nil {
		t.Fatal(err)
	}
	maxID, err := db.EnsureAnthropicAccount("preview-uuid-max", "Ann (Max 5x)", false)
	if err != nil {
		t.Fatal(err)
	}
	tr := tracker.NewAnthropicTrackerForAccount(db, logger, maxID)
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Add(-2 * 24 * time.Hour)
	weekReset := now.Add(5 * 24 * time.Hour)
	for ts := start; !ts.After(now); ts = ts.Add(10 * time.Minute) {
		win := ts.Sub(start) / (5 * time.Hour)
		winStart := start.Add(win * 5 * time.Hour)
		fiveReset := winStart.Add(5 * time.Hour)
		five := math.Round((60+35*math.Abs(math.Sin(float64(win))))*ts.Sub(winStart).Hours()/5*10) / 10
		weekly := math.Round(70*ts.Sub(start).Hours()/(7*24)*10) / 10
		// Non-default logins are recorded from the statusline only.
		snap := &api.AnthropicSnapshot{CapturedAt: ts, AccountID: maxID, RawJSON: `{"_source":"statusline"}`, Quotas: []api.AnthropicQuota{
			{Name: "five_hour", Utilization: five, ResetsAt: &fiveReset},
			{Name: "seven_day", Utilization: weekly, ResetsAt: &weekReset},
			{Name: "seven_day_scoped_fable", Utilization: weekly / 3, ResetsAt: &weekReset},
		}}
		if _, err := db.InsertAnthropicSnapshot(snap); err != nil {
			t.Fatal(err)
		}
		if err := tr.Process(snap); err != nil {
			t.Fatal(err)
		}
	}
}
