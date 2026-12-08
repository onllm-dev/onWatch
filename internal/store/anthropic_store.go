package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

// AnthropicResetCycle represents an Anthropic quota reset cycle
type AnthropicResetCycle struct {
	ID              int64
	QuotaName       string
	CycleStart      time.Time
	CycleEnd        *time.Time
	ResetsAt        *time.Time
	PeakUtilization float64
	TotalDelta      float64
}

// InsertAnthropicSnapshot inserts an Anthropic snapshot with its quota values
// under snapshot.AccountID (0 means the System default account).
func (s *Store) InsertAnthropicSnapshot(snapshot *api.AnthropicSnapshot) (int64, error) {
	accountID := s.anthropicAccount(snapshot.AccountID)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		`INSERT INTO anthropic_snapshots (captured_at, raw_json, quota_count, account_id) VALUES (?, ?, ?, ?)`,
		snapshot.CapturedAt.Format(time.RFC3339Nano),
		snapshot.RawJSON,
		len(snapshot.Quotas),
		accountID,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to insert anthropic snapshot: %w", err)
	}

	snapshotID, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get snapshot ID: %w", err)
	}

	for _, q := range snapshot.Quotas {
		var resetsAt interface{}
		if q.ResetsAt != nil {
			resetsAt = q.ResetsAt.Format(time.RFC3339Nano)
		}
		_, err := tx.Exec(
			`INSERT INTO anthropic_quota_values (snapshot_id, quota_name, utilization, resets_at) VALUES (?, ?, ?, ?)`,
			snapshotID, q.Name, q.Utilization, resetsAt,
		)
		if err != nil {
			return 0, fmt.Errorf("failed to insert quota value %s: %w", q.Name, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("failed to commit: %w", err)
	}

	return snapshotID, nil
}

// QueryLatestAnthropic returns the System default account's most recent
// snapshot with quotas.
func (s *Store) QueryLatestAnthropic() (*api.AnthropicSnapshot, error) {
	return s.QueryLatestAnthropicForAccount(s.anthropicDefaultAccountID.Load())
}

// QueryLatestAnthropicForAccount returns an account's most recent snapshot.
func (s *Store) QueryLatestAnthropicForAccount(accountID int64) (*api.AnthropicSnapshot, error) {
	accountID = s.anthropicAccount(accountID)
	snapshot := api.AnthropicSnapshot{AccountID: accountID}
	var capturedAt string

	err := s.db.QueryRow(
		`SELECT id, captured_at, quota_count FROM anthropic_snapshots
		WHERE account_id = ?
		ORDER BY captured_at DESC, id DESC LIMIT 1`, accountID,
	).Scan(&snapshot.ID, &capturedAt, new(int))

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query latest anthropic: %w", err)
	}

	snapshot.CapturedAt, _ = time.Parse(time.RFC3339Nano, capturedAt)
	return s.loadAnthropicSnapshotQuotas(&snapshot)
}

// QueryLatestAnthropicAPIForAccount returns an account's newest usage-API
// snapshot (never a statusline sample) captured at or after since, or nil.
func (s *Store) QueryLatestAnthropicAPIForAccount(accountID int64, since time.Time) (*api.AnthropicSnapshot, error) {
	accountID = s.anthropicAccount(accountID)
	snapshot := api.AnthropicSnapshot{AccountID: accountID}
	var capturedAt string
	err := s.db.QueryRow(
		`SELECT id, captured_at FROM anthropic_snapshots
		WHERE account_id = ? AND captured_at >= ? AND instr(raw_json, '`+anthropicStatuslineMarker+`') = 0
		ORDER BY captured_at DESC, id DESC LIMIT 1`, accountID, since.UTC().Format(time.RFC3339Nano),
	).Scan(&snapshot.ID, &capturedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query latest anthropic api snapshot: %w", err)
	}
	snapshot.CapturedAt, _ = time.Parse(time.RFC3339Nano, capturedAt)
	return s.loadAnthropicSnapshotQuotas(&snapshot)
}

// loadAnthropicSnapshotQuotas attaches a snapshot's known quota values.
func (s *Store) loadAnthropicSnapshotQuotas(snapshot *api.AnthropicSnapshot) (*api.AnthropicSnapshot, error) {
	rows, err := s.db.Query(
		`SELECT quota_name, utilization, resets_at FROM anthropic_quota_values WHERE snapshot_id = ? ORDER BY quota_name`,
		snapshot.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query quota values: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var q api.AnthropicQuota
		var resetsAt sql.NullString
		if err := rows.Scan(&q.Name, &q.Utilization, &resetsAt); err != nil {
			return nil, fmt.Errorf("failed to scan quota value: %w", err)
		}
		// Hide historical rows for experimental/unknown quota keys (pre-whitelist data).
		if !api.IsKnownAnthropicQuota(q.Name) {
			continue
		}
		if resetsAt.Valid && resetsAt.String != "" {
			t, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
			q.ResetsAt = &t
		}
		snapshot.Quotas = append(snapshot.Quotas, q)
	}

	return snapshot, rows.Err()
}

