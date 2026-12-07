package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRelease serves a release API, the platform binary and SHA256SUMS. sums
// is the SHA256SUMS body; an empty string serves 404 for it.
func fakeRelease(t *testing.T, version string, payload []byte, sums string) *Updater {
	t.Helper()
	asset := binaryAssetName()
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v" + version + "/" + asset:
			_, _ = w.Write(payload)
		case "/v" + version + "/SHA256SUMS":
			if sums == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dl.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v" + version})
	}))
	t.Cleanup(api.Close)

	u := NewUpdater("1.0.0", slog.Default())
	u.apiURL = api.URL
	u.downloadURL = dl.URL
	return u
}

// installedBinary points Apply at a temp "installed" binary and returns its
// path and content.
func installedBinary(t *testing.T) (string, []byte) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "onwatch")
	content := []byte("\x7fELF-installed-binary")
	if err := os.WriteFile(exe, content, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := executablePath
	executablePath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { executablePath = prev })
	return exe, content
}

func sha256Line(payload []byte, name string) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func assertUnchanged(t *testing.T, exe string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("installed binary is gone: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("installed binary was replaced")
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), "onwatch.tmp.*"))
	if len(leftovers) != 0 {
		t.Fatalf("temp download left behind: %v", leftovers)
	}
}

func TestApply_InstallsABinaryThatMatchesSHA256SUMS(t *testing.T) {
	exe, _ := installedBinary(t)
	payload := []byte("\x7fELF-new-release-binary")
	sums := sha256Line([]byte("other"), "onwatch-other-os") + sha256Line(payload, binaryAssetName())
	u := fakeRelease(t, "99.1.0", payload, sums)

	if err := u.Apply(); err != nil {
		t.Fatalf("Apply() = %v", err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != string(payload) {
		t.Fatal("binary was not replaced with the verified download")
	}
}

func TestApply_RefusesABinaryThatDoesNotMatchSHA256SUMS(t *testing.T) {
	exe, before := installedBinary(t)
	payload := []byte("\x7fELF-tampered-binary")
	u := fakeRelease(t, "99.1.1", payload, sha256Line([]byte("\x7fELF-the-real-binary"), binaryAssetName()))

	err := u.Apply()
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Apply() = %v, want a checksum mismatch", err)
	}
	assertUnchanged(t, exe, before)
}

func TestApply_RefusesWithoutAChecksumForThePlatform(t *testing.T) {
	payload := []byte("\x7fELF-new-release-binary")
	for name, sums := range map[string]string{
		"no SHA256SUMS":       "",
		"platform not listed": sha256Line(payload, "onwatch-plan9-mips"),
		"malformed digest":    "zz  " + binaryAssetName() + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			exe, before := installedBinary(t)
			u := fakeRelease(t, "99.1.2", payload, sums)
			if err := u.Apply(); err == nil || !strings.Contains(err.Error(), "SHA256SUMS") {
				t.Fatalf("Apply() = %v, want a SHA256SUMS error", err)
			}
			assertUnchanged(t, exe, before)
		})
	}
}

func TestApply_RefusesADownloadOverTheSizeLimit(t *testing.T) {
	exe, before := installedBinary(t)
	payload := []byte("\x7fELF" + strings.Repeat("x", 64))
	u := fakeRelease(t, "99.1.3", payload, sha256Line(payload, binaryAssetName()))
	u.maxDownloadBytes = 32

	err := u.Apply()
	if err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("Apply() = %v, want a size limit error", err)
	}
	assertUnchanged(t, exe, before)
}

func TestParseSHA256Sums(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	digest := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"text mode", digest + "  onwatch-linux-amd64\n", true},
		{"binary mode", digest + " *onwatch-linux-amd64\n", true},
		{"uppercase digest", strings.ToUpper(digest) + "  onwatch-linux-amd64\n", true},
		{"other assets only", digest + "  onwatch-linux-arm64\n", false},
		{"prefix of another name", digest + "  onwatch-linux-amd64.exe\n", false},
		{"short digest", digest[:10] + "  onwatch-linux-amd64\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSHA256Sums([]byte(tc.body), "onwatch-linux-amd64")
			if tc.ok != (err == nil) {
				t.Fatalf("parseSHA256Sums err = %v, want ok=%v", err, tc.ok)
			}
			if tc.ok && fmt.Sprintf("%x", got) != digest {
				t.Fatalf("digest = %x, want %s", got, digest)
			}
		})
	}
}

// A swap that fails must leave the installed binary in place, never a gap
// where it was removed and the new one did not land.
func TestReplaceBinary_KeepsTheOldBinaryWhenTheSwapFails(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "onwatch")
	if err := os.WriteFile(exe, []byte("installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceBinary(exe, filepath.Join(dir, "onwatch.tmp.missing"), slog.Default()); err == nil {
		t.Fatal("replaceBinary with a missing download succeeded")
	}
	got, err := os.ReadFile(exe)
	if err != nil || string(got) != "installed" {
		t.Fatalf("installed binary after a failed swap = %q, %v; want it untouched", got, err)
	}
}

func TestRefuseHTTPSDowngrade(t *testing.T) {
	req := func(raw string) *http.Request {
		r, err := http.NewRequest("GET", raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	from := []*http.Request{req("https://github.com/onllm-dev/onwatch/releases/download/v1/x")}
	if err := refuseHTTPSDowngrade(req("https://objects.githubusercontent.com/x"), from); err != nil {
		t.Fatalf("https to https redirect refused: %v", err)
	}
	if err := refuseHTTPSDowngrade(req("http://objects.githubusercontent.com/x"), from); err == nil {
		t.Fatal("https to http redirect followed, want refused")
	}
	if err := refuseHTTPSDowngrade(req("http://127.0.0.1/x"), []*http.Request{req("http://127.0.0.1/y")}); err != nil {
		t.Fatalf("http to http redirect refused: %v", err)
	}
}

// A transient failure fetching SHA256SUMS is retried like the binary.
func TestApply_RetriesATransientSHA256SUMSFailure(t *testing.T) {
	exe, _ := installedBinary(t)
	payload := []byte("\x7fELF-new-release-binary")
	asset := binaryAssetName()
	var sumsRequests atomic.Int32
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v99.1.4/" + asset:
			_, _ = w.Write(payload)
		case "/v99.1.4/SHA256SUMS":
			if sumsRequests.Add(1) == 1 {
				time.Sleep(150 * time.Millisecond) // past the download timeout
				return
			}
			_, _ = w.Write([]byte(sha256Line(payload, asset)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dl.Close()
	api := newUpdateVersionServer(t, "99.1.4")
	defer api.Close()

	u := NewUpdater("1.0.0", slog.Default())
	u.apiURL = api.URL
	u.downloadURL = dl.URL
	u.downloadTimeout = 50 * time.Millisecond
	u.downloadRetryBackoff = time.Millisecond

	if err := u.Apply(); err != nil {
		t.Fatalf("Apply() = %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != string(payload) {
		t.Fatal("binary was not replaced after the SHA256SUMS retry")
	}
}
