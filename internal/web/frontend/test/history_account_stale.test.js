// Codex account switching: a chart drawn for account A, then a failed fetch for
// the newly selected account B, keeps A's lines and marks them stale. The
// currentness check has to use the account the failed request was made for, not
// the account the chart still shows; otherwise the guard rejects the failure as
// obsolete and the chart stays unmarked under B.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  State,
  addElement,
  chartControls,
  chartStaleMark,
  existingChart,
  fetchHistory,
  markHistoryFailureStale,
  quietWarnings,
  resetDashboard,
  stubFetch,
} from './dashboard.js';

const T = Date.UTC(2023, 10, 14, 22, 13, 20);
const row = { capturedAt: new Date(T).toISOString(), five_hour: 10 };

const failed = async () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) });
const succeeded = async () => ({ ok: true, status: 200, json: async () => [row] });

describe('history failure after a codex account switch', () => {
  beforeEach(() => {
    quietWarnings();
    addElement('quota-grid-codex');
    chartControls();
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(T);
  });
  afterEach(resetDashboard);

  it('marks the retained chart stale, naming the account that failed', async () => {
    State.codexAccount = 1;
    State.codexProfiles = [
      { id: 1, name: 'Work' },
      { id: 2, name: 'Personal' },
    ];
    State.chart = existingChart();

    // Account A renders successfully.
    stubFetch(succeeded);
    await fetchHistory('24h');
    const mark = chartStaleMark();
    expect(mark).not.toBeNull();
    expect(State.chart.renderKey.account).toBe(1);
    expect(mark.classList.contains('stale')).toBe(false);

    // The user switches to B and B's history fetch fails. Sequence and range are
    // both current; only the rendered account differs.
    vi.setSystemTime(T + 12 * 60 * 1000);
    State.codexAccount = 2;
    stubFetch(failed);
    await fetchHistory('24h');
    expect(State.chart.data.datasets.length).toBeGreaterThan(0);
    expect(mark.classList.contains('stale')).toBe(true);
    expect(mark.getAttribute('title')).toBe(
      'Showing Work data - Personal failed to load (last updated 12m ago)',
    );

    // An obsolete failure (a newer request is already in flight) leaves the mark
    // alone.
    mark.classList.remove('stale');
    mark.removeAttribute('title');
    State.historyRequestSeq += 1;
    markHistoryFailureStale('codex', '24h', State.historyRequestSeq - 1, 2);
    expect(mark.classList.contains('stale')).toBe(false);
    expect(mark.getAttribute('title')).toBeNull();

    // A successful fetch for B clears the mark.
    State.historyRequestSeq += 1;
    stubFetch(succeeded);
    await fetchHistory('24h');
    expect(mark.classList.contains('stale')).toBe(false);
  });
});