// QueryAnthropicRange returns the System default account's snapshots within
// a time range with optional limit.
func (s *Store) QueryAnthropicRange(start, end time.Time, limit ...int) ([]*api.AnthropicSnapshot, error) {
	return s.QueryAnthropicRangeForAccount(s.anthropicDefaultAccountID.Load(), start, end, limit...)
}

// QueryAnthropicRangeForAccount returns an account's snapshots within a time
// range with optional limit.
func (s *Store) QueryAnthropicRangeForAccount(accountID int64, start, end time.Time, limit ...int) ([]*api.AnthropicSnapshot, error) {
	accountID = s.anthropicAccount(accountID)
	query := `SELECT id, captured_at, quota_count FROM anthropic_snapshots
		WHERE account_id = ? AND captured_at BETWEEN ? AND ? ORDER BY captured_at ASC, id ASC`
	args := []interface{}{accountID, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)}
	if len(limit) > 0 && limit[0] > 0 {
		query = `SELECT id, captured_at, quota_count
			FROM (
				SELECT id, captured_at, quota_count
				FROM anthropic_snapshots
				WHERE account_id = ? AND captured_at BETWEEN ? AND ?
				ORDER BY captured_at DESC, id DESC
				LIMIT ?
			) recent
			ORDER BY captured_at ASC, id ASC`
		args = append(args, limit[0])
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query anthropic range: %w", err)
	}
	snapshots, err := scanAnthropicSnapshotRows(rows, accountID)
	if err != nil {
		return nil, err
	}
	if err := s.attachAnthropicQuotas(snapshots); err != nil {
		return nil, err
	}
	return snapshots, nil
}

// QueryAnthropicRangeSampled returns at most about 200 snapshots spread evenly
// across the range (first and last always kept), with their quota values.
// Chart callers downsample anyway; sampling in SQL avoids loading every poll
// of a 30-day range into memory.
func (s *Store) QueryAnthropicRangeSampled(start, end time.Time) ([]*api.AnthropicSnapshot, error) {
	return s.QueryAnthropicRangeSampledForAccount(s.anthropicDefaultAccountID.Load(), start, end)
}

// QueryAnthropicRangeSampledForAccount is QueryAnthropicRangeSampled for one account.
func (s *Store) QueryAnthropicRangeSampledForAccount(accountID int64, start, end time.Time) ([]*api.AnthropicSnapshot, error) {
	accountID = s.anthropicAccount(accountID)
	rows, err := s.db.Query(
		windowChartQueryWhere("anthropic_snapshots", "id, captured_at, quota_count", "account_id = ?"),
		start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), accountID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query sampled anthropic range: %w", err)
	}
	snapshots, err := scanAnthropicSnapshotRows(rows, accountID)
	if err != nil {
		return nil, err
	}
	if err := s.attachAnthropicQuotas(snapshots); err != nil {
		return nil, err
	}
	return snapshots, nil
}

func scanAnthropicSnapshotRows(rows *sql.Rows, accountID int64) ([]*api.AnthropicSnapshot, error) {
	defer rows.Close()
	var snapshots []*api.AnthropicSnapshot
	for rows.Next() {
		snap := api.AnthropicSnapshot{AccountID: accountID}
		var capturedAt string
		if err := rows.Scan(&snap.ID, &capturedAt, new(int)); err != nil {
			return nil, fmt.Errorf("failed to scan anthropic snapshot: %w", err)
		}
		snap.CapturedAt, _ = time.Parse(time.RFC3339Nano, capturedAt)
		snapshots = append(snapshots, &snap)
	}
	return snapshots, rows.Err()
}

// attachAnthropicQuotas loads quota values for the snapshots in batches of
// IN-list queries instead of one query per snapshot.
func (s *Store) attachAnthropicQuotas(snapshots []*api.AnthropicSnapshot) error {
	if len(snapshots) == 0 {
		return nil
	}
	ids := make([]int64, len(snapshots))
	for i, snap := range snapshots {
		ids[i] = snap.ID
	}
	bySnapshot, err := loadSnapshotValuesBatched(s, ids,
		"anthropic_quota_values", "quota_name, utilization, resets_at", "quota_name",
		func(rows *sql.Rows) (int64, api.AnthropicQuota, error) {
			var snapshotID int64
			var q api.AnthropicQuota
			var resetsAt sql.NullString
			if err := rows.Scan(&snapshotID, &q.Name, &q.Utilization, &resetsAt); err != nil {
				return 0, q, err
			}
			if resetsAt.Valid && resetsAt.String != "" {
				t, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
				q.ResetsAt = &t
			}
			return snapshotID, q, nil
		})
	if err != nil {
		return fmt.Errorf("failed to query anthropic quota values: %w", err)
	}
	for _, snap := range snapshots {
		// Hide historical rows for experimental/unknown quota keys.
		for _, q := range bySnapshot[snap.ID] {
			if api.IsKnownAnthropicQuota(q.Name) {
				snap.Quotas = append(snap.Quotas, q)
			}
		}
	}
	return nil
}

// QueryAnthropicRangeStats returns the poll count and the first and last
// capture times in a range without loading any snapshot rows.
func (s *Store) QueryAnthropicRangeStats(start, end time.Time) (count int, first, last time.Time, err error) {
	return s.QueryAnthropicRangeStatsForAccount(s.anthropicDefaultAccountID.Load(), start, end)
}

