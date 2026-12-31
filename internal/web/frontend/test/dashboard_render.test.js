// Dashboard rendering: provider strings are escaped wherever they reach HTML,
// insight cards are keyboard-usable without nesting buttons, the MiniMax logging
// history switches to its own columns, cycle tables show "Active" once, chart
// axes and legends are laid out evenly, and the settings lists match the API.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';

await import('../legacy.js');

const {
  allViewEntryIsWaiting,
  pickAnthropicAccount,
  populateAnthropicAccountMenu,
  quotaGridHeightKey,
  switchAnthropicAccount,
  requestAccountChanged,
  chartAccountLabel,
  markHistoryFailureStale,
  State,
  buildInsightCardsHTML,
  computeYMax,
  escapeHtml,
  fetchCycles,
  getQuotaDisplayName,
  legendLabelOptions,
  openProviderSettingsModal,
  renderAnthropicQuotaCards,
  renderAntigravityQuotaCards,
  renderCodexQuotaCardsForAccount,
  renderCyclesTable,
  renderGrokQuotaCards,
  renderInsightCards,
  renderInsightsRangePills,
  renderKimiQuotaCards,
  renderMiniMaxQuotaCards,
  renderOpenCodeQuotaCards,
  renderOverviewTable,
} = globalThis;

const PAYLOAD = '<img src=x onerror=alert(1)>';
const ATTR_PAYLOAD = '" onmouseover="alert(1)';
const AT = new Date().toISOString();
const initialState = structuredClone(State);

