// The notification menu is shown with the .visible class (style.css fades it in
// and keeps a closed menu at visibility: hidden). Its trigger must report the
// state through aria-expanded, and Escape must close it and return focus.
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';

await import('../legacy.js');

const { initNotificationCenter } = globalThis;

let bell;
let dropdown;

beforeAll(() => {
  vi.useFakeTimers();
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ alerts: [] }) })),
  );
  document.body.innerHTML = `
    <div class="notification-center">
      <button class="notification-bell" id="notification-bell" aria-expanded="false" aria-controls="notification-dropdown">bell</button>
      <div class="notification-dropdown" id="notification-dropdown">
        <button id="dismiss-all-alerts">Clear all</button>
        <div id="notification-list"></div>
      </div>
      <span id="notification-badge"></span>
    </div>
    <p id="outside">outside</p>`;
  bell = document.getElementById('notification-bell');
  dropdown = document.getElementById('notification-dropdown');
  // Listeners go on document, so wire the center once for the whole file.
  initNotificationCenter();
});

afterAll(() => {
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  document.body.innerHTML = '';
});

describe('notification menu', () => {
  it('opens and closes from the bell, reporting aria-expanded', () => {
    bell.click();
    expect(dropdown.classList.contains('visible')).toBe(true);
    expect(bell.getAttribute('aria-expanded')).toBe('true');

    bell.click();
    expect(dropdown.classList.contains('visible')).toBe(false);
    expect(bell.getAttribute('aria-expanded')).toBe('false');
  });

  it('closes on an outside click', () => {
    bell.click();
    document.getElementById('outside').click();

    expect(dropdown.classList.contains('visible')).toBe(false);
    expect(bell.getAttribute('aria-expanded')).toBe('false');
  });

  it('closes on Escape and returns focus to the bell', () => {
    bell.click();
    document.getElementById('dismiss-all-alerts').focus();

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));

    expect(dropdown.classList.contains('visible')).toBe(false);
    expect(bell.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(bell);
  });
});