// QueryAnthropicRangeStatsForAccount is QueryAnthropicRangeStats for one account.
func (s *Store) QueryAnthropicRangeStatsForAccount(accountID int64, start, end time.Time) (count int, first, last time.Time, err error) {
	var firstRaw, lastRaw sql.NullString
	err = s.db.QueryRow(
		`SELECT COUNT(*), MIN(captured_at), MAX(captured_at) FROM anthropic_snapshots WHERE account_id = ? AND captured_at BETWEEN ? AND ?`,
		s.anthropicAccount(accountID), start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano),
	).Scan(&count, &firstRaw, &lastRaw)
	if err != nil {
		return 0, time.Time{}, time.Time{}, fmt.Errorf("failed to query anthropic range stats: %w", err)
	}
	if firstRaw.Valid {
		first, _ = time.Parse(time.RFC3339Nano, firstRaw.String)
	}
	if lastRaw.Valid {
		last, _ = time.Parse(time.RFC3339Nano, lastRaw.String)
	}
	return count, first, last, nil
}

// CreateAnthropicCycle creates a new Anthropic reset cycle.
func (s *Store) CreateAnthropicCycle(quotaName string, cycleStart time.Time, resetsAt *time.Time) (int64, error) {
	return s.CreateAnthropicCycleForAccount(s.anthropicDefaultAccountID.Load(), quotaName, cycleStart, resetsAt)
}

// CreateAnthropicCycleForAccount creates a reset cycle for one account.
func (s *Store) CreateAnthropicCycleForAccount(accountID int64, quotaName string, cycleStart time.Time, resetsAt *time.Time) (int64, error) {
	var resetsAtVal interface{}
	if resetsAt != nil {
		resetsAtVal = resetsAt.Format(time.RFC3339Nano)
	}

	result, err := s.db.Exec(
		`INSERT INTO anthropic_reset_cycles (quota_name, cycle_start, resets_at, account_id) VALUES (?, ?, ?, ?)`,
		quotaName, cycleStart.Format(time.RFC3339Nano), resetsAtVal, s.anthropicAccount(accountID),
	)
	if err != nil {
		return 0, fmt.Errorf("failed to create anthropic cycle: %w", err)
	}

	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get cycle ID: %w", err)
	}
	return id, nil
}

// CloseAnthropicCycle closes an Anthropic reset cycle with final stats.
func (s *Store) CloseAnthropicCycle(quotaName string, cycleEnd time.Time, peak, delta float64) error {
	return s.CloseAnthropicCycleForAccount(s.anthropicDefaultAccountID.Load(), quotaName, cycleEnd, peak, delta)
}

// CloseAnthropicCycleForAccount closes one account's active cycle.
func (s *Store) CloseAnthropicCycleForAccount(accountID int64, quotaName string, cycleEnd time.Time, peak, delta float64) error {
	_, err := s.db.Exec(
		`UPDATE anthropic_reset_cycles SET cycle_end = ?, peak_utilization = ?, total_delta = ?
		WHERE account_id = ? AND quota_name = ? AND cycle_end IS NULL`,
		cycleEnd.Format(time.RFC3339Nano), peak, delta, s.anthropicAccount(accountID), quotaName,
	)
	if err != nil {
		return fmt.Errorf("failed to close anthropic cycle: %w", err)
	}
	return nil
}

// UpdateAnthropicCycle updates the peak and delta for an active Anthropic cycle.
func (s *Store) UpdateAnthropicCycle(quotaName string, peak, delta float64) error {
	return s.UpdateAnthropicCycleForAccount(s.anthropicDefaultAccountID.Load(), quotaName, peak, delta)
}

// UpdateAnthropicCycleForAccount updates one account's active cycle.
func (s *Store) UpdateAnthropicCycleForAccount(accountID int64, quotaName string, peak, delta float64) error {
	_, err := s.db.Exec(
		`UPDATE anthropic_reset_cycles SET peak_utilization = ?, total_delta = ?
		WHERE account_id = ? AND quota_name = ? AND cycle_end IS NULL`,
		peak, delta, s.anthropicAccount(accountID), quotaName,
	)
	if err != nil {
		return fmt.Errorf("failed to update anthropic cycle: %w", err)
	}
	return nil
}

// QueryActiveAnthropicCycle returns the active cycle for an Anthropic quota.
func (s *Store) QueryActiveAnthropicCycle(quotaName string) (*AnthropicResetCycle, error) {
	return s.QueryActiveAnthropicCycleForAccount(s.anthropicDefaultAccountID.Load(), quotaName)
}

