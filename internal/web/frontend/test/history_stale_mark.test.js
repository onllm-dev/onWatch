// The shared history path: a failed fetch may keep the lines already drawn, but
// only when they belong to the provider, account and range now selected. A
// mismatch keeps the lines and marks the chart stale; the next success clears
// the mark.
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  State,
  chartControls,
  chartStaleMark,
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

const failed = async () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) });
const succeeded = async () => ({ ok: true, status: 200, json: async () => [row] });

describe('history failure with a mismatched selection', () => {
  beforeEach(() => {
    quietWarnings();
    chartControls();
  });
  afterEach(resetDashboard);

  it('keeps the drawn lines, marks them stale with the context, and clears on the next success', async () => {
    State.chart = existingChart();
    stubFetch(succeeded);
    await fetchHistory('24h');
    const mark = chartStaleMark();
    expect(mark).not.toBeNull();
    expect(mark.classList.contains('stale')).toBe(false);

    // Same provider, different range: the lines stay but no longer match.
    stubFetch(failed);
    await fetchHistory('7d');
    expect(State.chart.data.datasets[0].data[0].y).toBe(12);
    expect(mark.classList.contains('stale')).toBe(true);
    const title = mark.getAttribute('title');
    expect(title.startsWith('Showing 24h data - 7d failed to load')).toBe(true);
    expect(title).toMatch(/last updated (just now|\d+[mhd] ago)/);

    stubFetch(succeeded);
    await fetchHistory('7d');
    expect(mark.classList.contains('stale')).toBe(false);
  });
});
