package notify

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
)

// nestSMTPPassword encrypts plaintext layers times with key, the way each
// dashboard re-save used to wrap the stored SMTP password once more.
func nestSMTPPassword(t *testing.T, plaintext, key string, layers int) string {
	t.Helper()
	v := plaintext
	for i := 0; i < layers; i++ {
		var err error
		if v, err = Encrypt(v, key); err != nil {
			t.Fatalf("Encrypt layer %d: %v", i+1, err)
		}
	}
	return v
}

// lineLimitSMTPServer is a local fake SMTP server that, like the user's real
// one, rejects any command line over the RFC 5321 limit of 512 bytes with
// "500 5.5.2 Line too long". It records the decoded AUTH PLAIN password.
type lineLimitSMTPServer struct {
	mu       sync.Mutex
	authPass string
	authSeen bool
	tooLong  bool
}

func (s *lineLimitSMTPServer) handle(conn net.Conn) {
	defer conn.Close()
	fmt.Fprintf(conn, "220 fake.smtp.test ESMTP\r\n")
	r := bufio.NewReaderSize(conn, 1<<20)
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if inData {
			if line == "." {
				inData = false
				fmt.Fprintf(conn, "250 OK\r\n")
			}
			continue
		}
		if len(line) > 512 {
			s.mu.Lock()
			s.tooLong = true
			s.mu.Unlock()
			fmt.Fprintf(conn, "500 5.5.2 Line too long\r\n")
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			fmt.Fprintf(conn, "500 Empty\r\n")
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "EHLO", "HELO":
			fmt.Fprintf(conn, "250-fake.smtp.test\r\n250 AUTH PLAIN\r\n")
		case "AUTH":
			if len(fields) == 3 {
				if raw, err := base64.StdEncoding.DecodeString(fields[2]); err == nil {
					parts := strings.SplitN(string(raw), "\x00", 3)
					s.mu.Lock()
					s.authSeen = true
					if len(parts) == 3 {
						s.authPass = parts[2]
					}
					s.mu.Unlock()
				}
			}
			fmt.Fprintf(conn, "235 OK\r\n")
		case "MAIL", "RCPT":
			fmt.Fprintf(conn, "250 OK\r\n")
		case "DATA":
			inData = true
			fmt.Fprintf(conn, "354 Go ahead\r\n")
		case "QUIT":
			fmt.Fprintf(conn, "221 Bye\r\n")
			return
		default:
			fmt.Fprintf(conn, "500 Unknown\r\n")
		}
	}
}

func storeNestedSMTPSettings(t *testing.T, e *NotificationEngine, host string, port int, password string) {
	t.Helper()
	smtpJSON, _ := json.Marshal(smtpSettingsJSON{
		Host:        host,
		Port:        port,
		Protocol:    "none",
		Username:    "user@test.com",
		Password:    password,
		FromAddress: "alerts@test.com",
		FromName:    "onWatch",
		To:          "admin@test.com",
	})
	if err := e.store.SetSetting("smtp", string(smtpJSON)); err != nil {
		t.Fatalf("SetSetting smtp: %v", err)
	}
}

