package api

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestOllamaLive hits the real ollama.com API. It is skipped unless
// ONWATCH_OLLAMA_LIVE=1 and OLLAMA_API_KEY are set, so CI never touches the
// network here.
func TestOllamaLive(t *testing.T) {
	if os.Getenv("ONWATCH_OLLAMA_LIVE") != "1" {
		t.Skip("set ONWATCH_OLLAMA_LIVE=1 and OLLAMA_API_KEY to run")
	}
	key := os.Getenv("OLLAMA_API_KEY")
	if key == "" {
		t.Skip("OLLAMA_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	snap, err := NewOllamaClient(key, nil).FetchSnapshot(ctx)
	if err != nil {
		t.Fatal("FetchSnapshot failed")
	}
	if snap == nil || snap.Balance == nil {
		t.Fatal("FetchSnapshot did not return a balance")
	}
	quotas := make(map[string]OllamaQuotaFormat, len(snap.Quotas))
	for _, quota := range snap.Quotas {
		quotas[quota.Name] = quota.Format
	}
	switch {
	case len(snap.Quotas) == 1 && quotas[OllamaQuotaMonthly] == OllamaQuotaFormatCurrency:
	case len(snap.Quotas) == 2 && quotas[OllamaQuotaSession] == OllamaQuotaFormatPercent && quotas[OllamaQuotaWeekly] == OllamaQuotaFormatPercent:
	default:
		t.Error("unexpected quota variant")
	}
}