afterEach(() => {
  for (const key of Object.keys(State)) delete State[key];
  Object.assign(State, structuredClone(initialState));
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function showProvider(provider) {
  const grid = document.createElement('div');
  grid.id = `quota-grid-${provider}`;
  document.body.append(grid);
}

function tableElements() {
  for (const id of ['cycles-thead', 'cycles-tbody', 'overview-thead', 'overview-tbody']) {
    const el = document.createElement(id.endsWith('thead') ? 'thead' : 'tbody');
    el.id = id;
    document.body.append(el);
  }
}

function container(id) {
  const el = document.createElement('div');
  el.id = id;
  document.body.append(el);
  return el;
}

// No element was injected and the payload reads back as literal text, once
// (escaped exactly once, not twice).
function expectInert(el) {
  expect(el.querySelector('img')).toBeNull();
  expect(el.textContent).toContain(PAYLOAD);
  expect(el.textContent).not.toContain('&lt;');
}

describe('dashboard output escaping', () => {
  it('escapes provider strings in quota cards exactly once', () => {
    const quota = {
      name: PAYLOAD,
      modelId: PAYLOAD,
      displayName: PAYLOAD,
      cardLabel: PAYLOAD,
      sharedModels: [PAYLOAD],
      status: 'healthy',
      utilization: 1,
      usagePercent: 1,
      cardPercent: 1,
    };
    const renderers = {
      anthropic: renderAnthropicQuotaCards,
      opencode: renderOpenCodeQuotaCards,
      minimax: renderMiniMaxQuotaCards,
      antigravity: renderAntigravityQuotaCards,
      grok: renderGrokQuotaCards,
      kimi: renderKimiQuotaCards,
    };
    for (const [provider, render] of Object.entries(renderers)) {
      const el = container(`xss-${provider}`);
      render([quota], el.id);
      expectInert(el);
      // An id built from the quota name keeps the raw name, so the card
      // updaters' getElementById lookups still find it.
      expect(el.querySelector('[data-quota]')?.getAttribute('data-quota') ?? quota.name).toBe(quota.name);
    }
  });

  it('keeps attribute values closed in the per-account Codex cards', () => {
    const el = container('codex-account');
    renderCodexQuotaCardsForAccount(
      [{ name: 'five_hour', displayName: 'Five', status: 'healthy', utilization: 1 }],
      el,
      ATTR_PAYLOAD,
      'plus',
      ATTR_PAYLOAD,
      null,
      null,
      null,
    );
    const card = el.querySelector('.quota-card');
    expect(card.hasAttribute('onmouseover')).toBe(false);
    expect(card.getAttribute('data-account-id')).toBe(ATTR_PAYLOAD);
    expect(card.getAttribute('aria-label')).toBe(`${ATTR_PAYLOAD} Five`);
  });

  it('escapes insight text', () => {
    const el = container('insights');
    el.innerHTML = buildInsightCardsHTML([
      { title: PAYLOAD, metric: PAYLOAD, sublabel: PAYLOAD, description: PAYLOAD, severity: 'info' },
    ]);
    expect(el.querySelector('img')).toBeNull();
    expect(el.querySelector('.insight-card-title').textContent).toBe(PAYLOAD);
    expect(el.querySelector('.insight-card-desc').textContent).toBe(PAYLOAD);
  });

  it('escapes quota names and cycle ids in the cycles and overview tables', () => {
    const row = {
      cycleId: PAYLOAD,
      cycleStart: AT,
      cycleEnd: AT,
      totalDelta: 1,
      crossQuotas: [{ name: PAYLOAD, percent: 10, delta: 0 }],
    };
    showProvider('anthropic');
    tableElements();
    Object.assign(State, {
      isLoggingHistory: false,
      cyclesQuotaNames: [PAYLOAD],
      cyclesPage: 1,
      cyclesPageSize: 10,
      cyclesRange: 30 * 24 * 60 * 60 * 1000,
      cyclesBucket: 1,
      allCyclesData: [row],
    });
    renderCyclesTable();
    expect(document.getElementById('cycles-thead').querySelector('img')).toBeNull();
    expect(document.getElementById('cycles-tbody').querySelector('img')).toBeNull();
    expect(document.getElementById('cycles-tbody').textContent).toContain(PAYLOAD);

    Object.assign(State, {
      overviewQuotaNames: [PAYLOAD],
      overviewGroupBy: PAYLOAD,
      overviewPage: 1,
      overviewPageSize: 10,
      allOverviewData: [row],
    });
    renderOverviewTable();
    expect(document.getElementById('overview-thead').querySelector('img')).toBeNull();
    expect(document.getElementById('overview-tbody').querySelector('img')).toBeNull();
  });

  it('escapes quotes in the settings helper, which feeds attribute values', () => {
    const el = container('attr');
    el.innerHTML = `<button data-name="${escapeHtml(ATTR_PAYLOAD)}">x</button>`;
    const button = el.querySelector('button');
    expect(button.hasAttribute('onmouseover')).toBe(false);
    expect(button.dataset.name).toBe(ATTR_PAYLOAD);
  });
});

describe('insight cards', () => {
  function renderCard() {
    const el = container('insights-cards');
    renderInsightCards(el, [
      { title: 'Usage', metric: '42%', description: 'Details', key: 'usage', severity: 'info' },
    ]);
    return el.querySelector('.insight-card');
  }

  it('keeps the hide button outside the expand control', () => {
    const card = renderCard();
    const toggle = card.querySelector('[role="button"]');
    expect(card.getAttribute('role')).toBeNull();
    expect(toggle.classList.contains('insight-card-header')).toBe(true);
    expect(toggle.getAttribute('tabindex')).toBe('0');
    expect(toggle.querySelector('button')).toBeNull();
    expect(card.querySelector('.insight-eye-btn').closest('[role="button"]')).toBeNull();
    expect(toggle.getAttribute('aria-controls')).toBe(card.querySelector('.insight-card-detail').id);
  });

  it('expands from the keyboard and hides a collapsed detail from assistive tech', () => {
    const card = renderCard();
    const toggle = card.querySelector('.insight-card-header');
    const detail = card.querySelector('.insight-card-detail');
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(detail.getAttribute('aria-hidden')).toBe('true');

    toggle.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    expect(card.classList.contains('expanded')).toBe(true);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    expect(detail.getAttribute('aria-hidden')).toBe('false');

    toggle.dispatchEvent(new KeyboardEvent('keydown', { key: ' ', bubbles: true }));
    expect(card.classList.contains('expanded')).toBe(false);
    expect(detail.getAttribute('aria-hidden')).toBe('true');
  });

  it('does not toggle the card when the hide button is used', () => {
    // Hiding saves the preference through the API.
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({ ok: true, json: async () => ({}) })),
    );
    const card = renderCard();
    card.querySelector('.insight-eye-btn').click();
    expect(card.classList.contains('expanded')).toBe(false);
  });

  const many = (n) =>
    Array.from({ length: n }, (_, i) => ({
      title: `Insight ${i + 1}`,
      metric: `${i}%`,
      description: 'd',
      key: `k${i}`,
      severity: 'info',
    }));
  const visible = (el) =>
    [...el.querySelectorAll('.insight-card')].filter((c) => c.getAttribute('data-overflow') !== 'hidden');

  it('shows six insights and puts the rest behind a labelled disclosure', () => {
    const el = container('insights-cards');
    renderInsightCards(el, many(8));
    if (el.querySelector('.insights-more-btn').getAttribute('aria-expanded') === 'true') {
      el.querySelector('.insights-more-btn').click();
    }
    expect(visible(el)).toHaveLength(6);
    const more = el.querySelector('.insights-more-btn');
    expect(more.textContent).toBe('Show 2 more');
    expect(more.getAttribute('aria-expanded')).toBe('false');

    more.click();
    expect(visible(el)).toHaveLength(8);
    expect(more.textContent).toBe('Show fewer');
    expect(more.getAttribute('aria-expanded')).toBe('true');
  });

  it('keeps an opened list open when the poll re-renders it', () => {
    const el = container('insights-cards');
    renderInsightCards(el, many(7));
    const more = el.querySelector('.insights-more-btn');
    // The open state is remembered per list, so start from closed.
    if (more.getAttribute('aria-expanded') === 'true') more.click();
    more.click();
    renderInsightCards(el, many(7));
    expect(visible(el)).toHaveLength(7);
    expect(el.querySelectorAll('.insights-more-btn')).toHaveLength(1);
    el.querySelector('.insights-more-btn').click();
    renderInsightCards(el, many(7));
    expect(visible(el)).toHaveLength(6);
  });

  it('adds no disclosure for six or fewer insights', () => {
    const el = container('insights-cards');
    renderInsightCards(el, many(6));
    expect(el.querySelector('.insights-more-btn')).toBeNull();
    expect(visible(el)).toHaveLength(6);
  });
});

