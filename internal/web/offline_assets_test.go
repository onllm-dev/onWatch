package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/onllm-dev/onwatch/v2/internal/config"
	"github.com/onllm-dev/onwatch/v2/internal/store"
)

// The dashboard loads every script, stylesheet and font from its own origin,
// so it works offline and sends no request metadata to a CDN. Chart.js and
// its date adapter are embedded under /static/lib and served under the base
// path, and the CSP allows nothing but 'self' for scripts, styles and fonts.
func TestDashboardMakesNoThirdPartyAssetRequests(t *testing.T) {
	assetRef := regexp.MustCompile(`<(?:script|link|img)\b[^>]*\b(?:src|href)="([^"]+)"`)
	for _, bp := range []string{"", "/watch"} {
		t.Run("bp="+bp, func(t *testing.T) {
			db, err := store.New(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			h := NewHandler(db, nil, nil, nil, &config.Config{BasePath: bp})
			hash, err := HashPassword("test-password")
			if err != nil {
				t.Fatal(err)
			}
			s := NewServer(9211, h, slog.Default(), "admin", hash, "", bp, "", nil)
			get := func(path string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.SetBasicAuth("admin", "test-password")
				w := httptest.NewRecorder()
				s.httpServer.Handler.ServeHTTP(w, r)
				return w
			}

			// Render the page with the handler (no session needed) and take the
			// headers from the full server stack.
			page := httptest.NewRecorder()
			h.Dashboard(page, httptest.NewRequest(http.MethodGet, "/", nil))
			if page.Code != http.StatusOK {
				t.Fatalf("dashboard: %d", page.Code)
			}
			body := page.Body.String()
			for _, m := range assetRef.FindAllStringSubmatch(body, -1) {
				ref := m[1]
				if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "//") {
					t.Errorf("dashboard references third-party asset %q", ref)
				}
			}
			for _, asset := range []string{
				"/static/lib/chart-4.4.1.umd.min.js",
				"/static/lib/chartjs-adapter-date-fns-3.0.0.bundle.min.js",
			} {
				if !strings.Contains(body, `src="`+bp+asset+`"`) {
					t.Errorf("dashboard does not load %s under the base path", asset)
				}
				w := get(bp + asset)
				if w.Code != http.StatusOK || w.Body.Len() < 10000 {
					t.Errorf("%s: status %d, %d bytes", asset, w.Code, w.Body.Len())
				}
				if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
					t.Errorf("%s: Content-Type %q", asset, ct)
				}
			}

			csp := get(bp + "/login").Header().Get("Content-Security-Policy")
			for _, directive := range []string{"script-src 'self';", "font-src 'self';", "style-src 'self' 'unsafe-inline';"} {
				if !strings.Contains(csp, directive) {
					t.Errorf("CSP %q lacks %q", csp, directive)
				}
			}
			if strings.Contains(csp, "jsdelivr") || strings.Contains(csp, "googleapis") || strings.Contains(csp, "gstatic") {
				t.Errorf("CSP still allows a CDN: %q", csp)
			}
		})
	}
}