// QueryActiveAnthropicCycleForAccount returns one account's active cycle.
func (s *Store) QueryActiveAnthropicCycleForAccount(accountID int64, quotaName string) (*AnthropicResetCycle, error) {
	var cycle AnthropicResetCycle
	var cycleStart string
	var cycleEnd, resetsAt sql.NullString

	err := s.db.QueryRow(
		`SELECT id, quota_name, cycle_start, cycle_end, resets_at, peak_utilization, total_delta
		FROM anthropic_reset_cycles WHERE account_id = ? AND quota_name = ? AND cycle_end IS NULL`,
		s.anthropicAccount(accountID), quotaName,
	).Scan(
		&cycle.ID, &cycle.QuotaName, &cycleStart, &cycleEnd, &resetsAt,
		&cycle.PeakUtilization, &cycle.TotalDelta,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query active anthropic cycle: %w", err)
	}

	cycle.CycleStart, _ = time.Parse(time.RFC3339Nano, cycleStart)
	if cycleEnd.Valid {
		t, _ := time.Parse(time.RFC3339Nano, cycleEnd.String)
		cycle.CycleEnd = &t
	}
	if resetsAt.Valid {
		t, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
		cycle.ResetsAt = &t
	}

	return &cycle, nil
}

// QueryAnthropicCycleHistory returns completed cycles for an Anthropic quota with optional limit.
func (s *Store) QueryAnthropicCycleHistory(quotaName string, limit ...int) ([]*AnthropicResetCycle, error) {
	return s.QueryAnthropicCycleHistoryForAccount(s.anthropicDefaultAccountID.Load(), quotaName, limit...)
}

// QueryAnthropicCycleHistoryForAccount returns one account's completed cycles.
func (s *Store) QueryAnthropicCycleHistoryForAccount(accountID int64, quotaName string, limit ...int) ([]*AnthropicResetCycle, error) {
	query := `SELECT id, quota_name, cycle_start, cycle_end, resets_at, peak_utilization, total_delta
		FROM anthropic_reset_cycles WHERE account_id = ? AND quota_name = ? AND cycle_end IS NOT NULL
		ORDER BY cycle_start DESC, id DESC`
	args := []interface{}{s.anthropicAccount(accountID), quotaName}
	if len(limit) > 0 && limit[0] > 0 {
		query += ` LIMIT ?`
		args = append(args, limit[0])
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query anthropic cycles: %w", err)
	}
	defer rows.Close()

	var cycles []*AnthropicResetCycle
	for rows.Next() {
		var cycle AnthropicResetCycle
		var cycleStart, cycleEnd string
		var resetsAt sql.NullString

		if err := rows.Scan(&cycle.ID, &cycle.QuotaName, &cycleStart, &cycleEnd, &resetsAt,
			&cycle.PeakUtilization, &cycle.TotalDelta); err != nil {
			return nil, fmt.Errorf("failed to scan anthropic cycle: %w", err)
		}

		cycle.CycleStart, _ = time.Parse(time.RFC3339Nano, cycleStart)
		t, _ := time.Parse(time.RFC3339Nano, cycleEnd)
		cycle.CycleEnd = &t
		if resetsAt.Valid {
			rt, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
			cycle.ResetsAt = &rt
		}

		cycles = append(cycles, &cycle)
	}

	return cycles, rows.Err()
}

// QueryAnthropicCyclesSince returns completed cycles for a quota since a given time.
func (s *Store) QueryAnthropicCyclesSince(quotaName string, since time.Time) ([]*AnthropicResetCycle, error) {
	return s.QueryAnthropicCyclesSinceForAccount(s.anthropicDefaultAccountID.Load(), quotaName, since)
}

// QueryAnthropicCyclesSinceForAccount is QueryAnthropicCyclesSince for one account.
func (s *Store) QueryAnthropicCyclesSinceForAccount(accountID int64, quotaName string, since time.Time) ([]*AnthropicResetCycle, error) {
	rows, err := s.db.Query(
		`SELECT id, quota_name, cycle_start, cycle_end, resets_at, peak_utilization, total_delta
		FROM anthropic_reset_cycles WHERE account_id = ? AND quota_name = ? AND cycle_end IS NOT NULL AND cycle_start >= ?
		ORDER BY cycle_start DESC, id DESC`,
		s.anthropicAccount(accountID), quotaName, since.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query anthropic cycles since: %w", err)
	}
	defer rows.Close()

	var cycles []*AnthropicResetCycle
	for rows.Next() {
		var cycle AnthropicResetCycle
		var cycleStart, cycleEnd string
		var resetsAt sql.NullString

		if err := rows.Scan(&cycle.ID, &cycle.QuotaName, &cycleStart, &cycleEnd, &resetsAt,
			&cycle.PeakUtilization, &cycle.TotalDelta); err != nil {
			return nil, fmt.Errorf("failed to scan anthropic cycle: %w", err)
		}

		cycle.CycleStart, _ = time.Parse(time.RFC3339Nano, cycleStart)
		t, _ := time.Parse(time.RFC3339Nano, cycleEnd)
		cycle.CycleEnd = &t
		if resetsAt.Valid {
			rt, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
			cycle.ResetsAt = &rt
		}

		cycles = append(cycles, &cycle)
	}

	return cycles, rows.Err()
}

// UtilizationPoint is a lightweight time+utilization pair for rate computation.
type UtilizationPoint struct {
	CapturedAt  time.Time
	Utilization float64
}

