package web

import (
	"strings"
	"testing"
)

// The Alibaba account dialog says that the login_aliyunid_ticket cookie alone
// is enough, in both the provider description and the new-account
// placeholder, so users do not export every cookie in the browser.
func TestFrontend_AlibabaCookieHintMentionsTicket(t *testing.T) {
	t.Parallel()
	data, err := frontendSource()
	if err != nil {
		t.Fatalf("read frontend source: %v", err)
	}
	js := string(data)
	for _, want := range []string{
		"desc: 'Manage Alibaba Token Plan accounts. Paste login_aliyunid_ticket=",
		`id="alibaba-new-key" class="settings-input" rows="4" placeholder="login_aliyunid_ticket=`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("frontend source is missing %q", want)
		}
	}
}
