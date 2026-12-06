package web

import (
	"strings"
	"testing"
)

// The Alibaba and MiniMax regions are user-controlled (env or dashboard). The
// places that interpolate them into HTML must escape them.
func TestAppJS_AlibabaRegionIsEscaped(t *testing.T) {
	appJS := readStaticAppJS(t)

	if strings.Contains(appJS, "`Alibaba account: ${escapeHtml(account.name)}${account.region ? ' (' + account.region + ')' : ''}`") {
		t.Error("the Alibaba provider section still interpolates account.region unescaped")
	}
	if !strings.Contains(appJS, "`Alibaba account: ${escapeHtml(account.name)}${account.region ? ' (' + escapeHTML(account.region) + ')' : ''}`") {
		t.Error("the Alibaba provider section must escape account.region")
	}
	if strings.Contains(appJS, "${isDeleted ? 'Deleted' : regionLabel + ' - ' + (account.hasCookies ? 'Cookies configured' : 'No cookies set')}") {
		t.Error("the Alibaba account list still interpolates regionLabel unescaped")
	}
	if !strings.Contains(appJS, "${isDeleted ? 'Deleted' : escapeHTML(regionLabel) + ' - ' + (account.hasCookies ? 'Cookies configured' : 'No cookies set')}") {
		t.Error("the Alibaba account list must escape regionLabel")
	}

	// The MiniMax provider section escapes its region the same way. Its account
	// list maps the region to a fixed "China"/"Global" label, so that stays raw.
	if !strings.Contains(appJS, "`MiniMax account: ${escapeHtml(account.name)}${account.region ? ' (' + escapeHTML(account.region) + ')' : ''}`") {
		t.Error("the MiniMax provider section must escape account.region")
	}
	if !strings.Contains(appJS, "${isDeleted ? 'Deleted' : regionLabel + ' - ' + (account.hasKey ? 'Key configured' : 'No key set')}") {
		t.Error("the MiniMax region label render should be left unchanged")
	}
}