// QueryAnthropicUtilizationSeries returns per-quota utilization points since a given time.
// This is lighter than QueryAnthropicRange as it avoids loading all quotas per snapshot.
func (s *Store) QueryAnthropicUtilizationSeries(quotaName string, since time.Time) ([]UtilizationPoint, error) {
	return s.QueryAnthropicUtilizationSeriesForAccount(s.anthropicDefaultAccountID.Load(), quotaName, since)
}

// QueryAnthropicUtilizationSeriesForAccount is QueryAnthropicUtilizationSeries for one account.
func (s *Store) QueryAnthropicUtilizationSeriesForAccount(accountID int64, quotaName string, since time.Time) ([]UtilizationPoint, error) {
	rows, err := s.db.Query(
		`SELECT s.captured_at, qv.utilization
		FROM anthropic_quota_values qv
		JOIN anthropic_snapshots s ON s.id = qv.snapshot_id
		WHERE qv.quota_name = ? AND s.account_id = ? AND s.captured_at >= ?
		ORDER BY s.captured_at ASC, s.id ASC`,
		quotaName, s.anthropicAccount(accountID), since.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query utilization series: %w", err)
	}
	defer rows.Close()

	var points []UtilizationPoint
	for rows.Next() {
		var capturedAt string
		var util float64
		if err := rows.Scan(&capturedAt, &util); err != nil {
			return nil, fmt.Errorf("failed to scan utilization point: %w", err)
		}
		t, _ := time.Parse(time.RFC3339Nano, capturedAt)
		points = append(points, UtilizationPoint{CapturedAt: t, Utilization: util})
	}

	return points, rows.Err()
}

// QueryAnthropicCycleOverview returns Anthropic cycles for a given quota
// with cross-quota snapshot data at the peak moment of each cycle.
// Includes the currently active cycle (if any) at the top.
func (s *Store) QueryAnthropicCycleOverview(groupBy string, limit int) ([]CycleOverviewRow, error) {
	return s.QueryAnthropicCycleOverviewForAccount(s.anthropicDefaultAccountID.Load(), groupBy, limit)
}

// QueryAnthropicCycleOverviewForAccount is QueryAnthropicCycleOverview for one account.
func (s *Store) QueryAnthropicCycleOverviewForAccount(accountID int64, groupBy string, limit int) ([]CycleOverviewRow, error) {
	accountID = s.anthropicAccount(accountID)
	if limit <= 0 {
		limit = 50
	}

	// Get active cycle first (if any)
	var cycles []*AnthropicResetCycle
	activeCycle, err := s.QueryActiveAnthropicCycleForAccount(accountID, groupBy)
	if err != nil {
		return nil, fmt.Errorf("store.QueryAnthropicCycleOverview: active: %w", err)
	}
	if activeCycle != nil {
		cycles = append(cycles, activeCycle)
		limit-- // Reduce limit for completed cycles
	}

	// Get completed cycles
	completedCycles, err := s.QueryAnthropicCycleHistoryForAccount(accountID, groupBy, limit)
	if err != nil {
		return nil, fmt.Errorf("store.QueryAnthropicCycleOverview: %w", err)
	}
	cycles = append(cycles, completedCycles...)

	var overviewRows []CycleOverviewRow
	// Peak and first snapshot ids are collected first so their quota values
	// load in batches rather than two queries per cycle.
	peakIDs := make([]int64, 0, len(cycles))
	firstIDs := make([]int64, 0, len(cycles))
	peakIDByRow := make(map[int]int64, len(cycles))
	firstIDByRow := make(map[int]int64, len(cycles))
	for _, c := range cycles {
		row := CycleOverviewRow{
			CycleID:    c.ID,
			QuotaType:  c.QuotaName,
			CycleStart: c.CycleStart,
			CycleEnd:   c.CycleEnd, // nil for active cycles
			PeakValue:  c.PeakUtilization,
			TotalDelta: c.TotalDelta,
		}
		rowIndex := len(overviewRows)

		// Determine the end boundary for the snapshot query
		// For active cycles (no cycle_end), use current time
		// For completed cycles, use cycle_end (exclusive, as it's the first snapshot of NEW cycle)
		var endBoundary time.Time
		if c.CycleEnd != nil {
			endBoundary = *c.CycleEnd
		} else {
			endBoundary = time.Now().Add(time.Minute) // Include current snapshots
		}

		// Find the snapshot where the primary quota peaked within this cycle
		var snapshotID int64
		var capturedAt string
		err := s.db.QueryRow(
			`SELECT s.id, s.captured_at FROM anthropic_snapshots s
			JOIN anthropic_quota_values qv ON qv.snapshot_id = s.id
			WHERE qv.quota_name = ? AND s.account_id = ? AND s.captured_at >= ? AND s.captured_at < ?
			ORDER BY qv.utilization DESC, s.captured_at ASC, s.id ASC LIMIT 1`,
			groupBy, accountID,
			c.CycleStart.Format(time.RFC3339Nano),
			endBoundary.Format(time.RFC3339Nano),
		).Scan(&snapshotID, &capturedAt)

		if err == sql.ErrNoRows {
			overviewRows = append(overviewRows, row)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("store.QueryAnthropicCycleOverview: peak snapshot: %w", err)
		}

		row.PeakTime, _ = time.Parse(time.RFC3339Nano, capturedAt)
		overviewRows = append(overviewRows, row)
		peakIDs = append(peakIDs, snapshotID)
		peakIDByRow[rowIndex] = snapshotID

		// Get start values from first snapshot of cycle (for delta calculation)
		var firstSnapshotID int64
		err = s.db.QueryRow(
			`SELECT id FROM anthropic_snapshots
			WHERE account_id = ? AND captured_at >= ? AND captured_at < ?
			ORDER BY captured_at ASC, id ASC LIMIT 1`,
			accountID, c.CycleStart.Format(time.RFC3339Nano),
			endBoundary.Format(time.RFC3339Nano),
		).Scan(&firstSnapshotID)
		if err == nil {
			firstIDs = append(firstIDs, firstSnapshotID)
			firstIDByRow[rowIndex] = firstSnapshotID
		}
	}

	peakValues, err := loadQuotaUtilization(s, peakIDs, "anthropic_quota_values")
	if err != nil {
		return nil, fmt.Errorf("store.QueryAnthropicCycleOverview: quota values: %w", err)
	}
	startValuesBySnapshot, err := loadQuotaUtilization(s, firstIDs, "anthropic_quota_values")
	if err != nil {
		return nil, fmt.Errorf("store.QueryAnthropicCycleOverview: start values: %w", err)
	}

	for rowIndex, snapshotID := range peakIDByRow {
		startValues := startValuesBySnapshot[firstIDByRow[rowIndex]]
		values := peakValues[snapshotID]
		for _, name := range sortedUtilizationNames(values) {
			// Hide experimental/unknown quota keys from cross-quota history.
			if !api.IsKnownAnthropicQuota(name) {
				continue
			}
			percent := values[name]
			entry := CrossQuotaEntry{Name: name, Percent: percent}
			entry.Value = entry.Percent // utilization is already a percentage
			entry.StartPercent = startValues[name]
			entry.Delta = entry.Percent - entry.StartPercent
			overviewRows[rowIndex].CrossQuotas = append(overviewRows[rowIndex].CrossQuotas, entry)
		}
	}

	return overviewRows, nil
}