describe('insights range buttons', () => {
  function insightsHeader() {
    const panel = document.createElement('section');
    panel.className = 'insights-panel';
    panel.innerHTML = '<div class="section-header"></div>';
    document.body.append(panel);
    return panel.querySelector('.section-header');
  }
  const selector = (header) => header.querySelector('.insights-range-selector');

  // Only these providers' insights depend on the range; elsewhere the buttons
  // would change nothing.
  it('shows the 1d/7d/30d buttons only where the range changes the insights', () => {
    const header = insightsHeader();
    for (const provider of ['synthetic', 'copilot', 'antigravity', 'minimax']) {
      renderInsightsRangePills(provider);
      expect(selector(header).hidden, provider).toBe(false);
    }
    for (const provider of ['anthropic', 'codex', 'zai', 'cursor', 'opencode']) {
      renderInsightsRangePills(provider);
      expect(selector(header).hidden, provider).toBe(true);
    }
    expect(header.querySelectorAll('.insights-range-selector')).toHaveLength(1);
  });
});

describe('MiniMax logging history', () => {
  function stubFetch(ok, body = {}) {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({ ok, status: ok ? 200 : 500, json: async () => body })),
    );
  }

  function prepare() {
    showProvider('minimax');
    tableElements();
    // The server-rendered fallback the page starts from.
    document.getElementById('cycles-thead').innerHTML = '<tr><th>Cycle</th><th>Start</th><th>End</th></tr>';
    const section = document.createElement('section');
    section.id = 'cycles-section';
    document.body.append(section);
    Object.assign(State, {
      cyclesRange: 3 * 24 * 60 * 60 * 1000,
      cyclesPage: 1,
      cyclesPageSize: 10,
      cyclesBucket: 1,
      isLoggingHistory: false,
    });
  }

  it('names the weekly pools the API keys as wkly_<pool>', () => {
    expect(getQuotaDisplayName('wkly_Coding', 'minimax')).toBe('Weekly Coding');
    expect(getQuotaDisplayName('wkly_Speech', 'minimax')).toBe('Weekly Speech');
    expect(getQuotaDisplayName('Image', 'minimax')).toBe('Image');
    expect(getQuotaDisplayName('wkly_MiniMax-Future', 'minimax')).toBe('Weekly MiniMax-Future');
  });

  it('shows the logging-history columns when the request fails', async () => {
    prepare();
    stubFetch(false);
    await fetchCycles();
    const head = document.getElementById('cycles-thead').textContent;
    expect(head).toContain('Time');
    expect(head).not.toContain('End');
    expect(document.getElementById('cycles-tbody').textContent).toContain('Could not load logging history');
  });

  it('keeps the last rows of the same account when a refresh fails', async () => {
    prepare();
    stubFetch(true, {
      logs: [
        { id: 7, capturedAt: AT, crossQuotas: [{ name: 'wkly_Coding', value: 1, limit: 10, percent: 10 }] },
      ],
      quotaNames: ['wkly_Coding'],
    });
    await fetchCycles();
    expect(document.getElementById('cycles-thead').textContent).toContain('Weekly Coding');

    stubFetch(false);
    await fetchCycles();
    const body = document.getElementById('cycles-tbody').textContent;
    expect(body).toContain('7');
    expect(body).not.toContain('Could not load');
  });
});

