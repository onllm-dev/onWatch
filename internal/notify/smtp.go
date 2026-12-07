package notify

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// maxSMTPCredentialBytes is a corruption guard, not a line-length fix. A
// username plus password far beyond any real credential means the stored
// value is damaged (for example still-nested ciphertext), so it is refused
// locally instead of being sent. Credentials under the cap can still produce
// an AUTH PLAIN line over the 512-byte RFC 5321 limit (base64 adds a third),
// which a strict server rejects with "500 5.5.2 Line too long".
const maxSMTPCredentialBytes = 2048

// smtpSessionTimeout bounds one SMTP exchange, from the first dial (fallback
// dials included) to QUIT. Mail is sent from the provider poll loops, so a
// server that accepts the connection and then goes quiet would otherwise hold
// that poll loop forever. It caps the stall; it does not make a send
// cancellable, so a shutdown during a slow send still waits for it.
const smtpSessionTimeout = 30 * time.Second

// SMTPConfig holds SMTP connection settings.
type SMTPConfig struct {
	Host     string   // SMTP server hostname
	Port     int      // SMTP server port (25, 465, 587)
	Username string   // SMTP auth username
	Password string   // SMTP auth password (plaintext or decrypted)
	Protocol string   // "auto", "tls" (implicit TLS), "starttls" (explicit upgrade), "none" (plaintext)
	FromAddr string   // Sender email address
	FromName string   // Sender display name
	ToAddrs  []string // Recipient email addresses
}

// SMTPMailer sends email notifications via SMTP.
type SMTPMailer struct {
	config SMTPConfig
	logger *slog.Logger
	// tlsConfig is a test hook for injecting trusted roots.
	tlsConfig *tls.Config
	// sessionTimeout overrides smtpSessionTimeout in tests.
	sessionTimeout time.Duration
}

// startSession puts the rest of the exchange on conn under the session
// deadline that connect gave the dialer.
func startSession(conn net.Conn, dialer *net.Dialer) {
	_ = conn.SetDeadline(dialer.Deadline)
}

// NewSMTPMailer creates a new SMTP mailer with the given config.
func NewSMTPMailer(cfg SMTPConfig, logger *slog.Logger) *SMTPMailer {
	if normalizedSMTPProtocol(cfg.Protocol) == "none" && logger != nil {
		logger.Warn("SMTP using unencrypted connection. If authentication is enabled, credentials may be sent in plaintext.")
	}
	return &SMTPMailer{config: cfg, logger: logger}
}

// Send sends an email with the given subject and plaintext body.
func (m *SMTPMailer) Send(subject, body string) error {
	if err := m.validateEnvelope(); err != nil {
		return err
	}
	msg := m.buildMessage(subject, body)

	client, encrypted, err := m.connect()
	if err != nil {
		return fmt.Errorf("notify.Send: connect: %w", err)
	}
	defer client.Close()

	if err := m.authenticate(client, encrypted); err != nil {
		return fmt.Errorf("notify.Send: auth: %w", err)
	}

	if err := client.Mail(m.config.FromAddr); err != nil {
		return fmt.Errorf("notify.Send: MAIL FROM: %w", err)
	}

	for _, addr := range m.config.ToAddrs {
		if err := client.Rcpt(addr); err != nil {
			return fmt.Errorf("notify.Send: RCPT TO %s: %w", addr, err)
		}
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("notify.Send: DATA: %w", err)
	}

	if _, err := w.Write([]byte(msg)); err != nil {
		return fmt.Errorf("notify.Send: write: %w", err)
	}

	if err := w.Close(); err != nil {
		return fmt.Errorf("notify.Send: close data: %w", err)
	}

	client.Quit()
	m.logger.Info("email sent", "subject", subject, "recipients", len(m.config.ToAddrs))
	return nil
}

// TestConnectionResult holds diagnostic details from an SMTP connection test.
type TestConnectionResult struct {
	Diagnostics string
	Error       error
}

// TestConnection verifies SMTP connectivity and authentication.
func (m *SMTPMailer) TestConnection() error {
	res := m.TestConnectionDiag()
	return res.Error
}