// AnthropicLatestQuota holds the most recent value for a single quota across all snapshots.
type AnthropicLatestQuota struct {
	Name        string
	Utilization float64
	ResetsAt    *time.Time
	CapturedAt  time.Time
	Source      string // "statusline" or "api"
}

// anthropicLatestPerQuotaLookback bounds the per-quota "latest" read. The
// longest Anthropic window is 7 days (seven_day and its per-model scoped
// variants), so a value older than that cannot still describe a live quota.
// The extra day covers a daemon that was offline or skipped its hybrid API
// polls, while still dropping a quota that disappeared after a plan change
// instead of ghosting it forever.
const anthropicLatestPerQuotaLookback = 8 * 24 * time.Hour

// anthropicStatuslineMarker marks a statusline snapshot's raw_json. Match it
// with instr(), not LIKE, where "_" is a single-character wildcard.
const anthropicStatuslineMarker = `"_source":"statusline"`

// anthropicLatestPerQuotaSQL picks, for each quota name, its value in the
// newest snapshot (by captured_at, then id) of one account inside the recency
// window. ?1 is the window start, ?2 the account id.
//
// It runs on every dashboard refresh, so it must not sort the window:
//   - names: a skip scan of idx_anthropic_quota_values_name_snapshot, one
//     index seek per distinct quota name.
//   - window_start: the smallest snapshot id inside the window. A name whose
//     newest row is older than that has no row in the window and is skipped
//     without a walk, so pre-whitelist names in old history cost one seek.
//     INDEXED BY keeps this a range scan of the window; without statistics
//     SQLite otherwise walks the whole table in rowid order.
//   - latest: for each remaining name, walk the captured_at index newest first
//     and stop at the first snapshot holding that quota. A quota present in
//     recent polls costs a few probes; one last seen near the edge of the
//     window walks it once. MATERIALIZED makes the walk run once per name
//     (inlined, it ran once per join), and CROSS JOIN keeps latest as the
//     outer loop (otherwise the planner scans the whole quota index).
//
// Only the final ORDER BY sorts, over one row per quota name. On 8 days of
// 1-minute polls with 10 quotas (plus a quota last seen 7 days ago and five
// pre-window names) this took about 4ms, against 600-700ms for the
// ROW_NUMBER() sort it replaces, with identical results.
const anthropicLatestPerQuotaSQL = `
		WITH RECURSIVE names(name) AS (
			SELECT MIN(quota_name) FROM anthropic_quota_values
			UNION ALL
			SELECT (SELECT MIN(quota_name) FROM anthropic_quota_values WHERE quota_name > names.name)
			FROM names WHERE names.name IS NOT NULL
		),
		window_start(id) AS (
			SELECT MIN(id) FROM anthropic_snapshots INDEXED BY idx_anthropic_snapshots_captured
			WHERE captured_at >= ?1
		),
		latest(name, snapshot_id) AS MATERIALIZED (
			SELECT names.name, (
				SELECT s.id FROM anthropic_snapshots s
				WHERE s.account_id = ?2 AND s.captured_at >= ?1
					AND EXISTS (
						SELECT 1 FROM anthropic_quota_values qv
						WHERE qv.quota_name = names.name AND qv.snapshot_id = s.id
					)
				ORDER BY s.captured_at DESC, s.id DESC
				LIMIT 1
			)
			FROM names
			WHERE names.name IS NOT NULL
				AND (SELECT MAX(qv.snapshot_id) FROM anthropic_quota_values qv WHERE qv.quota_name = names.name)
					>= (SELECT id FROM window_start)
		)
		SELECT qv.quota_name, qv.utilization, qv.resets_at, s.captured_at,
			instr(s.raw_json, '` + anthropicStatuslineMarker + `') > 0
		FROM latest l
		CROSS JOIN anthropic_quota_values qv ON qv.quota_name = l.name AND qv.snapshot_id = l.snapshot_id
		CROSS JOIN anthropic_snapshots s ON s.id = l.snapshot_id
		ORDER BY qv.quota_name`

