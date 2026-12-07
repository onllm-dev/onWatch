package notify

import (
	"bufio"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/smtp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// mockSMTPServer starts a minimal SMTP server on a random port.
// It records received commands and returns the listener for cleanup.
func mockSMTPServer(t *testing.T, handler func(conn net.Conn)) (string, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to start mock SMTP server: %v", err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // listener closed
			}
			go handler(conn)
		}
	}()

	return ln.Addr().String(), ln
}

// basicSMTPHandler handles a minimal SMTP conversation.
func basicSMTPHandler(conn net.Conn, mailCount *atomic.Int32) {
	defer conn.Close()

	fmt.Fprintf(conn, "220 mock.smtp.test ESMTP\r\n")
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		line := scanner.Text()
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch cmd {
		case "EHLO", "HELO":
			fmt.Fprintf(conn, "250-mock.smtp.test\r\n")
			fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
		case "AUTH":
			fmt.Fprintf(conn, "235 Authentication successful\r\n")
		case "MAIL":
			fmt.Fprintf(conn, "250 OK\r\n")
		case "RCPT":
			fmt.Fprintf(conn, "250 OK\r\n")
		case "DATA":
			fmt.Fprintf(conn, "354 Start mail input\r\n")
			// Read until lone "."
			for scanner.Scan() {
				if scanner.Text() == "." {
					break
				}
			}
			mailCount.Add(1)
			fmt.Fprintf(conn, "250 OK\r\n")
		case "QUIT":
			fmt.Fprintf(conn, "221 Bye\r\n")
			return
		default:
			fmt.Fprintf(conn, "500 Unknown command\r\n")
		}
	}
}

func mockSTARTTLSSMTPServer(t *testing.T, mailCount *atomic.Int32, tlsUsed *atomic.Bool) (string, *x509.CertPool, net.Listener) {
	t.Helper()

	serverTLS, rootCAs := newTestTLSConfig(t, "127.0.0.1")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to start STARTTLS SMTP server: %v", err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go startTLSSMTPHandler(conn, serverTLS, mailCount, tlsUsed)
		}
	}()

	return ln.Addr().String(), rootCAs, ln
}

func mockImplicitTLSSMTPServer(t *testing.T, mailCount *atomic.Int32) (string, *x509.CertPool, net.Listener) {
	t.Helper()

	serverTLS, rootCAs := newTestTLSConfig(t, "127.0.0.1")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatalf("Failed to start implicit TLS SMTP server: %v", err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go basicSMTPHandler(conn, mailCount)
		}
	}()

	return ln.Addr().String(), rootCAs, ln
}

func startTLSSMTPHandler(conn net.Conn, serverTLS *tls.Config, mailCount *atomic.Int32, tlsUsed *atomic.Bool) {
	defer conn.Close()

	currentConn := conn
	reader := bufio.NewReader(currentConn)
	writer := bufio.NewWriter(currentConn)
	tlsActive := false

	writeLine := func(format string, args ...any) bool {
		if _, err := fmt.Fprintf(writer, format, args...); err != nil {
			return false
		}
		return writer.Flush() == nil
	}

	if !writeLine("220 mock.smtp.test ESMTP\r\n") {
		return
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch cmd {
		case "EHLO", "HELO":
			if !writeLine("250-mock.smtp.test\r\n") {
				return
			}
			if !tlsActive {
				if !writeLine("250-STARTTLS\r\n") {
					return
				}
			}
			if !writeLine("250 AUTH PLAIN LOGIN\r\n") {
				return
			}
		case "STARTTLS":
			if !writeLine("220 Ready to start TLS\r\n") {
				return
			}
			tlsConn := tls.Server(currentConn, serverTLS)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			if tlsUsed != nil {
				tlsUsed.Store(true)
			}
			currentConn = tlsConn
			reader = bufio.NewReader(currentConn)
			writer = bufio.NewWriter(currentConn)
			tlsActive = true
		case "AUTH":
			if !writeLine("235 Authentication successful\r\n") {
				return
			}
		case "MAIL":
			if !writeLine("250 OK\r\n") {
				return
			}
		case "RCPT":
			if !writeLine("250 OK\r\n") {
				return
			}
		case "DATA":
			if !writeLine("354 Start mail input\r\n") {
				return
			}
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimRight(dataLine, "\r\n") == "." {
					break
				}
			}
			mailCount.Add(1)
			if !writeLine("250 OK\r\n") {
				return
			}
		case "QUIT":
			writeLine("221 Bye\r\n")
			return
		default:
			if !writeLine("500 Unknown command\r\n") {
				return
			}
		}
	}
}