// SendWithDiag sends an email and returns diagnostics from the connection.
// Unlike TestConnectionDiag + Send, this uses a single SMTP connection.
func (m *SMTPMailer) SendWithDiag(subject, body string) TestConnectionResult {
	var diag strings.Builder
	if err := m.validateEnvelope(); err != nil {
		return TestConnectionResult{Diagnostics: diag.String(), Error: err}
	}
	protocol := normalizedSMTPProtocol(m.config.Protocol)
	diag.WriteString(fmt.Sprintf("Host: %s:%d\n", m.config.Host, m.config.Port))
	diag.WriteString(fmt.Sprintf("Protocol: %s\n", protocol))

	msg := m.buildMessage(subject, body)

	client, encrypted, err := m.connect()
	if err != nil {
		diag.WriteString(fmt.Sprintf("Connection: FAILED - %v\n", err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: connect: %w", err)}
	}
	defer client.Close()

	if encrypted {
		diag.WriteString("Encryption: TLS active\n")
	} else {
		diag.WriteString("Encryption: None (plaintext)\n")
	}

	if err := m.authenticate(client, encrypted); err != nil {
		diag.WriteString(fmt.Sprintf("Auth: FAILED - %v\n", err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: auth: %w", err)}
	}
	if m.config.Username != "" {
		diag.WriteString("Auth: OK\n")
	}

	if err := client.Mail(m.config.FromAddr); err != nil {
		diag.WriteString(fmt.Sprintf("MAIL FROM <%s>: FAILED - %v\n", m.config.FromAddr, err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: MAIL FROM: %w", err)}
	}
	diag.WriteString(fmt.Sprintf("MAIL FROM <%s>: OK\n", m.config.FromAddr))

	for _, addr := range m.config.ToAddrs {
		if err := client.Rcpt(addr); err != nil {
			diag.WriteString(fmt.Sprintf("RCPT TO <%s>: FAILED - %v\n", addr, err))
			return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: RCPT TO %s: %w", addr, err)}
		}
		diag.WriteString(fmt.Sprintf("RCPT TO <%s>: OK\n", addr))
	}

	w, err := client.Data()
	if err != nil {
		diag.WriteString(fmt.Sprintf("DATA: FAILED - %v\n", err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: DATA: %w", err)}
	}

	if _, err := w.Write([]byte(msg)); err != nil {
		diag.WriteString("Send: FAILED\n")
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: write: %w", err)}
	}

	if err := w.Close(); err != nil {
		diag.WriteString("Send: FAILED\n")
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.Send: close data: %w", err)}
	}

	client.Quit()
	diag.WriteString("Send: OK\n")
	m.logger.Info("email sent", "subject", subject, "recipients", len(m.config.ToAddrs))
	return TestConnectionResult{Diagnostics: diag.String(), Error: nil}
}

// TestConnectionDiag performs a full SMTP handshake and returns diagnostics.
func (m *SMTPMailer) TestConnectionDiag() TestConnectionResult {
	var diag strings.Builder
	if err := m.validateEnvelope(); err != nil {
		return TestConnectionResult{Diagnostics: diag.String(), Error: err}
	}
	protocol := normalizedSMTPProtocol(m.config.Protocol)
	diag.WriteString(fmt.Sprintf("Host: %s:%d\n", m.config.Host, m.config.Port))
	diag.WriteString(fmt.Sprintf("Protocol: %s\n", protocol))

	client, encrypted, err := m.connect()
	if err != nil {
		diag.WriteString(fmt.Sprintf("Connection: FAILED - %v\n", err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.TestConnection: connect: %w", err)}
	}
	defer client.Close()

	if encrypted {
		diag.WriteString("Encryption: TLS active\n")
	} else {
		diag.WriteString("Encryption: None (plaintext)\n")
	}

	if m.config.Username != "" {
		if err := m.authenticate(client, encrypted); err != nil {
			diag.WriteString(fmt.Sprintf("Auth: FAILED - %v\n", err))
			return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.TestConnection: auth: %w", err)}
		}
		diag.WriteString("Auth: OK\n")
	} else {
		diag.WriteString("Auth: Skipped (no username)\n")
	}

	if err := client.Mail(m.config.FromAddr); err != nil {
		diag.WriteString(fmt.Sprintf("MAIL FROM <%s>: FAILED - %v\n", m.config.FromAddr, err))
		return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.TestConnection: MAIL FROM: %w", err)}
	}
	diag.WriteString(fmt.Sprintf("MAIL FROM <%s>: OK\n", m.config.FromAddr))

	for _, addr := range m.config.ToAddrs {
		if err := client.Rcpt(addr); err != nil {
			diag.WriteString(fmt.Sprintf("RCPT TO <%s>: FAILED - %v\n", addr, err))
			return TestConnectionResult{Diagnostics: diag.String(), Error: fmt.Errorf("notify.TestConnection: RCPT TO %s: %w", addr, err)}
		}
		diag.WriteString(fmt.Sprintf("RCPT TO <%s>: OK\n", addr))
	}

	client.Reset()
	client.Quit()
	diag.WriteString("Result: All checks passed\n")
	return TestConnectionResult{Diagnostics: diag.String(), Error: nil}
}

// connect establishes an SMTP connection using the configured protocol.
func (m *SMTPMailer) connect() (*smtp.Client, bool, error) {
	addr := net.JoinHostPort(m.config.Host, fmt.Sprintf("%d", m.config.Port))
	timeout := m.sessionTimeout
	if timeout <= 0 {
		timeout = smtpSessionTimeout
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Deadline: time.Now().Add(timeout)}

	switch normalizedSMTPProtocol(m.config.Protocol) {
	case "auto":
		return m.connectAuto(addr, dialer)
	case "tls":
		client, encrypted, err := m.connectTLS(addr, dialer)
		if err == nil {
			return client, encrypted, nil
		}
		if shouldRetryWithNegotiatedSMTP(err) {
			if m.logger != nil {
				m.logger.Warn("SMTP implicit TLS failed; retrying with STARTTLS only",
					"host", m.config.Host,
					"port", m.config.Port,
				)
			}
			// Explicit TLS must never silently downgrade to plaintext.
			client, encrypted, fallbackErr := m.connectNegotiated(addr, dialer, true)
			if fallbackErr == nil {
				return client, encrypted, nil
			}
			return nil, false, fmt.Errorf("implicit TLS: %w; STARTTLS fallback: %v", err, fallbackErr)
		}
		return nil, false, fmt.Errorf("implicit TLS: %w", err)

	case "starttls":
		return m.connectSTARTTLS(addr, dialer)

	default:
		return m.connectPlain(addr, dialer)
	}
}

func (m *SMTPMailer) connectAuto(addr string, dialer *net.Dialer) (*smtp.Client, bool, error) {
	if m.config.Port == 465 {
		client, encrypted, err := m.connectTLS(addr, dialer)
		if err == nil {
			return client, encrypted, nil
		}
		if !shouldRetryWithNegotiatedSMTP(err) {
			return nil, false, fmt.Errorf("implicit TLS: %w", err)
		}
		if m.logger != nil {
			m.logger.Warn("SMTP auto mode falling back from implicit TLS to negotiated SMTP",
				"host", m.config.Host,
				"port", m.config.Port,
			)
		}
		// Auto mode negotiates: STARTTLS if offered, plaintext otherwise
		// (authentication still refuses plaintext for non-local hosts).
		client, encrypted, fallbackErr := m.connectNegotiated(addr, dialer, false)
		if fallbackErr == nil {
			return client, encrypted, nil
		}
		return nil, false, fmt.Errorf("implicit TLS: %w; negotiated fallback: %v", err, fallbackErr)
	}

	client, encrypted, err := m.connectNegotiated(addr, dialer, false)
	if err != nil {
		return nil, false, err
	}
	return client, encrypted, nil
}

func (m *SMTPMailer) connectTLS(addr string, dialer *net.Dialer) (*smtp.Client, bool, error) {
	// Implicit TLS (port 465): TLS from the start
	tlsConn, err := tls.DialWithDialer(dialer, "tcp", addr, m.clientTLSConfig())
	if err != nil {
		return nil, false, err
	}
	startSession(tlsConn, dialer)
	client, err := smtp.NewClient(tlsConn, m.config.Host)
	if err != nil {
		tlsConn.Close()
		return nil, false, fmt.Errorf("SMTP client: %w", err)
	}
	return client, true, nil
}

func (m *SMTPMailer) connectSTARTTLS(addr string, dialer *net.Dialer) (*smtp.Client, bool, error) {
	// STARTTLS (port 587): plain connect, then upgrade
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil, false, fmt.Errorf("dial: %w", err)
	}
	startSession(conn, dialer)
	client, err := smtp.NewClient(conn, m.config.Host)
	if err != nil {
		conn.Close()
		return nil, false, fmt.Errorf("SMTP client: %w", err)
	}
	if err := client.StartTLS(m.clientTLSConfig()); err != nil {
		client.Close()
		return nil, false, fmt.Errorf("STARTTLS: %w", err)
	}
	return client, true, nil
}

func (m *SMTPMailer) connectNegotiated(addr string, dialer *net.Dialer, requireEncryption bool) (*smtp.Client, bool, error) {
	client, encrypted, err := m.connectPlain(addr, dialer)
	if err != nil {
		return nil, false, err
	}
	if ok, _ := client.Extension("STARTTLS"); !ok {
		if requireEncryption {
			client.Close()
			return nil, false, errors.New("server does not offer STARTTLS")
		}
		return client, encrypted, nil
	}
	// STARTTLS is advertised: a failed upgrade must not fall back to plaintext.
	if err := client.StartTLS(m.clientTLSConfig()); err != nil {
		client.Close()
		return nil, false, fmt.Errorf("STARTTLS: %w", err)
	}
	return client, true, nil
}

func (m *SMTPMailer) connectPlain(addr string, dialer *net.Dialer) (*smtp.Client, bool, error) {
	// Plain SMTP (port 25): no encryption
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil, false, fmt.Errorf("dial: %w", err)
	}
	startSession(conn, dialer)
	client, err := smtp.NewClient(conn, m.config.Host)
	if err != nil {
		conn.Close()
		return nil, false, fmt.Errorf("SMTP client: %w", err)
	}
	return client, false, nil
}

func (m *SMTPMailer) validateEnvelope() error {
	if containsCRLF(m.config.FromAddr) {
		return fmt.Errorf("notify.Send: invalid From address: contains CR or LF")
	}
	for _, addr := range m.config.ToAddrs {
		if containsCRLF(addr) {
			return fmt.Errorf("notify.Send: invalid recipient address: contains CR or LF")
		}
	}
	return nil
}

func containsCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

// sanitizeHeaderValue strips CR and LF so a crafted Subject or display name
// cannot inject extra headers. It replaces them with a space rather than
// dropping them so the visible text stays close to the original.
func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func normalizedSMTPProtocol(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "", "auto":
		return "auto"
	case "tls":
		return "tls"
	case "starttls":
		return "starttls"
	case "none":
		return "none"
	default:
		return strings.ToLower(strings.TrimSpace(protocol))
	}
}

func shouldRetryWithNegotiatedSMTP(err error) bool {
	if err == nil {
		return false
	}
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "first record does not look like a tls handshake")
}

func (m *SMTPMailer) clientTLSConfig() *tls.Config {
	if m.tlsConfig != nil {
		cfg := m.tlsConfig.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = m.config.Host
		}
		return cfg
	}
	return &tls.Config{ServerName: m.config.Host}
}

// authenticate performs SMTP AUTH PLAIN.
func (m *SMTPMailer) authenticate(client *smtp.Client, encrypted bool) error {
	if m.config.Username == "" {
		return nil
	}

	protocol := normalizedSMTPProtocol(m.config.Protocol)
	if !encrypted {
		switch {
		case protocol == "none":
			if m.logger != nil {
				m.logger.Warn("SMTP AUTH is using an unencrypted connection; credentials will be sent in plaintext",
					"host", m.config.Host,
					"port", m.config.Port,
				)
			}
		case isLocalSMTPHost(m.config.Host):
			// Loopback traffic never leaves the host.
		default:
			// Fail closed for every mode that did not explicitly opt into
			// plaintext, instead of relying on net/smtp to reject it later.
			return fmt.Errorf("refusing to send SMTP credentials over an unencrypted connection; select None to allow unencrypted SMTP authentication")
		}
	}

	// Corruption guard; see maxSMTPCredentialBytes.
	if len(m.config.Username)+len(m.config.Password) > maxSMTPCredentialBytes {
		return fmt.Errorf("SMTP username and password exceed %d bytes; re-enter the SMTP password", maxSMTPCredentialBytes)
	}

	auth := smtp.PlainAuth("", m.config.Username, m.config.Password, m.config.Host)
	if !encrypted && protocol == "none" {
		auth = newPlainAuth("", m.config.Username, m.config.Password, m.config.Host, true)
	}
	return client.Auth(auth)
}

type plainAuth struct {
	identity, username, password string
	host                         string
	allowInsecure                bool
}

func newPlainAuth(identity, username, password, host string, allowInsecure bool) smtp.Auth {
	return &plainAuth{
		identity:      identity,
		username:      username,
		password:      password,
		host:          host,
		allowInsecure: allowInsecure,
	}
}

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	if !server.TLS && !a.allowInsecure && !isLocalSMTPHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	resp := []byte(a.identity + "\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

func isLocalSMTPHost(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}

// buildMessage constructs an RFC 2822 email message. Header values are
// sanitized against CR/LF injection; envelope addresses are validated by
// validateEnvelope before this runs.
func (m *SMTPMailer) buildMessage(subject, body string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("From: %s <%s>\r\n", sanitizeHeaderValue(m.config.FromName), sanitizeHeaderValue(m.config.FromAddr)))
	sb.WriteString(fmt.Sprintf("To: %s\r\n", sanitizeHeaderValue(strings.Join(m.config.ToAddrs, ", "))))
	sb.WriteString(fmt.Sprintf("Subject: %s\r\n", sanitizeHeaderValue(subject)))
	sb.WriteString("MIME-Version: 1.0\r\n")
	sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	sb.WriteString("\r\n")
	sb.WriteString(body)
	return sb.String()
}
