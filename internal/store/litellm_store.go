package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

const litellmTimeLayout = "2006-01-02T15:04:05.000000000Z"

// InsertLiteLLMSnapshot stores the typed snapshot, rather than a raw proxy
// response, so unknown fields such as hashed tokens are never retained.
func (s *Store) InsertLiteLLMSnapshot(snapshot *api.LiteLLMSnapshot) (int64, error) {
	if snapshot == nil {
		return 0, fmt.Errorf("nil litellm snapshot")
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		return 0, err
	}
	result, err := s.db.Exec(`INSERT INTO litellm_snapshots (captured_at, payload) VALUES (?, ?)`,
		snapshot.CapturedAt.UTC().Format(litellmTimeLayout), string(body))
	if err != nil {
		return 0, fmt.Errorf("insert litellm snapshot: %w", err)
	}
	return result.LastInsertId()
}

func scanLiteLLMSnapshot(scanner interface{ Scan(...interface{}) error }) (*api.LiteLLMSnapshot, error) {
	var id int64
	var payload string
	if err := scanner.Scan(&id, &payload); err != nil {
		return nil, err
	}
	var snapshot api.LiteLLMSnapshot
	if err := json.Unmarshal([]byte(payload), &snapshot); err != nil {
		return nil, fmt.Errorf("decode litellm snapshot: %w", err)
	}
	snapshot.ID = id
	return &snapshot, nil
}

// QueryLatestLiteLLM returns the newest snapshot, or nil when none exists.
func (s *Store) QueryLatestLiteLLM() (*api.LiteLLMSnapshot, error) {
	snap, err := scanLiteLLMSnapshot(s.db.QueryRow(
		`SELECT id, payload FROM litellm_snapshots ORDER BY captured_at DESC, id DESC LIMIT 1`))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return snap, err
}

// QueryLiteLLMChartRange samples the whole range, including the newest value,
// at no more than 200 snapshots, matching other provider charts.
func (s *Store) QueryLiteLLMChartRange(start, end time.Time) ([]*api.LiteLLMSnapshot, error) {
	rows, err := s.db.Query(windowChartQuery("litellm_snapshots", "id, payload"),
		start.UTC().Format(litellmTimeLayout), end.UTC().Format(litellmTimeLayout))
	if err != nil {
		return nil, fmt.Errorf("query litellm history: %w", err)
	}
	defer rows.Close()
	snapshots := make([]*api.LiteLLMSnapshot, 0)
	for rows.Next() {
		snap, err := scanLiteLLMSnapshot(rows)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, snap)
	}
	return snapshots, rows.Err()
}
