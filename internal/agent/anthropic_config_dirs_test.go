package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/testutil/testhome"
)

// Only existing absolute dirs other than ~/.claude are kept, once each.
func TestValidAnthropicConfigDirs(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	work := filepath.Join(home, ".claude-work")
	for _, d := range []string{filepath.Join(home, ".claude"), work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(home, "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := ValidAnthropicConfigDirs([]string{
		work, work + "/", "relative/dir", filepath.Join(home, ".claude"), file, filepath.Join(home, "missing"), "",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if len(got) != 1 || got[0] != canonicalDir(work) {
		t.Fatalf("dirs = %v, want only %s", got, work)
	}
}

func readStatusLine(t *testing.T, settingsPath string) string {
	t.Helper()
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read %s: %v", settingsPath, err)
	}
	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	return getCurrentStatusLineCommand(settings)
}

// A config dir listed in ANTHROPIC_CONFIG_DIRS gets the statusline hook like
// ~/.claude, keeping its own statusline command, and keeps its other settings.
func TestSetupStatuslineBridge_ConfigDirs(t *testing.T) {
	home := t.TempDir()
	testhome.SetTestHome(t, home)
	stubBridgeShell(t, true)
	work := filepath.Join(home, ".claude-work")
	for _, d := range []string{filepath.Join(home, ".claude"), work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	workSettings := filepath.Join(work, "settings.json")
	if err := os.WriteFile(workSettings, []byte(`{"model":"opus","statusLine":{"type":"command","command":"my-status"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	SetStatuslineBridgeConfigDirs([]string{work})
	t.Cleanup(func() { SetStatuslineBridgeConfigDirs(nil) })

	if err := SetupStatuslineBridge(slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if cmd := readStatusLine(t, filepath.Join(home, ".claude", "settings.json")); !hasBridgeSnippet(cmd) {
		t.Fatalf("~/.claude statusline = %q, want the bridge", cmd)
	}
	cmd := readStatusLine(t, workSettings)
	if !hasBridgeSnippet(cmd) || !strings.HasSuffix(cmd, " | my-status") {
		t.Fatalf("work statusline = %q, want the bridge piped into my-status", cmd)
	}
	data, _ := os.ReadFile(workSettings)
	if !strings.Contains(string(data), `"model": "opus"`) {
		t.Fatalf("work settings lost other keys: %s", data)
	}

	if err := DisableStatuslineBridge(slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if cmd := readStatusLine(t, workSettings); cmd != "my-status" {
		t.Fatalf("after disable work statusline = %q, want my-status restored", cmd)
	}
}

// A configured dir is known before any session in it reports, so the login
// poller can poll it right away; its token stays read-only.
func TestRegisterAnthropicConfigDirs(t *testing.T) {
	logins := newClaudeLogins(t, "uuid-a")
	work := filepath.Join(logins.home, ".claude-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	writeClaudeJSON(t, filepath.Join(work, ".claude.json"), "uuid-work", "Ann", "default_claude_max_5x")
	st, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := NewAnthropicAccountRouter(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

	RegisterAnthropicConfigDirs(r, []string{canonicalDir(work)}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	dirs := r.ConfigDirs()
	if len(dirs) != 1 || dirs[0] != canonicalDir(work) {
		t.Fatalf("config dirs = %v, want %s", dirs, work)
	}
	accounts, _ := st.QueryAnthropicAccounts()
	var found bool
	for _, a := range accounts {
		if a.ExternalID == "uuid-work" && !a.IsDefault && a.Label == "Ann (Max 5x)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("accounts = %+v, want the work login as its own account", accounts)
	}
}