// QueryAnthropicLatestPerQuota returns the most recent value for each distinct
// quota name within the recency window.
//
// It deliberately does not bound by snapshot count. API-only quotas
// (seven_day_sonnet, per-model scoped buckets, extra usage) arrive only on
// hybrid API polls, so a long statusline-only stretch must not push their last
// value out of the window. The window is time-based instead, and the
// (captured_at, id) order makes the pick deterministic. See
// anthropicLatestPerQuotaSQL for the query plan.
func (s *Store) QueryAnthropicLatestPerQuota() ([]AnthropicLatestQuota, error) {
	return s.QueryAnthropicLatestPerQuotaForAccount(s.anthropicDefaultAccountID.Load())
}

// QueryAnthropicLatestPerQuotaForAccount scopes QueryAnthropicLatestPerQuota
// to one account, so a quota only one plan has (Weekly Fable on Max) never
// shows on another account.
func (s *Store) QueryAnthropicLatestPerQuotaForAccount(accountID int64) ([]AnthropicLatestQuota, error) {
	cutoff := time.Now().UTC().Add(-anthropicLatestPerQuotaLookback).Format(time.RFC3339Nano)
	rows, err := s.db.Query(anthropicLatestPerQuotaSQL, cutoff, s.anthropicAccount(accountID))
	if err != nil {
		return nil, fmt.Errorf("failed to query latest per-quota: %w", err)
	}
	defer rows.Close()

	var results []AnthropicLatestQuota
	for rows.Next() {
		var name string
		var utilization float64
		var resetsAt sql.NullString
		var capturedAt string
		var isStatusline int
		if err := rows.Scan(&name, &utilization, &resetsAt, &capturedAt, &isStatusline); err != nil {
			return nil, fmt.Errorf("failed to scan latest quota: %w", err)
		}
		// Hide historical rows for experimental/unknown quota keys (pre-whitelist data).
		if !api.IsKnownAnthropicQuota(name) {
			continue
		}

		q := AnthropicLatestQuota{
			Name:        name,
			Utilization: utilization,
		}
		q.CapturedAt, _ = time.Parse(time.RFC3339Nano, capturedAt)
		if resetsAt.Valid && resetsAt.String != "" {
			t, _ := time.Parse(time.RFC3339Nano, resetsAt.String)
			q.ResetsAt = &t
		}
		if isStatusline == 1 {
			q.Source = "statusline"
		} else {
			q.Source = "api"
		}
		results = append(results, q)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return s.dropQuotasTheNewestAPIPollLacks(accountID, cutoff, results)
}

// dropQuotasTheNewestAPIPollLacks removes API-only quotas the account no
// longer has: the newest API poll did not report them and their own window
// has already ended (a plan change, or another login in ~/.claude). Only an
// API poll is evidence of absence; a statusline sample never carries these
// quotas. A quota the newest poll omits while its window still runs is kept.
func (s *Store) dropQuotasTheNewestAPIPollLacks(accountID int64, cutoff string, quotas []AnthropicLatestQuota) ([]AnthropicLatestQuota, error) {
	var newestID int64
	var newestAt string
	err := s.db.QueryRow(
		`SELECT id, captured_at FROM anthropic_snapshots
		 WHERE account_id = ? AND captured_at >= ? AND instr(raw_json, '`+anthropicStatuslineMarker+`') = 0
		 ORDER BY captured_at DESC, id DESC LIMIT 1`, s.anthropicAccount(accountID), cutoff,
	).Scan(&newestID, &newestAt)
	if errors.Is(err, sql.ErrNoRows) {
		return quotas, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the newest Anthropic API poll: %w", err)
	}
	newest, _ := time.Parse(time.RFC3339Nano, newestAt)
	rows, err := s.db.Query(`SELECT quota_name FROM anthropic_quota_values WHERE snapshot_id = ?`, newestID)
	if err != nil {
		return nil, fmt.Errorf("failed to read the newest Anthropic API poll quotas: %w", err)
	}
	reported := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("failed to scan the newest Anthropic API poll quotas: %w", err)
		}
		reported[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	kept := quotas[:0]
	for _, q := range quotas {
		gone := q.Source == "api" && !reported[q.Name] && q.CapturedAt.Before(newest) &&
			q.ResetsAt != nil && q.ResetsAt.Before(now)
		if !gone {
			kept = append(kept, q)
		}
	}
	return kept, nil
}

// LastAnthropicAPISnapshot returns when the most recent snapshot sourced from
// the OAuth usage API was captured, and whether one exists at all.
//
// The statusline bridge cannot report per-model weekly buckets, so the agent
// still needs periodic API polls to pick them up. Basing that schedule on the
// age of the stored reading rather than on an in-memory cycle counter means a
// restart neither delays the next poll by a full interval nor triggers a burst
// of them, which matters given how aggressively the usage API rate limits.
//
// The scan walks back from the newest row until it finds a non-statusline one,
// so callers should cache the result rather than asking on every poll.
func (s *Store) LastAnthropicAPISnapshot() (time.Time, bool, error) {
	return s.LastAnthropicAPISnapshotForAccount(s.anthropicDefaultAccountID.Load())
}

// LastAnthropicAPISnapshotForAccount is LastAnthropicAPISnapshot for one account.
func (s *Store) LastAnthropicAPISnapshotForAccount(accountID int64) (time.Time, bool, error) {
	var capturedAt string
	err := s.db.QueryRow(
		`SELECT captured_at FROM anthropic_snapshots
		 WHERE account_id = ? AND instr(raw_json, '`+anthropicStatuslineMarker+`') = 0
		 ORDER BY id DESC LIMIT 1`, s.anthropicAccount(accountID),
	).Scan(&capturedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("failed to query last anthropic api snapshot: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, capturedAt)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("failed to parse anthropic snapshot time %q: %w", capturedAt, err)
	}
	return t, true, nil
}

// QueryAllAnthropicQuotaNames returns all distinct quota names from Anthropic reset cycles.
func (s *Store) QueryAllAnthropicQuotaNames() ([]string, error) {
	return s.QueryAllAnthropicQuotaNamesForAccount(s.anthropicDefaultAccountID.Load())
}

// QueryAllAnthropicQuotaNamesForAccount is QueryAllAnthropicQuotaNames for one account.
func (s *Store) QueryAllAnthropicQuotaNamesForAccount(accountID int64) ([]string, error) {
	rows, err := s.db.Query(
		`SELECT DISTINCT quota_name FROM anthropic_reset_cycles WHERE account_id = ? ORDER BY quota_name`,
		s.anthropicAccount(accountID),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query anthropic quota names: %w", err)
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("failed to scan quota name: %w", err)
		}
		// Hide experimental/unknown quota keys written before the whitelist existed.
		if !api.IsKnownAnthropicQuota(name) {
			continue
		}
		names = append(names, name)
	}

	return names, rows.Err()
}

// QueryAnthropicIdleQuotasForAccount returns the quotas of an account that
// have been tracked for at least idleFor and stayed at 0% all that time:
// every reset cycle overlapping the period peaked at 0, and the earliest of
// them started before the period. It reads the small cycles table only.
func (s *Store) QueryAnthropicIdleQuotasForAccount(accountID int64, idleFor time.Duration) (map[string]bool, error) {
	return s.queryAnthropicIdleQuotasAt(accountID, time.Now().UTC(), idleFor)
}

func (s *Store) queryAnthropicIdleQuotasAt(accountID int64, now time.Time, idleFor time.Duration) (map[string]bool, error) {
	cutoff := now.UTC().Add(-idleFor)
	// Stored times are RFC3339Nano text, whose order is not chronological
	// within a second, so SQL only narrows with a day of margin and the
	// boundary is compared as time below.
	rows, err := s.db.Query(
		`SELECT quota_name, cycle_start, COALESCE(cycle_end, ''), peak_utilization
		FROM anthropic_reset_cycles
		WHERE account_id = ? AND (cycle_end IS NULL OR cycle_end >= ?)`,
		s.anthropicAccount(accountID), cutoff.Add(-24*time.Hour).Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query idle anthropic quotas: %w", err)
	}
	defer rows.Close()
	type span struct {
		first time.Time
		peak  float64
		bad   bool
	}
	spans := map[string]*span{}
	for rows.Next() {
		var name, startStr, endStr string
		var peak float64
		if err := rows.Scan(&name, &startStr, &endStr, &peak); err != nil {
			return nil, fmt.Errorf("failed to scan idle anthropic quota: %w", err)
		}
		start, err := time.Parse(time.RFC3339Nano, startStr)
		if err != nil {
			spans[name] = &span{bad: true}
			continue
		}
		if endStr != "" {
			end, err := time.Parse(time.RFC3339Nano, endStr)
			if err != nil || end.Before(cutoff) {
				continue // ended before the period
			}
		}
		sp := spans[name]
		if sp == nil {
			sp = &span{first: start}
			spans[name] = sp
		}
		if start.Before(sp.first) {
			sp.first = start
		}
		if peak > sp.peak {
			sp.peak = peak
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	idle := map[string]bool{}
	for name, sp := range spans {
		if !sp.bad && sp.peak <= 0 && !sp.first.After(cutoff) {
			idle[name] = true
		}
	}
	return idle, nil
}