// TestConfigureSMTP_TwentyLayerPasswordSendsAndSelfHeals reproduces the live
// "auth: 500 5.5.2 Line too long" failure with fake values. A 16-byte password
// wrapped in 20 layers is 41,868 bytes, the size of the stored value behind
// the live failure. Peeling one layer left a 31,372-byte ciphertext as the
// password, so AUTH PLAIN was a ~42 KB line. ConfigureSMTP must peel every
// layer, send the real password, and rewrite the stored value as one layer.
func TestConfigureSMTP_TwentyLayerPasswordSendsAndSelfHeals(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	defer s.Close()

	key, err := GenerateEncryptionKey()
	if err != nil {
		t.Fatalf("GenerateEncryptionKey: %v", err)
	}
	const fakePassword = "fake-pw-16-bytes"
	nested := nestSMTPPassword(t, fakePassword, key, 20)
	if len(nested) != 41868 {
		t.Fatalf("20-layer value is %d bytes, want 41868", len(nested))
	}

	srv := &lineLimitSMTPServer{}
	addr, ln := mockSMTPServer(t, srv.handle)
	defer ln.Close()
	host, port := splitHostPort(t, addr)

	engine := newTestEngine(t, s)
	engine.SetEncryptionKey(key)
	storeNestedSMTPSettings(t, engine, host, port, nested)

	if err := engine.ConfigureSMTP(); err != nil {
		t.Fatalf("ConfigureSMTP: %v", err)
	}
	if err := engine.SendTestEmail(); err != nil {
		t.Fatalf("SendTestEmail: %v", err)
	}

	srv.mu.Lock()
	tooLong, authSeen, authPass := srv.tooLong, srv.authSeen, srv.authPass
	srv.mu.Unlock()
	if tooLong {
		t.Fatal("client sent a command line over 512 bytes")
	}
	if !authSeen || authPass != fakePassword {
		t.Fatalf("AUTH PLAIN password = %q (seen %v), want %q", authPass, authSeen, fakePassword)
	}

	raw, _ := s.GetSetting("smtp")
	var healed smtpSettingsJSON
	if err := json.Unmarshal([]byte(raw), &healed); err != nil {
		t.Fatalf("unmarshal healed smtp: %v", err)
	}
	if got, err := Decrypt(healed.Password, key); err != nil || got != fakePassword {
		t.Fatalf("stored password should be healed to one layer, got %q (err %v)", got, err)
	}
}

// TestConfigureSMTP_PeelsMixedLegacyAndCurrentLayers covers a value whose
// inner layer predates the HKDF key (legacy key) and whose outer layers were
// added with the current key.
func TestConfigureSMTP_PeelsMixedLegacyAndCurrentLayers(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	defer s.Close()

	key, _ := GenerateEncryptionKey()
	legacyKey, _ := GenerateEncryptionKey()
	inner := nestSMTPPassword(t, "fake-mixed-pass", legacyKey, 1)
	nested := nestSMTPPassword(t, inner, key, 3)

	engine := newTestEngine(t, s)
	engine.SetEncryptionKey(key)
	engine.SetLegacyEncryptionKey(legacyKey)
	storeNestedSMTPSettings(t, engine, "smtp.example.com", 587, nested)

	if err := engine.ConfigureSMTP(); err != nil {
		t.Fatalf("ConfigureSMTP: %v", err)
	}
	engine.mu.RLock()
	got := engine.mailer.config.Password
	engine.mu.RUnlock()
	if got != "fake-mixed-pass" {
		t.Fatalf("mailer password = %q, want fully peeled value", got)
	}

	// The heal must persist a single current-key layer, so the legacy key is
	// not needed again.
	raw, _ := s.GetSetting("smtp")
	var healed smtpSettingsJSON
	if err := json.Unmarshal([]byte(raw), &healed); err != nil {
		t.Fatalf("unmarshal healed smtp: %v", err)
	}
	if healed.Password == nested {
		t.Fatal("healed value was not persisted")
	}
	if p, err := Decrypt(healed.Password, key); err != nil || p != "fake-mixed-pass" {
		t.Fatalf("stored password should be one current-key layer, got %q (err %v)", p, err)
	}
}

// The stored-size cap refuses values over 1 MiB before any decryption work,
// disables the mailer and leaves the stored value alone. A value exactly at
// the cap is still processed.
func TestConfigureSMTP_StoredPasswordSizeCap(t *testing.T) {
	t.Parallel()
	key, _ := GenerateEncryptionKey()

	t.Run("over cap is refused", func(t *testing.T) {
		t.Parallel()
		s := newTestStore(t)
		defer s.Close()
		engine := newTestEngine(t, s)
		engine.SetEncryptionKey(key)
		oversized := strings.Repeat("A", maxStoredSMTPSecretLen+1)
		storeNestedSMTPSettings(t, engine, "smtp.example.com", 587, oversized)
		before, _ := s.GetSetting("smtp")

		err := engine.ConfigureSMTP()
		if err == nil || !strings.Contains(err.Error(), "re-enter") {
			t.Fatalf("ConfigureSMTP() error = %v, want a re-enter error", err)
		}
		engine.mu.RLock()
		mailer := engine.mailer
		engine.mu.RUnlock()
		if mailer != nil {
			t.Fatal("mailer must be disabled for an oversized stored password")
		}
		if after, _ := s.GetSetting("smtp"); after != before {
			t.Fatal("an oversized stored password must not be rewritten")
		}
	})

	t.Run("at cap is processed", func(t *testing.T) {
		t.Parallel()
		s := newTestStore(t)
		defer s.Close()
		engine := newTestEngine(t, s)
		engine.SetEncryptionKey(key)
		storeNestedSMTPSettings(t, engine, "smtp.example.com", 587, strings.Repeat("A", maxStoredSMTPSecretLen))

		if err := engine.ConfigureSMTP(); err != nil {
			t.Fatalf("ConfigureSMTP() at the cap: %v", err)
		}
		engine.mu.RLock()
		mailer := engine.mailer
		engine.mu.RUnlock()
		if mailer == nil {
			t.Fatal("a value at the cap must still configure the mailer")
		}
	})
}

