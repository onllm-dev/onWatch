// The shared history path used by every provider: HTTP errors, error bodies and
// network failures leave the last chart in place and warn, while a successful
// empty array is a real empty range and clears it.
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  State,
  addElement,
  existingChart,
  fetchHistory,
  quietWarnings,
  resetDashboard,
  stubFetch,
} from './dashboard.js';

const row = {
  capturedAt: new Date().toISOString(),
  subscriptionPercent: 12,
  searchPercent: 3,
  toolCallsPercent: 1,
};

const failures = [
  ['an error body', async () => ({ ok: true, status: 200, json: async () => ({ error: 'boom' }) })],
  // The body is a valid empty range here, so only the status can reject it.
  ['an HTTP 500 with an empty body', async () => ({ ok: false, status: 500, json: async () => [] })],
  // And the error body a failed request usually carries must not be charted either.
  [
    'an HTTP 500 with an error body',
    async () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) }),
  ],
  [
    'a network error',
    async () => {
      throw new TypeError('Failed to fetch');
    },
  ],
  ['a non-array body', async () => ({ ok: true, status: 200, json: async () => ({ rows: [row] }) })],
];

describe('history fetch never blanks the chart', () => {
  let warn;
  beforeEach(() => {
    warn = quietWarnings();
  });
  afterEach(resetDashboard);

  // getCurrentProvider() falls back to synthetic when no provider grid is in the
  // page, which is the tab these failures are reported for.
  it.each(failures)('keeps the last lines for %s and warns', async (_name, handler) => {
    const chart = existingChart();
    State.chart = chart;
    const datasets = chart.data.datasets;
    stubFetch(handler);

    await fetchHistory('7d');

    expect(State.chart.data.datasets).toBe(datasets);
    expect(State.chart.data.datasets[0].data[0].y).toBe(12);
    const [, context] = warn.mock.calls.at(-1);
    expect(context.provider).toBe('synthetic');
    expect(context.range).toBe('7d');
    expect(context.reason).toBeTruthy();
  });

  it('clears the chart for a successful empty range', async () => {
    State.chart = existingChart();
    stubFetch(async () => ({ ok: true, status: 200, json: async () => [] }));

    await fetchHistory('7d');

    expect(State.chart.data.datasets).toHaveLength(3);
    expect(State.chart.data.datasets.every((ds) => ds.data.length === 0)).toBe(true);
  });

  it('rejects an error body in the both view before the provider cards render', async () => {
    addElement('all-providers-container');
    State.allProvidersHistory = { keep: true };
    stubFetch(async () => ({ ok: true, status: 200, json: async () => ({ error: 'boom' }) }));

    await fetchHistory('7d');

    expect(State.allProvidersHistory).toEqual({ keep: true });
  });
});
