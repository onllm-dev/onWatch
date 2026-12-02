//go:build !windows

package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func fakeAgyProcess(t *testing.T, r *AntigravityCLIRunner) *agySession {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sess, err := r.launch(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.killSession(sess) })
	return sess
}

func TestAgyRunner_AwaitReadyWithoutGetUnleashData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Codeium-Csrf-Token") == "" {
			t.Error("missing managed session CSRF token")
		}
		switch req.URL.Path {
		case agyUserStatusRPC, agyQuotaSummaryRPC:
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	_, portText, _ := net.SplitHostPort(server.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	r := NewAntigravityCLIRunner(nil)
	defer r.Stop()
	sess := fakeAgyProcess(t, r)
	pid := sess.cmd.Process.Pid
	// Port discovery is fake too: never inspect or launch the user's agy.
	r.client.runCommand = func(_ context.Context, command string, _ ...string) ([]byte, error) {
		switch command {
		case "lsof":
			return []byte(fmt.Sprintf("agy %d user 10u IPv4 0x1 0t0 TCP 127.0.0.1:%d (LISTEN)\n", pid, port)), nil
		case "ss":
			return []byte(fmt.Sprintf("LISTEN 0 128 127.0.0.1:%d 0.0.0.0:* users:((\"agy\",pid=%d,fd=10))\n", port, pid)), nil
		default:
			return nil, fmt.Errorf("unexpected discovery command %s", command)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := r.awaitReady(ctx, sess)
	if err != nil || conn == nil || conn.Port != port {
		t.Fatalf("CLI readiness with removed legacy RPC: conn=%+v, err=%v", conn, err)
	}
}

func TestAgyRunner_ReapsNaturalExit(t *testing.T) {
	r := NewAntigravityCLIRunner(nil)
	defer r.Stop()
	path := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sess, err := r.launch(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.killSession(sess)
	select {
	case <-sess.waitDone:
		if sess.cmd.ProcessState == nil || !sess.cmd.ProcessState.Success() {
			t.Fatal("natural exit not reaped successfully")
		}
		previousSignal := agySignalProcessGroup
		var signalled bool
		agySignalProcessGroup = func(pid int, signal syscall.Signal) error {
			if pid != -sess.cmd.Process.Pid || signal != syscall.SIGKILL {
				t.Errorf("group signal = (%d, %v), want (%d, SIGKILL)", pid, signal, -sess.cmd.Process.Pid)
			}
			signalled = true
			return syscall.ESRCH
		}
		t.Cleanup(func() { agySignalProcessGroup = previousSignal })
		r.killSession(sess)
		if !signalled {
			t.Error("exited agy's child process group was not signalled")
		}
		r.client.runCommand = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := r.awaitReady(ctx, sess); !errors.Is(err, ErrAgyNotReady) {
			t.Errorf("early process exit should fail readiness immediately: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("natural exit never reaped")
	}
}

func TestAgyRunner_TeardownReapsManagedPTYProcess(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_readiness_%v", failure), func(t *testing.T) {
			r := NewAntigravityCLIRunner(nil)
			defer r.Stop()
			sess := fakeAgyProcess(t, r)
			if failure {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := r.awaitReady(ctx, sess); err == nil {
					t.Fatal("cancelled readiness unexpectedly succeeded")
				}
				r.killSession(sess)
			} else {
				r.sess = sess
				r.Stop()
			}
			if sess.cmd.ProcessState == nil {
				t.Fatal("managed PTY process was killed but never waited/reaped")
			}
		})
	}
}