func newTestTLSConfig(t *testing.T, host string) (*tls.Config, *x509.CertPool) {
	t.Helper()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("Failed to generate private key: %v", err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: host,
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("Failed to create certificate: %v", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("Failed to load key pair: %v", err)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("Failed to append test certificate to root pool")
	}

	return &tls.Config{Certificates: []tls.Certificate{cert}}, roots
}

func TestNewSMTPMailer(t *testing.T) {
	t.Parallel()
	cfg := SMTPConfig{
		Host:     "smtp.example.com",
		Port:     587,
		Username: "user@example.com",
		Password: "password",
		Protocol: "starttls",
		FromAddr: "user@example.com",
		FromName: "onWatch",
		ToAddrs:  []string{"admin@example.com"},
	}
	logger := slog.Default()

	mailer := NewSMTPMailer(cfg, logger)
	if mailer == nil {
		t.Fatal("Expected non-nil mailer")
	}
}

func TestSMTPMailer_Send_PlainSMTP(t *testing.T) {
	t.Parallel()
	var mailCount atomic.Int32
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		basicSMTPHandler(conn, &mailCount)
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.Send("Test Subject", "Test Body")
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	if mailCount.Load() != 1 {
		t.Errorf("Expected 1 mail sent, got %d", mailCount.Load())
	}
}

func TestSMTPMailer_Send_MultipleRecipients(t *testing.T) {
	t.Parallel()
	var mailCount atomic.Int32
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		basicSMTPHandler(conn, &mailCount)
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"a@test.com", "b@test.com", "c@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.Send("Multi", "Body")
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	if mailCount.Load() != 1 {
		t.Errorf("Expected 1 mail sent, got %d", mailCount.Load())
	}
}

func TestSMTPMailer_Send_AuthFailure(t *testing.T) {
	t.Parallel()
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			line := scanner.Text()
			cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				fmt.Fprintf(conn, "535 Authentication failed\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "bad@test.com",
		Password: "wrong",
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.Send("Subject", "Body")
	if err == nil {
		t.Error("Expected auth failure error")
	}
}

func TestSMTPMailer_Send_ConnectionRefused(t *testing.T) {
	t.Parallel()
	cfg := SMTPConfig{
		Host:     "127.0.0.1",
		Port:     19999, // nothing listening here
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.Send("Subject", "Body")
	if err == nil {
		t.Error("Expected connection error")
	}
}

func TestSMTPMailer_TestConnection_Success(t *testing.T) {
	t.Parallel()
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			line := scanner.Text()
			cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				fmt.Fprintf(conn, "235 OK\r\n")
			case "MAIL":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "RCPT":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "RSET":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.TestConnection()
	if err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}

	// Also verify diagnostics are populated
	result := mailer.TestConnectionDiag()
	if result.Error != nil {
		t.Fatalf("TestConnectionDiag failed: %v", result.Error)
	}
	if result.Diagnostics == "" {
		t.Fatal("expected non-empty diagnostics")
	}
	if !strings.Contains(result.Diagnostics, "All checks passed") {
		t.Errorf("diagnostics missing success marker: %s", result.Diagnostics)
	}
}

func TestShouldRetryWithNegotiatedSMTP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "fallback on tls handshake mismatch",
			err:  fmt.Errorf("tls: first record does not look like a TLS handshake"),
			want: true,
		},
		{
			name: "no fallback on certificate errors",
			err:  fmt.Errorf("x509: certificate signed by unknown authority"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldRetryWithNegotiatedSMTP(tt.err)
			if got != tt.want {
				t.Fatalf("shouldRetryWithNegotiatedSMTP(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestSMTPMailer_Send_AutoNegotiatesSTARTTLS(t *testing.T) {
	t.Parallel()
	var mailCount atomic.Int32
	var tlsUsed atomic.Bool

	addr, roots, ln := mockSTARTTLSSMTPServer(t, &mailCount, &tlsUsed)
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "auto",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	mailer.tlsConfig = &tls.Config{RootCAs: roots, ServerName: host}

	if err := mailer.Send("Subject", "Body"); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if !tlsUsed.Load() {
		t.Fatal("expected auto mode to upgrade the connection with STARTTLS")
	}
	if mailCount.Load() != 1 {
		t.Fatalf("expected 1 email sent, got %d", mailCount.Load())
	}
}

func TestSMTPMailer_Send_ImplicitTLS(t *testing.T) {
	t.Parallel()
	var mailCount atomic.Int32

	addr, roots, ln := mockImplicitTLSSMTPServer(t, &mailCount)
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "tls",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	mailer.tlsConfig = &tls.Config{RootCAs: roots, ServerName: host}

	if err := mailer.Send("Subject", "Body"); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if mailCount.Load() != 1 {
		t.Fatalf("expected 1 email sent, got %d", mailCount.Load())
	}
}

func TestSMTPMailer_Send_TLSFallsBackToNegotiatedSMTP(t *testing.T) {
	t.Parallel()
	var mailCount atomic.Int32
	var tlsUsed atomic.Bool

	addr, roots, ln := mockSTARTTLSSMTPServer(t, &mailCount, &tlsUsed)
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "tls",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	mailer.tlsConfig = &tls.Config{RootCAs: roots, ServerName: host}

	if err := mailer.Send("Subject", "Body"); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if !tlsUsed.Load() {
		t.Fatal("expected explicit TLS fallback to recover via negotiated SMTP")
	}
}

func TestSMTPMailer_Authenticate_NoneAllowsPlaintextRemoteAuth(t *testing.T) {
	t.Parallel()
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			cmd := strings.ToUpper(strings.SplitN(scanner.Text(), " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				fmt.Fprintf(conn, "235 Authentication successful\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	client, err := smtp.NewClient(conn, "smtp.example.com")
	if err != nil {
		t.Fatalf("smtp client failed: %v", err)
	}
	defer client.Close()

	mailer := NewSMTPMailer(SMTPConfig{
		Host:     "smtp.example.com",
		Port:     25,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
	}, slog.Default())

	if err := mailer.authenticate(client, false); err != nil {
		t.Fatalf("authenticate failed: %v", err)
	}
}

func TestSMTPMailer_Authenticate_AutoRejectsPlaintextRemoteAuth(t *testing.T) {
	t.Parallel()
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			cmd := strings.ToUpper(strings.SplitN(scanner.Text(), " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	client, err := smtp.NewClient(conn, "smtp.example.com")
	if err != nil {
		t.Fatalf("smtp client failed: %v", err)
	}
	defer client.Close()

	mailer := NewSMTPMailer(SMTPConfig{
		Host:     "smtp.example.com",
		Port:     25,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "auto",
	}, slog.Default())

	err = mailer.authenticate(client, false)
	if err == nil || !strings.Contains(err.Error(), "select None") {
		t.Fatalf("expected auto mode to reject plaintext remote auth, got %v", err)
	}
}

func TestSMTPMailer_TestConnection_Failure(t *testing.T) {
	t.Parallel()
	cfg := SMTPConfig{
		Host:     "127.0.0.1",
		Port:     19998,
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.TestConnection()
	if err == nil {
		t.Error("Expected connection failure")
	}
}

func TestSMTPMailer_Send_VerifyHeaders(t *testing.T) {
	t.Parallel()
	var receivedData string
	var mu sync.Mutex

	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			line := scanner.Text()
			cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				fmt.Fprintf(conn, "235 OK\r\n")
			case "MAIL":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "RCPT":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "DATA":
				fmt.Fprintf(conn, "354 Go ahead\r\n")
				var sb strings.Builder
				for scanner.Scan() {
					if scanner.Text() == "." {
						break
					}
					sb.WriteString(scanner.Text())
					sb.WriteString("\r\n")
				}
				mu.Lock()
				receivedData = sb.String()
				mu.Unlock()
				fmt.Fprintf(conn, "250 OK\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)

	cfg := SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "none",
		FromAddr: "alerts@onwatch.dev",
		FromName: "onWatch Alerts",
		ToAddrs:  []string{"admin@example.com"},
	}

	mailer := NewSMTPMailer(cfg, slog.Default())
	err := mailer.Send("Quota Alert: 5-Hour Limit at 80%", "Your quota is approaching the limit.")
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	mu.Lock()
	data := receivedData
	mu.Unlock()

	if !strings.Contains(data, "From: onWatch Alerts <alerts@onwatch.dev>") {
		t.Errorf("Missing or incorrect From header in:\n%s", data)
	}
	if !strings.Contains(data, "To: admin@example.com") {
		t.Errorf("Missing or incorrect To header in:\n%s", data)
	}
	if !strings.Contains(data, "Subject: Quota Alert: 5-Hour Limit at 80%") {
		t.Errorf("Missing or incorrect Subject header in:\n%s", data)
	}
	if !strings.Contains(data, "Content-Type: text/plain; charset=UTF-8") {
		t.Errorf("Missing Content-Type header in:\n%s", data)
	}
	if !strings.Contains(data, "Your quota is approaching the limit.") {
		t.Errorf("Missing body in:\n%s", data)
	}
}

// TestSMTPMailer_RefusesOversizedAuthLine is the regression test for the live
// "auth: 500 5.5.2 Line too long" failure: a corrupt, oversized stored
// password must be refused locally instead of being sent as an AUTH PLAIN
// initial response that exceeds the server's command-line limit.
func TestSMTPMailer_RefusesOversizedAuthLine(t *testing.T) {
	t.Parallel()

	var (
		mu         sync.Mutex
		authSeen   bool
		maxLineLen int
	)

	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock.smtp.test ESMTP\r\n")
		reader := bufio.NewReaderSize(conn, 1<<20)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			mu.Lock()
			if len(trimmed) > maxLineLen {
				maxLineLen = len(trimmed)
			}
			mu.Unlock()
			cmd := strings.ToUpper(strings.SplitN(trimmed, " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock.smtp.test\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				mu.Lock()
				authSeen = true
				mu.Unlock()
				// Mirror the server that rejected the real credentials.
				fmt.Fprintf(conn, "500 5.5.2 Line too long\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)
	mailer := NewSMTPMailer(SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: strings.Repeat("a", 40000),
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}, slog.Default())

	err := mailer.Send("Subject", "Body")
	if err == nil {
		t.Fatal("expected Send to refuse corrupt oversized credentials")
	}
	if !strings.Contains(err.Error(), "re-enter") {
		t.Errorf("expected actionable credential error, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if authSeen {
		t.Error("oversized credentials must not be sent as an AUTH command")
	}
	if maxLineLen > 512 {
		t.Errorf("client sent a command line of %d bytes; SMTP limits it to 512", maxLineLen)
	}
}

// TestSMTPMailer_RejectsCRLFInAddresses verifies envelope addresses with CR/LF
// are rejected before any network connection is made.
func TestSMTPMailer_RejectsCRLFInAddresses(t *testing.T) {
	t.Parallel()

	var connections atomic.Int32
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		connections.Add(1)
		conn.Close()
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)
	mailer := NewSMTPMailer(SMTPConfig{
		Host:     host,
		Port:     port,
		Protocol: "none",
		FromAddr: "sender@test.com\r\nBcc: evil@example.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}, slog.Default())

	if err := mailer.Send("Subject", "Body"); err == nil {
		t.Fatal("expected CRLF in From address to be rejected")
	}
	if got := connections.Load(); got != 0 {
		t.Errorf("invalid addresses must be rejected before connecting, saw %d connections", got)
	}
}

// TestSMTPMailer_SanitizesHeaderInjection verifies that CR/LF in the Subject
// or display name cannot inject additional headers into the message.
func TestSMTPMailer_SanitizesHeaderInjection(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		gotData string
	)
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		fmt.Fprintf(conn, "220 mock ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			cmd := strings.ToUpper(strings.SplitN(scanner.Text(), " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				fmt.Fprintf(conn, "235 OK\r\n")
			case "MAIL", "RCPT":
				fmt.Fprintf(conn, "250 OK\r\n")
			case "DATA":
				fmt.Fprintf(conn, "354 Go ahead\r\n")
				var sb strings.Builder
				for scanner.Scan() {
					if scanner.Text() == "." {
						break
					}
					sb.WriteString(scanner.Text())
					sb.WriteString("\r\n")
				}
				mu.Lock()
				gotData = sb.String()
				mu.Unlock()
				fmt.Fprintf(conn, "250 OK\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)
	mailer := NewSMTPMailer(SMTPConfig{
		Host:     host,
		Port:     port,
		Protocol: "none",
		FromAddr: "sender@test.com",
		FromName: "onWatch\r\nX-Evil: 1",
		ToAddrs:  []string{"recipient@test.com"},
	}, slog.Default())

	if err := mailer.Send("Quota\r\nBcc: evil@example.com", "Body"); err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	mu.Lock()
	data := gotData
	mu.Unlock()
	if strings.Contains(data, "\r\nBcc:") || strings.Contains(data, "\r\nbcc:") {
		t.Errorf("Subject injected a Bcc header:\n%s", data)
	}
	if strings.Contains(data, "\r\nX-Evil:") {
		t.Errorf("display name injected a header:\n%s", data)
	}
	if !strings.Contains(data, "Subject: Quota Bcc: evil@example.com") {
		t.Errorf("expected sanitized Subject header, got:\n%s", data)
	}
}

// TestSMTPMailer_ExplicitTLSNeverDowngradesToPlaintext verifies that explicit
// implicit-TLS mode fails closed when the server neither speaks TLS nor offers
// STARTTLS, rather than falling back to a plaintext connection.
func TestSMTPMailer_ExplicitTLSNeverDowngradesToPlaintext(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		authSeen bool
	)
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		// Greet in plaintext so the implicit-TLS handshake fails, then never
		// advertise STARTTLS.
		fmt.Fprintf(conn, "220 mock.smtp.test ESMTP\r\n")
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			cmd := strings.ToUpper(strings.SplitN(scanner.Text(), " ", 2)[0])
			switch cmd {
			case "EHLO", "HELO":
				fmt.Fprintf(conn, "250-mock.smtp.test\r\n")
				fmt.Fprintf(conn, "250 AUTH PLAIN LOGIN\r\n")
			case "AUTH":
				mu.Lock()
				authSeen = true
				mu.Unlock()
				fmt.Fprintf(conn, "235 OK\r\n")
			case "QUIT":
				fmt.Fprintf(conn, "221 Bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "500 Unknown\r\n")
			}
		}
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)
	mailer := NewSMTPMailer(SMTPConfig{
		Host:     host,
		Port:     port,
		Username: "user@test.com",
		Password: "pass",
		Protocol: "tls",
		FromAddr: "sender@test.com",
		FromName: "Test",
		ToAddrs:  []string{"recipient@test.com"},
	}, slog.Default())

	err := mailer.Send("Subject", "Body")
	if err == nil {
		t.Fatal("expected explicit TLS to fail closed")
	}
	if !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("expected a STARTTLS refusal, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if authSeen {
		t.Error("credentials must not be sent over a plaintext connection")
	}
}

// splitHostPort is a test helper to split "host:port" into parts.
func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("Failed to split host:port: %v", err)
	}
	var port int
	fmt.Sscanf(portStr, "%d", &port)
	return host, port
}

// Mail goes out from the provider poll loops: a server that accepts the
// connection and then never answers must not hold the poll, or a shutdown,
// for longer than the session timeout.
func TestSMTPMailer_Send_BoundedWhenServerGoesQuiet(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	addr, ln := mockSMTPServer(t, func(conn net.Conn) {
		defer conn.Close()
		<-release // accept, then never send the greeting
	})
	defer ln.Close()

	host, port := splitHostPort(t, addr)
	mailer := NewSMTPMailer(SMTPConfig{
		Host: host, Port: port, Protocol: "none",
		FromAddr: "sender@test.com", ToAddrs: []string{"recipient@test.com"},
	}, slog.Default())
	mailer.sessionTimeout = 200 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- mailer.Send("Subject", "Body") }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Send to a silent server succeeded, want a timeout error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Send to a silent server did not return within the session timeout")
	}
}
