//go:build !windows

package api

import (
	"context"
	"errors"
	"testing"
)

// In test mode the real Keychain and secret-service keyring are never
// touched: tests must not read (or prompt for) the developer's credentials.
// Seams a test replaces with a stub are unaffected.
func TestCredentialStoreCommandsRefuseInTestMode(t *testing.T) {
	if !IsTestMode() {
		t.Fatal("TestMain must enable test mode")
	}
	ctx := context.Background()

	if _, err := museKeychainLookup(ctx, "security", "find-generic-password", "-s", museKeychainService, "-a", museKeychainAccount, "-w"); !errors.Is(err, errCredentialCommandInTestMode) {
		t.Fatalf("muse Keychain lookup err = %v, want it refused in test mode", err)
	}
	for _, tool := range []string{"security", "secret-tool"} {
		if err := cursorBoundedCommand(ctx, tool, "find-generic-password").Run(); !errors.Is(err, errCredentialCommandInTestMode) {
			t.Fatalf("cursor %s err = %v, want it refused in test mode", tool, err)
		}
	}
	// A stub binary (a test's own script) still runs.
	if err := cursorBoundedCommand(ctx, "/bin/sh", "-c", "exit 0").Run(); err != nil {
		t.Fatalf("stub command err = %v, want it to run", err)
	}
}
