// The All Providers mini-charts. When the backend reports that one provider's
// read failed, its previously drawn rows are kept and marked stale; a successful
// empty read still clears a chart, and the next successful read drops the mark.
// A single-provider chart whose refresh keeps failing under the same selection
// keeps its stale mark, with the age of the retained data in the tooltip.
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
  stubChart,
  stubFetch,
} from './dashboard.js';

const subscribedRow = (minutesAgo) => ({
  capturedAt: new Date(Date.now() - minutesAgo * 60000).toISOString(),
  subscriptionPercent: 10,
  searchPercent: 2,
  toolCallsPercent: 1,
});

const history = (body) => async () => ({ ok: true, status: 200, json: async () => body });
const failed = async () => ({ ok: false, status: 500, json: async () => ({ error: 'boom' }) });

describe('all-providers mini charts', () => {
  beforeEach(() => {
    quietWarnings();
    stubChart();
  });
  afterEach(resetDashboard);

  it('merges a failed provider into the view, marks it stale, and clears it on recovery', async () => {
    const container = addElement('all-providers-container');
    State.allProvidersCurrent = { synthetic: { quotas: [] }, zai: { quotas: [] } };
    State.allProvidersInsights = {};
    State.allProvidersHistory = null;

    // First load: both providers succeed.
    stubFetch(history({ synthetic: [subscribedRow(10)], zai: [subscribedRow(9)] }));
    await fetchHistory('24h');
    expect(State.allProvidersHistory.errors).toEqual({});
    const zaiRows = State.allProvidersHistory.zai;
    expect(State.allProvidersHistory.synthetic).toHaveLength(1);
    expect(zaiRows).toHaveLength(1);

    // The zai read fails: the backend keeps synthetic and lists zai in errors.
    stubFetch(history({ synthetic: [subscribedRow(1)], errors: { zai: 'history read failed' } }));
    await fetchHistory('24h');
    expect(State.allProvidersHistory.synthetic).toHaveLength(1);
    expect(State.allProvidersHistory.zai).toBe(zaiRows);
    expect(State.allProvidersHistory.zai[0].capturedAt).toMatch(/./);

    // The rendered card carries an amber stale dot with the age of its data.
    const html = container.innerHTML;
    const stale = /data-provider="zai"[\s\S]*?provider-chart-stale-dot[\s\S]*?title="([^"]*)"/.exec(html);
    expect(stale).not.toBeNull();
    expect(stale[1]).toMatch(/Last updated (\d+[mhd] ago|just now) - refresh failed/);
    const syntheticCard = /data-provider="synthetic"[\s\S]*?<\/section>/.exec(html);
    expect(syntheticCard).not.toBeNull();
    expect(syntheticCard[0]).not.toContain('provider-chart-stale-dot');

    // A later success clears the mark.
    stubFetch(history({ synthetic: [subscribedRow(1)], zai: [subscribedRow(1)] }));
    await fetchHistory('24h');
    expect(State.allProvidersHistory.errors).toEqual({});
    expect(State.allProvidersHistory.zai).toHaveLength(1);
    expect(container.innerHTML).not.toContain('provider-chart-stale-dot');

    // A successful empty read may still clear a chart.
    stubFetch(history({ synthetic: [], zai: [subscribedRow(1)] }));
    await fetchHistory('24h');
    expect(State.allProvidersHistory.synthetic).toHaveLength(0);
  });
});

describe('history refresh failure on the current selection', () => {
  const T = Date.UTC(2023, 10, 14, 22, 13, 20);
  const row = {
    capturedAt: new Date(T).toISOString(),
    subscriptionPercent: 12,
    searchPercent: 3,
    toolCallsPercent: 1,
  };

  beforeEach(() => {
    quietWarnings();
    chartControls();
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(T);
  });
  afterEach(resetDashboard);

  it('keeps the stale mark across repeated failures, with the data age', async () => {
    State.chart = existingChart();
    stubFetch(history([row]));
    await fetchHistory('24h');
    const mark = chartStaleMark();
    expect(mark).not.toBeNull();
    expect(mark.classList.contains('stale')).toBe(false);

    // 12 minutes pass, then the refresh fails: the retained data is that old.
    vi.setSystemTime(T + 12 * 60 * 1000);
    stubFetch(failed);
    await fetchHistory('24h');
    expect(State.chart.data.datasets[0].data[0].y).toBe(12);
    expect(mark.classList.contains('stale')).toBe(true);
    expect(mark.getAttribute('title')).toBe('Last updated 12m ago - refresh failed');

    stubFetch(async () => ({ ok: false, status: 503, json: async () => ({ error: 'boom' }) }));
    await fetchHistory('24h');
    expect(mark.classList.contains('stale')).toBe(true);
    expect(mark.getAttribute('title')).toBe('Last updated 12m ago - refresh failed');

    // A failure a newer request has already superseded never touches the mark.
    mark.classList.remove('stale');
    mark.removeAttribute('title');
    const currentSeq = State.historyRequestSeq;
    State.historyRequestSeq = currentSeq + 1;
    markHistoryFailureStale('synthetic', '24h', currentSeq);
    expect(mark.classList.contains('stale')).toBe(false);
    expect(mark.getAttribute('title')).toBeNull();
    State.historyRequestSeq = currentSeq;

    // A different range keeps the mismatch context plus the age.
    stubFetch(failed);
    await fetchHistory('7d');
    expect(mark.getAttribute('title')).toBe(
      'Showing 24h data - 7d failed to load (last updated 12m ago)',
    );

    // A success on the current selection clears it.
    stubFetch(history([row]));
    await fetchHistory('7d');
    expect(mark.classList.contains('stale')).toBe(false);
  });
});
