// The header has a permanent All link and a searchable provider switcher whose
// options are links (?provider=x). These tests drive the switcher: open/close,
// search, keyboard highlight and Enter, Escape with focus return, the saved
// default, and the markup contract with dashboard.html.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';

await import('../legacy.js');

const { setupProviderSelector } = globalThis;

function nav(current = 'codex') {
  const option = (
    p,
    label,
  ) => `<a class="provider-tab${p === current ? ' active' : ''}" id="provider-option-${p}"
      href="/?provider=${p}" data-provider="${p}" role="option" aria-selected="${p === current}">
      <span class="provider-tab-label">${label}</span></a>`;
  document.body.innerHTML = `
    <nav class="provider-nav" id="provider-nav" data-default-provider="anthropic">
      <a class="provider-tab provider-nav-all" href="/?provider=both" data-provider="both">All</a>
      <div class="provider-switcher">
        <button type="button" id="provider-switcher-trigger" aria-expanded="false" aria-controls="provider-switcher-panel">Codex</button>
        <div id="provider-switcher-panel" role="dialog" hidden>
          <input type="search" id="provider-switcher-search">
          <div class="provider-tabs" id="provider-tabs" role="listbox">
            ${option('anthropic', 'Anthropic')}${option('codex', 'Codex')}${option('opencode', 'OpenCode Go')}
          </div>
          <p id="provider-switcher-empty" hidden>No provider matches.</p>
        </div>
      </div>
    </nav>
    <button id="elsewhere">elsewhere</button>`;
  setupProviderSelector();
  return {
    trigger: document.getElementById('provider-switcher-trigger'),
    panel: document.getElementById('provider-switcher-panel'),
    search: document.getElementById('provider-switcher-search'),
    option: (p) => document.getElementById(`provider-option-${p}`),
  };
}

const key = (el, k) => el.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true }));
const highlighted = () => document.querySelector('.provider-tab.highlighted')?.dataset.provider;

afterEach(() => {
  document.body.innerHTML = '';
  localStorage.clear();
  vi.restoreAllMocks();
});

describe('provider switcher', () => {
  it('opens on click, focuses the search and highlights the current provider', () => {
    const { trigger, panel, search } = nav('codex');
    trigger.click();
    expect(panel.hidden).toBe(false);
    expect(trigger.getAttribute('aria-expanded')).toBe('true');
    expect(document.activeElement).toBe(search);
    expect(highlighted()).toBe('codex');
    expect(search.getAttribute('aria-activedescendant')).toBe('provider-option-codex');
  });

  it('filters by name or key and says so when nothing matches', () => {
    const { trigger, search, option } = nav();
    trigger.click();
    search.value = 'go';
    search.dispatchEvent(new Event('input'));
    expect(option('opencode').hidden).toBe(false);
    expect(option('anthropic').hidden).toBe(true);
    expect(highlighted()).toBe('opencode');

    search.value = 'zzz';
    search.dispatchEvent(new Event('input'));
    expect(document.getElementById('provider-switcher-empty').hidden).toBe(false);
    expect(highlighted()).toBeUndefined();
  });

  it('moves the highlight with the arrow keys, wrapping, and opens it with Enter', () => {
    const { trigger, search, option } = nav('codex');
    trigger.click();
    key(search, 'ArrowDown');
    expect(highlighted()).toBe('opencode');
    key(search, 'ArrowDown');
    expect(highlighted()).toBe('anthropic');
    key(search, 'ArrowUp');
    expect(highlighted()).toBe('opencode');

    const click = vi.fn((e) => e.preventDefault());
    option('opencode').addEventListener('click', click);
    key(search, 'Enter');
    expect(click).toHaveBeenCalledTimes(1);
    expect(localStorage.getItem('onwatch-default-provider')).toBe('opencode');
  });

  it('closes on Escape and returns focus to the trigger', () => {
    const { trigger, panel, search } = nav();
    trigger.click();
    key(search, 'Escape');
    expect(panel.hidden).toBe(true);
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(trigger);
  });

  it('closes when the pointer goes down outside it', () => {
    const { trigger, panel } = nav();
    trigger.click();
    document.getElementById('elsewhere').dispatchEvent(new Event('pointerdown', { bubbles: true }));
    expect(panel.hidden).toBe(true);
  });

  it('opens from the keyboard with ArrowDown on the trigger', () => {
    const { trigger, panel } = nav();
    key(trigger, 'ArrowDown');
    expect(panel.hidden).toBe(false);
  });

  it('remembers the All link as the default page too', () => {
    nav();
    const all = document.querySelector('.provider-nav-all');
    all.addEventListener('click', (e) => e.preventDefault());
    all.click();
    expect(localStorage.getItem('onwatch-default-provider')).toBe('both');
  });

  it('does nothing without the nav', () => {
    expect(() => setupProviderSelector()).not.toThrow();
  });
});

describe('dashboard header markup', () => {
  const html = readFileSync(resolve(process.cwd(), '..', 'templates', 'dashboard.html'), 'utf8');
  const header = html.slice(html.indexOf('<header class="app-header">'), html.indexOf('</header>'));

  it('renders providers as links in a labelled listbox behind a dialog trigger', () => {
    expect(header).toContain('id="provider-tabs"');
    expect(header).toMatch(/id="provider-switcher-trigger"[^>]*aria-expanded="false"/);
    expect(header).toMatch(/id="provider-switcher-panel" role="dialog"[^>]*hidden/);
    expect(header).toMatch(
      /<a class="provider-tab [^"]*" id="provider-option-\{\{\.\}\}" href="\{\{\$\.BasePath\}\}\/\?provider=\{\{\.\}\}"/,
    );
    expect(header).toContain('data-default-provider="{{index .Providers 0}}"');
  });

  it('puts the account pickers on the provider line: switcher, account, then All', () => {
    const nav = header.slice(header.indexOf('<nav class="provider-nav"'), header.indexOf('</nav>'));
    const switcher = nav.indexOf('id="provider-switcher"');
    const accounts = nav.indexOf('{{template "header-accounts" .}}');
    const all = nav.indexOf('provider-nav-all');
    expect(switcher).toBeGreaterThan(-1);
    expect(accounts).toBeGreaterThan(switcher);
    expect(all).toBeGreaterThan(accounts);
    // With a single provider there is no nav, but the pickers still render.
    expect(header.slice(header.indexOf('</nav>'))).toMatch(
      /\{\{else\}\}\s*\{\{template "header-accounts" \.\}\}\s*\{\{end\}\}/,
    );
    const define = html.slice(html.indexOf('{{define "header-accounts"}}'));
    for (const id of [
      'codex-profile-dropdown',
      'minimax-profile-dropdown',
      'anthropic-profile-dropdown',
      'alibaba-profile-dropdown',
    ]) {
      expect(define).toContain(`id="${id}"`);
    }
  });

  it('ties the notification bell to the menu it expands', () => {
    expect(header).toMatch(/id="notification-bell"[^>]*aria-expanded="false"/);
    expect(header).toMatch(/id="notification-bell"[^>]*aria-controls="notification-dropdown"/);
  });
});
