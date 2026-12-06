package tracker

import (
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

const ollamaResetDriftTolerance = 90 * time.Minute

type OllamaTracker struct {
	store      *store.Store
	logger     *slog.Logger
	lastValues map[string]float64
	onReset    func(quotaName string)
}

func (t *OllamaTracker) SetOnReset(fn func(string)) {
	t.onReset = fn
}

type OllamaSummary struct {
	QuotaName       string
	CurrentUtil     float64
	ResetsAt        *time.Time
	TimeUntilReset  time.Duration
	CurrentRate     float64
	ProjectedUtil   float64
	CompletedCycles int
	AvgPerCycle     float64
	PeakCycle       float64
	TotalTracked    float64
	TrackingSince   time.Time
}

func NewOllamaTracker(store *store.Store, logger *slog.Logger) *OllamaTracker {
	if logger == nil {
		logger = slog.Default()
	}
	return &OllamaTracker{
		store:      store,
		logger:     logger,
		lastValues: make(map[string]float64),
	}
}

// Process receives the quotas reported by one poll.
func (t *OllamaTracker) Process(snapshot *api.OllamaSnapshot) error {
	if len(snapshot.Quotas) == 0 {
		return nil
	}

	credits := slices.ContainsFunc(snapshot.Quotas, func(q api.OllamaQuota) bool {
		return q.Name == api.OllamaQuotaMonthly
	})
	names, err := t.store.QueryAllOllamaQuotaNames()
	if err != nil {
		return fmt.Errorf("ollama tracker: list quotas: %w", err)
	}
	for _, name := range names {
		// Credits and usage windows belong to different plans, so a quota of the
		// other kind is over. A window missing from one response is not.
		if (name == api.OllamaQuotaMonthly) == credits {
			continue
		}
		cycle, err := t.store.QueryActiveOllamaCycle(name)
		if err != nil {
			return fmt.Errorf("ollama tracker: %s: query active cycle: %w", name, err)
		}
		if cycle != nil {
			if err := t.store.CloseOllamaCycle(name, snapshot.CapturedAt, cycle.PeakUtilization, cycle.TotalDelta); err != nil {
				return fmt.Errorf("ollama tracker: %s: close unavailable quota: %w", name, err)
			}
		}
		delete(t.lastValues, name)
	}

	for _, quota := range snapshot.Quotas {
		if err := t.processQuota(quota, snapshot.CapturedAt, snapshot.Balance != nil); err != nil {
			return fmt.Errorf("ollama tracker: %s: %w", quota.Name, err)
		}
	}
	return nil
}

func (t *OllamaTracker) startCycle(quota api.OllamaQuota, capturedAt time.Time) error {
	if _, err := t.store.CreateOllamaCycle(quota.Name, capturedAt, quota.ResetsAt); err != nil {
		return fmt.Errorf("failed to create cycle: %w", err)
	}
	if err := t.store.UpdateOllamaCycle(quota.Name, quota.Utilization, 0); err != nil {
		return fmt.Errorf("failed to set initial peak: %w", err)
	}
	t.lastValues[quota.Name] = quota.Utilization
	return nil
}

func (t *OllamaTracker) processQuota(quota api.OllamaQuota, capturedAt time.Time, authoritative bool) error {
	cycle, err := t.store.QueryActiveOllamaCycle(quota.Name)
	if err != nil {
		return fmt.Errorf("failed to query active cycle: %w", err)
	}

	// The old /api/usage snapshots used an inferred reset and possibly an
	// inferred allowance. End that partial cycle without reporting a reset.
	// Looking at the cycle's first snapshot also works after a restart between
	// inserting the first /api/balance snapshot and processing it.
	if cycle != nil && authoritative {
		newFormat, found, err := t.store.QueryOllamaCycleOrigin(cycle)
		if err != nil {
			return fmt.Errorf("failed to query cycle origin: %w", err)
		}
		if found && !newFormat {
			if err := t.store.CloseOllamaCycle(quota.Name, capturedAt, cycle.PeakUtilization, cycle.TotalDelta); err != nil {
				return fmt.Errorf("failed to close legacy cycle: %w", err)
			}
			delete(t.lastValues, quota.Name)
			cycle = nil
		}
	}
	if cycle == nil {
		return t.startCycle(quota, capturedAt)
	}

	// A changed deadline alone is not proof of a reset: the provider can
	// correct a future deadline. Wait until the previous deadline has passed
	// and a new, later one is reported. Do not reset repeatedly on stale data.
	resetDetected := cycle.ResetsAt != nil && quota.ResetsAt != nil &&
		!capturedAt.Before(*cycle.ResetsAt) && quota.ResetsAt.After(capturedAt) &&
		quota.ResetsAt.After(cycle.ResetsAt.Add(ollamaResetDriftTolerance))
	if resetDetected {
		if err := t.store.CloseOllamaCycle(quota.Name, *cycle.ResetsAt, cycle.PeakUtilization, cycle.TotalDelta); err != nil {
			return fmt.Errorf("failed to close cycle: %w", err)
		}
		if err := t.startCycle(quota, capturedAt); err != nil {
			return err
		}
		t.logger.Info("Detected Ollama quota reset", "quota", quota.Name,
			"oldResetsAt", cycle.ResetsAt, "newResetsAt", quota.ResetsAt)
		if t.onReset != nil {
			t.onReset(quota.Name)
		}
		return nil
	}

	// Keep corrections from the source in sync without inventing a reset.
	if quota.ResetsAt != nil && (cycle.ResetsAt == nil || !quota.ResetsAt.Equal(*cycle.ResetsAt)) {
		if err := t.store.UpdateOllamaCycleReset(quota.Name, quota.ResetsAt); err != nil {
			return fmt.Errorf("failed to update reset time: %w", err)
		}
	}
	if last, ok := t.lastValues[quota.Name]; ok && quota.Utilization > last {
		cycle.TotalDelta += quota.Utilization - last
	}
	if quota.Utilization > cycle.PeakUtilization {
		cycle.PeakUtilization = quota.Utilization
	}
	if err := t.store.UpdateOllamaCycle(quota.Name, cycle.PeakUtilization, cycle.TotalDelta); err != nil {
		return fmt.Errorf("failed to update cycle: %w", err)
	}
	t.lastValues[quota.Name] = quota.Utilization
	return nil
}

func (t *OllamaTracker) UsageSummary(quotaName string) (*OllamaSummary, error) {
	activeCycle, err := t.store.QueryActiveOllamaCycle(quotaName)
	if err != nil {
		return nil, fmt.Errorf("failed to query active cycle: %w", err)
	}

	history, err := t.store.QueryOllamaCycleHistory(quotaName)
	if err != nil {
		return nil, fmt.Errorf("failed to query cycle history: %w", err)
	}

	summary := &OllamaSummary{
		QuotaName:       quotaName,
		CompletedCycles: len(history),
	}

	if len(history) > 0 {
		var totalDelta float64
		summary.TrackingSince = history[len(history)-1].CycleStart

		for _, cycle := range history {
			totalDelta += cycle.TotalDelta
			if cycle.PeakUtilization > summary.PeakCycle {
				summary.PeakCycle = cycle.PeakUtilization
			}
		}
		summary.AvgPerCycle = totalDelta / float64(len(history))
		summary.TotalTracked = totalDelta
	}

	if activeCycle != nil {
		summary.TotalTracked += activeCycle.TotalDelta
		if activeCycle.PeakUtilization > summary.PeakCycle {
			summary.PeakCycle = activeCycle.PeakUtilization
		}
		if activeCycle.ResetsAt != nil {
			summary.ResetsAt = activeCycle.ResetsAt
			summary.TimeUntilReset = time.Until(*activeCycle.ResetsAt)
		}

		latest, err := t.store.QueryLatestOllama()
		if err != nil {
			return nil, fmt.Errorf("failed to query latest: %w", err)
		}

		if latest != nil {
			for _, q := range latest.Quotas {
				if q.Name == quotaName {
					summary.CurrentUtil = q.Utilization
					if summary.ResetsAt == nil && q.ResetsAt != nil {
						summary.ResetsAt = q.ResetsAt
						summary.TimeUntilReset = time.Until(*q.ResetsAt)
					}
					break
				}
			}

			elapsed := time.Since(activeCycle.CycleStart)
			if elapsed.Minutes() >= 30 && activeCycle.TotalDelta > 0 {
				summary.CurrentRate = activeCycle.TotalDelta / elapsed.Hours()
				if summary.ResetsAt != nil {
					hoursLeft := time.Until(*summary.ResetsAt).Hours()
					if hoursLeft > 0 {
						projected := summary.CurrentUtil + (summary.CurrentRate * hoursLeft)
						if projected > 100 {
							projected = 100
						}
						summary.ProjectedUtil = projected
					}
				}
			}
		}
	}

	return summary, nil
}
