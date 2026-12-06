package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The optional overrides stay commented out: an active one would replace the
// limit and reset day reported by Ollama.
func TestWriteEnvFileOllama(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	cfg := &setupConfig{
		ollamaKey:    "ollama_key",
		adminUser:    "admin",
		adminPass:    "secret",
		port:         9211,
		pollInterval: 120,
	}
	if err := writeEnvFile(path, cfg); err != nil {
		t.Fatalf("writeEnvFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "OLLAMA_") {
			active = append(active, line)
		}
	}
	if !slices.Equal(active, []string{"OLLAMA_API_KEY=ollama_key"}) {
		t.Fatalf("active Ollama settings = %q, want only the key:\n%s", active, data)
	}
}
