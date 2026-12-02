// The rolling-window dashboard (opencode, commandcode) draws its history chart and
// its cycles and overview tables from the data the API returns, and renders a
// window quota as an amount against its limit.
//
// happy-dom supplies document, window, localStorage, sessionStorage, navigator and
// getComputedStyle, so the page is built from real elements; only the network and
// the Chart.js instance the page would own are faked.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// legacy.js runs at load and has no exports: it publishes the state and render
// functions the dashboard's tests drive through the global object (see the
// Object.assign(globalThis, ...) in legacy.js). Importing it for its side effects
// is enough, and the globals exist once the import resolves.
await import('../legacy.js');

const { State, fetchHistory, renderCyclesTable, renderOverviewTable, windowQuotaSampleHTML } = globalThis;

const AT = new Date().toISOString();

// State is one object for the life of the file, so a test that writes to it would
// leave the next one order-dependent: snapshot it as the module loaded it and put
// that back after each test.
const initialState = structuredClone(State);

// The quotas the window providers report. opencode reports percentages;
// commandcode reports an amount and a limit per window, in credits for the two
// short ones and in currency for the monthly one.
function quotas(provider) {
  const list = [
    { name: 'five_hour', value: 0.93, limit: 14, percent: 6.64, format: 'credits', resetsAt: AT },
    { name: 'weekly', value: 19.01, limit: 35, percent: 54.31, format: 'credits', resetsAt: AT },
    { name: 'monthly', value: 18.99, limit: 69.98, percent: 27.14, format: 'currency', resetsAt: AT },
  ];
  if (provider === 'opencode') {
    for (const q of list) q.format = 'percent';
  }
  return list;
}

// getCurrentProvider() reads the page: a provider's quota-grid element is how the
// dashboard knows which tab it is on, so the test renders that grid element.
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

// The chart the page owns in the browser; Chart.js is not loaded here, so the test
// supplies the parts fetchHistory touches.
function fakeChart() {
  return {
    data: { datasets: [] },
    options: { scales: { x: {}, y: {} } },
    getDatasetMeta: vi.fn(() => ({})),
    update: vi.fn(),
  };
}

beforeEach(() => {
  // A failed history request warns; keep the test output readable.
  vi.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => {
  for (const key of Object.keys(State)) delete State[key];
  Object.assign(State, structuredClone(initialState));
  document.body.innerHTML = '';
  localStorage.clear();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe.each(['opencode', 'commandcode'])('%s window dashboard', (provider) => {
  function stubHistory(quotasIn) {
    let fail = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: !fail,
        status: fail ? 500 : 200,
        json: async () => [
          {
            capturedAt: AT,
            quotas: quotasIn.map((q) => ({ name: q.name, utilization: q.percent })),
          },
        ],
      })),
    );
    return { failWith: () => (fail = true) };
  }

  it('redraws the chart for each range and keeps it when the fetch fails', async () => {
    showProvider(provider);
    const quotasIn = quotas(provider);
    const { failWith } = stubHistory(quotasIn);
    State.chart = fakeChart();

    for (const range of ['7d', '30d']) {
      await fetchHistory(range);
      expect(State.chart.data.datasets).toHaveLength(3);
      expect(State.chart.update).toHaveBeenCalledTimes(range === '7d' ? 1 : 2);
      expect(State.chart.data.datasets[2].data[0].y).toBe(27.14);
    }

    const drawn = State.chart.data.datasets;
    failWith();
    await fetchHistory('7d');
    expect(State.chart.data.datasets).toBe(drawn);
    expect(State.chart.update).toHaveBeenCalledTimes(2);
  });

  it('renders the cycles table for the logging history', () => {
    showProvider(provider);
    const quotasIn = quotas(provider);
    tableElements();
    State.cyclesQuotaNames = quotasIn.map((q) => q.name);
    State.isLoggingHistory = true;
    State.cyclesBucket = 1;
    State.cyclesPageSize = 10;
    State.cyclesPage = 1;
    State.allCyclesData = [{ cycleId: 42, cycleStart: AT, cycleEnd: AT, crossQuotas: quotasIn }];

    renderCyclesTable();

    const sample = document.getElementById('cycles-tbody').innerHTML;
    expect(sample.match(/<td/g)).toHaveLength(5);
    expect(sample).not.toContain('--');
    expect(sample).toContain('Resets');
    expect(sample).toContain('27.1%');
    if (provider === 'commandcode') {
      expect(sample).toContain('0.93 / 14');
      expect(sample).toContain('$18.99 / $69.98');
    }
  });

  it('renders the overview table with a reset column and peak values', () => {
    showProvider(provider);
    const quotasIn = quotas(provider);
    tableElements();
    State.overviewQuotaNames = quotasIn.map((q) => q.name);
    State.overviewGroupBy = 'weekly';
    State.overviewPage = 1;
    State.overviewPageSize = 10;
    State.allOverviewData = [
      {
        cycleId: 42,
        cycleStart: AT,
        cycleEnd: null,
        resetsAt: AT,
        peakValue: 61.25,
        crossQuotas: quotasIn,
      },
    ];

    renderOverviewTable();

    const header = document.getElementById('overview-thead').innerHTML;
    const body = document.getElementById('overview-tbody').innerHTML;
    expect(header).not.toContain('Total Delta');
    expect(header).not.toContain('Duration');
    expect(header).toContain('Reset');
    expect(header).toContain('Peak');
    expect(header).toContain('at peak');
    expect(body.match(/<td/g)).toHaveLength(7);
    expect(body).toContain('61.3%');
    expect(body).not.toContain('(+0');
  });
});

describe('windowQuotaSampleHTML', () => {
  it('renders value and limit for a credit window, and a bare amount without a limit', () => {
    expect(windowQuotaSampleHTML({ value: 0, limit: 14, percent: 0, format: 'credits' })).toMatch(/^0 \/ 14/);
    expect(windowQuotaSampleHTML({ value: 50.99, limit: 0, percent: 0, format: 'currency' })).toBe('$50.99');
  });
});
