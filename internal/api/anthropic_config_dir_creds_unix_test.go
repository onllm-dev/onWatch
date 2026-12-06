//go:build !windows

package api

import (
	"errors"
	"runtime"
	"testing"
)

// The Keychain item is read (never written) under the dir's own service name,
// and preferred over the file.
func TestReadAnthropicConfigDirCredentialsFromKeychain(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the Keychain is macOS only")
	}
	dir := t.TempDir()
	want := AnthropicConfigDirKeychainService(dir)
	var calls [][]string
	orig := credentialCommand
	credentialCommand = func(name, stdin string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		for i, a := range args {
			if a == "-s" && i+1 < len(args) && args[i+1] == want {
				return []byte(configDirCredsJSON), nil
			}
		}
		return nil, errors.New("no item")
	}
	defer func() { credentialCommand = orig }()

	creds, err := ReadAnthropicConfigDirCredentials(dir)
	if err != nil || creds == nil || creds.RefreshToken != "sk-ant-ort01-profile" {
		t.Fatalf("creds = %+v, %v", creds, err)
	}
	for _, c := range calls {
		if c[0] != "security" || c[1] != "find-generic-password" {
			t.Errorf("credential helper call %v: only find-generic-password reads are allowed", c)
		}
	}
}