// The layer cap bounds the peel loop. Real values cannot reach 64 layers (each
// layer grows the value by about 4/3, so the 1 MiB cap stops at about 30), so
// the cap is exercised with a lower limit.
func TestDecryptSMTPPassword_StopsAtLayerCap(t *testing.T) {
	t.Parallel()
	key, _ := GenerateEncryptionKey()
	legacyKey, _ := GenerateEncryptionKey()
	nested := nestSMTPPassword(t, nestSMTPPassword(t, "fake-capped", legacyKey, 2), key, 3)

	value, layers, usedLegacy := decryptSMTPPasswordLayers(nested, key, legacyKey, 4)
	if layers != 4 || !usedLegacy {
		t.Fatalf("got %d layers (legacy %v), want 4 layers using the legacy key", layers, usedLegacy)
	}
	if p, err := Decrypt(value, legacyKey); err != nil || p != "fake-capped" {
		t.Fatalf("the layer past the cap must be left intact, got %q (err %v)", p, err)
	}

	if p, n, _ := DecryptSMTPPassword(nested, key, legacyKey); p != "fake-capped" || n != 5 {
		t.Fatalf("default cap: got (%q, %d), want all 5 layers peeled", p, n)
	}
}

// TestConfigureSMTP_HealDoesNotOverwriteConcurrentChange covers the self-heal
// racing a Settings save or an admin password re-key. Both rewrite the whole
// smtp blob; if one lands between ConfigureSMTP's read and its heal write, an
// unconditional write would put back a value derived from the stale read, for
// example one encrypted with the key that the re-key just retired.
func TestConfigureSMTP_HealDoesNotOverwriteConcurrentChange(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	defer s.Close()

	key, _ := GenerateEncryptionKey()
	engine := newTestEngine(t, s)
	engine.SetEncryptionKey(key)
	storeNestedSMTPSettings(t, engine, "smtp.example.com", 587, nestSMTPPassword(t, "fake-race-pass", key, 2))

	const concurrent = `{"host":"smtp.example.com","port":587,"password":"written-by-a-concurrent-re-key"}`
	engine.beforeSMTPHealWrite = func() {
		if err := s.SetSetting("smtp", concurrent); err != nil {
			t.Errorf("concurrent SetSetting: %v", err)
		}
	}

	if err := engine.ConfigureSMTP(); err != nil {
		t.Fatalf("ConfigureSMTP: %v", err)
	}
	if raw, _ := s.GetSetting("smtp"); raw != concurrent {
		t.Fatalf("self-heal overwrote a concurrent smtp change:\n got %s\nwant %s", raw, concurrent)
	}
}

func TestDecryptSMTPPassword_LayerCounts(t *testing.T) {
	t.Parallel()
	key, _ := GenerateEncryptionKey()

	plain, layers, legacy := DecryptSMTPPassword("plain-text-password-longer-than-24", key, "")
	if plain != "plain-text-password-longer-than-24" || layers != 0 || legacy {
		t.Fatalf("plaintext: got (%q, %d, %v)", plain, layers, legacy)
	}

	one := nestSMTPPassword(t, "fake", key, 1)
	if p, n, _ := DecryptSMTPPassword(one, key, ""); p != "fake" || n != 1 {
		t.Fatalf("one layer: got (%q, %d)", p, n)
	}

	five := nestSMTPPassword(t, "fake", key, 5)
	if p, n, _ := DecryptSMTPPassword(five, key, ""); p != "fake" || n != 5 {
		t.Fatalf("five layers: got (%q, %d)", p, n)
	}
}
