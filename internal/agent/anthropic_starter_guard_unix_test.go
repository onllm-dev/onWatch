//go:build !windows

package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
)

// SetAutoStartCheck wires the real starter when no fake is injected. Under
// `go test` that starter must never launch a claude found on PATH (the
// developer's real Claude Code), only one named by ANTHROPIC_STARTER_CLI_PATH.
func TestSetAutoStartCheck_RealStarterNeverRunsDiscoveredCLIUnderTest(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false}'\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("ANTHROPIC_STARTER_CLI_PATH", "")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	a := NewAnthropicAgent(nil, nil, nil, time.Minute, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), nil)
	a.SetAutoStartCheck(func() bool { return true })
	if a.starter.pinger == nil {
		t.Fatal("SetAutoStartCheck wired no starter")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.starter.pinger.Ping(ctx); !errors.Is(err, api.ErrAnthropicStarterTestGuard) {
		t.Fatalf("Ping err = %v, want ErrAnthropicStarterTestGuard", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the claude on PATH ran under go test (stat: %v)", err)
	}
}
