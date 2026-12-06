"""Screenshot the dashboard for design review (driven by TestDashboardUIPreview).

usage: ui_preview.py <base-url> <session-token> <out-dir>

Every request that is not to the loopback test server is aborted, so the page
must render with no third-party assets.
"""
import os
import sys
from urllib.parse import urlparse

from playwright.sync_api import sync_playwright

base, token, out = sys.argv[1], sys.argv[2], sys.argv[3]
os.makedirs(out, exist_ok=True)
host = urlparse(base).hostname
pages = (os.environ.get("ONWATCH_UI_PREVIEW_PAGES") or "anthropic,codex,both").split(",")
viewports = {"desktop": (1440, 900), "wide": (1920, 1080), "phone": (390, 844)}
blocked = []


def guard(route):
    if urlparse(route.request.url).hostname == host:
        route.continue_()
    else:
        blocked.append(route.request.url)
        route.abort()


with sync_playwright() as p:
    # ONWATCH_UI_PREVIEW_BROWSER: a Chromium/headless-shell binary, used when
    # the Playwright-managed one is missing or a different build.
    exe = os.environ.get("ONWATCH_UI_PREVIEW_BROWSER") or None
    browser = p.chromium.launch(executable_path=exe)
    for theme in ("light", "dark"):
        for vp_name, (w, h) in viewports.items():
            ctx = browser.new_context(viewport={"width": w, "height": h}, device_scale_factor=1)
            ctx.add_cookies([{"name": "onwatch_session", "value": token, "url": base}])
            ctx.add_init_script(f"localStorage.setItem('onwatch-theme', '{theme}');")
            ctx.route("**/*", guard)
            page = ctx.new_page()
            errors = []
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.on("console", lambda m: m.type == "error" and errors.append("console: " + m.text))
            page.on("response", lambda r: r.status >= 400 and errors.append(f"HTTP {r.status} {r.url}"))
            for provider in pages:
                page.goto(f"{base}/?provider={provider}", wait_until="networkidle")
                # History sections load when scrolled into view.
                page.evaluate("window.scrollTo(0, document.body.scrollHeight)")
                page.wait_for_timeout(800)
                page.evaluate("window.scrollTo(0, 0)")
                page.wait_for_timeout(int(os.environ.get('ONWATCH_UI_PREVIEW_WAIT_MS') or 2500))
                name = f"{provider}-{vp_name}-{theme}.png"
                page.screenshot(path=os.path.join(out, name), full_page=True)
                print("saved", name)
            # The insights list opened, then closed again: the chart beside it
            # must return to its height and the rows must keep their spacing.
            if "anthropic" in pages:
                page.goto(f"{base}/?provider=anthropic", wait_until="networkidle")
                page.wait_for_timeout(1500)
                more = page.locator(".insights-more-btn")
                split = page.locator(".overview-split")
                if more.count() and split.count():
                    before = split.bounding_box()
                    more.first.click()
                    page.wait_for_timeout(1500)
                    split.screenshot(path=os.path.join(out, f"insights-open-{vp_name}-{theme}.png"))
                    opened = split.bounding_box()
                    page.locator(".insights-more-btn").first.click()
                    page.wait_for_timeout(1500)
                    split.screenshot(path=os.path.join(out, f"insights-closed-{vp_name}-{theme}.png"))
                    after = split.bounding_box()
                    print("insights split height:", vp_name, theme, round(before["height"]), round(opened["height"]), round(after["height"]))
            # The Anthropic account picker, when there are two logins.
            if "anthropic" in pages:
                page.goto(f"{base}/?provider=anthropic", wait_until="networkidle")
                picker = page.locator("#anthropic-profile-trigger")
                if picker.is_visible():
                    picker.click()
                    page.wait_for_timeout(200)
                    page.screenshot(path=os.path.join(out, f"anthropic-picker-{vp_name}-{theme}.png"))
                    page.locator("#anthropic-profile-menu [role=option]").last.click()
                    page.wait_for_timeout(2500)
                    print("after switch:", vp_name, theme, page.evaluate(
                        "() => { const c = document.getElementById('usage-chart'); const ch = window.Chart && Chart.getChart(c);"
                        " return { account: State.anthropicAccount, datasets: ch ? ch.data.datasets.map(d => [d.label, d.data.length,"
                        " d.data.length ? d.data[0] : null, d.data.length ? d.data[d.data.length - 1] : null]) : -1,"
                        " canvas: c ? [c.width, c.height, getComputedStyle(c).display] : null,"
                        " cards: [...document.querySelectorAll('#quota-grid-anthropic .quota-card')].map(e => e.dataset.quota) }; }"))
                    # Viewport first: a full-page capture resizes the page, and the
                    # chart is still animating that resize for a moment after.
                    page.screenshot(path=os.path.join(out, f"anthropic-second-login-viewport-{vp_name}-{theme}.png"))
                    page.screenshot(path=os.path.join(out, f"anthropic-second-login-{vp_name}-{theme}.png"), full_page=True)
                    # Back to the first login from the keyboard alone.
                    picker.focus()
                    page.keyboard.press("Enter")
                    page.keyboard.press("Home")
                    page.keyboard.press("Enter")
                    page.wait_for_timeout(1500)
                    print("keyboard switch back:", vp_name, theme, page.evaluate(
                        "() => ({ account: State.anthropicAccount, focused: document.activeElement && document.activeElement.id,"
                        " label: document.getElementById('anthropic-profile-label').textContent })"))
            # The provider switcher, open, on the first page.
            page.goto(f"{base}/?provider={pages[0]}", wait_until="networkidle")
            trigger = page.locator("#provider-switcher-trigger")
            if trigger.count():
                trigger.click()
                page.wait_for_timeout(300)
                page.screenshot(path=os.path.join(out, f"switcher-{vp_name}-{theme}.png"))
            for e in errors:
                print("PAGE ERROR", vp_name, theme, e)
            ctx.close()
    browser.close()
for u in sorted(set(blocked)):
    print("BLOCKED", u)