describe('cycle tables', () => {
  it('shows "Active" in the Cycle column only', () => {
    showProvider('anthropic');
    tableElements();
    const active = { cycleId: 3, cycleStart: AT, cycleEnd: null, totalDelta: 1, crossQuotas: [] };
    Object.assign(State, {
      isLoggingHistory: false,
      cyclesQuotaNames: [],
      cyclesPage: 1,
      cyclesPageSize: 10,
      cyclesRange: 30 * 24 * 60 * 60 * 1000,
      cyclesBucket: 1,
      allCyclesData: [active],
      overviewQuotaNames: [],
      overviewPage: 1,
      overviewPageSize: 10,
      allOverviewData: [active],
    });
    renderCyclesTable();
    renderOverviewTable();
    for (const id of ['cycles-tbody', 'overview-tbody']) {
      const cells = [...document.querySelectorAll(`#${id} td`)].map((td) => td.textContent.trim());
      expect(cells.filter((text) => text === 'Active')).toHaveLength(1);
      expect(cells[0]).toBe('Active');
      expect(cells[2]).toBe('--');
    }
  });
});

describe('charts', () => {
  // Chart.js steps a linear axis by niceNum(range / 10); an explicit max that is
  // not a multiple of that step leaves a short last interval (70, 75).
  function chartJsStep(max) {
    const range = max / 10;
    const magnitude = 10 ** Math.floor(Math.log10(range));
    const fraction = range / magnitude;
    return (fraction <= 1 ? 1 : fraction <= 2 ? 2 : fraction <= 5 ? 5 : 10) * magnitude;
  }

  it('picks axis maxima with even ticks and keeps the headroom tight', () => {
    for (let peak = 5; peak <= 77; peak += 0.5) {
      const max = computeYMax([{ data: [peak] }], null);
      const steps = max / chartJsStep(max);
      expect(Math.abs(steps - Math.round(steps))).toBeLessThan(1e-9);
      expect(max).toBeGreaterThanOrEqual(Math.min(peak * 1.3, 100) - 1e-9);
    }
    expect(computeYMax([{ data: [55] }], null)).toBe(80);
    expect(computeYMax([{ data: [40] }], null)).toBe(60);
    expect(computeYMax([{ data: [90] }], null)).toBe(100);
    expect(computeYMax([{ data: [12345] }], null, { cap: false })).toBe(18000);
  });

  it('keeps the legend circle inside its box', () => {
    const labels = legendLabelOptions({ text: '#fff' });
    expect(labels.usePointStyle).toBe(true);
    // Chart.js draws the point with radius boxHeight * sqrt(2) / 2.
    expect(labels.boxHeight * Math.SQRT2).toBeLessThanOrEqual(labels.boxWidth + 0.5);
    expect(labels).not.toHaveProperty('boxPadding');
  });
});

