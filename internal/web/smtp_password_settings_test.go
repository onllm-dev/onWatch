package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/notify"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

func putSMTPSettings(t *testing.T, h *Handler, password string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"smtp": map[string]any{
		"host":         "smtp.example.com",
		"port":         587,
		"protocol":     "starttls",
		"username":     "user@example.com",
		"password":     password,
		"from_address": "alerts@example.com",
		"to":           "admin@example.com",
	}})
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	rr := httptest.NewRecorder()
	h.UpdateSettings(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("UpdateSettings: status %d: %s", rr.Code, rr.Body.String())
	}
}

func storedSMTPPassword(t *testing.T, s *store.Store) string {
	t.Helper()
	raw, err := s.GetSetting("smtp")
	if err != nil {
		t.Fatalf("GetSetting smtp: %v", err)
	}
	var v struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("unmarshal smtp: %v", err)
	}
	return v.Password
}

// TestHandler_UpdateSettings_SMTPResaveDoesNotReEncryptPassword is the
// regression test for the live "auth: 500 5.5.2 Line too long" failure.
//
// The dashboard never receives the stored password, so every Settings save
// that does not retype it sends password "". UpdateSettings then copied the
// stored value back in, and because SMTP ciphertext is bare notify.Encrypt
// output (no "enc:" prefix), the IsEncryptedValue check called it plaintext and
// encrypted it again. Each save added a layer (about 4/3 growth), and
// ConfigureSMTP removed only one, so the server got a huge AUTH PLAIN line.
func TestHandler_UpdateSettings_SMTPResaveDoesNotReEncryptPassword(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	hash, _ := HashPassword("testpass")
	sessions := NewSessionStore("admin", hash, s)
	h := NewHandler(s, nil, nil, sessions, createTestConfigWithSynthetic())
	key := DeriveEncryptionKey(sessions.passwordHash, nil)

	putSMTPSettings(t, h, "fake-smtp-pass")
	first := storedSMTPPassword(t, s)
	if got, err := notify.Decrypt(first, key); err != nil || got != "fake-smtp-pass" {
		t.Fatalf("initial save should store one layer of the password, got %q (err %v)", got, err)
	}

	// Save the settings page three more times without retyping the password.
	for i := 0; i < 3; i++ {
		putSMTPSettings(t, h, "")
	}

	after := storedSMTPPassword(t, s)
	if after != first {
		t.Fatalf("re-saving without a password must keep the stored value unchanged; grew from %d to %d bytes", len(first), len(after))
	}
	if got, err := notify.Decrypt(after, key); err != nil || got != "fake-smtp-pass" {
		t.Fatalf("stored password should still decrypt in one layer, got %q (err %v)", got, err)
	}
}

// TestHandler_UpdateSettings_SMTPNewPasswordIsEncryptedOnce verifies that a
// newly typed password replaces the stored value with a single fresh layer,
// even when it happens to look like an "enc:" marker.
func TestHandler_UpdateSettings_SMTPNewPasswordIsEncryptedOnce(t *testing.T) {
	t.Parallel()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer s.Close()

	hash, _ := HashPassword("testpass")
	sessions := NewSessionStore("admin", hash, s)
	h := NewHandler(s, nil, nil, sessions, createTestConfigWithSynthetic())
	key := DeriveEncryptionKey(sessions.passwordHash, nil)

	putSMTPSettings(t, h, "old-fake-pass")
	putSMTPSettings(t, h, "enc:new-fake-pass")

	stored := storedSMTPPassword(t, s)
	if got, err := notify.Decrypt(stored, key); err != nil || got != "enc:new-fake-pass" {
		t.Fatalf("typed password should be stored as one encrypted layer, got %q (err %v)", got, err)
	}
}
