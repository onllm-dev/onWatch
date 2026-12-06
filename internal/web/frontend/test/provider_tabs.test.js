// The provider tab row scrolls horizontally and its active tab is server-rendered.
// With many providers the row overflows, so on load setupProviderSelector()
// scrolls the active tab into view and marks the edges that hide more tabs; the
// account pickers live beside the page title so they never narrow the row.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

await import('../legacy.js');

const { scrollActiveProviderTabIntoView, setupProviderSelector } = globalThis;

function tabRow({ scrollWidth, clientWidth, scrollLeft = 0 }) {
  document.body.innerHTML = `
    <div class="provider-tabs" id="provider-tabs">
      <button class="provider-tab" data-provider="anthropic">Anthropic</button>
      <button class="provider-tab active" data-provider="codex">Codex</button>
      <button class="provider-tab" data-provider="both">All</button>
    </div>`;
  const tabs = document.getElementById('provider-tabs');
  // happy-dom does no layout: give the row the geometry of an overflowing one.
  Object.defineProperty(tabs, 'scrollWidth', { value: scrollWidth, configurable: true });
  Object.defineProperty(tabs, 'clientWidth', { value: clientWidth, configurable: true });
  tabs.scrollLeft = scrollLeft;
  return tabs;
}

afterEach(() => {
  document.body.innerHTML = '';
  vi.restoreAllMocks();
});

describe('provider tab activation', () => {
  it('scrolls the active tab into view without scrolling the page', () => {
    const tabs = tabRow({ scrollWidth: 1000, clientWidth: 400 });
    const active = tabs.querySelector('.provider-tab.active');
    const scrollIntoView = vi.fn();
    Object.defineProperty(active, 'scrollIntoView', { value: scrollIntoView, configurable: true });

    setupProviderSelector();

    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest', inline: 'nearest' });
  });

  describe('once web fonts are in', () => {
    let resolveFonts;
    beforeEach(() => {
      const ready = new Promise((r) => { resolveFonts = r; });
      Object.defineProperty(document, 'fonts', { value: { ready }, configurable: true });
    });
    afterEach(() => {
      delete document.fonts;
    });

    function setupWithSpy() {
      const tabs = tabRow({ scrollWidth: 1000, clientWidth: 400 });
      const scrollIntoView = vi.fn();
      Object.defineProperty(tabs.querySelector('.provider-tab.active'), 'scrollIntoView', {
        value: scrollIntoView,
        configurable: true,
      });
      setupProviderSelector();
      return { tabs, scrollIntoView };
    }

    it('scrolls the active tab into view again', async () => {
      const { scrollIntoView } = setupWithSpy();

      resolveFonts();
      await Promise.resolve();
      await Promise.resolve();

      expect(scrollIntoView).toHaveBeenCalledTimes(2);
    });

    it('leaves the row alone when the user scrolled it before the fonts loaded', async () => {
      const { tabs, scrollIntoView } = setupWithSpy();

      tabs.scrollLeft = 250;
      resolveFonts();
      await Promise.resolve();
      await Promise.resolve();

      expect(scrollIntoView).toHaveBeenCalledTimes(1);
      expect(tabs.scrollLeft).toBe(250);
    });
  });

  it('keeps a scrolled-to tab clear of the 24px edge fade', () => {
    const css = readFileSync(resolve(process.cwd(), '..', 'static', 'style.css'), 'utf8');
    const block = css.match(/^\.provider-tabs\s*\{([^}]*)\}/m)[1];
    expect(css).toMatch(/\.provider-tabs\.can-scroll-left\s*\{[^}]*#000 24px/);
    expect(block).toMatch(/scroll-padding-inline:\s*24px;/);
  });

  it('does nothing when there is no tab row', () => {
    expect(() => scrollActiveProviderTabIntoView()).not.toThrow();
    expect(() => setupProviderSelector()).not.toThrow();
  });
});

describe('provider tab overflow cue', () => {
  it('marks the right edge when more tabs are hidden to the right', () => {
    const tabs = tabRow({ scrollWidth: 1000, clientWidth: 400, scrollLeft: 0 });

    scrollActiveProviderTabIntoView(tabs);

    expect(tabs.classList.contains('can-scroll-right')).toBe(true);
    expect(tabs.classList.contains('can-scroll-left')).toBe(false);
  });

  it('marks both edges mid-scroll and updates as the row scrolls', () => {
    const tabs = tabRow({ scrollWidth: 1000, clientWidth: 400, scrollLeft: 0 });
    setupProviderSelector();

    tabs.scrollLeft = 300;
    tabs.dispatchEvent(new Event('scroll'));
    expect(tabs.classList.contains('can-scroll-left')).toBe(true);
    expect(tabs.classList.contains('can-scroll-right')).toBe(true);

    tabs.scrollLeft = 600;
    tabs.dispatchEvent(new Event('scroll'));
    expect(tabs.classList.contains('can-scroll-left')).toBe(true);
    expect(tabs.classList.contains('can-scroll-right')).toBe(false);
  });

  it('shows no cue when every tab fits', () => {
    const tabs = tabRow({ scrollWidth: 400, clientWidth: 400 });

    scrollActiveProviderTabIntoView(tabs);

    expect(tabs.classList.contains('can-scroll-left')).toBe(false);
    expect(tabs.classList.contains('can-scroll-right')).toBe(false);
  });
});

describe('dashboard header markup', () => {
  const html = readFileSync(resolve(process.cwd(), '..', 'templates', 'dashboard.html'), 'utf8');
  const header = html.slice(html.indexOf('<header class="app-header">'), html.indexOf('</header>'));

  it('keeps the account pickers out of the header so they cannot narrow the tab row', () => {
    expect(header).toContain('id="provider-tabs"');
    for (const id of ['codex-profile-dropdown', 'minimax-profile-dropdown', 'alibaba-profile-dropdown']) {
      expect(header).not.toContain(`id="${id}"`);
      expect(html).toContain(`id="${id}"`);
    }
  });

  it('ties the notification bell to the menu it expands', () => {
    expect(header).toMatch(/id="notification-bell"[^>]*aria-expanded="false"/);
    expect(header).toMatch(/id="notification-bell"[^>]*aria-controls="notification-dropdown"/);
  });
});
