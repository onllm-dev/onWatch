package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// AnthropicAccount is one Claude login onWatch has seen.
type AnthropicAccount struct {
	ID         int64
	Name       string // "default" for the System default login, else "acct-<hash>"
	Label      string // display name from the login's oauthAccount, never an email
	ExternalID string // oauthAccount.accountUuid, or "dir:<hash>" without one
	IsDefault  bool
	LastSeenAt time.Time // newest snapshot; zero when none
}

type anthropicAccountMetadata struct {
	Label string `json:"label,omitempty"`
}

// anthropicAccountName is the stable row name for a non-default login. It is
// derived from the identity, so a renamed account keeps its row and history.
func anthropicAccountName(externalID string) string {
	sum := sha256.Sum256([]byte(externalID))
	return "acct-" + hex.EncodeToString(sum[:])[:8]
}

// EnsureAnthropicAccount returns the provider_accounts id for a Claude login.
//
// isDefault marks the login ~/.claude is signed in to: the System default,
// whose token onWatch refreshes. That row keeps one account's history only.
// When ~/.claude is signed in to another account (a /login switch), that
// account's own row becomes the System default, so two accounts are never
// merged into one history; switching back returns to the first row. A row
// without an external id yet adopts the first identity it sees.
//
// Any other login is looked up by its external id first, so two config dirs
// signed in to the same account share one row, and a login that matches an
// existing row maps to it. Nothing is ever renamed: Codex's helper renames a
// sole default row, which would make the System default account disappear.
func (s *Store) EnsureAnthropicAccount(externalID, label string, isDefault bool) (int64, error) {
	if isDefault {
		return s.ensureAnthropicDefaultLogin(externalID, label)
	}
	return s.ensureAnthropicLoginRow(externalID, label)
}

// anthropicDefaultAccountSetting persists which row is the System default.
const anthropicDefaultAccountSetting = "anthropic_default_account_id"

func (s *Store) ensureAnthropicDefaultLogin(externalID, label string) (int64, error) {
	s.anthropicDefaultMu.Lock()
	defer s.anthropicDefaultMu.Unlock()
	cur := s.anthropicDefaultAccountID.Load()
	if externalID == "" {
		if label != "" {
			return cur, s.setAnthropicAccountIdentity(cur, "", label)
		}
		return cur, nil
	}
	var curExt string
	if err := s.db.QueryRow(
		`SELECT COALESCE(external_id, '') FROM provider_accounts WHERE id = ?`, cur,
	).Scan(&curExt); err != nil {
		return 0, fmt.Errorf("store.EnsureAnthropicAccount: read default: %w", err)
	}
	if curExt == "" || curExt == externalID {
		return cur, s.setAnthropicAccountIdentity(cur, externalID, label)
	}
	id, err := s.ensureAnthropicLoginRow(externalID, label)
	if err != nil {
		return 0, err
	}
	if err := s.SetSetting(anthropicDefaultAccountSetting, strconv.FormatInt(id, 10)); err != nil {
		return 0, fmt.Errorf("store.EnsureAnthropicAccount: save default: %w", err)
	}
	s.anthropicDefaultAccountID.Store(id)
	return id, nil
}

// AnthropicAccountExternalID returns the external id (Claude account uuid,
// "dir:..." or "profile:...") recorded for an Anthropic account, "" if none.
func (s *Store) AnthropicAccountExternalID(id int64) (string, error) {
	var ext string
	err := s.db.QueryRow(
		`SELECT COALESCE(external_id, '') FROM provider_accounts WHERE id = ? AND provider = 'anthropic'`, id,
	).Scan(&ext)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("store.AnthropicAccountExternalID: %w", err)
	}
	return ext, nil
}

// ensureAnthropicLoginRow returns the row of a login, creating it if needed.
func (s *Store) ensureAnthropicLoginRow(externalID, label string) (int64, error) {
	if externalID == "" {
		return 0, errors.New("store.EnsureAnthropicAccount: empty external id")
	}

	var id int64
	err := s.db.QueryRow(
		`SELECT id FROM provider_accounts WHERE provider = 'anthropic' AND external_id = ?
		 ORDER BY (name = 'default') DESC, id ASC LIMIT 1`, externalID,
	).Scan(&id)
	if err == nil {
		return id, s.setAnthropicAccountIdentity(id, "", label)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store.EnsureAnthropicAccount: lookup: %w", err)
	}

	name := anthropicAccountName(externalID)
	meta, _ := json.Marshal(anthropicAccountMetadata{Label: label})
	if _, err := s.db.Exec(
		`INSERT OR IGNORE INTO provider_accounts (provider, name, created_at, metadata, external_id)
		 VALUES ('anthropic', ?, ?, ?, ?)`,
		name, time.Now().UTC().Format(time.RFC3339Nano), string(meta), externalID,
	); err != nil {
		return 0, fmt.Errorf("store.EnsureAnthropicAccount: insert: %w", err)
	}
	if err := s.db.QueryRow(
		`SELECT id FROM provider_accounts WHERE provider = 'anthropic' AND name = ?`, name,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("store.EnsureAnthropicAccount: resolve: %w", err)
	}
	// A row created before its external id was known (or by an older build)
	// gets the identity now.
	return id, s.setAnthropicAccountIdentity(id, externalID, label)
}