describe('settings', () => {
  it('lists only the Codex profiles that still exist', async () => {
    document.body.innerHTML =
      '<div id="provider-settings-modal" hidden><h2 id="provider-settings-title"></h2><div id="provider-settings-body"></div></div>';
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url) => ({
        ok: true,
        json: async () =>
          String(url).includes('/api/codex/profiles')
            ? {
                profiles: [
                  { id: 1, name: 'personal' },
                  { id: 2, name: 'work', deletedAt: AT },
                ],
              }
            : {},
      })),
    );
    await openProviderSettingsModal('codex');
    const list = document.getElementById('codex-profiles-list');
    expect(list.textContent).toContain('personal');
    expect(list.textContent).not.toContain('work');
    expect([...list.querySelectorAll('[data-action="delete"]')].map((b) => b.dataset.name)).toEqual([
      'personal',
    ]);
  });

  it('keeps the active settings tab highlighted while hovered in dark mode', () => {
    const css = readFileSync(resolve(process.cwd(), '../static/style.css'), 'utf8');
    // [data-theme="dark"] .settings-tab:hover outranks .settings-tab.active, so
    // the active tab needs its own dark hover rule.
    expect(css).toMatch(
      /\[data-theme="dark"\] \.settings-tab\.active:hover\s*\{\s*background: var\(--surface-card\);/,
    );
  });
});

describe('copy', () => {
  it('capitalizes the Grok and Kimi card label like the other providers', () => {
    for (const [provider, render] of [
      ['grok', renderGrokQuotaCards],
      ['kimi', renderKimiQuotaCards],
    ]) {
      const el = container(`copy-${provider}`);
      render([{ name: 'weekly', utilization: 10 }], el.id);
      expect(el.querySelector('.usage-fraction').textContent).toBe('Utilization');
    }
  });

  it('shows onllm.dev once in the footers and names the API metric consistently', () => {
    for (const page of ['dashboard', 'settings']) {
      const html = readFileSync(resolve(process.cwd(), `../templates/${page}.html`), 'utf8');
      const footer = html.slice(html.indexOf('<footer class="app-footer">'));
      expect(footer.match(/>onllm\.dev</g)).toHaveLength(1);
    }
    const dashboard = readFileSync(resolve(process.cwd(), '../templates/dashboard.html'), 'utf8');
    expect(dashboard).not.toContain('Tokens per Request');
  });
});

describe('All view waiting line', () => {
  const empty = { provider: 'deepseek', quotas: [], historyRows: [], insights: { stats: [], insights: [] } };

  it('groups a provider that has sent nothing, even with a title-only Getting Started insight', () => {
    expect(allViewEntryIsWaiting(empty)).toBe(true);
    expect(
      allViewEntryIsWaiting({
        ...empty,
        insights: {
          stats: [],
          insights: [{ title: 'Getting Started', description: 'Keep onWatch running' }],
        },
      }),
    ).toBe(true);
  });

  it('keeps a card for any data, including a stored balance with no quota cards', () => {
    expect(allViewEntryIsWaiting({ ...empty, hasSnapshot: true })).toBe(false);
    expect(allViewEntryIsWaiting({ ...empty, quotas: [{ name: 'five_hour' }] })).toBe(false);
    expect(allViewEntryIsWaiting({ ...empty, historyRows: [{ capturedAt: '2026-12-06T00:00:00Z' }] })).toBe(
      false,
    );
    expect(
      allViewEntryIsWaiting({
        ...empty,
        insights: { stats: [{ label: 'Balance', value: '$4' }], insights: [] },
      }),
    ).toBe(false);
    expect(
      allViewEntryIsWaiting({
        ...empty,
        insights: { stats: [], insights: [{ title: 'Rate', metric: '2%/hr' }] },
      }),
    ).toBe(false);
    expect(allViewEntryIsWaiting({ ...empty, accountsGroup: [] })).toBe(false);
  });
});

