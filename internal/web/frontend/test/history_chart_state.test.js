// The multi-account ("All accounts") overview chart: when any per-account history
// request fails, the chart already on screen is kept and the failure warned,
// never redrawn without that account's lines.
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  State,
  addElement,
  existingChart,
  fetchHistory,
  quietWarnings,
  resetDashboard,
  stubChart,
  stubFetch,
} from './dashboard.js';

const okRows = [{ capturedAt: new Date().toISOString(), five_hour: 20 }];
const quota = [{ name: 'five_hour', utilization: 20, status: 'healthy' }];

const ok = async () => ({ ok: true, status: 200, json: async () => okRows });

function failForAccountTwo(mapFailure) {
  return async (url) => (String(url).includes('account=2') ? mapFailure() : ok());
}

const failures = [
  ['an HTTP error', () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) })],
  ['an error body', () => ({ ok: true, status: 200, json: async () => ({ error: 'boom' }) })],
  ['a non-array body', () => ({ ok: true, status: 200, json: async () => ({ rows: okRows }) })],
  [
    'a network error',
    () => {
      throw new TypeError('Failed to fetch');
    },
  ],
];

describe('multi-account overview chart', () => {
  let warn;
  beforeEach(() => {
    warn = quietWarnings();
    addElement('quota-grid-codex');
    addElement('usage-chart', 'canvas');
    stubChart();
  });
  afterEach(resetDashboard);

  function showAllAccounts() {
    State.codexAccount = 'all';
    State.accountsOverview = {
      provider: 'codex',
      accounts: [
        { accountId: 1, accountName: 'One', quotas: quota },
        { accountId: 2, accountName: 'Two', quotas: quota },
      ],
    };
  }

  it.each(failures)('keeps the chart on screen for %s', async (_name, mapFailure) => {
    showAllAccounts();
    const chart = existingChart({ label: 'One', y: 20 });
    State.chart = chart;
    const datasets = chart.data.datasets;
    stubFetch(failForAccountTwo(mapFailure));

    await fetchHistory('7d');

    expect(chart.destroy).not.toHaveBeenCalled();
    expect(State.chart.data.datasets).toBe(datasets);
    expect(State.chart.data.datasets[0].data[0].y).toBe(20);
    const [, context] = warn.mock.calls.at(-1);
    expect(context.provider).toBe('codex');
    expect(context.range).toBe('7d');
    expect(context.reason).toBeTruthy();
  });

  it('redraws the chart when every account read succeeds', async () => {
    showAllAccounts();
    const chart = existingChart({ label: 'One', y: 20 });
    State.chart = chart;
    stubFetch(ok);

    await fetchHistory('7d');

    expect(chart.destroy).toHaveBeenCalled();
    expect(State.chart).not.toBe(chart);
    expect(State.chart.data.datasets).toHaveLength(2);
    expect(State.chart.data.datasets.map((ds) => ds.label)).toEqual(['One', 'Two']);
  });
});