// setAnthropicAccountIdentity records the external id (when given) and the
// label (when it changed). Both writes are no-ops when nothing differs.
func (s *Store) setAnthropicAccountIdentity(id int64, externalID, label string) error {
	if externalID != "" {
		if _, err := s.db.Exec(
			`UPDATE provider_accounts SET external_id = ? WHERE id = ? AND COALESCE(external_id, '') <> ?`,
			externalID, id, externalID,
		); err != nil {
			return fmt.Errorf("store: set anthropic external id: %w", err)
		}
	}
	if label != "" {
		meta, _ := json.Marshal(anthropicAccountMetadata{Label: label})
		if _, err := s.db.Exec(
			`UPDATE provider_accounts SET metadata = ? WHERE id = ? AND COALESCE(metadata, '') <> ?`,
			string(meta), id, string(meta),
		); err != nil {
			return fmt.Errorf("store: set anthropic account label: %w", err)
		}
	}
	return nil
}

// anthropicConfigDirsSetting lists the Claude config dirs other than ~/.claude
// that onWatch has seen a session in, so their logins can be polled after a
// restart before any new statusline sample arrives. The dirs are local paths
// and never leave the machine through the API.
const anthropicConfigDirsSetting = "anthropic_config_dirs"

// maxAnthropicConfigDirs bounds the list; the oldest entry goes first.
const maxAnthropicConfigDirs = 20

// AnthropicConfigDirs returns the remembered Claude config dirs, oldest first.
func (s *Store) AnthropicConfigDirs() ([]string, error) {
	raw, err := s.GetSetting(anthropicConfigDirsSetting)
	if err != nil || raw == "" {
		return nil, err
	}
	var dirs []string
	if err := json.Unmarshal([]byte(raw), &dirs); err != nil {
		return nil, nil // a damaged list is rebuilt from new sessions
	}
	return dirs, nil
}

// RememberAnthropicConfigDir adds dir to the remembered list. It writes only
// when the dir is new.
func (s *Store) RememberAnthropicConfigDir(dir string) error {
	if dir == "" {
		return nil
	}
	dirs, err := s.AnthropicConfigDirs()
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if d == dir {
			return nil
		}
	}
	dirs = append(dirs, dir)
	if len(dirs) > maxAnthropicConfigDirs {
		dirs = dirs[len(dirs)-maxAnthropicConfigDirs:]
	}
	data, _ := json.Marshal(dirs)
	return s.SetSetting(anthropicConfigDirsSetting, string(data))
}

// QueryAnthropicAccounts lists every Claude login with its newest snapshot
// time, the System default first. Rows are kept forever; callers filter by
// LastSeenAt.
func (s *Store) QueryAnthropicAccounts() ([]AnthropicAccount, error) {
	defaultID := s.anthropicDefaultAccountID.Load()
	rows, err := s.db.Query(
		`SELECT pa.id, pa.name, COALESCE(pa.metadata, ''), COALESCE(pa.external_id, ''),
			(SELECT MAX(captured_at) FROM anthropic_snapshots WHERE account_id = pa.id)
		 FROM provider_accounts pa
		 WHERE pa.provider = 'anthropic'
		 ORDER BY (pa.id = ?) DESC, pa.id ASC`, defaultID,
	)
	if err != nil {
		return nil, fmt.Errorf("store.QueryAnthropicAccounts: %w", err)
	}
	defer rows.Close()
	var out []AnthropicAccount
	for rows.Next() {
		var a AnthropicAccount
		var metadata string
		var lastSeen sql.NullString
		if err := rows.Scan(&a.ID, &a.Name, &metadata, &a.ExternalID, &lastSeen); err != nil {
			return nil, fmt.Errorf("store.QueryAnthropicAccounts: scan: %w", err)
		}
		var meta anthropicAccountMetadata
		if metadata != "" {
			_ = json.Unmarshal([]byte(metadata), &meta)
		}
		a.Label = meta.Label
		a.IsDefault = a.ID == defaultID
		if lastSeen.Valid {
			a.LastSeenAt, _ = time.Parse(time.RFC3339Nano, lastSeen.String)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