describe('Anthropic account picker', () => {
  const accounts = [
    { accountId: 7, label: 'Ann (Pro)', isDefault: true, lastSeenAt: '2026-12-06T10:00:00Z' },
    { accountId: 9, label: 'Ann (Max 5x)', isDefault: false, lastSeenAt: '2026-12-06T12:00:00Z' },
  ];

  it('keeps a stored choice that still exists, else shows the login with the newest data', () => {
    expect(pickAnthropicAccount(accounts, '7')).toBe(7);
    expect(pickAnthropicAccount(accounts, '42')).toBe(9);
    expect(pickAnthropicAccount(accounts, null)).toBe(9);
    expect(pickAnthropicAccount([], null)).toBeNull();
  });

  it('lists every login as an option and labels the trigger with the selected one', () => {
    showProvider('anthropic');
    document.body.insertAdjacentHTML(
      'beforeend',
      `
      <div id="anthropic-profile-dropdown" style="display:none">
        <button id="anthropic-profile-trigger"><span id="anthropic-profile-label">Account</span></button>
        <ul id="anthropic-profile-menu"></ul>
      </div>`,
    );
    State.anthropicAccounts = accounts;
    State.anthropicAccount = 9;
    populateAnthropicAccountMenu();
    const options = [...document.querySelectorAll('#anthropic-profile-menu [role="option"]')];
    expect(options.map((o) => o.textContent)).toEqual(['Ann (Pro)', 'Ann (Max 5x)']);
    expect(options[1].getAttribute('aria-selected')).toBe('true');
    expect(document.getElementById('anthropic-profile-label').textContent).toBe('Ann (Max 5x)');
    expect(document.getElementById('anthropic-profile-dropdown').style.display).toBe('');
  });

  it('stays hidden with a single login', () => {
    showProvider('anthropic');
    document.body.insertAdjacentHTML(
      'beforeend',
      `
      <div id="anthropic-profile-dropdown" style="display:none"><ul id="anthropic-profile-menu"></ul></div>`,
    );
    State.anthropicAccounts = [accounts[0]];
    populateAnthropicAccountMenu();
    expect(document.getElementById('anthropic-profile-dropdown').style.display).toBe('none');
  });

  it('drops a response for the login the user switched away from', () => {
    State.anthropicAccount = 9;
    expect(requestAccountChanged('anthropic', 9)).toBe(false);
    expect(requestAccountChanged('anthropic', 7)).toBe(true);
    // Providers without a one-account-at-a-time page are never dropped.
    expect(requestAccountChanged('minimax', 7)).toBe(false);
  });

  it('picks the session columns again for the next login', () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise(() => {})),
    );
    showProvider('anthropic');
    State.anthropicAccounts = accounts;
    State.anthropicAccount = 7;
    State.anthropicSessionQuotas = ['five_hour', 'seven_day'];
    switchAnthropicAccount(9);
    expect(State.anthropicAccount).toBe(9);
    expect(State.anthropicSessionQuotas).toEqual([]);
  });

  it('marks the chart stale with both login names when the new login fails to load', () => {
    showProvider('anthropic');
    const controls = container('chart-host');
    controls.className = 'chart-container';
    State.anthropicAccounts = accounts;
    State.anthropicAccount = 7;
    State.currentRange = '24h';
    State.historyRequestSeq = 3;
    State.chart = {
      renderKey: {
        provider: 'anthropic',
        account: 7,
        accountLabel: chartAccountLabel('anthropic'),
        range: '24h',
        lastSuccessAt: Date.now(),
      },
    };
    State.anthropicAccount = 9;
    markHistoryFailureStale('anthropic', '24h', 3, 9);
    const reason = document.getElementById('chart-stale-dot').getAttribute('title');
    expect(reason).toContain('Showing Ann (Pro) data');
    expect(reason).toContain('Ann (Max 5x) failed to load');
  });
});

describe('stable first paint', () => {
  // theme-init.js runs in <head>, before the dashboard script, and reads the
  // height the dashboard recorded. If the two keys drift apart the chart and
  // insights jump down again on every load.
  it('reserves the card height the dashboard recorded for this page', () => {
    localStorage.setItem(quotaGridHeightKey(), '480');
    document.documentElement.style.removeProperty('--quota-grid-reserve');
    new Function(readFileSync(resolve(__dirname, '../../static/theme-init.js'), 'utf8'))();
    expect(document.documentElement.style.getPropertyValue('--quota-grid-reserve')).toBe('480px');
    localStorage.removeItem(quotaGridHeightKey());
  });
});
