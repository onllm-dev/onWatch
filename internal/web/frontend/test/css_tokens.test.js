// style.css reads a lot of custom properties, and so do the inline styles that
// legacy.js and the templates write. A var(--x) with no definition and no
// fallback silently computes to the property's initial value, which is how the
// notification center ended up with a transparent badge and unstyled text.
// These tests keep every no-fallback reference defined, and pin the CSS behind
// the card entrance, the hidden overlays and the filled-button contrast.
import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

// vitest runs from internal/web/frontend (see package.json / app.sh).
const webDir = resolve(process.cwd(), '..');
const read = (rel) => readFileSync(resolve(webDir, rel), 'utf8');
const css = read('static/style.css');

function definedTokens(source) {
  return new Set([...source.matchAll(/(--[A-Za-z0-9_-]+)\s*:/g)].map((m) => m[1]));
}

function undefinedRefs(source, defined) {
  const missing = new Set();
  for (const [, name, hasFallback] of source.matchAll(/var\(\s*(--[A-Za-z0-9_-]+)\s*(,)?/g)) {
    if (!hasFallback && !defined.has(name)) missing.add(name);
  }
  return [...missing].sort();
}

// The declaration block of the top-level (unindented, so not inside an
// @media block) rule whose selector is exactly `selector`.
function rule(selector) {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const m = css.match(new RegExp(`^${escaped}\\s*\\{([^}]*)\\}`, 'm'));
  if (!m) throw new Error(`no rule for ${selector}`);
  return m[1];
}

function themeBlock(selector) {
  const start = css.indexOf(`${selector} {`);
  return css.slice(start, css.indexOf('\n}', start));
}

function tokenValue(block, name) {
  const m = block.match(new RegExp(`${name}:\\s*(#[0-9A-Fa-f]{6})`));
  return m?.[1];
}

function luminance(hex) {
  const [r, g, b] = [1, 3, 5]
    .map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
    .map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a, b) {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

describe('custom properties', () => {
  const defined = definedTokens(css);

  it('defines every var() reference in style.css that has no fallback', () => {
    expect(undefinedRefs(css, defined)).toEqual([]);
  });

  it('defines every var() reference in the dashboard script and templates', () => {
    const sources = {
      'frontend/legacy.js': read('frontend/legacy.js'),
      ...Object.fromEntries(
        readdirSync(resolve(webDir, 'templates')).map((f) => [`templates/${f}`, read(`templates/${f}`)]),
      ),
    };
    const missing = Object.fromEntries(
      Object.entries(sources)
        .map(([file, src]) => [file, undefinedRefs(src, defined)])
        .filter(([, refs]) => refs.length > 0),
    );
    expect(missing).toEqual({});
  });
});

describe('aliased notification tokens', () => {
  const light = themeBlock(':root');
  const dark = themeBlock('[data-theme="dark"]');

  // The theme hex behind an alias such as `--surface-hover: var(--surface-page)`.
  function aliasValue(alias, block) {
    const target = light.match(new RegExp(`${alias}:\\s*var\\((--[A-Za-z0-9_-]+)\\)`));
    expect(target, `${alias} should alias a theme token`).toBeTruthy();
    return tokenValue(block, target[1]) || tokenValue(light, target[1]);
  }

  // Notification items sit on the dropdown, which is --surface-card.
  it('gives a notification item a hover that is visible in both themes', () => {
    expect(rule('.notification-dropdown')).toMatch(/background:\s*var\(--surface-card\)/);
    expect(rule('.notification-item:hover')).toMatch(/background:\s*var\(--surface-hover\)/);
    for (const block of [light, dark]) {
      expect(
        contrast(aliasValue('--surface-hover', block), tokenValue(block, '--surface-card')),
      ).toBeGreaterThanOrEqual(1.1);
    }
  });

  it('draws the warning icon at 3:1 or more (non-text minimum) in both themes', () => {
    expect(rule('.notification-icon.warning')).toMatch(/color:\s*var\(--accent-amber\)/);
    for (const block of [light, dark]) {
      expect(
        contrast(aliasValue('--accent-amber', block), tokenValue(block, '--surface-card')),
      ).toBeGreaterThanOrEqual(3);
    }
  });
});

describe('account picker on the provider line', () => {
  it('sits in the header with a divider, and the duplicate page title is visually hidden', () => {
    expect(rule('.codex-profile-dropdown')).toMatch(/margin-left:\s*8px/);
    expect(rule('.header-accounts')).toMatch(/display:\s*flex/);
    const banner = rule('.welcome-banner');
    expect(banner).toMatch(/position:\s*absolute/);
    expect(banner).toMatch(/clip-path:\s*inset\(50%\)/);
  });
});

describe('card entrance', () => {
  it('never leaves a card at opacity 0 outside the animation', () => {
    for (const selector of ['.quota-card', '.account-overview-card']) {
      expect(rule(selector)).not.toMatch(/opacity:\s*0/);
    }
    expect(css).toMatch(
      /\.quota-card,\s*\.account-overview-card\s*\{\s*animation:\s*cardEntrance\s[^;]*\bbackwards;/,
    );
  });

  it('stops replaying once the first cards have entered', () => {
    expect(css).toMatch(
      /\.cards-settled \.quota-card,\s*\.cards-settled \.account-overview-card\s*\{\s*animation:\s*none;/,
    );
  });

  it('does not animate cards for reduced motion', () => {
    const reduced = css.slice(css.indexOf('@media (prefers-reduced-motion: reduce)'));
    expect(reduced).toMatch(
      /\.quota-card, \.account-overview-card,[^{]*\{\s*opacity:\s*1;\s*animation:\s*none;/,
    );
  });
});

describe('hidden overlays and menus', () => {
  it('takes a closed modal overlay out of the accessibility tree, and shows an open one at once', () => {
    expect(rule('.modal-overlay')).toMatch(/visibility:\s*hidden/);
    // The flip to hidden waits for the fade; the flip to visible does not, or
    // focus() on the close button would land on a still-hidden element.
    expect(rule('.modal-overlay')).toMatch(/visibility 0s linear 200ms/);
    expect(rule('.modal-overlay:not([hidden])')).toMatch(/visibility:\s*visible/);
    expect(rule('.modal-overlay:not([hidden])')).toMatch(/visibility 0s;/);
  });

  it('hides a closed notification menu from the accessibility tree', () => {
    expect(rule('.notification-dropdown')).toMatch(/visibility:\s*hidden/);
    expect(rule('.notification-dropdown')).toMatch(/visibility 0s linear 150ms/);
    expect(rule('.notification-dropdown.visible')).toMatch(/visibility:\s*visible/);
  });
});

describe('filled accent controls', () => {
  const light = themeBlock(':root');
  const dark = themeBlock('[data-theme="dark"]');
  const onAccent = tokenValue(light, '--text-on-accent');

  it('clears WCAG AA (4.5:1) on the teal of both themes', () => {
    expect(onAccent).toBeTruthy();
    for (const block of [light, dark]) {
      expect(contrast(onAccent, tokenValue(block, '--accent-teal'))).toBeGreaterThanOrEqual(4.5);
    }
  });

  it('clears WCAG AA on the coral update button', () => {
    expect(rule('.footer-update-btn')).toMatch(/background:\s*var\(--accent-coral, (#[0-9A-Fa-f]{6})\)/);
    const coral = rule('.footer-update-btn').match(/var\(--accent-coral, (#[0-9A-Fa-f]{6})\)/)[1];
    expect(contrast(onAccent, coral)).toBeGreaterThanOrEqual(4.5);
    expect(rule('.footer-update-btn')).toMatch(/color:\s*var\(--text-on-accent\)/);
  });

  it('states the ratios it actually computes to in the token comment', () => {
    const coral = rule('.footer-update-btn').match(/var\(--accent-coral, (#[0-9A-Fa-f]{6})\)/)[1];
    const actual = [tokenValue(dark, '--accent-teal'), tokenValue(light, '--accent-teal'), coral].map(
      (bg) => `${contrast(onAccent, bg).toFixed(1)}:1`,
    );
    const comment = light.slice(0, light.indexOf('--text-on-accent:'));
    const stated = comment
      .slice(comment.lastIndexOf('/*'))
      .match(/\((\d+\.\d:1), (\d+\.\d:1), (\d+\.\d:1)\)/);
    expect(stated?.slice(1)).toEqual(actual);
  });

  it('uses that foreground on every filled teal control', () => {
    for (const selector of [
      '.login-button',
      '.settings-save-btn',
      '.skip-link',
      '.page-btn.active',
      '.modal-footer-btn-primary',
    ]) {
      expect(rule(selector)).toMatch(/background:\s*var\(--accent-teal\)/);
      expect(rule(selector)).toMatch(/color:\s*var\(--text-on-accent\)/);
    }
  });
});

// WCAG AA gate for the design tokens: every text token clears 4.5:1 on every
// opaque surface of its theme, and text color rules never use a fill-only
// token (plain teal or status hues fail 4.5:1 on light surfaces).
describe('WCAG AA gate', () => {
  const themes = { light: themeBlock(':root'), dark: themeBlock('[data-theme="dark"]') };
  const surfaces = [
    '--surface-page',
    '--surface-card',
    '--surface-card-alt',
    '--surface-raised',
    '--surface-inset',
  ];
  const textTokens = [
    '--text-primary',
    '--text-secondary',
    '--text-muted',
    '--accent-teal-ink',
    '--accent-teal-text',
    '--accent-peach-text',
    '--accent-blue-text',
    '--accent-anthropic-text',
    '--status-healthy-text',
    '--status-warning-text',
    '--status-danger-text',
    '--status-critical-text',
    '--status-info-text',
  ];

  for (const [name, block] of Object.entries(themes)) {
    it(`keeps every text token at 4.5:1 or more on every ${name} surface`, () => {
      const failures = [];
      for (const fg of textTokens) {
        for (const bg of surfaces) {
          const ratio = contrast(tokenValue(block, fg), tokenValue(block, bg));
          if (ratio < 4.5) failures.push(`${fg} on ${bg}: ${ratio.toFixed(2)}:1`);
        }
      }
      expect(failures).toEqual([]);
    });
  }

  it('never colors text with a fill-only token', () => {
    const fillOnly =
      /(?:^|[\s;{])color:\s*var\(--(?:accent-teal|accent-red|accent-peach|accent-blue|accent-anthropic|status-(?:healthy|warning|danger|critical|info))\)/gm;
    expect(css.match(fillOnly) || []).toEqual([]);
  });

  it('sizes text only through the five type roles', () => {
    expect(css.match(/font-size:\s*[0-9.]+px/g) || []).toEqual([]);
    const roles = new Set([...css.matchAll(/font-size:\s*var\((--[a-z-]+)\)/g)].map((m) => m[1]));
    expect([...roles].sort()).toEqual([
      '--text-body',
      '--text-caption',
      '--text-headline',
      '--text-label',
      '--text-section',
    ]);
  });
});

// A wide insights panel lays its rows out two to a line, so six rows take
// three lines instead of spreading one value per line across the panel. The
// switch follows the panel's own width (a container query), so narrow places
// such as the All view keep one column. The "Show more" button spans the row.
describe('insight rows layout', () => {
  it('puts insight rows in two columns once the panel is wide', () => {
    expect(rule('.insights-panel')).toMatch(/container-type:\s*inline-size/);
    const block = css.match(/@container[^{]*\(min-width:\s*(\d+)px\)\s*\{([\s\S]*?)\n\}/);
    expect(block, 'an @container rule for the insight rows').not.toBeNull();
    const [, , body] = block;
    expect(body).toMatch(/\.insights-cards\s*\{[^}]*grid-template-columns:\s*repeat\(2,/);
    expect(body).toMatch(/\.insights-more-btn\s*\{[^}]*grid-column:\s*1\s*\/\s*-1/);
  });
});

// The account picker sits on the page background. In light mode the inset
// surface is nearly the page color, so the trigger uses the card surface and
// a border mixed from the text color, which stands out in both themes.
describe('account picker trigger', () => {
  it('stands out from the page background', () => {
    const block = rule('.codex-profile-trigger');
    expect(block).toMatch(/background:\s*var\(--surface-card\)/);
    expect(block).toMatch(/border-color:\s*color-mix\(in srgb, var\(--text-primary\)/);
  });
});
