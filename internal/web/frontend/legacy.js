// onWatch Dashboard JavaScript

const BASE_PATH = (document.querySelector('meta[name="base-path"]') || {}).content || '';
const API_BASE = BASE_PATH;
const REFRESH_INTERVAL = 120000;

// ── Lazy Loading via IntersectionObserver ──
const _lazyLoaded = new Set();
function lazyLoadOnVisible(selector, callback) {
  const el = document.querySelector(selector);
  if (!el) return;
  if (typeof IntersectionObserver === 'undefined') { callback(); return; }
  const observer = new IntersectionObserver((entries) => {
    entries.forEach(entry => {
      if (entry.isIntersecting && !_lazyLoaded.has(selector)) {
        _lazyLoaded.add(selector);
        observer.unobserve(entry.target);
        callback();
      }
    });
  }, { rootMargin: '200px' });
  observer.observe(el);
}

// ── Auth helper: redirect to login on 401 ──
async function authFetch(url, options) {
  // Add CSRF protection header for state-changing requests
  options = options || {};
  const method = (options.method || 'GET').toUpperCase();
  if (method !== 'GET' && method !== 'HEAD') {
    options.headers = options.headers || {};
    if (!options.headers['X-Requested-With']) {
      options.headers['X-Requested-With'] = 'XMLHttpRequest';
    }
  }
  const res = await fetch(url, options);
  if (res.status === 401) {
    // Don't redirect if already on the login page (avoids infinite refresh loop)
    if (window.location.pathname !== BASE_PATH + '/login') {
      window.location.href = BASE_PATH + '/login';
    }
    throw new Error('Session expired');
  }
  return res;
}

// ── Provider State ──
function getCurrentProvider() {
  const bothView = document.getElementById('both-view') || document.getElementById('all-providers-container');
  if (bothView) return 'both';
  const apiIntegrationsDashboard = document.getElementById('api-integrations-dashboard');
  if (apiIntegrationsDashboard) return 'api-integrations';
  const anthropicGrid = document.getElementById('quota-grid-anthropic');
  if (anthropicGrid) return 'anthropic';
  const copilotGrid = document.getElementById('quota-grid-copilot');
  if (copilotGrid) return 'copilot';
  const codexGrid = document.getElementById('quota-grid-codex')
    || document.getElementById('codex-accounts-container-both')
    || document.getElementById('codex-accounts-container');
  if (codexGrid) return 'codex';
  const antigravityGrid = document.getElementById('quota-grid-antigravity');
  if (antigravityGrid) return 'antigravity';
  const minimaxGrid = document.getElementById('quota-grid-minimax');
  if (minimaxGrid) return 'minimax';
  const openrouterGrid = document.getElementById('quota-grid-openrouter');
  if (openrouterGrid) return 'openrouter';
  const geminiGrid = document.getElementById('quota-grid-gemini');
  if (geminiGrid) return 'gemini';
  const cursorGrid = document.getElementById('quota-grid-cursor');
  if (cursorGrid) return 'cursor';
  const grokGrid = document.getElementById('quota-grid-grok');
  if (grokGrid) return 'grok';
  const kimiGrid = document.getElementById('quota-grid-kimi');
  if (kimiGrid) return 'kimi';
  if (document.getElementById('quota-grid-mistral')) return 'mistral';
  const opencodeGrid = document.getElementById('quota-grid-opencode');
  if (opencodeGrid) return 'opencode';
  const ollamaGrid = document.getElementById('quota-grid-ollama');
  if (ollamaGrid) return 'ollama';
  const museGrid = document.getElementById('quota-grid-muse');
  if (museGrid) return 'muse';
  if (document.getElementById('quota-grid-zenmux')) return 'zenmux';
  if (document.getElementById('quota-grid-litellm')) return 'litellm';
  const commandCodeGrid = document.getElementById('quota-grid-commandcode');
  if (commandCodeGrid) return 'commandcode';
  const alibabaGrid = document.getElementById('quota-grid-alibaba');
  if (alibabaGrid) return 'alibaba';
  const moonshotGrid = document.getElementById('quota-grid-moonshot');
  if (moonshotGrid) return 'moonshot';
  const deepseekGrid = document.getElementById('quota-grid-deepseek');
  if (deepseekGrid) return 'deepseek';
  const grid = document.getElementById('quota-grid');
  return (grid && grid.dataset.provider) || 'synthetic';
}

function providerParam() {
  const provider = getCurrentProvider();
  let param = `provider=${provider}`;
  // Append account parameter for multi-account providers
  if (provider === 'codex') {
    param += codexAccountParam();
  } else if (provider === 'minimax') {
    param += minimaxAccountParam();
  } else if (provider === 'alibaba') {
    param += alibabaAccountParam();
  } else if (provider === 'anthropic') {
    param += anthropicAccountParam();
  }
  return param;
}

// True when a multi-account provider tab is showing the aggregate "All accounts"
// overview rather than a single selected account. Per-account detail sections
// (sessions/cycles/overview/insights) do not apply in this mode.
function isAccountsOverviewMode(provider = getCurrentProvider()) {
  return (provider === 'codex' && State.codexAccount === 'all') ||
         (provider === 'minimax' && State.minimaxAccount === 'all') ||
         (provider === 'alibaba' && State.alibabaAccount === 'all');
}

// Anthropic sessions are recorded for the System default login only.
function isNonDefaultAnthropicAccount(provider = getCurrentProvider()) {
  if (provider !== 'anthropic' || !State.anthropicAccount) return false;
  const account = (State.anthropicAccounts || []).find(a => a.accountId === State.anthropicAccount);
  return Boolean(account && !account.isDefault);
}

function shouldShowSessionsTable(provider = getCurrentProvider()) {
  return provider !== 'both' && provider !== 'cursor' && provider !== 'zenmux' && provider !== 'litellm' && provider !== 'api-integrations' && !isAccountsOverviewMode(provider)
    && !isNonDefaultAnthropicAccount(provider);
  // grok (like synthetic/codex/etc) shows sessions
}

function shouldShowCyclesTable(provider = getCurrentProvider()) {
  return provider !== 'both' && provider !== 'zenmux' && provider !== 'litellm' && provider !== 'api-integrations';
}

function shouldShowOverviewTable(provider = getCurrentProvider()) {
  return provider !== 'both' && provider !== 'gemini' && provider !== 'zenmux' && provider !== 'litellm' && provider !== 'api-integrations';
}

function shouldShowHistoryTables(provider = getCurrentProvider()) {
  return shouldShowSessionsTable(provider) || shouldShowCyclesTable(provider) || shouldShowOverviewTable(provider);
}

function getBothViewProviders() {
  const tabs = document.querySelectorAll('#provider-tabs .provider-tab[data-provider]');
  if (tabs.length > 0) {
    return [...tabs]
      .map(el => el.dataset.provider)
      .filter((provider) => provider && provider !== 'both');
  }
  return [];
}

// ── Global State ──
const State = {
  chart: null,
  chartSyn: null,
  chartZai: null,
  chartAnth: null,
  chartCodex: null,
  chartCodexByAccount: {},
  providerCharts: {},
  modalChart: null,
  countdownInterval: null,
  refreshInterval: null,
  peakTickInterval: null,
  currentQuotas: {},
  // Table data caches
  allCyclesData: [],
  allSessionsData: [],
  // Cycles table state
  cyclesSort: { key: null, dir: 'desc' },
  cyclesPage: 1,
  cyclesPageSize: 10,
  cyclesRange: 259200000,   // 3 days in ms (default)
  cyclesBucket: 2,          // Polling history grouping bucket in minutes
  cyclesQuotaNames: [],     // dynamic quota column names
  // Sessions table state
  sessionsSort: { key: null, dir: 'desc' },
  sessionsPage: 1,
  sessionsPageSize: 10,
  // Expanded session
  expandedSessionId: null,
  // Dynamic Y-axis max (preserved across theme changes)
  chartYMax: 100,
  // Hidden quota datasets (persisted in localStorage)
  hiddenQuotas: new Set(),
  // Hidden insight keys (persisted in DB via settings API)
  hiddenInsights: new Set(),
  // Insights time range (1d / 7d / 30d)
  insightsRange: '7d',
  // Anthropic session column names (sorted, max 3 - mirrors backend positional mapping)
  anthropicSessionQuotas: [],
  // Cycle Overview state
  allOverviewData: [],
  overviewQuotaNames: [],
  overviewGroupBy: null,
  overviewSort: { key: null, dir: 'desc' },
  overviewPage: 1,
  overviewPageSize: 10,
  // Codex profile selection (multi-account beta)
  codexAccount: 1,
  codexProfiles: [],
  codexPlanType: '',
  codexQuotaNames: [],
  // Anthropic account (Claude login) shown on the Anthropic page; null is the
  // System default.
  anthropicAccount: null,
  anthropicAccounts: [],
  allProvidersCurrent: null,
  allProvidersInsights: null,
  allProvidersHistory: null,
  providerVisibility: {},
  providerSettings: {},
  providerEnvDefaults: {},
  // Dashboard header tab order + custom display names (Settings → Providers)
  dashboardProvidersOrder: [],
  dashboardProviderLabels: {},
  menubarCapabilities: null,
  menubarProviderOrder: [],
  menubarProviders: [],
  menubarVisibleProviders: [],
  menubarStatusDisplay: { mode: 'multi_provider', selected_quotas: [] },
  currentRequestSeq: 0,
  insightsRequestSeq: 0,
  historyRequestSeq: 0,
  cyclesRequestSeq: 0,
  sessionsRequestSeq: 0,
  overviewRequestSeq: 0,
  apiIntegrationsCurrent: null,
  apiIntegrationsHistory: null,
  apiIntegrationsHealth: null,
  apiIntegrationsVisibility: { dashboard: true },
  apiIntegrationsSelectedMetric: 'tokenPerCall',
  apiIntegrationsActiveWindow: '8d',
};
// esbuild wraps the bundle in an IIFE, so top-level declarations are no longer page globals. The e2e
// tests (page.evaluate), the vitest tests under frontend/test/ and devtools reach the dashboard's state
// and a few render functions through window; add a name here when a test needs it. Nothing is exported
// from this file: an `export` makes it an ES module to node, which breaks the Go tests that concatenate
// frontend/*.js and run it as a script, so the vitest tests import it for its side effects and take
// their functions from here instead.
Object.assign(globalThis, {
  State,
  accountOverviewCardHTML,
  chartStaleMark,
  closeModal,
  closeProviderSettingsModal,
  fetchCodexUsage,
  fetchHistory,
  hideDetailModal,
  initNotificationCenter,
  openAntigravityModal,
  openCopilotModal,
  openProviderSettingsModal,
  renderAllProvidersView,
  renderCodexAccountSections,
  renderCodexQuotaCards,
  renderCyclesTable,
  renderOverviewTable,
  setupProviderSelector,
  showDetailModal,
  windowQuotaSampleHTML,
});
// The card, insight, table and chart helpers test/dashboard_render.test.js drives.
Object.assign(globalThis, {
  allViewEntryIsWaiting,
  pickAnthropicAccount,
  populateAnthropicAccountMenu,
  quotaGridHeightKey,
  switchAnthropicAccount,
  requestAccountChanged,
  chartAccountLabel,
  markHistoryFailureStale,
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
  renderGrokQuotaCards,
  renderInsightCards,
  renderInsightsRangePills,
  renderKimiQuotaCards,
  renderMiniMaxQuotaCards,
  renderOpenCodeQuotaCards,
});

// ── Persistence ──

function loadHiddenQuotas() {
  try {
    const stored = localStorage.getItem('onwatch-hidden-quotas');
    if (stored) {
      State.hiddenQuotas = new Set(JSON.parse(stored));
    }
  } catch (e) {
    // silent - localStorage read failure is non-critical
    State.hiddenQuotas = new Set();
  }
}

function saveHiddenQuotas() {
  try {
    localStorage.setItem('onwatch-hidden-quotas', JSON.stringify([...State.hiddenQuotas]));
  } catch (e) {
    // silent
  }
}

// ── Codex Profile Persistence (multi-account beta) ──

function loadCodexAccount() {
  try {
    const stored = localStorage.getItem('onwatch-codex-account');
    if (stored === 'all') {
      State.codexAccount = 'all';
    } else if (stored) {
      const parsed = parseInt(stored, 10);
      State.codexAccount = isNaN(parsed) ? 1 : parsed;
    }
  } catch (e) {
    State.codexAccount = 1;
  }
}

function saveCodexAccount(account) {
  State.codexAccount = account;
  try {
    localStorage.setItem('onwatch-codex-account', account);
  } catch (e) {
    // silent
  }
}

async function loadCodexProfiles() {
  try {
    const res = await authFetch(`${API_BASE}/api/codex/profiles`);
    if (!res.ok) return;
    const data = await res.json();
    if (data.profiles && data.profiles.length > 0) {
      // Filter out deleted profiles and "default" profile for dashboard tabs
      const activeProfiles = data.profiles.filter(p => !p.deletedAt);
      const customProfiles = activeProfiles.filter(p => p.name !== 'default');
      if (customProfiles.length > 0) {
        State.codexProfiles = customProfiles;
      } else if (activeProfiles.length > 0) {
        State.codexProfiles = activeProfiles;
      } else {
        // All profiles deleted - no tabs needed
        State.codexProfiles = [];
      }
      applyDefaultCodexSelection();
      populateCodexProfileTabs();
      updateCodexProfileTabsVisibility();
    }
  } catch (e) {
    // silent - profiles endpoint may not exist on older versions
  }
}

// Pick the default Codex selection on first load: honor a stored preference
// ('all' or a specific account id); otherwise default to the aggregate "All
// accounts" overview when more than one account exists.
function applyDefaultCodexSelection() {
  let stored = null;
  try { stored = localStorage.getItem('onwatch-codex-account'); } catch (e) { stored = null; }
  if (stored === 'all') { State.codexAccount = 'all'; return; }
  const storedId = stored != null ? parseInt(stored, 10) : NaN;
  if (!isNaN(storedId) && State.codexProfiles.find(p => p.id === storedId)) {
    State.codexAccount = storedId;
    return;
  }
  if (State.codexProfiles.length > 1) {
    State.codexAccount = 'all';
  } else if (State.codexProfiles.length === 1) {
    State.codexAccount = State.codexProfiles[0].id;
  }
}

function populateCodexProfileTabs() {
  const dropdown = document.getElementById('codex-profile-dropdown');
  const menu = document.getElementById('codex-profile-menu');
  if (!dropdown || !menu) return;

  // Only show dropdown if there are multiple profiles
  if (State.codexProfiles.length <= 1) {
    dropdown.style.display = 'none';
    return;
  }

  menu.innerHTML = '';

  // "All accounts" aggregate option always sits at the top for multi-account.
  const allItem = document.createElement('li');
  allItem.className = 'codex-profile-item' + (State.codexAccount === 'all' ? ' active' : '');
  allItem.dataset.accountId = 'all';
  allItem.textContent = 'All accounts';
  allItem.setAttribute('role', 'option');
  allItem.setAttribute('aria-selected', State.codexAccount === 'all' ? 'true' : 'false');
  allItem.addEventListener('click', () => {
    switchCodexProfile('all');
    closeCodexProfileDropdown();
  });
  menu.appendChild(allItem);

  for (const profile of State.codexProfiles) {
    const li = document.createElement('li');
    li.className = 'codex-profile-item' + (profile.id === State.codexAccount ? ' active' : '');
    li.dataset.accountId = profile.id;
    li.textContent = profile.name;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', profile.id === State.codexAccount ? 'true' : 'false');
    li.addEventListener('click', () => {
      switchCodexProfile(profile.id);
      closeCodexProfileDropdown();
    });
    menu.appendChild(li);
  }

  // If current selection is neither 'all' nor a known profile, reset to first profile
  if (State.codexAccount !== 'all' && !State.codexProfiles.find(p => p.id === State.codexAccount)) {
    State.codexAccount = State.codexProfiles[0].id;
    saveCodexAccount(State.codexAccount);
    updateProfileTabsActive();
  }

  updateProfileTabsActive();
}

function switchCodexProfile(accountId) {
  if (State.codexAccount === accountId) return;
  State.codexAccount = accountId;
  saveCodexAccount(accountId);
  updateProfileTabsActive();
  refreshAll();
}

function updateProfileTabsActive() {
  const label = document.getElementById('codex-profile-label');
  const menu = document.getElementById('codex-profile-menu');
  if (!menu) return;

  if (label) {
    if (State.codexAccount === 'all') {
      label.textContent = 'All accounts';
    } else {
      const activeProfile = State.codexProfiles.find(p => p.id === State.codexAccount);
      if (activeProfile) label.textContent = activeProfile.name;
    }
  }

  menu.querySelectorAll('.codex-profile-item').forEach(item => {
    const isActive = item.dataset.accountId === 'all'
      ? State.codexAccount === 'all'
      : parseInt(item.dataset.accountId, 10) === State.codexAccount;
    item.classList.toggle('active', isActive);
    item.setAttribute('aria-selected', isActive ? 'true' : 'false');
  });
}

function closeCodexProfileDropdown() {
  const trigger = document.getElementById('codex-profile-trigger');
  const menu = document.getElementById('codex-profile-menu');
  if (trigger) trigger.setAttribute('aria-expanded', 'false');
  if (menu) menu.classList.remove('open');
}

// Show/hide profile dropdown based on current provider and profile count
function updateCodexProfileTabsVisibility() {
  const dropdown = document.getElementById('codex-profile-dropdown');
  if (!dropdown) return;

  const provider = getCurrentProvider();
  const show = provider === 'codex' && State.codexProfiles.length > 1;
  dropdown.style.display = show ? '' : 'none';
}

// Refresh all dashboard data (used when switching profiles)
function refreshAll() {
  const refreshBtn = document.getElementById('refresh-btn');
  if (refreshBtn) refreshBtn.classList.add('spinning');
  const tasks = [fetchCurrent(), fetchDeepInsights(), fetchHistory()];
  if (shouldShowCyclesTable()) tasks.push(fetchCycles());
  if (shouldShowSessionsTable()) tasks.push(fetchSessions());
  if (shouldShowOverviewTable()) tasks.push(fetchCycleOverview());
  Promise.all(tasks).finally(() => {
    if (refreshBtn) setTimeout(() => refreshBtn.classList.remove('spinning'), 600);
  });
}

function initCodexProfileTabs() {
  // Set up dropdown toggle behavior
  const trigger = document.getElementById('codex-profile-trigger');
  const menu = document.getElementById('codex-profile-menu');
  if (!trigger || !menu) return;

  trigger.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = menu.classList.toggle('open');
    trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
  });

  // Close on outside click
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.codex-profile-dropdown')) {
      closeCodexProfileDropdown();
    }
  });

  // Close on Escape
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeCodexProfileDropdown();
  });
}

function codexAccountParam() {
  if (!State.codexAccount || State.codexAccount === 'all') return '';
  return `&account=${encodeURIComponent(State.codexAccount)}`;
}

// ── MiniMax Account Persistence (multi-account) ──

function loadMiniMaxAccount() {
  try {
    const stored = localStorage.getItem('onwatch-minimax-account');
    if (stored === 'all') {
      State.minimaxAccount = 'all';
    } else if (stored) {
      const parsed = parseInt(stored, 10);
      State.minimaxAccount = isNaN(parsed) ? null : parsed;
    }
  } catch (e) {
    State.minimaxAccount = null;
  }
}

function saveMiniMaxAccount(account) {
  State.minimaxAccount = account;
  try {
    localStorage.setItem('onwatch-minimax-account', account);
  } catch (e) {
    // silent
  }
}

async function loadMiniMaxAccounts() {
  try {
    const res = await authFetch(`${API_BASE}/api/minimax/accounts`);
    if (!res.ok) return;
    const data = await res.json();
    if (data.accounts && data.accounts.length > 0) {
      const activeAccounts = data.accounts.filter(a => !a.deletedAt);
      State.minimaxAccounts = activeAccounts;
      applyDefaultMiniMaxSelection();
      populateMiniMaxAccountTabs();
      updateMiniMaxAccountTabsVisibility();
    }
  } catch (e) {
    // silent
  }
}

// Mirror of applyDefaultCodexSelection for MiniMax accounts.
function applyDefaultMiniMaxSelection() {
  let stored = null;
  try { stored = localStorage.getItem('onwatch-minimax-account'); } catch (e) { stored = null; }
  if (stored === 'all') { State.minimaxAccount = 'all'; return; }
  const storedId = stored != null ? parseInt(stored, 10) : NaN;
  if (!isNaN(storedId) && State.minimaxAccounts.find(a => a.id === storedId)) {
    State.minimaxAccount = storedId;
    return;
  }
  if (State.minimaxAccounts.length > 1) {
    State.minimaxAccount = 'all';
  } else if (State.minimaxAccounts.length === 1) {
    State.minimaxAccount = State.minimaxAccounts[0].id;
  }
}

function populateMiniMaxAccountTabs() {
  const dropdown = document.getElementById('minimax-profile-dropdown');
  const menu = document.getElementById('minimax-profile-menu');
  if (!dropdown || !menu) return;

  if (!State.minimaxAccounts || State.minimaxAccounts.length <= 1) {
    dropdown.style.display = 'none';
    return;
  }

  menu.innerHTML = '';

  const allItem = document.createElement('li');
  allItem.className = 'codex-profile-item' + (State.minimaxAccount === 'all' ? ' active' : '');
  allItem.dataset.accountId = 'all';
  allItem.textContent = 'All accounts';
  allItem.setAttribute('role', 'option');
  allItem.setAttribute('aria-selected', State.minimaxAccount === 'all' ? 'true' : 'false');
  allItem.addEventListener('click', () => {
    switchMiniMaxAccount('all');
    closeMiniMaxAccountDropdown();
  });
  menu.appendChild(allItem);

  for (const account of State.minimaxAccounts) {
    const li = document.createElement('li');
    li.className = 'codex-profile-item' + (account.id === State.minimaxAccount ? ' active' : '');
    li.dataset.accountId = account.id;
    li.textContent = account.name;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', account.id === State.minimaxAccount ? 'true' : 'false');
    li.addEventListener('click', () => {
      switchMiniMaxAccount(account.id);
      closeMiniMaxAccountDropdown();
    });
    menu.appendChild(li);
  }

  if (State.minimaxAccount !== 'all' && !State.minimaxAccounts.find(a => a.id === State.minimaxAccount)) {
    State.minimaxAccount = State.minimaxAccounts[0].id;
    saveMiniMaxAccount(State.minimaxAccount);
    updateMiniMaxAccountTabsActive();
  }

  updateMiniMaxAccountTabsActive();
}

function switchMiniMaxAccount(accountId) {
  if (State.minimaxAccount === accountId) return;
  State.minimaxAccount = accountId;
  saveMiniMaxAccount(accountId);
  updateMiniMaxAccountTabsActive();
  refreshAll();
}

function updateMiniMaxAccountTabsActive() {
  const label = document.getElementById('minimax-profile-label');
  const menu = document.getElementById('minimax-profile-menu');
  if (!menu) return;

  if (label) {
    if (State.minimaxAccount === 'all') {
      label.textContent = 'All accounts';
    } else {
      const active = State.minimaxAccounts && State.minimaxAccounts.find(a => a.id === State.minimaxAccount);
      if (active) label.textContent = active.name;
    }
  }

  menu.querySelectorAll('.codex-profile-item').forEach(item => {
    const isActive = item.dataset.accountId === 'all'
      ? State.minimaxAccount === 'all'
      : parseInt(item.dataset.accountId, 10) === State.minimaxAccount;
    item.classList.toggle('active', isActive);
    item.setAttribute('aria-selected', isActive ? 'true' : 'false');
  });
}

function closeMiniMaxAccountDropdown() {
  const trigger = document.getElementById('minimax-profile-trigger');
  const menu = document.getElementById('minimax-profile-menu');
  if (trigger) trigger.setAttribute('aria-expanded', 'false');
  if (menu) menu.classList.remove('open');
}

function updateMiniMaxAccountTabsVisibility() {
  const dropdown = document.getElementById('minimax-profile-dropdown');
  if (!dropdown) return;

  const provider = getCurrentProvider();
  const show = provider === 'minimax' && State.minimaxAccounts && State.minimaxAccounts.length > 1;
  dropdown.style.display = show ? '' : 'none';
}

function initMiniMaxAccountTabs() {
  const trigger = document.getElementById('minimax-profile-trigger');
  const menu = document.getElementById('minimax-profile-menu');
  if (!trigger || !menu) return;

  trigger.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = menu.classList.toggle('open');
    trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
  });

  document.addEventListener('click', (e) => {
    if (!e.target.closest('#minimax-profile-dropdown')) {
      closeMiniMaxAccountDropdown();
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeMiniMaxAccountDropdown();
  });
}

function minimaxAccountParam() {
  if (!State.minimaxAccount || State.minimaxAccount === 'all') return '';
  return `&account=${encodeURIComponent(State.minimaxAccount)}`;
}

// ── Alibaba Account Persistence (multi-account) ──

function loadAlibabaAccount() {
  try {
    const stored = localStorage.getItem('onwatch-alibaba-account');
    if (stored === 'all') {
      State.alibabaAccount = 'all';
    } else if (stored) {
      const parsed = parseInt(stored, 10);
      State.alibabaAccount = isNaN(parsed) ? null : parsed;
    }
  } catch (e) {
    State.alibabaAccount = null;
  }
}

function saveAlibabaAccount(account) {
  State.alibabaAccount = account;
  try {
    localStorage.setItem('onwatch-alibaba-account', account);
  } catch (e) {
    // silent
  }
}

async function loadAlibabaAccounts() {
  try {
    const res = await authFetch(`${API_BASE}/api/alibaba/accounts`);
    if (!res.ok) return;
    const data = await res.json();
    if (data.accounts && data.accounts.length > 0) {
      let activeAccounts = data.accounts.filter(a => !a.deletedAt);
      // The seeded empty "default" account is only a placeholder; hide it as
      // soon as another account has cookies.
      const withCookies = activeAccounts.filter(a => a.hasCookies);
      if (withCookies.length > 0) activeAccounts = withCookies;
      State.alibabaAccounts = activeAccounts;
      applyDefaultAlibabaSelection();
      populateAlibabaAccountTabs();
      updateAlibabaAccountTabsVisibility();
    }
  } catch (e) {
    // silent
  }
}

// Mirror of applyDefaultCodexSelection for Alibaba accounts.
function applyDefaultAlibabaSelection() {
  let stored = null;
  try { stored = localStorage.getItem('onwatch-alibaba-account'); } catch (e) { stored = null; }
  if (stored === 'all') { State.alibabaAccount = 'all'; return; }
  const storedId = stored != null ? parseInt(stored, 10) : NaN;
  if (!isNaN(storedId) && State.alibabaAccounts.find(a => a.id === storedId)) {
    State.alibabaAccount = storedId;
    return;
  }
  if (State.alibabaAccounts.length > 1) {
    State.alibabaAccount = 'all';
  } else if (State.alibabaAccounts.length === 1) {
    State.alibabaAccount = State.alibabaAccounts[0].id;
  }
}

function populateAlibabaAccountTabs() {
  const dropdown = document.getElementById('alibaba-profile-dropdown');
  const menu = document.getElementById('alibaba-profile-menu');
  if (!dropdown || !menu) return;

  if (!State.alibabaAccounts || State.alibabaAccounts.length <= 1) {
    dropdown.style.display = 'none';
    return;
  }

  menu.innerHTML = '';

  const allItem = document.createElement('li');
  allItem.className = 'codex-profile-item' + (State.alibabaAccount === 'all' ? ' active' : '');
  allItem.dataset.accountId = 'all';
  allItem.textContent = 'All accounts';
  allItem.setAttribute('role', 'option');
  allItem.setAttribute('aria-selected', State.alibabaAccount === 'all' ? 'true' : 'false');
  allItem.addEventListener('click', () => {
    switchAlibabaAccount('all');
    closeAlibabaAccountDropdown();
  });
  menu.appendChild(allItem);

  for (const account of State.alibabaAccounts) {
    const li = document.createElement('li');
    li.className = 'codex-profile-item' + (account.id === State.alibabaAccount ? ' active' : '');
    li.dataset.accountId = account.id;
    li.textContent = account.name;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', account.id === State.alibabaAccount ? 'true' : 'false');
    li.addEventListener('click', () => {
      switchAlibabaAccount(account.id);
      closeAlibabaAccountDropdown();
    });
    menu.appendChild(li);
  }

  if (State.alibabaAccount !== 'all' && !State.alibabaAccounts.find(a => a.id === State.alibabaAccount)) {
    State.alibabaAccount = State.alibabaAccounts[0].id;
    saveAlibabaAccount(State.alibabaAccount);
    updateAlibabaAccountTabsActive();
  }

  updateAlibabaAccountTabsActive();
}

function switchAlibabaAccount(accountId) {
  if (State.alibabaAccount === accountId) return;
  State.alibabaAccount = accountId;
  saveAlibabaAccount(accountId);
  updateAlibabaAccountTabsActive();
  refreshAll();
}

function updateAlibabaAccountTabsActive() {
  const label = document.getElementById('alibaba-profile-label');
  const menu = document.getElementById('alibaba-profile-menu');
  if (!menu) return;

  if (label) {
    if (State.alibabaAccount === 'all') {
      label.textContent = 'All accounts';
    } else {
      const active = State.alibabaAccounts && State.alibabaAccounts.find(a => a.id === State.alibabaAccount);
      if (active) label.textContent = active.name;
    }
  }

  menu.querySelectorAll('.codex-profile-item').forEach(item => {
    const isActive = item.dataset.accountId === 'all'
      ? State.alibabaAccount === 'all'
      : parseInt(item.dataset.accountId, 10) === State.alibabaAccount;
    item.classList.toggle('active', isActive);
    item.setAttribute('aria-selected', isActive ? 'true' : 'false');
  });
}

function closeAlibabaAccountDropdown() {
  const trigger = document.getElementById('alibaba-profile-trigger');
  const menu = document.getElementById('alibaba-profile-menu');
  if (trigger) trigger.setAttribute('aria-expanded', 'false');
  if (menu) menu.classList.remove('open');
}

function updateAlibabaAccountTabsVisibility() {
  const dropdown = document.getElementById('alibaba-profile-dropdown');
  if (!dropdown) return;

  const provider = getCurrentProvider();
  const show = provider === 'alibaba' && State.alibabaAccounts && State.alibabaAccounts.length > 1;
  dropdown.style.display = show ? '' : 'none';
}

function initAlibabaAccountTabs() {
  const trigger = document.getElementById('alibaba-profile-trigger');
  const menu = document.getElementById('alibaba-profile-menu');
  if (!trigger || !menu) return;

  trigger.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = menu.classList.toggle('open');
    trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
  });

  document.addEventListener('click', (e) => {
    if (!e.target.closest('#alibaba-profile-dropdown')) {
      closeAlibabaAccountDropdown();
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeAlibabaAccountDropdown();
  });
}

function alibabaAccountParam() {
  if (!State.alibabaAccount || State.alibabaAccount === 'all') return '';
  return `&account=${encodeURIComponent(State.alibabaAccount)}`;
}

// ── Anthropic accounts (one per Claude login) ──
// Each Claude login on the machine (System default, orca profiles, any
// CLAUDE_CONFIG_DIR) is tracked separately. The picker beside the page title
// chooses which one the page shows; it appears only with two or more logins.

function anthropicAccountParam() {
  if (!State.anthropicAccount) return '';
  return `&account=${encodeURIComponent(State.anthropicAccount)}`;
}

// pickAnthropicAccount keeps a stored choice that still exists, else shows the
// login with the newest data: the one the user is working in.
function pickAnthropicAccount(accounts, stored) {
  if (!Array.isArray(accounts) || accounts.length === 0) return null;
  const storedId = parseInt(stored, 10);
  if (!isNaN(storedId) && accounts.some(a => a.accountId === storedId)) return storedId;
  const newest = [...accounts].sort((a, b) =>
    String(b.lastSeenAt || '').localeCompare(String(a.lastSeenAt || '')))[0];
  return newest.accountId;
}

// loadAnthropicAccounts fetches the logins. The first load picks the account
// to show; a refresh (each auto-refresh tick) only adds logins first seen
// since, and never changes the selection under the user.
async function loadAnthropicAccounts(refresh) {
  try {
    const res = await authFetch(`${API_BASE}/api/anthropic/accounts`);
    if (!res.ok) return;
    const data = await res.json();
    const accounts = Array.isArray(data.accounts) ? data.accounts : [];
    if (refresh) {
      const shape = list => list.map(a => `${a.accountId}:${a.label}`).join('|');
      if (shape(accounts) === shape(State.anthropicAccounts || [])) return;
      State.anthropicAccounts = accounts;
    } else {
      State.anthropicAccounts = accounts;
      let stored = null;
      try { stored = localStorage.getItem('onwatch-anthropic-account'); } catch (e) { stored = null; }
      State.anthropicAccount = pickAnthropicAccount(accounts, stored);
    }
    populateAnthropicAccountMenu();
  } catch (e) {
    // silent: the page keeps the accounts it has
  }
}

function populateAnthropicAccountMenu() {
  const dropdown = document.getElementById('anthropic-profile-dropdown');
  const menu = document.getElementById('anthropic-profile-menu');
  const label = document.getElementById('anthropic-profile-label');
  if (!dropdown || !menu) return;
  const accounts = State.anthropicAccounts || [];
  const show = getCurrentProvider() === 'anthropic' && accounts.length > 1;
  dropdown.style.display = show ? '' : 'none';
  if (!show) return;
  menu.innerHTML = '';
  for (const account of accounts) {
    const li = document.createElement('li');
    const active = account.accountId === State.anthropicAccount;
    li.className = 'codex-profile-item' + (active ? ' active' : '');
    li.dataset.accountId = account.accountId;
    li.setAttribute('role', 'option');
    li.setAttribute('aria-selected', active ? 'true' : 'false');
    li.tabIndex = -1;
    li.textContent = account.label || 'Claude account';
    if (account.isDefault) {
      li.title = 'System default login (~/.claude). onWatch refreshes this account\'s token; other Claude Code logins are read-only.';
    }
    const choose = () => {
      closeAnthropicAccountMenu(true);
      switchAnthropicAccount(account.accountId);
    };
    li.addEventListener('click', choose);
    li.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); choose(); }
    });
    menu.appendChild(li);
  }
  const current = accounts.find(a => a.accountId === State.anthropicAccount);
  if (label && current) label.textContent = current.label || 'Claude account';
  // Sessions are recorded for the System default login only.
  const sessionsEl = document.getElementById('sessions-section');
  if (sessionsEl) sessionsEl.hidden = isNonDefaultAnthropicAccount();
}

function switchAnthropicAccount(accountId) {
  if (State.anthropicAccount === accountId) return;
  State.anthropicAccount = accountId;
  try { localStorage.setItem('onwatch-anthropic-account', String(accountId)); } catch (e) { /* silent */ }
  // Session columns are the first account's quota names; another plan has
  // other quotas, so they are picked again from the next current payload.
  State.anthropicSessionQuotas = [];
  populateAnthropicAccountMenu();
  refreshAll();
}

function closeAnthropicAccountMenu(returnFocus) {
  const trigger = document.getElementById('anthropic-profile-trigger');
  const menu = document.getElementById('anthropic-profile-menu');
  if (!menu || !menu.classList.contains('open')) return;
  menu.classList.remove('open');
  if (trigger) {
    trigger.setAttribute('aria-expanded', 'false');
    if (returnFocus) trigger.focus();
  }
}

function initAnthropicAccountMenu() {
  const trigger = document.getElementById('anthropic-profile-trigger');
  const menu = document.getElementById('anthropic-profile-menu');
  if (!trigger || !menu) return;
  const items = () => Array.from(menu.querySelectorAll('[role="option"]'));
  trigger.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = menu.classList.toggle('open');
    trigger.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
    if (isOpen) (menu.querySelector('[aria-selected="true"]') || items()[0])?.focus();
  });
  menu.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp' && e.key !== 'Home' && e.key !== 'End') return;
    e.preventDefault();
    const list = items();
    if (list.length === 0) return;
    const idx = list.indexOf(document.activeElement);
    let next = 0;
    if (e.key === 'End') next = list.length - 1;
    else if (e.key === 'ArrowDown') next = idx < 0 ? 0 : (idx + 1) % list.length;
    else if (e.key === 'ArrowUp') next = idx < 0 ? list.length - 1 : (idx - 1 + list.length) % list.length;
    list[next].focus();
  });
  document.addEventListener('click', (e) => {
    if (!e.target.closest('#anthropic-profile-dropdown')) closeAnthropicAccountMenu();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeAnthropicAccountMenu(menu.contains(document.activeElement));
  });
}

// ── Stable first paint ──
// theme-init.js reserves the quota cards' height from the last visit before
// the first paint (--quota-grid-reserve), so the chart and insights below do
// not jump when the cards arrive. This records that height; the key must match
// theme-init.js: provider from the URL, width in 100px steps.

function quotaGridHeightKey() {
  const provider = new URLSearchParams(window.location.search).get('provider') || '';
  return `onwatch-grid-h:${provider}:${Math.round(window.innerWidth / 100)}`;
}

function rememberQuotaGridHeight() {
  const grid = document.querySelector('.quota-grid[data-provider]');
  if (!grid || typeof ResizeObserver !== 'function') return;
  new ResizeObserver(() => {
    if (grid.childElementCount === 0) return;
    const height = Math.round(grid.getBoundingClientRect().height);
    if (height <= 0) return;
    try { localStorage.setItem(quotaGridHeightKey(), String(height)); } catch (e) { /* storage disabled */ }
  }).observe(grid);
}

// ── Insight Visibility (DB-persisted) ──

// Cross-provider insight correlation map (mirrors backend)
const insightCorrelations = [
  ['cycle_utilization', 'token_budget'],
  ['tool_share', 'tool_breakdown'],
  ['trend', 'trend_24h'],
  ['weekly_pace', 'usage_7d'],
];

// Expand a set of hidden keys with all correlated keys
function expandCorrelatedKeys(keys) {
  const expanded = new Set(keys);
  for (const group of insightCorrelations) {
    if (group.some(k => expanded.has(k))) {
      group.forEach(k => expanded.add(k));
    }
  }
  return expanded;
}

// Get all correlated keys for a given key (returns array including the key itself)
function getCorrelatedKeys(key) {
  const related = [key];
  for (const group of insightCorrelations) {
    if (group.includes(key)) {
      group.forEach(k => { if (!related.includes(k)) related.push(k); });
    }
  }
  return related;
}

// One GET /api/settings per page load: init reads it for hidden insights, the
// timezone and provider settings, which used to be three sequential round
// trips before anything else could start. Any settings write clears it.
let _settingsDataPromise = null;
function getSettingsData() {
  if (!_settingsDataPromise) {
    _settingsDataPromise = authFetch(`${API_BASE}/api/settings`)
      .then(res => (res.ok ? res.json() : null))
      .catch(() => null);
    _settingsDataPromise.then(data => { if (data === null) _settingsDataPromise = null; });
  }
  return _settingsDataPromise;
}
function invalidateSettingsData() {
  _settingsDataPromise = null;
}

async function loadHiddenInsights() {
  try {
    const data = await getSettingsData();
    if (data) {
      if (data.hidden_insights && Array.isArray(data.hidden_insights)) {
        State.hiddenInsights = new Set(data.hidden_insights);
      }
      if (data.provider_visibility && typeof data.provider_visibility === 'object') {
        State.providerVisibility = data.provider_visibility;
      } else {
        State.providerVisibility = {};
      }
      if (data.api_integrations_visibility && typeof data.api_integrations_visibility === 'object') {
        State.apiIntegrationsVisibility = data.api_integrations_visibility;
      } else {
        State.apiIntegrationsVisibility = { dashboard: true };
      }

      if (getCurrentProvider() === 'both' && (State.allProvidersCurrent || State.allProvidersInsights || State.allProvidersHistory)) {
        renderAllProvidersView();
      }
    }
  } catch (e) {
    // silent
  }
}

async function saveHiddenInsights() {
  try {
    invalidateSettingsData();
    await authFetch(`${API_BASE}/api/settings`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ hidden_insights: [...State.hiddenInsights] })
    });
  } catch (e) {
    // silent
  }
}

async function toggleInsightVisibility(key) {
  const related = getCorrelatedKeys(key);
  const isHidden = State.hiddenInsights.has(key);
  related.forEach(k => {
    if (isHidden) State.hiddenInsights.delete(k);
    else State.hiddenInsights.add(k);
  });
  await saveHiddenInsights();
  fetchDeepInsights(); // Re-fetch (backend will filter)
}

async function unhideInsight(key) {
  const related = getCorrelatedKeys(key);
  related.forEach(k => State.hiddenInsights.delete(k));
  await saveHiddenInsights();
  fetchDeepInsights();
}

// ── Provider Persistence ──

function loadDefaultProvider() {
  try {
    return localStorage.getItem('onwatch-default-provider') || '';
  } catch (e) {
    return '';
  }
}

function saveDefaultProvider(provider) {
  try {
    localStorage.setItem('onwatch-default-provider', provider);
  } catch (e) {
    // silent
  }
}

const apiIntegrationsMetricOptions = new Set([
  'tokenPerCall',
  'requestCount',
  'accumulatedTokens',
  'totalCostUsd',
  'totalTokens',
]);

function normalizeAPIIntegrationsMetric(metric) {
  const value = String(metric || '').trim();
  return apiIntegrationsMetricOptions.has(value) ? value : 'tokenPerCall';
}

function loadAPIIntegrationsPreferences() {
  try {
    const metric = localStorage.getItem('onwatch-api-integrations-metric');
    State.apiIntegrationsSelectedMetric = normalizeAPIIntegrationsMetric(metric);
    const activeWindow = localStorage.getItem('onwatch-api-integrations-active-window');
    // Only accept a window the selector offers: the "Active Integrations (...)"
    // label prints this value while parseAPIIntegrationsWindow falls back to 8d.
    if (API_INTEGRATIONS_ACTIVE_WINDOWS.includes(activeWindow)) {
      State.apiIntegrationsActiveWindow = activeWindow;
    }
  } catch (e) {
    // silent
  }
}

function saveAPIIntegrationsMetric(metric) {
  try {
    localStorage.setItem('onwatch-api-integrations-metric', normalizeAPIIntegrationsMetric(metric));
  } catch (e) {
    // silent
  }
}

function saveAPIIntegrationsActiveWindow(value) {
  try {
    localStorage.setItem('onwatch-api-integrations-active-window', value);
  } catch (e) {
    // silent
  }
}

function formatBytes(value) {
  const bytes = Number(value || 0);
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB'];
  let size = bytes;
  let unit = 0;
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024;
    unit += 1;
  }
  return `${size >= 10 || unit === 0 ? Math.round(size) : size.toFixed(1)} ${units[unit]}`;
}

const API_INTEGRATIONS_ACTIVE_WINDOWS = ['24h', '3d', '8d', '30d'];

function parseAPIIntegrationsWindow(value = State.apiIntegrationsActiveWindow) {
  switch (value) {
    case '24h':
      return 24 * 60 * 60 * 1000;
    case '3d':
      return 3 * 24 * 60 * 60 * 1000;
    case '30d':
      return 30 * 24 * 60 * 60 * 1000;
    case '8d':
    default:
      return 8 * 24 * 60 * 60 * 1000;
  }
}

function toggleQuotaVisibility(quotaType) {
  if (State.hiddenQuotas.has(quotaType)) {
    State.hiddenQuotas.delete(quotaType);
  } else {
    State.hiddenQuotas.add(quotaType);
  }
  saveHiddenQuotas();
  
  // Update chart if it exists
  if (State.chart) {
    updateChartVisibility();
  }
}

function updateChartVisibility() {
  if (getCurrentProvider() === 'both') return; // Both mode uses separate charts
  if (!State.chart) return;
  
  const provider = getCurrentProvider();
  const quotaMap = provider === 'zai'
    ? { 0: 'tokensLimit', 1: 'timeLimit', 2: 'toolCalls' }
    : { 0: 'subscription', 1: 'search', 2: 'toolCalls' };
  
  State.chart.data.datasets.forEach((ds, index) => {
    const quotaType = quotaMap[index];
    if (quotaType) {
      ds.hidden = State.hiddenQuotas.has(quotaType);
    }
  });
  
  // Recompute Y-axis based on visible datasets only
  State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
  State.chart.options.scales.y.max = State.chartYMax;
  State.chart.update('none'); // Update without animation
}

const statusConfig = {
  healthy: { label: 'Healthy', icon: 'M20 6L9 17l-5-5' },
  warning: { label: 'Warning', icon: 'M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0zM12 9v4M12 17h.01' },
  danger: { label: 'Danger', icon: 'M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0zM12 9v4M12 17h.01' },
  critical: { label: 'Critical', icon: 'M12 9v4M12 17h.01M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z' }
};

const quotaNames = {
  subscription: 'Subscription Quota',
  search: 'Search (Hourly)',
  toolCalls: 'Tool Call Discounts',
  coding_plan: 'Coding'
};

// freshnessLabel returns a human-readable label for per-quota data freshness.
function freshnessLabel(quota) {
  const age = quota.ageSeconds || 0;
  const src = quota.source === 'statusline' ? 'Live' : 'API';
  if (age < 60) return `${src} - just now`;
  if (age < 3600) return `${src} - ${Math.floor(age / 60)}m ago`;
  if (age < 86400) return `${src} - ${Math.floor(age / 3600)}h ago`;
  return `${src} - ${Math.floor(age / 86400)}d ago`;
}

// Anthropic display names (mirrors backend anthropicDisplayNames)
const anthropicDisplayNames = {
  five_hour: '5-Hour Limit',
  seven_day: 'Weekly All-Model',
  seven_day_sonnet: 'Weekly Sonnet',
  monthly_limit: 'Monthly Limit',
  extra_usage: 'Extra Usage'
};

// Per-model weekly buckets (limits[].kind=weekly_scoped) are keyed dynamically
// by model, so their label is derived from the key rather than listed above.
// Mirrors AnthropicDisplayName / anthropicScopedModelLabel in the backend.
const ANTHROPIC_SCOPED_QUOTA_PREFIX = 'seven_day_scoped_';

function isAnthropicScopedQuota(key) {
  return typeof key === 'string' &&
    key.startsWith(ANTHROPIC_SCOPED_QUOTA_PREFIX) &&
    key.length > ANTHROPIC_SCOPED_QUOTA_PREFIX.length;
}

// A weekly bucket scoped to one model, by either route: promoted from limits[]
// (seven_day_scoped_*) or reported straight from the statusline under a name we
// have no entry for (seven_day_*). Mirrors IsAnthropicPerModelWeekly in Go.
function isAnthropicPerModelWeekly(key) {
  if (isAnthropicScopedQuota(key)) return true;
  if (typeof key !== 'string' || anthropicDisplayNames[key]) return false;
  return key.startsWith('seven_day_') && key.length > 'seven_day_'.length;
}

function anthropicModelWords(slug) {
  return slug
    .split('_')
    .filter(Boolean)
    .map(w => w.charAt(0).toUpperCase() + w.slice(1))
    .join(' ');
}

function anthropicQuotaLabel(key) {
  if (anthropicDisplayNames[key]) return anthropicDisplayNames[key];
  let slug = null;
  if (isAnthropicScopedQuota(key)) {
    slug = key.slice(ANTHROPIC_SCOPED_QUOTA_PREFIX.length);
  } else if (isAnthropicPerModelWeekly(key)) {
    slug = key.slice('seven_day_'.length);
  }
  if (slug === null) return key;
  const model = anthropicModelWords(slug);
  return model ? `Weekly ${model}` : key;
}

// Anthropic quota icons (mapped by key)
const anthropicQuotaIcons = {
  five_hour: '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>',       // clock
  seven_day: '<rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/>', // calendar
  seven_day_sonnet: '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>', // layers
  monthly_limit: '<rect x="2" y="7" width="20" height="14" rx="2" ry="2"/><path d="M16 21V5a2 2 0 0 0-2-2h-4a2 2 0 0 0-2 2v16"/>', // briefcase
  extra_usage: '<path d="M21.21 15.89A10 10 0 1 1 8 2.83"/><path d="M22 12A10 10 0 0 0 12 2v10z"/>' // pie-chart
};

// Anthropic chart colors keyed by quota name (stable regardless of which quotas exist)
const anthropicChartColorMap = {
  five_hour:        { border: '#D97757', bg: 'rgba(217, 119, 87, 0.08)' },   // coral
  seven_day:        { border: '#10B981', bg: 'rgba(16, 185, 129, 0.08)' },   // emerald
  seven_day_sonnet: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.08)' },   // blue
  monthly_limit:    { border: '#A855F7', bg: 'rgba(168, 85, 247, 0.08)' },   // violet
  extra_usage:      { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.08)' }    // amber
};
// Per-model weekly buckets (Weekly Fable, ...) land here. Pink first: teal
// reads as the emerald Weekly All-Model line beside it.
const anthropicChartColorFallback = [
  { border: '#EC4899', bg: 'rgba(236, 72, 153, 0.08)' },
  { border: '#84CC16', bg: 'rgba(132, 204, 22, 0.08)' },
  { border: '#14B8A6', bg: 'rgba(20, 184, 166, 0.08)' }
];

// Z.ai card headings depend on the plan: credit-based accounts report
// "5-Hour Credits" / "Weekly Credits" where the legacy coding plan reports
// "Time Limit" / "Tokens Limit" (issue #122). Chart legends, modals and the
// quota list reuse whatever the current payload called the card so the whole
// page agrees.
function zaiQuotaLabel(quotaKey, fallback) {
  const name = State.currentQuotas && State.currentQuotas[quotaKey] && State.currentQuotas[quotaKey].name;
  return name || fallback;
}

// ── Copilot display names (mirrors backend CopilotDisplayName) ──
const copilotDisplayNames = {
  premium_interactions: 'Premium Requests',
  chat: 'Chat',
  completions: 'Completions'
};

const codexDisplayNames = {
  five_hour: '5-Hour Limit',
  seven_day: 'Weekly All-Model',
  code_review: 'Review Requests'
};

const codexSessionLabels = {
  sub: '5-Hour Limit',
  search: 'Weekly All-Model'
};

function getCodexSessionLabel(index) {
  const names = State.codexQuotaNames || [];
  const key = names[index];
  if (key) {
    return codexDisplayNames[key] || key;
  }
  return index === 0 ? codexSessionLabels.sub : codexSessionLabels.search;
}

function updateCodexSessionHeaders() {
  for (let i = 0; i < 2; i++) {
    const el = document.getElementById(`codex-session-col-${i}`);
    if (!el) continue;
    const label = escapeHTML(getCodexSessionLabel(i).replace(/ Limit$/, ''));
    el.innerHTML = `${label} <span class="sort-arrow"></span>`;
  }
}

function normalizeCodexPlanType(planType) {
  return typeof planType === 'string' ? planType.trim().toLowerCase() : '';
}

function isCodexFreePlan(planType) {
  return normalizeCodexPlanType(planType) === 'free';
}

function codexVisibleQuotaNames(planType) {
  return isCodexFreePlan(planType)
    ? ['seven_day', 'code_review']
    : ['five_hour', 'seven_day', 'code_review'];
}

const anthropicQuotaOrder = ['five_hour', 'seven_day', 'seven_day_sonnet', 'monthly_limit', 'extra_usage'];
const codexQuotaOrder = ['five_hour', 'seven_day', 'code_review'];
const cursorQuotaOrder = ['total_usage', 'auto_usage', 'api_usage', 'credits', 'on_demand'];

function quotaOrderForProvider(provider) {
  if (provider === 'anthropic') return anthropicQuotaOrder;
  if (provider === 'codex') return codexQuotaOrder;
  if (provider === 'cursor') return cursorQuotaOrder;
  if (provider === 'mistral') return ['api_included', 'vibe_included'];
  if (provider === 'opencode') return opencodeQuotaOrder;
  if (provider === 'ollama') return ollamaQuotaOrder;
  if (provider === 'muse') return museQuotaOrder;
  if (provider === 'commandcode') return commandCodeQuotaOrder;
  if (provider === 'alibaba') return alibabaQuotaOrder;
  return [];
}

function sortQuotaKeysForProvider(keys, provider) {
  const sorted = Array.isArray(keys) ? [...keys] : Array.from(keys || []);
  const preferred = quotaOrderForProvider(provider);
  if (preferred.length === 0) {
    return sorted.sort();
  }
  const rank = new Map(preferred.map((name, index) => [name, index]));
  // Dynamic per-model weekly quotas rank just after Weekly Sonnet instead of
  // falling to the tail - one of them is often the binding limit.
  const rankOf = (key) => {
    if (rank.has(key)) return rank.get(key);
    if (provider === 'anthropic' && isAnthropicScopedQuota(key)) {
      return (rank.has('seven_day_sonnet') ? rank.get('seven_day_sonnet') : 0) + 0.5;
    }
    return Number.MAX_SAFE_INTEGER;
  };
  return sorted.sort((left, right) => {
    const leftRank = rankOf(left);
    const rightRank = rankOf(right);
    if (leftRank !== rightRank) return leftRank - rightRank;
    return String(left).localeCompare(String(right));
  });
}

function sortQuotaEntriesForProvider(quotas, provider) {
  if (!Array.isArray(quotas)) return [];
  const preferred = quotaOrderForProvider(provider);
  if (preferred.length === 0) return [...quotas];
  return sortItemsByPreference(quotas, preferred, (quota) => quota && quota.name);
}

function setCodexPlanType(planType) {
  const normalized = normalizeCodexPlanType(planType);
  if (!normalized) return false;
  const changed = State.codexPlanType !== normalized;
  State.codexPlanType = normalized;
  return changed;
}

function filterCodexQuotasForPlan(quotas, planType) {
  if (!Array.isArray(quotas)) return [];
  const preferred = new Set(codexVisibleQuotaNames(planType));
  let filtered = quotas
    .filter(q => q && q.name && preferred.has(q.name));

  if (filtered.length === 0) {
    if (isCodexFreePlan(planType)) {
      // Free plans should never render five_hour even if backend reports it.
      filtered = quotas.filter(q => q && q.name && q.name !== 'five_hour');
    } else {
      filtered = quotas.filter(q => q && q.name);
    }
  }

  return sortQuotaEntriesForProvider(filtered, 'codex');
}

// Codex chart colors keyed by quota name
const codexChartColorMap = {
  five_hour: { border: '#0EA5E9', bg: 'rgba(14, 165, 233, 0.08)' },
  seven_day: { border: '#22C55E', bg: 'rgba(34, 197, 94, 0.08)' },
  code_review: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.08)' }
};
const codexChartColorFallback = [
  { border: '#F97316', bg: 'rgba(249, 115, 22, 0.08)' },
  { border: '#A855F7', bg: 'rgba(168, 85, 247, 0.08)' }
];

// Copilot quota icons (mapped by key)
const copilotQuotaIcons = {
  premium_interactions: '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>', // layers
  chat: '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>', // message-square
  completions: '<polyline points="20 6 9 17 4 12"/>' // check
};

// Copilot chart colors keyed by quota name
const copilotChartColorMap = {
  premium_interactions: { border: '#6e40c9', bg: 'rgba(110, 64, 201, 0.08)' }, // GitHub purple
  chat:                 { border: '#2ea043', bg: 'rgba(46, 160, 67, 0.08)' },  // GitHub green
  completions:          { border: '#58a6ff', bg: 'rgba(88, 166, 255, 0.08)' }  // GitHub blue
};
const copilotChartColorFallback = [
  { border: '#f78166', bg: 'rgba(247, 129, 102, 0.08)' },
  { border: '#a371f7', bg: 'rgba(163, 113, 247, 0.08)' }
];

const antigravityChartColorMap = {
  antigravity_claude_gpt: { border: '#D97757', bg: 'rgba(217, 119, 87, 0.08)' },
  antigravity_gemini: { border: '#10B981', bg: 'rgba(16, 185, 129, 0.08)' },
  // Legacy Pro/Flash keys (pre shared-pool) map to the same color
  antigravity_gemini_pro: { border: '#10B981', bg: 'rgba(16, 185, 129, 0.08)' },
  antigravity_gemini_flash: { border: '#10B981', bg: 'rgba(16, 185, 129, 0.08)' },
  // agy CLI bucket rows (weekly + 5h per group)
  'gemini-weekly': { border: '#10B981', bg: 'rgba(16, 185, 129, 0.08)' },
  'gemini-5h': { border: '#34D399', bg: 'rgba(52, 211, 153, 0.08)' },
  '3p-weekly': { border: '#D97757', bg: 'rgba(217, 119, 87, 0.08)' },
  '3p-5h': { border: '#E8A38C', bg: 'rgba(232, 163, 140, 0.08)' },
};
const antigravityChartColorFallback = [
  { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.08)' },
  { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.08)' },
];

const minimaxDisplayNames = {
  'Coding': 'Coding',
  'Image': 'Image',
  'Music': 'Music',
  'Speech': 'Speech',
  'Weekly Coding': 'Weekly Coding',
  'Weekly Image': 'Weekly Image',
  'Weekly Music': 'Weekly Music',
  'Weekly Speech': 'Weekly Speech',
  'weekly_Coding': 'Weekly Coding',
  'weekly_Image': 'Weekly Image',
  'weekly_Music': 'Weekly Music',
  'weekly_Speech': 'Weekly Speech',
  // The cards and logging history key weekly pools as "wkly_" + pool name.
  'wkly_Coding': 'Weekly Coding',
  'wkly_Image': 'Weekly Image',
  'wkly_Music': 'Weekly Music',
  'wkly_Speech': 'Weekly Speech',
};

const minimaxChartColorMap = {
  'Coding': { border: '#F97316', bg: 'rgba(249, 115, 22, 0.08)' },
  'Image': { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.08)' },
  'Music': { border: '#EC4899', bg: 'rgba(236, 72, 153, 0.08)' },
  'Speech': { border: '#14B8A6', bg: 'rgba(20, 184, 166, 0.08)' },
};
const minimaxChartColorFallback = [
  { border: '#F7DC6F', bg: 'rgba(247, 220, 111, 0.08)' },
  { border: '#BB8FCE', bg: 'rgba(187, 143, 206, 0.08)' },
];

const geminiDisplayNames = {
  'pro': 'Gemini Pro',
  'flash': 'Gemini Flash',
  'flash_lite': 'Gemini Flash Lite',
};

const cursorDisplayNames = {
  'total_usage': 'Total Usage',
  'auto_usage': 'Auto + Composer',
  'api_usage': 'API Usage',
  'credits': 'Credits',
  'on_demand': 'On-Demand',
};

const geminiChartColorMap = {
  'pro': { border: '#4285F4', bg: 'rgba(66, 133, 244, 0.08)' },
  'flash': { border: '#34A853', bg: 'rgba(52, 168, 83, 0.08)' },
  'flash_lite': { border: '#FBBC04', bg: 'rgba(251, 188, 4, 0.08)' },
};

const cursorChartColorMap = {
  'total_usage': { border: '#6366f1', bg: 'rgba(99, 102, 241, 0.08)' },
  'auto_usage': { border: '#8b5cf6', bg: 'rgba(139, 92, 246, 0.08)' },
  'api_usage': { border: '#a78bfa', bg: 'rgba(167, 139, 250, 0.08)' },
  'credits': { border: '#10b981', bg: 'rgba(16, 185, 129, 0.08)' },
  'on_demand': { border: '#f59e0b', bg: 'rgba(245, 158, 11, 0.08)' },
};
const cursorChartColorFallback = [
  { border: '#6366f1', bg: 'rgba(99, 102, 241, 0.08)' },
  { border: '#8b5cf6', bg: 'rgba(139, 92, 246, 0.08)' },
  { border: '#a78bfa', bg: 'rgba(167, 139, 250, 0.08)' },
  { border: '#10b981', bg: 'rgba(16, 185, 129, 0.08)' },
  { border: '#f59e0b', bg: 'rgba(245, 158, 11, 0.08)' },
  { border: '#ef4444', bg: 'rgba(239, 68, 68, 0.08)' },
];

const geminiChartColorFallback = [
  { border: '#4285F4', bg: 'rgba(66, 133, 244, 0.08)' },
  { border: '#34A853', bg: 'rgba(52, 168, 83, 0.08)' },
  { border: '#FBBC04', bg: 'rgba(251, 188, 4, 0.08)' },
  { border: '#EA4335', bg: 'rgba(234, 67, 53, 0.08)' },
  { border: '#8AB4F8', bg: 'rgba(138, 180, 248, 0.08)' },
  { border: '#81C995', bg: 'rgba(129, 201, 149, 0.08)' },
];

// ── Renewal Categories for Cycle Overview ──

const renewalCategories = {
  anthropic: [
    { label: '5-Hour', groupBy: 'five_hour' },
    { label: 'Weekly All', groupBy: 'seven_day' },
    { label: 'Weekly Sonnet', groupBy: 'seven_day_sonnet' },
    { label: 'Extra', groupBy: 'extra_usage' }
  ],
  synthetic: [
    { label: 'Subscription', groupBy: 'subscription' },
    { label: 'Tool Calls', groupBy: 'toolcall' }
  ],
  zai: [
    { label: 'Tokens', groupBy: 'tokens' },
    { label: 'Time', groupBy: 'time' }
  ],
  copilot: [
    { label: 'Premium', groupBy: 'premium_interactions' },
    { label: 'Chat', groupBy: 'chat' },
    { label: 'Completions', groupBy: 'completions' }
  ],
  codex: [
    { label: '5-Hour', groupBy: 'five_hour' },
    { label: 'Weekly All', groupBy: 'seven_day' },
    { label: 'Review Requests', groupBy: 'code_review' }
  ],
  antigravity: [
    { label: 'Claude+GPT', groupBy: 'antigravity_claude_gpt' },
    { label: 'Gemini', groupBy: 'antigravity_gemini' }
  ],
  minimax: [
    { label: '5-Hour', groupBy: 'coding_plan' },
    { label: 'Weekly', groupBy: 'weekly_all' }
  ],
  openrouter: [
    { label: 'Credits', groupBy: 'credits' }
  ],
  moonshot: [
    { label: 'Balance', groupBy: 'balance' }
  ],
  deepseek: [
    { label: 'Balance', groupBy: 'balance' }
  ],
  grok: [
    { label: 'Credits', groupBy: 'credits' }
  ],
  gemini: [],
  cursor: [
    { label: 'Total Usage', groupBy: 'total_usage' },
    { label: 'Auto + Composer', groupBy: 'auto_usage' },
    { label: 'API Usage', groupBy: 'api_usage' },
    { label: 'Credits', groupBy: 'credits' },
    { label: 'On-Demand', groupBy: 'on_demand' }
  ],
  mistral: [ {key:'api_included',label:'Included API',groupBy:'api_included'}, {key:'vibe_included',label:'Included Vibe Code',groupBy:'vibe_included'} ],
  opencode: [
    { label: '5-Hour', groupBy: 'five_hour' },
    { label: 'Weekly', groupBy: 'weekly' },
    { label: 'Monthly', groupBy: 'monthly' }
  ],
  ollama: [
    { label: 'Session', groupBy: 'session' },
    { label: 'Weekly', groupBy: 'weekly' },
    { label: 'Monthly', groupBy: 'monthly' }
  ],
  muse: [
    { label: '5h Prompts', groupBy: 'window_5h' },
    { label: 'Weekly', groupBy: 'weekly' }
  ],
  commandcode: [
    { label: '5-Hour', groupBy: 'five_hour' },
    { label: 'Weekly', groupBy: 'weekly' },
    { label: 'Monthly', groupBy: 'monthly' }
  ],
  alibaba: [
    { label: '5-Hour', groupBy: 'five_hour' },
    { label: 'Weekly', groupBy: 'weekly' },
    { label: 'Monthly', groupBy: 'monthly' }
  ]
};

const overviewQuotaDisplayNames = {
  subscription: 'Subscription',
  toolcall: 'Tool Calls',
  tokens: 'Tokens',
  time: 'Time',
  five_hour: '5-Hour', // Default for Anthropic
  seven_day: 'Weekly All',
  code_review: 'Review Requests',
  seven_day_sonnet: 'Weekly Sonnet',
  monthly_limit: 'Monthly',
  monthly: 'Monthly',
  extra_usage: 'Extra',
  premium_interactions: 'Premium',
  chat: 'Chat',
  completions: 'Completions',
  coding_plan: 'Coding',
  antigravity_claude_gpt: 'Claude + GPT Quota',
  antigravity_gemini: 'Gemini Quota',
  antigravity_gemini_pro: 'Gemini Quota',
  antigravity_gemini_flash: 'Gemini Quota',
  credits: 'Credits',
  total_usage: 'Total Usage',
  auto_usage: 'Auto + Composer',
  api_usage: 'API Usage',
  on_demand: 'On-Demand'
};

// Provider-specific display name overrides
const providerQuotaDisplayOverrides = {
  codex: {
    five_hour: '5-Hour Limit'
  },
  minimax: {
    coding_plan: 'Coding'
  },
  gemini: {
    'pro': 'Gemini Pro',
    'flash': 'Gemini Flash',
    'flash_lite': 'Gemini Flash Lite',
  },
  ollama: {
    session: 'Session Usage',
    weekly: 'Weekly Usage',
    monthly: 'Monthly Included Usage'
  },
  muse: {
    window_5h: '5h Prompts',
    weekly: 'Weekly'
  },
  commandcode: {
    five_hour: '5-Hour Credits',
    weekly: 'Weekly Credits',
    monthly: 'Monthly Credits'
  },
  alibaba: {
    five_hour: '5-Hour',
    weekly: 'Weekly',
    monthly: 'Monthly'
  },
  moonshot: {
    available_balance: 'Available',
    voucher_balance: 'Voucher',
    cash_balance: 'Cash'
  },
  deepseek: {
    total_balance: 'Total Balance',
    granted_balance: 'Granted',
    topped_up_balance: 'Topped Up'
  }
};

// Get quota display name with provider context
function getQuotaDisplayName(quotaKey, provider) {
  // Check for provider-specific override
  if (provider && providerQuotaDisplayOverrides[provider]) {
    const override = providerQuotaDisplayOverrides[provider][quotaKey];
    if (override) return override;
  }
  if (isAnthropicPerModelWeekly(quotaKey)) return anthropicQuotaLabel(quotaKey);
  if (provider === 'minimax') {
    if (minimaxDisplayNames[quotaKey]) return minimaxDisplayNames[quotaKey];
    // A pool the map does not know is named after its first model.
    const weekly = /^wkly_(.+)$/.exec(quotaKey);
    if (weekly) return `Weekly ${minimaxDisplayNames[weekly[1]] || weekly[1]}`;
  }
  // Fall back to generic display name
  return overviewQuotaDisplayNames[quotaKey] || quotaKey;
};

// ── Anthropic Dynamic Card Rendering ──

// ── Peak/off-peak chips ──
// The schedule itself lives in peak-hours.js, shared with the menubar. These
// three providers serve the DeepSeek models the schedule applies to.

const peakProviderMeta = {
  commandcode: { provider: 'commandcode', model_note: 'Command Code DeepSeek models', pricing: 'peak $0.30 / $1.20' },
  opencode: { provider: 'opencode', model_note: 'DeepSeek V4.1 Flash / V4 Pro' },
  deepseek: { provider: 'deepseek' }
};

function peakMetaForProvider(provider) {
  return peakProviderMeta[provider] || null;
}

function peakChipHTML(provider) {
  const meta = peakMetaForProvider(provider);
  if (!meta || !window.OnWatchPeak) return '';
  return window.OnWatchPeak.peakChipMarkup(meta);
}

function renderAnthropicQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  // Build cards for each quota
  container.innerHTML = quotas.map((q, i) => {
    const icon = anthropicQuotaIcons[q.name] || '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>';
    const displayName = escapeHTML(q.displayName || anthropicQuotaLabel(q.name));
    const cardLabel = escapeHTML(q.cardLabel || 'Utilization');
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.utilization || 0);
    const utilPct = displayPct.toFixed(1);
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const safeName = escapeHTML(q.name);
    const countdownId = `countdown-anth-${safeName}`;
    const progressId = `progress-anth-${safeName}`;
    const percentId = `percent-anth-${safeName}`;
    const statusId = `status-anth-${safeName}`;
    const resetId = `reset-anth-${safeName}`;

    return `<article class="quota-card anthropic-card${q.isStale ? ' stale-card' : ''}" data-quota="${safeName}" data-provider="anthropic" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${utilPct}%</span>
        <span class="usage-fraction">${cardLabel}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${utilPct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      ${q.ageSeconds != null ? `<div class="card-freshness${q.isStale ? ' stale' : ''}">${escapeHTML(freshnessLabel(q))}</div>` : ''}
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetsAt ? ` data-reset-at="${escapeHTML(q.resetsAt)}"` : ''}>${q.resetsAt ? escapeHTML(formatResetTime(q.resetsAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  // Re-attach modal click handlers for new cards
  container.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      const providerCol = card.closest('.provider-column');
      const providerOverride = providerCol ? providerCol.dataset.provider : 'anthropic';
      openAnthropicModal(card.dataset.quota, providerOverride);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });
}

function updateAnthropicCard(quota) {
  const key = `anth-${quota.name}`;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: quota.utilization || 0,
    usage: quota.utilization || 0,
    limit: 100,
    status: quota.status || 'healthy',
    renewsAt: quota.resetsAt,
    timeUntilReset: quota.timeUntilReset,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    name: quota.name,
    displayName: quota.displayName,
    source: quota.source || '',
    ageSeconds: quota.ageSeconds || 0,
    isStale: quota.isStale || false
  };

  const progressEl = document.getElementById(`progress-anth-${quota.name}`);
  const percentEl = document.getElementById(`percent-anth-${quota.name}`);
  const statusEl = document.getElementById(`status-anth-${quota.name}`);
  const resetEl = document.getElementById(`reset-anth-${quota.name}`);
  const countdownEl = document.getElementById(`countdown-anth-${quota.name}`);

  const displayPct = quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
  const utilPct = displayPct.toFixed(1);
  const status = quota.status || 'healthy';

  if (progressEl) {
    progressEl.style.width = `${utilPct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(displayPct));
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - displayPct) > 0.2) {
      animateValue(percentEl, oldVal, displayPct, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${utilPct}%`;
    }
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, quota.resetsAt);
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

// Shared quota/settings modal open/close. Every .modal-overlay keys its
// visibility off the [hidden] attribute (style.css shows
// .modal-overlay:not([hidden])), so the attribute is the single source of truth:
// an opener that only adds a class leaves the overlay invisible. Opening moves
// focus to the close button and closing hands it back to the opener.
let detailModalReturnFocus = null;
// Auto-refresh rebuilds the card markup while a modal is open, which disconnects
// the opener; this selector finds its replacement by data-quota + data-provider.
let detailModalReturnSelector = '';

function detailModalOpenerSelector(el) {
  const quota = el.getAttribute('data-quota');
  if (quota === null) return '';
  const attr = (name, value) => `[${name}="${value.replace(/["\\]/g, '\\$&')}"]`;
  const provider = el.getAttribute('data-provider');
  return attr('data-quota', quota) + (provider === null ? ':not([data-provider])' : attr('data-provider', provider));
}

function showDetailModal(modal) {
  if (!modal) return;
  // Re-opening an open modal (the settings modal re-renders itself this way)
  // must not steal focus from the control the user is on, but a re-render that
  // removed that control leaves focus outside the dialog, so pull it back in.
  if (!modal.hidden) {
    const closeBtn = modal.querySelector('.modal-close');
    if (closeBtn && !modal.contains(document.activeElement)) closeBtn.focus();
    return;
  }
  const active = document.activeElement;
  detailModalReturnFocus = active && active !== document.body && !modal.contains(active) ? active : null;
  detailModalReturnSelector = detailModalReturnFocus ? detailModalOpenerSelector(detailModalReturnFocus) : '';
  modal.hidden = false;
  const closeBtn = modal.querySelector('.modal-close');
  if (closeBtn) closeBtn.focus();
}

function hideDetailModal(modal) {
  if (!modal || modal.hidden) return;
  modal.hidden = true;
  let returnTo = detailModalReturnFocus;
  const selector = detailModalReturnSelector;
  detailModalReturnFocus = null;
  detailModalReturnSelector = '';
  if (returnTo && !returnTo.isConnected) returnTo = selector ? document.querySelector(selector) : null;
  if (returnTo && typeof returnTo.focus === 'function') returnTo.focus();
}

// Anthropic quota detail modal
function openAnthropicModal(quotaName, providerOverride) {
  const key = `anth-${quotaName}`;
  const data = State.currentQuotas[key];
  if (!data) return;

  const modal = document.getElementById('detail-modal');
  const titleEl = document.getElementById('modal-title');
  const bodyEl = document.getElementById('modal-body');
  if (!modal || !bodyEl) return;

  const displayName = data.displayName || anthropicQuotaLabel(quotaName);
  titleEl.textContent = displayName;

  const statusCfg = statusConfig[data.status] || statusConfig.healthy;
  const timeLeft = data.timeUntilResetSeconds > 0 ? formatDuration(data.timeUntilResetSeconds) : 'N/A';
  const sourceKpi = data.source ? `
      <div class="modal-kpi">
        <div class="modal-kpi-value">${data.source === 'statusline' ? '\u{1F7E2} Live' : '\u{1F310} API'}</div>
        <div class="modal-kpi-label">Source${data.ageSeconds ? ' \u00B7 ' + freshnessLabel({source: data.source, ageSeconds: data.ageSeconds}) : ''}</div>
      </div>` : '';

  bodyEl.innerHTML = `
    <div class="modal-kpi-row">
      <div class="modal-kpi">
        <div class="modal-kpi-value">${data.percent.toFixed(1)}%</div>
        <div class="modal-kpi-label">Utilization</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value"><span class="status-badge" data-status="${data.status}"><svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>${escapeHTML(statusCfg.label)}</span></div>
        <div class="modal-kpi-label">Status</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value">${timeLeft}</div>
        <div class="modal-kpi-label">Until Reset</div>
      </div>
      ${sourceKpi}
    </div>
    <h3 class="modal-section-title">Usage History</h3>
    <div class="modal-chart-container">
      <canvas id="modal-chart"></canvas>
    </div>
    <h3 class="modal-section-title">Recent Cycles</h3>
    <div class="table-wrapper">
      <table class="data-table" id="modal-cycles-table">
        <thead><tr><th>Cycle</th><th>Duration</th><th>Peak %</th><th>Total %</th></tr></thead>
        <tbody id="modal-cycles-tbody"><tr><td colspan="4" class="empty-state">Loading...</td></tr></tbody>
      </table>
    </div>
  `;

  showDetailModal(modal);

  // Load chart and cycles for this Anthropic quota
  loadAnthropicModalChart(quotaName);
  loadAnthropicModalCycles(quotaName);
}

async function loadAnthropicModalChart(quotaName) {
  const ctx = document.getElementById('modal-chart');
  if (!ctx || typeof Chart === 'undefined') return;
  if (State.modalChart) { State.modalChart.destroy(); State.modalChart = null; }

  const range = State.currentRange || '6h';
  const rangeKey = range.toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';

  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=anthropic${anthropicAccountParam()}`);
    if (!res.ok) return;
    const data = await res.json();
    if (!Array.isArray(data) || data.length === 0) return;

    const colors = getThemeColors();
    const rawData = data.map(d => ({ x: new Date(d.capturedAt), y: d[quotaName] || 0 }));
    const processed = processDataWithGaps(rawData, range);
    const maxVal = Math.max(...data.map(d => d[quotaName] || 0), 0);
    let yMax = maxVal <= 0 ? 10 : maxVal < 5 ? 10 : Math.min(Math.max(Math.ceil((maxVal * 1.2) / 5) * 5, 10), 100);

    State.modalChart = new Chart(ctx, {
      type: 'line',
      data: {
        datasets: [(() => { const c = anthropicChartColorMap[quotaName] || { border: '#D97706', bg: 'rgba(217, 119, 6, 0.08)' }; return {
          label: anthropicQuotaLabel(quotaName),
          data: processed.data,
          borderColor: c.border,
          backgroundColor: c.bg,
          fill: true,
          tension: 0.3,
          borderWidth: 2.5,
          pointRadius: processed.pointRadii,
          pointHoverRadius: 5,
          spanGaps: true,
          segment: getSegmentStyle(processed.gapSegments, c.border)
        }; })()]
      },
      options: {
        responsive: true, maintainAspectRatio: false,
        plugins: {
          legend: { display: false },
          tooltip: { backgroundColor: colors.surfaceContainer, titleColor: colors.onSurface, bodyColor: colors.text, borderColor: colors.outline, borderWidth: 1, callbacks: { label: c => `${c.parsed.y.toFixed(1)}%` } }
        },
        scales: {
          x: { type: 'time', time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm', day: 'MMM d' } }, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' } },
          y: { grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, callback: v => v + '%' }, min: 0, max: yMax }
        }
      }
    });
  } catch (err) { /* modal chart error - non-critical */ }
}

async function loadAnthropicModalCycles(quotaName) {
  try {
    const res = await authFetch(`${API_BASE}/api/cycles?type=${quotaName}&provider=anthropic${anthropicAccountParam()}`);
    if (!res.ok) return;
    const cycles = await res.json();
    const tbody = document.getElementById('modal-cycles-tbody');
    if (!tbody) return;
    const recent = cycles.slice(0, 5);
    if (recent.length === 0) {
      tbody.innerHTML = '<tr><td colspan="4" class="empty-state">No cycles yet.</td></tr>';
      return;
    }
    tbody.innerHTML = recent.map(cycle => {
      const start = new Date(cycle.cycleStart);
      const end = cycle.cycleEnd ? new Date(cycle.cycleEnd) : new Date();
      const durationMins = Math.round((end - start) / 60000);
      const isActive = !cycle.cycleEnd;
      return `<tr>
        <td>#${cycle.id}${isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${formatDurationMins(durationMins)}</td>
        <td>${formatNumber(cycle.peakUtilization || 0)}%</td>
        <td>${formatNumber(cycle.totalDelta || 0)}%</td>
      </tr>`;
    }).join('');
  } catch (err) { /* modal cycles error - non-critical */ }
}

// ── Copilot Dynamic Card Rendering ──

function renderCopilotQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  // Build cards for each quota
  container.innerHTML = quotas.map((q, i) => {
    const icon = copilotQuotaIcons[q.name] || '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>';
    const displayName = escapeHTML(q.displayName || copilotDisplayNames[q.name] || q.name);
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.usagePercent || 0);
    const usagePct = displayPct.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Usage');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const countdownId = `countdown-copilot-${escapeHTML(q.name)}`;
    const progressId = `progress-copilot-${escapeHTML(q.name)}`;
    const percentId = `percent-copilot-${escapeHTML(q.name)}`;
    const fractionId = `fraction-copilot-${escapeHTML(q.name)}`;
    const statusId = `status-copilot-${escapeHTML(q.name)}`;
    const resetId = `reset-copilot-${escapeHTML(q.name)}`;

    // Format the usage fraction (remaining / entitlement or ∞ for unlimited)
    let fractionText = '';
    if (q.unlimited) {
      fractionText = '∞ Unlimited';
    } else {
      const used = q.entitlement - q.remaining;
      fractionText = `${formatNumber(used)} / ${formatNumber(q.entitlement)}`;
    }

    return `<article class="quota-card copilot-card" data-quota="${escapeHTML(q.name)}" data-provider="copilot" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
          ${q.unlimited ? '<span class="unlimited-badge">∞</span>' : ''}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${q.unlimited ? '0' : usagePct}%</span>
        <span class="usage-fraction" id="${fractionId}">${fractionText}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${q.unlimited ? 0 : Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${q.unlimited ? 0 : usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetDate ? ` data-reset-at="${escapeHTML(q.resetDate)}"` : ''}>${q.resetDate ? escapeHTML(formatResetTime(q.resetDate)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  // Re-attach modal click handlers for new cards
  container.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      const providerCol = card.closest('.provider-column');
      const providerOverride = providerCol ? providerCol.dataset.provider : 'copilot';
      openCopilotModal(card.dataset.quota, providerOverride);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });
}

function updateCopilotCard(quota) {
  const key = `copilot-${quota.name}`;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: quota.usagePercent || 0,
    usage: quota.entitlement - quota.remaining,
    limit: quota.entitlement,
    remaining: quota.remaining,
    unlimited: quota.unlimited,
    status: quota.status || 'healthy',
    renewsAt: quota.resetDate,
    timeUntilReset: quota.timeUntilReset,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    name: quota.name,
    displayName: quota.displayName
  };

  const progressEl = document.getElementById(`progress-copilot-${quota.name}`);
  const percentEl = document.getElementById(`percent-copilot-${quota.name}`);
  const fractionEl = document.getElementById(`fraction-copilot-${quota.name}`);
  const statusEl = document.getElementById(`status-copilot-${quota.name}`);
  const resetEl = document.getElementById(`reset-copilot-${quota.name}`);
  const countdownEl = document.getElementById(`countdown-copilot-${quota.name}`);

  const rawPct = quota.cardPercent != null ? quota.cardPercent : (quota.usagePercent || 0);
  const usagePct = quota.unlimited ? 0 : rawPct.toFixed(1);
  const status = quota.status || 'healthy';

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', quota.unlimited ? 0 : Math.round(rawPct));
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (!quota.unlimited && Math.abs(oldVal - rawPct) > 0.2) {
      animateValue(percentEl, oldVal, rawPct, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = quota.unlimited ? '0%' : `${usagePct}%`;
    }
  }
  if (fractionEl) {
    if (quota.unlimited) {
      fractionEl.textContent = '∞ Unlimited';
    } else {
      const used = quota.entitlement - quota.remaining;
      fractionEl.textContent = `${formatNumber(used)} / ${formatNumber(quota.entitlement)}`;
    }
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, quota.resetDate);
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

function minimaxCardKey(name) {
  return String(name || '').replace(/[^a-zA-Z0-9_-]/g, '-');
}

function minimaxSharedSubtitle(sharedModels) {
  if (!Array.isArray(sharedModels) || sharedModels.length === 0) return '';
  const labels = sharedModels
    .map(name => String(name || '').replace(/^MiniMax-/, ''))
    .filter(Boolean);
  return labels.length > 0 ? `Shared: ${labels.join(', ')}` : '';
}

function renderMiniMaxQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  container.innerHTML = quotas.map((q, i) => {
    const cardKey = minimaxCardKey(q.name);
    const displayName = q.displayName || minimaxDisplayNames[q.name] || q.name;
    const subtitle = minimaxSharedSubtitle(q.sharedModels);
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.usagePercent || 0);
    const usagePct = displayPct.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Usage');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const countdownId = `countdown-minimax-${cardKey}`;
    const progressId = `progress-minimax-${cardKey}`;
    const percentId = `percent-minimax-${cardKey}`;
    const fractionId = `fraction-minimax-${cardKey}`;
    const statusId = `status-minimax-${cardKey}`;
    const resetId = `reset-minimax-${cardKey}`;
    const subtitleId = `subtitle-minimax-${cardKey}`;

    const isWeekly = q.isWeekly || false;
    const weeklyBadge = isWeekly ? ' <span class="weekly-badge">Weekly</span>' : '';

    return `<article class="quota-card minimax-card${isWeekly ? ' minimax-weekly' : ''}" data-quota="${escapeHTML(q.name)}" data-provider="minimax" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/></svg>
            ${escapeHTML(displayName)}${weeklyBadge}
          </h2>
          <div class="quota-subtitle" id="${subtitleId}"${subtitle ? '' : ' hidden'}>${escapeHTML(subtitle)}</div>
        </div>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${usagePct}%</span>
        <span class="usage-fraction" id="${fractionId}">${formatNumber(q.used || 0)} / ${formatNumber(q.total || 0)}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetAt ? ` data-reset-at="${escapeHTML(q.resetAt)}"` : ''}>${q.resetAt ? escapeHTML(formatResetTime(q.resetAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');
}

function updateMiniMaxCard(quota) {
  const cardKey = minimaxCardKey(quota.name);
  const key = `minimax-${quota.name}`;
  State.currentQuotas[key] = {
    percent: quota.usagePercent || 0,
    usage: quota.used || 0,
    limit: quota.total || 0,
    status: quota.status || 'healthy',
    renewsAt: quota.resetAt,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    name: quota.name,
    displayName: quota.displayName,
    sharedModels: quota.sharedModels || []
  };

  const displayPct = quota.cardPercent != null ? quota.cardPercent : (quota.usagePercent || 0);
  const usagePct = displayPct.toFixed(1);
  const status = quota.status || 'healthy';
  const progressEl = document.getElementById(`progress-minimax-${cardKey}`);
  const percentEl = document.getElementById(`percent-minimax-${cardKey}`);
  const fractionEl = document.getElementById(`fraction-minimax-${cardKey}`);
  const statusEl = document.getElementById(`status-minimax-${cardKey}`);
  const resetEl = document.getElementById(`reset-minimax-${cardKey}`);
  const countdownEl = document.getElementById(`countdown-minimax-${cardKey}`);
  const subtitleEl = document.getElementById(`subtitle-minimax-${cardKey}`);
  const subtitle = minimaxSharedSubtitle(quota.sharedModels);

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(displayPct));
  }
  if (percentEl) percentEl.textContent = `${usagePct}%`;
  if (fractionEl) fractionEl.textContent = `${formatNumber(quota.used || 0)} / ${formatNumber(quota.total || 0)}`;
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, quota.resetAt);
  if (subtitleEl) {
    subtitleEl.textContent = subtitle;
    subtitleEl.hidden = !subtitle;
  }
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

// Copilot quota detail modal
function openCopilotModal(quotaName, providerOverride) {
  const key = `copilot-${quotaName}`;
  const data = State.currentQuotas[key];
  if (!data) return;

  const modal = document.getElementById('detail-modal');
  const titleEl = document.getElementById('modal-title');
  const bodyEl = document.getElementById('modal-body');
  if (!modal || !bodyEl) return;

  const displayName = data.displayName || copilotDisplayNames[quotaName] || quotaName;
  titleEl.textContent = displayName;

  const usagePct = data.unlimited ? 0 : (data.percent || 0).toFixed(1);
  const used = data.unlimited ? 0 : (data.limit - data.remaining);

  bodyEl.innerHTML = `
    <div class="modal-stats-grid">
      <div class="modal-stat">
        <span class="modal-stat-label">Usage</span>
        <span class="modal-stat-value">${usagePct}%</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Used / Total</span>
        <span class="modal-stat-value">${data.unlimited ? '∞' : formatNumber(used) + ' / ' + formatNumber(data.limit)}</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Status</span>
        <span class="modal-stat-value" data-status="${escapeHTML(data.status)}">${(statusConfig[data.status] || statusConfig.healthy).label}</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Resets In</span>
        <span class="modal-stat-value">${data.timeUntilResetSeconds > 0 ? formatDuration(data.timeUntilResetSeconds) : '--'}</span>
      </div>
    </div>
    <div class="modal-chart-container">
      <canvas id="modal-chart" height="200"></canvas>
    </div>
    <h4 class="modal-section-title">Recent Cycles</h4>
    <table class="modal-cycles-table">
      <thead><tr><th>Cycle</th><th>Duration</th><th>Peak Used</th><th>Total Delta</th></tr></thead>
      <tbody id="modal-cycles-tbody"><tr><td colspan="4">Loading...</td></tr></tbody>
    </table>
  `;

  showDetailModal(modal);

  loadCopilotModalChart(quotaName);
  loadCopilotModalCycles(quotaName);
}

async function loadCopilotModalChart(quotaName) {
  const range = State.currentRange || '6h';
  const rangeKey = range.toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';
  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=copilot`);
    if (!res.ok) return;
    const history = await res.json();
    if (!history || history.length === 0) return;

    // Extract data points for this quota
    const data = history.filter(h => {
      if (!h.quotas) return false;
      return h.quotas.some(q => q.name === quotaName);
    }).map(h => {
      const q = h.quotas.find(q => q.name === quotaName);
      return { capturedAt: h.capturedAt, usagePercent: q ? q.usagePercent : 0 };
    });

    if (data.length === 0) return;

    const canvas = document.getElementById('modal-chart');
    if (!canvas) return;
    const ctx = canvas.getContext('2d');

    // Clean up existing chart if any
    if (State.modalChart) {
      State.modalChart.destroy();
      State.modalChart = null;
    }

    const colors = getThemeColors();
    const rawData = data.map(d => ({ x: new Date(d.capturedAt), y: d.usagePercent }));
    const processed = processDataWithGaps(rawData, range);
    const maxVal = Math.max(...data.map(d => d.usagePercent), 10);
    const yMax = Math.min(Math.ceil(maxVal / 10) * 10 + 10, 110);

    State.modalChart = new Chart(ctx, {
      type: 'line',
      data: {
        datasets: [(() => { const c = copilotChartColorMap[quotaName] || { border: '#6e40c9', bg: 'rgba(110, 64, 201, 0.08)' }; return {
          label: copilotDisplayNames[quotaName] || quotaName,
          data: processed.data,
          borderColor: c.border,
          backgroundColor: c.bg,
          fill: true,
          tension: 0.3,
          borderWidth: 2.5,
          pointRadius: processed.pointRadii,
          pointHoverRadius: 5,
          spanGaps: true,
          segment: getSegmentStyle(processed.gapSegments, c.border)
        }; })()]
      },
      options: {
        responsive: true, maintainAspectRatio: false,
        plugins: {
          legend: { display: false },
          tooltip: { backgroundColor: colors.surfaceContainer, titleColor: colors.onSurface, bodyColor: colors.text, borderColor: colors.outline, borderWidth: 1, callbacks: { label: c => `${c.parsed.y.toFixed(1)}%` } }
        },
        scales: {
          x: { type: 'time', time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm', day: 'MMM d' } }, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' } },
          y: { grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, callback: v => v + '%' }, min: 0, max: yMax }
        }
      }
    });
  } catch (err) { /* modal chart error - non-critical */ }
}

async function loadCopilotModalCycles(quotaName) {
  try {
    const res = await authFetch(`${API_BASE}/api/cycles?type=${quotaName}&provider=copilot`);
    if (!res.ok) return;
    const cycles = await res.json();
    const tbody = document.getElementById('modal-cycles-tbody');
    if (!tbody) return;
    const recent = cycles.slice(0, 5);
    if (recent.length === 0) {
      tbody.innerHTML = '<tr><td colspan="4" class="empty-state">No cycles yet.</td></tr>';
      return;
    }
    tbody.innerHTML = recent.map(cycle => {
      const start = new Date(cycle.cycleStart);
      const end = cycle.cycleEnd ? new Date(cycle.cycleEnd) : new Date();
      const durationMins = Math.round((end - start) / 60000);
      const isActive = !cycle.cycleEnd;
      return `<tr>
        <td>#${cycle.id}${isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${formatDurationMins(durationMins)}</td>
        <td>${formatNumber(cycle.peakUsed || 0)}</td>
        <td>${formatNumber(cycle.totalDelta || 0)}</td>
      </tr>`;
    }).join('');
  } catch (err) { /* modal cycles error - non-critical */ }
}

// ── Antigravity Dynamic Card Rendering ──

// Antigravity model icons by model ID pattern
const antigravityQuotaIcons = {
  'claude': '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>',
  'gemini': '<polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>',
  'gpt': '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>',
  'default': '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>'
};

function getAntigravityIcon(modelId) {
  const lower = (modelId || '').toLowerCase();
  if (lower.includes('claude')) return antigravityQuotaIcons['claude'];
  if (lower.includes('gpt')) return antigravityQuotaIcons['gpt'];
  if (lower.includes('gemini')) return antigravityQuotaIcons['gemini'];
  return antigravityQuotaIcons['default'];
}

function getAntigravityGroupColumns(quota) {
  const labels = Array.isArray(quota.modelLabels) ? quota.modelLabels : [];
  return [
    labels[0] || '--',
    labels[1] || '--',
    labels[2] || '--'
  ];
}

function updateAntigravitySourceBadge(source) {
  const badge = document.getElementById('antigravity-source-badge');
  if (!badge) return;
  const labels = { cli: 'agy CLI', ide: 'IDE' };
  const label = labels[source];
  if (!label) {
    badge.hidden = true;
    return;
  }
  badge.textContent = `Source: ${label}`;
  badge.hidden = false;
}

function renderAntigravityQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  container.innerHTML = quotas.map((q, i) => {
    const icon = getAntigravityIcon(q.modelId);
    const displayName = escapeHTML(q.displayName || q.label || q.modelId);
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.usagePercent || 0);
    const usagePct = displayPct.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Usage');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const countdownId = `countdown-antigravity-${escapeHTML(q.modelId)}`;
    const progressId = `progress-antigravity-${escapeHTML(q.modelId)}`;
    const percentId = `percent-antigravity-${escapeHTML(q.modelId)}`;
    const fractionId = `fraction-antigravity-${escapeHTML(q.modelId)}`;
    const statusId = `status-antigravity-${escapeHTML(q.modelId)}`;
    const resetId = `reset-antigravity-${escapeHTML(q.modelId)}`;

    // Format the remaining percent (leave as-is - separate fallback computation)
    const remainingPct = (q.remainingPercent || 0).toFixed(1);
    const fractionText = q.cardPercent != null ? `${cardLabel}` : `${remainingPct}% remaining`;

    return `<article class="quota-card antigravity-card" data-quota="${escapeHTML(q.modelId)}" data-provider="antigravity" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
          ${q.isExhausted ? '<span class="exhausted-badge">Exhausted</span>' : ''}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${usagePct}%</span>
        <span class="usage-fraction" id="${fractionId}">${fractionText}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetTime ? ` data-reset-at="${escapeHTML(q.resetTime)}"` : ''}>${q.resetTime ? escapeHTML(formatResetTime(q.resetTime)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  // Re-attach modal click handlers for new cards
  container.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      const providerCol = card.closest('.provider-column');
      const providerOverride = providerCol ? providerCol.dataset.provider : 'antigravity';
      openAntigravityModal(card.dataset.quota, providerOverride);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });
}

function updateAntigravityCard(quota) {
  const key = `antigravity-${quota.modelId}`;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: quota.usagePercent || 0,
    remainingFraction: quota.remainingFraction,
    remainingPercent: quota.remainingPercent,
    isExhausted: quota.isExhausted,
    status: quota.status || 'healthy',
    resetTime: quota.resetTime,
    timeUntilReset: quota.timeUntilReset,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    modelId: quota.modelId,
    label: quota.label,
    displayName: quota.displayName
  };

  const progressEl = document.getElementById(`progress-antigravity-${quota.modelId}`);
  const percentEl = document.getElementById(`percent-antigravity-${quota.modelId}`);
  const fractionEl = document.getElementById(`fraction-antigravity-${quota.modelId}`);
  const statusEl = document.getElementById(`status-antigravity-${quota.modelId}`);
  const resetEl = document.getElementById(`reset-antigravity-${quota.modelId}`);
  const countdownEl = document.getElementById(`countdown-antigravity-${quota.modelId}`);

  const displayPct = quota.cardPercent != null ? quota.cardPercent : (quota.usagePercent || 0);
  const usagePct = displayPct.toFixed(1);
  const status = quota.status || 'healthy';

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(displayPct));
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - displayPct) > 0.2) {
      animateValue(percentEl, oldVal, displayPct, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${usagePct}%`;
    }
  }
  if (fractionEl) {
    // remainingPercent stays as-is - separate computation, not the display toggle
    const remainingPct = (quota.remainingPercent || 0).toFixed(1);
    fractionEl.textContent = quota.cardPercent != null
      ? (quota.cardLabel || 'Usage')
      : `${remainingPct}% remaining`;
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, quota.resetTime);
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

// ── Gemini Quota Cards ──

function renderGeminiQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  if (!quotas || quotas.length === 0) {
    container.innerHTML = '<p class="empty-state">No Gemini quota data available.</p>';
    return;
  }

  container.innerHTML = quotas.map((q, i) => {
    const displayName = escapeHTML(q.displayName || geminiDisplayNames[q.modelId] || q.modelId);
    const membersText = escapeHTML(q.members && q.members.length > 0 ? q.members.join(', ') : '');
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.usagePercent || 0);
    const usagePct = displayPct.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Usage');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const countdownId = `countdown-gemini-${escapeHTML(q.modelId)}`;
    const progressId = `progress-gemini-${escapeHTML(q.modelId)}`;
    const percentId = `percent-gemini-${escapeHTML(q.modelId)}`;
    const fractionId = `fraction-gemini-${escapeHTML(q.modelId)}`;
    const statusId = `status-gemini-${escapeHTML(q.modelId)}`;
    const resetId = `reset-gemini-${escapeHTML(q.modelId)}`;

    // remainingPercent is a separate computation - leave as-is
    const remainingPct = (q.remainingPercent || (q.remainingFraction != null ? q.remainingFraction * 100 : 0)).toFixed(1);
    const fractionText = q.cardPercent != null ? cardLabel : `${remainingPct}% remaining`;

    return `<article class="quota-card gemini-card" data-quota="${escapeHTML(q.modelId)}" data-provider="gemini" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="10"/><path d="M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>
          ${displayName}
          ${q.isExhausted ? '<span class="exhausted-badge">Exhausted</span>' : ''}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      ${membersText ? `<div class="family-members" style="font-size:0.75rem;opacity:0.7;margin:-4px 0 4px 0;padding:0 16px">${membersText}</div>` : ''}
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${usagePct}%</span>
        <span class="usage-fraction" id="${fractionId}">${fractionText}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetTime ? ` data-reset-at="${escapeHTML(q.resetTime)}"` : ''}>${q.resetTime ? escapeHTML(formatResetTime(q.resetTime)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  // Re-attach modal click handlers for new cards
  container.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      openGeminiModal(card.dataset.quota);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });
}

function renderCursorQuotaCards(quotas, containerId, credentialWritesPending = false) {
  const container = document.getElementById(containerId);
  if (!container) return;

  if (!Array.isArray(quotas) || quotas.length === 0) {
    container.innerHTML = '<p class="empty-state">No Cursor data available</p>';
    return;
  }

  container.innerHTML = renderProviderKPIHTML(normalizeBothQuotas('cursor', { quotas, credentialWritesPending }), 'cursor');
}

function updateGeminiCard(q) {
  const key = `gemini-${q.modelId}`;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: q.usagePercent || 0,
    remainingFraction: q.remainingFraction,
    remainingPercent: q.remainingPercent,
    isExhausted: q.isExhausted,
    status: q.status || 'healthy',
    resetTime: q.resetTime,
    timeUntilReset: q.timeUntilReset,
    timeUntilResetSeconds: q.timeUntilResetSeconds || 0,
    modelId: q.modelId,
    label: q.label,
    displayName: q.displayName
  };

  const progressEl = document.getElementById(`progress-gemini-${q.modelId}`);
  const percentEl = document.getElementById(`percent-gemini-${q.modelId}`);
  const fractionEl = document.getElementById(`fraction-gemini-${q.modelId}`);
  const statusEl = document.getElementById(`status-gemini-${q.modelId}`);
  const resetEl = document.getElementById(`reset-gemini-${q.modelId}`);
  const countdownEl = document.getElementById(`countdown-gemini-${q.modelId}`);

  const displayPct = q.cardPercent != null ? q.cardPercent : (q.usagePercent || 0);
  const usagePct = displayPct.toFixed(1);
  const status = q.status || 'healthy';

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(displayPct));
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - displayPct) > 0.2) {
      animateValue(percentEl, oldVal, displayPct, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${usagePct}%`;
    }
  }
  if (fractionEl) {
    // remainingPercent is a separate computation - leave as-is
    const remainingPct = (q.remainingPercent || (q.remainingFraction != null ? q.remainingFraction * 100 : 0)).toFixed(1);
    fractionEl.textContent = q.cardPercent != null
      ? (q.cardLabel || 'Usage')
      : `${remainingPct}% remaining`;
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, q.resetTime);
  if (countdownEl) {
    if (q.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(q.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', q.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

function openGeminiModal(modelId) {
  openAntigravityModal(modelId, 'gemini');
}

// OpenRouter quota card rendering
function renderOpenRouterCard(credits, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  const usagePct = (credits.percent || 0).toFixed(1);
  const status = getQuotaStatus(credits.percent || 0);
  const statusCfg = statusConfig[status] || statusConfig.healthy;
  const hasLimit = credits.limit != null && credits.limit > 0;
  const usageStr = '$' + (credits.usage || 0).toFixed(4);
  const limitStr = hasLimit ? '$' + credits.limit.toFixed(4) : 'Unlimited';
  const remainStr = credits.remaining != null ? '$' + credits.remaining.toFixed(4) : '--';

  container.innerHTML = `<article class="quota-card openrouter-card" data-quota="credits" data-provider="openrouter" style="animation-delay: 0ms">
    <header class="card-header">
      <div class="quota-title-block">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><line x1="12" y1="1" x2="12" y2="23"/><path d="M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6"/></svg>
          Credits
        </h2>
        ${credits.isFreeTier ? '<div class="quota-subtitle">Free Tier</div>' : ''}
      </div>
      <span class="countdown" id="countdown-openrouter-credits" style="display: none">--:--</span>
    </header>
    <div class="progress-stats">
      <span class="usage-percent" id="percent-openrouter-credits">${usagePct}%</span>
      <span class="usage-fraction" id="fraction-openrouter-credits">${usageStr} / ${limitStr}</span>
    </div>
    <div class="progress-wrapper">
      <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(credits.percent || 0)}" aria-valuemin="0" aria-valuemax="100">
        <div class="progress-fill" id="progress-openrouter-credits" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
      </div>
    </div>
    <footer class="card-footer">
      <span class="status-badge" id="status-openrouter-credits" data-status="${escapeHTML(status)}">
        <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
        ${escapeHTML(statusCfg.label)}
      </span>
      <span class="reset-time" id="reset-openrouter-credits">${hasLimit ? 'Remaining: ' + remainStr : ''}</span>
    </footer>
  </article>`;
}

function updateOpenRouterCard(credits) {
  const key = 'openrouter-credits';
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: credits.percent || 0,
    usage: credits.usage || 0,
    limit: credits.limit,
    remaining: credits.remaining,
    status: getQuotaStatus(credits.percent || 0),
    isFreeTier: credits.isFreeTier
  };

  const usagePct = (credits.percent || 0).toFixed(1);
  const status = getQuotaStatus(credits.percent || 0);
  const hasLimit = credits.limit != null && credits.limit > 0;
  const usageStr = '$' + (credits.usage || 0).toFixed(4);
  const limitStr = hasLimit ? '$' + credits.limit.toFixed(4) : 'Unlimited';
  const remainStr = credits.remaining != null ? '$' + credits.remaining.toFixed(4) : '--';

  const progressEl = document.getElementById('progress-openrouter-credits');
  const percentEl = document.getElementById('percent-openrouter-credits');
  const fractionEl = document.getElementById('fraction-openrouter-credits');
  const statusEl = document.getElementById('status-openrouter-credits');
  const resetEl = document.getElementById('reset-openrouter-credits');

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - (credits.percent || 0)) > 0.2) {
      animateValue(percentEl, oldVal, credits.percent || 0, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${usagePct}%`;
    }
  }
  if (fractionEl) fractionEl.textContent = `${usageStr} / ${limitStr}`;
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) resetEl.textContent = hasLimit ? 'Remaining: ' + remainStr : '';
}

// ── Balance providers (Moonshot, DeepSeek) ──
// These report a remaining balance with no limit, so their cards show the
// amount instead of a utilization bar.
const balanceProviderFields = {
  moonshot: [
    { key: 'available', historyKey: 'available_balance', label: 'Available', primary: true },
    { key: 'voucher', historyKey: 'voucher_balance', label: 'Voucher' },
    { key: 'cash', historyKey: 'cash_balance', label: 'Cash' }
  ],
  deepseek: [
    { key: 'total', historyKey: 'total_balance', label: 'Total Balance', primary: true },
    { key: 'granted', historyKey: 'granted_balance', label: 'Granted' },
    { key: 'toppedUp', historyKey: 'topped_up_balance', label: 'Topped Up' }
  ]
};
const balanceChartColors = [
  { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
  { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
  { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
];

function isBalanceProvider(provider) {
  return Object.prototype.hasOwnProperty.call(balanceProviderFields, provider);
}

// Moonshot does not report a currency, so its amounts are shown bare.
function formatBalanceAmount(value, currency) {
  const amount = Number(value || 0).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  if (currency === 'USD') return '$' + amount;
  if (currency === 'CNY') return '\u00A5' + amount;
  return currency ? `${amount} ${currency}` : amount;
}

function renderBalanceCards(provider, balance, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  // Before the first poll the API returns a zero placeholder with no status;
  // show that as "no data" rather than a healthy zero balance.
  if (!balance || !balance.status) {
    container.innerHTML = '<p class="empty-state">No balance data yet</p>';
    return;
  }
  State.balanceCurrency = balance.currency || '';
  const fields = balanceProviderFields[provider] || [];
  if (container.querySelectorAll('.balance-card').length !== fields.length) {
    const icon = '<line x1="12" y1="1" x2="12" y2="23"/><path d="M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6"/>';
    container.innerHTML = fields.map((field, i) => `<article class="quota-card balance-card" data-quota="${field.historyKey}" data-provider="${provider}" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
            ${escapeHTML(field.label)}
          </h2>
          ${field.primary ? peakChipHTML(provider) : ''}
        </div>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" data-balance-amount></span>
        <span class="usage-fraction" data-balance-detail></span>
      </div>
      ${field.primary ? `<footer class="card-footer">
        <span class="status-badge" data-balance-status></span>
      </footer>` : ''}
    </article>`).join('');
  }
  updateBalanceCards(provider, balance, container);
}

function updateBalanceCards(provider, balance, container) {
  const currency = balance.currency || '';
  const rate = Number(balance.rate || 0);
  const cards = container.querySelectorAll('.balance-card');
  (balanceProviderFields[provider] || []).forEach((field, i) => {
    const card = cards[i];
    if (!card) return;
    card.querySelector('[data-balance-amount]').textContent = formatBalanceAmount(balance[field.key], currency);
    card.querySelector('[data-balance-detail]').textContent = field.primary && rate > 0
      ? `Spending ${formatBalanceAmount(rate, currency)}/h`
      : '';
    const statusEl = card.querySelector('[data-balance-status]');
    if (statusEl) {
      const status = balance.status || 'healthy';
      const statusCfg = statusConfig[status] || statusConfig.healthy;
      statusEl.setAttribute('data-status', status);
      statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>${escapeHTML(statusCfg.label)}`;
    }
  });
}

function buildBalanceDatasets(provider, rows, range) {
  const fields = balanceProviderFields[provider] || [];
  const datasets = buildFixedDatasetsForRows(rows, range, fields.map((field, i) => ({
    label: field.label,
    key: field.historyKey,
    color: balanceChartColors[i % balanceChartColors.length].border,
    bg: balanceChartColors[i % balanceChartColors.length].bg
  })));
  datasets.forEach((ds, i) => { ds.hidden = State.hiddenQuotas.has(fields[i].historyKey); });
  return datasets;
}

function getQuotaStatus(percent) {
  if (percent >= 90) return 'critical';
  if (percent >= 75) return 'warning';
  return 'healthy';
}

// Antigravity quota detail modal
function openAntigravityModal(groupKey, providerOverride) {
  const provider = providerOverride === 'gemini' ? 'gemini' : 'antigravity';
  const key = `${provider}-${groupKey}`;
  const data = State.currentQuotas[key];
  if (!data) return;

  const modal = document.getElementById('detail-modal');
  const titleEl = document.getElementById('modal-title');
  const bodyEl = document.getElementById('modal-body');
  if (!modal || !bodyEl) return;

  const displayName = data.displayName || data.label || groupKey;
  titleEl.textContent = displayName;

  const usagePct = (data.percent || 0).toFixed(1);
  const remainingPct = (data.remainingPercent || 0).toFixed(1);

  bodyEl.innerHTML = `
    <div class="modal-stats-grid">
      <div class="modal-stat">
        <span class="modal-stat-label">Usage</span>
        <span class="modal-stat-value">${usagePct}%</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Remaining</span>
        <span class="modal-stat-value">${remainingPct}%</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Status</span>
        <span class="modal-stat-value" data-status="${escapeHTML(data.status)}">${(statusConfig[data.status] || statusConfig.healthy).label}</span>
      </div>
      <div class="modal-stat">
        <span class="modal-stat-label">Resets In</span>
        <span class="modal-stat-value">${data.timeUntilResetSeconds > 0 ? formatDuration(data.timeUntilResetSeconds) : '--'}</span>
      </div>
    </div>
    <div class="modal-chart-container">
      <canvas id="modal-chart" height="200"></canvas>
    </div>
    <h4 class="modal-section-title">Recent Cycles</h4>
    <table class="modal-cycles-table">
      <thead><tr><th>Cycle</th><th>Duration</th><th>Peak Used</th><th>Total Delta</th></tr></thead>
      <tbody id="modal-cycles-tbody"><tr><td colspan="4">Loading...</td></tr></tbody>
    </table>
  `;

  showDetailModal(modal);

  if (provider === 'gemini') {
    loadGeminiModalChart(groupKey);
  } else {
    loadAntigravityModalChart(groupKey);
  }
  loadAntigravityModalCycles(groupKey, provider);
}

async function loadAntigravityModalChart(groupKey) {
  const range = State.currentRange || '6h';
  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=antigravity`);
    if (!res.ok) return;
    const data = await res.json();

    const ctx = document.getElementById('modal-chart')?.getContext('2d');
    if (!ctx || !data.datasets) return;

    // Filter to the selected logical quota group dataset
    const modelDataset = data.datasets.find(ds => ds.modelId === groupKey);
    if (!modelDataset) return;

    const labels = data.labels || [];
    const rawData = (modelDataset.data || []).map((y, i) => ({ x: new Date(labels[i]), y }));
    renderPercentModalChart(ctx, modelDataset.label || groupKey, rawData, range);
  } catch (err) { /* modal chart error - non-critical */ }
}

// renderPercentModalChart draws a single 0-100% usage line into the detail
// modal. rawData is [{x: Date, y: percent}].
function renderPercentModalChart(ctx, label, rawData, range) {
  const rangeKey = range.toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';
  const colors = getThemeColors();
  if (State.modalChart) State.modalChart.destroy();
  const processed = processDataWithGaps(rawData, range);
  const borderColor = '#6e40c9';

  State.modalChart = new Chart(ctx, {
    type: 'line',
    data: {
      datasets: [{
        label,
        data: processed.data,
        borderColor: borderColor,
        backgroundColor: 'rgba(110, 64, 201, 0.1)',
        tension: 0.3,
        borderWidth: 2.5,
        pointRadius: processed.pointRadii,
        pointHoverRadius: 5,
        fill: true,
        spanGaps: true,
        segment: getSegmentStyle(processed.gapSegments, borderColor)
      }]
    },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      plugins: { legend: { display: false } },
      scales: {
        x: { type: 'time', time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm', day: 'MMM d' } }, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' }, title: { display: true, text: 'Time', color: colors.text } },
        y: { beginAtZero: true, max: 100, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text }, title: { display: true, text: 'Usage %', color: colors.text } }
      }
    }
  });
}

// Gemini history is an array of {capturedAt, <familyId>: usagePercent}.
async function loadGeminiModalChart(familyId) {
  const range = State.currentRange || '6h';
  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=gemini`);
    if (!res.ok) return;
    const rows = await res.json();
    const ctx = document.getElementById('modal-chart')?.getContext('2d');
    if (!ctx || !Array.isArray(rows)) return;
    const rawData = rows
      .filter(row => typeof row[familyId] === 'number')
      .map(row => ({ x: new Date(row.capturedAt), y: row[familyId] }));
    if (rawData.length === 0) return;
    renderPercentModalChart(ctx, geminiDisplayNames[familyId] || familyId, rawData, range);
  } catch (err) { /* modal chart error - non-critical */ }
}

async function loadAntigravityModalCycles(groupKey, provider = 'antigravity') {
  try {
    const res = await authFetch(`${API_BASE}/api/cycle-overview?groupBy=${encodeURIComponent(groupKey)}&provider=${provider}`);
    if (!res.ok) return;
    const data = await res.json();
    const tbody = document.getElementById('modal-cycles-tbody');
    if (!tbody || !data.cycles) return;

    if (data.cycles.length === 0) {
      tbody.innerHTML = '<tr><td colspan="4" class="empty-state">No cycles recorded yet</td></tr>';
      return;
    }

    tbody.innerHTML = data.cycles.slice(0, 5).map((cycle, i) => {
      const start = cycle.cycleStart ? new Date(cycle.cycleStart) : null;
      const end = cycle.cycleEnd ? new Date(cycle.cycleEnd) : null;
      const durationMins = start
        ? Math.max(0, Math.round(((end || new Date()) - start) / 60000))
        : 0;
      const primary = (cycle.crossQuotas || []).find(cq => cq.name === groupKey);
      const peak = primary ? primary.percent : 0;
      return `<tr>
        <td>#${data.cycles.length - i}</td>
        <td>${formatDurationMins(durationMins)}</td>
        <td>${formatNumber(peak)}%</td>
        <td>${formatNumber(cycle.totalDelta || 0)}%</td>
      </tr>`;
    }).join('');
  } catch (err) { /* modal cycles error - non-critical */ }
}

// ── Codex Dynamic Card Rendering ──

// codexAutoStartBadge returns a small pill for a Codex quota card when the
// auto quota-starter (Beta) is enabled for that window. five_hour -> auto_start_5h,
// seven_day -> auto_start_7d. Returns '' otherwise.
function codexAutoStartBadge(quotaName) {
  const ps = (State.providerSettings && State.providerSettings.codex) || {};
  const env = (State.providerEnvDefaults && State.providerEnvDefaults.codex) || {};
  const key = quotaName === 'five_hour' ? 'auto_start_5h'
    : (quotaName === 'seven_day' ? 'auto_start_7d' : null);
  // A window with nothing saved follows .env, as the daemon does.
  const value = key && ps[key] ? ps[key] : (key ? env[key] : '');
  if (value !== 'on') return '';
  return `<span class="auto-start-badge" title="Auto-start is on (Beta): when this window resets, onWatch sends a tiny Codex request to start the window automatically.">
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/></svg>
    Auto-start
  </span>`;
}

// syncCodexAutoStartBadges adds/removes the Auto-start badge on already-rendered
// Codex cards to match the current toggle state, without a full re-render. Called
// after saving provider settings so the badge updates immediately. Covers both
// the per-account `.quota-card.codex-card` and the multi-account overview's
// `.account-overview-quota` rows.
function syncCodexAutoStartBadges() {
  document.querySelectorAll('.quota-card.codex-card').forEach(card => {
    const title = card.querySelector('.quota-title');
    if (!title) return;
    const existing = title.querySelector('.auto-start-badge');
    const html = codexAutoStartBadge(card.dataset.quota);
    if (html && !existing) {
      title.insertAdjacentHTML('beforeend', html);
    } else if (!html && existing) {
      existing.remove();
    }
  });
  document.querySelectorAll('.account-overview-quota[data-quota]').forEach(row => {
    const label = row.querySelector('.aoq-label');
    if (!label) return;
    const existing = label.querySelector('.auto-start-badge');
    const html = codexAutoStartBadge(row.dataset.quota);
    if (html && !existing) {
      label.insertAdjacentHTML('beforeend', html);
    } else if (!html && existing) {
      existing.remove();
    }
  });
}

// Banked reset credits (issue #152): a compact "1 reset" chip in the first
// card header, styled like the peak chip and sharing its floating tooltip.
// The count is available_count, the number the Codex CLI shows. The payload's
// applicable count is narrower (usable right now) and reads 0 while a reset is
// banked, so it is not used for the label. Zero or unknown shows nothing.
function codexResetCreditsCount(rc) {
  if (!rc || typeof rc.available_count !== 'number' || !isFinite(rc.available_count)) return 0;
  return Math.max(0, Math.floor(rc.available_count));
}

function codexResetCreditsTipText(count, nextExpiresAt, expiryUnknown) {
  let tip = count === 1 ? '1 banked reset' : `${count} banked resets`;
  const ms = nextExpiresAt ? new Date(nextExpiresAt).getTime() - Date.now() : NaN;
  if (isFinite(ms)) {
    tip += ms <= 0 ? ' - next expires now' : ` - next expires in ${formatDuration(Math.floor(ms / 1000))}`;
  } else if (expiryUnknown) {
    tip += ' - expiry unknown';
  }
  return tip;
}

function codexResetCreditsTooltip(rc, count) {
  const unknown = Array.isArray(rc.credits) && rc.credits.some(c => c.expiry_unknown);
  return codexResetCreditsTipText(count, rc.next_expires_at, unknown);
}

// The chip re-renders only when its count changes, so the 30s ticker keeps
// the expiry countdown in its tooltip current.
function refreshResetChipTips(root) {
  (root || document).querySelectorAll('.reset-chip-wrap[data-reset-count]').forEach(el => {
    const count = parseInt(el.dataset.resetCount, 10) || 0;
    if (count <= 0) return;
    const tip = codexResetCreditsTipText(count, el.dataset.resetExpires || '', el.dataset.resetUnknown === '1');
    el.setAttribute('data-peak-tip', tip);
    const label = count === 1 ? '1 reset' : `${count} resets`;
    el.setAttribute('aria-label', `${label}. ${tip}`);
  });
}

function codexResetCreditsHTML(rc) {
  const count = codexResetCreditsCount(rc);
  if (count <= 0) return '';
  const label = count === 1 ? '1 reset' : `${count} resets`;
  const tip = codexResetCreditsTooltip(rc, count);
  const unknown = Array.isArray(rc.credits) && rc.credits.some(c => c.expiry_unknown);
  return `<span class="peak-chip-wrap reset-chip-wrap" data-peak-tip="${escapeHTML(tip)}" data-reset-count="${count}" data-reset-expires="${escapeHTML(rc.next_expires_at || '')}" data-reset-unknown="${unknown ? '1' : ''}" tabindex="0" role="img" aria-label="${escapeHTML(label + '. ' + tip)}">`
    + `<span class="peak-chip reset-chip">${escapeHTML(label)}</span>`
    + '</span>';
}

// The chip identity used to decide whether a re-render is needed: only the
// count, so the live expiry tooltip never forces a re-render on every poll.
function codexResetCreditsKeyFromData(rc) {
  return String(codexResetCreditsCount(rc));
}

function codexResetCreditsKey(container) {
  if (!container) return '0';
  const chip = container.querySelector('.reset-chip-wrap');
  return chip ? String(parseInt(chip.dataset.resetCount, 10) || 0) : '0';
}

function renderCodexQuotaCards(quotas, containerId, planType, usageSourceNote, pause) {
  const container = document.getElementById(containerId);
  if (!container) return;
  const visibleQuotas = filterCodexQuotasForPlan(quotas, planType);
  const resetsHTML = codexResetCreditsHTML(pause && pause.resetCredits);
  const sourceNoteHTML = codexPauseNoticeHTML(pause) + codexUsageSourceNoteHTML(usageSourceNote);
  if (visibleQuotas.length === 0) {
    container.innerHTML = `${sourceNoteHTML}<p class="empty-state">No Codex quota data available yet.</p>`;
    return;
  }

  container.innerHTML = sourceNoteHTML + visibleQuotas.map((q, i) => {
    const icon = anthropicQuotaIcons[q.name] || '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>';
    const displayName = escapeHTML(q.displayName || codexDisplayNames[q.name] || q.name);
    const cardPercent = q.cardPercent != null ? q.cardPercent : (q.utilization || 0);
    const utilPct = cardPercent.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Utilization');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const countdownId = `countdown-codex-${escapeHTML(q.name)}`;
    const progressId = `progress-codex-${escapeHTML(q.name)}`;
    const percentId = `percent-codex-${escapeHTML(q.name)}`;
    const statusId = `status-codex-${escapeHTML(q.name)}`;
    const resetId = `reset-codex-${escapeHTML(q.name)}`;

    return `<article class="quota-card codex-card${q.isStale ? ' stale-card' : ''}" data-quota="${escapeHTML(q.name)}" data-provider="codex" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
          ${codexAutoStartBadge(q.name)}
          ${i === 0 ? resetsHTML : ''}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${utilPct}%</span>
        <span class="usage-fraction">${cardLabel}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(cardPercent)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${utilPct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      ${q.ageSeconds != null ? `<div class="card-freshness${q.isStale ? ' stale' : ''}">${escapeHTML(freshnessLabel(q))}</div>` : ''}
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetsAt ? ` data-reset-at="${escapeHTML(q.resetsAt)}"` : ''}>${q.resetsAt ? escapeHTML(formatResetTime(q.resetsAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  container.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      const providerCol = card.closest('.provider-column');
      const providerOverride = providerCol ? providerCol.dataset.provider : 'codex';
      openCodexModal(card.dataset.quota, providerOverride);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });
}

function formatCodexPlan(planType, planLabel) {
  if (typeof planLabel === 'string' && planLabel.trim()) return planLabel.trim();
  const normalized = normalizeCodexPlanType(planType);
  if (!normalized) return 'Unknown Plan';
  return toTitleCase(normalized);
}

function codexUsageSourceNoteHTML(note) {
  if (!note) return '';
  return `<p class="codex-usage-source-note" role="note">${escapeHTML(note)}</p>`;
}

// A paused Codex account needs re-authentication: its last snapshot is stale,
// so flag it instead of rendering the old numbers as live data. Minimal UI: a
// status dot whose tooltip carries the reason, no inline text (issue #147).
function codexPauseNoticeHTML(payload) {
  if (!payload || !payload.paused) return '';
  const reason = payload.pausedReason || 'Polling is paused. Re-authenticate via the Codex CLI to resume.';
  return `<span class="codex-paused-dot" role="img" aria-label="${escapeHTML(reason)}" title="${escapeHTML(reason)}"></span>`;
}

// Render Codex cards for a specific account (used in "both" view with multiple accounts)
function renderCodexQuotaCardsForAccount(quotas, container, accountName, planType, accountId, usageSourceNote, planLabel, pause) {
  const visibleQuotas = filterCodexQuotasForPlan(quotas, planType);
  const safeAccountId = String(accountId || accountName || 'default').replace(/[^a-zA-Z0-9_-]/g, '-');

  const header = document.createElement('div');
  header.className = 'codex-account-header';
  header.innerHTML = `
    <span class="codex-account-name">${escapeHTML(accountName)}</span>
    <span class="codex-account-meta">
      ${codexResetCreditsHTML(pause && pause.resetCredits)}
      <span class="codex-account-plan">${escapeHTML(formatCodexPlan(planType, planLabel))}</span>
    </span>
  `;
  container.appendChild(header);
  container.insertAdjacentHTML('beforeend', codexPauseNoticeHTML(pause));
  container.insertAdjacentHTML('beforeend', codexUsageSourceNoteHTML(usageSourceNote));

  if (visibleQuotas.length === 0) {
    const empty = document.createElement('p');
    empty.className = 'empty-state';
    empty.textContent = 'No Codex quota data available for this account yet.';
    container.appendChild(empty);
    return;
  }

  const cardsDiv = document.createElement('div');
  cardsDiv.className = 'codex-account-cards';
  cardsDiv.innerHTML = visibleQuotas.map((q, i) => {
    const icon = anthropicQuotaIcons[q.name] || '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>';
    const displayName = escapeHTML(q.displayName || codexDisplayNames[q.name] || q.name);
    const cardPercent = q.cardPercent != null ? q.cardPercent : (q.utilization || 0);
    const utilPct = cardPercent.toFixed(1);
    const cardLabel = escapeHTML(q.cardLabel || 'Utilization');
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const cardKey = `codex-${safeAccountId}-${escapeHTML(q.name)}`;

    return `<article class="quota-card codex-card${q.isStale ? ' stale-card' : ''}" id="card-${cardKey}" data-quota="${escapeHTML(q.name)}" data-provider="codex" data-account-id="${escapeHTML(accountId)}" aria-label="${escapeHTML(accountName)} ${displayName}" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
          ${codexAutoStartBadge(q.name)}
        </h2>
        <span class="countdown" id="countdown-${cardKey}">${q.timeUntilResetSeconds > 0 ? formatDuration(q.timeUntilResetSeconds) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-${cardKey}">${utilPct}%</span>
        <span class="usage-fraction">${cardLabel}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(cardPercent)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-${cardKey}" style="width: ${utilPct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      ${q.ageSeconds != null ? `<div class="card-freshness${q.isStale ? ' stale' : ''}">${escapeHTML(freshnessLabel(q))}</div>` : ''}
      <footer class="card-footer">
        <span class="status-badge" id="status-${cardKey}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-${cardKey}"${q.resetsAt ? ` data-reset-at="${escapeHTML(q.resetsAt)}"` : ''}>${q.resetsAt ? escapeHTML(formatResetTime(q.resetsAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');

  container.appendChild(cardsDiv);
}

function renderCodexAccountSections(accounts) {
  const container = document.getElementById('codex-accounts-container-both');
  if (!container) return;

  container.innerHTML = '';
  if (!Array.isArray(accounts) || accounts.length === 0) {
    container.innerHTML = '<p class="empty-state">No Codex account usage found yet.</p>';
    return;
  }

  accounts.forEach((account) => {
    const accountId = account.accountId || account.id || 1;
    const accountName = account.accountName || account.name || `Account ${accountId}`;
    const section = document.createElement('section');
    section.className = 'codex-account-section';
    section.dataset.accountId = String(accountId);
    renderCodexQuotaCardsForAccount(account.quotas || [], section, accountName, account.planType, accountId, account.usageSourceNote, account.planLabel, account);
    container.appendChild(section);
  });
}

function updateCodexCard(quota) {
  const key = `codex-${quota.name}`;
  const prev = State.currentQuotas[key];
  const cardPercent = quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
  const cardLabel = quota.cardLabel || 'Utilization';
  State.currentQuotas[key] = {
    percent: cardPercent,
    usage: quota.utilization || 0,
    limit: 100,
    headroom: quota.headroom || Math.max(0, 100 - (quota.utilization || 0)),
    currentRate: quota.currentRate || 0,
    projectedUtil: quota.projectedUtil || 0,
    status: quota.status || 'healthy',
    renewsAt: quota.resetsAt,
    timeUntilReset: quota.timeUntilReset,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    cardLabel,
    name: quota.name,
    displayName: quota.displayName,
    ageSeconds: quota.ageSeconds || 0,
    isStale: quota.isStale || false
  };

  const progressEl = document.getElementById(`progress-codex-${quota.name}`);
  const percentEl = document.getElementById(`percent-codex-${quota.name}`);
  const statusEl = document.getElementById(`status-codex-${quota.name}`);
  const resetEl = document.getElementById(`reset-codex-${quota.name}`);
  const countdownEl = document.getElementById(`countdown-codex-${quota.name}`);

  const utilPct = cardPercent.toFixed(1);
  const status = quota.status || 'healthy';

  if (progressEl) {
    progressEl.style.width = `${utilPct}%`;
    progressEl.setAttribute('data-status', status);
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - cardPercent) > 0.2) {
      animateValue(percentEl, oldVal, cardPercent, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${utilPct}%`;
    }
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) setResetTimeElement(resetEl, quota.resetsAt);
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

function openCodexModal(quotaName, providerOverride) {
  const key = `codex-${quotaName}`;
  const data = State.currentQuotas[key];
  if (!data) return;

  const modal = document.getElementById('detail-modal');
  const titleEl = document.getElementById('modal-title');
  const bodyEl = document.getElementById('modal-body');
  if (!modal || !bodyEl) return;

  const displayName = data.displayName || codexDisplayNames[quotaName] || quotaName;
  titleEl.textContent = displayName;

  const statusCfg = statusConfig[data.status] || statusConfig.healthy;
  const timeLeft = data.timeUntilResetSeconds > 0 ? formatDuration(data.timeUntilResetSeconds) : 'N/A';
  const modalLabel = data.cardLabel || 'Utilization';

  bodyEl.innerHTML = `
    <div class="modal-kpi-row">
      <div class="modal-kpi">
        <div class="modal-kpi-value">${data.percent.toFixed(1)}%</div>
        <div class="modal-kpi-label">${modalLabel}</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value"><span class="status-badge" data-status="${data.status}"><svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>${escapeHTML(statusCfg.label)}</span></div>
        <div class="modal-kpi-label">Status</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value">${timeLeft}</div>
        <div class="modal-kpi-label">Until Reset</div>
      </div>
    </div>
    <h3 class="modal-section-title">Usage History</h3>
    <div class="modal-chart-container">
      <canvas id="modal-chart"></canvas>
    </div>
    <h3 class="modal-section-title">Recent Cycles</h3>
    <div class="table-wrapper">
      <table class="data-table" id="modal-cycles-table">
        <thead><tr><th>Cycle</th><th>Duration</th><th>Peak %</th><th>Total %</th></tr></thead>
        <tbody id="modal-cycles-tbody"><tr><td colspan="4" class="empty-state">Loading...</td></tr></tbody>
      </table>
    </div>
  `;

  showDetailModal(modal);

  loadCodexModalChart(quotaName);
  loadCodexModalCycles(quotaName);
}

async function loadCodexModalChart(quotaName) {
  const ctx = document.getElementById('modal-chart');
  if (!ctx || typeof Chart === 'undefined') return;
  if (State.modalChart) { State.modalChart.destroy(); State.modalChart = null; }

  const range = State.currentRange || '6h';
  const rangeKey = range.toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';

  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=codex${codexAccountParam()}`);
    if (!res.ok) return;
    const data = await res.json();
    if (!Array.isArray(data) || data.length === 0) return;

    const colors = getThemeColors();
    const rawData = data.map(d => ({ x: new Date(d.capturedAt), y: d[quotaName] || 0 }));
    const processed = processDataWithGaps(rawData, range);
    const maxVal = Math.max(...data.map(d => d[quotaName] || 0), 0);
    const yMax = maxVal <= 0 ? 10 : maxVal < 5 ? 10 : Math.min(Math.max(Math.ceil((maxVal * 1.2) / 5) * 5, 10), 100);

    State.modalChart = new Chart(ctx, {
      type: 'line',
      data: {
        datasets: [(() => { const c = codexChartColorMap[quotaName] || { border: '#0EA5E9', bg: 'rgba(14, 165, 233, 0.08)' }; return {
          label: codexDisplayNames[quotaName] || quotaName,
          data: processed.data,
          borderColor: c.border,
          backgroundColor: c.bg,
          fill: true,
          tension: 0.3,
          borderWidth: 2.5,
          pointRadius: processed.pointRadii,
          pointHoverRadius: 5,
          spanGaps: true,
          segment: getSegmentStyle(processed.gapSegments, c.border)
        }; })()]
      },
      options: {
        responsive: true, maintainAspectRatio: false,
        plugins: {
          legend: { display: false },
          tooltip: { backgroundColor: colors.surfaceContainer, titleColor: colors.onSurface, bodyColor: colors.text, borderColor: colors.outline, borderWidth: 1, callbacks: { label: c => `${c.parsed.y.toFixed(1)}%` } }
        },
        scales: {
          x: { type: 'time', time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm', day: 'MMM d' } }, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' } },
          y: { grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, callback: v => v + '%' }, min: 0, max: yMax }
        }
      }
    });
  } catch (err) { /* modal chart error - non-critical */ }
}

async function loadCodexModalCycles(quotaName) {
  try {
    const res = await authFetch(`${API_BASE}/api/cycles?type=${quotaName}&provider=codex${codexAccountParam()}`);
    if (!res.ok) return;
    const cycles = await res.json();
    const tbody = document.getElementById('modal-cycles-tbody');
    if (!tbody) return;
    const recent = cycles.slice(0, 5);
    if (recent.length === 0) {
      tbody.innerHTML = '<tr><td colspan="4" class="empty-state">No cycles yet.</td></tr>';
      return;
    }
    tbody.innerHTML = recent.map(cycle => {
      const start = new Date(cycle.cycleStart);
      const end = cycle.cycleEnd ? new Date(cycle.cycleEnd) : new Date();
      const durationMins = Math.round((end - start) / 60000);
      const isActive = !cycle.cycleEnd;
      return `<tr>
        <td>#${cycle.id}${isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${formatDurationMins(durationMins)}</td>
        <td>${formatNumber(cycle.peakUtilization || 0)}%</td>
        <td>${formatNumber(cycle.totalDelta || 0)}%</td>
      </tr>`;
    }).join('');
  } catch (err) { /* modal cycles error - non-critical */ }
}

// ── Utilities ──

function formatDuration(seconds) {
  if (seconds < 0) return 'Resetting...';
  const totalHours = Math.floor(seconds / 3600);
  const d = Math.floor(totalHours / 24);
  const h = totalHours % 24;
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  if (d > 0 && h > 0) return `${d}d ${h}h`;
  if (d > 0) return `${d}d ${m}m`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return '< 1m';
}

function formatDurationMins(durationMins) {
  const days = Math.floor(durationMins / 1440);
  const hours = Math.floor((durationMins % 1440) / 60);
  const mins = durationMins % 60;
  if (days > 0 && hours > 0) return `${days}d ${hours}h`;
  if (days > 0) return `${days}d ${mins}m`;
  return `${hours}h ${mins}m`;
}

function formatNumber(num) {
  return num.toLocaleString('en-US', { maximumFractionDigits: 1 });
}

function formatCurrencyUSD(num) {
  return new Intl.NumberFormat('en-US', {
    style: 'currency',
    currency: 'USD',
    minimumFractionDigits: num < 1 ? 4 : 2,
    maximumFractionDigits: num < 1 ? 4 : 2
  }).format(num || 0);
}

function parseDateValue(value) {
  const d = value instanceof Date ? value : new Date(value);
  return Number.isNaN(d.getTime()) ? null : d;
}

function formatDateTime(isoString) {
  const d = parseDateValue(isoString);
  if (!d) return '--';
  const opts = { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };
  if (typeof getEffectiveTimezone === 'function') {
    opts.timeZone = getEffectiveTimezone();
  }
  return d.toLocaleString('en-US', opts);
}

// Compact UTC offset for header/clock labels, e.g. "UTC+8" / "UTC-05:00".
// Prefer shortOffset over IANA ids (Asia/Shanghai) which are too long for the header.
function formatTimezoneOffsetLabel(tz, date = new Date()) {
  if (!tz) return '';
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: tz,
      timeZoneName: 'shortOffset',
    }).formatToParts(date);
    const name = parts.find((p) => p.type === 'timeZoneName')?.value || '';
    // GMT / GMT+8 / GMT-5 → UTC / UTC+8 / UTC-5
    if (name) return name.replace(/^GMT/i, 'UTC');
  } catch (e) { /* fall through */ }
  try {
    return tzAbbr(tz);
  } catch (e) {
    return tz.split('/').pop() || '';
  }
}

function formatClockTime(value) {
  const d = parseDateValue(value);
  if (!d) return '--';
  const tz = typeof getEffectiveTimezone === 'function' ? getEffectiveTimezone() : undefined;
  const opts = { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false };
  if (tz) opts.timeZone = tz;
  const time = d.toLocaleTimeString('en-US', opts);
  const offset = tz ? formatTimezoneOffsetLabel(tz, d) : '';
  return offset ? `${time} ${offset}` : time;
}

function zonedDateKey(date, tz) {
  try {
    return new Intl.DateTimeFormat('en-CA', {
      timeZone: tz,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit'
    }).format(date);
  } catch (e) {
    return date.toISOString().slice(0, 10);
  }
}

function formatResetTime(isoString) {
  const d = parseDateValue(isoString);
  if (!d) return '';
  const tz = typeof getEffectiveTimezone === 'function' ? getEffectiveTimezone() : undefined;
  const timeOpts = { hour: '2-digit', minute: '2-digit', hour12: false };
  const dateOpts = { month: 'short', day: 'numeric' };
  if (tz) {
    timeOpts.timeZone = tz;
    dateOpts.timeZone = tz;
  }

  const resetDay = zonedDateKey(d, tz);
  const today = zonedDateKey(new Date(), tz);
  const localTime = d.toLocaleTimeString('en-US', timeOpts);
  const localDate = resetDay === today ? '' : `${d.toLocaleDateString('en-US', dateOpts)}, `;
  const offset = tz ? formatTimezoneOffsetLabel(tz, d) : '';
  return `Reset at ${localDate}${localTime}${offset ? ' ' + offset : ''}`;
}

function setResetTimeElement(el, isoString) {
  if (!el) return;
  if (isoString) {
    el.dataset.resetAt = isoString;
    el.textContent = formatResetTime(isoString);
    el.style.display = '';
  } else {
    delete el.dataset.resetAt;
    el.textContent = '';
  }
}

function setLastUpdated(value = new Date()) {
  const lastUpdated = document.getElementById('last-updated');
  if (!lastUpdated) return;
  const d = parseDateValue(value) || new Date();
  lastUpdated.dataset.lastUpdatedAt = d.toISOString();
  // Compact header label: "Updated 04:59:43 UTC+8" (full IANA zone in tooltip).
  const clock = formatClockTime(d);
  lastUpdated.textContent = `Updated ${clock}`;
  const tz = typeof getEffectiveTimezone === 'function' ? getEffectiveTimezone() : '';
  lastUpdated.title = tz
    ? `Last updated at ${clock} (${tz})`
    : `Last updated at ${clock}`;
}

function refreshTimezoneSensitiveText() {
  updateBadgeText();
  document.querySelectorAll('.reset-time[data-reset-at]').forEach(el => {
    setResetTimeElement(el, el.dataset.resetAt);
  });
  const lastUpdated = document.getElementById('last-updated');
  if (lastUpdated?.dataset.lastUpdatedAt) {
    setLastUpdated(lastUpdated.dataset.lastUpdatedAt);
  }
}

function formatChartXAxisLabel(isoOrLabel, range) {
  if (!isoOrLabel) return '';

  const d = new Date(isoOrLabel);
  if (Number.isNaN(d.getTime())) {
    return isoOrLabel;
  }

  const tz = typeof getEffectiveTimezone === 'function' ? getEffectiveTimezone() : undefined;
  const rangeKey = (range || '').toLowerCase();
  const showDate = ['24h', '7d', '30d', '3d', '15d'].includes(rangeKey);

  const opts = showDate
    ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }
    : { hour: '2-digit', minute: '2-digit' };

  if (tz) opts.timeZone = tz;
  return d.toLocaleString('en-US', opts);
}


function getThemeColors() {
  const style = getComputedStyle(document.documentElement);
  const isDark = document.documentElement.getAttribute('data-theme') !== 'light';
  return {
    grid: style.getPropertyValue('--border-light').trim() || (isDark ? '#212121' : '#E8ECF1'),
    text: style.getPropertyValue('--text-muted').trim() || (isDark ? '#8891A0' : '#6B7280'),
    outline: style.getPropertyValue('--border-default').trim(),
    surfaceContainer: style.getPropertyValue('--surface-card').trim(),
    onSurface: style.getPropertyValue('--text-primary').trim(),
    isDark
  };
}

// ── Timezone Badge & Selector ──

// Active timezone (empty = browser default)
let activeTimezone = '';

// Legacy → canonical timezone aliases
const TZ_ALIASES = {
  'Asia/Calcutta': 'Asia/Kolkata',
  'US/Eastern': 'America/New_York',
  'US/Central': 'America/Chicago',
  'US/Mountain': 'America/Denver',
  'US/Pacific': 'America/Los_Angeles',
};

function normalizeTz(tz) {
  if (!tz) return '';
  return TZ_ALIASES[tz] || tz;
}

function getBrowserTimezone() {
  try {
    return normalizeTz(Intl.DateTimeFormat().resolvedOptions().timeZone) || 'UTC';
  } catch (e) {
    return 'UTC';
  }
}

// Curated timezone list sorted by UTC offset (descending: east → west).
// India (Asia/Kolkata) is always present.
const TZ_LIST = (() => {
  const base = [
    { tz: 'Pacific/Auckland', label: 'Auckland' },
    { tz: 'Australia/Sydney', label: 'Sydney' },
    { tz: 'Asia/Tokyo', label: 'Tokyo' },
    { tz: 'Asia/Shanghai', label: 'Shanghai' },
    { tz: 'Asia/Singapore', label: 'Singapore' },
    { tz: 'Asia/Kolkata', label: 'India' },
    { tz: 'Asia/Dubai', label: 'Dubai' },
    { tz: 'Europe/Moscow', label: 'Moscow' },
    { tz: 'Europe/Istanbul', label: 'Istanbul' },
    { tz: 'Europe/Berlin', label: 'Berlin' },
    { tz: 'Europe/Paris', label: 'Paris' },
    { tz: 'Europe/London', label: 'London' },
    { tz: 'UTC', label: 'UTC' },
    { tz: 'America/Sao_Paulo', label: 'Sao Paulo' },
    { tz: 'America/New_York', label: 'New York' },
    { tz: 'America/Chicago', label: 'Chicago' },
    { tz: 'America/Denver', label: 'Denver' },
    { tz: 'America/Los_Angeles', label: 'Los Angeles' },
    { tz: 'Pacific/Honolulu', label: 'Honolulu' },
  ];
  // Insert user's browser timezone if not already in list (after normalization)
  const browserTz = getBrowserTimezone();
  if (!base.some(e => e.tz === browserTz)) {
    const label = browserTz.split('/').pop().replace(/_/g, ' ');
    const off = tzOffsetMin(browserTz);
    let inserted = false;
    for (let i = 0; i < base.length; i++) {
      if (tzOffsetMin(base[i].tz) < off) {
        base.splice(i, 0, { tz: browserTz, label });
        inserted = true;
        break;
      }
    }
    if (!inserted) base.push({ tz: browserTz, label });
  }
  return base;
})();

function tzOffsetMin(tz) {
  try {
    const d = new Date();
    const parts = d.toLocaleString('en-US', { timeZone: tz, timeZoneName: 'shortOffset' }).split('GMT');
    if (parts.length < 2 || !parts[1]) return 0;
    const str = parts[1].trim();
    const m = str.match(/^([+-]?)(\d{1,2})(?::(\d{2}))?$/);
    if (!m) return 0;
    const sign = m[1] === '-' ? -1 : 1;
    return sign * (parseInt(m[2]) * 60 + parseInt(m[3] || '0'));
  } catch (e) { return 0; }
}

function getEffectiveTimezone() {
  return activeTimezone || getBrowserTimezone();
}

function tzAbbr(tz) {
  try {
    return new Date().toLocaleTimeString('en-US', { timeZone: tz, timeZoneName: 'short' }).split(' ').pop();
  } catch (e) {
    return tz.split('/').pop();
  }
}

function findTzIndex(tz) {
  const normalized = normalizeTz(tz);
  const idx = TZ_LIST.findIndex(e => e.tz === normalized);
  return idx >= 0 ? idx : 0;
}

async function initTimezoneBadge() {
  const badge = document.getElementById('timezone-badge');
  await loadTimezoneFromAPI();
  if (!badge) return;

  updateBadgeText(badge);
  badge.style.cursor = 'pointer';
  badge.addEventListener('click', (e) => {
    e.stopPropagation();
    toggleTzPicker(badge);
  });
}

async function loadTimezoneFromAPI() {
  try {
    const data = await getSettingsData();
    if (!data) return;
    activeTimezone = normalizeTz(data.timezone || '');
  } catch (e) {}
}

function updateBadgeText(badge) {
  if (!badge) badge = document.getElementById('timezone-badge');
  if (!badge) return;
  const tz = getEffectiveTimezone();
  const entry = TZ_LIST.find(e => e.tz === tz);
  const label = entry ? entry.label : tz.split('/').pop().replace(/_/g, ' ');
  if (activeTimezone) {
    badge.textContent = `${label} (${tzAbbr(tz)})`;
    badge.title = tz;
  } else {
    badge.textContent = `Browser Default (${label} ${tzAbbr(tz)})`;
    badge.title = `Browser default: ${tz}`;
  }
}

function timezonePickerEntries() {
  return [
    { tz: '', label: 'Browser Default', browserDefault: true },
    ...TZ_LIST
  ];
}

function toggleTzPicker(badge) {
  let existing = document.getElementById('tz-picker');
  if (existing) { existing.remove(); return; }

  const picker = document.createElement('div');
  picker.id = 'tz-picker';
  picker.className = 'tz-picker';

  const list = document.createElement('div');
  list.className = 'tz-picker-list';

  const ITEM_H = 36;
  const VISIBLE = 7;
  const COPIES = 3;
  const entries = timezonePickerEntries();
  const totalItems = entries.length;

  // Render 3 copies for infinite scroll illusion
  for (let copy = 0; copy < COPIES; copy++) {
    entries.forEach((entry, i) => {
      const item = document.createElement('div');
      item.className = 'tz-picker-item';
      if ((entry.browserDefault && !activeTimezone) || (activeTimezone && entry.tz === activeTimezone)) {
        item.classList.add('active');
      }
      item.dataset.tz = entry.tz;
      item.dataset.idx = i;
      const abbr = entry.browserDefault ? getBrowserTimezone() : tzAbbr(entry.tz);
      item.innerHTML = `<span class="tz-picker-label">${entry.label}</span><span class="tz-picker-abbr">${abbr}</span>`;
      item.addEventListener('click', () => selectTz(entry.tz, picker, badge));
      list.appendChild(item);
    });
  }

  list.style.height = (VISIBLE * ITEM_H) + 'px';
  picker.appendChild(list);

  // Position below badge
  const rect = badge.getBoundingClientRect();
  picker.style.top = (rect.bottom + 4) + 'px';
  picker.style.right = (window.innerWidth - rect.right) + 'px';

  document.body.appendChild(picker);

  // Scroll to center current timezone in middle copy
  const activeIdx = activeTimezone ? findTzIndex(activeTimezone) + 1 : 0;
  const midStart = totalItems; // start of middle copy
  const targetScroll = (midStart + activeIdx) * ITEM_H - Math.floor(VISIBLE / 2) * ITEM_H;
  list.scrollTop = targetScroll;

  // Infinite scroll: snap to middle copy when reaching edges
  list.addEventListener('scroll', () => {
    const maxScroll = totalItems * COPIES * ITEM_H - list.clientHeight;
    if (list.scrollTop < totalItems * ITEM_H * 0.25) {
      list.scrollTop += totalItems * ITEM_H;
    } else if (list.scrollTop > totalItems * ITEM_H * 1.75) {
      list.scrollTop -= totalItems * ITEM_H;
    }
  });

  // Close on outside click
  function closeOutside(e) {
    if (!picker.contains(e.target) && e.target !== badge) {
      picker.remove();
      document.removeEventListener('click', closeOutside);
      document.removeEventListener('keydown', closeEsc);
    }
  }
  function closeEsc(e) {
    if (e.key === 'Escape') {
      picker.remove();
      document.removeEventListener('click', closeOutside);
      document.removeEventListener('keydown', closeEsc);
    }
  }
  setTimeout(() => {
    document.addEventListener('click', closeOutside);
    document.addEventListener('keydown', closeEsc);
  }, 0);
}

async function selectTz(tz, picker, badge) {
  activeTimezone = normalizeTz(tz);
  updateBadgeText(badge);
  if (picker) picker.remove();
  try {
    invalidateSettingsData();
    await authFetch(`${API_BASE}/api/settings`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ timezone: activeTimezone })
    });
    refreshTimezoneSensitiveText();
  } catch (e) {
    // silent
  }
}

// ── Theme ──

function initTheme() {
  const toggle = document.getElementById('theme-toggle');
  if (!toggle) return;
  toggle.addEventListener('click', () => {
    const current = document.documentElement.getAttribute('data-theme');
    const next = current === 'light' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    localStorage.setItem('onwatch-theme', next);
    updateChartTheme();
  });
}

function setLayoutDensity(mode) {
  const aliases = { default: 'normal' };
  const normalized = aliases[mode] || mode;
  const valid = new Set(['compact', 'normal', 'wide']);
  const next = valid.has(normalized) ? normalized : 'normal';

  if (document.body) {
    document.body.classList.remove('layout-compact', 'layout-normal', 'layout-default', 'layout-wide');
    document.body.classList.add(`layout-${next}`);
  }

  const toggle = document.getElementById('layout-toggle');
  if (toggle) {
    toggle.querySelectorAll('.layout-btn').forEach((btn) => {
      const active = btn.dataset.layout === next;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-pressed', active ? 'true' : 'false');
    });
  }

  // Keep settings select in sync (if on settings page)
  const settingsSelect = document.getElementById('settings-layout-density');
  if (settingsSelect && settingsSelect.value !== next) {
    settingsSelect.value = next;
  }

  try {
    localStorage.setItem('onwatch-layout', next);
  } catch (e) {
    // silent
  }

  requestAnimationFrame(() => {
    if (State.chart && typeof State.chart.resize === 'function') {
      State.chart.resize();
    }
    Object.values(State.providerCharts || {}).forEach((chart) => {
      if (chart && typeof chart.resize === 'function') {
        chart.resize();
      }
    });
  });
}

function initLayoutToggle() {
  let saved = 'normal';
  try {
    const stored = localStorage.getItem('onwatch-layout');
    if (stored) saved = stored;
  } catch (e) {
    // silent
  }
  setLayoutDensity(saved);

  // Dashboard navbar toggle (if present)
  const toggle = document.getElementById('layout-toggle');
  if (toggle) {
    toggle.addEventListener('click', (e) => {
      const btn = e.target.closest('.layout-btn');
      if (!btn) return;
      setLayoutDensity(btn.dataset.layout);
    });
  }

  // Settings page select (if present)
  const settingsSelect = document.getElementById('settings-layout-density');
  if (settingsSelect) {
    settingsSelect.value = saved;
    settingsSelect.addEventListener('change', () => {
      setLayoutDensity(settingsSelect.value);
    });
  }
}

// ── Card Updates ──

function updateCard(quotaType, data, suffix) {
  const key = suffix ? `${quotaType}_${suffix}` : quotaType;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = data;

  const idSuffix = suffix ? `${quotaType}-${suffix}` : quotaType;
  // Cards whose heading can change with the plan (Z.ai credit windows report
  // "5-Hour Credits" / "Weekly Credits" instead of Time / Tokens) carry a
  // title span; everything else keeps its static heading.
  const titleEl = document.getElementById(`title-${idSuffix}`);
  if (titleEl && data.name && titleEl.textContent !== data.name) {
    titleEl.textContent = data.name;
  }
  const progressEl = document.getElementById(`progress-${idSuffix}`);
  const fractionEl = document.getElementById(`fraction-${idSuffix}`);
  const percentEl = document.getElementById(`percent-${idSuffix}`);
  const statusEl = document.getElementById(`status-${idSuffix}`);
  const resetEl = document.getElementById(`reset-${idSuffix}`);
  const countdownEl = document.getElementById(`countdown-${idSuffix}`);

  const displayPct = data.cardPercent != null ? data.cardPercent : (data.percent || 0);

  if (progressEl) {
    progressEl.style.width = `${displayPct}%`;
    progressEl.setAttribute('data-status', data.status);
    progressEl.parentElement.setAttribute('aria-valuenow', Math.round(displayPct));
  }

  if (fractionEl) {
    fractionEl.textContent = `${formatNumber(data.usage)} / ${formatNumber(data.limit)}`;
  }

  if (percentEl) {
    // Animate percentage from old to new
    const oldVal = prev ? (prev.cardPercent != null ? prev.cardPercent : (prev.percent || 0)) : 0;
    const newVal = displayPct;
    if (Math.abs(oldVal - newVal) > 0.2) {
      animateValue(percentEl, oldVal, newVal, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${displayPct.toFixed(1)}%`;
    }
  }

  if (statusEl) {
    const config = statusConfig[data.status] || statusConfig.healthy;
    const prevStatus = statusEl.getAttribute('data-status');
    statusEl.setAttribute('data-status', data.status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }

  if (resetEl) {
    if (data.renewsAt && data.timeUntilReset !== 'N/A') {
      setResetTimeElement(resetEl, data.renewsAt);
    } else {
      setResetTimeElement(resetEl, '');
      resetEl.style.display = 'none';
    }
  }

  if (countdownEl) {
    if (data.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(data.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', data.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else if (data.timeUntilReset === 'N/A') {
      countdownEl.style.display = 'none';
    } else {
      countdownEl.textContent = '< 1m';
      countdownEl.style.display = '';
    }
  }

  // Render per-tool breakdown for Z.ai Time Limit card
  const detailsEl = document.getElementById(`usage-details-${idSuffix}`);
  if (detailsEl && data.usageDetails && data.usageDetails.length > 0) {
    detailsEl.innerHTML = data.usageDetails.map(d =>
      `<div class="usage-detail-row">
        <span class="usage-detail-model">${escapeHTML(d.modelCode || d.ModelCode)}</span>
        <span class="usage-detail-count">${formatNumber(d.usage || d.Usage)}</span>
      </div>`
    ).join('');
    detailsEl.style.display = '';
  } else if (detailsEl) {
    detailsEl.style.display = 'none';
  }
}

function animateValue(el, from, to, duration, formatter) {
  const start = performance.now();
  function step(now) {
    const progress = Math.min((now - start) / duration, 1);
    const eased = 1 - Math.pow(1 - progress, 3); // ease-out cubic
    const val = from + (to - from) * eased;
    el.textContent = formatter(val);
    if (progress < 1) requestAnimationFrame(step);
  }
  requestAnimationFrame(step);
}

function startCountdowns() {
  if (State.countdownInterval) clearInterval(State.countdownInterval);
  State.countdownInterval = setInterval(() => {
    // The chip shows only a duration; say what it counts down to.
    document.querySelectorAll('.countdown:not([title])').forEach(el => { el.title = 'Time until this limit resets'; });
    Object.keys(State.currentQuotas).forEach(type => {
      const data = State.currentQuotas[type];
      if (data && data.timeUntilResetSeconds > 0) {
        data.timeUntilResetSeconds--;
        const el = document.getElementById(`countdown-${type}`);
        if (el) {
          el.textContent = formatDuration(data.timeUntilResetSeconds);
          el.classList.toggle('imminent', data.timeUntilResetSeconds < 1800);
        }
      }
    });
    document.querySelectorAll('.zenmux-countdown[data-reset-at], .litellm-countdown[data-reset-at]').forEach(el => {
      const seconds = Math.floor((new Date(el.dataset.resetAt).getTime() - Date.now()) / 1000);
      if (seconds > 0) {
        el.textContent = formatDuration(seconds);
        el.classList.toggle('imminent', seconds < 1800);
      } else {
        el.hidden = true;
        const reset = el.closest('.quota-card')?.querySelector('.reset-time');
        if (reset) reset.hidden = true;
      }
    });
  }, 1000);
}

// ── Data Fetching ──

// Minimal Grok credits renderer (1 quota: "credits"). Supports dynamic label + standard card.
function renderGrokQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = '';
  const list = (quotas && quotas.length) ? quotas : [{ name: 'credits', utilization: 0, status: 'healthy' }];
  list.forEach((q, idx) => {
    const pct = (q.utilization || 0);
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(pct);
    const name = (q.name || 'credits');
    const label = escapeHTML((name === 'credits') ? 'Credits' : (window.GrokDisplayName ? window.GrokDisplayName(name) : name));
    const resetsAt = q.resets_at || q.resetsAt || '';
    const cdSecs = resetsAt ? Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000)) : 0;
    const cdText = cdSecs > 0 ? formatDuration(cdSecs) : '--:--';
    if (resetsAt) State.currentQuotas['grok-' + name] = { timeUntilResetSeconds: cdSecs };
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const card = document.createElement('article');
    card.className = 'quota-card grok-card';
    card.dataset.quota = name;
    card.dataset.provider = 'grok';
    card.style.animationDelay = (idx * 60) + 'ms';
    card.innerHTML = `
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="currentColor"><path d="M12 2a10 10 0 100 20 10 10 0 000-20zm0 2a8 8 0 110 16 8 8 0 010-16zm-1 3v4H7v2h4v4h2v-4h4v-2h-4V7h-2z"/></svg>
            ${label}
          </h2>
        </div>
        <span class="countdown" id="countdown-grok-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ' style="display:none"'}>${cdText}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-grok-${escapeHTML(name)}">${pctStr}%</span>
        <span class="usage-fraction" id="fraction-grok-${escapeHTML(name)}">Utilization</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-grok-${escapeHTML(name)}" style="width:${pctStr}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="status-grok-${escapeHTML(name)}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-grok-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ''}>${resetsAt ? escapeHTML(formatResetTime(resetsAt)) : ''}</span>
      </footer>
    `;
    container.appendChild(card);
  });
}

function updateGrokQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  (quotas || []).forEach(q => {
    const name = q.name || 'credits';
    const pct = q.utilization || 0;
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(pct);
    const pctEl = document.getElementById('percent-grok-' + name);
    if (pctEl) pctEl.textContent = pctStr + '%';
    const fill = document.getElementById('progress-grok-' + name);
    if (fill) {
      fill.style.width = pctStr + '%';
      fill.dataset.status = status;
    }
    const bar = fill ? fill.parentElement : null;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(pct));
    const resetsAt = q.resets_at || q.resetsAt || '';
    const resetEl = document.getElementById('reset-grok-' + name);
    if (resetEl) {
      resetEl.textContent = resetsAt ? formatResetTime(resetsAt) : '';
      if (resetsAt) resetEl.dataset.resetAt = resetsAt;
    }
    const statusEl = document.getElementById('status-grok-' + name);
    if (statusEl) {
      const cfg = statusConfig[status] || statusConfig.healthy;
      statusEl.dataset.status = status;
      statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${cfg.icon}"/></svg> ${cfg.label}`;
    }
    const cd = document.getElementById('countdown-grok-' + name);
    if (cd && resetsAt) {
      const secs = Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000));
      State.currentQuotas['grok-' + name] = { timeUntilResetSeconds: secs };
      cd.dataset.resetAt = resetsAt;
      cd.style.display = '';
      cd.textContent = secs > 0 ? formatDuration(secs) : '--:--';
    }
  });
}


// Kimi Code quota renderer (weekly / 5h / total style quotas).
function kimiDisplayName(name) {
  const map = { seven_day: '7-day', weekly: '7-day', '5h': '5-hour', total: 'Total' };
  return map[name] || name;
}

function renderKimiQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = '';
  const list = (quotas && quotas.length) ? quotas : [{ name: 'seven_day', utilization: 0, status: 'healthy' }];
  list.forEach((q, idx) => {
    const pct = (q.utilization || 0);
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(pct);
    const name = (q.name || 'seven_day');
    const label = escapeHTML(q.displayName || q.label || kimiDisplayName(name));
    const resetsAt = q.resets_at || q.resetsAt || '';
    const cdSecs = resetsAt ? Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000)) : 0;
    const cdText = cdSecs > 0 ? formatDuration(cdSecs) : '--:--';
    if (resetsAt) State.currentQuotas['kimi-' + name] = { timeUntilResetSeconds: cdSecs };
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const card = document.createElement('article');
    card.className = 'quota-card kimi-card';
    card.dataset.quota = name;
    card.dataset.provider = 'kimi';
    card.style.animationDelay = (idx * 60) + 'ms';
    card.innerHTML = `
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="9"/><path d="M8 12h8M12 8v8"/></svg>
            ${label}
          </h2>
        </div>
        <span class="countdown" id="countdown-kimi-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ' style="display:none"'}>${cdText}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-kimi-${escapeHTML(name)}">${pctStr}%</span>
        <span class="usage-fraction" id="fraction-kimi-${escapeHTML(name)}">Utilization</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-kimi-${escapeHTML(name)}" style="width:${pctStr}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="status-kimi-${escapeHTML(name)}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-kimi-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ''}>${resetsAt ? escapeHTML(formatResetTime(resetsAt)) : ''}</span>
      </footer>
    `;
    container.appendChild(card);
  });
}

function updateKimiQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  // If count changed, full re-render
  if ((quotas || []).length !== container.querySelectorAll('.quota-card').length) {
    renderKimiQuotaCards(quotas, containerId);
    return;
  }
  (quotas || []).forEach(q => {
    const name = q.name || 'seven_day';
    const pct = q.utilization || 0;
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(pct);
    if (!document.getElementById('percent-kimi-' + name)) {
      renderKimiQuotaCards(quotas, containerId);
      return;
    }
    const pctEl = document.getElementById('percent-kimi-' + name);
    if (pctEl) pctEl.textContent = pctStr + '%';
    const fill = document.getElementById('progress-kimi-' + name);
    if (fill) {
      fill.style.width = pctStr + '%';
      fill.dataset.status = status;
    }
    const bar = fill ? fill.parentElement : null;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(pct));
    const resetsAt = q.resets_at || q.resetsAt || '';
    const resetEl = document.getElementById('reset-kimi-' + name);
    if (resetEl) {
      resetEl.textContent = resetsAt ? formatResetTime(resetsAt) : '';
      if (resetsAt) resetEl.dataset.resetAt = resetsAt;
    }
    const statusEl = document.getElementById('status-kimi-' + name);
    if (statusEl) {
      const cfg = statusConfig[status] || statusConfig.healthy;
      statusEl.dataset.status = status;
      statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${cfg.icon}"/></svg> ${cfg.label}`;
    }
    const cd = document.getElementById('countdown-kimi-' + name);
    if (cd && resetsAt) {
      const secs = Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000));
      State.currentQuotas['kimi-' + name] = { timeUntilResetSeconds: secs };
      cd.dataset.resetAt = resetsAt;
      cd.style.display = '';
      cd.textContent = secs > 0 ? formatDuration(secs) : '--:--';
    }
  });
}
const opencodeQuotaOrder = ['five_hour', 'weekly', 'monthly'];
const opencodeDisplayNames = {
  five_hour: '5-Hour Quota',
  weekly: 'Weekly Quota',
  monthly: 'Monthly Quota'
};
const opencodeChartColorMap = {
  five_hour: { border: '#10a37f', bg: 'rgba(16, 163, 127, 0.08)' },
  weekly: { border: '#2563eb', bg: 'rgba(37, 99, 235, 0.08)' },
  monthly: { border: '#9333ea', bg: 'rgba(147, 51, 234, 0.08)' }
};
const opencodeChartColorFallback = [
  { border: '#f59e0b', bg: 'rgba(245, 158, 11, 0.08)' },
  { border: '#ec4899', bg: 'rgba(236, 72, 153, 0.08)' }
];

// openCodeCardLabel renders the card's fraction line. Percent-only quotas
// (key mode: a bare percent, synthetic limit of 100) show the same static
// "Utilization" label as Codex and Anthropic instead of a fake "10 / 100".
// Cookie mode reports real dollar amounts and keeps its "$used / $limit".
function openCodeCardLabel(q) {
  if (q.format === 'currency') {
    return '$' + (q.used || 0).toFixed(2) + ' / $' + (q.limit || 0).toFixed(2);
  }
  if (q.percentOnly) return 'Utilization';
  return (q.used || 0) + ' / ' + (q.limit || 0);
}

// openCodeStatusNote is the raw upstream window status for a tooltip suffix.
// Empty for a healthy ("ok") or absent status; an unknown value is shown as-is.
function openCodeStatusNote(q) {
  const label = q.statusLabel;
  if (!label || String(label).toLowerCase() === 'ok') return '';
  return String(label);
}

function renderOpenCodeQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  if (!Array.isArray(quotas) || quotas.length === 0) {
    container.innerHTML = '<p class="empty-state">No OpenCode Go data available</p>';
    return;
  }

  container.innerHTML = quotas.map((q, i) => {
    const icon = '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>';
    const displayName = escapeHTML(q.displayName || opencodeDisplayNames[q.name] || q.name);
    const safeName = escapeHTML(q.name);
    const displayPct = q.cardPercent != null ? q.cardPercent : (q.utilization || 0);
    const usagePct = displayPct.toFixed(1);
    const status = q.status || 'healthy';
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const progressId = `progress-opencode-${safeName}`;
    const percentId = `percent-opencode-${safeName}`;
    const fractionId = `fraction-opencode-${safeName}`;
    const statusId = `status-opencode-${safeName}`;
    const resetId = `reset-opencode-${safeName}`;
    const countdownId = `countdown-opencode-${safeName}`;

    const cardLabel = openCodeCardLabel(q);
    const statusNote = openCodeStatusNote(q);
    const statusTitle = statusNote ? ` title="${escapeHTML(statusNote)}"` : '';

    return `<article class="quota-card opencode-card" data-quota="${safeName}" data-provider="opencode" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
            ${displayName}
          </h2>
          ${i === 0 ? peakChipHTML('opencode') : ''}
        </div>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${usagePct}%</span>
        <span class="usage-fraction" id="${fractionId}">${escapeHTML(cardLabel)}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(displayPct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}"${statusTitle}>
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusNote ? statusNote : statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetsAt ? ` data-reset-at="${escapeHTML(q.resetsAt)}"` : ''}>${q.resetsAt ? escapeHTML(formatResetTime(q.resetsAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');
}

function openCodeQuotaSetsMatch(container, quotas) {
  if (!container || !Array.isArray(quotas)) return false;

  const renderedCards = Array.from(container.querySelectorAll('.opencode-card[data-quota]'));
  const hasRenderedState = renderedCards.length > 0 || container.querySelector('.empty-state') !== null;
  if (!hasRenderedState) return false;

  const renderedNames = new Set(renderedCards.map(card => card.dataset.quota));
  const incomingNames = new Set(quotas.map(quota => quota && quota.name).filter(Boolean));
  if (renderedCards.length !== incomingNames.size || renderedNames.size !== incomingNames.size) return false;

  return Array.from(incomingNames).every(name => renderedNames.has(name));
}

function updateOpenCodeCard(quota) {
  const key = `opencode-${quota.name}`;
  const prev = State.currentQuotas[key];
  State.currentQuotas[key] = {
    percent: quota.utilization || 0,
    used: quota.used || 0,
    limit: quota.limit || 0,
    status: quota.status || 'healthy',
    renewsAt: quota.resetsAt,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    name: quota.name,
    displayName: quota.displayName
  };

  const displayPct = quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
  const usagePct = displayPct.toFixed(1);
  const status = quota.status || 'healthy';

  const progressEl = document.getElementById(`progress-opencode-${quota.name}`);
  const percentEl = document.getElementById(`percent-opencode-${quota.name}`);
  const fractionEl = document.getElementById(`fraction-opencode-${quota.name}`);
  const statusEl = document.getElementById(`status-opencode-${quota.name}`);
  const resetEl = document.getElementById(`reset-opencode-${quota.name}`);
  const countdownEl = document.getElementById(`countdown-opencode-${quota.name}`);

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(displayPct));
  }
  if (percentEl) {
    const oldVal = prev ? prev.percent : 0;
    if (Math.abs(oldVal - displayPct) > 0.2) {
      animateValue(percentEl, oldVal, displayPct, 400, v => `${v.toFixed(1)}%`);
    } else {
      percentEl.textContent = `${usagePct}%`;
    }
  }
  if (fractionEl) {
    fractionEl.textContent = openCodeCardLabel(quota);
  }
  if (statusEl) {
    const config = statusConfig[status] || statusConfig.healthy;
    const statusNote = openCodeStatusNote(quota);
    statusEl.setAttribute('data-status', status);
    if (statusNote) {
      statusEl.setAttribute('title', statusNote);
    } else {
      statusEl.removeAttribute('title');
    }
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${escapeHTML(statusNote ? statusNote : config.label)}`;
  }
  if (resetEl) {
    if (quota.resetsAt) {
      resetEl.setAttribute('data-reset-at', quota.resetsAt);
      resetEl.textContent = formatResetTime(quota.resetsAt);
    } else {
      resetEl.removeAttribute('data-reset-at');
      resetEl.textContent = '';
    }
  }
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}



// ── Ollama Cloud Card Rendering ──
const ollamaQuotaOrder = ['session', 'weekly', 'monthly'];
const ollamaDisplayNames = {
  session: 'Session Usage',
  weekly: 'Weekly Usage',
  monthly: 'Monthly Included Usage'
};
const ollamaChartColorMap = {
  session: { border: '#2563eb', bg: 'rgba(37, 99, 235, 0.08)' },
  weekly: { border: '#9333ea', bg: 'rgba(147, 51, 234, 0.08)' },
  monthly: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.08)' }
};
const ollamaChartColorFallback = [
  { border: '#2563eb', bg: 'rgba(37, 99, 235, 0.08)' },
  { border: '#9333ea', bg: 'rgba(147, 51, 234, 0.08)' }
];
const ollamaUnknownStatus = { label: 'Unknown', icon: 'M12 8h.01M12 12v4' };

// Keep small included-usage amounts visible below one cent.
function ollamaFormatUsd(value) {
  const v = Number(value) || 0;
  if (v > 0 && v < 0.01) return '$' + v.toFixed(3);
  return '$' + v.toFixed(2);
}

function ollamaLimitUnknown(quota) {
  return quota.format !== 'percent' && (quota.limitUnknown === true || (quota.limitUnknown == null && !quota.limit));
}

function ollamaUtilizationUnknown(quota) {
  return quota.utilizationUnknown === true || ollamaLimitUnknown(quota);
}

function ollamaCardLabel(quota) {
  if (quota.format === 'percent') return quota.cardLabel || 'Utilization';
  const used = quota.used || 0;
  if (ollamaLimitUnknown(quota)) {
    return ollamaFormatUsd(used) + ' used';
  }
  return ollamaFormatUsd(used) + ' / ' + ollamaFormatUsd(quota.limit);
}

function renderOllamaQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;

  if (!Array.isArray(quotas) || quotas.length === 0) {
    container.innerHTML = '<p class="empty-state">No Ollama data available</p>';
    return;
  }

  container.innerHTML = quotas.map((q, i) => {
    const icon = '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>';
    const displayName = escapeHTML(q.displayName || ollamaDisplayNames[q.name] || q.name);
    const utilizationUnknown = ollamaUtilizationUnknown(q);
    const displayPct = utilizationUnknown ? 0 : (q.cardPercent != null ? q.cardPercent : (q.utilization || 0));
    const usagePct = displayPct.toFixed(1);
    const status = utilizationUnknown ? 'unknown' : (q.status || 'healthy');
    const statusCfg = utilizationUnknown ? ollamaUnknownStatus : (statusConfig[status] || statusConfig.healthy);
    const percentText = utilizationUnknown ? '--' : `${usagePct}%`;
    const progressId = `progress-ollama-${escapeHTML(q.name)}`;
    const percentId = `percent-ollama-${escapeHTML(q.name)}`;
    const fractionId = `fraction-ollama-${escapeHTML(q.name)}`;
    const statusId = `status-ollama-${escapeHTML(q.name)}`;
    const resetId = `reset-ollama-${escapeHTML(q.name)}`;
    const countdownId = `countdown-ollama-${escapeHTML(q.name)}`;

    const cardLabel = ollamaCardLabel(q);

    return `<article class="quota-card ollama-card" data-quota="${escapeHTML(q.name)}" data-provider="ollama" role="button" tabindex="0" aria-label="View ${displayName} details" style="animation-delay: ${i * 60}ms">
      <header class="card-header">
        <h2 class="quota-title">
          <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
          ${displayName}
        </h2>
        <span class="countdown" id="${countdownId}">${q.timeUntilResetSeconds > 0 ? escapeHTML(formatDuration(q.timeUntilResetSeconds)) : '--:--'}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="${percentId}">${percentText}</span>
        <span class="usage-fraction" id="${fractionId}">${escapeHTML(cardLabel)}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar"${utilizationUnknown ? '' : ` aria-valuenow="${Math.round(displayPct)}"`} aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="${progressId}" style="width: ${usagePct}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="${statusId}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="${resetId}"${q.resetsAt ? ` data-reset-at="${escapeHTML(q.resetsAt)}"` : ''}>${q.resetsAt ? escapeHTML(formatResetTime(q.resetsAt)) : ''}</span>
      </footer>
    </article>`;
  }).join('');
}

function ollamaQuotaSetsMatch(container, quotas) {
  if (!container || !Array.isArray(quotas)) return false;

  const renderedCards = Array.from(container.querySelectorAll('.ollama-card[data-quota]'));
  const hasRenderedState = renderedCards.length > 0 || container.querySelector('.empty-state') !== null;
  if (!hasRenderedState) return false;

  const renderedNames = new Set(renderedCards.map(card => card.dataset.quota));
  const incomingNames = new Set(quotas.map(quota => quota && quota.name).filter(Boolean));
  if (renderedCards.length !== incomingNames.size || renderedNames.size !== incomingNames.size) return false;

  return Array.from(incomingNames).every(name => renderedNames.has(name));
}

function updateOllamaCard(quota) {
  const key = `ollama-${quota.name}`;
  const prev = State.currentQuotas[key];
  const utilizationUnknown = ollamaUtilizationUnknown(quota);
  const displayPct = utilizationUnknown ? 0 : (quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0));
  State.currentQuotas[key] = {
    percent: utilizationUnknown ? 0 : (quota.utilization || 0),
    displayPercent: displayPct,
    used: quota.used || 0,
    limit: quota.limit || 0,
    status: utilizationUnknown ? 'unknown' : (quota.status || 'healthy'),
    renewsAt: quota.resetsAt,
    timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
    name: quota.name,
    displayName: quota.displayName
  };

  const usagePct = displayPct.toFixed(1);
  const status = utilizationUnknown ? 'unknown' : (quota.status || 'healthy');

  const progressEl = document.getElementById(`progress-ollama-${quota.name}`);
  const percentEl = document.getElementById(`percent-ollama-${quota.name}`);
  const fractionEl = document.getElementById(`fraction-ollama-${quota.name}`);
  const statusEl = document.getElementById(`status-ollama-${quota.name}`);
  const resetEl = document.getElementById(`reset-ollama-${quota.name}`);
  const countdownEl = document.getElementById(`countdown-ollama-${quota.name}`);

  if (progressEl) {
    progressEl.style.width = `${usagePct}%`;
    progressEl.setAttribute('data-status', status);
    const bar = progressEl.parentElement;
    if (bar) {
      if (utilizationUnknown) bar.removeAttribute('aria-valuenow');
      else bar.setAttribute('aria-valuenow', Math.round(displayPct));
    }
  }
  if (percentEl) {
    if (utilizationUnknown) {
      percentEl.textContent = '--';
    } else {
      const oldVal = prev ? (prev.displayPercent ?? prev.percent) : 0;
      if (Math.abs(oldVal - displayPct) > 0.2) {
        animateValue(percentEl, oldVal, displayPct, 400, v => `${v.toFixed(1)}%`);
      } else {
        percentEl.textContent = `${usagePct}%`;
      }
    }
  }
  if (fractionEl) {
    fractionEl.textContent = ollamaCardLabel(quota);
  }
  if (statusEl) {
    const config = utilizationUnknown ? ollamaUnknownStatus : (statusConfig[status] || statusConfig.healthy);
    statusEl.setAttribute('data-status', status);
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${config.icon}"/></svg>${config.label}`;
  }
  if (resetEl) {
    if (quota.resetsAt) {
      resetEl.setAttribute('data-reset-at', quota.resetsAt);
      resetEl.textContent = formatResetTime(quota.resetsAt);
    } else {
      resetEl.removeAttribute('data-reset-at');
      resetEl.textContent = '';
    }
  }
  if (countdownEl) {
    if (quota.timeUntilResetSeconds > 0) {
      countdownEl.textContent = formatDuration(quota.timeUntilResetSeconds);
      countdownEl.classList.toggle('imminent', quota.timeUntilResetSeconds < 1800);
      countdownEl.style.display = '';
    } else {
      countdownEl.style.display = 'none';
    }
  }
}

// renderOllamaModelBreakdown lists per-model request counts (and cost when > 0).
function renderOllamaModelBreakdown(models, containerId, modelsRange) {
  const container = document.getElementById(containerId);
  if (!container) return;
  if (!Array.isArray(models) || models.length === 0) {
    container.innerHTML = '';
    return;
  }
  const sorted = models.slice().sort((a, b) => (b.requestCount || 0) - (a.requestCount || 0));
  const rows = sorted.map((m) => {
    const name = escapeHTML(m.name || 'Unknown');
    const reqs = (m.requestCount || 0).toLocaleString();
    const cost = (m.cost || 0) > 0 ? `<span class="ollama-model-cost">${ollamaFormatUsd(m.cost)}</span>` : '';
    return `<li class="ollama-model-row">
      <span class="ollama-model-name">${name}</span>
      <span class="ollama-model-reqs">${reqs} req</span>
      ${cost}
    </li>`;
  }).join('');
  const title = modelsRange === '7d' ? 'Model Usage - Last 7 Days' : 'Model Usage';
  container.innerHTML = `<h3 class="ollama-model-title">${title}</h3><ul class="ollama-model-list">${rows}</ul>`;
}

// ── Muse Coding-Plan Card Rendering ──
const museQuotaOrder = ['window_5h', 'weekly'];
const museDisplayNames = {
  window_5h: '5h Prompts',
  weekly: 'Weekly'
};
const museChartColorMap = {
  window_5h: { border: '#0064e0', bg: 'rgba(0, 100, 224, 0.08)' },
  weekly: { border: '#7c3aed', bg: 'rgba(124, 58, 237, 0.08)' }
};
const museChartColorFallback = [
  { border: '#0ea5e9', bg: 'rgba(14, 165, 233, 0.08)' },
  { border: '#ec4899', bg: 'rgba(236, 72, 153, 0.08)' }
];

// musePercent resolves the figure the card shows, honouring the Remaining
// display mode that buildMuseCurrent already emits via applyDisplayModeToResponse.
function musePercent(quota) {
  return quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
}

// museCardLabel formats the fraction line for the active display mode.
function museCardLabel(quota) {
  if (quota.cardLabel) return quota.cardLabel;
  const used = quota.used != null ? quota.used : (quota.utilization || 0);
  return used.toFixed(1) + '% used';
}

// museEffectiveQuotas resolves what actually gets rendered, including the
// placeholder shown before the first successful poll. The match check below
// must compare against this same list, or the placeholder counts as a
// mismatch and the grid is torn down and rebuilt on every poll.
function museEffectiveQuotas(quotas) {
  return (quotas && quotas.length) ? quotas : [{ name: 'window_5h', utilization: 0, status: 'healthy' }];
}

function renderMuseQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = '';
  const list = museEffectiveQuotas(quotas);
  list.forEach((q, idx) => {
    const pct = musePercent(q);
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(q.utilization || 0);
    const name = (q.name || 'window_5h');
    const label = escapeHTML(q.displayName || museDisplayNames[name] || name);
    const resetsAt = q.resets_at || q.resetsAt || '';
    const cdSecs = resetsAt ? Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000)) : 0;
    const cdText = cdSecs > 0 ? formatDuration(cdSecs) : '--:--';
    if (resetsAt) State.currentQuotas['muse-' + name] = { timeUntilResetSeconds: cdSecs };
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const card = document.createElement('article');
    card.className = 'quota-card muse-card';
    card.dataset.quota = name;
    card.dataset.provider = 'muse';
    card.style.animationDelay = (idx * 60) + 'ms';
    card.innerHTML = `
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18.6 6.6c-2 0-3.6 1-4.9 2.6L12 11.4l-1.7-2.2C9 7.6 7.4 6.6 5.4 6.6c-2.5 0-4.4 2-4.4 4.7 0 2.9 2.1 5.1 4.7 5.1 2 0 3.6-1 4.9-2.6l1.4-1.8 1.4 1.8c1.3 1.6 2.9 2.6 4.9 2.6 2.6 0 4.7-2.2 4.7-5.1 0-2.7-1.9-4.7-4.4-4.7z"/></svg>
            ${label}
          </h2>
        </div>
        <span class="countdown" id="countdown-muse-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ' style="display:none"'}>${cdText}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-muse-${escapeHTML(name)}">${pctStr}%</span>
        <span class="usage-fraction" id="fraction-muse-${escapeHTML(name)}">${escapeHTML(museCardLabel(q))}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-muse-${escapeHTML(name)}" style="width:${pctStr}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="status-muse-${escapeHTML(name)}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-muse-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ''}>${resetsAt ? escapeHTML(formatResetTime(resetsAt)) : ''}</span>
      </footer>
    `;
    container.appendChild(card);
  });
}

function museQuotaSetsMatch(container, quotas) {
  if (!container) return false;
  const expected = museEffectiveQuotas(quotas);
  const renderedCards = Array.from(container.querySelectorAll('.muse-card[data-quota]'));
  if (renderedCards.length !== expected.length) return false;
  const rendered = new Set(renderedCards.map(c => c.dataset.quota));
  return expected.every(q => rendered.has(q.name));
}

function updateMuseCard(quota) {
  const name = quota.name || 'window_5h';
  const pct = musePercent(quota);
  const pctStr = pct.toFixed(1);
  const status = quota.status || getQuotaStatus(quota.utilization || 0);
  const progressEl = document.getElementById(`progress-muse-${name}`);
  const percentEl = document.getElementById(`percent-muse-${name}`);
  const fractionEl = document.getElementById(`fraction-muse-${name}`);
  const statusEl = document.getElementById(`status-muse-${name}`);
  const resetEl = document.getElementById(`reset-muse-${name}`);
  const countdownEl = document.getElementById(`countdown-muse-${name}`);
  if (percentEl) percentEl.textContent = pctStr + '%';
  if (fractionEl) fractionEl.textContent = museCardLabel(quota);
  if (progressEl) {
    progressEl.style.width = pctStr + '%';
    progressEl.dataset.status = status;
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(pct));
  }
  const resetsAt = quota.resets_at || quota.resetsAt || '';
  if (resetEl) {
    resetEl.textContent = resetsAt ? formatResetTime(resetsAt) : '';
    if (resetsAt) resetEl.dataset.resetAt = resetsAt;
  }
  if (statusEl) {
    const cfg = statusConfig[status] || statusConfig.healthy;
    statusEl.dataset.status = status;
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${cfg.icon}"/></svg> ${cfg.label}`;
  }
  if (countdownEl && resetsAt) {
    const secs = Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000));
    State.currentQuotas['muse-' + name] = { timeUntilResetSeconds: secs };
    countdownEl.dataset.resetAt = resetsAt;
    countdownEl.style.display = '';
    countdownEl.textContent = secs > 0 ? formatDuration(secs) : '--:--';
  }
}

// ── Command Code Card Rendering ──
const commandCodeQuotaOrder = ['five_hour', 'weekly', 'monthly'];
const commandCodeDisplayNames = {
  five_hour: '5-Hour Credits',
  weekly: 'Weekly Credits',
  monthly: 'Monthly Credits'
};
const commandCodeChartColorMap = {
  five_hour: { border: '#f97316', bg: 'rgba(249, 115, 22, 0.08)' },
  weekly: { border: '#8b5cf6', bg: 'rgba(139, 92, 246, 0.08)' },
  monthly: { border: '#10b981', bg: 'rgba(16, 185, 129, 0.08)' }
};
const commandCodeChartColorFallback = [
  { border: '#0ea5e9', bg: 'rgba(14, 165, 233, 0.08)' },
  { border: '#ec4899', bg: 'rgba(236, 72, 153, 0.08)' }
];

// Zenmux publishes rolling utilization and monthly caps, but no monthly usage.
function zenmuxCardsHTML(quotas) {
  if (!Array.isArray(quotas) || quotas.length === 0) return '<p class="insight-text">No Zenmux data available yet.</p>';
  return quotas.map(q => {
    const hasPercent = typeof q.utilization === 'number' && Number.isFinite(q.utilization);
    const shown = hasPercent && typeof q.cardPercent === 'number' ? q.cardPercent : q.utilization;
    const pct = hasPercent ? shown.toFixed(1) + '% ' + (q.cardLabel || 'Used') : 'Usage unavailable';
    const value = v => typeof v === 'number' && Number.isFinite(v) ? v.toLocaleString('en-US', { maximumFractionDigits: 4 }) : 'Unknown';
    const usd = v => typeof v === 'number' && Number.isFinite(v) ? v.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 4 }) : 'Unknown';
    const fraction = q.name === 'monthly' ? 'Limit: ' + value(q.limit) + ' flows' : value(q.used) + ' / ' + value(q.limit) + ' flows';
    const barPercent = Math.max(0, Math.min(shown, 100));
    const bar = hasPercent ? `<div class="progress-wrapper"><div class="progress-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${barPercent}"><div class="progress-fill" data-status="${getQuotaStatus(q.utilization)}" style="width:${barPercent}%"></div></div></div>` : '';
    const seconds = q.resetsAt ? Math.floor((new Date(q.resetsAt).getTime() - Date.now()) / 1000) : 0;
    const reset = seconds > 0 ? `<span class="reset-time" data-reset-at="${escapeHTML(q.resetsAt)}">${escapeHTML(formatResetTime(q.resetsAt))}</span>` : '';
    const countdown = seconds > 0 ? `<span class="countdown zenmux-countdown" data-reset-at="${escapeHTML(q.resetsAt)}">${escapeHTML(formatDuration(seconds))}</span>` : '';
    const details = [];
    if (q.remaining != null) details.push(value(q.remaining) + ' flows remaining');
    if (q.usedValueUsd != null) details.push('Used value: $' + usd(q.usedValueUsd));
    if (q.name === 'five_hour' && q.remainingResets != null) details.push('Early resets remaining: ' + value(q.remainingResets));
    if (q.maxValueUsd != null) details.push('Limit value: $' + usd(q.maxValueUsd));
    if (typeof q.ratePerHour === 'number' && Number.isFinite(q.ratePerHour)) {
      details.push('~' + Number(q.ratePerHour.toPrecision(2)) + '%/h' + (q.exhaustHours > 0 ? ' | ~' + Number(q.exhaustHours.toPrecision(2)) + 'h to 100%' : ''));
    }
    return `<article class="quota-card" data-quota="${escapeHTML(q.name)}"><header class="card-header"><h2 class="quota-title">${escapeHTML(q.displayName || q.name)}</h2>${countdown}</header><div class="progress-stats"><span class="usage-percent">${escapeHTML(pct)}</span><span class="usage-fraction">${escapeHTML(fraction)}</span></div>${bar}<footer class="card-footer"><span>${escapeHTML(details.join(' | '))}</span>${reset}</footer></article>`;
  }).join('');
}

function renderZenmuxCards(data, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = zenmuxCardsHTML(data.quotas);
  const info = document.getElementById('zenmux-plan-info');
  if (info) {
    const parts = [];
    if (data.plan && data.plan.tier) parts.push('Plan: ' + data.plan.tier);
    if (data.plan && data.plan.expires_at) parts.push('Subscription expires: ' + formatDateTime(data.plan.expires_at));
    if (data.accountStatus) parts.push('Account: ' + data.accountStatus);
    info.textContent = parts.join(' | ');
  }
}

// LiteLLM budgets are US dollars: a virtual key's own budget and, when the
// key belongs to a team with a budget, the team's. An unlimited key has spend
// but no utilization.
function litellmCardsHTML(quotas) {
  if (!Array.isArray(quotas) || quotas.length === 0) return '<p class="insight-text">No LiteLLM data available yet.</p>';
  const usd = v => typeof v === 'number' && Number.isFinite(v) ? '$' + v.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 4 }) : 'Unknown';
  return quotas.map(q => {
    const hasPercent = typeof q.utilization === 'number' && Number.isFinite(q.utilization);
    const shown = hasPercent && typeof q.cardPercent === 'number' ? q.cardPercent : q.utilization;
    const pct = hasPercent ? shown.toFixed(1) + '% ' + (q.cardLabel || 'Used') : 'No budget';
    const fraction = hasPercent ? usd(q.used) + ' / ' + usd(q.limit) : usd(q.used) + ' spent';
    const barPercent = hasPercent ? Math.max(0, Math.min(shown, 100)) : 0;
    const bar = hasPercent ? `<div class="progress-wrapper"><div class="progress-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${barPercent}"><div class="progress-fill" data-status="${getQuotaStatus(q.utilization)}" style="width:${barPercent}%"></div></div></div>` : '';
    const seconds = q.resetsAt ? Math.floor((new Date(q.resetsAt).getTime() - Date.now()) / 1000) : 0;
    const reset = seconds > 0 ? `<span class="reset-time" data-reset-at="${escapeHTML(q.resetsAt)}">${escapeHTML(formatResetTime(q.resetsAt))}</span>` : '';
    const countdown = seconds > 0 ? `<span class="countdown litellm-countdown" data-reset-at="${escapeHTML(q.resetsAt)}">${escapeHTML(formatDuration(seconds))}</span>` : '';
    const details = [];
    if (hasPercent && typeof q.remaining === 'number') details.push(usd(q.remaining) + ' remaining');
    if (q.budgetDuration) details.push('Resets every ' + q.budgetDuration);
    return `<article class="quota-card" data-quota="${escapeHTML(q.name)}"><header class="card-header"><h2 class="quota-title">${escapeHTML(q.displayName || q.name)}</h2>${countdown}</header><div class="progress-stats"><span class="usage-percent">${escapeHTML(pct)}</span><span class="usage-fraction">${escapeHTML(fraction)}</span></div>${bar}<footer class="card-footer"><span>${escapeHTML(details.join(' | '))}</span>${reset}</footer></article>`;
  }).join('');
}

function renderLiteLLMCards(data, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = litellmCardsHTML(data.quotas);
  const info = document.getElementById('litellm-key-info');
  if (info) {
    const parts = [];
    if (data.keyAlias) parts.push('Key: ' + data.keyAlias);
    if (data.keyName) parts.push(data.keyName);
    if (data.blocked) parts.push('Blocked by the proxy');
    info.textContent = parts.join(' | ');
  }
}

function litellmHistoryDatasets(rows, range) {
  const configs = [
    {name: 'key_budget', label: 'Key Budget', color: '#0D9488'},
    {name: 'team_budget', label: 'Team Budget', color: '#F59E0B'},
  ];
  return configs.filter(c => rows.some(row => (row.quotas || []).some(q => q.name === c.name && typeof q.utilization === 'number'))).map(c => {
    const points = rows.map(row => {
      const q = (row.quotas || []).find(v => v.name === c.name);
      return {x: new Date(row.capturedAt), y: q && typeof q.utilization === 'number' ? q.utilization : null};
    });
    const processed = processDataWithGaps(points, range);
    return {label: c.label, data: processed.data, borderColor: c.color, fill: false, tension: 0, borderWidth: 2, pointRadius: processed.pointRadii, spanGaps: false, hidden: State.hiddenQuotas.has(c.name)};
  });
}

// Account analytics rows are model/time aggregates, never individual requests.
function zenmuxUsageNumber(value) {
  if (value == null) return 'Unknown';
  const parts = String(value).split('.');
  parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  return parts.join('.');
}
function zenmuxUsageBucketLabel(value) {
  const s = String(value || '');
  if (s.length < 8) return s;
  return `${s.slice(0,4)}-${s.slice(4,6)}-${s.slice(6,8)}${s.length >= 10 ? ' ' + s.slice(8,10) + ':' + (s.length >= 12 ? s.slice(10,12) : '00') : ''}`;
}
// Decimal metrics can exceed Number's exact integer range.
function zenmuxDecimalParts(value) {
  const parts = value.split('.');
  return { digits: BigInt(parts.join('')), scale: (parts[1] || '').length };
}
function zenmuxDecimalString(digits, scale) {
  const text = digits.toString().padStart(scale + 1, '0');
  if (!scale) return text;
  const fraction = text.slice(-scale).replace(/0+$/, '');
  return text.slice(0, -scale) + (fraction ? '.' + fraction : '');
}
function zenmuxDecimalAdd(a, b) {
  if (a == null || b == null) return null;
  const left = zenmuxDecimalParts(a), right = zenmuxDecimalParts(b);
  const scale = Math.max(left.scale, right.scale);
  return zenmuxDecimalString(left.digits * 10n ** BigInt(scale - left.scale) + right.digits * 10n ** BigInt(scale - right.scale), scale);
}
function zenmuxDecimalCompare(a, b) {
  if (a == null || b == null) return a == null ? (b == null ? 0 : -1) : 1;
  const left = zenmuxDecimalParts(a), right = zenmuxDecimalParts(b);
  const scale = Math.max(left.scale, right.scale);
  const x = left.digits * 10n ** BigInt(scale - left.scale);
  const y = right.digits * 10n ** BigInt(scale - right.scale);
  return x < y ? -1 : x > y ? 1 : 0;
}
function zenmuxGroupUsage(rows) {
  const models = new Map();
  rows.forEach(row => {
    if (!models.has(row.modelSlug)) {
      models.set(row.modelSlug, {modelSlug: row.modelSlug, requestCounts: row.requestCounts, tokens: row.tokens});
    } else {
      const model = models.get(row.modelSlug);
      model.requestCounts = zenmuxDecimalAdd(model.requestCounts, row.requestCounts);
      model.tokens = zenmuxDecimalAdd(model.tokens, row.tokens);
    }
  });
  return [...models.values()].sort((a,b) => zenmuxDecimalCompare(b.requestCounts, a.requestCounts) || zenmuxDecimalCompare(b.tokens, a.tokens) || a.modelSlug.localeCompare(b.modelSlug));
}
function zenmuxUsageRowsHTML(rows, view = 'interval') {
  if (!rows.length) return '<p class="insight-text">No model usage was returned for this period and billing filter.</p>';
  const interval = view === 'interval';
  const body = rows.map(row => `<tr>${interval ? `<td>${escapeHTML(zenmuxUsageBucketLabel(row.bizTime))}</td>` : ''}<td>${escapeHTML(row.modelSlug)}</td><td>${escapeHTML(zenmuxUsageNumber(row.requestCounts))}</td><td>${escapeHTML(zenmuxUsageNumber(row.tokens))}</td></tr>`).join('');
  return `<div class="table-wrapper"><table class="data-table"><thead><tr>${interval ? '<th>Time bucket</th>' : ''}<th>Model</th><th>Requests</th><th>Tokens</th></tr></thead><tbody>${body}</tbody></table></div>`;
}
function zenmuxFractionPercent(value) {
  if (value == null || zenmuxDecimalCompare(value, '1') > 0) return 'Unknown';
  const decimal = zenmuxDecimalParts(value);
  return zenmuxDecimalString(decimal.digits * 100n, decimal.scale) + '%';
}
function zenmuxEndpointRowsHTML(rows, data = {}) {
  if (!rows.length) return '<p class="insight-text">No endpoint details were returned.</p>';
  const success = data.uptime == null ? '' : `<span>Success rate: ${escapeHTML(zenmuxFractionPercent(data.uptime))}</span>`;
  const body = rows.map(row => {
    const labels = (row.endpointSlug === data.mainEndpointSlug ? ' <span>Main</span>' : '') + (row.endpointSlug === data.fastestEndpointSlug ? ' <span>Fastest</span>' : '');
    return `<tr><td>${escapeHTML(row.endpointSlug)}${labels}</td><td>${escapeHTML(zenmuxUsageNumber(row.requestCounts))}</td><td>${escapeHTML(zenmuxFractionPercent(row.requestRatio))}</td><td>${escapeHTML(zenmuxUsageNumber(row.tokens))}</td><td>${escapeHTML(zenmuxUsageNumber(row.medianLatency))}</td><td>${escapeHTML(zenmuxUsageNumber(row.medianThroughput))}</td></tr>`;
  }).join('');
  return `${success}<div class="table-wrapper"><table class="data-table"><thead><tr><th>Endpoint</th><th>Requests</th><th>Request share</th><th>Tokens</th><th>Median latency (ms)</th><th>Median throughput (tokens/s)</th></tr></thead><tbody>${body}</tbody></table></div>`;
}

function setupZenmuxUsage() {
  const form = document.getElementById('zenmux-usage-form');
  if (!form) return;
  const dimension = document.getElementById('zenmux-usage-dimension');
  const month = document.getElementById('zenmux-usage-month');
  const day = document.getElementById('zenmux-usage-day');
  const hour = document.getElementById('zenmux-usage-hour');
  const billing = document.getElementById('zenmux-usage-billing');
  const status = document.getElementById('zenmux-usage-status');
  const staleDot = document.getElementById('zenmux-usage-stale-dot');
  const results = document.getElementById('zenmux-usage-results');
  const endpoints = document.getElementById('zenmux-endpoint-results');
  // markStale keeps the rendered rows honest after a failed refresh: the dot
  // and its tooltip say the numbers are old without adding another text line.
  const markStale = reason => {
    if (!staleDot) return;
    staleDot.classList.add('stale');
    staleDot.setAttribute('title', reason);
    staleDot.setAttribute('aria-label', reason);
  };
  const clearStale = () => {
    if (!staleDot) return;
    staleDot.classList.remove('stale');
    staleDot.removeAttribute('title');
    staleDot.removeAttribute('aria-label');
  };
  const now = new Date();
  const localDay = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`;
  month.value = localDay.slice(0,7); day.value = localDay; hour.value = now.toISOString().slice(0,13) + ':00';
  dimension.addEventListener('change', () => {
    document.getElementById('zenmux-usage-month-label').hidden = dimension.value !== 'BIZ_MTH';
    document.getElementById('zenmux-usage-day-label').hidden = dimension.value !== 'BIZ_DT';
    document.getElementById('zenmux-usage-hour-label').hidden = dimension.value !== 'BIZ_HOUR';
  });
  let activeQuery = null;
  let page = 0;
  let rows = [];
  let modelRows = [];
  let intervalRows = [];
  let view = 'model';
  let selectedModel = '';
  const pageSize = 50;
  let requestSeq = 0;
  let inFlight = false;
  // Do not leave results under filter controls that no longer describe them.
  [dimension, month, day, hour, billing].forEach(control => control.addEventListener('change', () => {
    requestSeq++;
    activeQuery = null;
    results.innerHTML = '';
    endpoints.innerHTML = '';
    clearStale();
    status.textContent = 'Filters changed. Select Show usage.';
  }));
  function renderPage() {
    const ordered = view === 'model' ? modelRows : intervalRows;
    const totalPages = Math.max(1, Math.ceil(ordered.length / pageSize));
    page = Math.max(0, Math.min(page, totalPages - 1));
    const models = modelRows.map(row => row.modelSlug);
    if (!models.includes(selectedModel)) selectedModel = models[0] || '';
    const options = models.map(model => `<option value="${escapeHTML(model)}"${model === selectedModel ? ' selected' : ''}>${escapeHTML(model)}</option>`).join('');
    const paging = totalPages > 1 ? `<div class="zenmux-usage-actions"><button type="button" class="page-size-select" data-page="prev" ${page === 0 ? 'disabled' : ''}>Previous</button><span>Page ${page + 1} of ${totalPages}</span><button type="button" class="page-size-select" data-page="next" ${page + 1 >= totalPages ? 'disabled' : ''}>Next</button></div>` : '';
    const choice = rows.length ? `<div class="zenmux-usage-actions"><label>View <select class="page-size-select" id="zenmux-usage-view"><option value="model"${view === 'model' ? ' selected' : ''}>By model</option><option value="interval"${view === 'interval' ? ' selected' : ''}>By interval</option></select></label></div>` : '';
    const selection = models.length ? `<div class="zenmux-usage-actions"><label for="zenmux-model-select">Provider endpoints for model</label><select class="page-size-select" id="zenmux-model-select">${options}</select><button type="button" class="page-size-select" data-endpoints>Show endpoints</button></div>` : '';
    results.innerHTML = `${choice}${zenmuxUsageRowsHTML(ordered.slice(page * pageSize, (page + 1) * pageSize), view)}${paging}${selection}`;
  }
  async function query(params) {
    inFlight = true;
    form.setAttribute('aria-busy', 'true');
    const sequence = ++requestSeq;
    status.textContent = 'Loading account usage...';
    try {
      const response = await authFetch(`${API_BASE}/api/zenmux/usage?${params}`);
      const payload = await response.json();
      if (sequence !== requestSeq) return null;
      if (!response.ok) {
        const reason = payload.error || 'Account usage is unavailable.';
        status.textContent = reason;
        if (results.innerHTML) markStale(reason);
        return null;
      }
      status.textContent = '';
      clearStale();
      return payload;
    } catch (_) {
      if (sequence === requestSeq) {
        status.textContent = 'Account usage is unavailable. Try again later.';
        if (results.innerHTML) markStale('Last refresh failed. Showing the previous results.');
      }
      return null;
    } finally {
      inFlight = false;
      form.setAttribute('aria-busy', 'false');
    }
  }
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (inFlight) { status.textContent = 'Request in progress. Please wait.'; return; }
    const value = dimension.value === 'BIZ_MTH' ? month.value : dimension.value === 'BIZ_DT' ? day.value : hour.value;
    if (!value) { status.textContent = 'Select a valid period.'; return; }
    const time = value.replace(/[-:T]/g, '').slice(0, dimension.value === 'BIZ_MTH' ? 6 : dimension.value === 'BIZ_DT' ? 8 : 10);
    const params = new URLSearchParams({dimension: dimension.value, time});
    if (billing.value) params.set('bill_type', billing.value);
    // Keep the previous results on screen while this request runs: a failed
    // refresh must leave the last-known rows visible rather than blanking the
    // panel to an error line.
    const payload = await query(params);
    if (!payload) return;
    activeQuery = params; endpoints.innerHTML = ''; rows = payload.data.tokensByModel || []; page = 0; selectedModel = '';
    modelRows = zenmuxGroupUsage(rows);
    intervalRows = [...rows].sort((a,b) => b.bizTime.localeCompare(a.bizTime) || a.modelSlug.localeCompare(b.modelSlug));
    renderPage();
  });
  results.addEventListener('change', event => {
    if (event.target.id === 'zenmux-usage-view') {
      requestSeq++;
      view = event.target.value;
      page = 0;
      endpoints.innerHTML = '';
      status.textContent = '';
      renderPage();
    } else if (event.target.id === 'zenmux-model-select') {
      requestSeq++;
      selectedModel = event.target.value;
      endpoints.innerHTML = '';
      status.textContent = 'Model changed. Select Show endpoints.';
    }
  });
  results.addEventListener('click', async event => {
    const button = event.target.closest('button');
    if (!button || !activeQuery) return;
    if (button.dataset.page) { requestSeq++; endpoints.innerHTML = ''; page += button.dataset.page === 'next' ? 1 : -1; renderPage(); return; }
    if (button.hasAttribute('data-endpoints')) {
      if (inFlight) return;
      const model = document.getElementById('zenmux-model-select').value;
      const params = new URLSearchParams(activeQuery); params.set('model', model);
      endpoints.innerHTML = '';
      const payload = await query(params);
      if (!payload) return;
      endpoints.innerHTML = `<h4>Endpoint totals for ${escapeHTML(model)}</h4>${zenmuxEndpointRowsHTML(payload.data.endpointUsages || [], payload.data)}`;
    }
  });
  form.requestSubmit();
}

function zenmuxHistoryDatasets(rows, range) {
  const configs = [
    {name: 'five_hour', label: '5-Hour Flows', color: '#0D9488'},
    {name: 'weekly', label: '7-Day Flows', color: '#F59E0B'},
  ];
  return configs.filter(c => rows.some(row => (row.quotas || []).some(q => q.name === c.name && typeof q.utilization === 'number'))).map(c => {
    const points = rows.map(row => {
      const q = (row.quotas || []).find(v => v.name === c.name);
      return {x: new Date(row.capturedAt), y: q && typeof q.utilization === 'number' ? q.utilization : null};
    });
    const processed = processDataWithGaps(points, range);
    return {label: c.label, data: processed.data, borderColor: c.color, fill: false, tension: 0, borderWidth: 2, pointRadius: processed.pointRadii, spanGaps: false, hidden: State.hiddenQuotas.has(c.name)};
  });
}

// commandCodePercent resolves the figure the card shows, honouring the
// Remaining display mode that buildCommandCodeCurrent emits.
function commandCodePercent(quota) {
  return quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
}

// commandCodeCardLabel formats the fraction line. The two rate-limit windows
// are denominated in credits with two decimals (1.51 / 14.00), matching the
// reference provider; the monthly card is a dollar balance.
function commandCodeCardLabel(quota) {
  if (quota.cardLabel) return quota.cardLabel;
  const name = quota.name || 'monthly';
  const used = quota.used || 0;
  const limit = quota.limit || 0;
  if (name === 'monthly') {
    if (quota.limitUnknown || limit <= 0) {
      return commandCodeUsd(quota.remaining != null ? quota.remaining : used) + ' remaining';
    }
    return commandCodeUsd(used) + ' / ' + commandCodeUsd(limit);
  }
  const credits = (v) => (Number(v) || 0).toFixed(2);
  if (limit <= 0) {
    return credits(used) + ' credits';
  }
  return credits(used) + ' / ' + credits(limit) + ' cr';
}

function commandCodeUsd(value) {
  const v = Number(value) || 0;
  if (v > 0 && v < 0.01) return '$' + v.toFixed(3);
  return '$' + v.toFixed(2);
}

// commandCodeEffectiveQuotas resolves what gets rendered, including the
// placeholder shown before the first successful poll. The match check below
// must compare against this same list, or the placeholder counts as a mismatch
// and the grid is torn down and rebuilt on every poll.
function commandCodeEffectiveQuotas(quotas) {
  return (quotas && quotas.length) ? quotas : [{ name: 'five_hour', utilization: 0, status: 'healthy' }];
}

function renderCommandCodeQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = '';
  const list = commandCodeEffectiveQuotas(quotas);
  list.forEach((q, idx) => {
    const pct = commandCodePercent(q);
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(q.utilization || 0);
    const name = (q.name || 'five_hour');
    const label = escapeHTML(q.displayName || commandCodeDisplayNames[name] || name);
    const resetsAt = q.resets_at || q.resetsAt || '';
    const cdSecs = resetsAt ? Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000)) : 0;
    const cdText = cdSecs > 0 ? formatDuration(cdSecs) : '--:--';
    if (resetsAt) State.currentQuotas['commandcode-' + name] = { timeUntilResetSeconds: cdSecs };
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const card = document.createElement('article');
    card.className = 'quota-card commandcode-card';
    card.dataset.quota = name;
    card.dataset.provider = 'commandcode';
    card.style.animationDelay = (idx * 60) + 'ms';
    card.innerHTML = `
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="16 18 22 12 16 6"/><polyline points="8 6 2 12 8 18"/></svg>
            ${label}
          </h2>
          ${idx === 0 ? peakChipHTML('commandcode') : ''}
        </div>
        <span class="countdown" id="countdown-commandcode-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ' style="display:none"'}>${cdText}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-commandcode-${escapeHTML(name)}">${pctStr}%</span>
        <span class="usage-fraction" id="fraction-commandcode-${escapeHTML(name)}">${escapeHTML(commandCodeCardLabel(q))}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-commandcode-${escapeHTML(name)}" style="width:${pctStr}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="status-commandcode-${escapeHTML(name)}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-commandcode-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ''}>${resetsAt ? escapeHTML(formatResetTime(resetsAt)) : ''}</span>
      </footer>
    `;
    container.appendChild(card);
  });
}

function commandCodeQuotaSetsMatch(container, quotas) {
  if (!container) return false;
  const expected = commandCodeEffectiveQuotas(quotas);
  const renderedCards = Array.from(container.querySelectorAll('.commandcode-card[data-quota]'));
  if (renderedCards.length !== expected.length) return false;
  const rendered = new Set(renderedCards.map(c => c.dataset.quota));
  return expected.every(q => rendered.has(q.name));
}

function updateCommandCodeCard(quota) {
  const name = quota.name || 'five_hour';
  const pct = commandCodePercent(quota);
  const pctStr = pct.toFixed(1);
  const status = quota.status || getQuotaStatus(quota.utilization || 0);
  const progressEl = document.getElementById(`progress-commandcode-${name}`);
  const percentEl = document.getElementById(`percent-commandcode-${name}`);
  const fractionEl = document.getElementById(`fraction-commandcode-${name}`);
  const statusEl = document.getElementById(`status-commandcode-${name}`);
  const resetEl = document.getElementById(`reset-commandcode-${name}`);
  const countdownEl = document.getElementById(`countdown-commandcode-${name}`);
  if (percentEl) percentEl.textContent = pctStr + '%';
  if (fractionEl) fractionEl.textContent = commandCodeCardLabel(quota);
  if (progressEl) {
    progressEl.style.width = pctStr + '%';
    progressEl.dataset.status = status;
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(pct));
  }
  const resetsAt = quota.resets_at || quota.resetsAt || '';
  if (resetEl) {
    resetEl.textContent = resetsAt ? formatResetTime(resetsAt) : '';
    if (resetsAt) resetEl.dataset.resetAt = resetsAt;
  }
  if (statusEl) {
    const cfg = statusConfig[status] || statusConfig.healthy;
    statusEl.dataset.status = status;
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${cfg.icon}"/></svg> ${cfg.label}`;
  }
  if (countdownEl && resetsAt) {
    const secs = Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000));
    State.currentQuotas['commandcode-' + name] = { timeUntilResetSeconds: secs };
    countdownEl.dataset.resetAt = resetsAt;
    countdownEl.style.display = '';
    countdownEl.textContent = secs > 0 ? formatDuration(secs) : '--:--';
  }
}

// ── Alibaba Token Plan Card Rendering ──
// Percent-window provider: 5-Hour, Weekly and Monthly utilization, scoped per account.
const alibabaQuotaOrder = ['five_hour', 'weekly', 'monthly'];
const alibabaDisplayNames = {
  five_hour: '5-Hour',
  weekly: 'Weekly',
  monthly: 'Monthly'
};
const alibabaChartColorMap = {
  five_hour: { border: '#FF6A00', bg: 'rgba(255, 106, 0, 0.08)' },
  weekly: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.08)' },
  monthly: { border: '#10b981', bg: 'rgba(16, 185, 129, 0.08)' }
};
const alibabaChartColorFallback = [
  { border: '#a855f7', bg: 'rgba(168, 85, 247, 0.08)' },
  { border: '#ec4899', bg: 'rgba(236, 72, 153, 0.08)' }
];

// alibabaPercent resolves the figure the card shows, honouring the Remaining
// display mode that buildAlibabaCurrent emits.
function alibabaPercent(quota) {
  return quota.cardPercent != null ? quota.cardPercent : (quota.utilization || 0);
}

function alibabaCardLabel(quota) {
  if (quota.cardLabel) return quota.cardLabel;
  const used = Number(quota.utilization) || 0;
  return used.toFixed(1) + '% of window used';
}

// alibabaEffectiveQuotas resolves what gets rendered. Before the first
// successful poll the payload has no quotas and nothing is rendered: a
// placeholder 0% would show a made-up "healthy" state. The match check below
// compares against this same list so cards are rebuilt exactly once.
function alibabaEffectiveQuotas(quotas) {
  return Array.isArray(quotas) ? quotas : [];
}

// alibabaCanRenderPayload reports whether a /api/current payload should touch
// the grid. A failed storage read (readOK false) carries no rows and must leave
// the last-known cards in place; a successful read with no rows shows the empty
// state once.
function alibabaCanRenderPayload(data) {
  return Boolean(data) && data.quotas != null && data.readOK !== false;
}

// alibabaGridHasContent reports whether the grid already shows anything (quota
// cards, account overview cards or an empty state). A failed read must never
// replace existing content, but on the very first load there is none.
function alibabaGridHasContent(container) {
  if (!container) return false;
  if (container.querySelector('.alibaba-card')
    || container.querySelector('.account-overview-card')
    || container.querySelector('.empty-state')) return true;
  if (container.children && container.children.length > 0) return true;
  return String(container.innerHTML || '').trim() !== '';
}

// alibabaShowReadError explains a blank Alibaba panel when the first load's
// storage read failed. It is skipped when cards are already rendered, so a
// refresh error keeps the last-known values. The data-read-error marker keeps
// the message distinct from the real empty state, so a later successful load
// redraws the grid instead of leaving "retrying" on screen.
function alibabaShowReadError(containerId) {
  const container = document.getElementById(containerId);
  if (!container || alibabaGridHasContent(container)) return;
  container.innerHTML = '<p class="empty-state" data-read-error="1">' + escapeHTML('Could not load Alibaba data - retrying') + '</p>';
}

function renderAlibabaQuotaCards(quotas, containerId) {
  const container = document.getElementById(containerId);
  if (!container) return;
  container.innerHTML = '';
  const list = alibabaEffectiveQuotas(quotas);
  if (list.length === 0) {
    container.innerHTML = '<p class="empty-state">No Alibaba data yet. Tracking begins after the first successful poll.</p>';
    return;
  }
  list.forEach((q, idx) => {
    const pct = alibabaPercent(q);
    const pctStr = pct.toFixed(1);
    const status = q.status || getQuotaStatus(q.utilization || 0);
    const name = (q.name || 'five_hour');
    const label = q.displayName || alibabaDisplayNames[name] || name;
    const resetsAt = q.resets_at || q.resetsAt || '';
    const cdSecs = resetsAt ? Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000)) : 0;
    const cdText = cdSecs > 0 ? formatDuration(cdSecs) : '--:--';
    if (resetsAt) State.currentQuotas['alibaba-' + name] = { timeUntilResetSeconds: cdSecs };
    const statusCfg = statusConfig[status] || statusConfig.healthy;
    const card = document.createElement('article');
    card.className = 'quota-card alibaba-card';
    card.dataset.quota = name;
    card.dataset.provider = 'alibaba';
    card.style.animationDelay = (idx * 60) + 'ms';
    card.innerHTML = `
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><polyline points="12 7 12 12 15 14"/></svg>
            ${escapeHTML(label)}
          </h2>
        </div>
        <span class="countdown" id="countdown-alibaba-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ' style="display:none"'}>${cdText}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent" id="percent-alibaba-${escapeHTML(name)}">${pctStr}%</span>
        <span class="usage-fraction" id="fraction-alibaba-${escapeHTML(name)}">${escapeHTML(alibabaCardLabel(q))}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" id="progress-alibaba-${escapeHTML(name)}" style="width:${pctStr}%" data-status="${escapeHTML(status)}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" id="status-alibaba-${escapeHTML(name)}" data-status="${escapeHTML(status)}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time" id="reset-alibaba-${escapeHTML(name)}"${resetsAt ? ` data-reset-at="${escapeHTML(resetsAt)}"` : ''}>${resetsAt ? escapeHTML(formatResetTime(resetsAt)) : ''}</span>
      </footer>
    `;
    container.appendChild(card);
  });
}

function alibabaQuotaSetsMatch(container, quotas) {
  if (!container) return false;
  // Overview cards (all-accounts mode) share the grid; never treat them as quota cards.
  if (container.querySelector('.account-overview-card')) return false;
  const expected = alibabaEffectiveQuotas(quotas);
  const renderedCards = Array.from(container.querySelectorAll('.alibaba-card[data-quota]'));
  // An empty payload needs the empty state rendered once; a bare grid does not
  // yet match it. The first-load read-error message is not the empty state, so
  // a later successful load replaces it.
  if (expected.length === 0) {
    return container.querySelector('.empty-state') !== null
      && container.querySelector('.empty-state[data-read-error]') === null;
  }
  if (renderedCards.length !== expected.length) return false;
  const rendered = new Set(renderedCards.map(c => c.dataset.quota));
  return expected.every(q => rendered.has(q.name));
}

function updateAlibabaCard(quota) {
  const name = quota.name || 'five_hour';
  const pct = alibabaPercent(quota);
  const pctStr = pct.toFixed(1);
  const status = quota.status || getQuotaStatus(quota.utilization || 0);
  const progressEl = document.getElementById(`progress-alibaba-${name}`);
  const percentEl = document.getElementById(`percent-alibaba-${name}`);
  const fractionEl = document.getElementById(`fraction-alibaba-${name}`);
  const statusEl = document.getElementById(`status-alibaba-${name}`);
  const resetEl = document.getElementById(`reset-alibaba-${name}`);
  const countdownEl = document.getElementById(`countdown-alibaba-${name}`);
  if (percentEl) percentEl.textContent = pctStr + '%';
  if (fractionEl) fractionEl.textContent = alibabaCardLabel(quota);
  if (progressEl) {
    progressEl.style.width = pctStr + '%';
    progressEl.dataset.status = status;
    const bar = progressEl.parentElement;
    if (bar) bar.setAttribute('aria-valuenow', Math.round(pct));
  }
  const resetsAt = quota.resets_at || quota.resetsAt || '';
  if (resetEl) {
    resetEl.textContent = resetsAt ? formatResetTime(resetsAt) : '';
    if (resetsAt) resetEl.dataset.resetAt = resetsAt;
  }
  if (statusEl) {
    const cfg = statusConfig[status] || statusConfig.healthy;
    statusEl.dataset.status = status;
    statusEl.innerHTML = `<svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${cfg.icon}"/></svg> ${cfg.label}`;
  }
  if (countdownEl && resetsAt) {
    const secs = Math.max(0, Math.floor((new Date(resetsAt).getTime() - Date.now()) / 1000));
    State.currentQuotas['alibaba-' + name] = { timeUntilResetSeconds: secs };
    countdownEl.dataset.resetAt = resetsAt;
    countdownEl.style.display = '';
    countdownEl.textContent = secs > 0 ? formatDuration(secs) : '--:--';
  }
}

async function fetchCurrent() {
  const requestProvider = getCurrentProvider();
  const requestAccount = requestAccountFor(requestProvider);
  const requestSeq = (State.currentRequestSeq || 0) + 1;
  State.currentRequestSeq = requestSeq;

  syncAccountsOverviewLayout();
  if (isAccountsOverviewMode(requestProvider)) {
    await fetchAccountsOverview(requestProvider, requestSeq);
    return;
  }

  try {
    if (requestProvider === 'api-integrations') {
      const [currentRes, healthRes] = await Promise.all([
        authFetch(`${API_BASE}/api/api-integrations/current`),
        authFetch(`${API_BASE}/api/api-integrations/health`)
      ]);
      if (!currentRes.ok || !healthRes.ok) throw new Error('Failed to fetch API integrations');
      const [currentData, healthData] = await Promise.all([currentRes.json(), healthRes.json()]);

      requestAnimationFrame(() => {
        if (State.currentRequestSeq !== requestSeq) return;
        if (getCurrentProvider() !== requestProvider) return;
        State.apiIntegrationsCurrent = currentData;
        State.apiIntegrationsHealth = healthData;
        renderAPIIntegrationsCards();
        renderAPIIntegrationsHealth();
        renderAPIIntegrationsInsights();

        setLastUpdated();
        const statusDot = document.getElementById('status-dot');
        if (statusDot) statusDot.classList.remove('stale');
      });
      return;
    }

    const res = await authFetch(`${API_BASE}/api/current?${providerParam()}`);
    if (!res.ok) throw new Error('Failed to fetch');
    const data = await res.json();

    let apiIntegrationsCurrentData = null;
    let apiIntegrationsHealthData = null;
    if (requestProvider === 'both' && State.apiIntegrationsVisibility?.dashboard !== false) {
      try {
        const [apiIntegrationsCurrentRes, apiIntegrationsHealthRes] = await Promise.all([
          authFetch(`${API_BASE}/api/api-integrations/current`),
          authFetch(`${API_BASE}/api/api-integrations/health`)
        ]);
        if (apiIntegrationsCurrentRes.ok) apiIntegrationsCurrentData = await apiIntegrationsCurrentRes.json();
        if (apiIntegrationsHealthRes.ok) apiIntegrationsHealthData = await apiIntegrationsHealthRes.json();
      } catch (e) {
        // silent - API integrations summary should not break all-provider current load
      }
    }

    requestAnimationFrame(() => {
      if (State.currentRequestSeq !== requestSeq) return;
      if (getCurrentProvider() !== requestProvider) return;
      if (requestAccountChanged(requestProvider, requestAccount)) return;

      const provider = requestProvider;
      if (provider === 'both') {
        if (apiIntegrationsCurrentData || apiIntegrationsHealthData) {
          data.apiIntegrations = { current: apiIntegrationsCurrentData || {}, health: apiIntegrationsHealthData || null };
          State.apiIntegrationsCurrent = apiIntegrationsCurrentData || {};
          State.apiIntegrationsHealth = apiIntegrationsHealthData || null;
        }
        State.allProvidersCurrent = data;
        renderAllProvidersView();
      } else if (provider === 'copilot') {
        // Copilot response: { capturedAt: ..., quotas: [...] }
        if (data.quotas) {
          const container = document.getElementById('quota-grid-copilot');
          if (container && container.children.length === 0) {
            renderCopilotQuotaCards(data.quotas, 'quota-grid-copilot');
          }
          data.quotas.forEach(q => updateCopilotCard(q));
        }
      } else if (provider === 'anthropic') {
        // Anthropic response: { capturedAt: ..., quotas: [...] }
        if (data.quotas) {
          const container = document.getElementById('quota-grid-anthropic');
          // Rebuild when the set of quotas changed: another Claude login was
          // picked, or a plan quota (Weekly Fable) appeared or went away.
          // Updating in place would keep the old account's cards.
          const rendered = container ? [...container.querySelectorAll('.quota-card[data-quota]')].map(c => c.dataset.quota).sort().join(',') : '';
          const incoming = data.quotas.map(q => q.name).sort().join(',');
          if (container && (container.children.length === 0 || rendered !== incoming)) {
            renderAnthropicQuotaCards(data.quotas, 'quota-grid-anthropic');
          }
          data.quotas.forEach(q => updateAnthropicCard(q));
          // Store quota names for session table headers using Anthropic display order.
          if (State.anthropicSessionQuotas.length === 0) {
            State.anthropicSessionQuotas = sortQuotaKeysForProvider(data.quotas.map(q => q.name), 'anthropic').slice(0, 3);
            updateAnthropicSessionHeaders();
          }
        }
      } else if (provider === 'codex') {
        fetchCodexUsage({ mode: 'codex', data });
      } else if (provider === 'antigravity') {
        // Antigravity response: { capturedAt: ..., quotas: [...], source: 'cli'|'ide' }
        if (data.quotas) {
          const container = document.getElementById('quota-grid-antigravity');
          // The card set (count and ids) changes when the source switches between
          // IDE groups and CLI buckets, so re-render whenever the ids don't match.
          const existingIds = container ? [...container.children].map(c => c.dataset.quota).join(',') : '';
          const incomingIds = data.quotas.map(q => q.modelId).join(',');
          if (container && (container.children.length === 0 || existingIds !== incomingIds)) {
            renderAntigravityQuotaCards(data.quotas, 'quota-grid-antigravity');
          }
          data.quotas.forEach(q => updateAntigravityCard(q));
          updateAntigravitySourceBadge(data.source);
        }
      } else if (provider === 'minimax') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-minimax');
          // Force a fresh render when leaving the all-accounts overview (the grid
          // still holds overview cards, whose count can coincidentally match).
          const hasOverviewCards = container && container.querySelector('.account-overview-card');
          if (container && (hasOverviewCards || container.children.length !== data.quotas.length || container.children.length === 0)) {
            renderMiniMaxQuotaCards(data.quotas, 'quota-grid-minimax');
          } else {
            data.quotas.forEach(q => updateMiniMaxCard(q));
          }
        }
      } else if (provider === 'gemini') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-gemini');
          if (container && container.children.length === 0) {
            renderGeminiQuotaCards(data.quotas, 'quota-grid-gemini');
          }
          data.quotas.forEach(q => updateGeminiCard(q));
        }
      } else if (provider === 'cursor') {
        if (data.quotas) {
          renderCursorQuotaCards(data.quotas || [], 'quota-grid-cursor', data.credentialWritesPending);
        }
      } else if (provider === 'openrouter') {
        if (data.credits) {
          const container = document.getElementById('quota-grid-openrouter');
          if (container && container.children.length === 0) {
            renderOpenRouterCard(data.credits, 'quota-grid-openrouter');
          } else {
            updateOpenRouterCard(data.credits);
          }
        }
      } else if (provider === 'grok') {
        const container = document.getElementById('quota-grid-grok');
        if (container) {
          if (container.children.length === 0) {
            renderGrokQuotaCards(data.quotas || [], 'quota-grid-grok');
          } else {
            updateGrokQuotaCards(data.quotas || [], 'quota-grid-grok');
          }
        }
      } else if (provider === 'kimi') {
        const container = document.getElementById('quota-grid-kimi');
        if (container) {
          if (container.children.length === 0) {
            renderKimiQuotaCards(data.quotas || [], 'quota-grid-kimi');
          } else {
            updateKimiQuotaCards(data.quotas || [], 'quota-grid-kimi');
          }
        }
      } else if (provider === 'mistral') {
        renderMistralCards(data);
      } else if (provider === 'opencode') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-opencode');
          if (container && !openCodeQuotaSetsMatch(container, data.quotas)) {
            renderOpenCodeQuotaCards(data.quotas, 'quota-grid-opencode');
          }
          if (Array.isArray(data.quotas) && data.quotas.length > 0) {
            data.quotas.forEach(q => updateOpenCodeCard(q));
          }
        }

      } else if (provider === 'ollama') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-ollama');
          if (container && !ollamaQuotaSetsMatch(container, data.quotas)) {
            renderOllamaQuotaCards(data.quotas, 'quota-grid-ollama');
          }
          if (Array.isArray(data.quotas) && data.quotas.length > 0) {
            data.quotas.forEach(q => updateOllamaCard(q));
          }
        }
        renderOllamaModelBreakdown(data.models || [], 'ollama-model-breakdown', data.modelsRange);

      } else if (provider === 'muse') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-muse');
          if (container && !museQuotaSetsMatch(container, data.quotas)) {
            renderMuseQuotaCards(data.quotas, 'quota-grid-muse');
          }
          if (Array.isArray(data.quotas) && data.quotas.length > 0) {
            data.quotas.forEach(q => updateMuseCard(q));
          }
          // Polling pauses while a muse CLI is live so the probe cannot
          // rate-limit that session. Surface it as a hover tooltip and a
          // styling hook rather than inline text.
          if (container) {
            if (data.cliActive) {
              container.dataset.cliPaused = 'true';
              container.title = data.pausedReason || 'Paused: a live muse CLI is running.';
            } else {
              delete container.dataset.cliPaused;
              container.removeAttribute('title');
            }
          }
        }

      } else if (provider === 'zenmux') {
        renderZenmuxCards(data, 'quota-grid-zenmux');
      } else if (provider === 'litellm') {
        renderLiteLLMCards(data, 'quota-grid-litellm');
      } else if (provider === 'commandcode') {
        if (data.quotas) {
          const container = document.getElementById('quota-grid-commandcode');
          if (container && !commandCodeQuotaSetsMatch(container, data.quotas)) {
            renderCommandCodeQuotaCards(data.quotas, 'quota-grid-commandcode');
          }
          if (Array.isArray(data.quotas) && data.quotas.length > 0) {
            data.quotas.forEach(q => updateCommandCodeCard(q));
          }
        }
      } else if (provider === 'alibaba') {
        // A failed storage read (readOK false) leaves whatever was rendered in
        // place: never blank the grid on a refresh error. On the very first
        // load there is nothing to keep, so say the read failed instead of
        // leaving a silent empty panel. The empty state is only for a
        // successful read with no data.
        if (alibabaCanRenderPayload(data)) {
          const container = document.getElementById('quota-grid-alibaba');
          if (container && !alibabaQuotaSetsMatch(container, data.quotas)) {
            renderAlibabaQuotaCards(data.quotas, 'quota-grid-alibaba');
          }
          if (Array.isArray(data.quotas) && data.quotas.length > 0) {
            data.quotas.forEach(q => updateAlibabaCard(q));
          }
        } else if (data && data.readOK === false) {
          alibabaShowReadError('quota-grid-alibaba');
        }

      } else if (isBalanceProvider(provider)) {
        renderBalanceCards(provider, data.balance, `quota-grid-${provider}`);

      } else if (provider === 'zai') {
        updateCard('tokensLimit', data.tokensLimit);
        updateCard('timeLimit', data.timeLimit);
        updateCard('toolCalls', data.toolCalls);
      } else {
        updateCard('subscription', data.subscription);
        updateCard('search', data.search);
        updateCard('toolCalls', data.toolCalls);
      }

      setLastUpdated();

      const statusDot = document.getElementById('status-dot');
      if (statusDot) statusDot.classList.remove('stale');

    });
  } catch (err) {
    // fetch error - cards show fallback state
    if (State.currentRequestSeq !== requestSeq) return;
    const statusDot = document.getElementById('status-dot');
    if (statusDot) statusDot.classList.add('stale');
  }
}

async function fetchCodexUsage(options = {}) {
  const mode = options.mode || getCurrentProvider();
  let payload = options.data || null;

  try {
    if (mode === 'both') {
      let accounts = [];
      if (Array.isArray(payload)) {
        accounts = payload;
      } else if (payload && Array.isArray(payload.accounts)) {
        accounts = payload.accounts;
      } else {
        const res = await authFetch(`${API_BASE}/api/codex/accounts/usage`);
        if (!res.ok) throw new Error('Failed to fetch Codex account usage');
        const data = await res.json();
        accounts = Array.isArray(data.accounts) ? data.accounts : [];
      }
      renderCodexAccountSections(accounts);
      syncCodexAutoStartBadges();
      return;
    }

    if (!payload || !Array.isArray(payload.quotas)) {
      const accountID = State.codexAccount || 1;
      const res = await authFetch(`${API_BASE}/api/codex/usage?account=${encodeURIComponent(accountID)}`);
      if (!res.ok) throw new Error('Failed to fetch Codex usage');
      payload = await res.json();
    }

    const planChanged = setCodexPlanType(payload.planType);

    const visibleQuotas = filterCodexQuotasForPlan(payload.quotas, State.codexPlanType);
    const nextQuotaNames = visibleQuotas.map(q => q.name);
    const prevQuotaNames = Array.isArray(State.codexQuotaNames) ? State.codexQuotaNames : [];
    const quotaNamesChanged = nextQuotaNames.length !== prevQuotaNames.length ||
      nextQuotaNames.some((name, idx) => name !== prevQuotaNames[idx]);
    if (quotaNamesChanged) {
      State.codexQuotaNames = nextQuotaNames;
    }
    if (planChanged || quotaNamesChanged) {
      syncCodexOverviewControls();
    }
    if (quotaNamesChanged) {
      updateCodexSessionHeaders();
    }

    const container = document.getElementById('quota-grid-codex');
    if (!container) return;

    const renderedCount = container.querySelectorAll('.quota-card.codex-card').length;
    const sourceNote = payload.usageSourceNote || '';
    const sourceNoteChanged = (container.querySelector('.codex-usage-source-note')?.textContent || '') !== sourceNote;
    const pausedChanged = (container.querySelector('.codex-paused-dot') != null) !== Boolean(payload.paused);
    const staleChanged = (container.querySelector('.quota-card.stale-card') != null) !== Boolean(payload.isStale);
    const resetsChanged = codexResetCreditsKey(container) !== codexResetCreditsKeyFromData(payload.resetCredits);
    if (container.children.length === 0 || renderedCount !== visibleQuotas.length || planChanged || quotaNamesChanged || sourceNoteChanged || pausedChanged || staleChanged || resetsChanged) {
      renderCodexQuotaCards(visibleQuotas, 'quota-grid-codex', State.codexPlanType, payload.usageSourceNote, payload);
    }

    visibleQuotas.forEach(q => updateCodexCard(q));
    // Ensure the Auto-start badge matches settings even when cards were rendered
    // before provider settings loaded (only in-place value updates run after).
    syncCodexAutoStartBadges();
  } catch (err) {
    // codex usage fetch error - non-critical
  }
}


// ── Multi-account "All accounts" overview (Codex / MiniMax) ──

// Toggle the body class that hides per-account detail sections (insights,
// sessions, cycles, overview) while the aggregate overview is showing.
function syncAccountsOverviewLayout() {
  const on = isAccountsOverviewMode();
  document.body.classList.toggle('accounts-overview-mode', on);
  if (!on) {
    const toggle = document.getElementById('account-window-toggle');
    if (toggle) toggle.remove();
  }
}

// MiniMax quota labels mirror Anthropic's naming: "5h Limit" / "Weekly Limit".
// Multiple non-general model pools keep the model name to stay unambiguous.
function minimaxWindowLabel(q) {
  const isWeekly = q.isWeekly || /^(wkly|weekly)_/.test(q.name || '');
  const base = isWeekly ? 'Weekly Limit' : '5h Limit';
  const model = String(q.name || '').replace(/^(wkly|weekly)_/, '');
  return (model && model !== 'general') ? `${base} (${model})` : base;
}

// Normalize an account's quotas into compact {label, percent, status, resetAt}
// rows, keeping only the windows the account actually reports.
function accountOverviewQuotas(provider, account) {
  if (provider === 'minimax') {
    return (account.quotas || []).map(q => ({
      label: minimaxWindowLabel(q),
      quotaName: q.name || null,
      percent: typeof q.usagePercent === 'number' ? q.usagePercent : 0,
      status: q.status || 'healthy',
      resetAt: q.resetAt || null,
    }));
  }
  if (provider === 'alibaba') {
    return (account.quotas || []).map(q => ({
      label: q.displayName || alibabaDisplayNames[q.name] || q.name,
      quotaName: q.name || null,
      percent: typeof q.cardPercent === 'number' ? q.cardPercent : (q.utilization || 0),
      status: q.status || 'healthy',
      resetAt: q.resetsAt || null,
    }));
  }
  const visible = filterCodexQuotasForPlan(account.quotas || [], account.planType);
  return visible.map(q => ({
    label: q.displayName || codexDisplayNames[q.name] || q.name,
    quotaName: q.name,
    percent: typeof q.cardPercent === 'number' ? q.cardPercent : (q.utilization || 0),
    status: q.status || 'healthy',
    resetAt: q.resetsAt || null,
  }));
}

// Build the HTML for a single compact account summary card.
function accountOverviewCardHTML(provider, account, idx) {
  const accountId = account.accountId || account.id || idx + 1;
  const accountName = account.accountName || account.name || `Account ${accountId}`;
  const badge = provider === 'codex' && (account.planLabel || account.planType)
    ? formatCodexPlan(account.planType, account.planLabel) : '';
  const rows = accountOverviewQuotas(provider, account);
  const quotaHTML = rows.length === 0
    ? '<p class="empty-state">No quota data yet.</p>'
    : rows.map(r => {
        const pct = Math.max(0, Math.min(100, r.percent)).toFixed(1);
        const reset = r.resetAt ? formatResetTime(r.resetAt) : '';
        // Surface the Auto-start indicator for Codex windows here too, so the
        // multi-account overview (the default Codex tab) shows it.
        const startBadge = provider === 'codex' ? codexAutoStartBadge(r.quotaName) : '';
        return `<div class="account-overview-quota" data-quota="${escapeHTML(r.quotaName || '')}">
          <div class="aoq-top">
            <span class="aoq-label">${escapeHTML(r.label)}${startBadge}</span>
            <span class="aoq-pct">${pct}%</span>
          </div>
          <div class="progress-bar" role="progressbar" aria-valuenow="${Math.round(r.percent)}" aria-valuemin="0" aria-valuemax="100">
            <div class="progress-fill" style="width: ${pct}%" data-status="${escapeHTML(r.status)}"></div>
          </div>
          ${reset ? `<div class="aoq-reset" data-reset-at="${escapeHTML(r.resetAt)}">${escapeHTML(reset)}</div>` : ''}
        </div>`;
      }).join('');

  return `<article class="account-overview-card" data-account-id="${escapeHTML(accountId)}" data-provider="${escapeHTML(provider)}" role="button" tabindex="0" aria-label="Open ${escapeHTML(accountName)} details">
    <header class="account-overview-header">
      <span class="account-overview-name">${escapeHTML(accountName)}</span>
      ${badge ? `<span class="account-overview-badge">${escapeHTML(badge)}</span>` : ''}
    </header>
    ${provider === 'codex' ? codexUsageSourceNoteHTML(account.usageSourceNote) : ''}
    <div class="account-overview-quotas">${quotaHTML}</div>
    <span class="account-overview-cta">View details &rarr;</span>
  </article>`;
}

// Build one compact, clickable summary card per account in the provider grid.
function renderAccountsOverview(provider, accounts) {
  const container = document.getElementById(`quota-grid-${provider}`);
  if (!container) return;

  if (!Array.isArray(accounts) || accounts.length === 0) {
    container.innerHTML = '<p class="empty-state">No account usage found yet.</p>';
    return;
  }

  container.innerHTML = accounts.map((account, idx) => accountOverviewCardHTML(provider, account, idx)).join('');

  const drill = (accountId) => {
    if (provider === 'minimax') switchMiniMaxAccount(accountId);
    else if (provider === 'alibaba') switchAlibabaAccount(accountId);
    else switchCodexProfile(accountId);
  };
  container.querySelectorAll('.account-overview-card').forEach(card => {
    const accountId = parseInt(card.dataset.accountId, 10);
    card.addEventListener('click', () => drill(accountId));
    card.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); drill(accountId); }
    });
  });
}

// Fetch all accounts for a provider and render the overview cards.
async function fetchAccountsOverview(provider, requestSeq) {
  const endpoint = provider === 'minimax'
    ? `${API_BASE}/api/minimax/accounts/usage`
    : (provider === 'alibaba'
      ? `${API_BASE}/api/alibaba/accounts/usage`
      : `${API_BASE}/api/codex/accounts/usage`);
  try {
    const res = await authFetch(endpoint);
    if (!res.ok) throw new Error('Failed to fetch account usage');
    const data = await res.json();
    const accounts = Array.isArray(data.accounts) ? data.accounts : [];

    requestAnimationFrame(() => {
      if (State.currentRequestSeq !== requestSeq) return;
      if (getCurrentProvider() !== provider) return;
      if (!isAccountsOverviewMode(provider)) return;
      State.accountsOverview = { provider, accounts };
      renderAccountsOverview(provider, accounts);
      setLastUpdated();
      const statusDot = document.getElementById('status-dot');
      if (statusDot) statusDot.classList.remove('stale');
    });
  } catch (err) {
    if (State.currentRequestSeq !== requestSeq) return;
    const statusDot = document.getElementById('status-dot');
    if (statusDot) statusDot.classList.add('stale');
  }
}

// The accounts to combine for the overview tables/chart: prefer the loaded
// usage payload, fall back to the dropdown account lists.
function overviewAccounts(provider) {
  if (State.accountsOverview && State.accountsOverview.provider === provider && State.accountsOverview.accounts.length) {
    return State.accountsOverview.accounts.map(a => ({ id: a.accountId || a.id, name: a.accountName || a.name }));
  }
  if (provider === 'minimax') return (State.minimaxAccounts || []).map(a => ({ id: a.id, name: a.name }));
  if (provider === 'alibaba') return (State.alibabaAccounts || []).map(a => ({ id: a.id, name: a.name }));
  return (State.codexProfiles || []).map(p => ({ id: p.id, name: p.name }));
}

// Distinct colors for account lines on the multi-account chart.
function multiAccountPalette() {
  // A fixed set of visually distinct colors. (Deliberately not derived from the
  // chart CSS tokens + fallback, which overlapped and produced repeated colors.)
  return ['#0D9488', '#F59E0B', '#3B82F6', '#A855F7', '#EF4444', '#10B981', '#EC4899', '#6366F1', '#F97316', '#06B6D4'];
}

// Build the selectable graph windows (e.g. 5-Hour / Weekly) and a per-window
// extractor that pulls one numeric value per history entry for an account.
function buildOverviewWindows(provider, accounts) {
  if (provider === 'minimax') {
    const hasWeekly = accounts.some(a => (a.quotas || []).some(q => q.isWeekly || /^weekly_/.test(q.name || '')));
    const maxOver = (entry, match) => {
      let max = null;
      for (const k of Object.keys(entry)) {
        if (k === 'capturedAt' || !match(k)) continue;
        const v = entry[k];
        if (typeof v === 'number' && (max == null || v > max)) max = v;
      }
      return max;
    };
    const windows = [{ key: '5h', label: '5h Limit', extract: (d) => maxOver(d, k => !k.startsWith('Wkly ')) }];
    if (hasWeekly) windows.push({ key: 'weekly', label: 'Weekly Limit', extract: (d) => maxOver(d, k => k.startsWith('Wkly ')) });
    return windows;
  }
  if (provider === 'alibaba') {
    // Fixed windows; history entries are flat rows keyed by quota name.
    return alibabaQuotaOrder.map((key) => ({
      key,
      label: alibabaDisplayNames[key] || key,
      extract: (d) => (typeof d[key] === 'number' ? d[key] : null),
    }));
  }
  // Codex: one window per distinct quota name across accounts. History entries
  // are keyed by the same normalized quota name.
  const seen = new Map();
  for (const a of accounts) {
    for (const q of filterCodexQuotasForPlan(a.quotas || [], a.planType)) {
      if (!seen.has(q.name)) seen.set(q.name, q.displayName || codexDisplayNames[q.name] || q.name);
    }
  }
  return [...seen.entries()].map(([key, label]) => ({ key, label, extract: (d) => (typeof d[key] === 'number' ? d[key] : null) }));
}

// Dash patterns to distinguish quota windows of the same account on one chart.
const overviewWindowDashes = [[], [6, 4], [2, 3], [8, 3, 2, 3]];

// Draw a single chart with one line per (account × quota window), Anthropic-style
// - every account's 5-Hour and Weekly limits are shown together, no toggle.
async function renderMultiAccountChart(provider, range, requestSeq) {
  const overview = State.accountsOverview && State.accountsOverview.provider === provider
    ? State.accountsOverview : null;
  let accounts = overview ? overview.accounts : [];
  // The cards fetch (fetchAccountsOverview) and this chart run concurrently in
  // refreshAll, so the account list may not be cached yet on first load.
  if (accounts.length === 0) {
    const endpoint = provider === 'minimax'
      ? `${API_BASE}/api/minimax/accounts/usage`
      : (provider === 'alibaba'
        ? `${API_BASE}/api/alibaba/accounts/usage`
        : `${API_BASE}/api/codex/accounts/usage`);
    try {
      const res = await authFetch(endpoint);
      if (res.ok) {
        const d = await res.json();
        accounts = Array.isArray(d.accounts) ? d.accounts : [];
        if (accounts.length) State.accountsOverview = { provider, accounts };
      }
    } catch (e) { /* chart stays empty on failure */ }
  }
  const windows = buildOverviewWindows(provider, accounts);
  if (windows.length === 0 || accounts.length === 0) return;

  const histories = await Promise.all(accounts.map(async (acc) => {
    const accId = acc.accountId || acc.id;
    try {
      const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=${provider}&account=${encodeURIComponent(accId)}`);
      if (!res.ok) return { acc, error: `HTTP ${res.status}`, status: res.status };
      const data = await res.json();
      const bodyError = historyBodyError(provider, data);
      if (bodyError) return { acc, error: bodyError, status: res.status };
      return { acc, data: Array.isArray(data) ? data : [] };
    } catch (e) {
      return { acc, error: e && e.message ? e.message : String(e), status: 0 };
    }
  }));

  if (State.historyRequestSeq !== requestSeq) return;
  if (!isAccountsOverviewMode(provider)) return;

  const failed = histories.find(h => h.error);
  if (failed) {
    warnHistoryFailure(provider, range, failed.error, failed.status);
    markHistoryFailureStale(provider, range, requestSeq, null);
    return;
  }

  const ctx = document.getElementById('usage-chart');
  if (!ctx || typeof Chart === 'undefined') return;
  if (State.chart) { State.chart.destroy(); State.chart = null; }
  Chart.register(crosshairPlugin);

  const colors = getThemeColors();
  const palette = multiAccountPalette();
  // One line per (account, window). Each line gets a distinct color so
  // same-account lines are easy to tell apart; dash style still hints the window.
  const datasets = [];
  let colorIdx = 0;
  histories.forEach((h) => {
    const accName = h.acc.accountName || h.acc.name || `Account ${h.acc.accountId || h.acc.id}`;
    windows.forEach((win, w) => {
      const points = h.data
        .map(d => ({ x: new Date(d.capturedAt), y: win.extract(d) }))
        .filter(p => p.y != null);
      if (points.length === 0) return; // account doesn't have this window
      const color = palette[colorIdx++ % palette.length];
      datasets.push({
        label: windows.length > 1 ? `${accName} · ${win.label}` : accName,
        data: points,
        borderColor: color,
        backgroundColor: 'transparent',
        borderDash: overviewWindowDashes[w % overviewWindowDashes.length],
        fill: false,
        tension: 0.4,
        borderWidth: 2,
        pointRadius: 0,
        pointHoverRadius: 4,
      });
    });
  });

  const rangeKey = String(range).toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';

  State.chart = new Chart(ctx, {
    type: 'line',
    data: { datasets },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      interaction: { mode: 'index', intersect: false },
      plugins: {
        legend: { labels: legendLabelOptions(colors) },
        tooltip: {
          mode: 'index', intersect: false,
          backgroundColor: colors.surfaceContainer || '#1E1E1E',
          titleColor: colors.onSurface || '#E6E1E5',
          bodyColor: colors.text || '#CAC4D0',
          borderColor: colors.outline || '#938F99',
          borderWidth: 1, padding: 12, usePointStyle: true,
          callbacks: {
            label: (c) => c.parsed.y == null ? null : `${c.dataset.label}: ${c.parsed.y.toFixed(1)}%`,
          },
        },
      },
      scales: {
        x: {
          type: 'time',
          time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: 'HH:mm', day: 'MMM d' } },
          grid: { color: colors.grid, drawBorder: false },
          ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' },
        },
        y: {
          min: 0, max: 100,
          grid: { color: colors.grid, drawBorder: false },
          ticks: { color: colors.text, callback: (v) => `${v}%` },
        },
      },
    },
  });
  recordChartRendered(provider, range);
}


// ── Anthropic Session Table Header Updates ──

// Mapping from sorted quota API keys to the 3 positional session columns (sub, search, tool)
// Backend sorts ActiveQuotaNames() alphabetically and maps first 3 to these DB columns.
const anthropicSessionSlots = ['sub', 'search', 'tool'];

function updateAnthropicSessionHeaders() {
  const quotas = State.anthropicSessionQuotas;
  if (!quotas || quotas.length === 0) return;

  for (let i = 0; i < 3; i++) {
    const el = document.getElementById(`anth-session-col-${i}`);
    if (el && quotas[i]) {
      const shortName = anthropicDisplayNames[quotas[i]] || quotas[i];
      // Remove trailing " Limit" for compact table headers
      const label = escapeHTML(shortName.replace(/ Limit$/, ''));
      el.innerHTML = `${label} % <span class="sort-arrow"></span>`;
    }
  }
}

// Get the display label for Anthropic session column by positional index (0, 1, 2)
function getAnthropicSessionLabel(idx) {
  const quotas = State.anthropicSessionQuotas;
  if (quotas && quotas[idx]) {
    const name = anthropicDisplayNames[quotas[idx]] || quotas[idx];
    return name.replace(/ Limit$/, '');
  }
  // Fallback labels if quota data hasn't loaded yet
  const fallbacks = ['5-Hour', 'Weekly', 'Weekly Sonnet'];
  return fallbacks[idx] || `Quota ${idx + 1}`;
}

// ── Deep Insights (Interactive Cards) ──

// Title-specific icons for insight cards (Feather/Lucide style)
const insightTitleIcons = {
  'Avg Cycle Utilization': '<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>', // clock/gauge
  '30-Day Usage': '<rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/>', // calendar
  'Weekly Pace': '<polyline points="23 6 13.5 15.5 8.5 10.5 1 18"/><polyline points="17 6 23 6 23 12"/>', // trending-up
  'Tool Call Share': '<path d="M21.21 15.89A10 10 0 1 1 8 2.83"/><path d="M22 12A10 10 0 0 0 12 2v10z"/>', // pie-chart
  'Session Avg': '<line x1="18" y1="20" x2="18" y2="10"/><line x1="12" y1="20" x2="12" y2="4"/><line x1="6" y1="20" x2="6" y2="14"/>', // bar-chart
  'Coverage': '<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/>', // shield
  'High Variance': '<polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/>', // activity
  'Usage Spread': '<line x1="12" y1="20" x2="12" y2="10"/><line x1="18" y1="20" x2="18" y2="4"/><line x1="6" y1="20" x2="6" y2="16"/>', // bar-chart-2
  'Consistent': '<line x1="5" y1="12" x2="19" y2="12"/>', // minus (steady)
  'Trend': '<polyline points="23 6 13.5 15.5 8.5 10.5 1 18"/><polyline points="17 6 23 6 23 12"/>', // trending-up
  'Getting Started': '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>', // info
  // Anthropic usage insights
  '5-hour window': '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>', // clock
  'Weekly limit': '<rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/>', // calendar
  '5-hour windows this week': '<line x1="18" y1="20" x2="18" y2="10"/><line x1="12" y1="20" x2="12" y2="4"/><line x1="6" y1="20" x2="6" y2="14"/>', // bar-chart
  // Z.ai-specific insight icons
  'Token Budget': '<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>', // clock/gauge
  'Token Rate': '<polyline points="23 6 13.5 15.5 8.5 10.5 1 18"/><polyline points="17 6 23 6 23 12"/>', // trending-up
  'Projected Usage': '<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/>', // shield
  'Tool Breakdown': '<path d="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"/>', // wrench
  'Time Budget': '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>', // clock
  '24h Trend': '<polyline points="23 6 13.5 15.5 8.5 10.5 1 18"/><polyline points="17 6 23 6 23 12"/>', // trending-up
  '7-Day Usage': '<rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/>', // calendar
  'Plan Capacity': '<path d="M2 20h.01"/><path d="M7 20v-4"/><path d="M12 20v-8"/><path d="M17 20V8"/><path d="M22 4v16"/>', // signal/tiers
  'Tokens Per Call': '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>', // layers
  'Top Tool': '<polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>', // star
};

// Quota-type icons (used for live quota insight cards)
const quotaIcons = {
  subscription: '<rect x="3" y="3" width="18" height="18" rx="2"/><path d="M3 9h18M9 21V9"/>', // credit-card/subscription
  search: '<circle cx="11" cy="11" r="8"/><path d="M21 21l-4.35-4.35"/>', // search
  toolCalls: '<path d="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"/>', // wrench
  tokensLimit: '<path d="M12 2L2 7l10 5 10-5-10-5zM2 17l10 5 10-5M2 12l10 5 10-5"/>', // layers
  timeLimit: '<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>', // clock
  session: '<line x1="18" y1="20" x2="18" y2="10"/><line x1="12" y1="20" x2="12" y2="4"/><line x1="6" y1="20" x2="6" y2="14"/>', // bar-chart
};

// Severity fallback icons
const insightIcons = {
  positive: '<path d="M20 6L9 17l-5-5"/>',
  warning: '<path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0zM12 9v4M12 17h.01"/>',
  negative: '<circle cx="12" cy="12" r="10"/><path d="M15 9l-6 6M9 9l6 6"/>',
  info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>'
};

async function fetchDeepInsights() {
  const provider = getCurrentProvider();
  if (provider === 'api-integrations') {
    renderAPIIntegrationsInsights();
    return;
  }
  // Per-account insights don't apply to the aggregate all-accounts overview.
  if (isAccountsOverviewMode(provider)) return;
  const requestProvider = provider;
  const requestAccount = requestAccountFor(requestProvider);
  const requestRange = State.insightsRange;
  const requestSeq = (State.insightsRequestSeq || 0) + 1;
  State.insightsRequestSeq = requestSeq;
  const panel = document.querySelector('.insights-panel');
  const statsEl = document.getElementById('insights-stats');
  const cardsEl = document.getElementById('insights-cards');
  if (provider !== 'both' && !cardsEl) return;

  // Render range selector pills in the insights header (once)
  if (provider !== 'both') {
    renderInsightsRangePills(provider);
  }

  try {
    const res = await authFetch(`${API_BASE}/api/insights?${providerParam()}&range=${requestRange}`);
    if (!res.ok) throw new Error('Failed to fetch insights');
    const data = await res.json();

    if (State.insightsRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (requestAccountChanged(requestProvider, requestAccount)) return;
    if (State.insightsRange !== requestRange) return;

    if (requestProvider === 'both') {
      State.allProvidersInsights = data;
      renderAllProvidersView();
      return;
    } else {
      // Single provider mode
      let allStats = data.stats || [];
      let allInsights = data.insights || [];

      allStats = getSingleViewInsightStats(requestProvider, allStats);
      allInsights = getSingleViewInsightCards(requestProvider, allInsights);

      // Filter out hidden insights
      const expandedHidden = expandCorrelatedKeys(State.hiddenInsights);
      allInsights = allInsights.filter(i => !i.key || !expandedHidden.has(i.key));

      // Render stats
      if (statsEl) {
        statsEl.innerHTML = allStats.length > 0 ? allStats.map(s =>
          (s.metric || s.severity || s.desc)
            ? buildEnrichedStatHTML(s)
            : `<div class="insight-stat">
                ${insightStatValueHTML(s.value)}
                <div class="insight-stat-label">${escapeHTML(s.label)}</div>
                ${s.sublabel ? `<div class="insight-stat-sublabel">${escapeHTML(s.sublabel)}</div>` : ''}
              </div>`
        ).join('') : '';
        statsEl.querySelectorAll('.insight-card').forEach(card => {
          attachInsightCardEvents(card, statsEl);
        });
        statsEl.querySelectorAll('.insight-eye-btn').forEach(btn => {
          btn.addEventListener('click', (e) => {
            e.stopPropagation();
            toggleInsightVisibility(btn.dataset.key);
          });
        });
      }

      // Render insight cards
      renderInsightCards(cardsEl, allInsights);
    }

    // Render hidden insights badge
    renderHiddenInsightsBadge();
  } catch (err) {
    // insights fetch error - panel shows fallback state
    if (State.insightsRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (requestProvider === 'both') return;
    if (statsEl) statsEl.innerHTML = '';
    cardsEl.innerHTML = '<p class="insight-text">Unable to load insights.</p>';
  }
}

function ensureAPIIntegrationsInsightsControls() {
  const header = document.querySelector('#api-integrations-recent-insights-panel .section-header');
  if (!header || header.querySelector('.api-integrations-insights-controls')) return;

  const controls = document.createElement('div');
  controls.className = 'api-integrations-insights-controls';
  controls.innerHTML = `
    <span class="api-integrations-insights-controls-label">Active Window</span>
    <select class="page-size-select" id="api-integrations-active-window-select" aria-label="Active API integrations window">
      <option value="24h">24h</option>
      <option value="3d">3d</option>
      <option value="8d">8d</option>
      <option value="30d">30d</option>
    </select>
  `;
  const select = controls.querySelector('#api-integrations-active-window-select');
  if (select) {
    select.value = State.apiIntegrationsActiveWindow || '8d';
    select.addEventListener('change', () => {
      State.apiIntegrationsActiveWindow = select.value || '8d';
      saveAPIIntegrationsActiveWindow(State.apiIntegrationsActiveWindow);
      renderAPIIntegrationsInsights();
    });
  }
  header.appendChild(controls);
}

function renderAPIIntegrationsInsights() {
  const allTimeEl = document.getElementById('api-integrations-all-time-stats');
  const recentEl = document.getElementById('api-integrations-recent-stats');
  if (!allTimeEl || !recentEl || getCurrentProvider() !== 'api-integrations') return;

  ensureAPIIntegrationsInsightsControls();

  const entries = getAPIIntegrationEntries();
  const history = State.apiIntegrationsHistory || {};
  if (entries.length === 0) {
    allTimeEl.innerHTML = '<p class="insight-text">Run your integrations to populate all-time totals here.</p>';
    recentEl.innerHTML = '<p class="insight-text">Recent activity appears here after data is ingested.</p>';
    return;
  }

  const now = Date.now();
  const activeWindowMs = parseAPIIntegrationsWindow();
  const activeThreshold = now - activeWindowMs;

  const totals = entries.reduce((acc, entry) => {
    acc.inputTokens += Number(entry.promptTokens || 0);
    acc.outputTokens += Number(entry.completionTokens || 0);
    acc.totalTokens += Number(entry.totalTokens || 0);
    acc.requestCount += Number(entry.requestCount || 0);
    const lastCapturedAt = entry.lastCapturedAt ? Date.parse(entry.lastCapturedAt) : NaN;
    if (Number.isFinite(lastCapturedAt) && lastCapturedAt >= activeThreshold) {
      acc.activeIntegrations += 1;
    }
    return acc;
  }, {
    inputTokens: 0,
    outputTokens: 0,
    totalTokens: 0,
    requestCount: 0,
    activeIntegrations: 0,
  });

  let recentInputTokens = 0;
  let recentOutputTokens = 0;
  let recentRequestCount = 0;
  let recentWindowTokens = 0;
  let firstHalfTokens = 0;
  let secondHalfTokens = 0;
  let busiestRecentIntegration = null;
  let busiestRecentTokens = -1;
  Object.entries(history).forEach(([integrationName, rows]) => {
    const typedRows = Array.isArray(rows) ? rows : [];
    if (typedRows.length === 0) return;
    const halfIndex = Math.ceil(typedRows.length / 2);
    let integrationRecentTokens = 0;
    typedRows.forEach((row, index) => {
      const value = Number(row.totalTokens || 0);
      const inputValue = Number(row.promptTokens || 0);
      const outputValue = Number(row.completionTokens || 0);
      const requestValue = Number(row.requestCount || 0);
      recentWindowTokens += value;
      recentInputTokens += inputValue;
      recentOutputTokens += outputValue;
      recentRequestCount += requestValue;
      integrationRecentTokens += value;
      if (index < halfIndex) {
        firstHalfTokens += value;
      } else {
        secondHalfTokens += value;
      }
    });
    if (integrationRecentTokens > busiestRecentTokens) {
      busiestRecentTokens = integrationRecentTokens;
      busiestRecentIntegration = integrationName;
    }
  });

  const totalProviders = new Set(entries.flatMap((entry) =>
    (Array.isArray(entry.providers) ? entry.providers : []).map((provider) => provider.provider).filter(Boolean)
  ));
  const avgTokensPerCall = totals.requestCount > 0 ? totals.totalTokens / totals.requestCount : 0;
  const trendDelta = secondHalfTokens - firstHalfTokens;
  const trendPct = firstHalfTokens > 0 ? (trendDelta / firstHalfTokens) * 100 : 0;
  const recentAvgTokensPerCall = recentRequestCount > 0 ? recentWindowTokens / recentRequestCount : 0;

  allTimeEl.innerHTML = [
    { label: 'Tracked Integrations', value: formatNumber(entries.length), sublabel: 'Integrations seen since records started' },
    { label: 'Providers', value: formatNumber(totalProviders.size), sublabel: 'Distinct providers across all integrations' },
    { label: 'Total Tokens', value: formatNumber(totals.totalTokens), sublabel: 'Accumulated token volume' },
    { label: 'Input Tokens', value: formatNumber(totals.inputTokens), sublabel: 'Prompt-side tokens across all time' },
    { label: 'Output Tokens', value: formatNumber(totals.outputTokens), sublabel: 'Completion-side tokens across all time' },
    { label: 'API Calls', value: formatNumber(totals.requestCount), sublabel: 'Recorded requests since this dataset started' },
    { label: 'Average Tokens per Call', value: avgTokensPerCall > 0 ? formatNumber(avgTokensPerCall.toFixed(1)) : '0.0', sublabel: 'Average request size across all recorded calls' },
  ].map((stat) => `
    <div class="insight-stat">
      ${insightStatValueHTML(stat.value)}
      <div class="insight-stat-label">${stat.label}</div>
      <div class="insight-stat-sublabel">${stat.sublabel}</div>
    </div>
  `).join('');

  recentEl.innerHTML = [
    { label: `Active Integrations (${State.apiIntegrationsActiveWindow})`, value: formatNumber(totals.activeIntegrations), sublabel: 'Integrations used inside the active window' },
    { label: 'Tokens in Visible Range', value: formatNumber(recentWindowTokens), sublabel: 'Total token volume in the selected chart range' },
    { label: 'Input Tokens in Range', value: formatNumber(recentInputTokens), sublabel: 'Prompt-side tokens in the selected range' },
    { label: 'Output Tokens in Range', value: formatNumber(recentOutputTokens), sublabel: 'Completion-side tokens in the selected range' },
    { label: 'API Calls in Range', value: formatNumber(recentRequestCount), sublabel: 'Recorded requests in the selected chart range' },
    { label: 'Usage Change vs Earlier Half', value: `${trendDelta >= 0 ? '+' : '-'}${Math.abs(trendPct).toFixed(1)}%`, sublabel: `Compared with the earlier half of the visible window (${trendDelta >= 0 ? 'up' : 'down'} ${formatNumber(Math.abs(trendDelta))} tokens)` },
    { label: 'Average Tokens per Call in Range', value: recentAvgTokensPerCall > 0 ? formatNumber(recentAvgTokensPerCall.toFixed(1)) : '0.0', sublabel: 'Average request size inside the visible window' },
    { label: 'Busiest Integration in Range', value: busiestRecentIntegration || '--', sublabel: busiestRecentTokens > 0 ? `${formatNumber(busiestRecentTokens)} tokens in the selected range` : 'Waiting for more recent activity' },
  ].map((stat) => `
    <div class="insight-stat">
      ${insightStatValueHTML(stat.value)}
      <div class="insight-stat-label">${stat.label}</div>
      <div class="insight-stat-sublabel">${stat.sublabel}</div>
    </div>
  `).join('');
}

// Providers whose insights read history over the chosen range. Every other
// provider's insights describe the current cycle only, so the 1d/7d/30d
// buttons would change nothing there and are hidden. Keep in step with the
// insight builders in handlers.go that use rangeDur.
const INSIGHTS_RANGE_PROVIDERS = new Set(['synthetic', 'copilot', 'antigravity', 'minimax']);

function renderInsightsRangePills(provider) {
  const header = document.querySelector('.insights-panel .section-header');
  if (!header) return;
  const existing = header.querySelector('.insights-range-selector');
  if (existing) {
    existing.hidden = !INSIGHTS_RANGE_PROVIDERS.has(provider);
    return;
  }

  const selector = document.createElement('div');
  selector.hidden = !INSIGHTS_RANGE_PROVIDERS.has(provider);
  selector.className = 'range-selector insights-range-selector';
  selector.setAttribute('role', 'group');
  selector.setAttribute('aria-label', 'Insights time range');

  const ranges = [
    { value: '1d', label: '1d' },
    { value: '7d', label: '7d' },
    { value: '30d', label: '30d' },
  ];

  selector.innerHTML = ranges.map(r =>
    `<button class="range-btn ${r.value === State.insightsRange ? 'active' : ''}" data-insights-range="${r.value}">${r.label}</button>`
  ).join('');

  selector.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-insights-range]');
    if (!btn) return;
    State.insightsRange = btn.dataset.insightsRange;
    selector.querySelectorAll('.range-btn').forEach(b => b.classList.remove('active'));
    btn.classList.add('active');
    fetchDeepInsights();
  });

  header.appendChild(selector);
}

function renderBothInsights(data, statsEl, cardsEl) {
  // Clear the single-mode containers
  if (statsEl) statsEl.innerHTML = '';

  const expandedHidden = expandCorrelatedKeys(State.hiddenInsights);
  const activeProviders = new Set(getBothViewProviders());

  const renderProviderBox = (providerKey, label, payload) => {
    if (!payload) return '';
    const providerStats = payload.stats || [];
    const providerInsights = (payload.insights || []).filter(i => !i.key || !expandedHidden.has(i.key));
    return `<div class="provider-insights-box" data-provider="${escapeHTML(providerKey)}">
      <h4 class="provider-insights-label">${escapeHTML(label)}</h4>
      <div class="insights-stats">${providerStats.map(s =>
        `<div class="insight-stat">
          ${insightStatValueHTML(s.value)}
          <div class="insight-stat-label">${escapeHTML(s.label)}</div>
          ${s.sublabel ? `<div class="insight-stat-sublabel">${escapeHTML(s.sublabel)}</div>` : ''}
        </div>`
      ).join('')}</div>
      <div class="insights-cards">${buildInsightCardsHTML(providerInsights)}</div>
    </div>`;
  };

  let html = '';

  if (activeProviders.has('synthetic') && data.synthetic) {
    html += renderProviderBox('synthetic', 'Synthetic', data.synthetic);
  }

  if (activeProviders.has('zai') && data.zai) {
    html += renderProviderBox('zai', 'Z.ai', data.zai);
  }

  if (activeProviders.has('anthropic') && data.anthropic) {
    html += renderProviderBox('anthropic', 'Anthropic', data.anthropic);
  }

  if (activeProviders.has('copilot') && data.copilot) {
    html += renderProviderBox('copilot', 'Copilot <span class="beta-badge">Beta</span>', data.copilot);
  }

	if (activeProviders.has('antigravity') && data.antigravity) {
		html += renderProviderBox('antigravity', 'Antigravity', data.antigravity);
	}

	if (activeProviders.has('minimax') && data.minimax) {
		html += renderProviderBox('minimax', 'MiniMax', data.minimax);
	}

	if (activeProviders.has('gemini') && data.gemini) {
		html += renderProviderBox('gemini', 'Gemini', data.gemini);
	}

	if (activeProviders.has('codex')) {
    if (Array.isArray(data.codexAccounts) && data.codexAccounts.length > 0) {
      data.codexAccounts.forEach(acc => {
        const label = `Codex · ${acc.accountName || `Account ${acc.accountId || ''}`.trim()}`;
        html += renderProviderBox('codex', label, acc);
      });
    } else if (data.codex) {
      html += renderProviderBox('codex', 'Codex', data.codex);
    }
  }

  cardsEl.innerHTML = html || '<p class="insight-text">No insights available.</p>';

  // Attach events to all insight cards within both boxes
  cardsEl.querySelectorAll('.insight-card').forEach(card => {
    attachInsightCardEvents(card, cardsEl);
  });
  cardsEl.querySelectorAll('.insight-eye-btn').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      toggleInsightVisibility(btn.dataset.key);
    });
  });
}

// insightStatValueHTML renders a stat value that stays inside its card: long
// strings (for example a provider account name) get a smaller class so they
// ellipsize instead of overlapping the neighbouring stat, and the full value
// is always available through the title tooltip.
function insightStatValueHTML(value) {
  const text = value == null ? '' : String(value);
  const isLong = text.length > 12;
  return `<div class="insight-stat-value${isLong ? ' is-long' : ''}" title="${escapeHTML(text)}">${escapeHTML(text)}</div>`;
}

// Insight cards: the header is the expand/collapse control and the hide (eye)
// button is its sibling, never its descendant, so neither interactive element
// nests inside the other. A collapsed detail stays aria-hidden.
let insightDetailSeq = 0;

function nextInsightDetailId() {
  insightDetailSeq += 1;
  return `insight-detail-${insightDetailSeq}`;
}

function insightToggleAttrs(detailId) {
  return ` role="button" tabindex="0" aria-expanded="false" aria-controls="${detailId}"`;
}

function setInsightCardExpanded(card, expanded) {
  card.classList.toggle('expanded', expanded);
  card.querySelector('.insight-card-header[aria-expanded]')?.setAttribute('aria-expanded', String(expanded));
  card.querySelector('.insight-card-detail')?.setAttribute('aria-hidden', String(!expanded));
}

function buildEnrichedStatHTML(s) {
  const icon = insightIcons[s.severity] || insightIcons.info;
  const hideBtn = s.key ? `<button class="insight-eye-btn" data-key="${escapeHTML(s.key)}" aria-label="Hide this insight" title="Hide this insight">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"/><circle cx="12" cy="12" r="3"/></svg>
    </button>` : '';
  const chevron = s.desc ? `<svg class="insight-card-chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M6 9l6 6 6-6"/></svg>` : '';
  const displayMetric = s.metric || s.value || '--';
  const detailId = s.desc ? nextInsightDetailId() : '';
  return `<article class="insight-card severity-${escapeHTML(s.severity || 'info')}" data-key="${escapeHTML(s.key || '')}">
    <div class="insight-card-header"${detailId ? insightToggleAttrs(detailId) : ''}>
      <svg class="insight-card-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
      <span class="insight-card-title">${escapeHTML(s.label)}</span>
      <span class="insight-card-values">
        <span class="insight-card-metric">${escapeHTML(displayMetric)}</span>
        ${s.sublabel ? `<span class="insight-card-sublabel">${escapeHTML(s.sublabel)}</span>` : ''}
      </span>
      ${chevron}
    </div>
    ${hideBtn}
    ${s.desc ? `<div class="insight-card-detail" id="${detailId}" aria-hidden="true"><div class="insight-card-desc">${escapeHTML(s.desc)}</div></div>` : ''}
  </article>`;
}

function buildInsightCardsHTML(insights) {
  if (insights.length === 0) return '<p class="insight-text">Keep tracking to see deep analytics.</p>';
  return insights.map((i, idx) => {
    const icon = insightTitleIcons[i.title] || (i.quotaType && quotaIcons[i.quotaType]) || insightIcons[i.severity] || insightIcons.info;
    const hideBtn = i.key ? `<button class="insight-eye-btn" data-key="${escapeHTML(i.key)}" aria-label="Hide this insight" title="Hide this insight">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"/><circle cx="12" cy="12" r="3"/></svg>
      </button>` : '';
    const detailId = nextInsightDetailId();
    return `<article class="insight-card severity-${escapeHTML(i.severity || 'info')}" data-insight-idx="${idx}" data-key="${escapeHTML(i.key || '')}">
      <div class="insight-card-header"${insightToggleAttrs(detailId)}>
        <svg class="insight-card-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
        <span class="insight-card-title">${escapeHTML(i.title)}</span>
        ${i.metric || i.sublabel ? `<span class="insight-card-values">${i.metric ? `<span class="insight-card-metric">${escapeHTML(i.metric)}</span>` : ''}${i.sublabel ? `<span class="insight-card-sublabel">${escapeHTML(i.sublabel)}</span>` : ''}</span>` : ''}
        <svg class="insight-card-chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M6 9l6 6 6-6"/></svg>
      </div>
      ${hideBtn}
      <div class="insight-card-detail" id="${detailId}" aria-hidden="true">
        <div class="insight-card-desc">${escapeHTML(i.description)}</div>
      </div>
    </article>`;
  }).join('');
}

// Insight lists show the first INSIGHT_LIST_VISIBLE rows and put the rest
// behind a labelled disclosure. An opened list stays open across the
// auto-refresh re-render; listKey names the list (provider, account box).
const INSIGHT_LIST_VISIBLE = 6;
const expandedInsightLists = new Set();

function applyInsightDisclosure(list, listKey) {
  list.querySelector(':scope > .insights-more-btn')?.remove();
  const cards = [...list.querySelectorAll(':scope > .insight-card')];
  const extra = cards.length - INSIGHT_LIST_VISIBLE;
  if (extra <= 0) return;
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'insights-more-btn';
  const apply = (open) => {
    cards.slice(INSIGHT_LIST_VISIBLE).forEach(card => {
      if (open) card.removeAttribute('data-overflow');
      else card.setAttribute('data-overflow', 'hidden');
    });
    btn.setAttribute('aria-expanded', String(open));
    btn.textContent = open ? 'Show fewer' : `Show ${extra} more`;
  };
  btn.addEventListener('click', () => {
    const open = btn.getAttribute('aria-expanded') !== 'true';
    if (open) expandedInsightLists.add(listKey);
    else expandedInsightLists.delete(listKey);
    apply(open);
  });
  apply(expandedInsightLists.has(listKey));
  list.appendChild(btn);
}

function insightListKey(provider) {
  return provider === 'codex' ? `codex:${State.codexAccount || ''}` : provider;
}

function renderInsightCards(container, insights) {
  if (insights.length > 0) {
    container.innerHTML = buildInsightCardsHTML(insights);
    container.querySelectorAll('.insight-card').forEach(card => {
      attachInsightCardEvents(card, container);
    });
    applyInsightDisclosure(container, insightListKey(getCurrentProvider()));
    container.querySelectorAll('.insight-eye-btn').forEach(btn => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        toggleInsightVisibility(btn.dataset.key);
      });
    });
  } else {
    container.innerHTML = '<p class="insight-text">Keep tracking to see deep analytics.</p>';
  }
}

function attachInsightCardEvents(card, container) {
  const toggle = (e) => {
    if (e.target.closest('.insight-eye-btn')) return;
    const wasExpanded = card.classList.contains('expanded');
    // Only collapse siblings within the same parent container
    const parent = card.closest('.insights-cards') || container;
    parent.querySelectorAll('.insight-card.expanded').forEach(c => setInsightCardExpanded(c, false));
    if (!wasExpanded) setInsightCardExpanded(card, true);
  };
  card.addEventListener('click', toggle);
  card.querySelector('.insight-card-header[role="button"]')?.addEventListener('keydown', e => {
    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(e); }
  });
}

// ── Hidden Insights Badge ──

function renderHiddenInsightsBadge() {
  const panel = document.querySelector('.insights-panel');
  if (!panel) return;

  // Remove existing badge
  const existing = panel.querySelector('.hidden-insights-badge');
  if (existing) existing.remove();

  const hiddenCount = State.hiddenInsights.size;
  if (hiddenCount === 0) return;

  const badge = document.createElement('div');
  badge.className = 'hidden-insights-badge';
  badge.innerHTML = `
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" class="hidden-badge-icon">
      <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94"/>
      <path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19"/>
      <line x1="1" y1="1" x2="23" y2="23"/>
    </svg>
    <span>${hiddenCount} hidden</span>
    <button class="hidden-badge-show" title="Show all hidden insights">Show all</button>
  `;

  badge.querySelector('.hidden-badge-show').addEventListener('click', async () => {
    State.hiddenInsights.clear();
    await saveHiddenInsights();
    fetchDeepInsights();
  });

  // Insert after section header
  const header = panel.querySelector('.section-header');
  if (header) {
    header.after(badge);
  } else {
    panel.prepend(badge);
  }
}

// ── Chart: Crosshair Plugin ──

const crosshairPlugin = {
  id: 'crosshair',
  afterDraw(chart, args, options) {
    const { ctx, chartArea, tooltip } = chart;
    if (!tooltip || !tooltip.opacity || tooltip.dataPoints.length === 0) return;
    const x = tooltip.dataPoints[0].element.x;
    ctx.save();
    ctx.beginPath();
    ctx.setLineDash([4, 4]);
    ctx.strokeStyle = getComputedStyle(document.documentElement).getPropertyValue('--border-default').trim() || '#E5E7EB';
    ctx.lineWidth = 1;
    ctx.moveTo(x, chartArea.top);
    ctx.lineTo(x, chartArea.bottom);
    ctx.stroke();
    ctx.restore();
  }
};

// ── Chart Init & Update ──

// Chart.js draws a point-style legend marker with radius boxHeight * sqrt(2) / 2,
// and boxHeight defaults to the font size (12px), so with boxWidth 8 the circle
// was ~17px wide in an 8px slot and ran into its label. boxHeight 6 keeps the
// circle inside the box, which leaves Chart.js's half-font gap before the text;
// padding spaces the items apart.
function legendLabelOptions(colors) {
  return { color: colors.text, usePointStyle: true, boxWidth: 8, boxHeight: 6, padding: 16 };
}

// Axis maxima Chart.js can split into even ticks: with its default 10 spaces it
// steps by niceNum(max / 10) (1, 2 or 5 x 10^n), so 75 ends 0..70 then a stray 75.
const NICE_AXIS_STEPS = [1, 1.2, 1.4, 1.6, 1.8, 2, 2.5, 3, 3.5, 4, 4.5, 5, 6, 7, 8, 9, 10];

function niceAxisMax(value) {
  const magnitude = 10 ** Math.floor(Math.log10(value));
  const step = NICE_AXIS_STEPS.find(s => s * magnitude >= value - 1e-9) || 10;
  return Number((step * magnitude).toPrecision(12));
}

function computeYMax(datasets, chart, options = {}) {
  // Filter out hidden datasets - check both ds.hidden and chart metadata visibility
  const visibleDatasets = datasets.filter((ds, i) => {
    if (ds.hidden) return false;
    if (chart && chart.getDatasetMeta(i).hidden) return false;
    return ds.data && ds.data.length > 0;
  });

  const cap = options.cap === false ? Number.POSITIVE_INFINITY : 100;

  // If no visible datasets, return default 10%
  if (visibleDatasets.length === 0) return 10;

  let maxVal = 0;
  visibleDatasets.forEach(ds => {
    ds.data.forEach(v => {
      // Handle both {x, y} objects and raw numbers
      const val = typeof v === 'number' ? v : (v && typeof v.y === 'number' ? v.y : 0);
      if (val > maxVal) maxVal = val;
    });
  });
  
  // If max is 0 or very low, show up to 10% to give visual context
  if (maxVal <= 0) return 10;
  if (maxVal < 5) return 10;
  
  // Add 30% headroom above the max value for better visualization, then round
  // up to a maximum the axis divides into even ticks.
  const paddedMax = maxVal * 1.3;
  const yMax = Math.min(Math.max(niceAxisMax(paddedMax), 10), cap);

  return yMax;
}

function initChart() {
  if (getCurrentProvider() === 'both') return; // Both mode uses dual charts
  const ctx = document.getElementById('usage-chart');
  if (!ctx || typeof Chart === 'undefined') return;

  Chart.register(crosshairPlugin);

  const colors = getThemeColors();

  // Map dataset indices to quota types for visibility toggle
  const provider = getCurrentProvider();
  let defaultDatasets;
  if (provider === 'api-integrations') {
    defaultDatasets = [];
  } else if (provider === 'antigravity') {
    defaultDatasets = []; // Antigravity datasets are dynamic - populated when history data arrives
  } else if (provider === 'minimax') {
    defaultDatasets = []; // MiniMax datasets are dynamic - populated when history data arrives
  } else if (provider === 'gemini') {
    defaultDatasets = []; // Gemini datasets are dynamic - populated when history data arrives
  } else if (provider === 'cursor') {
    defaultDatasets = []; // Cursor datasets are dynamic - populated when history data arrives
  } else if (provider === 'openrouter') {
    defaultDatasets = []; // OpenRouter datasets are dynamic - populated when history data arrives
  } else if (provider === 'grok') {
    defaultDatasets = []; // Grok datasets are dynamic - populated when history data arrives
  } else if (provider === 'kimi') {
    defaultDatasets = []; // Kimi datasets are dynamic - populated when history data arrives
  } else if (provider === 'mistral') {
    defaultDatasets = [];
  } else if (provider === 'opencode') {
    defaultDatasets = []; // OpenCode datasets are dynamic
  } else if (provider === 'ollama') {
    defaultDatasets = []; // Ollama datasets are dynamic
  } else if (provider === 'zenmux' || provider === 'commandcode' || provider === 'litellm') {
    defaultDatasets = []; // Command Code datasets are dynamic (five_hour/weekly/monthly)
  } else if (provider === 'alibaba') {
    defaultDatasets = []; // Alibaba datasets are dynamic (five_hour/weekly/monthly)
  } else if (isBalanceProvider(provider)) {
    defaultDatasets = []; // Balance datasets are built when history data arrives
  } else if (provider === 'zai') {
    defaultDatasets = [
      { label: zaiQuotaLabel('tokensLimit', 'Tokens Limit'), data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-subscription').trim() || '#0D9488', backgroundColor: 'rgba(13, 148, 136, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('tokensLimit') },
      { label: zaiQuotaLabel('timeLimit', 'Time Limit'), data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-search').trim() || '#F59E0B', backgroundColor: 'rgba(245, 158, 11, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('timeLimit') },
      { label: 'Tool Calls', data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', backgroundColor: 'rgba(59, 130, 246, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('toolCalls') }
    ];
  } else {
    defaultDatasets = [
      { label: 'Subscription', data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-subscription').trim() || '#0D9488', backgroundColor: 'rgba(13, 148, 136, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('subscription') },
      { label: 'Search', data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-search').trim() || '#F59E0B', backgroundColor: 'rgba(245, 158, 11, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('search') },
      { label: 'Tool Calls', data: [], borderColor: getComputedStyle(document.documentElement).getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', backgroundColor: 'rgba(59, 130, 246, 0.06)', fill: true, tension: 0.4, borderWidth: 2, pointRadius: 0, pointHoverRadius: 4, hidden: State.hiddenQuotas.has('toolCalls') }
    ];
  }
  const quotaMap = provider === 'zai'
    ? ['tokensLimit', 'timeLimit', 'toolCalls']
    : provider === 'minimax'
      ? []
    : provider === 'gemini'
      ? []
    : provider === 'cursor'
      ? []
    : provider === 'openrouter'
      ? []
    : provider === 'grok'
      ? []
    : provider === 'kimi'
      ? []
    : provider === 'mistral'
      ? []
    : provider === 'opencode'
      ? []
    : provider === 'ollama'
      ? []
    : isBalanceProvider(provider)
      ? []
    : provider === 'api-integrations'
      ? []
    : ['subscription', 'search', 'toolCalls'];

  const isAPIIntegrations = provider === 'api-integrations';
  const isBalance = isBalanceProvider(provider);
  State.chart = new Chart(ctx, {
    type: 'line',
    data: {
      labels: [],
      datasets: defaultDatasets
    },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      interaction: { mode: 'index', intersect: false },
      plugins: {
        legend: {
          labels: legendLabelOptions(colors),
          onClick: function(e, legendItem, legend) {
            // Default toggle behavior
            const index = legendItem.datasetIndex;
            const ci = legend.chart;
            const meta = ci.getDatasetMeta(index);
            meta.hidden = meta.hidden === null ? !ci.data.datasets[index].hidden : null;
            ci.update('none');
            // Recalculate Y-axis based on visible datasets
            State.chartYMax = computeYMax(ci.data.datasets, ci, isBalance ? { cap: false } : {});
            ci.options.scales.y.max = State.chartYMax;
            ci.update();
          }
        },
        tooltip: {
          mode: 'index',
          intersect: false,
          backgroundColor: colors.surfaceContainer || '#1E1E1E',
          titleColor: colors.onSurface || '#E6E1E5',
          bodyColor: colors.text || '#CAC4D0',
          borderColor: colors.outline || '#938F99',
          borderWidth: 1,
          padding: 12,
          displayColors: true,
          usePointStyle: true,
          callbacks: {
            label: function(ctx) {
              if (ctx.parsed.y == null) return null;
              if (isAPIIntegrations) {
                const metric = State.apiIntegrationsSelectedMetric || 'tokenPerCall';
                if (metric === 'totalCostUsd') {
                  return `${ctx.dataset.label}: ${formatCurrencyUSD(Number(ctx.parsed.y || 0))}`;
                }
                if (metric === 'tokenPerCall') {
                  return `${ctx.dataset.label}: ${formatNumber(Number(ctx.parsed.y || 0).toFixed(1))} tokens/call`;
                }
                return `${ctx.dataset.label}: ${formatNumber(Number(ctx.parsed.y || 0))}`;
              }
              if (isBalance) {
                return `${ctx.dataset.label}: ${formatBalanceAmount(ctx.parsed.y, State.balanceCurrency)}`;
              }
              return `${ctx.dataset.label}: ${ctx.parsed.y.toFixed(1)}%`;
            }
          }
        }
      },
      scales: {
        x: {
          type: 'time',
          time: { unit: 'hour', displayFormats: { minute: 'HH:mm', hour: 'HH:mm', day: 'MMM d' } },
          grid: { color: colors.grid, drawBorder: false },
          ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' }
        },
        y: {
          grid: { color: colors.grid, drawBorder: false },
          ticks: {
            color: colors.text,
            callback: v => isAPIIntegrations
              ? ((State.apiIntegrationsSelectedMetric || 'tokenPerCall') === 'totalCostUsd'
                ? formatCurrencyUSD(Number(v || 0))
                : ((State.apiIntegrationsSelectedMetric || 'tokenPerCall') === 'tokenPerCall'
                  ? formatNumber(Number(v || 0).toFixed(1))
                  : formatNumber(Number(v || 0))))
              : (isBalance ? formatBalanceAmount(v, State.balanceCurrency) : v + '%')
          },
          title: {
            display: isAPIIntegrations,
            text: isAPIIntegrations ? 'Tokens per Call' : '',
            color: colors.text,
          },
          min: 0,
          max: State.chartYMax
        }
      }
    }
  });
}

function updateChartTheme() {
  if (getCurrentProvider() === 'api-integrations') {
    fetchHistory(State.currentRange || '6h');
    return;
  }
  if (getCurrentProvider() === 'both') {
    // Re-render both-mode provider cards so Chart.js picks up updated theme tokens.
    if (State.allProvidersCurrent || State.allProvidersInsights || State.allProvidersHistory) {
      renderAllProvidersView();
    } else {
      fetchHistory();
    }
    return;
  }
  if (!State.chart) return;
  const colors = getThemeColors();
  const style = getComputedStyle(document.documentElement);

  // Update line colors for theme
  const chartColors = [
    style.getPropertyValue('--chart-subscription').trim() || '#0D9488',
    style.getPropertyValue('--chart-search').trim() || '#F59E0B',
    style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6'
  ];
  State.chart.data.datasets.forEach((ds, i) => {
    if (chartColors[i]) ds.borderColor = chartColors[i];
  });

  State.chart.options.scales.x.grid.color = colors.grid;
  State.chart.options.scales.x.ticks.color = colors.text;
  State.chart.options.scales.y.grid.color = colors.grid;
  State.chart.options.scales.y.ticks.color = colors.text;
  State.chart.options.scales.y.max = State.chartYMax;
  State.chart.options.plugins.legend.labels.color = colors.text;
  State.chart.options.plugins.tooltip.backgroundColor = colors.surfaceContainer;
  State.chart.options.plugins.tooltip.titleColor = colors.onSurface;
  State.chart.options.plugins.tooltip.bodyColor = colors.text;
  State.chart.options.plugins.tooltip.borderColor = colors.outline;
  State.chart.update('none');
}

// historyBodyError reports why a successful HTTP response still cannot be
// charted. An empty array is a real empty range, not an error.
function historyBodyError(provider, data) {
  if (data == null || typeof data !== 'object') return 'invalid body';
  if (data.error) return String(data.error);
  if (provider === 'both') {
    return Array.isArray(data) ? 'invalid body' : '';
  }
  if (provider === 'antigravity') {
    if (Array.isArray(data) || (!Array.isArray(data.labels) && !Array.isArray(data.datasets))) return 'invalid body';
    return '';
  }
  return Array.isArray(data) ? '' : 'invalid body';
}

function warnHistoryFailure(provider, range, reason, status) {
  console.warn('[onWatch] history fetch failed', { provider, range, status, reason });
}

// ── Chart staleness ──
// A failed history fetch keeps the lines already drawn. That is only honest
// while the drawn lines belong to the provider, account and range now selected.
// Anything else gets an amber hollow dot so the old data is visibly stale.

// requestAccountFor is the account a request is made for, for providers whose
// page shows one account at a time. A response that arrives after the user
// switched account is dropped (requestAccountChanged) rather than drawn under
// the new account's name.
function requestAccountFor(provider) {
  if (provider === 'codex') return State.codexAccount;
  if (provider === 'anthropic') return State.anthropicAccount;
  return null;
}

function requestAccountChanged(provider, account) {
  if (provider !== 'codex' && provider !== 'anthropic') return false;
  return requestAccountFor(provider) !== account;
}

function chartAccountKey(provider) {
  if (provider === 'codex') return State.codexAccount == null ? null : State.codexAccount;
  if (provider === 'anthropic') return State.anthropicAccount == null ? null : State.anthropicAccount;
  if (provider === 'minimax') return State.minimaxAccount == null ? null : State.minimaxAccount;
  if (provider === 'alibaba') return State.alibabaAccount == null ? null : State.alibabaAccount;
  return null;
}

function chartAccountLabel(provider) {
  return chartAccountLabelFor(provider, chartAccountKey(provider));
}

// chartAccountLabelFor names an explicit account id, for failures that belong
// to a different account than the one the chart still shows.
function chartAccountLabelFor(provider, account) {
  if (account == null || account === 'all') return account === 'all' ? 'All accounts' : '';
  if (provider === 'anthropic') {
    const login = (State.anthropicAccounts || []).find(a => String(a.accountId) === String(account));
    return (login && login.label) || `Account ${account}`;
  }
  const list = provider === 'codex'
    ? (State.codexProfiles || [])
    : (provider === 'minimax' ? (State.minimaxAccounts || []) : (provider === 'alibaba' ? (State.alibabaAccounts || []) : []));
  const match = list.find(item => String(item.id) === String(account));
  if (match) return match.name || match.accountName || `Account ${account}`;
  return `Account ${account}`;
}

function chartProviderLabel(provider) {
  return bothProviderNames[provider] || toTitleCase(provider);
}

function chartStaleMark() {
  const existing = document.getElementById('chart-stale-dot');
  if (existing) return existing;
  const host = document.querySelector('.chart-section .chart-controls')
    || document.querySelector('.chart-section .section-header')
    || document.querySelector('.chart-container');
  if (!host || typeof document.createElement !== 'function') return null;
  const mark = document.createElement('span');
  mark.id = 'chart-stale-dot';
  mark.className = 'chart-stale-dot';
  mark.setAttribute('role', 'img');
  host.appendChild(mark);
  return mark;
}

function clearChartStale() {
  const mark = document.getElementById('chart-stale-dot');
  if (!mark) return;
  mark.classList.remove('stale');
  mark.removeAttribute('title');
  mark.removeAttribute('aria-label');
}

function markChartStale(reason) {
  if (!reason) return;
  const mark = chartStaleMark();
  if (!mark) return;
  mark.classList.add('stale');
  mark.setAttribute('title', reason);
  mark.setAttribute('aria-label', reason);
}
// The rendered key lives on the chart itself, so destroying the chart also
// drops the claim that its lines match the current selection.
function recordChartRendered(provider, range) {
  if (!State.chart) return;
  State.chart.renderKey = {
    provider,
    account: chartAccountKey(provider),
    accountLabel: chartAccountLabel(provider),
    range,
    lastSuccessAt: Date.now(),
  };
  clearChartStale();
}

function historyRequestIsCurrent(provider, account, range, seq) {
  if (State.historyRequestSeq !== seq) return false;
  if (getCurrentProvider() !== provider) return false;
  if (requestAccountChanged(provider, account)) return false;
  if (State.currentRange !== range) return false;
  return true;
}


// historyAgeLabel renders the age of retained chart data at minute granularity,
// so it grows smoothly instead of jumping in whole-day steps.
function historyAgeLabel(epochMs) {
  const seconds = Math.max(0, (Date.now() - epochMs) / 1000);
  if (seconds < 60) return 'just now';
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
  return `${Math.floor(seconds / 86400)}d ago`;
}

// markHistoryFailureStale keeps the drawn lines but marks them stale whenever
// the request that failed is still the current one. Currentness is judged
// against the account the request was made for, not the account the chart
// still shows: after an account switch the request is current and the retained
// lines are not. A mismatch between the drawn lines and the selection is extra
// context; the age of the retained data is the primary reason. Failures from
// obsolete requests never touch the mark.
function markHistoryFailureStale(provider, range, seq, requestAccount) {
  const rendered = State.chart && State.chart.renderKey;
  if (!rendered) return;
  const failedAccount = requestAccount != null ? requestAccount : chartAccountKey(provider);
  if (seq != null && !historyRequestIsCurrent(provider, failedAccount, range, seq)) return;
  let reason = '';
  if (rendered.provider !== provider) {
    reason = `Showing ${chartProviderLabel(rendered.provider)} data - ${chartProviderLabel(provider)} failed to load`;
  } else if (String(rendered.account == null ? '' : rendered.account) !== String(failedAccount == null ? '' : failedAccount)) {
    const shownLabel = rendered.accountLabel || 'previous account';
    const failedLabel = chartAccountLabelFor(provider, failedAccount) || 'selected account';
    reason = `Showing ${shownLabel} data - ${failedLabel} failed to load`;
  } else if (rendered.range !== range) {
    reason = `Showing ${rendered.range} data - ${range} failed to load`;
  }
  const age = rendered.lastSuccessAt ? historyAgeLabel(rendered.lastSuccessAt) : '';
  if (!reason) {
    markChartStale(age ? `Last updated ${age} - refresh failed` : 'Refresh failed');
    return;
  }
  markChartStale(age ? `${reason} (last updated ${age})` : reason);
}

// mergeAllProvidersHistory keeps the last rows of providers whose read failed.
// The backend lists those failures in `errors`; a provider missing from the
// response without an entry there was configured away and may be dropped.
function mergeAllProvidersHistory(previous, data) {
  const prior = previous && typeof previous === 'object' ? previous : {};
  const merged = Object.assign({}, data);
  const errors = data && typeof data.errors === 'object' && data.errors ? data.errors : {};
  merged.errors = errors;
  const errorKeys = Object.keys(errors);

  errorKeys.forEach((key) => {
    const parts = String(key).split(':');
    const provider = parts[0];
    if (parts[1]) {
      const arrayKey = provider === 'codex'
        ? 'codexAccounts'
        : (provider === 'minimax' ? 'minimaxAccounts' : (provider === 'alibaba' ? 'alibabaAccounts' : null));
      const id = parts[1];
      if (arrayKey !== null) {
        const current = Array.isArray(merged[arrayKey]) ? merged[arrayKey].slice() : [];
        const match = (Array.isArray(prior[arrayKey]) ? prior[arrayKey] : [])
          .find(acc => String(acc && acc.accountId) === String(id));
        if (match && !current.some(acc => String(acc && acc.accountId) === String(id))) {
          current.push(match);
        }
        if (current.length) merged[arrayKey] = current;
      }
      // Single-account cards read the flat key when the account list is absent.
      if (merged[provider] == null && prior[provider] != null) {
        merged[provider] = prior[provider];
      }
      return;
    }
    if (merged[provider] == null && prior[provider] != null) {
      merged[provider] = prior[provider];
    }
    if (provider === 'codex' && merged.codexAccounts == null && prior.codexAccounts != null) {
      merged.codexAccounts = prior.codexAccounts;
    }
    if (provider === 'minimax' && merged.minimaxAccounts == null && prior.minimaxAccounts != null) {
      merged.minimaxAccounts = prior.minimaxAccounts;
    }
    if (provider === 'alibaba' && merged.alibabaAccounts == null && prior.alibabaAccounts != null) {
      merged.alibabaAccounts = prior.alibabaAccounts;
    }
  });

  return merged;
}

async function fetchHistory(range) {
  if (range === undefined) {
    const activeBtn = document.querySelector('.range-btn[data-range].active');
    range = activeBtn ? activeBtn.dataset.range : '6h';
  }
  State.currentRange = range;
  const requestProvider = getCurrentProvider();
  const requestAccount = requestAccountFor(requestProvider);
  const requestRange = range;
  const requestSeq = (State.historyRequestSeq || 0) + 1;
  State.historyRequestSeq = requestSeq;

  if (isAccountsOverviewMode(requestProvider)) {
    await renderMultiAccountChart(requestProvider, range, requestSeq);
    return;
  }

  try {
    if (requestProvider === 'api-integrations') {
      const res = await authFetch(`${API_BASE}/api/api-integrations/history?range=${range}`);
      if (!res.ok) {
        warnHistoryFailure(requestProvider, range, `HTTP ${res.status}`, res.status);
        markHistoryFailureStale(requestProvider, range, requestSeq, requestAccount);
        return;
      }
      const data = await res.json();
      if (!data || typeof data !== 'object' || data.error) {
        warnHistoryFailure(requestProvider, range, (data && data.error) || 'invalid body', res.status);
        markHistoryFailureStale(requestProvider, range, requestSeq, requestAccount);
        return;
      }

      if (State.historyRequestSeq !== requestSeq) return;
      if (getCurrentProvider() !== requestProvider) return;
      if (State.currentRange !== requestRange) return;
      if (!State.chart) initChart();
      if (!State.chart) return;
      State.apiIntegrationsHistory = data;
      renderAPIIntegrationsChart(range);
      renderAPIIntegrationsInsights();
      recordChartRendered(requestProvider, range);
      return;
    }

    const res = await authFetch(`${API_BASE}/api/history?range=${range}&${providerParam()}`);
    if (!res.ok) {
      warnHistoryFailure(requestProvider, range, `HTTP ${res.status}`, res.status);
      markHistoryFailureStale(requestProvider, range, requestSeq, requestAccount);
      return;
    }
    const data = await res.json();
    const bodyError = historyBodyError(requestProvider, data);
    if (bodyError) {
      warnHistoryFailure(requestProvider, range, bodyError, res.status);
      markHistoryFailureStale(requestProvider, range, requestSeq, requestAccount);
      return;
    }

    let apiIntegrationsHistoryData = null;
    if (requestProvider === 'both' && State.apiIntegrationsVisibility?.dashboard !== false) {
      try {
        const apiIntegrationsRes = await authFetch(`${API_BASE}/api/api-integrations/history?range=${range}`);
        if (apiIntegrationsRes.ok) {
          apiIntegrationsHistoryData = await apiIntegrationsRes.json();
        }
      } catch (e) {
        // silent - API integrations summary should not break all-provider history load
      }
    }

    if (!historyRequestIsCurrent(requestProvider, requestAccount, requestRange, requestSeq)) return;

    const provider = requestProvider;

    if (provider === 'both') {
      if (apiIntegrationsHistoryData) {
        data.apiIntegrations = apiIntegrationsHistoryData;
        State.apiIntegrationsHistory = apiIntegrationsHistoryData;
      }
      State.allProvidersHistory = mergeAllProvidersHistory(State.allProvidersHistory, data);
      renderAllProvidersView();
      return;
    }

    if (!State.chart) initChart();
    if (!State.chart) return;

    if (provider === 'antigravity') {
      // Antigravity history: { labels: [...], datasets: [...] }
      const defaultColors = ['#D97757', '#10B981', '#3B82F6'];
      const labels = data.labels || [];
      const datasets = [];
      (data.datasets || []).forEach((ds, idx) => {
        const rawData = (ds.data || []).map((y, i) => ({ x: new Date(labels[i]), y }));
        const color = ds.borderColor || defaultColors[idx % defaultColors.length];
        const { data: processedData, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: ds.label || ds.modelId,
          data: processedData,
          borderColor: color,
          backgroundColor: color + '15',
          fill: true,
          tension: 0.4,
          borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(ds.modelId),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    const historyRows = Array.isArray(data) ? data : [];

    if (provider === 'anthropic') {
      // Anthropic history: array of { capturedAt, five_hour, seven_day, ... }
      // Dynamic datasets based on available quota keys
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); });
      });
      const sortedKeys = sortQuotaKeysForProvider(quotaKeys, 'anthropic');
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = anthropicChartColorMap[key] || anthropicChartColorFallback[fallbackIdx++ % anthropicChartColorFallback.length];
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] != null ? d[key] : null }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: anthropicQuotaLabel(key),
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true, tension: 0.4, borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'copilot') {
      // Copilot history: array of { capturedAt, quotas: [...] } → transform to flat object
      // Extract quota keys and build datasets
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        if (d.quotas) d.quotas.forEach(q => quotaKeys.add(q.name));
      });
      const sortedKeys = [...quotaKeys].sort();
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = copilotChartColorMap[key] || copilotChartColorFallback[fallbackIdx++ % copilotChartColorFallback.length];
        const rawData = historyRows.map(d => {
          const q = d.quotas ? d.quotas.find(q => q.name === key) : null;
          return { x: new Date(d.capturedAt), y: q ? (q.usagePercent || 0) : 0 };
        });
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: copilotDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true, tension: 0.4, borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'cursor') {
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        if (Array.isArray(d.quotas)) d.quotas.forEach(q => quotaKeys.add(q.name));
      });
      const sortedKeys = sortQuotaKeysForProvider(quotaKeys, 'cursor');
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = cursorChartColorMap[key] || cursorChartColorFallback[fallbackIdx++ % cursorChartColorFallback.length];
        const rawData = historyRows.map(d => {
          const q = Array.isArray(d.quotas) ? d.quotas.find(quota => quota.name === key) : null;
          return { x: new Date(d.capturedAt), y: q ? (q.utilization || 0) : 0 };
        });
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({
          label: cursorDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true,
          tension: 0.4,
          borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'minimax') {
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); });
      });
      const sortedKeys = [...quotaKeys].sort();
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = minimaxChartColorMap[key] || minimaxChartColorFallback[fallbackIdx++ % minimaxChartColorFallback.length];
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: minimaxDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true,
          tension: 0.4,
          borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'gemini') {
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); });
      });
      const sortedKeys = [...quotaKeys].sort();
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = geminiChartColorMap[key] || geminiChartColorFallback[fallbackIdx++ % geminiChartColorFallback.length];
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: geminiDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true,
          tension: 0.4,
          borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'openrouter') {
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); });
      });
      const sortedKeys = [...quotaKeys].sort();
      const openrouterDisplayNames = { usage: 'Total Usage', usageDaily: 'Daily Usage', percent: 'Usage %' };
      const openrouterChartColors = {
        usage: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
        usageDaily: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
        percent: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
      };
      const openrouterFallback = [
        { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' },
        { border: '#EC4899', bg: 'rgba(236, 72, 153, 0.06)' }
      ];
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = openrouterChartColors[key] || openrouterFallback[fallbackIdx++ % openrouterFallback.length];
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({
          label: openrouterDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true,
          tension: 0.4,
          borderWidth: 2,
          pointRadius: pointRadii,
          pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'grok') {
      // Grok history: array of { capturedAt, credits: <utilization%> }
      const grokColors = { credits: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' } };
      const grokDisplay = { credits: 'Credits' };
      const quotaKeys = new Set();
      historyRows.forEach(d => { Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); }); });
      const datasets = [];
      [...quotaKeys].sort().forEach((key) => {
        const color = grokColors[key] || { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' };
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({
          label: grokDisplay[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key), spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'kimi') {
      // Kimi history: array of { capturedAt, seven_day, 5h, ... }
      const kimiColors = {
        weekly: { border: '#6366F1', bg: 'rgba(99, 102, 241, 0.08)' },
        '5h': { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.08)' },
        total: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
      };
      const kimiDisplay = { seven_day: '7-day', weekly: '7-day', '5h': '5-hour', total: 'Total' };
      const quotaKeys = new Set();
      historyRows.forEach(d => { Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); }); });
      const datasets = [];
      [...quotaKeys].sort().forEach((key) => {
        const color = kimiColors[key] || { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' };
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({
          label: kimiDisplay[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key), spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }
    if (provider === 'mistral') {
      State.chart.data.datasets = buildDynamicDatasetsForRows(historyRows.map(row => {const flat={capturedAt:row.capturedAt}; (row.quotas||[]).forEach(q=>{flat[q.name]=q.utilization;});return flat;}), range, mistralDisplayNames, mistralChartColors, opencodeChartColorFallback, 'mistral');
      updateTimeScale(State.chart, range); State.chart.update();
      recordChartRendered(provider, range);
      return;
    }
    if (provider === 'opencode') {
      const flattenedRows = historyRows.map(row => {
        const flat = { capturedAt: row.capturedAt };
        if (Array.isArray(row.quotas)) {
          row.quotas.forEach(q => { flat[q.name] = q.utilization; });
        }
        return flat;
      });
      const style = getComputedStyle(document.documentElement);
      const datasets = [];
      const configs = [
        { label: '5-Hour Limit', key: 'five_hour', hiddenKey: 'five_hour', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
        { label: 'Weekly Limit', key: 'weekly', hiddenKey: 'weekly', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
        { label: 'Monthly Limit', key: 'monthly', hiddenKey: 'monthly', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
      ];
      configs.forEach(cfg => {
        const rawData = flattenedRows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({ label: cfg.label, data: data, borderColor: cfg.color, backgroundColor: cfg.bg, fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4, hidden: State.hiddenQuotas.has(cfg.hiddenKey), spanGaps: true, segment: getSegmentStyle(gapSegments, cfg.color) });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'zenmux' || provider === 'litellm') {
      State.chart.data.datasets = provider === 'zenmux' ? zenmuxHistoryDatasets(historyRows, range) : litellmHistoryDatasets(historyRows, range);
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }
    if (provider === 'commandcode') {
      // Command Code history: array of { capturedAt, quotas: [{ name, utilization }] }.
      // Plot the three credit windows the cards show - five_hour, weekly and
      // monthly - as utilization percentages, matching the Command Code cards
      // and the way the other multi-window providers chart their quotas.
      const flattenedRows = historyRows.map(row => {
        const flat = { capturedAt: row.capturedAt };
        if (Array.isArray(row.quotas)) {
          row.quotas.forEach(q => { flat[q.name] = q.utilization || 0; });
        }
        return flat;
      });
      const datasets = [];
      const configs = commandCodeQuotaOrder.map((key) => {
        const color = commandCodeChartColorMap[key] || commandCodeChartColorFallback[0];
        return {
          label: commandCodeDisplayNames[key] || key,
          key: key,
          hiddenKey: key,
          color: color.border,
          bg: color.bg,
        };
      });
      configs.forEach(cfg => {
        const rawData = flattenedRows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({ label: cfg.label, data: data, borderColor: cfg.color, backgroundColor: cfg.bg, fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4, hidden: State.hiddenQuotas.has(cfg.hiddenKey), spanGaps: true, segment: getSegmentStyle(gapSegments, cfg.color) });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'alibaba') {
      // Alibaba history: array of { capturedAt, quotas: [{ name, utilization }] }.
      // Plot the three windows the cards show - five_hour, weekly and monthly -
      // as utilization percentages.
      const flattenedRows = historyRows.map(row => {
        const flat = { capturedAt: row.capturedAt };
        if (Array.isArray(row.quotas)) {
          row.quotas.forEach(q => { flat[q.name] = q.utilization || 0; });
        }
        return flat;
      });
      const datasets = [];
      const configs = alibabaQuotaOrder.map((key) => {
        const color = alibabaChartColorMap[key] || alibabaChartColorFallback[0];
        return {
          label: alibabaDisplayNames[key] || key,
          key: key,
          hiddenKey: key,
          color: color.border,
          bg: color.bg,
        };
      });
      configs.forEach(cfg => {
        const rawData = flattenedRows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        datasets.push({ label: cfg.label, data: data, borderColor: cfg.color, backgroundColor: cfg.bg, fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4, hidden: State.hiddenQuotas.has(cfg.hiddenKey), spanGaps: true, segment: getSegmentStyle(gapSegments, cfg.color) });
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'ollama') {
      State.chart.data.datasets = buildProviderCardDatasets(provider, historyRows, range);
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (isBalanceProvider(provider)) {
      const lastRow = historyRows[historyRows.length - 1];
      if (lastRow) State.balanceCurrency = lastRow.currency || '';
      State.chart.data.datasets = buildBalanceDatasets(provider, historyRows, range);
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart, { cap: false });
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'codex') {
      // Codex history: array of { capturedAt, five_hour, seven_day, ... }
      const quotaKeys = new Set();
      historyRows.forEach(d => {
        Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) quotaKeys.add(k); });
      });
      const sortedKeys = sortQuotaKeysForProvider(quotaKeys, 'codex');
      let fallbackIdx = 0;
      const datasets = [];
      sortedKeys.forEach((key) => {
        const color = codexChartColorMap[key] || codexChartColorFallback[fallbackIdx++ % codexChartColorFallback.length];
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = {
          label: codexDisplayNames[key] || key,
          data: data,
          borderColor: color.border,
          backgroundColor: color.bg,
          fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4,
          hidden: State.hiddenQuotas.has(key),
          spanGaps: true,
          segment: getSegmentStyle(gapSegments, color.border)
        };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
      updateTimeScale(State.chart, range);
      State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
      State.chart.options.scales.y.max = State.chartYMax;
      State.chart.update();
      recordChartRendered(provider, range);
      return;
    }

    if (provider === 'zai') {
      const style = getComputedStyle(document.documentElement);
      const datasets = [];
      const configs = [
        { label: zaiQuotaLabel('tokensLimit', 'Tokens'), key: 'tokensPercent', hiddenKey: 'tokensLimit', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
        { label: zaiQuotaLabel('timeLimit', 'Time'), key: 'timePercent', hiddenKey: 'timeLimit', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
        { label: 'Tool Calls', key: 'toolCallsPercent', hiddenKey: 'toolCalls', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
      ];
      configs.forEach(cfg => {
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = { label: cfg.label, data: data, borderColor: cfg.color, backgroundColor: cfg.bg, fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4, hidden: State.hiddenQuotas.has(cfg.hiddenKey), spanGaps: true, segment: getSegmentStyle(gapSegments, cfg.color) };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
    } else {
      const datasets = [];
      const configs = [
        { label: 'Subscription', key: 'subscriptionPercent', hiddenKey: 'subscription', color: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
        { label: 'Search', key: 'searchPercent', hiddenKey: 'search', color: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
        { label: 'Tool Calls', key: 'toolCallsPercent', hiddenKey: 'toolCalls', color: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
      ];
      configs.forEach(cfg => {
        const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
        const { data, gapSegments, pointRadii } = processDataWithGaps(rawData, range);
        const mainDataset = { label: cfg.label, data: data, borderColor: cfg.color, backgroundColor: cfg.bg, fill: true, tension: 0.4, borderWidth: 2, pointRadius: pointRadii, pointHoverRadius: 4, hidden: State.hiddenQuotas.has(cfg.hiddenKey), spanGaps: true, segment: getSegmentStyle(gapSegments, cfg.color) };
        datasets.push(mainDataset);
      });
      State.chart.data.datasets = datasets;
    }

    updateTimeScale(State.chart, range);
    State.chartYMax = computeYMax(State.chart.data.datasets, State.chart);
    State.chart.options.scales.y.max = State.chartYMax;
    State.chart.update();
    recordChartRendered(provider, range);
  } catch (err) {
    warnHistoryFailure(requestProvider, range, err && err.message ? err.message : String(err), 0);
    markHistoryFailureStale(requestProvider, range, requestSeq, requestAccount);
  }
}

// ── "Both" Mode: Provider Cards ──

const bothProviderNames = {
  synthetic: 'Synthetic',
  zai: 'Z.ai',
  anthropic: 'Anthropic',
  copilot: 'Copilot',
  codex: 'Codex',
  antigravity: 'Antigravity',
  minimax: 'MiniMax',
  gemini: 'Gemini',
  cursor: 'Cursor',
  grok: 'Grok',
  kimi: 'Kimi Code',
  mistral: 'Mistral',
  opencode: 'OpenCode Go',
  ollama: 'Ollama',
  muse: 'Muse',
  commandcode: 'Command Code',
  zenmux: 'Zenmux',
  litellm: 'LiteLLM',
  alibaba: 'Alibaba Token Plan',
  'api-integrations': 'API Integrations',
  openrouter: 'OpenRouter',
  moonshot: 'Moonshot',
  deepseek: 'DeepSeek',
};

function escapeHTML(value) {
  return String(value ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function toTitleCase(value) {
  return String(value || '')
    .replaceAll('_', ' ')
    .trim()
    .split(/\s+/)
    .filter(Boolean)
    .map(part => part.charAt(0).toUpperCase() + part.slice(1).toLowerCase())
    .join(' ');
}

function sanitizeProviderCardKey(value) {
  return String(value || '')
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, '-')
    .replace(/^-+|-+$/g, '');
}

function loadProviderCardCollapseState() {
  try {
    const raw = localStorage.getItem('onwatch-provider-card-collapsed');
    return raw ? JSON.parse(raw) : {};
  } catch (e) {
    return {};
  }
}

function saveProviderCardCollapseState(state) {
  try {
    localStorage.setItem('onwatch-provider-card-collapsed', JSON.stringify(state));
  } catch (e) {
    // silent
  }
}

function isProviderTelemetryEnabled(provider, accountID) {
  const visibility = State.providerVisibility && typeof State.providerVisibility === 'object'
    ? State.providerVisibility
    : {};

  if ((provider === 'codex' || provider === 'minimax' || provider === 'alibaba') && accountID != null) {
    const accountKey = `${provider}:${accountID}`;
    const accountVis = visibility[accountKey];
    if (accountVis && typeof accountVis === 'object' && accountVis.polling === false) {
      return false;
    }
  }

  const providerVis = visibility[provider];
  if (providerVis && typeof providerVis === 'object' && providerVis.polling === false) {
    return false;
  }
  return true;
}

function normalizeBothQuotas(provider, payload) {
  if (!payload) return [];

  if (provider === 'synthetic') {
    const map = [
      { key: 'subscription', label: 'Subscription' },
      { key: 'search', label: 'Search (Hourly)' },
      { key: 'toolCalls', label: 'Tool Calls' },
    ];
    return map
      .map(({ key, label }) => {
        const item = payload[key];
        if (!item) return null;
        return {
          name: key,
          displayName: label,
          cardPercent: item.percent ?? 0,
          cardLabel: 'Utilization',
          status: item.status || 'healthy',
          timeUntilResetSeconds: item.timeUntilResetSeconds || 0,
          resetsAt: item.renewsAt || '',
        };
      })
      .filter(Boolean);
  }

  if (provider === 'zai') {
    const map = [
      { key: 'tokensLimit', label: zaiQuotaLabel('tokensLimit', 'Tokens Limit') },
      { key: 'timeLimit', label: zaiQuotaLabel('timeLimit', 'Time Limit') },
      { key: 'toolCalls', label: 'Tool Calls' },
    ];
    return map
      .map(({ key, label }) => {
        const item = payload[key];
        if (!item) return null;
        return {
          name: key,
          displayName: label,
          cardPercent: item.percent ?? 0,
          cardLabel: 'Utilization',
          status: item.status || 'healthy',
          timeUntilResetSeconds: item.timeUntilResetSeconds || 0,
          resetsAt: item.renewsAt || '',
        };
      })
      .filter(Boolean);
  }

  if (!Array.isArray(payload.quotas)) return [];
  if (provider === 'zenmux' || provider === 'litellm') return payload.quotas;
  const rawQuotas = provider === 'codex'
    ? filterCodexQuotasForPlan(payload.quotas, payload.planType || State.codexPlanType)
    : sortQuotaEntriesForProvider(payload.quotas, provider);
  return rawQuotas.map((quota) => {
    const percent = quota.cardPercent != null
      ? quota.cardPercent
      : (quota.usagePercent != null
        ? quota.usagePercent
        : (quota.utilization != null ? quota.utilization : (quota.percent ?? 0)));
    return {
      ...quota,
      credentialWritesPending: provider === 'cursor' && payload.credentialWritesPending === true,
      cardPercent: percent,
      displayName: quota.displayName
        || codexDisplayNames[quota.name]
        || anthropicDisplayNames[quota.name]
        || copilotDisplayNames[quota.name]
        || minimaxDisplayNames[quota.name]
        || geminiDisplayNames[quota.name]
        || getQuotaDisplayName(quota.name, provider),
      cardLabel: quota.cardLabel || 'Utilization',
      status: quota.status || 'healthy',
      timeUntilResetSeconds: quota.timeUntilResetSeconds || 0,
      resetsAt: quota.resetsAt || quota.renewsAt || quota.resets_at || quota.resetAt || '',
    };
  });
}

function buildAllProviderEntries() {
  const current = State.allProvidersCurrent || {};
  const insights = State.allProvidersInsights || {};
  const history = State.allProvidersHistory || {};
  const configuredOrder = getBothViewProviders();
  const providerSet = new Set(configuredOrder);
  const addProviderFromKey = (key) => {
    if (!key) return;
    if (key === 'codex' || key === 'codexAccounts') {
      providerSet.add('codex');
      return;
    }
    if (key === 'minimax' || key === 'minimaxAccounts') {
      providerSet.add('minimax');
      return;
    }
    if (key === 'alibaba' || key === 'alibabaAccounts') {
      providerSet.add('alibaba');
      return;
    }
    if (bothProviderNames[key]) {
      providerSet.add(key);
    }
  };
  Object.keys(current).forEach(addProviderFromKey);
  Object.keys(insights).forEach(addProviderFromKey);
  Object.keys(history).forEach(addProviderFromKey);

  const order = [];
  const seen = new Set();
  configuredOrder.forEach((provider) => {
    if (providerSet.has(provider) && !seen.has(provider)) {
      seen.add(provider);
      order.push(provider);
    }
  });
  [...providerSet]
    .filter(provider => !seen.has(provider))
    .sort((a, b) => a.localeCompare(b))
    .forEach((provider) => {
      seen.add(provider);
      order.push(provider);
    });

  const entries = [];

  const addProviderEntry = (provider) => {
    if (provider === 'api-integrations') {
      const payload = current.apiIntegrations;
      if (!payload || State.apiIntegrationsVisibility?.dashboard === false) return;
      const summaryCurrent = payload.current && typeof payload.current === 'object' ? payload.current : {};
      const integrationEntries = Object.entries(summaryCurrent);
      const summary = integrationEntries.reduce((acc, [, integration]) => {
        acc.integrationCount++;
        acc.requestCount += Number(integration.requestCount || 0);
        acc.totalTokens += Number(integration.totalTokens || 0);
        return acc;
      }, { integrationCount: 0, requestCount: 0, totalTokens: 0 });
      entries.push({
        provider: 'api-integrations',
        cardKey: sanitizeProviderCardKey('api-integrations-summary'),
        title: 'API Integrations',
        summary,
        health: payload.health || null,
        summaryOnly: true,
      });
      return;
    }

    if (provider === 'codex') {
      const currentAccounts = Array.isArray(current.codexAccounts)
        ? current.codexAccounts
        : (current.codex ? [current.codex] : []);
      if (currentAccounts.length === 0) return;

      const insightAccounts = Array.isArray(insights.codexAccounts) ? insights.codexAccounts : [];
      const historyAccounts = Array.isArray(history.codexAccounts) ? history.codexAccounts : [];

      // Multiple accounts: group into one compact card instead of N stacked cards.
      if (currentAccounts.length > 1) {
        const groupAccounts = currentAccounts.filter((acc, idx) =>
          isProviderTelemetryEnabled('codex', acc.accountId || acc.id || idx + 1));
        if (groupAccounts.length === 0) return;
        entries.push({
          provider: 'codex',
          cardKey: sanitizeProviderCardKey('codex'),
          title: 'Codex',
          badge: `${groupAccounts.length} accounts`,
          accountsGroup: groupAccounts,
        });
        return;
      }

      currentAccounts.forEach((account, idx) => {
        const accountID = account.accountId || account.id || idx + 1;
        if (!isProviderTelemetryEnabled('codex', accountID)) return;
        const accountName = account.accountName || account.name || `Account ${idx + 1}`;
        const cardKey = sanitizeProviderCardKey(`codex-${accountID}`);
        const insightPayload = insightAccounts.find(acc => String(acc.accountId || '') === String(accountID))
          || insights.codex
          || { stats: [], insights: [] };
        const historyPayload = historyAccounts.find(acc => String(acc.accountId || '') === String(accountID));
        entries.push({
          provider: 'codex',
          cardKey,
          title: `Codex - Account: ${accountName}`,
          badge: account.planLabel || account.planType ? formatCodexPlan(account.planType, account.planLabel) : '',
          planType: account.planType || '',
          usageSourceNote: account.usageSourceNote || '',
          quotas: normalizeBothQuotas('codex', account),
          insights: insightPayload,
          historyRows: Array.isArray(historyPayload?.history)
            ? historyPayload.history
            : (Array.isArray(history.codex) ? history.codex : []),
          historyErrorKey: `codex:${accountID}`,
        });
      });
      return;
    }

    if (provider === 'minimax') {
      const currentAccounts = Array.isArray(current.minimaxAccounts)
        ? current.minimaxAccounts
        : (current.minimax ? [current.minimax] : []);
      if (currentAccounts.length === 0) return;

      const insightAccounts = Array.isArray(insights.minimaxAccounts) ? insights.minimaxAccounts : [];
      const historyAccounts = Array.isArray(history.minimaxAccounts) ? history.minimaxAccounts : [];

      // Single account - render as a normal provider entry
      if (currentAccounts.length === 1 && !currentAccounts[0].accountId) {
        const payload = currentAccounts[0];
        if (!isProviderTelemetryEnabled('minimax')) return;
        entries.push({
          provider: 'minimax',
          cardKey: sanitizeProviderCardKey('minimax'),
          title: bothProviderNames.minimax || 'MiniMax',
          badge: '',
          quotas: normalizeBothQuotas('minimax', payload),
          insights: insights.minimax || { stats: [], insights: [] },
          historyRows: Array.isArray(history.minimax) ? history.minimax : [],
          historyErrorKey: 'minimax',
        });
        return;
      }

      // Multiple accounts: group into one compact card.
      if (currentAccounts.length > 1) {
        const groupAccounts = currentAccounts.filter((acc, idx) =>
          isProviderTelemetryEnabled('minimax', acc.accountId || acc.id || idx + 1));
        if (groupAccounts.length === 0) return;
        entries.push({
          provider: 'minimax',
          cardKey: sanitizeProviderCardKey('minimax'),
          title: bothProviderNames.minimax || 'MiniMax',
          badge: `${groupAccounts.length} accounts`,
          accountsGroup: groupAccounts,
        });
        return;
      }

      currentAccounts.forEach((account, idx) => {
        const accountID = account.accountId || account.id || idx + 1;
        if (!isProviderTelemetryEnabled('minimax', accountID)) return;
        const accountName = account.accountName || account.name || `Account ${idx + 1}`;
        const cardKey = sanitizeProviderCardKey(`minimax-${accountID}`);
        const insightPayload = insightAccounts.find(acc => String(acc.accountId || '') === String(accountID))
          || insights.minimax
          || { stats: [], insights: [] };
        const historyPayload = historyAccounts.find(acc => String(acc.accountId || '') === String(accountID));
        entries.push({
          provider: 'minimax',
          cardKey,
          title: `MiniMax - ${accountName}`,
          badge: '',
          quotas: normalizeBothQuotas('minimax', account),
          insights: insightPayload,
          historyRows: Array.isArray(historyPayload?.history)
            ? historyPayload.history
            : (Array.isArray(history.minimax) ? history.minimax : []),
          historyErrorKey: `minimax:${accountID}`,
        });
      });
      return;
    }

    if (provider === 'alibaba') {
      const currentAccounts = Array.isArray(current.alibabaAccounts)
        ? current.alibabaAccounts
        : (current.alibaba ? [current.alibaba] : []);
      if (currentAccounts.length === 0) return;

      const insightAccounts = Array.isArray(insights.alibabaAccounts) ? insights.alibabaAccounts : [];
      const historyAccounts = Array.isArray(history.alibabaAccounts) ? history.alibabaAccounts : [];

      // Single account - render as a normal provider entry
      if (currentAccounts.length === 1 && !currentAccounts[0].accountId) {
        const payload = currentAccounts[0];
        if (!isProviderTelemetryEnabled('alibaba')) return;
        entries.push({
          provider: 'alibaba',
          cardKey: sanitizeProviderCardKey('alibaba'),
          title: bothProviderNames.alibaba || 'Alibaba Token Plan',
          badge: '',
          quotas: normalizeBothQuotas('alibaba', payload),
          insights: insights.alibaba || { stats: [], insights: [] },
          historyRows: Array.isArray(history.alibaba) ? history.alibaba : [],
          historyErrorKey: 'alibaba',
        });
        return;
      }

      // Multiple accounts: group into one compact card.
      if (currentAccounts.length > 1) {
        const groupAccounts = currentAccounts.filter((acc, idx) =>
          isProviderTelemetryEnabled('alibaba', acc.accountId || acc.id || idx + 1));
        if (groupAccounts.length === 0) return;
        entries.push({
          provider: 'alibaba',
          cardKey: sanitizeProviderCardKey('alibaba'),
          title: bothProviderNames.alibaba || 'Alibaba Token Plan',
          badge: `${groupAccounts.length} accounts`,
          accountsGroup: groupAccounts,
        });
        return;
      }

      currentAccounts.forEach((account, idx) => {
        const accountID = account.accountId || account.id || idx + 1;
        if (!isProviderTelemetryEnabled('alibaba', accountID)) return;
        const accountName = account.accountName || account.name || `Account ${idx + 1}`;
        const cardKey = sanitizeProviderCardKey(`alibaba-${accountID}`);
        const insightPayload = insightAccounts.find(acc => String(acc.accountId || '') === String(accountID))
          || insights.alibaba
          || { stats: [], insights: [] };
        const historyPayload = historyAccounts.find(acc => String(acc.accountId || '') === String(accountID));
        entries.push({
          provider: 'alibaba',
          cardKey,
          title: `Alibaba - ${accountName}`,
          badge: '',
          quotas: normalizeBothQuotas('alibaba', account),
          insights: insightPayload,
          historyRows: Array.isArray(historyPayload?.history)
            ? historyPayload.history
            : (Array.isArray(history.alibaba) ? history.alibaba : []),
          historyErrorKey: `alibaba:${accountID}`,
        });
      });
      return;
    }

    const payload = current[provider];
    if (!payload) return;
    if (!isProviderTelemetryEnabled(provider)) return;
    entries.push({
      provider,
      cardKey: sanitizeProviderCardKey(provider),
      title: bothProviderNames[provider] || toTitleCase(provider),
      badge: provider === 'copilot'
        ? 'Beta'
        : (provider === 'ollama'
          ? toTitleCase(payload.plan || '')
          : (provider === 'mistral' || provider === 'cursor' || provider === 'opencode'
            ? (payload.planName || toTitleCase(payload.accountType || ''))
            : toTitleCase(payload.planType || ''))),
      peakMeta: peakMetaForProvider(provider),
      planType: payload.planType || '',
      quotas: normalizeBothQuotas(provider, payload),
      billing: provider === "mistral" ? payload.billing : null,
      showBilling: payload.showBilling !== false,
      insights: insights[provider] || { stats: [], insights: [] },
      historyRows: Array.isArray(history[provider]) ? history[provider] : [],
      historyErrorKey: provider,
      // Balance and credit payloads always carry a zeroed shape; a stored
      // snapshot adds the balance status (DeepSeek, Moonshot) or hasData.
      hasSnapshot: payload.hasData === true || Boolean(payload.balance && payload.balance.status),
    });
  };

  order.forEach(addProviderEntry);
  return entries;
}

function renderProviderKPIHTML(quotas, provider) {
  if (provider === 'zenmux') return zenmuxCardsHTML(quotas);
  if (provider === 'litellm') return litellmCardsHTML(quotas);
  if (!Array.isArray(quotas) || quotas.length === 0) {
    return '<p class="insight-text">No KPI data available yet.</p>';
  }
  return quotas.map((quota, index) => {
    const utilizationUnknown = provider === 'ollama' && ollamaUtilizationUnknown(quota);
    const percent = utilizationUnknown ? 0 : Number(quota.cardPercent ?? 0);
    const status = utilizationUnknown ? 'unknown' : (quota.status || 'healthy');
    const statusCfg = utilizationUnknown ? ollamaUnknownStatus : (statusConfig[status] || statusConfig.healthy);
    const displayName = quota.displayName || quota.name || 'Quota';
    const label = quota.cardLabel || 'Utilization';
    const subtitle = quota.subtitle || minimaxSharedSubtitle(quota.sharedModels);
    const usageFraction = provider === 'ollama' ? ollamaCardLabel(quota) : provider === "mistral" ? (quota.percentOnly ? "Allowance amount unavailable" : mistralMoney(quota.used,quota.currency)+" / "+mistralMoney(quota.limit,quota.currency)) : Number.isFinite(Number(quota.used)) && Number.isFinite(Number(quota.total)) && Number(quota.total) > 0
      ? `${formatNumber(quota.used)} / ${formatNumber(quota.total)}`
      : label;
    const icon = anthropicQuotaIcons[quota.name]
      || quotaIcons[quota.name]
      || '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>';
    const resetText = quota.resetsAt ? formatResetTime(quota.resetsAt) : '';
    const resetAttr = quota.resetsAt ? ` data-reset-at="${escapeHTML(quota.resetsAt)}"` : '';
    const countdown = quota.timeUntilResetSeconds > 0 ? formatDuration(quota.timeUntilResetSeconds) : '--:--';

    return `<article class="quota-card provider-kpi-card" data-quota="${escapeHTML(quota.name || '')}">
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">
            <svg class="quota-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">${icon}</svg>
            ${escapeHTML(displayName)}
            ${provider === 'codex' ? codexAutoStartBadge(quota.name) : ''}
            ${provider === 'cursor' && index === 0 && quota.credentialWritesPending ? '<span class="cursor-credential-write-dot codex-paused-dot" role="img" aria-label="Credential writes pending - OAuth refresh blocked" title="Credential writes pending - OAuth refresh blocked"></span>' : ''}
          </h2>
          ${index === 0 ? peakChipHTML(provider) : ''}
          ${subtitle ? `<div class="quota-subtitle">${escapeHTML(subtitle)}</div>` : ''}
        </div>
        <span class="countdown">${escapeHTML(countdown)}</span>
      </header>
      <div class="progress-stats">
        <span class="usage-percent">${utilizationUnknown ? '--' : `${percent.toFixed(1)}%`}</span>
        <span class="usage-fraction">${escapeHTML(usageFraction)}</span>
      </div>
      <div class="progress-wrapper">
        <div class="progress-bar" role="progressbar"${utilizationUnknown ? '' : ` aria-valuenow="${Math.round(percent)}"`} aria-valuemin="0" aria-valuemax="100">
          <div class="progress-fill" style="width: ${Math.max(0, Math.min(percent, 100)).toFixed(1)}%" data-status="${status}"></div>
        </div>
      </div>
      <footer class="card-footer">
        <span class="status-badge" data-status="${status}">
          <svg class="status-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="${statusCfg.icon}"/></svg>
          ${escapeHTML(statusCfg.label)}
        </span>
        <span class="reset-time"${resetAttr}>${escapeHTML(resetText)}</span>
        ${quota.timeUntilResetSeconds > 0 ? `<span class="kpi-resets-in">resets in ${escapeHTML(countdown)}</span>` : ''}
      </footer>
    </article>`;
  }).join('');
}

function sortItemsByPreference(items, preferredKeys, valueSelector) {
  if (!Array.isArray(items) || items.length === 0) return [];
  const order = new Map(preferredKeys.map((value, index) => [value, index]));
  return [...items].sort((a, b) => {
    const aValue = valueSelector(a);
    const bValue = valueSelector(b);
    const aRank = order.has(aValue) ? order.get(aValue) : Number.MAX_SAFE_INTEGER;
    const bRank = order.has(bValue) ? order.get(bValue) : Number.MAX_SAFE_INTEGER;
    if (aRank !== bRank) return aRank - bRank;
    return 0;
  });
}

function compactInsightText(text, maxLength = 84) {
  const normalized = String(text || '').replace(/\s+/g, ' ').trim();
  if (!normalized) return '';
  const sentenceMatch = normalized.match(/^(.+?[.!?])(?:\s|$)/);
  const candidate = sentenceMatch && sentenceMatch[1] ? sentenceMatch[1].trim() : normalized;
  if (candidate.length <= maxLength) return candidate;
  return `${candidate.slice(0, maxLength - 3).trimEnd()}...`;
}

function renderAPIIntegrationsSummaryCard(entry, collapsed) {
  const summary = entry.summary || {};
  const statusMeta = getAPIIntegrationsStatusMeta(entry.health);
  return `<section class="provider-card ${collapsed ? 'collapsed' : ''} api-integrations-summary-card" data-card-key="${escapeHTML(entry.cardKey)}" data-provider="api-integrations" data-api-integrations-link="true">
    <header class="provider-card-header">
      <div class="provider-card-title">
        <span>${escapeHTML(entry.title)}</span>
        <span class="provider-card-badge">${statusMeta.label}</span>
      </div>
      <button class="provider-card-collapse-btn" type="button" data-card-key="${escapeHTML(entry.cardKey)}" aria-expanded="${collapsed ? 'false' : 'true'}" aria-label="${collapsed ? 'Expand' : 'Collapse'} ${escapeHTML(entry.title)}">
        <svg class="provider-card-collapse-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
          <path d="m9 6 6 6-6 6"/>
        </svg>
      </button>
    </header>
    <div class="provider-card-body">
      <div class="api-integrations-summary-grid">
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Tracked Integrations:</span><span class="api-integrations-stat-value">${formatNumber(Number(summary.integrationCount || 0))}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Requests:</span><span class="api-integrations-stat-value">${formatNumber(Number(summary.requestCount || 0))}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Tokens:</span><span class="api-integrations-stat-value">${formatNumber(Number(summary.totalTokens || 0))}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Status:</span><span class="status-badge" data-status="${statusMeta.badgeStatus}">${statusMeta.label}</span></div>
      </div>
    </div>
  </section>`;
}

function getSingleViewInsightStats(provider, stats) {
  if (provider !== 'minimax' && provider !== 'gemini' && provider !== 'cursor') return stats;
  const preferred = provider === 'cursor'
    ? ['Plan', 'Total Usage Burn Rate', 'Auto + Composer Burn Rate', 'API Usage Burn Rate']
    : ['Current Usage', 'Burn Rate', 'Resets In'];
  return sortItemsByPreference(
    stats.filter((stat) => stat && stat.label !== 'Current Status'),
    preferred,
    (stat) => stat.label
  );
}

function getSingleViewInsightCards(provider, insights) {
  if (provider !== 'minimax' && provider !== 'gemini' && provider !== 'openrouter' && provider !== 'cursor') return insights;
  const filtered = provider === 'cursor'
    ? insights.filter((insight) => !insight.key || !insight.key.startsWith('forecast_'))
    : insights.filter((insight) => !['shared_status', 'burn_rate'].includes(insight.key));
  const preferred = provider === 'cursor'
    ? []
    : ['trend', 'efficiency', 'burn_rate', 'shared_status'];
  return sortItemsByPreference(
    filtered.length > 0 ? filtered : (provider === 'cursor' ? [] : insights),
    preferred,
    (insight) => insight.key
  );
}

function getCompactProviderStats(provider, stats) {
  let preferred = [];
  if (provider === 'cursor') {
    preferred = ['Plan', 'Total Usage Burn Rate', 'Auto + Composer Burn Rate', 'API Usage Burn Rate'];
  } else if (provider === 'minimax' || provider === 'gemini' || provider === 'openrouter') {
    preferred = ['Burn Rate', 'Current Usage', 'Resets In', 'Current Status'];
  }
  const ordered = preferred.length > 0
    ? sortItemsByPreference(stats, preferred, (stat) => stat.label)
    : stats;
  return ordered.slice(0, 2);
}

function getCompactProviderInsights(provider, insights) {
  let ordered = insights;
  if (provider === 'cursor') {
    ordered = sortItemsByPreference(insights, ['forecast_total_usage', 'forecast_auto_usage', 'forecast_api_usage'], (insight) => insight.key);
  } else if (provider === 'minimax' || provider === 'gemini' || provider === 'openrouter' || provider === 'moonshot' || provider === 'deepseek') {
    ordered = sortItemsByPreference(insights, ['efficiency', 'trend', 'burn_rate', 'shared_status'], (insight) => insight.key);
  }
  const urgent = ordered.filter((insight) => ['warning', 'negative'].includes(insight.severity));
  return urgent.slice(0, 1);
}

function renderProviderInsightsHTML(provider, payload) {
  const stats = getCompactProviderStats(provider, Array.isArray(payload?.stats) ? payload.stats : []);
  const insights = getCompactProviderInsights(provider, Array.isArray(payload?.insights) ? payload.insights : []);
  const items = [];

  stats.forEach((stat) => {
    const displayValue = stat.metric || stat.value || '--';
    const severity = (stat.metric && stat.severity) ? stat.severity : 'info';
    items.push(`<article class="insight-card provider-mini-insight severity-${severity}">
      <div class="insight-card-header">
        <span class="insight-card-title">${escapeHTML(stat.label || 'Metric')}</span>
        <span class="insight-card-values"><span class="insight-card-metric">${escapeHTML(displayValue)}</span></span>
      </div>
      ${stat.sublabel ? `<div class="provider-mini-insight-note">${escapeHTML(compactInsightText(stat.sublabel, 48))}</div>` : ''}
    </article>`);
  });

  insights.forEach((insight) => {
    const note = compactInsightText(insight.sublabel || insight.description || '', 72);
    items.push(`<article class="insight-card provider-mini-insight severity-${escapeHTML(insight.severity || 'info')}">
      <div class="insight-card-header">
        <span class="insight-card-title">${escapeHTML(insight.title || 'Insight')}</span>
        ${insight.metric ? `<span class="insight-card-values"><span class="insight-card-metric">${escapeHTML(insight.metric)}</span></span>` : ''}
      </div>
      ${note ? `<div class="provider-mini-insight-note">${escapeHTML(note)}</div>` : ''}
    </article>`);
  });

  if (items.length === 0) return '';
  return items.join('');
}

const apiIntegrationsChartColorFallback = [
  { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
  { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
  { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' },
  { border: '#EF4444', bg: 'rgba(239, 68, 68, 0.06)' },
  { border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' },
  { border: '#10B981', bg: 'rgba(16, 185, 129, 0.06)' },
];

function getAPIIntegrationEntries(current = State.apiIntegrationsCurrent) {
  if (!current || typeof current !== 'object') return [];
  return Object.entries(current)
    .map(([integration, payload]) => ({ integration, ...(payload || {}) }))
    .sort((a, b) => {
      const totalDiff = Number(b.totalTokens || 0) - Number(a.totalTokens || 0);
      if (totalDiff !== 0) return totalDiff;
      return String(a.integration || '').localeCompare(String(b.integration || ''));
    });
}

function getAPIIntegrationsHealthStatus(health = State.apiIntegrationsHealth) {
  if (!health || health.enabled === false) return 'disabled';
  if (Array.isArray(health.alerts) && health.alerts.length > 0) return 'alert';
  if (health.running) return 'running';
  return 'idle';
}

function getAPIIntegrationsStatusMeta(health = State.apiIntegrationsHealth) {
  const status = getAPIIntegrationsHealthStatus(health);
  if (status === 'disabled') return { label: 'Disabled', badgeStatus: 'critical' };
  if (status === 'alert') return { label: 'Alert', badgeStatus: 'warning' };
  if (status === 'running') return { label: 'Running', badgeStatus: 'healthy' };
  return { label: 'Idle', badgeStatus: 'danger' };
}

function renderAPIIntegrationsCards() {
  const container = document.getElementById('api-integrations-grid');
  if (!container) return;

  const entries = getAPIIntegrationEntries();
  if (entries.length === 0) {
    container.innerHTML = '<p class="insight-text">No API integration usage yet.</p>';
    return;
  }

  container.innerHTML = entries.map((entry) => {
    const providers = Array.isArray(entry.providers) ? entry.providers : [];
    const providerNames = providers.map(p => p.provider).filter(Boolean);
    const providerSummary = providerNames.length > 2
      ? `${providerNames.slice(0, 2).join(', ')} +${providerNames.length - 2}`
      : providerNames.join(', ');
    const promptTokens = Number(entry.promptTokens || 0);
    const completionTokens = Number(entry.completionTokens || 0);
    return `<article class="quota-card api-integrations-card">
      <header class="card-header">
        <div class="quota-title-block">
          <h2 class="quota-title">${escapeHTML(entry.integration)}</h2>
          <div class="api-integrations-header-meta">
            <span class="api-integrations-provider-pill"><strong>Providers:</strong> ${escapeHTML(providerSummary || 'No providers yet')}</span>
          </div>
        </div>
        <span class="countdown">${entry.lastCapturedAt ? escapeHTML(formatDateTime(entry.lastCapturedAt)) : '--'}</span>
      </header>
      <div class="api-integrations-card-stats">
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Requests: </span><span class="api-integrations-stat-value">${formatNumber(Number(entry.requestCount || 0))}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Total Tokens: </span><span class="api-integrations-stat-value">${formatNumber(Number(entry.totalTokens || 0))}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Input / Output: </span><span class="api-integrations-stat-value">${formatNumber(promptTokens)} / ${formatNumber(completionTokens)}</span></div>
        <div class="api-integrations-stat"><span class="api-integrations-stat-label">Cost (where available): </span><span class="api-integrations-stat-value">${entry.totalCostUsd != null ? formatCurrencyUSD(Number(entry.totalCostUsd || 0)) : '--'}</span></div>
      </div>
    </article>`;
  }).join('');
}

function renderAPIIntegrationsHealth() {
  const summaryEl = document.getElementById('api-integrations-health-summary');
  const alertsEl = document.getElementById('api-integrations-health-alerts');
  const tbody = document.getElementById('api-integrations-health-tbody');
  if (!summaryEl || !alertsEl || !tbody) return;

  const health = State.apiIntegrationsHealth;
  if (!health) {
    summaryEl.innerHTML = '<p class="insight-text">Loading API integrations health...</p>';
    alertsEl.innerHTML = '';
    tbody.innerHTML = '<tr><td colspan="3" class="empty-state">No API integration ingest state yet.</td></tr>';
    return;
  }

  const statusMeta = getAPIIntegrationsStatusMeta(health);
  summaryEl.innerHTML = `
    <div class="api-integrations-health-grid">
      <div class="api-integrations-health-item"><span class="api-integrations-health-label">Status: </span><span class="status-badge" data-status="${statusMeta.badgeStatus}">${statusMeta.label}</span></div>
      <div class="api-integrations-health-item"><span class="api-integrations-health-label">Tracked Files: </span><span class="api-integrations-health-value">${formatNumber((Array.isArray(health.files) ? health.files : []).length)}</span></div>
      <div class="api-integrations-health-item"><span class="api-integrations-health-label">Alerts: </span><span class="api-integrations-health-value">${formatNumber((Array.isArray(health.alerts) ? health.alerts : []).length)}</span></div>
    </div>
    <div class="api-integrations-health-copy">
      <p><strong>Rotating files:</strong> Move or rename the active <code>.jsonl</code> file, then let your script create a new one. That starts a fresh source log for new events. Historical charts remain in the database until you clear or replace the stored onWatch data.</p>
    </div>
  `;

  const alerts = Array.isArray(health.alerts) ? health.alerts : [];
  alertsEl.innerHTML = alerts.length > 0
    ? alerts.slice(0, 3).map((alert) => `
      <article class="insight-card provider-mini-insight severity-${escapeHTML(alert.severity || 'warning')}">
        <div class="insight-card-header">
          <span class="insight-card-title">${escapeHTML(alert.title || 'Alert')}</span>
        </div>
        <div class="provider-mini-insight-note">${escapeHTML(alert.message || '')}</div>
      </article>
    `).join('')
    : '';

  const files = Array.isArray(health.files) ? health.files : [];
  if (files.length === 0) {
    tbody.innerHTML = '<tr><td colspan="3" class="empty-state">No API integration ingest state yet.</td></tr>';
    return;
  }
  tbody.innerHTML = files.map((file) => `
    <tr>
      <td>${escapeHTML(file.sourcePath || '--')}</td>
      <td>${formatBytes(Number(file.fileSize || 0))}</td>
      <td>${file.lastCapturedAt ? escapeHTML(formatDateTime(file.lastCapturedAt)) : '--'}</td>
    </tr>
  `).join('');
}

function buildAPIIntegrationsChartDatasets(historyRows, range, metric) {
  const integrationNames = Object.keys(historyRows || {}).sort((a, b) => {
    const aTotal = (historyRows[a] || []).reduce((sum, row) => sum + Number(row.totalTokens || 0), 0);
    const bTotal = (historyRows[b] || []).reduce((sum, row) => sum + Number(row.totalTokens || 0), 0);
    if (bTotal !== aTotal) return bTotal - aTotal;
    return a.localeCompare(b);
  });

  let colorIndex = 0;
  return integrationNames.reduce((datasets, integrationName) => {
    const rows = Array.isArray(historyRows[integrationName]) ? historyRows[integrationName] : [];
    if (metric === 'totalCostUsd' && !rows.some((row) => row.totalCostUsd != null)) {
      return datasets;
    }
    const integrationTotalTokens = Number(State.apiIntegrationsCurrent?.[integrationName]?.totalTokens || 0);
    const visibleTotalTokens = rows.reduce((sum, row) => sum + Number(row.totalTokens || 0), 0);
    const accumulatedBaseline = Math.max(0, integrationTotalTokens - visibleTotalTokens);
    const color = apiIntegrationsChartColorFallback[colorIndex++ % apiIntegrationsChartColorFallback.length];
    let runningTotal = accumulatedBaseline;
    const rawData = rows.map((row) => {
      let value = 0;
      if (metric === 'tokenPerCall') {
        const requestCount = Number(row.requestCount || 0);
        value = requestCount > 0 ? Number(row.totalTokens || 0) / requestCount : 0;
      } else if (metric === 'accumulatedTokens') {
        runningTotal += Number(row.totalTokens || 0);
        value = runningTotal;
      } else {
        value = Number(row[metric] || 0);
      }
      return {
        x: new Date(row.capturedAt),
        y: value,
      };
    });
    const processed = processDataWithGaps(rawData, range);
    datasets.push({
      label: integrationName,
      data: processed.data,
      borderColor: color.border,
      backgroundColor: color.bg,
      fill: true,
      tension: 0.4,
      borderWidth: 2,
      pointRadius: processed.pointRadii,
      pointHoverRadius: 4,
      spanGaps: true,
      segment: getSegmentStyle(processed.gapSegments, color.border),
    });
    return datasets;
  }, []);
}

function renderAPIIntegrationsChart(range = State.currentRange || '6h') {
  if (!State.chart) initChart();
  if (!State.chart) return;

  const metric = normalizeAPIIntegrationsMetric(State.apiIntegrationsSelectedMetric);
  State.apiIntegrationsSelectedMetric = metric;
  const datasets = buildAPIIntegrationsChartDatasets(State.apiIntegrationsHistory || {}, range, metric);
  State.chart.data.datasets = datasets;
  updateTimeScale(State.chart, range);
  State.chartYMax = computeYMax(State.chart.data.datasets, State.chart, { cap: false });
  State.chart.options.scales.y.max = State.chartYMax;
  const yAxisTitles = {
    tokenPerCall: 'Tokens per Call',
    requestCount: 'API Calls',
    accumulatedTokens: 'Accumulated Tokens',
    totalCostUsd: 'Cost (USD)',
  };
  const chartConfig = State.chart.config.options || {};
  const configScales = chartConfig.scales || {};
  const currentYScale = configScales.y || {};
  const currentYTitle = currentYScale.title || {};
  const currentYTicks = currentYScale.ticks || {};
  const configPlugins = chartConfig.plugins || {};
  const currentTooltip = configPlugins.tooltip || {};
  const currentTooltipCallbacks = currentTooltip.callbacks || {};

  const tickFormatter = (value) => {
    if (metric === 'totalCostUsd') return formatCurrencyUSD(Number(value || 0));
    if (metric === 'tokenPerCall') return formatNumber(Number(value || 0).toFixed(1));
    return formatNumber(Number(value || 0));
  };
  const tooltipLabelFormatter = (ctx) => {
    if (ctx.parsed.y == null) return null;
    if (metric === 'totalCostUsd') {
      return `${ctx.dataset.label}: ${formatCurrencyUSD(Number(ctx.parsed.y || 0))}`;
    }
    if (metric === 'tokenPerCall') {
      return `${ctx.dataset.label}: ${formatNumber(Number(ctx.parsed.y || 0).toFixed(1))} tokens/call`;
    }
    return `${ctx.dataset.label}: ${formatNumber(Number(ctx.parsed.y || 0))}`;
  };

  State.chart.config.options.scales = {
    ...configScales,
    y: {
      ...currentYScale,
      max: State.chartYMax,
      title: {
        ...currentYTitle,
        display: true,
        text: yAxisTitles[metric] || 'Value',
      },
      ticks: {
        ...currentYTicks,
        callback: tickFormatter,
      },
    },
  };

  State.chart.config.options.plugins = {
    ...configPlugins,
    tooltip: {
      ...currentTooltip,
      callbacks: {
        ...currentTooltipCallbacks,
        label: tooltipLabelFormatter,
      },
    },
  };

  State.chart.update();
}

function buildFixedDatasetsForRows(rows, range, configs) {
  const datasets = [];
  configs.forEach((cfg) => {
    const rawData = rows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
    const processed = processDataWithGaps(rawData, range);
    datasets.push({
      label: cfg.label,
      data: processed.data,
      borderColor: cfg.color,
      backgroundColor: cfg.bg,
      fill: true,
      tension: 0.4,
      borderWidth: 2,
      pointRadius: processed.pointRadii,
      pointHoverRadius: 4,
      spanGaps: true,
      segment: getSegmentStyle(processed.gapSegments, cfg.color),
    });
  });
  return datasets;
}

function buildDynamicDatasetsForRows(rows, range, labelMap, colorMap, colorFallback, providerKey) {
  const keys = new Set();
  rows.forEach((row) => {
    Object.keys(row).forEach((key) => {
      if (isChartSeriesKey(key)) keys.add(key);
    });
  });

  const datasets = [];
  let idx = 0;
  sortQuotaKeysForProvider(keys, providerKey).forEach((key) => {
    const color = colorMap[key] || colorFallback[idx++ % colorFallback.length];
    const rawData = rows.map(d => ({ x: new Date(d.capturedAt), y: providerKey === 'ollama' ? (d[key] ?? null) : (d[key] || 0) }));
    const processed = processDataWithGaps(rawData, range);
    datasets.push({
      label: (labelMap[key] || (providerKey === 'anthropic' ? anthropicQuotaLabel(key) : getQuotaDisplayName(key, providerKey)) || key),
      data: processed.data,
      borderColor: color.border,
      backgroundColor: color.bg,
      fill: true,
      tension: 0.4,
      borderWidth: 2,
      pointRadius: processed.pointRadii,
      pointHoverRadius: 4,
      hidden: providerKey === 'ollama' ? State.hiddenQuotas.has(key) : undefined,
      spanGaps: providerKey !== 'ollama',
      segment: getSegmentStyle(processed.gapSegments, color.border),
    });
  });
  return datasets;
}

function buildProviderCardDatasets(provider, rows, range) {
  if (provider === 'zenmux') return zenmuxHistoryDatasets(rows, range);
  if (provider === 'litellm') return litellmHistoryDatasets(rows, range);
  const style = getComputedStyle(document.documentElement);
  if (provider === 'synthetic') {
    return buildFixedDatasetsForRows(rows, range, [
      { label: 'Subscription', key: 'subscriptionPercent', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13,148,136,0.06)' },
      { label: 'Search', key: 'searchPercent', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245,158,11,0.06)' },
      { label: 'Tool Calls', key: 'toolCallsPercent', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59,130,246,0.06)' },
    ]);
  }
  if (provider === 'zai') {
    return buildFixedDatasetsForRows(rows, range, [
      { label: 'Tokens', key: 'tokensPercent', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13,148,136,0.06)' },
      { label: 'Time', key: 'timePercent', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245,158,11,0.06)' },
      { label: 'Tool Calls', key: 'toolCallsPercent', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59,130,246,0.06)' },
    ]);
  }
  if (provider === 'anthropic') {
    return buildDynamicDatasetsForRows(rows, range, anthropicDisplayNames, anthropicChartColorMap, anthropicChartColorFallback, 'anthropic');
  }
  if (provider === 'codex') {
    return buildDynamicDatasetsForRows(rows, range, codexDisplayNames, codexChartColorMap, codexChartColorFallback, 'codex');
  }
  if (provider === 'copilot') {
    return buildDynamicDatasetsForRows(rows, range, copilotDisplayNames, copilotChartColorMap, copilotChartColorFallback, 'copilot');
  }
  if (provider === 'antigravity') {
    return buildDynamicDatasetsForRows(rows, range, {}, antigravityChartColorMap, antigravityChartColorFallback, 'antigravity');
  }
  if (provider === 'minimax') {
    return buildDynamicDatasetsForRows(rows, range, minimaxDisplayNames, minimaxChartColorMap, minimaxChartColorFallback, 'minimax');
  }
  if (provider === 'gemini') {
    return buildDynamicDatasetsForRows(rows, range, geminiDisplayNames, geminiChartColorMap, geminiChartColorFallback, 'gemini');
  }
  if (provider === 'mistral' || provider === 'cursor' || provider === 'opencode' || provider === 'ollama' || provider === 'muse' || provider === 'commandcode' || provider === 'alibaba') {
    const normalizedRows = rows.map((row) => {
      if (!Array.isArray(row.quotas)) return row;
      const entry = { capturedAt: row.capturedAt };
      row.quotas.forEach((quota) => {
        entry[quota.name] = provider === 'ollama' && ollamaUtilizationUnknown(quota) ? null : (quota.utilization || 0);
      });
      return entry;
    });
    if (provider === 'cursor') {
      return buildDynamicDatasetsForRows(normalizedRows, range, cursorDisplayNames, cursorChartColorMap, cursorChartColorFallback, 'cursor');
    }
    if (provider === 'mistral') return buildDynamicDatasetsForRows(normalizedRows, range, mistralDisplayNames, mistralChartColors, opencodeChartColorFallback, 'mistral');
    if (provider === 'ollama') {
      return buildDynamicDatasetsForRows(normalizedRows, range, ollamaDisplayNames, ollamaChartColorMap, ollamaChartColorFallback, 'ollama');
    }
    if (provider === 'muse') {
      return buildDynamicDatasetsForRows(normalizedRows, range, museDisplayNames, museChartColorMap, museChartColorFallback, 'muse');
    }
    if (provider === 'commandcode') {
      return buildDynamicDatasetsForRows(normalizedRows, range, commandCodeDisplayNames, commandCodeChartColorMap, commandCodeChartColorFallback, 'commandcode');
    }
    if (provider === 'alibaba') {
      return buildDynamicDatasetsForRows(normalizedRows, range, alibabaDisplayNames, alibabaChartColorMap, alibabaChartColorFallback, 'alibaba');
    }
    return buildDynamicDatasetsForRows(normalizedRows, range, opencodeDisplayNames, opencodeChartColorMap, opencodeChartColorFallback, 'opencode');
  }
  if (provider === 'openrouter') {
    const orDisplayNames = { usage: 'Total Usage', usageDaily: 'Daily Usage', percent: 'Usage %' };
    const orColors = {
      usage: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
      usageDaily: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' },
      percent: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' }
    };
    const orFallback = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
    return buildDynamicDatasetsForRows(rows, range, orDisplayNames, orColors, orFallback, 'openrouter');
  }
  if (isBalanceProvider(provider)) {
    return buildBalanceDatasets(provider, rows, range);
  }
  if (provider === 'grok') {
    const grokDisplay = { credits: 'Credits' };
    const grokColors = { credits: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' } };
    const grokFallback = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
    return buildDynamicDatasetsForRows(rows, range, grokDisplay, grokColors, grokFallback, 'grok');
  }
  if (provider === 'kimi') {
    const kimiDisplay = { seven_day: '7-day', weekly: '7-day', '5h': '5-hour', total: 'Total' };
    const kimiColors = {
      seven_day: { border: '#6366F1', bg: 'rgba(99, 102, 241, 0.08)' },
      weekly: { border: '#6366F1', bg: 'rgba(99, 102, 241, 0.08)' },
      '5h': { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.08)' },
      total: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' },
    };
    const kimiFallback = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
    return buildDynamicDatasetsForRows(rows, range, kimiDisplay, kimiColors, kimiFallback, 'kimi');
  }
  return [];
}

function destroyProviderCardCharts() {
  Object.values(State.providerCharts || {}).forEach((chart) => {
    if (chart && typeof chart.destroy === 'function') {
      chart.destroy();
    }
  });
  State.providerCharts = {};
}

// providerHistoryError returns the backend read error recorded for one card,
// exact account first, then the provider as a whole.
function providerHistoryError(entry) {
  const errors = State.allProvidersHistory && State.allProvidersHistory.errors;
  if (!errors || typeof errors !== 'object') return '';
  if (entry.historyErrorKey && errors[entry.historyErrorKey]) return String(errors[entry.historyErrorKey]);
  if (entry.provider && errors[entry.provider]) return String(errors[entry.provider]);
  return '';
}

// providerHistoryStaleMark is the amber hollow dot for a mini-chart whose
// latest read failed: the lines stay, with their age in the tooltip.
function providerHistoryStaleMark(entry) {
  if (!providerHistoryError(entry)) return '';
  const rows = Array.isArray(entry.historyRows) ? entry.historyRows : [];
  if (rows.length === 0) return '';
  const lastCaptured = rows[rows.length - 1] && rows[rows.length - 1].capturedAt;
  const lastMs = lastCaptured ? Date.parse(lastCaptured) : NaN;
  const age = Number.isFinite(lastMs) ? historyAgeLabel(lastMs) : '';
  const reason = age ? `Last updated ${age} - refresh failed` : 'Refresh failed - showing previous data';
  const label = escapeHTML(reason);
  return `<span class="provider-chart-stale-dot chart-stale-dot stale" role="img" title="${label}" aria-label="${label}"></span>`;
}

// allViewEntryIsWaiting: nothing has arrived for this provider yet - no
// quota, no balance stat, no history, no insight. A provider with any of
// those keeps its card (and stale data stays visible).
function allViewEntryIsWaiting(entry) {
  if (entry.summaryOnly || Array.isArray(entry.accountsGroup) || entry.hasSnapshot) return false;
  const has = (v) => Array.isArray(v) && v.length > 0;
  // Title-only guidance ("Getting Started") is not data; a real insight
  // carries a metric.
  const dataInsights = (entry.insights?.insights || []).filter(i => i && i.metric);
  return !has(entry.quotas) && !has(entry.historyRows)
    && !has(entry.insights?.stats) && dataInsights.length === 0;
}

function renderAllProvidersView() {
  const container = document.getElementById('all-providers-container');
  if (!container) return;

  const entries = buildAllProviderEntries();
  const collapsedState = loadProviderCardCollapseState();
  destroyProviderCardCharts();

  if (entries.length === 0) {
    container.innerHTML = '<p class="insight-text">No provider data available yet.</p>';
    return;
  }

  // A provider that has sent nothing yet gets one line, not a whole card.
  const waiting = entries.filter(allViewEntryIsWaiting);
  const shown = entries.filter(entry => !allViewEntryIsWaiting(entry));

  container.innerHTML = shown.map((entry) => {
    const collapsed = Boolean(collapsedState[entry.cardKey]);
    const badge = entry.badge ? `<span class="provider-card-badge">${escapeHTML(entry.badge)}</span>` : '';
    // The first KPI card carries the chip. Only a provider without KPI cards
    // (balance providers such as DeepSeek) needs it in the header instead.
    const hasKpiChip = Array.isArray(entry.quotas) && entry.quotas.length > 0;
    const peak = entry.peakMeta && !hasKpiChip && window.OnWatchPeak
      ? window.OnWatchPeak.peakChipMarkup(entry.peakMeta)
      : '';
    const hasChartData = Array.isArray(entry.historyRows) && entry.historyRows.length > 0;
    const chartSection = hasChartData
      ? `<div class="provider-chart">
          <canvas id="provider-chart-${escapeHTML(entry.cardKey)}"></canvas>
        </div>`
      : `<div class="provider-chart provider-chart-empty">
          <p class="insight-text">Collecting data...</p>
        </div>`;
    if (entry.summaryOnly) {
      return renderAPIIntegrationsSummaryCard(entry, collapsed);
    }
    const staleMark = providerHistoryStaleMark(entry);
    const cardHeader = `<header class="provider-card-header">
        <div class="provider-card-title">
          <a class="provider-card-link" href="${BASE_PATH}/?provider=${encodeURIComponent(entry.provider)}" data-provider="${escapeHTML(entry.provider)}" title="Open ${escapeHTML(entry.title)}">${escapeHTML(entry.title)}</a>
          ${badge}${peak}${staleMark}
        </div>
        <button class="provider-card-collapse-btn" type="button" data-card-key="${escapeHTML(entry.cardKey)}" aria-expanded="${collapsed ? 'false' : 'true'}" aria-label="${collapsed ? 'Expand' : 'Collapse'} ${escapeHTML(entry.title)}">
          <svg class="provider-card-collapse-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
            <path d="m9 6 6 6-6 6"/>
          </svg>
        </button>
      </header>`;
    if (Array.isArray(entry.accountsGroup)) {
      const cards = entry.accountsGroup
        .map((account, idx) => accountOverviewCardHTML(entry.provider, account, idx))
        .join('');
      return `<section class="provider-card provider-card-wide ${collapsed ? 'collapsed' : ''}" data-card-key="${escapeHTML(entry.cardKey)}" data-provider="${escapeHTML(entry.provider)}">
      ${cardHeader}
      <div class="provider-card-body">
        <div class="accounts-overview-grid">${cards}</div>
      </div>
    </section>`;
    }
    return `<section class="provider-card ${collapsed ? 'collapsed' : ''}" data-card-key="${escapeHTML(entry.cardKey)}" data-provider="${escapeHTML(entry.provider)}">
      ${cardHeader}
      <div class="provider-card-body">
        ${entry.provider === 'codex' ? codexUsageSourceNoteHTML(entry.usageSourceNote) : ''}
        <div class="provider-kpis">${renderProviderKPIHTML(entry.quotas, entry.provider)}</div>
        ${entry.provider === "mistral" && entry.showBilling ? `<p>Pay-as-you-go: ${escapeHTML(mistralMoney(entry.billing?.amount,entry.billing?.currency))}</p>` : ""}
        ${(() => {
          const insightsHTML = renderProviderInsightsHTML(entry.provider, entry.insights);
          return insightsHTML ? `<div class="provider-insights">${insightsHTML}</div>` : '';
        })()}
        ${chartSection}
      </div>
    </section>`;
  }).join('') + (waiting.length ? `<section class="provider-waiting provider-card-wide" aria-label="Providers waiting for data">
      <span class="provider-waiting-label">Waiting for first data</span>
      ${waiting.map(entry => `<a class="provider-waiting-link provider-card-link" href="${BASE_PATH}/?provider=${encodeURIComponent(entry.provider)}" data-provider="${escapeHTML(entry.provider)}">${escapeHTML(entry.title)}</a>`).join('')}
    </section>` : '');

  container.querySelectorAll('.provider-card-link').forEach((link) => {
    link.addEventListener('click', () => saveDefaultProvider(link.dataset.provider));
  });

  // Grouped multi-account cards in the All view navigate to the provider tab,
  // pinning the clicked account as the active selection.
  container.querySelectorAll('.accounts-overview-grid .account-overview-card').forEach((card) => {
    const provider = card.dataset.provider;
    const accountId = parseInt(card.dataset.accountId, 10);
    const go = () => {
      if (provider === 'minimax') saveMiniMaxAccount(accountId);
      else if (provider === 'alibaba') saveAlibabaAccount(accountId);
      else saveCodexAccount(accountId);
      saveDefaultProvider(provider);
      window.location.href = `${BASE_PATH}/?provider=${provider}`;
    };
    card.addEventListener('click', go);
    card.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); go(); }
    });
  });

  container.querySelectorAll('.provider-card-collapse-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      const cardKey = btn.dataset.cardKey;
      const card = container.querySelector(`.provider-card[data-card-key="${cardKey}"]`);
      if (!card) return;
      card.classList.toggle('collapsed');
      const collapsed = card.classList.contains('collapsed');
      btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      const title = card.querySelector('.provider-card-link')?.textContent || 'provider card';
      btn.setAttribute('aria-label', `${collapsed ? 'Expand' : 'Collapse'} ${title}`);
      collapsedState[cardKey] = collapsed;
      saveProviderCardCollapseState(collapsedState);
    });
  });

  container.querySelectorAll('.provider-card[data-api-integrations-link="true"]').forEach((card) => {
    card.addEventListener('click', (event) => {
      if (event.target.closest('.provider-card-collapse-btn')) return;
      saveDefaultProvider('api-integrations');
      window.location.href = '/?provider=api-integrations';
    });
  });

  const chartRange = State.currentRange || '6h';
  const colors = getThemeColors();
  entries.forEach((entry) => {
    const chartHost = container.querySelector(`.provider-card[data-card-key="${entry.cardKey}"] .provider-chart`);
    const canvas = container.querySelector(`#provider-chart-${entry.cardKey}`);
    const rows = Array.isArray(entry.historyRows) ? entry.historyRows : [];
    if (!chartHost || !canvas) return;

    const datasets = buildProviderCardDatasets(entry.provider, rows, chartRange);
    if (!datasets.length) {
      chartHost.classList.add('provider-chart-empty');
      chartHost.innerHTML = '<p class="insight-text">Collecting data...</p>';
      return;
    }

    chartHost.classList.remove('provider-chart-empty');

    const chart = new Chart(canvas, {
      type: 'line',
      data: { datasets },
      options: buildChartOptions(colors, computeYMax(datasets), chartRange)
    });
    State.providerCharts[entry.cardKey] = chart;
  });
}

// ── "Both" Mode: Dual Charts (legacy fallback) ──

function updateBothCharts(data, range = '6h') {
  const container = document.querySelector('.chart-container');
  if (!container) return;

  const destroyChart = (chart) => {
    if (chart && typeof chart.destroy === 'function') chart.destroy();
  };
  destroyChart(State.chartSyn); State.chartSyn = null;
  destroyChart(State.chartZai); State.chartZai = null;
  destroyChart(State.chartAnth); State.chartAnth = null;
  destroyChart(State.chartCodex); State.chartCodex = null;
  Object.values(State.chartCodexByAccount || {}).forEach(destroyChart);
  State.chartCodexByAccount = {};

  const activeProviders = new Set(getBothViewProviders());
  const slots = [];

  if (activeProviders.has('synthetic') && Array.isArray(data.synthetic) && data.synthetic.length > 0) {
    slots.push({ id: 'syn', label: 'Synthetic', provider: 'synthetic', rows: data.synthetic });
  }
  if (activeProviders.has('zai') && Array.isArray(data.zai) && data.zai.length > 0) {
    slots.push({ id: 'zai', label: 'Z.ai', provider: 'zai', rows: data.zai });
  }
  if (activeProviders.has('anthropic') && Array.isArray(data.anthropic) && data.anthropic.length > 0) {
    slots.push({ id: 'anth', label: 'Anthropic', provider: 'anthropic', rows: data.anthropic });
  }
  if (activeProviders.has('copilot') && Array.isArray(data.copilot) && data.copilot.length > 0) {
    slots.push({ id: 'copilot', label: 'Copilot', provider: 'copilot', rows: data.copilot });
  }
  if (activeProviders.has('antigravity') && Array.isArray(data.antigravity) && data.antigravity.length > 0) {
    slots.push({ id: 'antigravity', label: 'Antigravity', provider: 'antigravity', rows: data.antigravity });
  }
  if (activeProviders.has('minimax') && Array.isArray(data.minimax) && data.minimax.length > 0) {
    slots.push({ id: 'minimax', label: 'MiniMax', provider: 'minimax', rows: data.minimax });
  }
  if (activeProviders.has('gemini') && Array.isArray(data.gemini) && data.gemini.length > 0) {
    slots.push({ id: 'gemini', label: 'Gemini', provider: 'gemini', rows: data.gemini });
  }
  if (activeProviders.has('cursor') && Array.isArray(data.cursor) && data.cursor.length > 0) {
    slots.push({ id: 'cursor', label: 'Cursor', provider: 'cursor', rows: data.cursor });
  }
  if (activeProviders.has('codex')) {
    if (Array.isArray(data.codexAccounts) && data.codexAccounts.length > 0) {
      data.codexAccounts.forEach((account, idx) => {
        const accountID = String(account.accountId || idx + 1).replace(/[^a-zA-Z0-9_-]/g, '-');
        const history = Array.isArray(account.history) ? account.history : [];
        if (history.length === 0) return;
        slots.push({
          id: `codex-${accountID}`,
          label: `Codex · ${account.accountName || `Account ${idx + 1}`}`,
          provider: 'codex',
          rows: history,
          accountKey: accountID,
        });
      });
    } else if (Array.isArray(data.codex) && data.codex.length > 0) {
      slots.push({ id: 'codex', label: 'Codex', provider: 'codex', rows: data.codex });
    }
  }

  container.classList.add('both-charts');
  if (slots.length === 0) {
    container.innerHTML = '<p class="insight-text">No chart data available.</p>';
    return;
  }

  container.innerHTML = slots.map(slot =>
    `<div class="chart-half"><h4 class="chart-half-label">${escapeHTML(slot.label)}</h4><canvas id="usage-chart-${escapeHTML(slot.id)}"></canvas></div>`
  ).join('');

  const origCanvas = document.getElementById('usage-chart');
  if (origCanvas) origCanvas.style.display = 'none';

  const style = getComputedStyle(document.documentElement);
  const colors = getThemeColors();

  const createFixedDatasets = (rows, configs) => {
    const datasets = [];
    configs.forEach(cfg => {
      const rawData = rows.map(d => ({ x: new Date(d.capturedAt), y: d[cfg.key] }));
      const processed = processDataWithGaps(rawData, range);
      datasets.push({
        label: cfg.label,
        data: processed.data,
        borderColor: cfg.color,
        backgroundColor: cfg.bg,
        fill: true,
        tension: 0.4,
        borderWidth: 2,
        pointRadius: processed.pointRadii,
        pointHoverRadius: 4,
        spanGaps: true,
        segment: getSegmentStyle(processed.gapSegments, cfg.color),
      });
    });
    return datasets;
  };

  const createDynamicDatasets = (rows, labelMap, colorMap, colorFallback, providerKey) => {
    const keys = new Set();
    rows.forEach(d => {
      Object.keys(d).forEach(k => { if (isChartSeriesKey(k)) keys.add(k); });
    });
    const sorted = sortQuotaKeysForProvider(keys, providerKey);
    const datasets = [];
    let idx = 0;
    sorted.forEach((key) => {
      const color = colorMap[key] || colorFallback[idx++ % colorFallback.length];
      const rawData = rows.map(d => ({ x: new Date(d.capturedAt), y: d[key] || 0 }));
      const processed = processDataWithGaps(rawData, range);
      datasets.push({
        label: (labelMap[key] || (providerKey === 'anthropic' ? anthropicQuotaLabel(key) : getQuotaDisplayName(key, providerKey)) || key),
        data: processed.data,
        borderColor: color.border,
        backgroundColor: color.bg,
        fill: true,
        tension: 0.4,
        borderWidth: 2,
        pointRadius: processed.pointRadii,
        pointHoverRadius: 4,
        spanGaps: true,
        segment: getSegmentStyle(processed.gapSegments, color.border),
      });
    });
    return datasets;
  };

  slots.forEach(slot => {
    const canvas = document.getElementById(`usage-chart-${slot.id}`);
    if (!canvas || !Array.isArray(slot.rows) || slot.rows.length === 0) return;

    let datasets = [];
    if (slot.provider === 'synthetic') {
      datasets = createFixedDatasets(slot.rows, [
        { label: 'Subscription', key: 'subscriptionPercent', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13,148,136,0.06)' },
        { label: 'Search', key: 'searchPercent', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245,158,11,0.06)' },
        { label: 'Tool Calls', key: 'toolCallsPercent', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59,130,246,0.06)' },
      ]);
    } else if (slot.provider === 'zai') {
      datasets = createFixedDatasets(slot.rows, [
        { label: 'Tokens', key: 'tokensPercent', color: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', bg: 'rgba(13,148,136,0.06)' },
        { label: 'Time', key: 'timePercent', color: style.getPropertyValue('--chart-search').trim() || '#F59E0B', bg: 'rgba(245,158,11,0.06)' },
        { label: 'Tool Calls', key: 'toolCallsPercent', color: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', bg: 'rgba(59,130,246,0.06)' },
      ]);
    } else if (slot.provider === 'anthropic') {
      datasets = createDynamicDatasets(slot.rows, anthropicDisplayNames, anthropicChartColorMap, anthropicChartColorFallback, 'anthropic');
    } else if (slot.provider === 'codex') {
      datasets = createDynamicDatasets(slot.rows, codexDisplayNames, codexChartColorMap, codexChartColorFallback, 'codex');
    } else if (slot.provider === 'copilot') {
      datasets = createDynamicDatasets(slot.rows, copilotDisplayNames, copilotChartColorMap, copilotChartColorFallback, 'copilot');
    } else if (slot.provider === 'antigravity') {
      datasets = createDynamicDatasets(slot.rows, {}, antigravityChartColorMap, antigravityChartColorFallback, 'antigravity');
    } else if (slot.provider === 'minimax') {
      datasets = createDynamicDatasets(slot.rows, minimaxDisplayNames, minimaxChartColorMap, minimaxChartColorFallback, 'minimax');
    } else if (slot.provider === 'gemini') {
      datasets = createDynamicDatasets(slot.rows, geminiDisplayNames, geminiChartColorMap, geminiChartColorFallback, 'gemini');
    } else if (slot.provider === 'cursor') {
      const normalizedRows = slot.rows.map((row) => {
        if (!Array.isArray(row.quotas)) return row;
        const entry = { capturedAt: row.capturedAt };
        row.quotas.forEach((quota) => {
          entry[quota.name] = quota.utilization || 0;
        });
        return entry;
      });
      datasets = createDynamicDatasets(normalizedRows, cursorDisplayNames, cursorChartColorMap, cursorChartColorFallback, 'cursor');
    } else if (slot.provider === 'openrouter') {
      const orDN = { usage: 'Total Usage', usageDaily: 'Daily Usage', percent: 'Usage %' };
      const orCM = { usage: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' }, usageDaily: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' }, percent: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' } };
      const orFB = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
      datasets = createDynamicDatasets(slot.rows, orDN, orCM, orFB, 'openrouter');
    } else if (slot.provider === 'moonshot') {
      const msDN = { available_balance: 'Available', voucher_balance: 'Voucher', cash_balance: 'Cash' };
      const msCM = { available_balance: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' }, voucher_balance: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' }, cash_balance: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' } };
      const msFB = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
      datasets = createDynamicDatasets(slot.rows, msDN, msCM, msFB, 'moonshot');
    } else if (slot.provider === 'deepseek') {
      const dsDN = { total_balance: 'Total Balance', granted_balance: 'Granted', topped_up_balance: 'Topped Up' };
      const dsCM = { total_balance: { border: '#0D9488', bg: 'rgba(13, 148, 136, 0.06)' }, granted_balance: { border: '#F59E0B', bg: 'rgba(245, 158, 11, 0.06)' }, topped_up_balance: { border: '#3B82F6', bg: 'rgba(59, 130, 246, 0.06)' } };
      const dsFB = [{ border: '#8B5CF6', bg: 'rgba(139, 92, 246, 0.06)' }];
      datasets = createDynamicDatasets(slot.rows, dsDN, dsCM, dsFB, 'deepseek');
    }

    if (datasets.length === 0) return;

    const chart = new Chart(canvas, {
      type: 'line',
      data: { datasets },
      options: buildChartOptions(colors, computeYMax(datasets), range)
    });

    if (slot.provider === 'synthetic') State.chartSyn = chart;
    if (slot.provider === 'zai') State.chartZai = chart;
    if (slot.provider === 'anthropic') State.chartAnth = chart;
    if (slot.provider === 'codex') {
      if (slot.accountKey) State.chartCodexByAccount[slot.accountKey] = chart;
      else State.chartCodex = chart;
    }
  });
}

function buildChartOptions(colors, yMax, range) {
  const rangeKey = (range || '6h').toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : ['24h', '3d'].includes(rangeKey) ? 'hour' : 'hour';
  const displayFormats = {
    minute: 'HH:mm',
    hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm',
    day: 'MMM d'
  };
  return {
    responsive: true,
    maintainAspectRatio: false,
    interaction: { mode: 'index', intersect: false },
    plugins: {
      legend: { labels: legendLabelOptions(colors) },
      tooltip: {
        mode: 'index', intersect: false,
        backgroundColor: colors.surfaceContainer || '#1E1E1E',
        titleColor: colors.onSurface || '#E6E1E5',
        bodyColor: colors.text || '#CAC4D0',
        borderColor: colors.outline || '#938F99',
        borderWidth: 1, padding: 12, displayColors: true, usePointStyle: true,
        callbacks: {
          label: ctx => ctx.parsed.y != null ? `${ctx.dataset.label}: ${ctx.parsed.y.toFixed(1)}%` : null
        }
      }
    },
    scales: {
      x: {
        type: 'time',
        time: { unit: timeUnit, displayFormats },
        grid: { color: colors.grid, drawBorder: false },
        ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' }
      },
      y: { grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, callback: v => v + '%' }, min: 0, max: yMax || 100 }
    }
  };
}

// Get configured poll interval from page (in seconds), default 120s
function getPollIntervalMs() {
  const app = document.querySelector('.app');
  const intervalSec = app ? parseInt(app.dataset.pollInterval, 10) : 120;
  return (intervalSec || 120) * 1000;
}

// Analyze data and return gap indices + point visibility
// Solid lines for continuous data, dotted/faded for gaps
// Chart series keys: every row field except the timestamp and metadata
// fields, which the API prefixes with an underscore (e.g. Anthropic's
// "_source": "statusline" | "api").
function isChartSeriesKey(key) {
  return key !== 'capturedAt' && !String(key).startsWith('_');
}

function processDataWithGaps(dataPoints, range = '6h') {
  // Dynamic gap threshold: multiplier × poll interval
  // 1h: 3 polls, 6h: 5 polls, 24h: 10 polls, 7d: 30 polls, 30d: 60 polls
  const pollMs = getPollIntervalMs();
  const multipliers = {
    '1h': 3,
    '6h': 5,
    '24h': 10,
    '7d': 30,
    '30d': 60
  };
  let gapThresholdMs = pollMs * (multipliers[range] || 5);

  if (!dataPoints || dataPoints.length === 0) return { data: [], gapSegments: new Set(), pointRadii: [] };
  if (dataPoints.length === 1) return { data: dataPoints, gapSegments: new Set(), pointRadii: [2] };

  const gapSegments = new Set();
  const pointRadii = [];
  const getTime = pt => pt.x instanceof Date ? pt.x.getTime() : new Date(pt.x).getTime();

  // Long ranges arrive sampled (about 200 points evenly spread), so normal
  // spacing can exceed the poll-based threshold: 7d samples sit ~50 minutes
  // apart against a 30-minute threshold, which drew every segment as a gap.
  // A real gap is one much longer than the series' typical spacing.
  const spacings = [];
  for (let i = 1; i < dataPoints.length; i++) {
    const d = getTime(dataPoints[i]) - getTime(dataPoints[i - 1]);
    if (d > 0) spacings.push(d);
  }
  if (spacings.length > 0) {
    spacings.sort((a, b) => a - b);
    const median = spacings[Math.floor(spacings.length / 2)];
    gapThresholdMs = Math.max(gapThresholdMs, median * 3);
  }

  for (let i = 0; i < dataPoints.length; i++) {
    const prevGap = i === 0 ? Infinity : getTime(dataPoints[i]) - getTime(dataPoints[i - 1]);
    const nextGap = i === dataPoints.length - 1 ? Infinity : getTime(dataPoints[i + 1]) - getTime(dataPoints[i]);

    // Mark segment as gap
    if (nextGap > gapThresholdMs) {
      gapSegments.add(i);
    }

    // Show point if isolated or at edge of a short burst
    const isIsolated = prevGap > gapThresholdMs && nextGap > gapThresholdMs;
    const isEdgeOfBurst = (prevGap > gapThresholdMs || nextGap > gapThresholdMs);
    pointRadii.push(isIsolated ? 2 : (isEdgeOfBurst ? 1 : 0));
  }

  return { data: dataPoints, gapSegments, pointRadii };
}

// Create segment styling: solid for continuous, dotted/faded for gaps
function getSegmentStyle(gapSegments, baseColor) {
  let fadedColor = baseColor;
  if (baseColor.startsWith('#')) {
    const r = parseInt(baseColor.slice(1, 3), 16);
    const g = parseInt(baseColor.slice(3, 5), 16);
    const b = parseInt(baseColor.slice(5, 7), 16);
    fadedColor = `rgba(${r}, ${g}, ${b}, 0.35)`;
  }
  return {
    borderColor: ctx => gapSegments.has(ctx.p0DataIndex) ? fadedColor : baseColor,
    borderDash: ctx => gapSegments.has(ctx.p0DataIndex) ? [5, 3] : []
  };
}


function updateTimeScale(chart, range) {
  if (!chart || !chart.options || !chart.options.scales || !chart.options.scales.x) return;
  const rangeKey = (range || '6h').toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';
  chart.options.scales.x.time = {
    unit: timeUnit,
    displayFormats: {
      minute: 'HH:mm',
      hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm',
      day: 'MMM d'
    }
  };
}

// ── Cycles Table (client-side search/sort/paginate) ──

async function fetchCycles() {
  if (!shouldShowCyclesTable()) return;
  const requestProvider = getCurrentProvider();
  const requestAccount = requestAccountFor(requestProvider);
  const requestRange = State.cyclesRange;
  const requestSeq = (State.cyclesRequestSeq || 0) + 1;
  State.cyclesRequestSeq = requestSeq;
  const provider = requestProvider;
  const loggingHistoryProviders = new Set(['synthetic', 'zai', 'anthropic', 'copilot', 'codex', 'antigravity', 'minimax', 'gemini', 'cursor', 'grok', 'kimi', 'mistral', 'opencode', 'ollama', 'muse', 'commandcode', 'alibaba', 'moonshot', 'deepseek']);

  // All-accounts overview: fetch each account's logging history and merge,
  // tagging every row with its account name for the combined table.
  if (isAccountsOverviewMode(provider)) {
    const rangeDays = Math.min(30, Math.max(1, Math.ceil(State.cyclesRange / (24 * 60 * 60 * 1000))));
    const dynamicLimit = Math.min(50000, rangeDays * 24 * 60);
    const accounts = overviewAccounts(provider);
    const results = await Promise.all(accounts.map(async (acc) => {
      const url = `/api/logging-history?provider=${provider}&limit=${dynamicLimit}&range=${rangeDays}&account=${encodeURIComponent(acc.id)}`;
      try {
        const r = await authFetch(url);
        if (!r.ok) return { acc, logs: [], quotaNames: [] };
        const d = await r.json();
        return { acc, logs: d.logs || [], quotaNames: d.quotaNames || [] };
      } catch (e) {
        return { acc, logs: [], quotaNames: [] };
      }
    }));
    if (State.cyclesRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (!isAccountsOverviewMode(provider)) return;
    if (State.cyclesRange !== requestRange) return;
    const qn = new Set();
    const merged = [];
    results.forEach(({ acc, logs, quotaNames }) => {
      quotaNames.forEach(n => qn.add(n));
      logs.forEach(log => merged.push({
        cycleId: log.id,
        cycleStart: log.capturedAt,
        cycleEnd: log.capturedAt,
        totalDelta: 0,
        crossQuotas: log.crossQuotas || [],
        _account: acc.name,
      }));
    });
    merged.sort((a, b) => new Date(b.cycleStart).getTime() - new Date(a.cycleStart).getTime());
    State.allCyclesData = merged;
    State.cyclesQuotaNames = [...qn];
    State.cyclesPage = 1;
    State.isLoggingHistory = true;
    renderCyclesTable();
    return;
  }

  if (loggingHistoryProviders.has(provider)) {
    // Convert range from ms to days (min 1, max 30)
    const rangeDays = Math.min(30, Math.max(1, Math.ceil(State.cyclesRange / (24 * 60 * 60 * 1000))));
    // Calculate limit based on range: 1 minute polling = rangeDays * 24 * 60 records
    // Cap at 50000 for performance (enough for ~35 days of 1-minute data)
    const dynamicLimit = Math.min(50000, rangeDays * 24 * 60);
    const accountParam = provider === 'codex' ? codexAccountParam() : provider === 'minimax' ? minimaxAccountParam() : provider === 'alibaba' ? alibabaAccountParam() : provider === 'anthropic' ? anthropicAccountParam() : '';
    const url = `/api/logging-history?provider=${provider}&limit=${dynamicLimit}&range=${rangeDays}${accountParam}`;
    const dataKey = `${provider}${accountParam}`;
    try {
      const res = await authFetch(url);
      if (!res.ok) throw new Error('Failed to fetch logging history');
      const data = await res.json();
      if (State.cyclesRequestSeq !== requestSeq) return;
      if (getCurrentProvider() !== requestProvider) return;
      if (requestAccountChanged(requestProvider, requestAccount)) return;
      if (State.cyclesRange !== requestRange) return;

      State.allCyclesData = (data.logs || []).map(log => ({
        cycleId: log.id,
        cycleStart: log.capturedAt,
        cycleEnd: log.capturedAt,
        totalDelta: 0,
        crossQuotas: log.crossQuotas || [],
      }));
      State.cyclesQuotaNames = data.quotaNames || [];
      if (isBalanceProvider(requestProvider)) State.balanceCurrency = data.currency || '';
      State.cyclesPage = 1;
      State.isLoggingHistory = true;
      State.cyclesDataKey = dataKey;
      State.cyclesFetchFailed = false;
      renderCyclesTable();
    } catch (err) {
      // Still switch to the logging-history columns: the server-rendered
      // fallback has cycle columns. Keep the last rows of this provider and
      // account (stale beats blank), never another account's.
      if (State.cyclesRequestSeq !== requestSeq) return;
      if (getCurrentProvider() !== requestProvider) return;
      if (requestAccountChanged(requestProvider, requestAccount)) return;
      if (State.cyclesRange !== requestRange) return;
      if (State.cyclesDataKey !== dataKey) {
        State.allCyclesData = [];
        State.cyclesQuotaNames = [];
      }
      State.isLoggingHistory = true;
      State.cyclesFetchFailed = true;
      renderCyclesTable();
    }
    return;
  }

  // For both-provider view, keep existing cycle-overview behavior
  let groupBy = 'five_hour';
  const url = `/api/cycle-overview?${providerParam()}&groupBy=${groupBy}&limit=200`;

  try {
    const res = await authFetch(url);
    if (!res.ok) throw new Error('Failed to fetch cycles');
    const data = await res.json();
    if (State.cyclesRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (requestAccountChanged(requestProvider, requestAccount)) return;
    if (State.cyclesRange !== requestRange) return;

    State.allCyclesData = data.cycles || [];
    State.cyclesQuotaNames = data.quotaNames || [];
    State.cyclesPage = 1;
    State.isLoggingHistory = false;
    renderCyclesTable();
  } catch (err) {
    // cycles fetch error - table shows empty state
  }
}

function bucketStartISO(iso, bucketMinutes) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return null;
  const bucketMs = Math.max(1, bucketMinutes) * 60 * 1000;
  return new Date(Math.floor(d.getTime() / bucketMs) * bucketMs).toISOString();
}

function aggregateCyclesByBucket(rows, bucketMinutes) {
  if (!Array.isArray(rows) || rows.length === 0 || bucketMinutes <= 1) return rows;

  const grouped = new Map();
  for (const row of rows) {
    const bucketISO = bucketStartISO(row.cycleStart, bucketMinutes);
    if (!bucketISO) continue;

    // Keep accounts separate when combining the all-accounts overview.
    const groupKey = `${row._account || ''}|${bucketISO}`;
    if (!grouped.has(groupKey)) {
      grouped.set(groupKey, {
        cycleId: row.cycleId,
        cycleStart: bucketISO,
        cycleEnd: row.cycleEnd || null,
        totalDelta: typeof row.totalDelta === 'number' ? row.totalDelta : 0,
        _account: row._account,
        crossQuotas: Array.isArray(row.crossQuotas)
          ? row.crossQuotas.map(cq => ({
              name: cq.name,
              value: cq.value,
              limit: cq.limit,
              percent: cq.percent,
              startPercent: cq.startPercent,
              delta: cq.delta,
            }))
          : [],
      });
      continue;
    }

    const agg = grouped.get(groupKey);
    if (agg.cycleEnd == null) {
      if (row.cycleEnd != null) {
        agg.cycleEnd = row.cycleEnd;
      }
    } else if (row.cycleEnd != null && new Date(row.cycleEnd).getTime() > new Date(agg.cycleEnd).getTime()) {
      agg.cycleEnd = row.cycleEnd;
    }

    if (typeof row.totalDelta === 'number') {
      agg.totalDelta += row.totalDelta;
    }

    const byName = new Map((agg.crossQuotas || []).map(cq => [cq.name, cq]));
    for (const cq of row.crossQuotas || []) {
      if (!byName.has(cq.name)) {
        byName.set(cq.name, {
          name: cq.name,
          value: cq.value,
          limit: cq.limit,
          percent: cq.percent,
          startPercent: cq.startPercent,
          delta: cq.delta,
        });
        continue;
      }
      const existing = byName.get(cq.name);
      if ((cq.percent ?? -1) > (existing.percent ?? -1)) {
        existing.value = cq.value;
        existing.limit = cq.limit;
        existing.percent = cq.percent;
      }
      if (typeof cq.delta === 'number') {
        existing.delta = (typeof existing.delta === 'number' ? existing.delta : 0) + cq.delta;
      }
      if (typeof cq.startPercent === 'number' && (typeof existing.startPercent !== 'number' || cq.startPercent < existing.startPercent)) {
        existing.startPercent = cq.startPercent;
      }
    }
    agg.crossQuotas = [...byName.values()];
  }

  return [...grouped.values()].sort((a, b) => new Date(b.cycleStart).getTime() - new Date(a.cycleStart).getTime());
}

function windowQuotaSampleHTML(quota) {
  if (!quota) return '--';
  const percent = Number.isFinite(quota.percent) ? `${quota.percent.toFixed(1)}%` : '';
  if (quota.format === 'percent') return percent || '--';
  const amount = value => quota.format === 'currency'
    ? `$${Number(value).toFixed(2)}`
    : Number(value).toLocaleString(undefined, { maximumFractionDigits: 4 });
  if (!Number.isFinite(quota.value)) return percent || '--';
  if (!(quota.limit > 0)) return amount(quota.value);
  return `${amount(quota.value)} / ${amount(quota.limit)} <span class="delta">(${percent})</span>`;
}

function renderCyclesTable() {
  const thead = document.getElementById('cycles-thead');
  const tbody = document.getElementById('cycles-tbody');
  const infoEl = document.getElementById('cycles-info');
  const paginationEl = document.getElementById('cycles-pagination');
  if (!thead || !tbody) return;

  const provider = getCurrentProvider();
  const windowProvider = provider === 'opencode' || provider === 'commandcode' || provider === 'alibaba';
  const quotaNames = State.cyclesQuotaNames;
  const usePercent = provider === 'anthropic' || provider === 'copilot' || provider === 'codex' || provider === 'antigravity' || provider === 'minimax' || provider === 'gemini' || provider === 'openrouter' || provider === 'cursor' || provider === 'grok' || provider === 'kimi' || provider === 'mistral' || provider === 'opencode' || provider === 'ollama' || provider === 'alibaba';
  const deltaUsesPercent = usePercent && provider !== 'minimax';
  const isLoggingHistory = State.isLoggingHistory === true;
  const showAccount = isAccountsOverviewMode(provider);
  const accountTh = showAccount ? '<th data-sort-key="account" role="button" tabindex="0">Account <span class="sort-arrow"></span></th>' : '';

  // Build dynamic header
  let headerHtml;
  if (isLoggingHistory) {
    // Logging history: simpler header with # and Time
    headerHtml = `
      <tr>
        ${accountTh}
        <th data-sort-key="id" role="button" tabindex="0"># <span class="sort-arrow"></span></th>
        <th data-sort-key="start" role="button" tabindex="0">Time <span class="sort-arrow"></span></th>`;
  } else {
    // Cycle-based: full header with Start, End, Duration, Total Δ
    headerHtml = `
      <tr>
        ${accountTh}
        <th data-sort-key="id" role="button" tabindex="0">Cycle <span class="sort-arrow"></span></th>
        <th data-sort-key="start" role="button" tabindex="0">Start <span class="sort-arrow"></span></th>
        <th data-sort-key="end" role="button" tabindex="0">End <span class="sort-arrow"></span></th>
        <th data-sort-key="duration" role="button" tabindex="0">Duration <span class="sort-arrow"></span></th>
        <th data-sort-key="totalDelta" role="button" tabindex="0">Total Δ${deltaUsesPercent ? ' %' : ''} <span class="sort-arrow"></span></th>`;
  }

  quotaNames.forEach(qn => {
    const displayName = escapeHTML(getQuotaDisplayName(qn, provider));
    const safeQuotaName = escapeHTML(qn);
    const suffix = usePercent && !windowProvider ? ' %' : '';
    headerHtml += `<th data-sort-key="cq_${safeQuotaName}" role="button" tabindex="0">${displayName}${suffix} <span class="sort-arrow"></span></th>`;
  });
  headerHtml += '</tr>';
  thead.innerHTML = headerHtml;

  // Attach sort handlers to new headers and restore sort indicator
  thead.querySelectorAll('th[data-sort-key]').forEach(th => {
    th.addEventListener('click', () => handleTableSort('cycles', th));
    th.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTableSort('cycles', th); } });
    if (State.cyclesSort.key === th.dataset.sortKey) {
      th.setAttribute('data-sort-dir', State.cyclesSort.dir);
    }
  });

  // Filter by time range
  const now = Date.now();
  const rangeMs = State.cyclesRange;
  const cutoff = now - rangeMs;

  let data = State.allCyclesData.filter(c =>
    new Date(c.cycleStart).getTime() >= cutoff || !c.cycleEnd
  );

  // Apply bucket aggregation (not for logging history - already point-in-time)
  const bucketMinutes = State.cyclesBucket || 1;
  if (!isLoggingHistory) {
    // Collapse duplicate active rows for cycle-based view
    const activeRows = data.filter(c => !c.cycleEnd);
    if (activeRows.length > 1) {
      const startTimes = activeRows.map(r => new Date(r.cycleStart).getTime()).filter(Number.isFinite);
      const earliestStart = startTimes.length ? Math.min(...startTimes) : Date.now();
      const collapsedByQuota = new Map();
      for (const row of activeRows) {
        for (const cq of (row.crossQuotas || [])) {
          const existing = collapsedByQuota.get(cq.name);
          if (!existing || (cq.percent ?? -1) > (existing.percent ?? -1)) {
            collapsedByQuota.set(cq.name, { ...cq });
          }
        }
      }
      const collapsedActive = {
        cycleId: 'active',
        cycleStart: new Date(earliestStart).toISOString(),
        cycleEnd: null,
        totalDelta: activeRows.reduce((sum, r) => sum + (typeof r.totalDelta === 'number' ? r.totalDelta : 0), 0),
        crossQuotas: [...collapsedByQuota.values()],
      };
      data = [collapsedActive, ...data.filter(c => c.cycleEnd)];
    }
    data = aggregateCyclesByBucket(data, bucketMinutes);
  } else if (bucketMinutes > 1) {
    // For logging history with bucket > 1, aggregate snapshots into time buckets
    data = aggregateCyclesByBucket(data, bucketMinutes);
  }

  // Sort
  if (State.cyclesSort.key) {
    const { key, dir } = State.cyclesSort;
    data.sort((a, b) => {
      let va, vb;
      if (key === 'id') { va = a.cycleId; vb = b.cycleId; }
      else if (key === 'start') { va = a.cycleStart; vb = b.cycleStart; }
      else if (key === 'end') { va = a.cycleEnd || ''; vb = b.cycleEnd || ''; }
      else if (key === 'duration') {
        va = a.cycleEnd ? new Date(a.cycleEnd) - new Date(a.cycleStart) : 0;
        vb = b.cycleEnd ? new Date(b.cycleEnd) - new Date(b.cycleStart) : 0;
      }
      else if (key === 'totalDelta') { va = a.totalDelta; vb = b.totalDelta; }
      else if (key === 'account') { va = a._account || ''; vb = b._account || ''; }
      else if (key.startsWith('cq_')) {
        const qn = key.slice(3);
        va = getCrossQuotaPercent(a, qn);
        vb = getCrossQuotaPercent(b, qn);
      }
      else { va = 0; vb = 0; }
      if (va < vb) return dir === 'asc' ? -1 : 1;
      if (va > vb) return dir === 'asc' ? 1 : -1;
      return 0;
    });
  }

  // Pagination
  const pageSize = State.cyclesPageSize || 10;
  const totalRows = data.length;
  const totalPages = pageSize > 0 ? Math.ceil(totalRows / pageSize) : 1;
  if (State.cyclesPage > totalPages) State.cyclesPage = totalPages || 1;
  const page = State.cyclesPage;
  const startIdx = pageSize > 0 ? (page - 1) * pageSize : 0;
  const pageData = pageSize > 0 ? data.slice(startIdx, startIdx + pageSize) : data;

  // Format value with rate: "45.2% [⚡5.2%/hr]"
  const fmtCyclesWithRate = (val, durationHrs, suffix) => {
    if (typeof val !== 'number') return '--';
    const valStr = val.toFixed(1) + suffix;
    if (durationHrs > 0) {
      const rate = val / durationHrs;
      return `${valStr} <span class="rate-indicator">[⚡${rate.toFixed(1)}${suffix}/hr]</span>`;
    }
    return valStr;
  };

  const colCount = (showAccount ? 1 : 0) + (isLoggingHistory ? (2 + quotaNames.length) : (5 + quotaNames.length));

  if (pageData.length === 0) {
    const emptyMsg = isLoggingHistory
      ? (State.cyclesFetchFailed ? 'Could not load logging history. Retrying on the next refresh.' : provider === 'cursor' ? 'No Cursor usage samples in this range.' : 'No logging data in this range.')
      : (provider === 'cursor' ? 'No Cursor billing-cycle samples in this range.' : 'No polling data in this range.');
    tbody.innerHTML = `<tr><td colspan="${colCount}" class="empty-state">${emptyMsg}</td></tr>`;
  } else {
    tbody.innerHTML = pageData.map(row => {
      const start = row.cycleStart || null;
      const end = row.cycleEnd || null;
      const startDate = start ? new Date(start) : null;
      const endDate = end ? new Date(end) : null;
      const suffix = deltaUsesPercent ? '%' : '';

      const accountTd = showAccount ? `<td>${escapeHTML(row._account || '')}</td>` : '';
      let html;
      if (isLoggingHistory) {
        // Logging history: simpler row with # and Time
        html = `<tr>
          ${accountTd}
          <td>${escapeHTML(row.cycleId)}</td>
          <td>${start ? formatDateTime(start) : '--'}</td>`;
      } else {
        // Cycle view: full row with Start, End, Duration, Total Δ
        // Calculate duration: for buckets > 1, use bucket window; otherwise use actual span
        let durationHrs, duration;
        if (bucketMinutes > 1) {
          durationHrs = bucketMinutes / 60;
          duration = bucketMinutes >= 60 ? `${bucketMinutes / 60}h` : `${bucketMinutes}m`;
        } else {
          const durationMs = (startDate && endDate) ? endDate - startDate : 0;
          durationHrs = durationMs / 3600000;
          duration = durationMs > 0 ? formatDuration(Math.floor(durationMs / 1000)) : '--';
        }

        // An active cycle shows its badge in Cycle only; End has no date yet.
        const isActive = !end || row.cycleId === -1 || row.cycleId === 'active';
        let cycleLabel;
        if (bucketMinutes > 1) {
          cycleLabel = start ? formatDateTime(start) : '--';
        } else if (isActive) {
          cycleLabel = '<span class="badge">Active</span>';
        } else {
          cycleLabel = escapeHTML(row.cycleId);
        }

        html = `<tr>
          ${accountTd}
          <td>${cycleLabel}</td>
          <td>${start ? formatDateTime(start) : '--'}</td>
          <td>${end && !isActive ? formatDateTime(end) : '--'}</td>
          <td>${duration}</td>
          <td>${fmtCyclesWithRate(row.totalDelta, durationHrs, suffix)}</td>`;
      }

      quotaNames.forEach(qn => {
        const pct = getCrossQuotaPercent(row, qn);
        const delta = getCrossQuotaDelta(row, qn);
        const cls = getThresholdClass(pct);
        let cellVal = '--';
        if (pct >= 0) {
          if (windowProvider) {
            const quota = getCrossQuotaValue(row, qn);
            const reset = quota?.resetsAt ? ` title="Resets ${escapeHTML(formatDateTime(quota.resetsAt))}"` : '';
            cellVal = `<span${reset}>${windowQuotaSampleHTML(quota)}</span>`;
          } else if (provider === 'minimax') {
            const cq = getCrossQuotaValue(row, qn);
            const used = Number(cq?.value || 0);
            const limit = Number(cq?.limit || 0);
            const percentText = `${pct.toFixed(1)}%`;
            const deltaText = delta == null ? '' : ` <span class="delta">(${delta >= 0 ? '+' : ''}${delta.toFixed(1)}%)</span>`;
            cellVal = limit > 0
              ? `${formatNumber(used)} / ${formatNumber(limit)} <span class="delta">(${percentText})</span>${deltaText}`
              : `${formatNumber(used)} <span class="delta">(${percentText})</span>${deltaText}`;
          } else if (isBalanceProvider(provider)) {
            const cq = getCrossQuotaValue(row, qn);
            cellVal = cq ? escapeHTML(formatBalanceAmount(cq.value, State.balanceCurrency)) : '--';
          } else if (usePercent) {
            cellVal = fmtPctWithDelta(pct, delta);
          } else {
            const cq = getCrossQuotaValue(row, qn);
            cellVal = cq ? formatNumber(cq.value) : pct.toFixed(1) + '%';
          }
        }
        html += `<td class="${cls}">${cellVal}</td>`;
      });

      html += '</tr>';
      return html;
    }).join('');
  }

  // Info
  if (infoEl) {
    const showStart = totalRows > 0 ? startIdx + 1 : 0;
    const showEnd = pageSize > 0 ? Math.min(startIdx + pageSize, totalRows) : totalRows;
    infoEl.textContent = totalRows > 0 ? `Showing ${showStart}-${showEnd} of ${totalRows}` : '';
  }

  // Pagination buttons
  if (paginationEl) {
    paginationEl.innerHTML = renderPagination('cycles', page, totalPages);
  }
}

// ── Sessions Table (client-side search/sort/paginate + expandable rows) ──

async function fetchSessions() {
  if (!shouldShowSessionsTable()) return;
  const requestProvider = getCurrentProvider();
  // Hide sessions section for providers without session tracking.
  const sessionsEl = document.getElementById('sessions-section');
  if (requestProvider === 'minimax' || requestProvider === 'alibaba') {
    if (sessionsEl) sessionsEl.hidden = true;
    return;
  }
  if (sessionsEl) sessionsEl.hidden = false;
  const requestAccount = requestAccountFor(requestProvider);
  const requestSeq = (State.sessionsRequestSeq || 0) + 1;
  State.sessionsRequestSeq = requestSeq;

  try {
    const res = await authFetch(`${API_BASE}/api/sessions?${providerParam()}`);
    if (!res.ok) throw new Error('Failed to fetch sessions');
    const data = await res.json();
    if (State.sessionsRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (requestAccountChanged(requestProvider, requestAccount)) return;

    const provider = requestProvider;

    if (provider === 'both') {
      // "both" response: { synthetic: [...], zai: [...], anthropic: [...], codex: [...] }
      let merged = [];
      if (data.synthetic) merged = merged.concat(data.synthetic.map(s => ({ ...s, _provider: 'Syn' })));
      if (data.zai) merged = merged.concat(data.zai.map(s => ({ ...s, _provider: 'Z.ai' })));
      if (data.anthropic) merged = merged.concat(data.anthropic.map(s => ({ ...s, _provider: 'Anth' })));
      if (data.minimax) merged = merged.concat(data.minimax.map(s => ({ ...s, _provider: 'MiniMax' })));
      if (data.gemini) merged = merged.concat(data.gemini.map(s => ({ ...s, _provider: 'Gemini' })));
      if (data.codex) merged = merged.concat(data.codex.map(s => ({ ...s, _provider: 'Codex' })));
      merged.sort((a, b) => new Date(b.startedAt).getTime() - new Date(a.startedAt).getTime());
      State.allSessionsData = merged;
    } else {
      State.allSessionsData = data;
    }
    State.sessionsPage = 1;
    renderSessionsTable();
    // Update Anthropic session headers with actual quota names after render
    if (getCurrentProvider() === 'anthropic') {
      updateAnthropicSessionHeaders();
    } else if (getCurrentProvider() === 'codex') {
      updateCodexSessionHeaders();
    }
  } catch (err) {
    // sessions fetch error - table shows empty state
  }
}

function getSessionComputedFields(session) {
  const start = new Date(session.startedAt);
  const end = session.endedAt ? new Date(session.endedAt) : new Date();
  const durationMins = Math.round((end - start) / 60000);
  const totalConsumption = (session.maxSubRequests || 0) + (session.maxSearchRequests || 0) + (session.maxToolRequests || 0);
  const durationHours = durationMins / 60;
  const consumptionRate = durationHours > 0 ? totalConsumption / durationHours : 0;
  const snapshotsPerMin = durationMins > 0 ? (session.snapshotCount || 0) / durationMins : 0;
  return {
    start, end, durationMins,
    durationStr: formatDurationMins(durationMins),
    isActive: !session.endedAt,
    totalConsumption, consumptionRate, snapshotsPerMin, durationHours
  };
}

function renderSessionsTable() {
  const tbody = document.getElementById('sessions-tbody');
  const infoEl = document.getElementById('sessions-info');
  const paginationEl = document.getElementById('sessions-pagination');
  if (!tbody) return;

  const provider = getCurrentProvider();
  const isBoth = provider === 'both';
  const isZai = provider === 'zai';
  const isAnthropic = provider === 'anthropic';
  const isCodex = provider === 'codex';
  const isMiniMax = provider === 'minimax';
  const isAntigravity = provider === 'antigravity';
  const isGemini = provider === 'gemini';
  const colSpan = isBoth ? 6 : isZai ? 5 : isCodex ? 6 : isMiniMax ? 6 : isAntigravity ? 7 : isGemini ? 7 : 7;

  let data = State.allSessionsData.map((s, i) => ({ ...s, _computed: getSessionComputedFields(s), _index: i }));

  // Sort
  if (State.sessionsSort.key) {
    const dir = State.sessionsSort.dir === 'asc' ? 1 : -1;
    data.sort((a, b) => {
      let va, vb;
      switch (State.sessionsSort.key) {
        case 'id': va = a.id; vb = b.id; break;
        case 'start': va = a._computed.start.getTime(); vb = b._computed.start.getTime(); break;
        case 'end': va = a._computed.end.getTime(); vb = b._computed.end.getTime(); break;
        case 'duration': va = a._computed.durationMins; vb = b._computed.durationMins; break;
        case 'snapshots': va = a.snapshotCount || 0; vb = b.snapshotCount || 0; break;
        case 'sub': va = a.maxSubRequests; vb = b.maxSubRequests; break;
        case 'search': va = a.maxSearchRequests; vb = b.maxSearchRequests; break;
        case 'tool': va = a.maxToolRequests; vb = b.maxToolRequests; break;
        case 'provider': va = a._provider || ''; vb = b._provider || ''; break;
        default: va = 0; vb = 0;
      }
      return va > vb ? dir : va < vb ? -dir : 0;
    });
  }

  const total = data.length;
  const pageSize = State.sessionsPageSize;
  const totalPages = pageSize > 0 ? Math.max(1, Math.ceil(total / pageSize)) : 1;
  if (State.sessionsPage > totalPages) State.sessionsPage = totalPages;
  const page = State.sessionsPage;
  const startIdx = pageSize > 0 ? (page - 1) * pageSize : 0;
  const pageData = pageSize > 0 ? data.slice(startIdx, startIdx + pageSize) : data;

  if (infoEl) {
    if (total === 0) {
      // The empty row already says so.
      infoEl.textContent = '';
    } else {
      infoEl.textContent = `Showing ${startIdx + 1}-${Math.min(startIdx + pageData.length, total)} of ${total}`;
    }
  }

  if (total === 0) {
    tbody.innerHTML = `<tr><td colspan="${colSpan}" class="empty-state">No sessions recorded yet.</td></tr>`;
  } else if (isBoth) {
    // Both: show Provider, Session, Start, End, Duration, Snapshots
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      return `<tr class="session-row">
        <td><span class="badge">${escapeHTML(session._provider || '-')}</span></td>
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${session.snapshotCount || 0}</td>
      </tr>`;
    }).join('');
  } else if (isZai) {
    // Z.ai: show Session, Start, End, Duration, Snapshots
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${session.snapshotCount || 0}</td>
      </tr>`;
      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="${colSpan}">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">Poll Interval</span>
                <span class="detail-value">${session.pollInterval ? Math.round(session.pollInterval / 1000) : '-'}s</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Duration</span>
                <span class="detail-value">${c.durationStr}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  } else if (isAnthropic) {
    // Anthropic: show Session, Start, End, Duration, + dynamic quota columns (max 3)
    // Labels come from State.anthropicSessionQuotas (populated on first current-data fetch)
    const lbl0 = getAnthropicSessionLabel(0);
    const lbl1 = getAnthropicSessionLabel(1);
    const lbl2 = getAnthropicSessionLabel(2);
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const fmtPct = (v) => v != null ? v.toFixed(1) + '%' : '-';
      const fmtDelta = (start, end) => {
        const d = (end || 0) - (start || 0);
        return d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
      };
      // Format with delta inline: "45.2% (+12.3%)"
      const fmtWithDelta = (start, max) => {
        const pct = max != null ? max.toFixed(1) + '%' : '-';
        if (start == null || max == null) return pct;
        const d = max - start;
        const delta = d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
        return `${pct} <span class="delta">(${delta})</span>`;
      };
      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${fmtWithDelta(session.startSubRequests, session.maxSubRequests)}</td>
        <td>${fmtWithDelta(session.startSearchRequests, session.maxSearchRequests)}</td>
        <td>${fmtWithDelta(session.startToolRequests, session.maxToolRequests)}</td>
      </tr>`;
      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="${colSpan}">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">${lbl0}</span>
                <span class="detail-value">${fmtPct(session.startSubRequests)} &rarr; ${fmtPct(session.maxSubRequests)} (${fmtDelta(session.startSubRequests, session.maxSubRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">${lbl1}</span>
                <span class="detail-value">${fmtPct(session.startSearchRequests)} &rarr; ${fmtPct(session.maxSearchRequests)} (${fmtDelta(session.startSearchRequests, session.maxSearchRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">${lbl2}</span>
                <span class="detail-value">${fmtPct(session.startToolRequests)} &rarr; ${fmtPct(session.maxToolRequests)} (${fmtDelta(session.startToolRequests, session.maxToolRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Duration</span>
                <span class="detail-value">${c.durationStr}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  } else if (isCodex) {
    // Codex: show Session, Start, End, Duration, 2 dynamic quota columns
    const codexLabel0 = getCodexSessionLabel(0);
    const codexLabel1 = getCodexSessionLabel(1);
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const fmtPct = (v) => v != null ? v.toFixed(1) + '%' : '-';
      const fmtDelta = (start, end) => {
        const d = (end || 0) - (start || 0);
        return d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
      };
      const fmtWithDelta = (start, max) => {
        const pct = max != null ? max.toFixed(1) + '%' : '-';
        if (start == null || max == null) return pct;
        const d = max - start;
        const delta = d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
        return `${pct} <span class="delta">(${delta})</span>`;
      };
      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${fmtWithDelta(session.startSubRequests, session.maxSubRequests)}</td>
        <td>${fmtWithDelta(session.startSearchRequests, session.maxSearchRequests)}</td>
      </tr>`;
      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="${colSpan}">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">${escapeHTML(codexLabel0)}</span>
                <span class="detail-value">${fmtPct(session.startSubRequests)} &rarr; ${fmtPct(session.maxSubRequests)} (${fmtDelta(session.startSubRequests, session.maxSubRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">${escapeHTML(codexLabel1)}</span>
                <span class="detail-value">${fmtPct(session.startSearchRequests)} &rarr; ${fmtPct(session.maxSearchRequests)} (${fmtDelta(session.startSearchRequests, session.maxSearchRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Duration</span>
                <span class="detail-value">${c.durationStr}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  } else if (isMiniMax) {
    // Helper to get current MiniMax plan quota total from loaded card data
    function _minimaxQuotaTotal() {
      for (const [key, q] of Object.entries(State.currentQuotas || {})) {
        if (q && q.total > 0 && String(key).startsWith('minimax')) return q.total;
      }
      return 0;
    }
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const startUsed = Number(session.startSubRequests || 0);
      const peakUsed = Number(session.maxSubRequests || 0);
      const sessionDelta = Math.max(0, peakUsed - startUsed);
      const hourlyRate = c.durationHours > 0 ? sessionDelta / c.durationHours : 0;

      const quotaTotal = _minimaxQuotaTotal();
      const peakPct = quotaTotal > 0 ? ((peakUsed / quotaTotal) * 100).toFixed(1) + '%' : '';
      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '<span class="badge badge-active">Active</span>'}</td>
        <td>${c.durationStr}</td>
        <td>${formatNumber(peakUsed)}${peakPct ? ' (' + peakPct + ')' : ''}</td>
        <td>${formatNumber(sessionDelta)}</td>
        <td>${session.snapshotCount || 0}</td>
      </tr>`;

      // Weekly quota data (repurposed fields: searchRequests=weekly, toolRequests=weeklyTotal)
      const weeklyPeak = Number(session.maxSearchRequests || 0);
      const weeklyStart = Number(session.startSearchRequests || 0);
      const weeklyTotal = Number(session.maxToolRequests || 0);
      const weeklyDelta = Math.max(0, weeklyPeak - weeklyStart);
      const weeklyPct = weeklyTotal > 0 ? ((weeklyPeak / weeklyTotal) * 100).toFixed(1) + '%' : '';
      const hasWeekly = weeklyTotal > 0;

      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="${colSpan}">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">Quota Pool</span>
                <span class="detail-value">MiniMax Coding Plan</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Start Used</span>
                <span class="detail-value">${formatNumber(startUsed)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Peak Used</span>
                <span class="detail-value">${formatNumber(peakUsed)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Session Delta</span>
                <span class="detail-value">${formatNumber(sessionDelta)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Burn Rate</span>
                <span class="detail-value">${hourlyRate > 0 ? `${formatNumber(hourlyRate)}/hr` : '0/hr'}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              ${hasWeekly ? `
              <div class="detail-item" style="grid-column: 1 / -1; border-top: 1px solid var(--border-default, #e0e0e0); padding-top: 8px; margin-top: 4px;">
                <span class="detail-label" style="font-weight: 600;">Weekly Quota</span>
                <span class="detail-value">${formatNumber(weeklyPeak)} / ${formatNumber(weeklyTotal)}${weeklyPct ? ' (' + weeklyPct + ')' : ''}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Weekly Start</span>
                <span class="detail-value">${formatNumber(weeklyStart)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Weekly Delta</span>
                <span class="detail-value">${formatNumber(weeklyDelta)}</span>
              </div>` : ''}
            </div>
          </div>
        </td>
      </tr>`;

      return mainRow + detailRow;
    }).join('');
  } else if (provider === 'antigravity') {
    // Antigravity: show Session, Start, End, Duration, and grouped quota usage
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const fmtPct = (v) => v != null ? v.toFixed(1) + '%' : '-';
      const fmtDelta = (start, end) => {
        const d = (end || 0) - (start || 0);
        return d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
      };
      const fmtWithDelta = (start, max) => {
        const pct = max != null ? max.toFixed(1) + '%' : '-';
        if (start == null || max == null) return pct;
        const d = max - start;
        const delta = d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
        return `${pct} <span class="delta">(${delta})</span>`;
      };

      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${fmtWithDelta(session.startSubRequests, session.maxSubRequests)}</td>
        <td>${fmtWithDelta(session.startSearchRequests, session.maxSearchRequests)}</td>
      </tr>`;

      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="6">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">Claude + GPT Quota</span>
                <span class="detail-value">${fmtPct(session.startSubRequests)} &rarr; ${fmtPct(session.maxSubRequests)} (${fmtDelta(session.startSubRequests, session.maxSubRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Gemini Quota</span>
                <span class="detail-value">${fmtPct(session.startSearchRequests)} &rarr; ${fmtPct(session.maxSearchRequests)} (${fmtDelta(session.startSearchRequests, session.maxSearchRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Duration</span>
                <span class="detail-value">${c.durationStr}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  } else if (isGemini) {
    // Gemini: show Session, Start, End, Duration, and per-model usage percentages
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const fmtPct = (v) => v != null ? v.toFixed(1) + '%' : '-';
      const fmtDelta = (start, end) => {
        const d = (end || 0) - (start || 0);
        return d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
      };
      const fmtWithDelta = (start, max) => {
        const pct = max != null ? max.toFixed(1) + '%' : '-';
        if (start == null || max == null) return pct;
        const d = max - start;
        const delta = d >= 0 ? `+${d.toFixed(1)}%` : `${d.toFixed(1)}%`;
        return `${pct} <span class="delta">(${delta})</span>`;
      };

      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${fmtWithDelta(session.startSubRequests, session.maxSubRequests)}</td>
        <td>${fmtWithDelta(session.startSearchRequests, session.maxSearchRequests)}</td>
        <td>${fmtWithDelta(session.startToolRequests, session.maxToolRequests)}</td>
      </tr>`;

      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="7">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">Model Quota 1</span>
                <span class="detail-value">${fmtPct(session.startSubRequests)} &rarr; ${fmtPct(session.maxSubRequests)} (${fmtDelta(session.startSubRequests, session.maxSubRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Model Quota 2</span>
                <span class="detail-value">${fmtPct(session.startSearchRequests)} &rarr; ${fmtPct(session.maxSearchRequests)} (${fmtDelta(session.startSearchRequests, session.maxSearchRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Model Quota 3</span>
                <span class="detail-value">${fmtPct(session.startToolRequests)} &rarr; ${fmtPct(session.maxToolRequests)} (${fmtDelta(session.startToolRequests, session.maxToolRequests)})</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Duration</span>
                <span class="detail-value">${c.durationStr}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  } else {
    // Synthetic: show Session, Start, End, Duration, Sub, Search, Tool
    tbody.innerHTML = pageData.map(session => {
      const c = session._computed;
      const isExpanded = State.expandedSessionId === session.id;
      const mainRow = `<tr class="session-row" role="button" tabindex="0" data-session-id="${session.id}">
        <td>${session.id.slice(0, 8)}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.start.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</td>
        <td>${session.endedAt ? new Date(session.endedAt).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : 'Active'}</td>
        <td>${c.durationStr}</td>
        <td>${formatNumber(session.maxSubRequests)}</td>
        <td>${formatNumber(session.maxSearchRequests)}</td>
        <td>${formatNumber(session.maxToolRequests)}</td>
      </tr>`;
      const detailRow = `<tr class="session-detail-row ${isExpanded ? 'expanded' : ''}" data-detail-for="${session.id}">
        <td colspan="${colSpan}">
          <div class="session-detail-content">
            <div class="session-detail-grid">
              <div class="detail-item">
                <span class="detail-label">Sub Max</span>
                <span class="detail-value">${formatNumber(session.maxSubRequests)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Search Max</span>
                <span class="detail-value">${formatNumber(session.maxSearchRequests)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Tool Max</span>
                <span class="detail-value">${formatNumber(session.maxToolRequests)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Total Consumption</span>
                <span class="detail-value">${formatNumber(c.totalConsumption)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Rate</span>
                <span class="detail-value">${formatNumber(c.consumptionRate)}/hr</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots/min</span>
                <span class="detail-value">${c.snapshotsPerMin.toFixed(2)}</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Poll Interval</span>
                <span class="detail-value">${session.pollInterval ? Math.round(session.pollInterval / 1000) : '-'}s</span>
              </div>
              <div class="detail-item">
                <span class="detail-label">Snapshots</span>
                <span class="detail-value">${session.snapshotCount || 0}</span>
              </div>
            </div>
          </div>
        </td>
      </tr>`;
      return mainRow + detailRow;
    }).join('');
  }

  // Pagination
  if (paginationEl) {
    paginationEl.innerHTML = (pageSize > 0 && totalPages > 1) ? renderPagination('sessions', page, totalPages) : '';
  }
}

// ── Session Row Expansion ──

function handleSessionRowClick(e) {
  const row = e.target.closest('.session-row');
  if (!row) return;
  const sessionId = row.dataset.sessionId;
  if (State.expandedSessionId === sessionId) {
    State.expandedSessionId = null;
  } else {
    State.expandedSessionId = sessionId;
  }
  // Toggle expansion without full re-render for smoothness
  document.querySelectorAll('.session-detail-row').forEach(dr => {
    dr.classList.toggle('expanded', dr.dataset.detailFor === State.expandedSessionId);
  });
}

// ── Table Sort ──

function handleTableSort(tableId, th) {
  const key = th.dataset.sortKey;
  if (!key) return;

  const table = th.closest('table');
  // Clear other sort indicators in this table
  table.querySelectorAll('th[data-sort-key]').forEach(h => {
    if (h !== th) h.removeAttribute('data-sort-dir');
  });

  const currentDir = th.getAttribute('data-sort-dir');
  const newDir = currentDir === 'asc' ? 'desc' : 'asc';
  th.setAttribute('data-sort-dir', newDir);

  if (tableId === 'cycles') {
    State.cyclesSort = { key, dir: newDir };
    State.cyclesPage = 1;
    renderCyclesTable();
  } else if (tableId === 'sessions') {
    State.sessionsSort = { key, dir: newDir };
    State.sessionsPage = 1;
    renderSessionsTable();
  } else if (tableId === 'overview') {
    State.overviewSort = { key, dir: newDir };
    State.overviewPage = 1;
    renderOverviewTable();
  }
}

// ── KPI Card Modal ──

function openModal(quotaType, providerOverride) {
  const modal = document.getElementById('detail-modal');
  const titleEl = document.getElementById('modal-title');
  const bodyEl = document.getElementById('modal-body');
  if (!modal || !bodyEl) return;

  // In "both" mode with a specific provider override, resolve the correct state key
  const currentProv = getCurrentProvider();
  const effectiveProvider = (currentProv === 'both' && providerOverride) ? providerOverride : currentProv;

  let quotaKey = quotaType;
  if (currentProv === 'both' && providerOverride === 'synthetic' && quotaType === 'toolCalls') {
    quotaKey = 'toolCalls_syn';
  } else if (currentProv === 'both' && providerOverride === 'zai' && quotaType === 'toolCalls') {
    quotaKey = 'toolCalls_zai';
  }

  const data = State.currentQuotas[quotaKey];
  if (!data) return;

  const zaiQuotaNames = {
    tokensLimit: zaiQuotaLabel('tokensLimit', 'Tokens Limit'),
    timeLimit: zaiQuotaLabel('timeLimit', 'Time Limit'),
    toolCalls: 'Tool Calls',
  };
  const names = effectiveProvider === 'zai' ? zaiQuotaNames : quotaNames;
  titleEl.textContent = names[quotaType] || quotaType;

  const statusCfg = statusConfig[data.status] || statusConfig.healthy;
  const timeLeft = formatDuration(data.timeUntilResetSeconds);
  const pctUsed = data.percent.toFixed(1);
  const remaining = data.limit - data.usage;

  bodyEl.innerHTML = `
    <div class="modal-kpi-row">
      <div class="modal-kpi">
        <div class="modal-kpi-value">${pctUsed}%</div>
        <div class="modal-kpi-label">Usage</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value">${formatNumber(data.usage)}</div>
        <div class="modal-kpi-label">Used</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value">${formatNumber(remaining)}</div>
        <div class="modal-kpi-label">Remaining</div>
      </div>
      <div class="modal-kpi">
        <div class="modal-kpi-value">${timeLeft}</div>
        <div class="modal-kpi-label">Until Reset</div>
      </div>
    </div>
    <h3 class="modal-section-title">Usage History</h3>
    <div class="modal-chart-container">
      <canvas id="modal-chart"></canvas>
    </div>
    ${data.insight ? `<h3 class="modal-section-title">Insight</h3><div class="modal-insight">${escapeHTML(data.insight)}</div>` : ''}
    <h3 class="modal-section-title">Recent Cycles</h3>
    <div class="table-wrapper">
      <table class="data-table" id="modal-cycles-table">
        <thead><tr><th>Cycle</th><th>Duration</th><th>Peak</th><th>Total</th><th>Rate</th></tr></thead>
        <tbody id="modal-cycles-tbody"><tr><td colspan="5" class="empty-state">Loading...</td></tr></tbody>
      </table>
    </div>
  `;

  showDetailModal(modal);

  // Fetch modal-specific data (use effectiveProvider to avoid "both" API responses)
  loadModalChart(quotaType, effectiveProvider);
  loadModalCycles(quotaType, effectiveProvider);
}

async function loadModalChart(quotaType, effectiveProvider) {
  const ctx = document.getElementById('modal-chart');
  if (!ctx || typeof Chart === 'undefined') return;

  // Destroy previous modal chart
  if (State.modalChart) {
    State.modalChart.destroy();
    State.modalChart = null;
  }

  const range = State.currentRange || '6h';
  const rangeKey = range.toLowerCase();
  const timeUnit = ['7d', '30d', '15d'].includes(rangeKey) ? 'day' : 'hour';

  const provider = effectiveProvider || getCurrentProvider();
  try {
    const res = await authFetch(`${API_BASE}/api/history?range=${range}&provider=${provider}`);
    if (!res.ok) return;
    const data = await res.json();
    if (!Array.isArray(data) || data.length === 0) return;
    const historyRows = data;
    let datasetKey;
    if (provider === 'zai') {
      datasetKey = quotaType === 'tokensLimit' ? 'tokensPercent' : quotaType === 'toolCalls' ? 'toolCallsPercent' : 'timePercent';
    } else {
      datasetKey = quotaType === 'subscription' ? 'subscriptionPercent' : quotaType === 'search' ? 'searchPercent' : 'toolCallsPercent';
    }
    const style = getComputedStyle(document.documentElement);
    const colorMap = { subscription: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', search: style.getPropertyValue('--chart-search').trim() || '#F59E0B', toolCalls: style.getPropertyValue('--chart-toolcalls').trim() || '#3B82F6', tokensLimit: style.getPropertyValue('--chart-subscription').trim() || '#0D9488', timeLimit: style.getPropertyValue('--chart-search').trim() || '#F59E0B' };
    const bgMap = { subscription: 'rgba(13,148,136,0.08)', search: 'rgba(245,158,11,0.08)', toolCalls: 'rgba(59,130,246,0.08)', tokensLimit: 'rgba(13,148,136,0.08)', timeLimit: 'rgba(245,158,11,0.08)' };

    const colors = getThemeColors();
    const rawData = historyRows.map(d => ({ x: new Date(d.capturedAt), y: d[datasetKey] }));
    const processed = processDataWithGaps(rawData, range);
    const maxVal = Math.max(...historyRows.map(d => d[datasetKey]), 0);

    // Dynamic Y-axis: if max is 0 or very low, show up to 10%
    // Otherwise add 20% padding, rounded to nearest 5
    let yMax;
    if (maxVal <= 0) {
      yMax = 10;
    } else if (maxVal < 5) {
      yMax = 10;
    } else {
      yMax = Math.min(Math.max(Math.ceil((maxVal * 1.2) / 5) * 5, 10), 100);
    }

    State.modalChart = new Chart(ctx, {
      type: 'line',
      data: {
        datasets: [{
          label: (provider === 'zai'
            ? { tokensLimit: zaiQuotaLabel('tokensLimit', 'Tokens Limit'), timeLimit: zaiQuotaLabel('timeLimit', 'Time Limit'), toolCalls: 'Tool Calls' }
            : quotaNames)[quotaType] || quotaType,
          data: processed.data,
          borderColor: colorMap[quotaType] || '#3B82F6',
          backgroundColor: bgMap[quotaType] || 'rgba(59,130,246,0.08)',
          fill: true,
          tension: 0.3,
          borderWidth: 2.5,
          pointRadius: processed.pointRadii,
          pointHoverRadius: 5,
          spanGaps: true,
          segment: getSegmentStyle(processed.gapSegments, colorMap[quotaType] || '#3B82F6')
        }]
      },
      options: {
        responsive: true,
        maintainAspectRatio: false,
        plugins: {
          legend: { display: false },
          tooltip: {
            backgroundColor: colors.surfaceContainer,
            titleColor: colors.onSurface,
            bodyColor: colors.text,
            borderColor: colors.outline,
            borderWidth: 1,
            callbacks: { label: c => `${c.parsed.y.toFixed(1)}%` }
          }
        },
        scales: {
          x: { type: 'time', time: { unit: timeUnit, displayFormats: { minute: 'HH:mm', hour: ['7d', '30d', '15d', '24h', '3d'].includes(rangeKey) ? 'MMM d, HH:mm' : 'HH:mm', day: 'MMM d' } }, grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, maxTicksLimit: 6, source: 'auto' } },
          y: { grid: { color: colors.grid, drawBorder: false }, ticks: { color: colors.text, callback: v => v + '%' }, min: 0, max: yMax }
        }
      }
    });
  } catch (err) {
    // modal chart error - non-critical
  }
}

async function loadModalCycles(quotaType, effectiveProvider) {
  const provider = effectiveProvider || getCurrentProvider();
  let apiType;
  if (provider === 'zai') {
    apiType = quotaType === 'tokensLimit' ? 'tokens' : 'time';
  } else {
    apiType = quotaType === 'toolCalls' ? 'toolcall' : quotaType;
  }
  try {
    const accountParam = provider === 'codex' ? codexAccountParam() : provider === 'minimax' ? minimaxAccountParam() : provider === 'alibaba' ? alibabaAccountParam() : '';
    const res = await authFetch(`${API_BASE}/api/cycles?type=${apiType}&provider=${provider}${accountParam}`);
    if (!res.ok) return;
    const cycles = await res.json();

    const tbody = document.getElementById('modal-cycles-tbody');
    if (!tbody) return;

    const recent = cycles.slice(0, 5);
    if (recent.length === 0) {
      tbody.innerHTML = '<tr><td colspan="5" class="empty-state">No cycles yet.</td></tr>';
      return;
    }

    tbody.innerHTML = recent.map(cycle => {
      const c = getCycleComputedFields(cycle);
      return `<tr>
        <td>#${cycle.id}${c.isActive ? ' <span class="badge">Active</span>' : ''}</td>
        <td>${c.durationStr}</td>
        <td>${formatNumber(cycle.peakRequests)}</td>
        <td>${formatNumber(cycle.totalDelta)}</td>
        <td>${c.durationMins > 0 ? formatNumber(c.rate) + '/hr' : '-'}</td>
      </tr>`;
    }).join('');
  } catch (err) {
    // modal cycles error - non-critical
  }
}

function closeModal() {
  const modal = document.getElementById('detail-modal');
  if (!modal || modal.hidden) return;
  hideDetailModal(modal);
  // Destroy modal chart to free memory
  if (State.modalChart) {
    State.modalChart.destroy();
    State.modalChart = null;
  }
}

// ── Event Setup ──

function setupRangeSelector() {
  const buttons = document.querySelectorAll('.range-btn');
  buttons.forEach(btn => {
    btn.addEventListener('click', () => {
      buttons.forEach(b => b.classList.remove('active'));
      btn.classList.add('active');
      fetchHistory(btn.dataset.range);
    });
  });
}

function setupAPIIntegrationsMetricSelector() {
  const select = document.getElementById('api-integrations-metric-select');
  if (!select) return;
  const metric = normalizeAPIIntegrationsMetric(State.apiIntegrationsSelectedMetric);
  State.apiIntegrationsSelectedMetric = metric;
  if (![...select.options].some((option) => option.value === metric)) {
    select.value = 'tokenPerCall';
  } else {
    select.value = metric;
  }
  select.addEventListener('change', () => {
    State.apiIntegrationsSelectedMetric = normalizeAPIIntegrationsMetric(select.value);
    saveAPIIntegrationsMetric(State.apiIntegrationsSelectedMetric);
    renderAPIIntegrationsChart(State.currentRange || '6h');
  });
}

function setupCycleFilters() {
  // Range pills
  const rangePills = document.getElementById('cycle-range-pills');
  if (rangePills) {
    rangePills.addEventListener('click', (e) => {
      const pill = e.target.closest('.filter-pill');
      if (!pill) return;
      rangePills.querySelectorAll('.filter-pill').forEach(p => p.classList.remove('active'));
      pill.classList.add('active');
      State.cyclesRange = parseInt(pill.dataset.range, 10);
      State.cyclesPage = 1;
      fetchCycles(); // Re-fetch with new range
    });
  }

  // Grouping window pills - dynamic based on poll interval
  const bucketPills = document.getElementById('cycles-bucket-pills');
  if (bucketPills) {
    const appEl = document.querySelector('.app[data-poll-interval]');
    const pollSec = parseInt(appEl?.dataset.pollInterval || '300', 10);
    const pollMin = Math.max(1, Math.round(pollSec / 60));
    const multipliers = [1, 3, 6, 12];
    const buckets = multipliers.map(m => m * pollMin);
    // Set default bucket to 1x poll interval
    State.cyclesBucket = buckets[0];
    bucketPills.innerHTML = buckets.map((mins, i) => {
      const label = mins >= 60 ? `${mins / 60}h` : `${mins}m`;
      return `<button class="filter-pill${i === 0 ? ' active' : ''}" data-bucket-minutes="${mins}">${label}</button>`;
    }).join('');

    bucketPills.addEventListener('click', (e) => {
      const pill = e.target.closest('.filter-pill');
      if (!pill) return;
      bucketPills.querySelectorAll('.filter-pill').forEach(p => p.classList.remove('active'));
      pill.classList.add('active');
      const mins = parseInt(pill.dataset.bucketMinutes, 10);
      State.cyclesBucket = Number.isFinite(mins) && mins > 0 ? mins : 1;
      State.cyclesPage = 1;
      renderCyclesTable();
    });
  }
}

function initCollapsibleSections() {
  const storageKey = 'onwatch-collapsed-sections';
  let stored = {};
  try {
    const raw = localStorage.getItem(storageKey);
    if (raw) stored = JSON.parse(raw);
  } catch (e) {
    stored = {};
  }

  const sections = document.querySelectorAll('.section-collapsible');
  sections.forEach((section) => {
    const sectionID = section.id;
    if (!sectionID) return;
    const toggle = section.querySelector(`.section-toggle[data-section-id="${sectionID}"]`);
    if (!toggle) return;

    const text = toggle.querySelector('.section-toggle-text');
    const applyCollapsedState = (collapsed) => {
      section.classList.toggle('section-collapsed', collapsed);
      toggle.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      if (text) text.textContent = collapsed ? 'Expand' : 'Collapse';
    };

    applyCollapsedState(Boolean(stored[sectionID]));

    toggle.addEventListener('click', () => {
      const collapsed = !section.classList.contains('section-collapsed');
      applyCollapsedState(collapsed);
      stored[sectionID] = collapsed;
      try {
        localStorage.setItem(storageKey, JSON.stringify(stored));
      } catch (e) {
        // silent
      }
    });
  });
}

function setupPasswordToggle() {
  const toggle = document.querySelector('.toggle-password');
  const input = document.getElementById('password');
  if (toggle && input) {
    toggle.addEventListener('click', () => {
      const isVisible = input.type === 'text';
      input.type = isVisible ? 'password' : 'text';
      toggle.classList.toggle('showing', !isVisible);
    });
  }
}

// ── Cycle Overview ──

function getOverviewCategories() {
  const provider = getCurrentProvider();
  if (provider === 'both') {
    // Merge all categories
    return [
      ...(renewalCategories.anthropic || []),
      ...(renewalCategories.synthetic || []),
      ...(renewalCategories.zai || []),
      ...(renewalCategories.copilot || []),
      ...renewalCategories.codex || [],
      ...(renewalCategories.antigravity || []),
      ...(renewalCategories.minimax || []),
      ...(renewalCategories.openrouter || []),
      ...(renewalCategories.gemini || []),
      ...(renewalCategories.cursor || [])
    ];
  }
  if (provider === 'codex') {
    const codexCategories = renewalCategories.codex || [];
    const visible = new Set((State.codexQuotaNames || []).filter(Boolean));
    if (visible.size > 0) {
      return codexCategories.filter(cat => visible.has(cat.groupBy));
    }
    if (isCodexFreePlan(State.codexPlanType)) {
      return codexCategories.filter(cat => cat.groupBy !== 'five_hour');
    }
    return codexCategories;
  }
  return renewalCategories[provider] || [];
}

async function setupOverviewControls() {
  const pillsContainer = document.getElementById('overview-period-pills');
  if (!pillsContainer) return;

  const categories = getOverviewCategories();
  if (categories.length === 0) {
    pillsContainer.innerHTML = '<span class="filter-label">No categories available</span>';
    State.overviewGroupBy = null;
    return;
  }

  const hasCurrent = categories.some(cat => cat.groupBy === State.overviewGroupBy);
  if (!hasCurrent) {
    State.overviewGroupBy = categories[0].groupBy;
  }

  pillsContainer.innerHTML = categories.map((cat) =>
    `<button class="filter-pill ${cat.groupBy === State.overviewGroupBy ? 'active' : ''}" data-group-by="${escapeHTML(cat.groupBy)}">${escapeHTML(cat.label)}</button>`
  ).join('');

  // Click handler for pills
  pillsContainer.onclick = (e) => {
    const pill = e.target.closest('.filter-pill');
    if (!pill) return;
    pillsContainer.querySelectorAll('.filter-pill').forEach(p => p.classList.remove('active'));
    pill.classList.add('active');
    State.overviewGroupBy = pill.dataset.groupBy;
    State.overviewPage = 1;
    fetchCycleOverview();
  };

  // Page size
  const pageSizeEl = document.getElementById('overview-page-size');
  if (pageSizeEl) {
    pageSizeEl.onchange = () => {
      State.overviewPageSize = parseInt(pageSizeEl.value, 10);
      State.overviewPage = 1;
      renderOverviewTable();
    };
  }
}

function syncCodexOverviewControls() {
  if (getCurrentProvider() !== 'codex') return;
  setupOverviewControls().then(() => {
    const section = document.querySelector('.cycle-overview-section');
    if (section && !section.hidden) {
      fetchCycleOverview();
    }
  });
}

// Truncate label for pill buttons
function truncateLabel(str, maxLen) {
  if (!str || str.length <= maxLen) return str;
  return str.substring(0, maxLen - 1) + '…';
}

async function fetchCycleOverview() {
  if (!shouldShowOverviewTable()) return;
  const provider = getCurrentProvider();
  const requestProvider = provider;
  const requestAccount = requestAccountFor(requestProvider);
  const categories = getOverviewCategories();
  if (categories.length === 0) return;
  if (!categories.some(cat => cat.groupBy === State.overviewGroupBy)) {
    State.overviewGroupBy = categories[0].groupBy;
  }
  if (!State.overviewGroupBy) return;
  const requestGroupBy = State.overviewGroupBy;
  const requestSeq = (State.overviewRequestSeq || 0) + 1;
  State.overviewRequestSeq = requestSeq;

  // All-accounts overview: merge each account's cycle overview, tagged by account.
  if (isAccountsOverviewMode(provider)) {
    const accounts = overviewAccounts(provider);
    const results = await Promise.all(accounts.map(async (acc) => {
      const url = `/api/cycle-overview?provider=${provider}&groupBy=${requestGroupBy}&limit=50&account=${encodeURIComponent(acc.id)}`;
      try {
        const r = await authFetch(url);
        if (!r.ok) return { acc, cycles: [], quotaNames: [] };
        const d = await r.json();
        return { acc, cycles: d.cycles || [], quotaNames: d.quotaNames || [] };
      } catch (e) {
        return { acc, cycles: [], quotaNames: [] };
      }
    }));
    if (State.overviewRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (!isAccountsOverviewMode(provider)) return;
    if (State.overviewGroupBy !== requestGroupBy) return;
    const qn = new Set();
    const merged = [];
    results.forEach(({ acc, cycles, quotaNames }) => {
      quotaNames.forEach(n => qn.add(n));
      cycles.forEach(c => merged.push({ ...c, _account: acc.name }));
    });
    merged.sort((a, b) => new Date(b.cycleStart).getTime() - new Date(a.cycleStart).getTime());
    State.allOverviewData = merged;
    State.overviewQuotaNames = [...qn];
    renderOverviewTable();
    return;
  }

  let url;
  if (provider === 'both') {
    // Determine which provider this groupBy belongs to
    let effectiveProvider = 'synthetic';
    for (const [prov, cats] of Object.entries(renewalCategories)) {
      if (cats.some(c => c.groupBy === requestGroupBy)) {
        effectiveProvider = prov;
        break;
      }
    }
    const accountParam = effectiveProvider === 'codex' ? codexAccountParam() : effectiveProvider === 'minimax' ? minimaxAccountParam() : effectiveProvider === 'alibaba' ? alibabaAccountParam() : '';
    url = `/api/cycle-overview?provider=${effectiveProvider}&groupBy=${requestGroupBy}&limit=50${accountParam}`;
  } else {
    url = `/api/cycle-overview?${providerParam()}&groupBy=${requestGroupBy}&limit=50`;
  }

  try {
    const res = await authFetch(url);
    if (!res.ok) return;
    const data = await res.json();
    if (State.overviewRequestSeq !== requestSeq) return;
    if (getCurrentProvider() !== requestProvider) return;
    if (requestAccountChanged(requestProvider, requestAccount)) return;
    if (State.overviewGroupBy !== requestGroupBy) return;

    State.allOverviewData = data.cycles || [];
    State.overviewQuotaNames = data.quotaNames || [];
    if (isBalanceProvider(requestProvider)) State.balanceCurrency = data.currency || '';
    renderOverviewTable();
  } catch (e) {
    // cycle overview fetch error - non-critical
  }
}

function renderOverviewTable() {
  const thead = document.getElementById('overview-thead');
  const tbody = document.getElementById('overview-tbody');
  const info = document.getElementById('overview-info');
  const pagination = document.getElementById('overview-pagination');
  if (!thead || !tbody) return;

  const quotaNames = State.overviewQuotaNames;
  const overviewProv = getOverviewProvider();
  const usePercent = overviewProv === 'anthropic' || overviewProv === 'codex' || overviewProv === 'antigravity' || overviewProv === 'minimax' || overviewProv === 'gemini' || overviewProv === 'openrouter' || overviewProv === 'cursor' || overviewProv === 'grok' || overviewProv === 'kimi' || overviewProv === 'mistral' || overviewProv === 'opencode' || overviewProv === 'ollama' || overviewProv === 'muse' || overviewProv === 'commandcode' || overviewProv === 'alibaba';
  const deltaUsesPercent = usePercent && overviewProv !== 'minimax';
  const windowProvider = overviewProv === 'opencode' || overviewProv === 'commandcode' || overviewProv === 'alibaba';
  const showDurationDelta = overviewProv !== 'minimax' && !windowProvider;
  const showAccount = isAccountsOverviewMode(getCurrentProvider());
  const accountTh = showAccount ? '<th data-sort-key="account" role="button" tabindex="0">Account <span class="sort-arrow"></span></th>' : '';

  // Build dynamic header
  let headerHtml = `
    <tr>
      ${accountTh}
      <th data-sort-key="id" role="button" tabindex="0">Cycle <span class="sort-arrow"></span></th>
      <th data-sort-key="start" role="button" tabindex="0">Start <span class="sort-arrow"></span></th>
      <th data-sort-key="end" role="button" tabindex="0">End <span class="sort-arrow"></span></th>`;
  if (windowProvider) {
    headerHtml += '<th data-sort-key="reset" role="button" tabindex="0">Reset <span class="sort-arrow"></span></th>';
  }
  if (showDurationDelta) {
    headerHtml += `
      <th data-sort-key="duration" role="button" tabindex="0">Duration <span class="sort-arrow"></span></th>
      <th data-sort-key="totalDelta" role="button" tabindex="0">Total Delta${deltaUsesPercent ? ' %' : ''} <span class="sort-arrow"></span></th>`;
  }

  quotaNames.forEach(qn => {
    const isPrimary = qn === State.overviewGroupBy;
    const displayName = escapeHTML(getQuotaDisplayName(qn, overviewProv));
    const safeQuotaName = escapeHTML(qn);
    const suffix = usePercent ? ' %' : '';
    const maxIndicator = isPrimary ? (windowProvider ? ' Peak' : ' Max') : (windowProvider ? ' at peak' : '');
    headerHtml += `<th data-sort-key="cq_${safeQuotaName}" role="button" tabindex="0" ${isPrimary ? 'class="overview-primary-col"' : ''}>${displayName}${maxIndicator}${suffix} <span class="sort-arrow"></span></th>`;
  });
  headerHtml += '</tr>';
  thead.innerHTML = headerHtml;

  // Attach sort handlers to new headers and restore sort indicator
  thead.querySelectorAll('th[data-sort-key]').forEach(th => {
    th.addEventListener('click', () => handleTableSort('overview', th));
    th.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTableSort('overview', th); } });
    // Restore sort indicator if this column is currently sorted
    if (State.overviewSort.key === th.dataset.sortKey) {
      th.setAttribute('data-sort-dir', State.overviewSort.dir);
    }
  });

  let data = [...State.allOverviewData];

  // Sort
  if (State.overviewSort.key) {
    const { key, dir } = State.overviewSort;
    data.sort((a, b) => {
      let va, vb;
      if (key === 'id') { va = a.cycleId; vb = b.cycleId; }
      else if (key === 'start') { va = a.cycleStart; vb = b.cycleStart; }
      else if (key === 'end') { va = a.cycleEnd || ''; vb = b.cycleEnd || ''; }
      else if (key === 'reset') { va = a.resetsAt || ''; vb = b.resetsAt || ''; }
      else if (key === 'duration') {
        va = a.cycleEnd ? new Date(a.cycleEnd) - new Date(a.cycleStart) : 0;
        vb = b.cycleEnd ? new Date(b.cycleEnd) - new Date(b.cycleStart) : 0;
      }
      else if (key === 'totalDelta') { va = a.totalDelta; vb = b.totalDelta; }
      else if (key === 'account') { va = a._account || ''; vb = b._account || ''; }
      else if (key.startsWith('cq_')) {
        const qn = key.slice(3);
        va = windowProvider && qn === State.overviewGroupBy ? a.peakValue : getCrossQuotaPercent(a, qn);
        vb = windowProvider && qn === State.overviewGroupBy ? b.peakValue : getCrossQuotaPercent(b, qn);
      }
      else { va = 0; vb = 0; }
      if (va < vb) return dir === 'asc' ? -1 : 1;
      if (va > vb) return dir === 'asc' ? 1 : -1;
      return 0;
    });
  }

  // Pagination
  const pageSize = State.overviewPageSize || 10;
  const totalRows = data.length;
  const totalPages = pageSize > 0 ? Math.ceil(totalRows / pageSize) : 1;
  if (State.overviewPage > totalPages) State.overviewPage = totalPages || 1;
  const page = State.overviewPage;
  const startIdx = pageSize > 0 ? (page - 1) * pageSize : 0;
  const pageData = pageSize > 0 ? data.slice(startIdx, startIdx + pageSize) : data;

  // Format value with rate: "45.2% [⚡5.2%/hr]"
  const fmtOverviewWithRate = (val, durationHrs, suffix) => {
    if (typeof val !== 'number') return '--';
    const valStr = val.toFixed(1) + suffix;
    if (durationHrs > 0) {
      const rate = val / durationHrs;
      return `${valStr} <span class="rate-indicator">[⚡${rate.toFixed(1)}${suffix}/hr]</span>`;
    }
    return valStr;
  };

  if (pageData.length === 0) {
    const colCount = (showAccount ? 1 : 0) + (showDurationDelta ? 5 : 3) + (windowProvider ? 1 : 0) + quotaNames.length;
    const emptyMsg = overviewProv === 'cursor'
      ? 'No completed monthly billing cycles found for this quota yet.'
      : 'No completed cycles found for this period.';
    tbody.innerHTML = `<tr><td colspan="${colCount}" class="empty-state">${emptyMsg}</td></tr>`;
  } else {
    tbody.innerHTML = pageData.map(row => {
      const start = row.cycleStart || null;
      const end = row.cycleEnd || null;
      const startDate = start ? new Date(start) : null;
      const endDate = end ? new Date(end) : null;
      const durationMs = (startDate && endDate) ? endDate - startDate : 0;
      const durationHrs = durationMs / 3600000;
      const duration = durationMs > 0 ? formatDuration(Math.floor(durationMs / 1000)) : '--';
      const suffix = deltaUsesPercent ? '%' : '';

      // An active cycle shows its badge in Cycle only; End has no date yet.
      const isActive = !end || row.cycleId === -1 || row.cycleId === 'active';
      const cycleLabel = isActive ? '<span class="badge">Active</span>' : escapeHTML(row.cycleId);
      const endLabel = end && !isActive ? formatDateTime(end) : '--';
      const accountTd = showAccount ? `<td>${escapeHTML(row._account || '')}</td>` : '';

      let html = `<tr>
        ${accountTd}
        <td>${cycleLabel}</td>
        <td>${start ? formatDateTime(start) : '--'}</td>
        <td>${endLabel}</td>`;
      if (windowProvider) {
        html += `<td>${row.resetsAt ? formatDateTime(row.resetsAt) : '--'}</td>`;
      }
      if (showDurationDelta) {
        html += `
        <td>${duration}</td>
        <td>${isBalanceProvider(overviewProv) ? escapeHTML(formatBalanceAmount(row.totalDelta, State.balanceCurrency)) : fmtOverviewWithRate(row.totalDelta, durationHrs, suffix)}</td>`;
      }

      quotaNames.forEach(qn => {
        const isPrimary = qn === State.overviewGroupBy;
        const pct = windowProvider && isPrimary && Number.isFinite(row.peakValue)
          ? row.peakValue : getCrossQuotaPercent(row, qn);
        const delta = getCrossQuotaDelta(row, qn);
        const cls = getThresholdClass(pct);
        let cellVal = '--';
        if (pct >= 0) {
          if (windowProvider) {
            cellVal = `${pct.toFixed(1)}%`;
          } else if (overviewProv === 'minimax' || overviewProv === 'gemini') {
            const cq = getCrossQuotaValue(row, qn);
            const used = Number(cq?.value || 0);
            const limit = Number(cq?.limit || 0);
            const percentText = `${pct.toFixed(1)}%`;
            const deltaText = delta == null ? '' : ` <span class="delta">(${delta >= 0 ? '+' : ''}${delta.toFixed(1)}%)</span>`;
            cellVal = limit > 0
              ? `${formatNumber(used)} / ${formatNumber(limit)} <span class="delta">(${percentText})</span>${deltaText}`
              : `${formatNumber(used)} <span class="delta">(${percentText})</span>${deltaText}`;
          } else if (usePercent) {
            cellVal = fmtPctWithDelta(pct, delta);
          } else {
            const cq = getCrossQuotaValue(row, qn);
            cellVal = cq ? formatNumber(cq.value) : pct.toFixed(1) + '%';
          }
        }
        html += `<td class="${cls}${isPrimary ? ' overview-primary-val' : ''}">${cellVal}</td>`;
      });

      html += '</tr>';
      return html;
    }).join('');
  }

  // Info
  if (info) {
    const showStart = totalRows > 0 ? startIdx + 1 : 0;
    const showEnd = pageSize > 0 ? Math.min(startIdx + pageSize, totalRows) : totalRows;
    info.textContent = totalRows > 0 ? `Showing ${showStart}-${showEnd} of ${totalRows}` : '';
  }

  // Pagination buttons
  if (pagination) {
    pagination.innerHTML = renderPagination('overview', page, totalPages);
  }
}

function getCrossQuotaPercent(row, quotaName) {
  if (!row.crossQuotas || row.crossQuotas.length === 0) return -1;
  const entry = row.crossQuotas.find(cq => cq.name === quotaName);
  return entry ? entry.percent : -1;
}

function getCrossQuotaDelta(row, quotaName) {
  if (!row.crossQuotas || row.crossQuotas.length === 0) return null;
  const entry = row.crossQuotas.find(cq => cq.name === quotaName);
  return entry ? entry.delta : null;
}

function getCrossQuotaValue(row, quotaName) {
  if (!row.crossQuotas || row.crossQuotas.length === 0) return null;
  return row.crossQuotas.find(cq => cq.name === quotaName) || null;
}

// Format value with delta inline: "24.0% (+12.3%)"
function fmtPctWithDelta(pct, delta) {
  if (pct == null || pct < 0) return '--';
  const pctStr = pct.toFixed(1) + '%';
  if (delta == null) return pctStr;
  const deltaStr = delta >= 0 ? `+${delta.toFixed(1)}%` : `${delta.toFixed(1)}%`;
  return `${pctStr} <span class="delta">(${deltaStr})</span>`;
}

function getOverviewProvider() {
  const gb = State.overviewGroupBy;
  if (!gb) return getCurrentProvider();
  for (const [prov, cats] of Object.entries(renewalCategories)) {
    if (cats.some(c => c.groupBy === gb)) return prov;
  }
  return getCurrentProvider();
}

function getThresholdClass(pct) {
  if (pct < 0) return '';
  if (pct >= 95) return 'threshold-critical';
  if (pct >= 80) return 'threshold-danger';
  if (pct >= 50) return 'threshold-warning';
  return 'threshold-healthy';
}

function setupTableControls() {
  // Cycles page size
  const cyclesPageSizeEl = document.getElementById('cycles-page-size');
  if (cyclesPageSizeEl) {
    cyclesPageSizeEl.addEventListener('change', () => {
      State.cyclesPageSize = parseInt(cyclesPageSizeEl.value, 10);
      State.cyclesPage = 1;
      renderCyclesTable();
    });
  }

  // Sessions page size
  const sessionsPageSizeEl = document.getElementById('sessions-page-size');
  if (sessionsPageSizeEl) {
    sessionsPageSizeEl.addEventListener('change', () => {
      State.sessionsPageSize = parseInt(sessionsPageSizeEl.value, 10);
      State.sessionsPage = 1;
      renderSessionsTable();
    });
  }

  // Sort headers (cycles): attached dynamically in renderCyclesTable() since headers are dynamic

  // Sort headers (sessions)
  document.querySelectorAll('#sessions-table th[data-sort-key]').forEach(th => {
    th.addEventListener('click', () => handleTableSort('sessions', th));
    th.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTableSort('sessions', th); } });
  });

  // Pagination (delegated)
  document.addEventListener('click', (e) => {
    const btn = e.target.closest('.page-btn');
    if (!btn || btn.disabled) return;
    const table = btn.dataset.table;
    const page = parseInt(btn.dataset.page, 10);
    if (table === 'cycles') {
      State.cyclesPage = page;
      renderCyclesTable();
    } else if (table === 'sessions') {
      State.sessionsPage = page;
      renderSessionsTable();
    } else if (table === 'overview') {
      State.overviewPage = page;
      renderOverviewTable();
    }
  });

  // Session row expansion (delegated)
  const sessionsTbody = document.getElementById('sessions-tbody');
  if (sessionsTbody) {
    sessionsTbody.addEventListener('click', handleSessionRowClick);
    sessionsTbody.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        const row = e.target.closest('.session-row');
        if (row) { e.preventDefault(); handleSessionRowClick(e); }
      }
    });
  }
}

// ── Provider switcher ──
// All is a link in the header; every other provider is an option in a
// searchable panel. The options are links, so selection is plain navigation.
// Keyboard: the trigger opens the panel and focuses the search; Up/Down move
// the highlighted option, Enter opens it, Escape closes and returns focus.

function providerSwitcherVisibleOptions(list) {
  return [...list.querySelectorAll('.provider-tab[data-provider]')].filter(o => !o.hidden);
}

function setProviderSwitcherHighlight(search, list, option) {
  list.querySelectorAll('.provider-tab.highlighted').forEach(o => o.classList.remove('highlighted'));
  if (option) {
    option.classList.add('highlighted');
    search.setAttribute('aria-activedescendant', option.id);
    if (typeof option.scrollIntoView === 'function') option.scrollIntoView({ block: 'nearest' });
  } else {
    search.removeAttribute('aria-activedescendant');
  }
}

function filterProviderSwitcher(search, list, empty) {
  const query = search.value.trim().toLowerCase();
  let shown = 0;
  list.querySelectorAll('.provider-tab[data-provider]').forEach(option => {
    const text = `${option.textContent} ${option.dataset.provider}`.toLowerCase();
    const match = !query || text.includes(query);
    option.hidden = !match;
    if (match) shown += 1;
  });
  if (empty) empty.hidden = shown > 0;
  const visible = providerSwitcherVisibleOptions(list);
  const active = visible.find(o => o.classList.contains('active'));
  setProviderSwitcherHighlight(search, list, query ? visible[0] : (active || visible[0]));
}

function setupProviderSelector() {
  const nav = document.getElementById('provider-nav');
  const trigger = document.getElementById('provider-switcher-trigger');
  const panel = document.getElementById('provider-switcher-panel');
  const search = document.getElementById('provider-switcher-search');
  const list = document.getElementById('provider-tabs');
  const empty = document.getElementById('provider-switcher-empty');
  if (!nav) return;

  // Remember the choice as the default page; the link does the navigation.
  nav.querySelectorAll('.provider-tab[data-provider]').forEach(link => {
    link.addEventListener('click', () => saveDefaultProvider(link.dataset.provider));
  });
  if (!trigger || !panel || !search || !list) return;

  const isOpen = () => !panel.hidden;
  const close = (returnFocus) => {
    if (!isOpen()) return;
    panel.hidden = true;
    trigger.setAttribute('aria-expanded', 'false');
    document.removeEventListener('pointerdown', onOutside, true);
    if (returnFocus) trigger.focus();
  };
  const open = () => {
    if (isOpen()) return;
    panel.hidden = false;
    trigger.setAttribute('aria-expanded', 'true');
    search.value = '';
    filterProviderSwitcher(search, list, empty);
    search.focus();
    document.addEventListener('pointerdown', onOutside, true);
  };
  function onOutside(e) {
    if (!panel.contains(e.target) && !trigger.contains(e.target)) close(false);
  }

  trigger.addEventListener('click', () => (isOpen() ? close(true) : open()));
  trigger.addEventListener('keydown', e => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); open(); }
  });
  search.addEventListener('input', () => filterProviderSwitcher(search, list, empty));
  search.addEventListener('keydown', e => {
    const visible = providerSwitcherVisibleOptions(list);
    const current = list.querySelector('.provider-tab.highlighted');
    const idx = visible.indexOf(current);
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (visible.length === 0) return;
      const step = e.key === 'ArrowDown' ? 1 : -1;
      const next = idx < 0 ? (step > 0 ? 0 : visible.length - 1) : (idx + step + visible.length) % visible.length;
      setProviderSwitcherHighlight(search, list, visible[next]);
    } else if (e.key === 'Home' || e.key === 'End') {
      if (visible.length === 0) return;
      e.preventDefault();
      setProviderSwitcherHighlight(search, list, e.key === 'Home' ? visible[0] : visible[visible.length - 1]);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      if (current && !current.hidden) current.click();
    }
  });
  panel.addEventListener('keydown', e => {
    if (e.key === 'Escape') { e.preventDefault(); close(true); }
  });
  panel.addEventListener('focusout', e => {
    if (e.relatedTarget && !panel.contains(e.relatedTarget) && e.relatedTarget !== trigger) close(false);
  });
}

function setupHeaderActions() {
  // Scroll to top
  const scrollBtn = document.getElementById('scroll-top');
  if (scrollBtn) {
    scrollBtn.addEventListener('click', (e) => {
      e.preventDefault();
      window.scrollTo({ top: 0, behavior: 'smooth' });
    });
  }

  // Manual refresh
  const refreshBtn = document.getElementById('refresh-btn');
  if (refreshBtn) {
    refreshBtn.addEventListener('click', () => {
      refreshBtn.classList.add('spinning');
      const tasks = [fetchCurrent(), fetchDeepInsights(), fetchHistory()];
      if (shouldShowCyclesTable()) tasks.push(fetchCycles());
      if (shouldShowSessionsTable()) tasks.push(fetchSessions());
      if (shouldShowOverviewTable()) tasks.push(fetchCycleOverview());
      Promise.all(tasks).finally(() => {
        setTimeout(() => refreshBtn.classList.remove('spinning'), 600);
      });
    });
  }
}

function setupCardModals() {
  document.querySelectorAll('.quota-card[role="button"]').forEach(card => {
    const handler = () => {
      // In "both" mode, detect which provider column the card belongs to
      const providerCol = card.closest('.provider-column');
      const providerOverride = providerCol ? providerCol.dataset.provider : null;
      openModal(card.dataset.quota, providerOverride);
    };
    card.addEventListener('click', handler);
    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handler(); }
    });
  });

  // Modal close
  const closeBtn = document.getElementById('modal-close');
  if (closeBtn) closeBtn.addEventListener('click', closeModal);

  const overlay = document.getElementById('detail-modal');
  if (overlay) {
    overlay.addEventListener('click', (e) => {
      if (e.target === overlay) closeModal();
    });
  }

  // ESC to close
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeModal();
  });
}

function startAutoRefresh() {
  if (State.refreshInterval) clearInterval(State.refreshInterval);
  State.refreshInterval = setInterval(() => {
    // Always refresh above-fold data
    fetchCurrent(); fetchDeepInsights(); fetchHistory();
    // A Claude login first used after page load joins the picker.
    if (getCurrentProvider() === 'anthropic') loadAnthropicAccounts(true);
    // Only refresh below-fold sections that have been loaded
    if (shouldShowCyclesTable() && _lazyLoaded.has('.cycles-section')) fetchCycles();
    if (shouldShowOverviewTable() && _lazyLoaded.has('.cycle-overview-section')) fetchCycleOverview();
    if (shouldShowSessionsTable() && _lazyLoaded.has('.sessions-section')) fetchSessions();
  }, REFRESH_INTERVAL);
  // Peak chips count down from the page clock, so their 30s ticker makes no
  // API calls and keeps the state in step between refreshes.
  if (State.peakTickInterval) clearInterval(State.peakTickInterval);
  State.peakTickInterval = setInterval(() => {
    if (window.OnWatchPeak) window.OnWatchPeak.refreshPeakChips();
    refreshResetChipTips();
  }, 30000);
  if (window.OnWatchPeak) {
    window.OnWatchPeak.initPeakChipTooltips();
    window.OnWatchPeak.refreshPeakChips();
  }
}

// ── Pagination Helper ──

function renderPagination(table, page, totalPages) {
  if (totalPages <= 1) return '';
  const maxVisible = 7; // max page buttons (excluding prev/next)
  let pages = [];

  if (totalPages <= maxVisible) {
    for (let p = 1; p <= totalPages; p++) pages.push(p);
  } else {
    // Always show first, last, and a window around current
    const wing = 2;
    let start = Math.max(2, page - wing);
    let end = Math.min(totalPages - 1, page + wing);
    // Shift window if near edges
    if (start <= 2) end = Math.min(totalPages - 1, maxVisible - 2);
    if (end >= totalPages - 1) start = Math.max(2, totalPages - maxVisible + 3);

    pages.push(1);
    if (start > 2) pages.push('...');
    for (let p = start; p <= end; p++) pages.push(p);
    if (end < totalPages - 1) pages.push('...');
    pages.push(totalPages);
  }

  let html = `<button class="page-btn" ${page <= 1 ? 'disabled' : ''} data-table="${table}" data-page="${page - 1}">&laquo;</button>`;
  for (const p of pages) {
    if (p === '...') {
      html += `<span class="page-ellipsis">&hellip;</span>`;
    } else {
      html += `<button class="page-btn ${p === page ? 'active' : ''}" data-table="${table}" data-page="${p}">${p}</button>`;
    }
  }
  html += `<button class="page-btn" ${page >= totalPages ? 'disabled' : ''} data-table="${table}" data-page="${page + 1}">&raquo;</button>`;
  return html;
}

// ── Self-Update ──

async function checkForUpdate() {
  try {
    const res = await authFetch('/api/update/check');
    const data = await res.json();
    const badge = document.getElementById('update-badge');
    if (data.available) {
      const versionSpan = document.getElementById('update-version');
      if (badge && versionSpan) {
        versionSpan.textContent = data.latest_version;
        badge.hidden = false;
      }
    } else if (badge) {
      badge.hidden = true;
    }
  } catch (e) {
    // Silent fail - update check is best-effort
  }
}

async function applyUpdate() {
  const btn = document.getElementById('update-btn');
  if (!btn) return;

  const origText = btn.textContent;
  btn.textContent = 'Updating...';
  btn.disabled = true;

  try {
    const res = await authFetch('/api/update/apply', { method: 'POST' });
    if (!res.ok) {
      const data = await res.json();
      btn.textContent = 'Update failed';
      btn.disabled = false;
      // update failed - error shown in UI
      setTimeout(() => { btn.textContent = origText; }, 3000);
      return;
    }
    btn.textContent = 'Restarting...';
    // Poll until server comes back with new version
    setTimeout(() => pollForRestart(), 3000);
  } catch (e) {
    btn.textContent = 'Update failed';
    btn.disabled = false;
    setTimeout(() => { btn.textContent = origText; }, 3000);
  }
}

function pollForRestart() {
  let serverWentDown = false;
  const interval = setInterval(async () => {
    try {
      await fetch('/api/update/check');
      if (serverWentDown) {
        // Server is back up after going down - force fresh page load (no cache)
        clearInterval(interval);
        window.location.href = window.location.pathname + '?_=' + Date.now();
      }
      // Server still responding (hasn't died yet) - keep waiting
    } catch (e) {
      // Network error = server went down
      serverWentDown = true;
    }
  }, 1000);
  // Force reload after 30s even if we didn't detect restart
  setTimeout(() => {
    clearInterval(interval);
    window.location.href = window.location.pathname + '?_=' + Date.now();
  }, 30000);
}

// ═══════════════════════════════════════════
// SETTINGS PAGE
// ═══════════════════════════════════════════

function isSettingsPage() {
  return window.location.pathname === '/settings';
}

async function initSettingsPage() {
  setupSettingsTabs();
  // The password form does not depend on loaded settings. Wire it before the
  // awaits below, or a click during a slow load silently does nothing.
  setupSettingsPassword();
  await setupMenubarSettings();
  populateTimezoneSelect();
  await loadSettings();
  setupSettingsSave();
  setupProviderReload();
  setupProviderSettingsModal();
  setupSMTPTest();
  setupWebhookTest();
  setupPushNotifications();
  setupThresholdSliders();
  setupOverrides();
  // Signals that every settings control is wired (used by the e2e suite).
  document.querySelector('.settings-page')?.setAttribute('data-ready', 'true');
}

function activateSettingsTab(tabName) {
  const nextTab = document.querySelector(`.settings-tab[data-tab="${tabName}"]`);
  if (!nextTab || nextTab.hidden) return;
  nextTab.click();
}

function setupSettingsTabs() {
  const tabs = document.querySelectorAll('.settings-tab');
  const panels = document.querySelectorAll('.settings-panel');
  tabs.forEach(tab => {
    tab.addEventListener('click', () => {
      const target = tab.dataset.tab;
      tabs.forEach(t => { t.classList.remove('active'); t.setAttribute('aria-selected', 'false'); });
      panels.forEach(p => { p.classList.remove('active'); p.hidden = true; });
      tab.classList.add('active');
      tab.setAttribute('aria-selected', 'true');
      const panel = document.getElementById('panel-' + target);
      if (panel) { panel.classList.add('active'); panel.hidden = false; }
    });
  });
}

function setupThresholdSliders() {
  // Warning threshold
  const wSlider = document.getElementById('threshold-warning-slider');
  const wInput = document.getElementById('threshold-warning');
  if (wSlider && wInput) {
    wSlider.addEventListener('input', () => { wInput.value = wSlider.value; });
    wInput.addEventListener('input', () => { wSlider.value = wInput.value; });
  }
  // Critical threshold
  const cSlider = document.getElementById('threshold-critical-slider');
  const cInput = document.getElementById('threshold-critical');
  if (cSlider && cInput) {
    cSlider.addEventListener('input', () => { cInput.value = cSlider.value; });
    cInput.addEventListener('input', () => { cSlider.value = cInput.value; });
  }
}

async function loadCapabilities() {
  try {
    const resp = await authFetch('/api/capabilities');
    if (!resp.ok) return null;
    return await resp.json();
  } catch (e) {
    return null;
  }
}

async function setupMenubarSettings() {
  const tab = document.querySelector('.settings-tab[data-tab="menubar"]');
  const panel = document.getElementById('panel-menubar');
  const settingsShell = document.getElementById('menubar-settings-shell');
  const orderShell = document.getElementById('menubar-order-shell');
  const divider = document.getElementById('menubar-order-divider');
  if (!tab || !panel) return;

  const caps = await loadCapabilities();
  State.menubarCapabilities = caps;

  const isMac = caps && caps.platform === 'darwin';
  if (!isMac) {
    tab.hidden = true;
    panel.hidden = true;
    if (tab.classList.contains('active')) activateSettingsTab('general');
    return;
  }

  tab.hidden = false;
  const supported = !!caps.menubar_supported;
  if (settingsShell) settingsShell.hidden = !supported;
  if (orderShell) orderShell.hidden = !supported;
  if (divider) divider.hidden = !supported;
}

async function loadSettings() {
  try {
    const resp = await authFetch('/api/settings');
    if (!resp.ok) return;
    const data = await resp.json();

    // Timezone
    const tzSelect = document.getElementById('settings-timezone');
    if (tzSelect) {
      const savedTimezone = normalizeTz(data.timezone || '');
      ensureTimezoneOption(tzSelect, savedTimezone);
      tzSelect.value = savedTimezone;
      activeTimezone = savedTimezone;
      updateBrowserDefaultTimezoneText();
    }

    // Auto refresh OAuth tokens (default on)
    const autoRefresh = document.getElementById('settings-auto-refresh-tokens');
    if (autoRefresh) {
      autoRefresh.checked = data.auto_refresh_tokens !== false;
    }

    // SMTP
    if (data.smtp) {
      const s = data.smtp;
      setVal('smtp-host', s.host);
      setVal('smtp-port', s.port);
      if (s.protocol) {
        setVal('smtp-protocol', s.protocol);
      }
      setVal('smtp-username', s.username);
      setVal('smtp-from-address', s.from_address);
      setVal('smtp-from-name', s.from_name);
      setVal('smtp-to', s.to);
      if (s.password_set) {
        const pwdInput = document.getElementById('smtp-password');
        if (pwdInput) pwdInput.placeholder = '********** (saved)';
      }
    }

    // Notifications
    if (data.notifications) {
      const n = data.notifications;
      setVal('threshold-warning', n.warning_threshold);
      setVal('threshold-warning-slider', n.warning_threshold);
      setVal('threshold-critical', n.critical_threshold);
      setVal('threshold-critical-slider', n.critical_threshold);
      const warnCheck = document.getElementById('notify-warning');
      const critCheck = document.getElementById('notify-critical');
      const resetCheck = document.getElementById('notify-reset');
      if (warnCheck) warnCheck.checked = n.notify_warning !== false;
      if (critCheck) critCheck.checked = n.notify_critical !== false;
      if (resetCheck) resetCheck.checked = n.notify_reset !== false;
      const authErrorCheck = document.getElementById('notify-auth-error');
      if (authErrorCheck) authErrorCheck.checked = !!n.notify_auth_error;
      // Absent means the default (on) for the reset-credit expiry warning.
      const resetCreditCheck = document.getElementById('notify-reset-credit-expiry');
      if (resetCreditCheck) resetCreditCheck.checked = n.notify_reset_credit_expiry !== false;
      const repeatCheck = document.getElementById('notify-repeat');
      if (repeatCheck) repeatCheck.checked = !!n.notify_repeat;
      setVal('notify-cooldown', n.cooldown_minutes || 30);
      // Load channel preferences
      if (n.channels) {
        const emailToggle = document.getElementById('channel-email');
        const pushToggle = document.getElementById('channel-push');
        const webhookToggle = document.getElementById('channel-webhook');
        if (emailToggle) emailToggle.checked = n.channels.email !== false;
        if (pushToggle) pushToggle.checked = n.channels.push !== false;
        // Webhook defaults off: it only works once an endpoint is configured.
        if (webhookToggle) webhookToggle.checked = n.channels.webhook === true;
      }
      syncWebhookConfigVisibility();
      // Load overrides
      if (n.overrides && n.overrides.length > 0) {
        n.overrides.forEach(o => addOverrideRow(o.quota_key, o.provider, o.warning, o.critical, o.is_absolute, o.disable_reset, o.disable_warning, o.disable_critical));
      }
    }

    // Webhook settings
    loadWebhookSettings(data.webhook);

    // Provider settings - store in State for modal use
    State.providerSettings = data.provider_settings || {};
    State.providerEnvDefaults = data.provider_env_defaults || {};
    State.apiIntegrationsVisibility = data.api_integrations_visibility || { dashboard: true };

    // Global display mode (persisted under provider_settings.global.display_mode)
    const displayModeSelect = document.getElementById('settings-display-mode');
    if (displayModeSelect) {
      const globalSettings = State.providerSettings.global || {};
      displayModeSelect.value = (globalSettings.display_mode === 'available') ? 'available' : 'usage';
    }

    // Dashboard tab order + custom labels
    State.dashboardProvidersOrder = Array.isArray(data.dashboard_providers_order)
      ? data.dashboard_providers_order.slice()
      : [];
    State.dashboardProviderLabels = (data.dashboard_provider_labels && typeof data.dashboard_provider_labels === 'object')
      ? { ...data.dashboard_provider_labels }
      : {};

    // Provider visibility + dynamic provider status
    await populateProviderToggles(data.provider_visibility || {});
    await populateDashboardTabOrder();
    await populateMenubarSettings(data.menubar || {});
  } catch (e) {
    // Settings load failed silently
  }
}

async function populateMenubarSettings(data) {
  const caps = State.menubarCapabilities || await loadCapabilities();
  State.menubarCapabilities = caps;
  if (!caps || caps.platform !== 'darwin') return;

  const settings = data || {};
  const shell = document.getElementById('menubar-settings-shell');
  if (shell && shell.hidden) return;

  const enabled = document.getElementById('menubar-enabled');
  const defaultView = document.getElementById('menubar-default-view');
  const refresh = document.getElementById('menubar-refresh');
  const warning = document.getElementById('menubar-warning');
  const critical = document.getElementById('menubar-critical');

  if (enabled) enabled.checked = settings.enabled !== false;
  if (defaultView && settings.default_view) {
    defaultView.value = settings.default_view === 'detailed' ? 'detailed' : 'standard';
  }
  if (refresh && settings.refresh_seconds) refresh.value = String(settings.refresh_seconds);
  if (warning && settings.warning_percent != null) warning.value = settings.warning_percent;
  if (critical && settings.critical_percent != null) critical.value = settings.critical_percent;

  State.menubarProviderOrder = Array.isArray(settings.providers_order) ? settings.providers_order.slice() : [];
  State.menubarVisibleProviders = Array.isArray(settings.visible_providers) ? settings.visible_providers.slice() : [];
  State.menubarStatusDisplay = settings.status_display && typeof settings.status_display === 'object'
    ? JSON.parse(JSON.stringify(settings.status_display))
    : { mode: 'multi_provider', selected_quotas: [] };
  await populateMenubarProviderOrder();
}

function setVal(id, val) {
  const el = document.getElementById(id);
  if (el && val !== undefined && val !== null) el.value = val;
}

function updateBrowserDefaultTimezoneText() {
  const browserTz = getBrowserTimezone();
  const select = document.getElementById('settings-timezone');
  const defaultOption = select?.querySelector('option[value=""]');
  if (defaultOption) defaultOption.textContent = `Browser Default (${browserTz})`;
  const hint = document.getElementById('settings-timezone-hint');
  if (hint) {
    hint.textContent = `Affects dashboard times. Browser Default currently resolves to ${browserTz}.`;
  }
}

function ensureTimezoneOption(select, timezone) {
  if (!select || !timezone) return;
  if ([...select.options].some(opt => opt.value === timezone)) return;
  const opt = document.createElement('option');
  opt.value = timezone;
  opt.textContent = timezone.replace(/_/g, ' ');
  select.appendChild(opt);
}

function populateTimezoneSelect() {
  const select = document.getElementById('settings-timezone');
  if (!select) return;
  updateBrowserDefaultTimezoneText();
  const zones = [
    'UTC', 'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles',
    'America/Sao_Paulo', 'Europe/London', 'Europe/Paris', 'Europe/Berlin', 'Europe/Moscow',
    'Asia/Dubai', 'Asia/Kolkata', 'Asia/Shanghai', 'Asia/Tokyo', 'Asia/Seoul',
    'Australia/Sydney', 'Pacific/Auckland'
  ];
  zones.map(normalizeTz).forEach(tz => {
    if ([...select.options].some(opt => opt.value === tz)) return;
    const opt = document.createElement('option');
    opt.value = tz;
    opt.textContent = tz.replace(/_/g, ' ');
    select.appendChild(opt);
  });
}

// createCodexProviderSection creates a consolidated Codex card with sub-profiles.
function createCodexProviderSection(profiles, codexStatus, baseVisibility) {
  // Single account - render as a regular provider row (same as other providers)
  if (profiles.length <= 1) {
    const vis = baseVisibility.codex || {
      polling: codexStatus ? codexStatus.pollingEnabled !== false : true,
      dashboard: codexStatus ? codexStatus.dashboardVisible !== false : true
    };
    return createProviderToggleRow({
      key: 'codex',
      name: 'Codex',
      desc: codexStatus?.description || 'OpenAI Codex usage tracking',
      vis,
      configured: codexStatus ? codexStatus.configured !== false : true,
      autoDetectable: codexStatus ? !!codexStatus.autoDetectable : true,
      isPolling: codexStatus ? !!codexStatus.isPolling : profiles.length === 1,
    });
  }

  // Multiple accounts - consolidated card with nested sub-profiles
  const wrapper = document.createElement('div');
  wrapper.className = 'codex-provider-section';

  const anyPolling = profiles.some(p => !p.deletedAt);

  const headerVis = baseVisibility.codex || {
    polling: codexStatus ? codexStatus.pollingEnabled !== false : true,
    dashboard: codexStatus ? codexStatus.dashboardVisible !== false : true
  };

  // Header row with gear icon (shared settings for all accounts)
  const headerRow = createProviderToggleRow({
    key: 'codex',
    name: 'Codex',
    desc: `${profiles.length} accounts configured`,
    vis: headerVis,
    configured: codexStatus ? codexStatus.configured !== false : true,
    autoDetectable: codexStatus ? !!codexStatus.autoDetectable : true,
    isPolling: anyPolling,
  });
  wrapper.appendChild(headerRow);

  // Sub-profiles - only telemetry & dashboard toggles, no gear
  const subProfilesDiv = document.createElement('div');
  subProfilesDiv.className = 'codex-subprofiles';

  profiles.forEach(profile => {
    const isDeleted = !!profile.deletedAt;
    const key = `codex:${profile.id}`;
    const vis = isDeleted
      ? { polling: false, dashboard: false }
      : (baseVisibility[key] || baseVisibility.codex || headerVis);

    const subRow = createProviderToggleRow({
      key,
      name: escapeHtml(profile.name),
      desc: isDeleted
        ? 'Profile deleted - credentials removed'
        : `ChatGPT account: ${escapeHtml(profile.name)}`,
      vis,
      configured: !isDeleted,
      autoDetectable: true,
      isPolling: false,
      isDeleted,
    });
    subRow.classList.add('codex-subprofile-row');
    subProfilesDiv.appendChild(subRow);
  });

  wrapper.appendChild(subProfilesDiv);

  return wrapper;
}

// createMiniMaxProviderSection creates a consolidated MiniMax card with sub-accounts.
// Mirrors createCodexProviderSection pattern.
function createMiniMaxProviderSection(accounts, minimaxStatus, baseVisibility) {
  if (accounts.length <= 1) {
    const vis = baseVisibility.minimax || {
      polling: minimaxStatus ? minimaxStatus.pollingEnabled !== false : true,
      dashboard: minimaxStatus ? minimaxStatus.dashboardVisible !== false : true
    };
    return createProviderToggleRow({
      key: 'minimax',
      name: 'MiniMax',
      desc: minimaxStatus?.description || 'MiniMax Coding Plan usage tracking',
      vis,
      configured: minimaxStatus ? minimaxStatus.configured !== false : true,
      autoDetectable: false,
      isPolling: minimaxStatus ? !!minimaxStatus.isPolling : accounts.length === 1,
    });
  }

  const wrapper = document.createElement('div');
  wrapper.className = 'minimax-provider-section';

  const headerVis = baseVisibility.minimax || {
    polling: minimaxStatus ? minimaxStatus.pollingEnabled !== false : true,
    dashboard: minimaxStatus ? minimaxStatus.dashboardVisible !== false : true
  };

  const headerRow = createProviderToggleRow({
    key: 'minimax',
    name: 'MiniMax',
    desc: `${accounts.length} accounts configured`,
    vis: headerVis,
    configured: minimaxStatus ? minimaxStatus.configured !== false : true,
    autoDetectable: false,
    isPolling: accounts.some(a => !a.deletedAt),
  });
  wrapper.appendChild(headerRow);

  const subProfilesDiv = document.createElement('div');
  subProfilesDiv.className = 'minimax-subprofiles';

  accounts.forEach(account => {
    const isDeleted = !!account.deletedAt;
    const key = `minimax:${account.id}`;
    const vis = isDeleted
      ? { polling: false, dashboard: false }
      : (baseVisibility[key] || baseVisibility.minimax || headerVis);

    const subRow = createProviderToggleRow({
      key,
      name: escapeHtml(account.name),
      desc: isDeleted
        ? 'Account deleted'
        : `MiniMax account: ${escapeHtml(account.name)}${account.region ? ' (' + escapeHTML(account.region) + ')' : ''}`,
      vis,
      configured: !isDeleted && account.hasKey,
      autoDetectable: false,
      isPolling: false,
      isDeleted,
    });
    subRow.classList.add('minimax-subprofile-row');
    subProfilesDiv.appendChild(subRow);
  });

  wrapper.appendChild(subProfilesDiv);
  return wrapper;
}

// createAlibabaProviderSection creates a consolidated Alibaba card with sub-accounts.
// Mirrors createMiniMaxProviderSection.
function createAlibabaProviderSection(accounts, alibabaStatus, baseVisibility) {
  if (accounts.length <= 1) {
    const vis = baseVisibility.alibaba || {
      polling: alibabaStatus ? alibabaStatus.pollingEnabled !== false : true,
      dashboard: alibabaStatus ? alibabaStatus.dashboardVisible !== false : true
    };
    return createProviderToggleRow({
      key: 'alibaba',
      name: 'Alibaba Token Plan',
      desc: alibabaStatus?.description || 'Alibaba Token Plan usage tracking',
      vis,
      configured: alibabaStatus ? alibabaStatus.configured !== false : true,
      autoDetectable: false,
      isPolling: alibabaStatus ? !!alibabaStatus.isPolling : accounts.length === 1,
    });
  }

  const wrapper = document.createElement('div');
  wrapper.className = 'alibaba-provider-section';

  const headerVis = baseVisibility.alibaba || {
    polling: alibabaStatus ? alibabaStatus.pollingEnabled !== false : true,
    dashboard: alibabaStatus ? alibabaStatus.dashboardVisible !== false : true
  };

  const headerRow = createProviderToggleRow({
    key: 'alibaba',
    name: 'Alibaba Token Plan',
    desc: `${accounts.length} accounts configured`,
    vis: headerVis,
    configured: alibabaStatus ? alibabaStatus.configured !== false : true,
    autoDetectable: false,
    isPolling: accounts.some(a => !a.deletedAt),
  });
  wrapper.appendChild(headerRow);

  const subProfilesDiv = document.createElement('div');
  subProfilesDiv.className = 'alibaba-subprofiles';

  accounts.forEach(account => {
    const isDeleted = !!account.deletedAt;
    const key = `alibaba:${account.id}`;
    const vis = isDeleted
      ? { polling: false, dashboard: false }
      : (baseVisibility[key] || baseVisibility.alibaba || headerVis);

    const subRow = createProviderToggleRow({
      key,
      name: escapeHtml(account.name),
      desc: isDeleted
        ? 'Account deleted'
        : `Alibaba account: ${escapeHtml(account.name)}${account.region ? ' (' + escapeHTML(account.region) + ')' : ''}`,
      vis,
      configured: !isDeleted && account.hasCookies,
      autoDetectable: false,
      isPolling: false,
      isDeleted,
    });
    subRow.classList.add('alibaba-subprofile-row');
    subProfilesDiv.appendChild(subRow);
  });

  wrapper.appendChild(subProfilesDiv);
  return wrapper;
}

async function populateProviderToggles(visibility) {
  const container = document.getElementById('provider-toggles');
  if (!container) return;
  const baseVisibility = visibility && typeof visibility === 'object' ? visibility : {};
  if (!State.providerVisibility || typeof State.providerVisibility !== 'object') {
    State.providerVisibility = {};
  }
  Object.assign(State.providerVisibility, baseVisibility);

  container.innerHTML = '';

  let providers = [];
  try {
    const res = await authFetch(`${API_BASE}/api/providers/status`);
    if (res.ok) {
      const data = await res.json();
      providers = Array.isArray(data.providers) ? data.providers : [];
    }
  } catch (e) {
    // Keep fallback list below.
  }

  if (providers.length === 0) {
    providers = [
      { key: 'anthropic', name: 'Anthropic', description: 'Claude Code usage tracking', configured: false, autoDetectable: true, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'synthetic', name: 'Synthetic', description: 'Synthetic API quota monitoring', configured: false, autoDetectable: false, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'zai', name: 'Z.ai', description: 'Z.ai API usage tracking', configured: false, autoDetectable: false, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'copilot', name: 'Copilot', description: 'GitHub Copilot premium request tracking', configured: false, autoDetectable: false, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'codex', name: 'Codex', description: 'OpenAI Codex usage tracking', configured: false, autoDetectable: true, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'antigravity', name: 'Antigravity', description: 'Antigravity model usage tracking', configured: false, autoDetectable: true, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'minimax', name: 'MiniMax', description: 'MiniMax Coding Plan usage tracking', configured: false, autoDetectable: false, pollingEnabled: true, dashboardVisible: true, isPolling: false },
      { key: 'gemini', name: 'Gemini', description: 'Google Gemini CLI quota tracking', configured: false, autoDetectable: true, pollingEnabled: true, dashboardVisible: true, isPolling: false },
    ];
  }

  let apiIntegrationsHealth = null;
  try {
    const res = await authFetch(`${API_BASE}/api/api-integrations/health`);
    if (res.ok) {
      apiIntegrationsHealth = await res.json();
      State.apiIntegrationsHealth = apiIntegrationsHealth;
    }
  } catch (e) {
    // silent - API integrations health should not block provider toggles
  }

  const providerByKey = new Map(providers.map(p => [p.key, p]));
  const codexStatus = providerByKey.get('codex') || null;
  const minimaxStatus = providerByKey.get('minimax') || null;
  const alibabaStatus = providerByKey.get('alibaba') || null;

  // Providers that are not set up yet are not actionable here, and there are
  // usually more of them than configured ones, so they collapse into a
  // disclosure at the end of the list rather than burying the live providers.
  const unconfiguredGroup = document.createElement('details');
  unconfiguredGroup.className = 'provider-unconfigured';
  let unconfiguredCount = 0;

  providers
    .filter(p => p.key !== 'codex' && p.key !== 'minimax' && p.key !== 'alibaba')
    .forEach((p) => {
      const vis = baseVisibility[p.key] || {
        polling: p.pollingEnabled !== false,
        dashboard: p.dashboardVisible !== false
      };
      const configured = p.configured !== false;
      const row = createProviderToggleRow({
        key: p.key,
        name: p.name,
        desc: p.description,
        vis,
        configured,
        autoDetectable: !!p.autoDetectable,
        isPolling: !!p.isPolling
      });
      // Auto-detectable providers can start reporting without being configured,
      // so treat anything currently polling as live.
      if (configured || p.isPolling) {
        container.appendChild(row);
      } else {
        unconfiguredGroup.appendChild(row);
        unconfiguredCount += 1;
      }
    });

  // Codex: always ONE card with sub-profiles listed inside
  let codexSection = null;
  try {
    const res = await authFetch(`${API_BASE}/api/codex/profiles`);
    if (res.ok) {
      const data = await res.json();
      const profiles = Array.isArray(data.profiles) ? data.profiles : [];
      codexSection = createCodexProviderSection(profiles, codexStatus, baseVisibility);
    }
  } catch (e) {
    // fall back to single row below
  }

  if (codexSection) {
    container.appendChild(codexSection);
  } else {
    // fallback single row
    const fallbackCodex = codexStatus || {
      key: 'codex',
      name: 'Codex',
      description: 'OpenAI Codex usage tracking',
      configured: false,
      autoDetectable: true,
      pollingEnabled: true,
      dashboardVisible: true,
      isPolling: false
    };
    const vis = baseVisibility.codex || {
      polling: fallbackCodex.pollingEnabled !== false,
      dashboard: fallbackCodex.dashboardVisible !== false
    };
    container.appendChild(createProviderToggleRow({
      key: 'codex',
      name: fallbackCodex.name || 'Codex',
      desc: fallbackCodex.description || 'OpenAI Codex usage tracking',
      vis,
      configured: fallbackCodex.configured !== false,
      autoDetectable: !!fallbackCodex.autoDetectable,
      isPolling: !!fallbackCodex.isPolling
    }));
  }

  // MiniMax: similar to Codex - ONE card with sub-accounts listed inside
  let minimaxSection = null;
  try {
    const res = await authFetch(`${API_BASE}/api/minimax/accounts`);
    if (res.ok) {
      const data = await res.json();
      const accounts = Array.isArray(data.accounts) ? data.accounts : [];
      minimaxSection = createMiniMaxProviderSection(accounts, minimaxStatus, baseVisibility);
    }
  } catch (e) {
    // fall back to single row below
  }

  if (minimaxSection) {
    container.appendChild(minimaxSection);
  } else {
    const fallbackMinimax = minimaxStatus || {
      key: 'minimax',
      name: 'MiniMax',
      description: 'MiniMax Coding Plan usage tracking',
      configured: false,
      autoDetectable: false,
      pollingEnabled: true,
      dashboardVisible: true,
      isPolling: false
    };
    const vis = baseVisibility.minimax || {
      polling: fallbackMinimax.pollingEnabled !== false,
      dashboard: fallbackMinimax.dashboardVisible !== false
    };
    container.appendChild(createProviderToggleRow({
      key: 'minimax',
      name: fallbackMinimax.name || 'MiniMax',
      desc: fallbackMinimax.description || 'MiniMax Coding Plan usage tracking',
      vis,
      configured: fallbackMinimax.configured !== false,
      autoDetectable: false,
      isPolling: !!fallbackMinimax.isPolling
    }));
  }

  // Alibaba (multi-account, like MiniMax) - ONE card with sub-accounts listed inside
  let alibabaSection = null;
  try {
    const res = await authFetch(`${API_BASE}/api/alibaba/accounts`);
    if (res.ok) {
      const data = await res.json();
      const accounts = Array.isArray(data.accounts) ? data.accounts : [];
      alibabaSection = createAlibabaProviderSection(accounts, alibabaStatus, baseVisibility);
    }
  } catch (e) {
    // fall back to single row below
  }

  if (alibabaSection) {
    container.appendChild(alibabaSection);
  } else {
    const fallbackAlibaba = alibabaStatus || {
      key: 'alibaba',
      name: 'Alibaba Token Plan',
      description: 'Alibaba Token Plan usage tracking',
      configured: false,
      autoDetectable: false,
      pollingEnabled: true,
      dashboardVisible: true,
      isPolling: false
    };
    const vis = baseVisibility.alibaba || {
      polling: fallbackAlibaba.pollingEnabled !== false,
      dashboard: fallbackAlibaba.dashboardVisible !== false
    };
    container.appendChild(createProviderToggleRow({
      key: 'alibaba',
      name: fallbackAlibaba.name || 'Alibaba Token Plan',
      desc: fallbackAlibaba.description || 'Alibaba Token Plan usage tracking',
      vis,
      configured: fallbackAlibaba.configured !== false,
      autoDetectable: false,
      isPolling: !!fallbackAlibaba.isPolling
    }));
  }

  container.appendChild(createAPIIntegrationsToggleRow(State.apiIntegrationsVisibility || { dashboard: true }, apiIntegrationsHealth));

  if (unconfiguredCount > 0) {
    const summary = document.createElement('summary');
    summary.textContent = `Not configured (${unconfiguredCount})`;
    unconfiguredGroup.prepend(summary);
    container.appendChild(unconfiguredGroup);
  }
}

async function fetchMenubarProviders() {
  let providers = [];
  try {
    const res = await authFetch(`${API_BASE}/api/providers/status`);
    if (res.ok) {
      const data = await res.json();
      providers = Array.isArray(data.providers) ? data.providers : [];
    }
  } catch (e) {
    providers = [];
  }

  if (providers.length === 0) {
    return [];
  }

  const providerByKey = new Map(providers.map(p => [p.key, p]));
  const codexStatus = providerByKey.get('codex') || null;
  const items = providers
    .filter(p => p.key !== 'codex')
    .map(p => ({
      key: p.key,
      name: p.name,
      meta: `${p.pollingEnabled === false ? 'Telemetry Off' : 'Telemetry On'} · ${p.dashboardVisible === false ? 'Hidden from dashboard' : 'Visible in dashboard'}`,
      dashboardVisible: p.dashboardVisible !== false,
    }));

  try {
    const res = await authFetch(`${API_BASE}/api/codex/profiles`);
    if (res.ok) {
      const data = await res.json();
      const profiles = Array.isArray(data.profiles) ? data.profiles : [];
      // Always use account-scoped keys (codex:1) so settings match menubar card
      // IDs. A bare "codex" key used to drop single-account Codex after save
      // (visible_providers filter is exact-match against "codex:N" cards).
      if (profiles.length >= 1) {
        profiles.forEach(profile => {
          const key = `codex:${profile.id}`;
          items.push({
            key,
            name: profiles.length > 1 ? `Codex - ${profile.name}` : (codexStatus?.name || 'Codex'),
            meta: profiles.length > 1
              ? 'Per-account Codex usage'
              : `${codexStatus?.pollingEnabled === false ? 'Telemetry Off' : 'Telemetry On'} · ${codexStatus?.dashboardVisible === false ? 'Hidden from dashboard' : 'Visible in dashboard'}`,
            dashboardVisible: codexStatus ? codexStatus.dashboardVisible !== false : true,
          });
        });
        return items;
      }
    }
  } catch (e) {
    // fall back to single Codex item below
  }

  if (codexStatus) {
    // Last resort when profiles API is unavailable; backend also accepts bare
    // "codex" as matching any codex:N card.
    items.push({
      key: 'codex',
      name: codexStatus.name || 'Codex',
      meta: `${codexStatus.pollingEnabled === false ? 'Telemetry Off' : 'Telemetry On'} · ${codexStatus.dashboardVisible === false ? 'Hidden from dashboard' : 'Visible in dashboard'}`,
      dashboardVisible: codexStatus.dashboardVisible !== false,
    });
  }

  return items;
}

// Built-in dashboard tab titles (must match server defaultProviderTabLabel).
const DEFAULT_PROVIDER_TAB_LABELS = {
  synthetic: 'Synthetic',
  zai: 'Z.ai',
  anthropic: 'Anthropic',
  copilot: 'Copilot',
  codex: 'Codex',
  antigravity: 'Antigravity',
  minimax: 'MiniMax',
  openrouter: 'OpenRouter',
  gemini: 'Gemini',
  cursor: 'Cursor',
  grok: 'Grok',
  kimi: 'Kimi',
  mistral: 'Mistral',
  opencode: 'OpenCode Go',
  ollama: 'Ollama',
  muse: 'Muse',
  commandcode: 'Command Code',
  zenmux: 'Zenmux',
  litellm: 'LiteLLM',
  alibaba: 'Alibaba',
  moonshot: 'Moonshot',
  deepseek: 'DeepSeek',
  'api-integrations': 'API Integrations',
  both: 'All',
};

function defaultProviderTabLabel(key) {
  if (!key) return '';
  if (DEFAULT_PROVIDER_TAB_LABELS[key]) return DEFAULT_PROVIDER_TAB_LABELS[key];
  return key.charAt(0).toUpperCase() + key.slice(1);
}

function isDashboardSpecialTab(key) {
  return key === 'both' || key === 'api-integrations';
}

function mergeDashboardProviderOrder(preferred, available) {
  const avail = Array.isArray(available) ? available.filter(Boolean) : [];
  const availSet = new Set(avail);
  const seen = new Set();
  const regular = [];
  const specials = [];
  const pushKey = (key) => {
    const k = String(key || '').trim().toLowerCase();
    if (!k || !availSet.has(k) || seen.has(k)) return;
    seen.add(k);
    if (isDashboardSpecialTab(k)) specials.push(k);
    else regular.push(k);
  };
  (Array.isArray(preferred) ? preferred : []).forEach(pushKey);
  // Newly available providers (e.g. Grok) join before special tabs.
  avail.forEach(pushKey);
  const specialOrder = ['api-integrations', 'both'];
  const orderedSpecials = [];
  specialOrder.forEach((k) => {
    if (specials.includes(k)) orderedSpecials.push(k);
  });
  specials.forEach((k) => {
    if (!orderedSpecials.includes(k)) orderedSpecials.push(k);
  });
  return regular.concat(orderedSpecials);
}

async function fetchDashboardTabOrderProviders() {
  // Only providers that appear as dashboard tabs (Dashboard toggle on).
  let providers = [];
  try {
    const res = await authFetch(`${API_BASE}/api/providers/status`);
    if (res.ok) {
      const data = await res.json();
      providers = Array.isArray(data.providers) ? data.providers : [];
    }
  } catch (e) {
    providers = [];
  }

  // Also honor in-memory toggles from this settings session (before full reload).
  const visMap = State.providerVisibility && typeof State.providerVisibility === 'object'
    ? State.providerVisibility
    : {};

  const items = providers
    .filter((p) => p && p.key)
    .filter((p) => {
      const local = visMap[p.key];
      if (local && typeof local === 'object' && Object.prototype.hasOwnProperty.call(local, 'dashboard')) {
        return local.dashboard !== false;
      }
      return p.dashboardVisible !== false;
    })
    .map((p) => ({
      key: p.key,
      defaultName: p.name || defaultProviderTabLabel(p.key),
      meta: 'Shown as a dashboard tab',
      dashboardVisible: true,
    }));

  // Special dashboard-only tabs (not in provider status list as first-class).
  if (State.apiIntegrationsVisibility?.dashboard !== false) {
    const already = items.some((i) => i.key === 'api-integrations');
    if (!already) {
      items.push({
        key: 'api-integrations',
        defaultName: defaultProviderTabLabel('api-integrations'),
        meta: 'Dashboard tools tab',
        dashboardVisible: true,
      });
    }
  }
  // "All" tab only when more than one real provider tab is visible.
  const realCount = items.filter((i) => i.key !== 'api-integrations' && i.key !== 'both').length;
  if (realCount > 1) {
    items.push({
      key: 'both',
      defaultName: defaultProviderTabLabel('both'),
      meta: 'Combined multi-provider view',
      dashboardVisible: true,
    });
  }
  return items;
}

async function populateDashboardTabOrder() {
  const list = document.getElementById('dashboard-tab-order');
  if (!list) return;

  const providers = await fetchDashboardTabOrderProviders();
  if (providers.length === 0) {
    list.innerHTML = '<li class="dashboard-tab-order-item dashboard-tab-order-empty"><span class="dashboard-tab-order-key">No providers available</span></li>';
    State.dashboardProvidersOrder = [];
    return;
  }

  const order = mergeDashboardProviderOrder(
    State.dashboardProvidersOrder,
    providers.map((p) => p.key),
  );
  State.dashboardProvidersOrder = order;
  const labels = State.dashboardProviderLabels && typeof State.dashboardProviderLabels === 'object'
    ? State.dashboardProviderLabels
    : {};
  const byKey = new Map(providers.map((p) => [p.key, p]));
  const ordered = order.map((key) => byKey.get(key)).filter(Boolean);

  const arrowUp = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 19V5M5 12l7-7 7 7"/></svg>';
  const arrowDown = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 5v14M19 12l-7 7-7-7"/></svg>';

  const pencilIcon = '<svg class="dashboard-tab-rename-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>';

  list.innerHTML = ordered.map((provider, index) => {
    const custom = labels[provider.key] || '';
    const placeholder = provider.defaultName || defaultProviderTabLabel(provider.key);
    const canUp = index > 0;
    const canDown = index < ordered.length - 1;
    return `
    <li class="dashboard-tab-order-item" draggable="true" tabindex="0" data-provider="${provider.key}">
      <div class="menubar-order-handle" aria-hidden="true" title="Drag to reorder"><span></span><span></span><span></span></div>
      <div class="dashboard-tab-order-fields">
        <span class="dashboard-tab-order-key">
          <span class="dashboard-tab-order-default">${escapeHTML(placeholder)}</span>
          <code class="dashboard-tab-order-id">${escapeHTML(provider.key)}</code>
        </span>
        <label class="dashboard-tab-rename">
          ${pencilIcon}
          <input type="text" class="dashboard-tab-order-label" data-provider="${provider.key}"
            maxlength="48" value="${escapeHTML(custom)}"
            placeholder="${escapeHTML(placeholder)}"
            title="Rename the ${escapeHTML(placeholder)} tab (leave blank for the default name)"
            aria-label="Rename tab for ${escapeHTML(placeholder)} (leave blank for default)">
        </label>
      </div>
      <div class="dashboard-tab-order-move">
        <button type="button" data-dashboard-move="up" data-provider="${provider.key}" ${canUp ? '' : 'disabled'} aria-label="Move ${escapeHTML(placeholder)} up" title="Move up">${arrowUp}</button>
        <button type="button" data-dashboard-move="down" data-provider="${provider.key}" ${canDown ? '' : 'disabled'} aria-label="Move ${escapeHTML(placeholder)} down" title="Move down">${arrowDown}</button>
      </div>
    </li>`;
  }).join('');

  // Drag-and-drop
  list.querySelectorAll('.dashboard-tab-order-item').forEach((item) => {
    item.addEventListener('dragstart', () => {
      item.classList.add('dragging');
    });
    item.addEventListener('dragend', () => {
      item.classList.remove('dragging');
      syncDashboardTabOrderFromDOM();
      // Refresh move button disabled state without full re-render (preserves inputs).
      refreshDashboardTabMoveButtons();
    });
    // Don't start drag when editing the label input.
    const input = item.querySelector('.dashboard-tab-order-label');
    if (input) {
      input.addEventListener('mousedown', (e) => e.stopPropagation());
      input.addEventListener('pointerdown', (e) => e.stopPropagation());
      input.addEventListener('input', () => {
        const key = input.dataset.provider;
        if (!key) return;
        if (!State.dashboardProviderLabels || typeof State.dashboardProviderLabels !== 'object') {
          State.dashboardProviderLabels = {};
        }
        const val = (input.value || '').trim();
        if (!val || val === defaultProviderTabLabel(key)) {
          delete State.dashboardProviderLabels[key];
        } else {
          State.dashboardProviderLabels[key] = val.slice(0, 48);
        }
      });
    }
  });

  list.querySelectorAll('button[data-dashboard-move]').forEach((button) => {
    button.addEventListener('click', () => {
      const key = button.getAttribute('data-provider') || '';
      const dir = button.getAttribute('data-dashboard-move') || '';
      if (!key || !dir) return;
      moveDashboardTabItem(key, dir === 'up' ? -1 : 1);
    });
  });

  // Avoid stacking multiple dragover handlers on re-populate.
  if (!list.dataset.dragBound) {
    list.dataset.dragBound = '1';
    list.addEventListener('dragover', (event) => {
      event.preventDefault();
      const dragging = list.querySelector('.dashboard-tab-order-item.dragging');
      if (!dragging) return;
      const after = getDashboardTabDragAfterElement(list, event.clientY);
      if (!after) {
        list.appendChild(dragging);
      } else if (after !== dragging) {
        list.insertBefore(dragging, after);
      }
    }, { passive: false });
  }

  syncDashboardTabOrderFromDOM();
}

function getDashboardTabDragAfterElement(container, y) {
  const items = [...container.querySelectorAll('.dashboard-tab-order-item:not(.dragging)')];
  return items.reduce((closest, child) => {
    const box = child.getBoundingClientRect();
    const offset = y - box.top - box.height / 2;
    if (offset < 0 && offset > closest.offset) {
      return { offset, element: child };
    }
    return closest;
  }, { offset: Number.NEGATIVE_INFINITY, element: null }).element;
}

function syncDashboardTabOrderFromDOM() {
  const list = document.getElementById('dashboard-tab-order');
  if (!list) return;
  State.dashboardProvidersOrder = [...list.querySelectorAll('.dashboard-tab-order-item[data-provider]')]
    .map((item) => item.dataset.provider)
    .filter(Boolean);

  const labels = {};
  list.querySelectorAll('.dashboard-tab-order-label[data-provider]').forEach((input) => {
    const key = input.dataset.provider;
    if (!key) return;
    const val = (input.value || '').trim();
    if (!val) return;
    if (val === defaultProviderTabLabel(key)) return;
    labels[key] = val.slice(0, 48);
  });
  State.dashboardProviderLabels = labels;
}

function refreshDashboardTabMoveButtons() {
  const list = document.getElementById('dashboard-tab-order');
  if (!list) return;
  const items = [...list.querySelectorAll('.dashboard-tab-order-item[data-provider]')];
  items.forEach((item, index) => {
    const up = item.querySelector('button[data-dashboard-move="up"]');
    const down = item.querySelector('button[data-dashboard-move="down"]');
    if (up) up.disabled = index === 0;
    if (down) down.disabled = index === items.length - 1;
  });
}

function moveDashboardTabItem(providerKey, delta) {
  const list = document.getElementById('dashboard-tab-order');
  if (!list) return;
  const items = [...list.querySelectorAll('.dashboard-tab-order-item[data-provider]')];
  const index = items.findIndex((el) => el.dataset.provider === providerKey);
  if (index < 0) return;
  const next = index + delta;
  if (next < 0 || next >= items.length) return;
  const el = items[index];
  if (delta < 0) {
    list.insertBefore(el, items[next]);
  } else {
    list.insertBefore(items[next], el);
  }
  syncDashboardTabOrderFromDOM();
  refreshDashboardTabMoveButtons();
}

async function populateMenubarProviderOrder() {
  const list = document.getElementById('menubar-provider-order');
  if (!list) return;

  const providers = await fetchMenubarProviders();
  State.menubarProviders = providers.slice();
  if (providers.length === 0) {
    list.innerHTML = '<li class="menubar-order-item"><div class="menubar-order-copy"><span class="menubar-order-name">No providers available</span><span class="menubar-order-meta">Configure providers first to control menubar ordering.</span></div></li>';
    return;
  }

  const order = Array.isArray(State.menubarProviderOrder) ? State.menubarProviderOrder : [];
  const indexByKey = new Map(order.map((key, index) => [key, index]));
  providers.sort((a, b) => {
    const left = indexByKey.has(a.key) ? indexByKey.get(a.key) : Number.MAX_SAFE_INTEGER;
    const right = indexByKey.has(b.key) ? indexByKey.get(b.key) : Number.MAX_SAFE_INTEGER;
    if (left !== right) return left - right;
    return a.name.localeCompare(b.name);
  });
  State.menubarProviderOrder = providers.map(provider => provider.key);

  const knownKeys = new Set(providers.map(provider => provider.key));
  const explicitVisible = Array.isArray(State.menubarVisibleProviders)
    ? State.menubarVisibleProviders.filter((providerKey) => knownKeys.has(providerKey))
    : [];
  const visibleSet = new Set(explicitVisible);
  const showAll = visibleSet.size === 0;

  const tabLabels = State.dashboardProviderLabels && typeof State.dashboardProviderLabels === 'object'
    ? State.dashboardProviderLabels
    : {};
  list.innerHTML = providers.map(provider => {
    const visible = showAll || visibleSet.has(provider.key);
    // Prefer dashboard tab rename (base key) so menubar settings match tabs.
    const baseKey = String(provider.key || '').split(':')[0];
    const displayName = (tabLabels[baseKey] || tabLabels[provider.key] || provider.name || baseKey);
    return `
    <li class="menubar-order-item ${provider.dashboardVisible ? '' : 'is-disabled'} ${visible ? '' : 'is-hidden'}" draggable="true" tabindex="0" data-provider="${provider.key}">
      <div class="menubar-order-handle" aria-hidden="true"><span></span><span></span><span></span></div>
      <div class="menubar-order-copy">
        <span class="menubar-order-name">${escapeHTML(displayName)}</span>
        <span class="menubar-order-meta">${provider.meta}</span>
      </div>
      <div class="menubar-order-controls">
        <label class="menubar-order-toggle">
          <input type="checkbox" data-role="menubar-visible" data-provider="${provider.key}" ${visible ? 'checked' : ''}>
          <span>${visible ? 'Show' : 'Hide'}</span>
        </label>
      </div>
    </li>
  `;
  }).join('');

  let dragged = null;
  list.querySelectorAll('.menubar-order-item').forEach(item => {
    item.addEventListener('dragstart', () => {
      dragged = item;
      item.classList.add('dragging');
    });
    item.addEventListener('dragend', () => {
      item.classList.remove('dragging');
      syncMenubarProviderOrder();
    });
  });

  list.querySelectorAll('input[data-role="menubar-visible"]').forEach((input) => {
    input.addEventListener('change', () => {
      const toggles = [...list.querySelectorAll('input[data-role="menubar-visible"]')]
        .filter((toggle) => toggle instanceof HTMLInputElement);

      let visibleProviders = toggles
        .filter((toggle) => toggle.checked)
        .map((toggle) => toggle.dataset.provider)
        .filter(Boolean);

      if (visibleProviders.length === 0 && input instanceof HTMLInputElement) {
        input.checked = true;
        visibleProviders = [input.dataset.provider].filter(Boolean);
      }

      const visibleSet = new Set(visibleProviders);
      list.querySelectorAll('.menubar-order-item[data-provider]').forEach((row) => {
        const rowProvider = row.dataset.provider;
        const rowToggle = row.querySelector('input[data-role="menubar-visible"]');
        if (!rowProvider || !(rowToggle instanceof HTMLInputElement)) return;
        const isVisible = visibleSet.has(rowProvider);
        row.classList.toggle('is-hidden', !isVisible);
        rowToggle.checked = isVisible;
        const label = rowToggle.nextElementSibling;
        if (label) {
          label.textContent = isVisible ? 'Show' : 'Hide';
        }
      });

      if (visibleSet.size === State.menubarProviderOrder.length) {
        State.menubarVisibleProviders = [];
      } else {
        State.menubarVisibleProviders = State.menubarProviderOrder.filter((provider) => visibleSet.has(provider));
      }
    });
  });

  list.addEventListener('dragover', (event) => {
    event.preventDefault();
    const dragging = list.querySelector('.menubar-order-item.dragging');
    if (!dragging) return;
    const afterElement = getMenubarDragAfterElement(list, event.clientY);
    if (!afterElement) {
      list.appendChild(dragging);
    } else if (afterElement !== dragging) {
      list.insertBefore(dragging, afterElement);
    }
  }, { passive: false });

  syncMenubarProviderOrder();
}

function getMenubarDragAfterElement(container, y) {
  const items = [...container.querySelectorAll('.menubar-order-item:not(.dragging)')];
  return items.reduce((closest, child) => {
    const box = child.getBoundingClientRect();
    const offset = y - box.top - box.height / 2;
    if (offset < 0 && offset > closest.offset) {
      return { offset, element: child };
    }
    return closest;
  }, { offset: Number.NEGATIVE_INFINITY, element: null }).element;
}

function syncMenubarProviderOrder() {
  const list = document.getElementById('menubar-provider-order');
  if (!list) return;
  State.menubarProviderOrder = [...list.querySelectorAll('.menubar-order-item[data-provider]')]
    .map(item => item.dataset.provider)
    .filter(Boolean);

  const visibleSet = new Set(
    [...list.querySelectorAll('input[data-role="menubar-visible"]')]
      .filter((input) => input instanceof HTMLInputElement && input.checked)
      .map((input) => input.dataset.provider)
      .filter(Boolean)
  );

  if (visibleSet.size === State.menubarProviderOrder.length) {
    State.menubarVisibleProviders = [];
  } else {
    State.menubarVisibleProviders = State.menubarProviderOrder.filter((provider) => visibleSet.has(provider));
  }
}

function providerStatusBadge(configured, autoDetectable, isPolling) {
  if (!configured) {
    return autoDetectable
      ? '<span class="badge">Auto-detect</span>'
      : '<span class="badge">Not configured</span>';
  }
  if (isPolling) {
    return '<span class="badge">Polling</span>';
  }
  return '<span class="badge">Idle</span>';
}

function updateProviderVisibilityState(provider, role, enabled) {
  if (!State.providerVisibility || typeof State.providerVisibility !== 'object') {
    State.providerVisibility = {};
  }
  if (!State.providerVisibility[provider] || typeof State.providerVisibility[provider] !== 'object') {
    State.providerVisibility[provider] = {};
  }
  State.providerVisibility[provider][role] = enabled;
}

function createProviderToggleRow({ key, name, desc, vis, configured, autoDetectable, isPolling, isDeleted }) {
  const row = document.createElement('div');
  row.className = 'settings-toggle-row settings-toggle-row-dual';
  const badge = isDeleted
    ? '<span class="status-badge deleted" style="background:var(--md-error,#b3261e);color:#fff;padding:2px 8px;border-radius:12px;font-size:0.7rem;margin-left:8px">Deleted</span>'
    : providerStatusBadge(configured, autoDetectable, isPolling);
  const telemetryDisabled = isDeleted ? 'disabled title="Telemetry unavailable - profile deleted"' : '';
  // Determine base provider key for settings (codex:123 → codex)
  // Gear icon only on top-level providers, not sub-profile rows (codex:xxx)
  const isSubProfile = key.includes(':');
  const baseKey = isSubProfile ? key.split(':')[0] : key;
  const hasSettings = !isSubProfile && providerSettingsConfig[baseKey] != null;
  const gearHTML = hasSettings ? `
      <button class="provider-settings-btn" data-provider-key="${baseKey}" title="Configure ${name}" aria-label="Configure ${name}">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
          <circle cx="12" cy="12" r="3"/>
          <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.68 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06A1.65 1.65 0 0 0 9 4.68a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06A1.65 1.65 0 0 0 19.4 9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/>
        </svg>
      </button>` : '<div class="settings-toggle-gear-slot" aria-hidden="true"></div>';
  row.innerHTML = `
    <div class="settings-toggle-info">
      <div class="settings-toggle-label">${name} ${badge}</div>
      <div class="settings-toggle-sublabel">${desc}</div>
    </div>
    <div class="settings-toggle-group">
      <div class="settings-toggle-item">
        <div class="settings-toggle-item-label">Telemetry</div>
        <label class="settings-toggle" title="${isDeleted ? 'Telemetry unavailable - profile deleted' : 'Track usage data in background'}">
          <input type="checkbox" data-provider="${key}" data-role="polling" ${vis.polling !== false && !isDeleted ? 'checked' : ''} ${telemetryDisabled}>
          <span class="settings-toggle-track"></span>
        </label>
      </div>
      <div class="settings-toggle-item">
        <div class="settings-toggle-item-label">Dashboard</div>
        <label class="settings-toggle" title="${isDeleted ? 'Show historical data' : 'Show as individual tab'}">
          <input type="checkbox" data-provider="${key}" data-role="dashboard" ${vis.dashboard !== false ? 'checked' : ''}>
          <span class="settings-toggle-track"></span>
        </label>
      </div>
      ${gearHTML}
    </div>
  `;

  row.querySelectorAll('input[type="checkbox"]').forEach((cb) => {
    cb.addEventListener('change', async (event) => {
      const input = event.target;
      const provider = input.dataset.provider;
      const role = input.dataset.role;
      const enabled = input.checked;
      const feedback = document.getElementById('settings-feedback');

      input.disabled = true;
      try {
        const payload = { provider };
        payload[role] = enabled;
        const res = await authFetch(`${API_BASE}/api/providers/toggle`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        });
        const data = await res.json();
        if (!res.ok || data.success === false) {
          input.checked = !enabled;
          const msg = data && data.message ? data.message : 'Failed to update provider.';
          showSettingsFeedback(feedback, `${name}: ${msg}`, 'error');
          return;
        }

        updateProviderVisibilityState(provider, role, enabled);
        if (provider.startsWith('codex:')) {
          // Keep global codex visibility in sync when account toggles are used.
          updateProviderVisibilityState('codex', role, enabled);
        }
        showSettingsFeedback(feedback, `${name} ${role} ${enabled ? 'enabled' : 'disabled'}.`, 'success');

        // Dashboard Tabs list only shows visible tabs — refresh when visibility changes.
        if (role === 'dashboard') {
          syncDashboardTabOrderFromDOM();
          await populateDashboardTabOrder();
        }

        if (getCurrentProvider() === 'both' && role === 'polling') {
          renderAllProvidersView();
        }
      } catch (e) {
        input.checked = !enabled;
        showSettingsFeedback(document.getElementById('settings-feedback'), `${name}: Network error.`, 'error');
      } finally {
        input.disabled = false;
      }
    });
  });

  // Gear icon click handler - open provider settings modal
  const gearBtn = row.querySelector('.provider-settings-btn');
  if (gearBtn) {
    gearBtn.addEventListener('click', async (e) => {
      e.stopPropagation();
      await openProviderSettingsModal(gearBtn.dataset.providerKey);
    });
  }

  return row;
}

function createAPIIntegrationsToggleRow(visibility, health) {
  const row = document.createElement('div');
  row.className = 'settings-toggle-row settings-toggle-row-dual';
  const statusMeta = getAPIIntegrationsStatusMeta(health);
  row.innerHTML = `
    <div class="settings-toggle-info">
      <div class="settings-toggle-label">API Integrations <span class="badge">${statusMeta.label}</span></div>
      <div class="settings-toggle-sublabel">Local JSONL API telemetry tracking for your own automated integrations.</div>
    </div>
    <div class="settings-toggle-group">
      <div class="settings-toggle-item" aria-hidden="true"></div>
      <div class="settings-toggle-item">
        <div class="settings-toggle-item-label">Dashboard</div>
        <label class="settings-toggle" title="Show as a dedicated dashboard tab">
          <input type="checkbox" data-provider="api-integrations" data-role="api-integrations-dashboard" ${(visibility?.dashboard ?? true) ? 'checked' : ''}>
          <span class="settings-toggle-track"></span>
        </label>
      </div>
      <div class="settings-toggle-gear-slot" aria-hidden="true"></div>
    </div>
  `;

  row.querySelector('input[type="checkbox"]')?.addEventListener('change', async (event) => {
    const input = event.target;
    const enabled = input.checked;
    const feedback = document.getElementById('settings-feedback');
    input.disabled = true;
    try {
      invalidateSettingsData();
      const res = await authFetch(`${API_BASE}/api/settings`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ api_integrations_visibility: { dashboard: enabled } }),
      });
      const data = await res.json();
      if (!res.ok) {
        input.checked = !enabled;
        showSettingsFeedback(feedback, data.error || 'Failed to update API Integrations visibility.', 'error');
        return;
      }
      State.apiIntegrationsVisibility = data.api_integrations_visibility || { dashboard: enabled };
      syncDashboardTabOrderFromDOM();
      await populateDashboardTabOrder();
      showSettingsFeedback(feedback, `API Integrations dashboard ${enabled ? 'enabled' : 'disabled'}.`, 'success');
    } catch (e) {
      input.checked = !enabled;
      showSettingsFeedback(feedback, 'API Integrations visibility update failed.', 'error');
    } finally {
      input.disabled = false;
    }
  });

  return row;
}

// ── Provider Settings Modal ──

// Configuration for each provider's settings fields.
// Each entry defines the form fields shown in the modal.
const providerSettingsConfig = {
  anthropic: {
    title: 'Anthropic',
    desc: 'Configure how onWatch collects Anthropic usage data. Changes take effect after daemon restart.',
    fields: [
      { id: 'source', label: 'Data Source', type: 'select', options: [
        { value: 'auto', text: 'Auto (statusline + API fallback)' },
        { value: 'statusline', text: 'Statusline Only (no API calls for Claude Code logins)' },
        { value: 'api', text: 'API Only (no statusline)' },
      ], default: 'auto', hint: 'Applies to the Claude Code logins on this machine. Auto uses Claude Code\'s statusline for live data and polls the API every N cycles for supplementary quotas. Accounts added through ANTHROPIC_TOKEN_* variables or profile files are always polled through the API.' },
      { id: 'api_poll_cycle_interval', label: 'API Poll Cycle Interval', type: 'number', min: 1, max: 100, default: 10, hint: 'Full API poll every N cycles (e.g., 10 = every 10th poll). Only applies in Auto mode.' },
      { id: 'staleness_minutes', label: 'Statusline Staleness (minutes)', type: 'number', min: 1, max: 60, default: 5, hint: 'How old the statusline data can be before falling back to API polling.' },
      { id: 'cc_detection', label: 'Claude Code Detection', type: 'select', options: [
        { value: 'on', text: 'On (skip OAuth refresh when CC is running)' },
        { value: 'off', text: 'Off (always attempt OAuth refresh)' },
      ], default: 'on', hint: 'When enabled, onWatch skips OAuth token refresh while Claude Code is running to prevent login disruption.' },
      { id: 'auto_start_5h', label: 'Auto-start five-hour session (Beta)', type: 'select', options: [
        { value: 'off', text: 'Off' },
        { value: 'on', text: 'On' },
      ], default: 'off', noRestart: true, hint: 'Beta: when no five-hour session is running, onWatch runs your Claude Code CLI once (claude -p, Haiku) with a one-line prompt so the next window starts counting down right away. Uses your Claude subscription, never API billing, and needs the claude CLI installed and logged in on this machine, on the same account. Each turn counts toward weekly limits like any other tiny message. Works with the auto or API data source, not statusline-only. No daemon restart needed.' },
    ],
  },
  codex: {
    title: 'Codex',
    desc: 'Configure Codex profile discovery and display. Display changes take effect immediately; directory changes require a daemon restart.',
    fields: [
      { id: 'profiles_dir', label: 'Profiles Directory', type: 'text', placeholder: 'Auto-detected (default)', hint: 'Override the auto-detected Codex profiles directory. Leave blank to use the default.' },
      { id: 'display_mode', label: 'Quota Display', type: 'select', options: [
        { value: '', text: 'Use global default' },
        { value: 'usage', text: 'Usage (show utilization %)' },
        { value: 'available', text: 'Available (show remaining %)' },
      ], default: '', noRestart: true, hint: 'Override the global Quota Display setting (Settings → General) for Codex only. Choose "Use global default" to follow the global setting.' },
      { id: 'pace_mode', label: 'Weekly Pace Mode', type: 'select', options: [
        { value: 'calendar', text: 'Calendar (7-day)' },
        { value: '6-day', text: '6-day (Mon-Sat)' },
        { value: '5-day', text: '5-day (Mon-Fri)' },
      ], default: 'calendar', noRestart: true, hint: 'Distributes 100% expected pace across selected work days only. Non-work days show "off day - pace paused".' },
      { id: 'auto_start_5h', label: 'Auto-start 5h window (Beta)', type: 'select', options: [
        { value: 'off', text: 'Off' },
        { value: 'on', text: 'On' },
      ], default: 'off', noRestart: true, hint: 'Beta: when the 5-hour window resets, onWatch sends a tiny Codex request to start the window so the fresh limit begins immediately. This consumes a small amount of quota each reset. Applies on the next reset - no daemon restart needed.' },
      { id: 'auto_start_7d', label: 'Auto-start weekly window (Beta)', type: 'select', options: [
        { value: 'off', text: 'Off' },
        { value: 'on', text: 'On' },
      ], default: 'off', noRestart: true, hint: 'Beta: when the weekly (7-day) window resets, onWatch sends a tiny Codex request to start the window so you keep the full reserve even if you do not use Codex right away. Consumes a small amount of quota. Applies on the next reset - no daemon restart needed.' },
    ],
  },
  copilot: {
    title: 'Copilot',
    desc: 'Configure GitHub Copilot quota tracking. Changes take effect after daemon restart.',
    fields: [
      { id: 'token', label: 'GitHub PAT', type: 'password', placeholder: 'Not configured', hint: 'GitHub Personal Access Token with the copilot scope. Overrides COPILOT_TOKEN from .env.', sensitive: true },
    ],
  },
  zai: {
    title: 'Z.ai',
    desc: 'Configure Z.ai (ZhipuAI) quota tracking. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Not configured', hint: 'Z.ai API key. Overrides ZAI_API_KEY from .env.', sensitive: true },
      { id: 'region', label: 'Region', type: 'select', options: [
        { value: 'global', text: 'Global (api.z.ai)' },
        { value: 'cn', text: 'China (open.bigmodel.cn)' },
      ], default: 'global', hint: 'Selects the API endpoint. Overrides ZAI_REGION from .env.' },
    ],
  },
  minimax: {
    title: 'MiniMax',
    desc: 'Manage MiniMax accounts and API keys. Add multiple accounts to track separate subscriptions.',
    fields: [],
    hasAccountManagement: true,
  },
  alibaba: {
    title: 'Alibaba Token Plan',
    desc: 'Manage Alibaba Token Plan accounts. Paste login_aliyunid_ticket=... from the Alibaba Cloud Model Studio console (that cookie alone is enough), or a full Cookie header or Netscape cookies.txt. It is your full browser session, so treat it like a password. Cookies expire, so re-paste them when polling reports an expired session.',
    fields: [],
    hasAccountManagement: true,
  },
  openrouter: {
    title: 'OpenRouter',
    desc: 'Configure OpenRouter usage tracking. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Not configured', hint: 'OpenRouter API key. Overrides OPENROUTER_API_KEY from .env.', sensitive: true },
    ],
  },
  synthetic: {
    title: 'Synthetic',
    desc: 'Configure Synthetic quota tracking. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Not configured', hint: 'Synthetic API key (must start with syn_). Overrides SYNTHETIC_API_KEY from .env.', sensitive: true },
    ],
  },
  antigravity: {
    title: 'Antigravity',
    desc: 'Choose where quota data comes from. All Antigravity variants share one Google-account quota, so onWatch shows a single card and labels the active source.',
    fields: [
      { id: 'source', label: 'Data Source', type: 'select', options: [
        { value: 'both', text: 'Both (prefer agy CLI, fall back to IDE)' },
        { value: 'cli', text: 'agy CLI only (richer weekly + 5h data)' },
        { value: 'ide', text: 'IDE only (desktop language server)' },
      ], default: 'both', noRestart: true, hint: 'The agy CLI exposes richer weekly + 5-hour quota data but auto-launches a managed agy process. IDE uses the running Antigravity desktop app. Equivalent to ANTIGRAVITY_SOURCE.' },
      { id: 'base_url', label: 'Base URL', type: 'text', placeholder: 'Auto-detected', hint: 'Override the auto-detected Antigravity server URL (e.g. for Docker). Equivalent to ANTIGRAVITY_BASE_URL.' },
      { id: 'csrf_token', label: 'CSRF Token', type: 'password', placeholder: 'Auto-detected', hint: 'Override the CSRF token for the Antigravity server. Equivalent to ANTIGRAVITY_CSRF_TOKEN.', sensitive: true },
    ],
  },
  gemini: {
    title: 'Gemini',
    desc: 'Gemini is auto-detected from your local credentials. Use the telemetry toggle to enable or disable tracking.',
    fields: [],
  },
  mistral: {
    title: 'Mistral', desc: 'Track included API and Vibe allowances plus separate pay-as-you-go charges. Authentication and display changes apply immediately.',
    fields: [
      {id:'enabled',label:'Enable Mistral',type:'select',options:[{value:'true',text:'Enabled'},{value:'false',text:'Disabled'}],default:'false'},
      {id:'auth_mode',label:'Authentication',type:'select',options:[{value:'automatic',text:'Automatic browser import'},{value:'manual',text:'Manual cookies'}],default:'automatic'},
      {id:'browser',label:'Browser',type:'select',options:[{value:'auto',text:'Automatic'},{value:'chrome',text:'Chrome'},{value:'firefox',text:'Firefox'},{value:'safari',text:'Safari (macOS)'},{value:'edge',text:'Edge'}],default:'auto'},
      {id:'browser_profile',label:'Browser profile',type:'text',placeholder:'First working profile',hint:'Profile directory or name. Firefox containers: append ::container=ID. The selected source remains fixed until these settings change.'},
      {id:'auth_cookie',label:'Manual Cookie header',type:'password',placeholder:'Not configured',sensitive:true,hint:'Must contain an ory_session_ cookie. Only sent to Mistral. Overrides MISTRAL_AUTH_COOKIE.'},
      {id:'show_payg',label:'Show pay-as-you-go spend',type:'select',options:[{value:'true',text:'Show'},{value:'false',text:'Hide'}],default:'true',noRestart:true,hint:'Hide the PAYG card and menu bar amount if you only use included allowances. This does not change billing at Mistral.'},
    ]
  },
  opencode: {
    title: 'OpenCode Go',
    desc: 'Configure OpenCode Go quota tracking. onWatch reads your plan\'s 5-hour, weekly and monthly meters from the OpenCode console, using a service-account key or your browser session. Changes apply immediately.',
    fields: [
      { id: 'api_key', label: 'Usage API Key', type: 'password', placeholder: 'Not configured', hint: 'OpenCode console service-account key (oc_sk_...) of the account with the Go subscription. Used instead of the session cookie when set. Overrides OPENCODE_GO_API_KEY from .env.', sensitive: true },
      { id: 'workspace_id', label: 'Workspace ID', type: 'text', placeholder: 'wrk_...', hint: 'Session mode: your OpenCode Go workspace ID (wrk_...). Overrides OPENCODE_GO_WORKSPACE_ID from .env.' },
      { id: 'auth_cookie', label: 'Session Cookie', type: 'password', placeholder: 'Not configured', hint: 'Session mode: the __Host-console_session cookie value from opencode.ai (the old auth cookie no longer works). Overrides OPENCODE_GO_AUTH_COOKIE from .env.', sensitive: true },
    ],
  },
  ollama: {
    title: 'Ollama Cloud',
    desc: 'Configure Ollama Cloud included usage tracking. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Not configured', hint: 'Ollama API key from https://ollama.com/settings/keys. Overrides OLLAMA_API_KEY from .env.', sensitive: true },
      { id: 'monthly_limit', label: 'Monthly Limit', type: 'text', placeholder: 'API or environment', hint: 'Optional monthly included-usage limit in USD. Leave empty to use OLLAMA_MONTHLY_LIMIT, or the limit reported by Ollama if unset. Does not apply to session/weekly plans.' },
      { id: 'reset_day', label: 'Reset Day', type: 'text', placeholder: 'API or environment', hint: 'Optional monthly reset day (1-31) at 00:00 UTC. Days beyond the end of a month use its last day. Leave empty to use OLLAMA_RESET_DAY, or the reset reported by Ollama if unset. Does not apply to session/weekly plans.' },
    ],
  },
  muse: {
    title: 'Muse',
    desc: 'Configure Meta Muse coding-plan quota tracking. Auto-detected from `muse login` when no key is set. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Auto-detected', hint: 'Meta API key. Leave empty to use your `muse login` session. Overrides META_API_KEY from .env.', sensitive: true },
      { id: 'model', label: 'Probe Model', type: 'text', placeholder: 'muse-spark-1.3', hint: 'Model used for the usage probe (for example muse-spark-1.3-contributor). Leave empty to use your Muse settings model. Overrides META_MUSE_MODEL.' },
    ],
  },
  zenmux: {
    title: 'Zenmux',
    desc: 'Track subscription limits and personal account model usage with a Zenmux Management API Key. Standard API keys cannot read these endpoints.',
    fields: [
      { id: 'api_key', label: 'Management API Key', type: 'password', placeholder: 'Not configured', hint: 'Overrides ZENMUX_MANAGEMENT_API_KEY. Changes apply immediately.', sensitive: true },
    ],
  },
  litellm: {
    title: 'LiteLLM',
    desc: 'Track the spend of a LiteLLM proxy virtual key against its budget, and its team budget when the key belongs to a team. Polls the proxy management API only, so it spends nothing.',
    fields: [
      { id: 'api_key', label: 'Virtual Key', type: 'password', placeholder: 'Not configured', hint: 'A virtual key (sk-...) from /key/generate. The proxy master key has no budget. Overrides LITELLM_PROXY_API_KEY. Changes apply immediately.', sensitive: true },
      { id: 'base_url', label: 'Proxy URL', type: 'text', placeholder: 'http://localhost:4000', hint: 'Address of the LiteLLM proxy, with or without /v1. Overrides LITELLM_PROXY_API_BASE.' },
    ],
  },
  commandcode: {
    title: 'Command Code',
    desc: 'Configure Command Code credit and rate-limit tracking. Auto-detected from the Command Code CLI login (or the pi / OMP auth store) when no key is set. Changes take effect after daemon restart.',
    fields: [
      { id: 'api_key', label: 'API Key', type: 'password', placeholder: 'Auto-detected', hint: 'Command Code API key (user_...). Leave empty to use the key saved by the cmd CLI. Overrides COMMAND_CODE_API_KEY from .env.', sensitive: true },
      { id: 'base_url', label: 'Base URL', type: 'text', placeholder: 'https://api.commandcode.ai', hint: 'Override the API base URL for a proxy or a compatible endpoint. Leave empty for the default. Overrides COMMANDCODE_BASE_URL.' },
    ],
  },
};

// isProviderConfigured reports whether the daemon currently treats a
// provider as switched on, from whatever source (settings, .env or a key).
async function isProviderConfigured(key) {
  try {
    const res = await authFetch(`${API_BASE}/api/providers/status`);
    if (!res.ok) return false;
    const data = await res.json();
    const p = (Array.isArray(data.providers) ? data.providers : []).find(x => x.key === key);
    return !!(p && p.configured);
  } catch (e) {
    return false;
  }
}

async function openProviderSettingsModal(providerKey) {
  const config = providerSettingsConfig[providerKey];
  if (!config) return;

  const modal = document.getElementById('provider-settings-modal');
  const titleEl = document.getElementById('provider-settings-title');
  const bodyEl = document.getElementById('provider-settings-body');
  const feedbackEl = document.getElementById('provider-settings-feedback');
  if (!modal || !bodyEl) return;

  titleEl.textContent = config.title + ' Settings';
  if (feedbackEl) { feedbackEl.hidden = true; feedbackEl.textContent = ''; }

  const saved = (State.providerSettings && State.providerSettings[providerKey]) || {};

  // A field shows its default when nothing is saved. Mistral's on/off switch
  // must show the real state instead: Mistral can be switched on from .env,
  // and showing "Disabled" there would switch it off on the next save.
  const effectiveDefaults = {};
  if (providerKey === 'mistral' && saved.enabled === undefined) {
    effectiveDefaults.enabled = (await isProviderConfigured('mistral')) ? 'true' : 'false';
  }
  // A toggle that can also be set in .env (ANTHROPIC_AUTO_START_5H) shows the
  // .env state until the dashboard saves its own value.
  const envDefaults = (State.providerEnvDefaults && State.providerEnvDefaults[providerKey]) || {};
  Object.keys(envDefaults).forEach(id => {
    if (saved[id] === undefined || saved[id] === '') effectiveDefaults[id] = envDefaults[id];
  });
  modal._effectiveDefaults = effectiveDefaults;

  // Build fields HTML (shared for non-Codex providers)
  let buildFieldsHTML = () => {
    if (config.fields.length === 0) {
      return `<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0">${config.desc}</p>`;
    }
    let html = `<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0 0 20px">${config.desc}</p>`;
    html += '<div class="settings-fields">';
    config.fields.forEach(f => {
      html += '<div class="settings-field">';
      html += `<label for="ps-${providerKey}-${f.id}">${f.label}</label>`;

      if (f.type === 'select') {
        html += `<select id="ps-${providerKey}-${f.id}" class="settings-input">`;
        f.options.forEach(o => {
          const sel = (saved[f.id] || effectiveDefaults[f.id] || f.default) === o.value ? ' selected' : '';
          html += `<option value="${o.value}"${sel}>${o.text}</option>`;
        });
        html += '</select>';
      } else if (f.type === 'number') {
        const val = saved[f.id] != null ? saved[f.id] : f.default;
        html += `<input type="number" id="ps-${providerKey}-${f.id}" class="settings-input" min="${f.min || ''}" max="${f.max || ''}" value="${val}" />`;
      } else if (f.type === 'password') {
        const isSet = saved[f.id + '_set'] === true;
        const placeholder = isSet ? 'Key is configured - leave blank to keep' : (f.placeholder || '');
        html += `<input type="password" id="ps-${providerKey}-${f.id}" class="settings-input" placeholder="${placeholder}" autocomplete="off" />`;
        if (isSet) {
          // A blank password means "keep". Clearing is a distinct action, sent
          // as clear_<field> so the backend removes the stored credential and
          // stops the agent.
          html += `<label class="settings-clear-field"><input type="checkbox" id="ps-${providerKey}-${f.id}-clear" data-clear-field="${f.id}" /> Clear saved value</label>`;
        }
      } else {
        const val = saved[f.id] || '';
        html += `<input type="text" id="ps-${providerKey}-${f.id}" class="settings-input" value="${escapeHtml(val)}" placeholder="${f.placeholder || ''}" />`;
      }

      if (f.hint) {
        html += `<span class="settings-field-hint">${f.hint}</span>`;
      }
      html += '</div>';
    });
    html += '</div>';
    return html;
  };

  // For Codex, include profile management section
  if (providerKey === 'codex') {
    let profilesHTML = '<div class="codex-modal-profiles"><h4 style="margin:0 0 12px;font-size:var(--text-label);color:var(--text-secondary)">Saved Profiles</h4>';
    profilesHTML += '<div id="codex-profiles-list">Loading...</div>';
    profilesHTML += '</div>';

    // Build the full body with profiles section first, then settings fields
    bodyEl.innerHTML = profilesHTML + buildFieldsHTML();

    // Fetch and render profiles
    const profilesList = document.getElementById('codex-profiles-list');
    try {
      const res = await authFetch(`${API_BASE}/api/codex/profiles`);
      if (res.ok) {
        const data = await res.json();
        // The API keeps soft-deleted accounts (with deletedAt) so history stays
        // attributable; they have no profile file left to refresh or delete.
        const profiles = (Array.isArray(data.profiles) ? data.profiles : []).filter(profile => !profile.deletedAt);
        if (profiles.length === 0) {
          profilesList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0">No profiles saved. Save your first profile using the CLI: <code>onwatch codex profile save &lt;name&gt;</code></p>';
        } else {
          let html = '';
          profiles.forEach(profile => {
            html += `<div class="codex-profile-item" style="display:flex;align-items:center;justify-content:space-between;padding:8px 0;border-bottom:1px solid var(--border-light)">`;
            html += `<div>`;
            html += `<div style="font-weight:500">${escapeHtml(profile.name)}</div>`;
            html += `<div style="font-size:var(--text-caption);color:var(--text-secondary)">Active</div>`;
            html += `</div>`;
            html += `<div style="display:flex;gap:8px">`;
            html += `<button class="codex-profile-action-btn" data-action="refresh" data-name="${escapeHtml(profile.name)}" title="Refresh from current auth.json" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Refresh</button>`;
            html += `<button class="codex-profile-action-btn" data-action="delete" data-name="${escapeHtml(profile.name)}" title="Delete profile" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer;color:var(--md-error,#b3261e)">Delete</button>`;
            html += `</div></div>`;
          });
          profilesList.innerHTML = html;

          // Attach event handlers to profile action buttons
          profilesList.querySelectorAll('.codex-profile-action-btn').forEach(btn => {
            btn.addEventListener('click', async (e) => {
              const action = btn.dataset.action;
              const name = btn.dataset.name;
              btn.disabled = true;
              btn.textContent = '...';
              try {
                const url = action === 'refresh'
                  ? `${API_BASE}/api/codex/profiles?refresh=${encodeURIComponent(name)}`
                  : `${API_BASE}/api/codex/profiles?name=${encodeURIComponent(name)}`;
                const res = await authFetch(url, {
                  method: action === 'refresh' ? 'POST' : 'DELETE',
                });
                if (res.ok) {
                  // Refresh the profiles list
                  await openProviderSettingsModal('codex');
                } else {
                  const errData = await res.json().catch(() => ({}));
                  alert(`${action === 'refresh' ? 'Refresh' : 'Delete'} failed: ${errData.error || res.statusText}`);
                  btn.disabled = false;
                  btn.textContent = action === 'refresh' ? 'Refresh' : 'Delete';
                }
              } catch (err) {
                alert(`${action === 'refresh' ? 'Refresh' : 'Delete'} failed: ${err.message}`);
                btn.disabled = false;
                btn.textContent = action === 'refresh' ? 'Refresh' : 'Delete';
              }
            });
          });
        }
      } else {
        profilesList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load profiles</p>';
      }
    } catch (e) {
      profilesList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load profiles</p>';
    }
  } else if (providerKey === 'minimax') {
    // MiniMax: account management UI (fully UI-driven, unlike Codex file-based profiles)
    let accountsHTML = '<div class="minimax-modal-accounts">';
    accountsHTML += '<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0 0 16px">' + config.desc + '</p>';
    accountsHTML += '<div style="display:flex;align-items:center;justify-content:space-between;margin-bottom:12px">';
    accountsHTML += '<h4 style="margin:0;font-size:var(--text-label);color:var(--text-secondary)">Accounts</h4>';
    accountsHTML += '<button id="minimax-add-account-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">+ Add Account</button>';
    accountsHTML += '</div>';
    accountsHTML += '<div id="minimax-accounts-list">Loading...</div>';
    accountsHTML += '<div id="minimax-add-form" hidden style="margin-top:12px;padding:12px;border:1px solid var(--border);border-radius:8px;background:var(--surface-inset)">';
    accountsHTML += '<div class="settings-fields">';
    accountsHTML += '<div class="settings-field"><label for="minimax-new-name">Account Name</label><input type="text" id="minimax-new-name" class="settings-input" placeholder="e.g. work, personal" /></div>';
    accountsHTML += '<div class="settings-field"><label for="minimax-new-key">API Key</label><input type="password" id="minimax-new-key" class="settings-input" placeholder="MiniMax API key" autocomplete="off" /></div>';
    accountsHTML += '<div class="settings-field"><label for="minimax-new-region">Region</label><select id="minimax-new-region" class="settings-input"><option value="global">Global</option><option value="cn">China</option></select></div>';
    accountsHTML += '</div>';
    accountsHTML += '<div style="display:flex;gap:8px;margin-top:8px">';
    accountsHTML += '<button id="minimax-save-new-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">Save</button>';
    accountsHTML += '<button id="minimax-cancel-new-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Cancel</button>';
    accountsHTML += '</div></div>';
    accountsHTML += '</div>';

    bodyEl.innerHTML = accountsHTML;

    // Wire add button
    const addBtn = document.getElementById('minimax-add-account-btn');
    const addForm = document.getElementById('minimax-add-form');
    if (addBtn && addForm) {
      addBtn.addEventListener('click', () => { addForm.hidden = false; addBtn.hidden = true; });
      document.getElementById('minimax-cancel-new-btn')?.addEventListener('click', () => { addForm.hidden = true; addBtn.hidden = false; });
      document.getElementById('minimax-save-new-btn')?.addEventListener('click', async () => {
        const name = document.getElementById('minimax-new-name')?.value?.trim();
        const apiKey = document.getElementById('minimax-new-key')?.value?.trim();
        const region = document.getElementById('minimax-new-region')?.value || 'global';
        if (!name) { alert('Account name is required'); return; }
        try {
          const res = await authFetch(`${API_BASE}/api/minimax/accounts`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name, api_key: apiKey, region }),
          });
          if (res.ok) {
            await openProviderSettingsModal('minimax');
          } else {
            const err = await res.json().catch(() => ({}));
            alert('Failed to create account: ' + (err.error || res.statusText));
          }
        } catch (e) { alert('Failed to create account: ' + e.message); }
      });
    }

    // Fetch and render accounts
    const accountsList = document.getElementById('minimax-accounts-list');
    try {
      const res = await authFetch(`${API_BASE}/api/minimax/accounts`);
      if (res.ok) {
        const data = await res.json();
        const accounts = Array.isArray(data.accounts) ? data.accounts : [];
        if (accounts.length === 0) {
          accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0">No accounts configured. Add your first MiniMax account above.</p>';
        } else {
          let html = '';
          accounts.forEach(account => {
            const isDeleted = !!account.deletedAt;
            const regionLabel = account.region === 'cn' ? 'China' : 'Global';
            html += `<div class="minimax-account-item" style="display:flex;align-items:center;justify-content:space-between;padding:10px 0;border-bottom:1px solid var(--border-light)">`;
            html += `<div style="flex:1">`;
            html += `<div style="font-weight:500">${escapeHtml(account.name)}</div>`;
            html += `<div style="font-size:var(--text-caption);color:var(--text-secondary)">${isDeleted ? 'Deleted' : regionLabel + ' - ' + (account.hasKey ? 'Key configured' : 'No key set')}</div>`;
            html += `</div>`;
            html += `<div style="display:flex;gap:8px;align-items:center">`;
            if (!isDeleted) {
              html += `<button class="minimax-acct-btn" data-action="edit" data-id="${account.id}" data-name="${escapeHtml(account.name)}" data-region="${escapeHtml(account.region || 'global')}" data-has-key="${account.hasKey}" title="Edit account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Edit</button>`;
              html += `<button class="minimax-acct-btn" data-action="delete" data-id="${account.id}" data-name="${escapeHtml(account.name)}" title="Delete account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer;color:var(--md-error,#b3261e)">Delete</button>`;
            } else {
              html += `<button class="minimax-acct-btn" data-action="restore" data-id="${account.id}" data-name="${escapeHtml(account.name)}" title="Restore account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer;color:var(--accent-teal,#0d9488)">Restore</button>`;
            }
            html += `</div></div>`;
          });
          accountsList.innerHTML = html;

          // Wire action buttons
          accountsList.querySelectorAll('.minimax-acct-btn').forEach(btn => {
            btn.addEventListener('click', async () => {
              const action = btn.dataset.action;
              const id = btn.dataset.id;
              if (action === 'delete') {
                if (!confirm(`Delete account "${btn.dataset.name}"? Historical data will be preserved.`)) return;
                btn.disabled = true; btn.textContent = '...';
                try {
                  const res = await authFetch(`${API_BASE}/api/minimax/accounts?id=${id}`, { method: 'DELETE' });
                  if (res.ok) { await openProviderSettingsModal('minimax'); }
                  else { const e = await res.json().catch(() => ({})); alert('Delete failed: ' + (e.error || res.statusText)); btn.disabled = false; btn.textContent = 'Delete'; }
                } catch (e) { alert('Delete failed: ' + e.message); btn.disabled = false; btn.textContent = 'Delete'; }
              } else if (action === 'restore') {
                btn.disabled = true; btn.textContent = '...';
                try {
                  const res = await authFetch(`${API_BASE}/api/minimax/accounts?id=${id}`, {
                    method: 'PUT',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ restore: true }),
                  });
                  if (res.ok) { await openProviderSettingsModal('minimax'); }
                  else { const e = await res.json().catch(() => ({})); alert('Restore failed: ' + (e.error || res.statusText)); btn.disabled = false; btn.textContent = 'Restore'; }
                } catch (e) { alert('Restore failed: ' + e.message); btn.disabled = false; btn.textContent = 'Restore'; }
              } else if (action === 'edit') {
                // Show inline edit form
                const item = btn.closest('.minimax-account-item');
                if (!item) return;
                const currentName = btn.dataset.name;
                const currentRegion = btn.dataset.region;
                const hasKey = btn.dataset.hasKey === 'true';
                item.innerHTML = `<div style="width:100%">
                  <div class="settings-fields" style="gap:8px">
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">Name</label><input type="text" class="settings-input minimax-edit-name" value="${escapeHtml(currentName)}" /></div>
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">API Key</label><input type="password" class="settings-input minimax-edit-key" placeholder="${hasKey ? 'Key configured - leave blank to keep' : 'Enter API key'}" autocomplete="off" /></div>
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">Region</label><select class="settings-input minimax-edit-region"><option value="global"${currentRegion !== 'cn' ? ' selected' : ''}>Global</option><option value="cn"${currentRegion === 'cn' ? ' selected' : ''}>China</option></select></div>
                  </div>
                  <div style="display:flex;gap:8px;margin-top:8px">
                    <button class="minimax-edit-save" data-id="${id}" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">Save</button>
                    <button class="minimax-edit-cancel" style="padding:4px 12px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Cancel</button>
                  </div>
                </div>`;
                item.querySelector('.minimax-edit-cancel')?.addEventListener('click', () => openProviderSettingsModal('minimax'));
                item.querySelector('.minimax-edit-save')?.addEventListener('click', async (e) => {
                  const saveBtn = e.target;
                  const newName = item.querySelector('.minimax-edit-name')?.value?.trim();
                  const newKey = item.querySelector('.minimax-edit-key')?.value?.trim();
                  const newRegion = item.querySelector('.minimax-edit-region')?.value;
                  const body = {};
                  if (newName && newName !== currentName) body.name = newName;
                  if (newKey) body.api_key = newKey;
                  if (newRegion && newRegion !== currentRegion) body.region = newRegion;
                  if (Object.keys(body).length === 0) { await openProviderSettingsModal('minimax'); return; }
                  saveBtn.disabled = true; saveBtn.textContent = '...';
                  try {
                    const res = await authFetch(`${API_BASE}/api/minimax/accounts?id=${id}`, {
                      method: 'PUT',
                      headers: { 'Content-Type': 'application/json' },
                      body: JSON.stringify(body),
                    });
                    if (res.ok) { await openProviderSettingsModal('minimax'); }
                    else { const err = await res.json().catch(() => ({})); alert('Update failed: ' + (err.error || res.statusText)); saveBtn.disabled = false; saveBtn.textContent = 'Save'; }
                  } catch (e) { alert('Update failed: ' + e.message); saveBtn.disabled = false; saveBtn.textContent = 'Save'; }
                });
              }
            });
          });
        }
      } else {
        accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load accounts</p>';
      }
    } catch (e) {
      accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load accounts</p>';
    }
  } else if (providerKey === 'alibaba') {
    // Alibaba: account management UI (cookies-based, fully UI-driven)
    let accountsHTML = '<div class="alibaba-modal-accounts">';
    accountsHTML += '<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0 0 16px">' + config.desc + '</p>';
    accountsHTML += '<div style="display:flex;align-items:center;justify-content:space-between;margin-bottom:12px">';
    accountsHTML += '<h4 style="margin:0;font-size:var(--text-label);color:var(--text-secondary)">Accounts</h4>';
    accountsHTML += '<button id="alibaba-add-account-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">+ Add Account</button>';
    accountsHTML += '</div>';
    accountsHTML += '<div id="alibaba-accounts-list">Loading...</div>';
    accountsHTML += '<div id="alibaba-add-form" hidden style="margin-top:12px;padding:12px;border:1px solid var(--border);border-radius:8px;background:var(--surface-inset)">';
    accountsHTML += '<div class="settings-fields">';
    accountsHTML += '<div class="settings-field"><label for="alibaba-new-name">Account Name</label><input type="text" id="alibaba-new-name" class="settings-input" placeholder="e.g. work, personal" /></div>';
    accountsHTML += '<div class="settings-field"><label for="alibaba-new-key">Session Cookies</label><textarea id="alibaba-new-key" class="settings-input" rows="4" placeholder="login_aliyunid_ticket=... (alone is enough), or a full Cookie header or Netscape cookies.txt export" autocomplete="off" spellcheck="false"></textarea></div>';
    accountsHTML += '<div class="settings-field"><label for="alibaba-new-region">Region</label><input type="text" id="alibaba-new-region" class="settings-input" value="ap-southeast-1" placeholder="ap-southeast-1" autocomplete="off" /></div>';
    accountsHTML += '</div>';
    accountsHTML += '<div style="display:flex;gap:8px;margin-top:8px">';
    accountsHTML += '<button id="alibaba-save-new-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">Save</button>';
    accountsHTML += '<button id="alibaba-cancel-new-btn" style="padding:4px 12px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Cancel</button>';
    accountsHTML += '</div></div>';
    accountsHTML += '</div>';

    bodyEl.innerHTML = accountsHTML;

    // Wire add button
    const addBtn = document.getElementById('alibaba-add-account-btn');
    const addForm = document.getElementById('alibaba-add-form');
    if (addBtn && addForm) {
      addBtn.addEventListener('click', () => { addForm.hidden = false; addBtn.hidden = true; });
      document.getElementById('alibaba-cancel-new-btn')?.addEventListener('click', () => { addForm.hidden = true; addBtn.hidden = false; });
      document.getElementById('alibaba-save-new-btn')?.addEventListener('click', async () => {
        const name = document.getElementById('alibaba-new-name')?.value?.trim();
        const apiKey = document.getElementById('alibaba-new-key')?.value?.trim();
        const region = document.getElementById('alibaba-new-region')?.value?.trim() || 'ap-southeast-1';
        if (!name) { alert('Account name is required'); return; }
        try {
          const res = await authFetch(`${API_BASE}/api/alibaba/accounts`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name, cookies: apiKey, region }),
          });
          if (res.ok) {
            await openProviderSettingsModal('alibaba');
          } else {
            const err = await res.json().catch(() => ({}));
            alert('Failed to create account: ' + (err.error || res.statusText));
          }
        } catch (e) { alert('Failed to create account: ' + e.message); }
      });
    }

    // Fetch and render accounts
    const accountsList = document.getElementById('alibaba-accounts-list');
    try {
      const res = await authFetch(`${API_BASE}/api/alibaba/accounts`);
      if (res.ok) {
        const data = await res.json();
        const accounts = Array.isArray(data.accounts) ? data.accounts : [];
        if (accounts.length === 0) {
          accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label);margin:0">No accounts configured. Add your first Alibaba account above.</p>';
        } else {
          let html = '';
          accounts.forEach(account => {
            const isDeleted = !!account.deletedAt;
            const regionLabel = account.region || 'ap-southeast-1';
            html += `<div class="alibaba-account-item" style="display:flex;align-items:center;justify-content:space-between;padding:10px 0;border-bottom:1px solid var(--border-light)">`;
            html += `<div style="flex:1">`;
            html += `<div style="font-weight:500">${escapeHtml(account.name)}</div>`;
            html += `<div style="font-size:var(--text-caption);color:var(--text-secondary)">${isDeleted ? 'Deleted' : escapeHTML(regionLabel) + ' - ' + (account.hasCookies ? 'Cookies configured' : 'No cookies set')}</div>`;
            html += `</div>`;
            html += `<div style="display:flex;gap:8px;align-items:center">`;
            if (!isDeleted) {
              html += `<button class="alibaba-acct-btn" data-action="edit" data-id="${account.id}" data-name="${escapeHtml(account.name)}" data-region="${escapeHtml(account.region || 'ap-southeast-1')}" data-has-key="${account.hasCookies}" title="Edit account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Edit</button>`;
              html += `<button class="alibaba-acct-btn" data-action="delete" data-id="${account.id}" data-name="${escapeHtml(account.name)}" title="Delete account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer;color:var(--md-error,#b3261e)">Delete</button>`;
            } else {
              html += `<button class="alibaba-acct-btn" data-action="restore" data-id="${account.id}" data-name="${escapeHtml(account.name)}" title="Restore account" style="padding:4px 8px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer;color:var(--accent-teal,#0d9488)">Restore</button>`;
            }
            html += `</div></div>`;
          });
          accountsList.innerHTML = html;

          // Wire action buttons
          accountsList.querySelectorAll('.alibaba-acct-btn').forEach(btn => {
            btn.addEventListener('click', async () => {
              const action = btn.dataset.action;
              const id = btn.dataset.id;
              if (action === 'delete') {
                if (!confirm(`Delete account "${btn.dataset.name}"? Historical data will be preserved.`)) return;
                btn.disabled = true; btn.textContent = '...';
                try {
                  const res = await authFetch(`${API_BASE}/api/alibaba/accounts?id=${id}`, { method: 'DELETE' });
                  if (res.ok) { await openProviderSettingsModal('alibaba'); }
                  else { const e = await res.json().catch(() => ({})); alert('Delete failed: ' + (e.error || res.statusText)); btn.disabled = false; btn.textContent = 'Delete'; }
                } catch (e) { alert('Delete failed: ' + e.message); btn.disabled = false; btn.textContent = 'Delete'; }
              } else if (action === 'restore') {
                btn.disabled = true; btn.textContent = '...';
                try {
                  const res = await authFetch(`${API_BASE}/api/alibaba/accounts?id=${id}`, {
                    method: 'PUT',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ restore: true }),
                  });
                  if (res.ok) { await openProviderSettingsModal('alibaba'); }
                  else { const e = await res.json().catch(() => ({})); alert('Restore failed: ' + (e.error || res.statusText)); btn.disabled = false; btn.textContent = 'Restore'; }
                } catch (e) { alert('Restore failed: ' + e.message); btn.disabled = false; btn.textContent = 'Restore'; }
              } else if (action === 'edit') {
                // Show inline edit form
                const item = btn.closest('.alibaba-account-item');
                if (!item) return;
                const currentName = btn.dataset.name;
                const currentRegion = btn.dataset.region;
                const hasKey = btn.dataset.hasKey === 'true';
                item.innerHTML = `<div style="width:100%">
                  <div class="settings-fields" style="gap:8px">
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">Name</label><input type="text" class="settings-input alibaba-edit-name" value="${escapeHtml(currentName)}" /></div>
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">Session Cookies</label><textarea class="settings-input alibaba-edit-key" rows="4" placeholder="${hasKey ? 'Cookies configured - leave blank to keep' : 'Paste cookies'}" autocomplete="off" spellcheck="false"></textarea></div>
                    <div class="settings-field" style="margin-bottom:4px"><label style="font-size:var(--text-caption)">Region</label><input type="text" class="settings-input alibaba-edit-region" value="${escapeHtml(currentRegion)}" autocomplete="off" /></div>
                  </div>
                  <div style="display:flex;gap:8px;margin-top:8px">
                    <button class="alibaba-edit-save" data-id="${id}" style="padding:4px 12px;font-size:var(--text-caption);background:var(--md-primary,#6750a4);color:#fff;border:none;border-radius:4px;cursor:pointer">Save</button>
                    <button class="alibaba-edit-cancel" style="padding:4px 12px;font-size:var(--text-caption);background:var(--surface-inset);border:1px solid var(--border);border-radius:4px;cursor:pointer">Cancel</button>
                  </div>
                </div>`;
                item.querySelector('.alibaba-edit-cancel')?.addEventListener('click', () => openProviderSettingsModal('alibaba'));
                item.querySelector('.alibaba-edit-save')?.addEventListener('click', async (e) => {
                  const saveBtn = e.target;
                  const newName = item.querySelector('.alibaba-edit-name')?.value?.trim();
                  const newKey = item.querySelector('.alibaba-edit-key')?.value?.trim();
                  const newRegion = item.querySelector('.alibaba-edit-region')?.value?.trim();
                  const body = {};
                  if (newName && newName !== currentName) body.name = newName;
                  if (newKey) body.cookies = newKey;
                  if (newRegion && newRegion !== currentRegion) body.region = newRegion;
                  if (Object.keys(body).length === 0) { await openProviderSettingsModal('alibaba'); return; }
                  saveBtn.disabled = true; saveBtn.textContent = '...';
                  try {
                    const res = await authFetch(`${API_BASE}/api/alibaba/accounts?id=${id}`, {
                      method: 'PUT',
                      headers: { 'Content-Type': 'application/json' },
                      body: JSON.stringify(body),
                    });
                    if (res.ok) { await openProviderSettingsModal('alibaba'); }
                    else { const err = await res.json().catch(() => ({})); alert('Update failed: ' + (err.error || res.statusText)); saveBtn.disabled = false; saveBtn.textContent = 'Save'; }
                  } catch (e) { alert('Update failed: ' + e.message); saveBtn.disabled = false; saveBtn.textContent = 'Save'; }
                });
              }
            });
          });
        }
      } else {
        accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load accounts</p>';
      }
    } catch (e) {
      accountsList.innerHTML = '<p style="color:var(--text-secondary);font-size:var(--text-label)">Failed to load accounts</p>';
    }
  } else {
    const intro = providerKey === 'mistral' ? `<div class="provider-intro provider-intro-settings">${mistralIntroHTML('settings')}</div>` : '';
    bodyEl.innerHTML = intro + buildFieldsHTML();
  }

  // Store which provider is being edited
  modal.dataset.providerKey = providerKey;
  showDetailModal(modal);
}

function closeProviderSettingsModal() {
  hideDetailModal(document.getElementById('provider-settings-modal'));
}

async function saveProviderSettings() {
  const modal = document.getElementById('provider-settings-modal');
  if (!modal || modal.hidden) return;

  const providerKey = modal.dataset.providerKey;
  const config = providerSettingsConfig[providerKey];
  if (!config || config.fields.length === 0) { closeProviderSettingsModal(); return; }

  // Snapshot current values so we can tell which fields actually changed and
  // whether any changed field requires a daemon restart (fields flagged
  // noRestart apply live).
  const baseline = (State.providerSettings && State.providerSettings[providerKey]) || {};

  const feedbackEl = document.getElementById('provider-settings-feedback');
  const saveBtn = document.getElementById('provider-settings-save');
  if (saveBtn) { saveBtn.disabled = true; saveBtn.textContent = 'Saving...'; }

  // Gather values from the modal form
  const provData = {};
  config.fields.forEach(f => {
    const el = document.getElementById(`ps-${providerKey}-${f.id}`);
    if (!el) return;

    if (f.type === 'password' && f.sensitive) {
      const clearBox = document.getElementById(`ps-${providerKey}-${f.id}-clear`);
      if (clearBox && clearBox.checked) {
        // Explicit clear: the backend removes the stored credential.
        provData[`clear_${f.id}`] = true;
      } else if (el.value) {
        // Only include if user typed a new value; blank means keep.
        provData[f.id] = el.value;
      }
    } else if (f.type === 'number') {
      provData[f.id] = parseInt(el.value, 10) || f.default || 0;
    } else {
      provData[f.id] = el.value.trim();
    }
  });

  // A toggle that follows .env and still shows the .env value is left out,
  // so it keeps following .env. Saving it would pin today's .env value and
  // ignore a later .env change.
  const envDefaults = (State.providerEnvDefaults && State.providerEnvDefaults[providerKey]) || {};
  Object.keys(envDefaults).forEach(id => {
    const unsaved = baseline[id] === undefined || baseline[id] === '';
    if (unsaved && provData[id] === envDefaults[id]) delete provData[id];
  });

  try {
    const payload = { provider_settings: { [providerKey]: provData } };
    invalidateSettingsData();
    const res = await authFetch(`${API_BASE}/api/settings`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    if (!res.ok) {
      const errData = await res.json().catch(() => ({}));
      throw new Error(errData.error || 'Save failed');
    }
    const data = await res.json();
    // Determine restart requirement from the fields the user actually changed.
    let anyChange = false;
    let restartNeeded = false;
    config.fields.forEach(f => {
      if (provData[`clear_${f.id}`] === true) {
        // An explicit clear always removes a credential.
        anyChange = true;
        if (!f.noRestart) restartNeeded = true;
        return;
      }
      if (!(f.id in provData)) return;
      const changed = (f.type === 'password' && f.sensitive)
        ? true // sensitive fields are only present when newly typed
        : String(provData[f.id]) !== String(baseline[f.id] === undefined ? ((modal._effectiveDefaults || {})[f.id] ?? f.default ?? '') : baseline[f.id]);
      if (!changed) return;
      anyChange = true;
      if (!f.noRestart) restartNeeded = true;
    });
    // Update local state with returned settings
    if (data.provider_settings) {
      State.providerSettings = data.provider_settings;
    } else {
      // Merge locally
      if (!State.providerSettings) State.providerSettings = {};
      State.providerSettings[providerKey] = provData;
    }
    // OpenCode, Mistral and LiteLLM build a fresh agent on restart, so a
    // credential or enable change applies without a daemon restart. Every other
    // provider keeps its startup-built agent, so those changes need one.
    if (restartNeeded && (providerKey === 'opencode' || providerKey === 'mistral' || providerKey === 'litellm')) restartNeeded = false;
    const savedMsg = !anyChange
      ? 'Settings saved.'
      : (restartNeeded
        ? 'Settings saved. Restart daemon to apply changes.'
        : 'Settings saved. Changes apply automatically - no restart needed.');
    // Reflect live-applied changes (e.g. Codex auto-start badges) immediately.
    if (providerKey === 'codex') syncCodexAutoStartBadges();
    showSettingsFeedback(feedbackEl, savedMsg, 'success');
    setTimeout(closeProviderSettingsModal, 1200);
  } catch (e) {
    showSettingsFeedback(feedbackEl, e.message || 'Failed to save settings.', 'error');
  } finally {
    if (saveBtn) { saveBtn.disabled = false; saveBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg> Save'; }
  }
}

function setupProviderSettingsModal() {
  const modal = document.getElementById('provider-settings-modal');
  if (!modal) return;

  const closeBtn = document.getElementById('provider-settings-close');
  const cancelBtn = document.getElementById('provider-settings-cancel');
  const saveBtn = document.getElementById('provider-settings-save');

  if (closeBtn) closeBtn.addEventListener('click', closeProviderSettingsModal);
  if (cancelBtn) cancelBtn.addEventListener('click', closeProviderSettingsModal);
  if (saveBtn) saveBtn.addEventListener('click', saveProviderSettings);

  // Close on overlay click
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeProviderSettingsModal();
  });

  // Close on Escape
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !modal.hidden) closeProviderSettingsModal();
  });
}

function setupProviderReload() {
  const section = document.getElementById('panel-providers');
  const fields = document.getElementById('provider-toggles');
  if (!section || !fields) return;
  if (document.getElementById('providers-reload-btn')) return;

  const wrap = document.createElement('div');
  wrap.className = 'settings-actions';
  wrap.innerHTML = `
    <button class="settings-test-btn" id="providers-reload-btn" type="button">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M23 4v6h-6"/><path d="M1 20v-6h6"/><path d="M3.51 9a9 9 0 0 1 14.13-3.36L23 10"/><path d="M20.49 15a9 9 0 0 1-14.13 3.36L1 14"/></svg>
      Reload Providers From .env
    </button>
    <span class="settings-test-result" id="providers-reload-result"></span>
  `;
  section.querySelector('.settings-section')?.appendChild(wrap);

  const btn = document.getElementById('providers-reload-btn');
  const result = document.getElementById('providers-reload-result');
  if (!btn) return;

  btn.addEventListener('click', async () => {
    btn.disabled = true;
    btn.textContent = 'Reloading...';
    if (result) {
      result.textContent = '';
      result.className = 'settings-test-result';
    }
    try {
      const res = await authFetch(`${API_BASE}/api/providers/reload`, { method: 'POST' });
      const data = await res.json();
      if (!res.ok || !data.success) {
        if (result) {
          result.textContent = (data && data.error) || 'Reload failed.';
          result.className = 'settings-test-result error';
        }
      } else {
        await populateProviderToggles(State.providerVisibility || {});
        await populateDashboardTabOrder();
        // The reload can change .env toggle defaults (auto-start), which the
        // provider dialogs compare against when saving; fetch them again.
        invalidateSettingsData();
        try {
          const fresh = await getSettingsData();
          if (fresh) State.providerEnvDefaults = fresh.provider_env_defaults || {};
        } catch (_) { /* keep the old defaults */ }
        if (result) {
          result.textContent = 'Provider configuration reloaded.';
          result.className = 'settings-test-result success';
        }
      }
    } catch (e) {
      if (result) {
        result.textContent = 'Network error.';
        result.className = 'settings-test-result error';
      }
    } finally {
      btn.disabled = false;
      btn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M23 4v6h-6"/><path d="M1 20v-6h6"/><path d="M3.51 9a9 9 0 0 1 14.13-3.36L23 10"/><path d="M20.49 15a9 9 0 0 1-14.13 3.36L1 14"/></svg> Reload Providers From .env';
    }
  });
}

function gatherSettings() {
  const settings = {};

  // SMTP
  const smtpHost = document.getElementById('smtp-host');
  if (smtpHost) {
    settings.smtp = {
      host: smtpHost.value.trim(),
      port: parseInt(document.getElementById('smtp-port')?.value) || 587,
      protocol: document.getElementById('smtp-protocol')?.value || 'auto',
      username: document.getElementById('smtp-username')?.value.trim() || '',
      password: document.getElementById('smtp-password')?.value || '',
      from_address: document.getElementById('smtp-from-address')?.value.trim() || '',
      from_name: document.getElementById('smtp-from-name')?.value.trim() || '',
      to: document.getElementById('smtp-to')?.value.trim() || '',
    };
  }

  // Notifications
  const warningInput = document.getElementById('threshold-warning');
  if (warningInput) {
    const overrides = [];
    document.querySelectorAll('.settings-override-row').forEach(row => {
      const quota = row.querySelector('.override-quota')?.value;
      const provider = row.querySelector('.override-provider')?.value;
      const w = parseFloat(row.querySelector('.override-warning')?.value);
      const c = parseFloat(row.querySelector('.override-critical')?.value);
      const isAbs = row.querySelector('.override-is-absolute')?.value === 'true';
      const disableWarning = !(row.querySelector('.override-enable-warning')?.checked ?? true);
      const disableCrit = !(row.querySelector('.override-enable-critical')?.checked ?? true);
      const disableReset = !(row.querySelector('.override-enable-reset')?.checked ?? true);
      if (quota && !isNaN(w) && !isNaN(c)) {
        overrides.push({ quota_key: quota, provider: provider || '', warning: w, critical: c, is_absolute: isAbs, disable_reset: disableReset, disable_warning: disableWarning, disable_critical: disableCrit });
      }
    });

    settings.notifications = {
      warning_threshold: parseFloat(warningInput.value) || 80,
      critical_threshold: parseFloat(document.getElementById('threshold-critical')?.value) || 95,
      notify_warning: document.getElementById('notify-warning')?.checked ?? true,
      notify_critical: document.getElementById('notify-critical')?.checked ?? true,
      notify_reset: document.getElementById('notify-reset')?.checked ?? true,
      notify_auth_error: document.getElementById('notify-auth-error')?.checked ?? false,
      notify_reset_credit_expiry: document.getElementById('notify-reset-credit-expiry')?.checked ?? true,
      notify_repeat: document.getElementById('notify-repeat')?.checked ?? false,
      cooldown_minutes: parseInt(document.getElementById('notify-cooldown')?.value) || 30,
      channels: {
        email: document.getElementById('channel-email')?.checked ?? true,
        push: document.getElementById('channel-push')?.checked ?? true,
        webhook: document.getElementById('channel-webhook')?.checked ?? false,
      },
      overrides: overrides,
    };
  }

  const webhook = collectWebhookSettings();
  if (webhook) settings.webhook = webhook;

  // Provider visibility
  const toggles = document.querySelectorAll('#provider-toggles input[type="checkbox"]');
  if (toggles.length > 0) {
    const vis = {};
    toggles.forEach(t => {
      const prov = t.dataset.provider;
      const role = t.dataset.role;
      if (prov === 'api-integrations' || role === 'api-integrations-dashboard') return;
      if (!vis[prov]) vis[prov] = {};
      vis[prov][role] = t.checked;
    });
    settings.provider_visibility = vis;
  }

  settings.api_integrations_visibility = {
    dashboard: State.apiIntegrationsVisibility?.dashboard !== false,
  };

  // Dashboard tab order + custom labels (from Settings → Providers list)
  syncDashboardTabOrderFromDOM();
  settings.dashboard_providers_order = Array.isArray(State.dashboardProvidersOrder)
    ? State.dashboardProvidersOrder.slice()
    : [];
  settings.dashboard_provider_labels = (State.dashboardProviderLabels && typeof State.dashboardProviderLabels === 'object')
    ? { ...State.dashboardProviderLabels }
    : {};

  // Timezone
  const tzSelect = document.getElementById('settings-timezone');
  if (tzSelect) {
    settings.timezone = normalizeTz(tzSelect.value);
  }

  // Auto refresh OAuth tokens (coding harness credentials)
  const autoRefresh = document.getElementById('settings-auto-refresh-tokens');
  if (autoRefresh) {
    settings.auto_refresh_tokens = !!autoRefresh.checked;
  }

  // Global display mode goes under provider_settings.global. Other provider
  // settings (API keys, tokens, etc.) are still saved via the per-provider
  // modal because the server strips sensitive keys from the GET response;
  // including them here would clobber them with empty strings on save. The
  // backend deep-merges provider_settings, so writing only `global` is safe.
  const displayModeSelect = document.getElementById('settings-display-mode');
  if (displayModeSelect && displayModeSelect.value) {
    settings.provider_settings = settings.provider_settings || {};
    settings.provider_settings.global = { display_mode: displayModeSelect.value };
  }

  // Per-provider settings (API keys, tokens, etc.) are saved via the provider
  // settings modal (saveProviderSettings), NOT through the general settings
  // save. Including them here would overwrite sensitive keys with empty
  // strings since the server strips them from GET responses for security.

  const menubarShell = document.getElementById('menubar-settings-shell');
  if (menubarShell && !menubarShell.hidden) {
    settings.menubar = {
      enabled: document.getElementById('menubar-enabled')?.checked ?? true,
      default_view: document.getElementById('menubar-default-view')?.value || 'standard',
      refresh_seconds: parseInt(document.getElementById('menubar-refresh')?.value, 10) || 60,
      warning_percent: parseInt(document.getElementById('menubar-warning')?.value, 10) || 70,
      critical_percent: parseInt(document.getElementById('menubar-critical')?.value, 10) || 90,
      providers_order: [...State.menubarProviderOrder],
      visible_providers: [...State.menubarVisibleProviders],
      status_display: State.menubarStatusDisplay ? JSON.parse(JSON.stringify(State.menubarStatusDisplay)) : { mode: 'multi_provider', selected_quotas: [] },
    };
  }

  return settings;
}

function setupSettingsSave() {
  const saveBtn = document.getElementById('settings-save-btn');
  const feedback = document.getElementById('settings-feedback');
  if (!saveBtn) return;

  saveBtn.addEventListener('click', async () => {
    saveBtn.disabled = true;
    saveBtn.textContent = 'Saving...';
    if (feedback) { feedback.hidden = true; }

    let settings;
    try {
      settings = gatherSettings();
    } catch (e) {
      showSettingsFeedback(feedback, e.message || 'Invalid settings.', 'error');
      saveBtn.disabled = false;
      saveBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg> Save Settings';
      return;
    }

    // Client-side validation
    if (settings.notifications) {
      if (settings.notifications.warning_threshold >= settings.notifications.critical_threshold) {
        showSettingsFeedback(feedback, 'Warning threshold must be less than critical threshold.', 'error');
        saveBtn.disabled = false;
        saveBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg> Save Settings';
        return;
      }
    }
    if (settings.menubar) {
      if (settings.menubar.warning_percent >= settings.menubar.critical_percent) {
        showSettingsFeedback(feedback, 'Menubar warning threshold must be less than critical threshold.', 'error');
        saveBtn.disabled = false;
        saveBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg> Save Settings';
        return;
      }
    }

    try {
      invalidateSettingsData();
      const resp = await authFetch('/api/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(settings),
      });
      const data = await resp.json();
      if (!resp.ok) {
        showSettingsFeedback(feedback, data.error || 'Failed to save settings.', 'error');
      } else {
        if (Object.prototype.hasOwnProperty.call(data, 'timezone')) {
          activeTimezone = normalizeTz(data.timezone || '');
          const tzSelect = document.getElementById('settings-timezone');
          if (tzSelect) {
            ensureTimezoneOption(tzSelect, activeTimezone);
            tzSelect.value = activeTimezone;
          }
          updateBrowserDefaultTimezoneText();
          refreshTimezoneSensitiveText();
        }
        if (data.provider_visibility) State.providerVisibility = data.provider_visibility;
        if (data.api_integrations_visibility) State.apiIntegrationsVisibility = data.api_integrations_visibility;
        if (Array.isArray(data.dashboard_providers_order)) {
          State.dashboardProvidersOrder = data.dashboard_providers_order.slice();
        }
        if (data.dashboard_provider_labels && typeof data.dashboard_provider_labels === 'object') {
          State.dashboardProviderLabels = { ...data.dashboard_provider_labels };
        }
        showSettingsFeedback(feedback, 'Settings saved successfully. Reload the dashboard to apply tab order and names.', 'success');
      }
    } catch (e) {
      showSettingsFeedback(feedback, 'Network error. Please try again.', 'error');
    } finally {
      saveBtn.disabled = false;
      saveBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/></svg> Save Settings';
    }
  });
}

function showSettingsFeedback(el, msg, type) {
  if (!el) return;
  el.textContent = msg;
  el.className = 'settings-feedback ' + type;
  el.hidden = false;
  setTimeout(() => { el.hidden = true; }, 5000);
}

function setupSMTPTest() {
  const testBtn = document.getElementById('smtp-test-btn');
  const result = document.getElementById('smtp-test-result');
  if (!testBtn) return;

  testBtn.addEventListener('click', async () => {
    testBtn.disabled = true;
    testBtn.textContent = 'Sending...';
    if (result) { result.textContent = ''; result.className = 'settings-test-result'; }

    try {
      const resp = await authFetch('/api/settings/smtp/test', { method: 'POST' });
      const data = await resp.json();
      if (result) {
        result.textContent = data.message || (data.success ? 'Test email sent.' : 'Test failed.');
        result.className = 'settings-test-result ' + (data.success ? 'success' : 'error');
      }
      // Show diagnostics if available
      const diagEl = document.getElementById('smtp-diagnostics');
      if (diagEl && data.diagnostics) {
        diagEl.textContent = data.diagnostics;
        diagEl.parentElement.hidden = false;
      }
    } catch (e) {
      if (result) {
        result.textContent = 'Network error.';
        result.className = 'settings-test-result error';
      }
    } finally {
      testBtn.disabled = false;
      testBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z"/></svg> Send Test Email';
    }
  });
}

// Parses the "Name: value" per line textarea into a headers object.
// Returns null when a line is malformed so the caller can surface an error.
function parseWebhookHeaders(text) {
  const headers = {};
  const lines = (text || '').split('\n');
  for (const line of lines) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const idx = trimmed.indexOf(':');
    if (idx <= 0) return null;
    const name = trimmed.slice(0, idx).trim();
    const value = trimmed.slice(idx + 1).trim();
    if (!name) return null;
    headers[name] = value;
  }
  return headers;
}

function formatWebhookHeaders(headers) {
  if (!headers) return '';
  return Object.keys(headers).map(name => name + ': ' + headers[name]).join('\n');
}

function loadWebhookSettings(webhook) {
  const urlInput = document.getElementById('webhook-url');
  if (!urlInput) return;

  const w = webhook || {};
  urlInput.value = w.url || '';
  setVal('webhook-timeout', w.timeout_seconds || 5);
  setVal('webhook-retries', typeof w.retries === 'number' ? w.retries : 2);

  const headersInput = document.getElementById('webhook-headers');
  if (headersInput) headersInput.value = formatWebhookHeaders(w.headers);

  // The token is never echoed back; only whether one is stored.
  const tokenInput = document.getElementById('webhook-token');
  const tokenHint = document.getElementById('webhook-token-hint');
  if (tokenInput) tokenInput.value = '';
  if (tokenHint) {
    tokenHint.textContent = w.bearer_token_set
      ? 'A token is saved. Leave blank to keep it.'
      : 'Stored encrypted. Leave blank to keep the saved token.';
  }

  const events = w.events || {};
  const eventFields = {
    'webhook-event-warning': 'warning',
    'webhook-event-critical': 'critical',
    'webhook-event-reset': 'reset',
    'webhook-event-auth-error': 'auth_error',
    'webhook-event-reset-credit-expiry': 'reset_credit_expiry',
    'webhook-event-starter-success': 'starter_success',
    'webhook-event-starter-failure': 'starter_failure',
  };
  // Warning and critical default on for a fresh config; the rest default off.
  const defaults = { warning: true, critical: true };
  const isNew = !webhook;
  Object.keys(eventFields).forEach(id => {
    const el = document.getElementById(id);
    if (!el) return;
    const key = eventFields[id];
    el.checked = isNew ? !!defaults[key] : events[key] === true;
  });
}

function collectWebhookSettings() {
  const urlInput = document.getElementById('webhook-url');
  if (!urlInput) return null;

  const headersInput = document.getElementById('webhook-headers');
  const headers = parseWebhookHeaders(headersInput ? headersInput.value : '');
  if (headers === null) {
    throw new Error('Custom headers must use "Name: value" on each line.');
  }

  return {
    url: urlInput.value.trim(),
    bearer_token: document.getElementById('webhook-token')?.value || '',
    headers: headers,
    timeout_seconds: parseInt(document.getElementById('webhook-timeout')?.value) || 5,
    retries: parseInt(document.getElementById('webhook-retries')?.value ?? '2') || 0,
    events: {
      warning: document.getElementById('webhook-event-warning')?.checked ?? false,
      critical: document.getElementById('webhook-event-critical')?.checked ?? false,
      reset: document.getElementById('webhook-event-reset')?.checked ?? false,
      auth_error: document.getElementById('webhook-event-auth-error')?.checked ?? false,
      reset_credit_expiry: document.getElementById('webhook-event-reset-credit-expiry')?.checked ?? false,
      starter_success: document.getElementById('webhook-event-starter-success')?.checked ?? false,
      starter_failure: document.getElementById('webhook-event-starter-failure')?.checked ?? false,
    },
  };
}

// The webhook block is the tallest section on the Notifications tab, so it only
// unfolds once the channel is switched on. The fields keep their values while
// hidden, so toggling the channel back on restores whatever was typed.
function syncWebhookConfigVisibility() {
  const section = document.getElementById('webhook-config-section');
  const toggle = document.getElementById('channel-webhook');
  if (!section || !toggle) return;
  section.hidden = !toggle.checked;
}

function setupWebhookConfigDisclosure() {
  const toggle = document.getElementById('channel-webhook');
  if (!toggle) return;
  toggle.addEventListener('change', syncWebhookConfigVisibility);
  syncWebhookConfigVisibility();
}

function setupWebhookTest() {
  setupWebhookConfigDisclosure();
  const testBtn = document.getElementById('webhook-test-btn');
  const result = document.getElementById('webhook-test-result');
  if (!testBtn) return;

  const label = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z"/></svg> Send Test Webhook';

  testBtn.addEventListener('click', async () => {
    testBtn.disabled = true;
    testBtn.textContent = 'Sending...';
    if (result) { result.textContent = ''; result.className = 'settings-test-result'; }

    try {
      const resp = await authFetch('/api/settings/webhook/test', { method: 'POST' });
      const data = await resp.json();
      if (result) {
        const ok = data.success === true;
        result.textContent = data.message || data.error || (ok ? 'Test webhook delivered.' : 'Test failed.');
        result.className = 'settings-test-result ' + (ok ? 'success' : 'error');
      }
    } catch (e) {
      if (result) {
        result.textContent = 'Network error.';
        result.className = 'settings-test-result error';
      }
    } finally {
      testBtn.disabled = false;
      testBtn.innerHTML = label;
    }
  });
}

function setupPushNotifications() {
  var statusLabel = document.getElementById('push-status-label');
  var subscribeBtn = document.getElementById('push-subscribe-btn');
  var channelToggle = document.getElementById('channel-push');
  var testActions = document.getElementById('push-test-actions');
  var testBtn = document.getElementById('push-test-btn');
  var testResult = document.getElementById('push-test-result');

  if (!statusLabel) return;

  // Always collect diagnostics (most useful when push is NOT working)
  collectPushDiagnostics();

  // Check for HTTPS - required for Push API on mobile devices
  // Note: window.isSecureContext is true for localhost over HTTP, but Android Chrome
  // still requires actual HTTPS for push notifications to work reliably
  var isHttps = location.protocol === 'https:';
  if (!isHttps) {
    statusLabel.textContent = 'Push notifications require HTTPS';
    if (channelToggle) { channelToggle.disabled = true; }
    if (subscribeBtn) { subscribeBtn.disabled = true; subscribeBtn.hidden = true; }
    // Add warning message below status
    var warning = document.createElement('div');
    warning.className = 'push-http-warning';
    warning.textContent = 'Requires HTTPS connection. Push notifications are unavailable over HTTP.';
    warning.style.cssText = 'color: #dc2626; font-size: var(--text-caption); margin-top: 4px;';
    statusLabel.parentNode.appendChild(warning);
    return;
  }

  if (!('serviceWorker' in navigator) || !('PushManager' in window)) {
    statusLabel.textContent = 'Push notifications not supported in this browser';
    if (channelToggle) { channelToggle.disabled = true; }
    return;
  }

  // Register service worker
  navigator.serviceWorker.register(BASE_PATH + '/sw.js').then(function(reg) {
    return reg.pushManager.getSubscription();
  }).then(function(sub) {
    if (sub) {
      statusLabel.textContent = 'Subscribed - push notifications active';
      if (subscribeBtn) { subscribeBtn.hidden = true; }
      if (testActions) { testActions.hidden = false; }
    } else {
      statusLabel.textContent = 'Not subscribed - click Enable to subscribe';
      if (subscribeBtn) { subscribeBtn.hidden = false; }
    }
  }).catch(function() {
    statusLabel.textContent = 'Service worker registration failed';
  });

  // Subscribe button
  if (subscribeBtn) {
    subscribeBtn.addEventListener('click', async function() {
      subscribeBtn.disabled = true;
      subscribeBtn.textContent = 'Enabling...';
      try {
        var vapidResp = await authFetch('/api/push/vapid');
        if (!vapidResp.ok) throw new Error('Failed to get VAPID key');
        var vapidData = await vapidResp.json();
        var applicationServerKey = urlBase64ToUint8Array(vapidData.public_key);

        var reg = await navigator.serviceWorker.ready;
        var sub = await reg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: applicationServerKey
        });

        var subJSON = sub.toJSON();
        var saveResp = await authFetch('/api/push/subscribe', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            endpoint: subJSON.endpoint,
            keys: { p256dh: subJSON.keys.p256dh, auth: subJSON.keys.auth }
          })
        });
        if (!saveResp.ok) throw new Error('Failed to save subscription');

        statusLabel.textContent = 'Subscribed - push notifications active';
        subscribeBtn.hidden = true;
        if (testActions) testActions.hidden = false;
        if (channelToggle) channelToggle.checked = true;
      } catch (e) {
        statusLabel.textContent = 'Failed: ' + (e.message || 'unknown error');
      } finally {
        subscribeBtn.disabled = false;
        subscribeBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9M13.73 21a2 2 0 0 1-3.46 0"/></svg> Enable';
      }
    });
  }

  // Unsubscribe when push toggle is turned off
  if (channelToggle) {
    channelToggle.addEventListener('change', async function() {
      if (!channelToggle.checked) {
        try {
          var reg = await navigator.serviceWorker.ready;
          var sub = await reg.pushManager.getSubscription();
          if (sub) {
            var endpoint = sub.endpoint;
            await sub.unsubscribe();
            await authFetch('/api/push/subscribe', {
              method: 'DELETE',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ endpoint: endpoint })
            });
          }
          statusLabel.textContent = 'Not subscribed - click Enable to subscribe';
          if (subscribeBtn) subscribeBtn.hidden = false;
          if (testActions) testActions.hidden = true;
        } catch (e) {
          statusLabel.textContent = 'Failed to unsubscribe';
          channelToggle.checked = true;
        }
      }
    });
  }

  // Test push button
  if (testBtn) {
    testBtn.addEventListener('click', async function() {
      testBtn.disabled = true;
      testBtn.textContent = 'Sending...';
      if (testResult) { testResult.textContent = ''; testResult.className = 'settings-test-result'; }

      try {
        var resp = await authFetch('/api/push/test', { method: 'POST' });
        var data = await resp.json();
        if (testResult) {
          testResult.textContent = data.message || (data.success ? 'Test push sent.' : 'Test failed.');
          testResult.className = 'settings-test-result ' + (data.success ? 'success' : 'error');
        }
      } catch (e) {
        if (testResult) {
          testResult.textContent = 'Network error.';
          testResult.className = 'settings-test-result error';
        }
      } finally {
        testBtn.disabled = false;
        testBtn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9M13.73 21a2 2 0 0 1-3.46 0"/></svg> Send Test Push';
      }
    });
  }

}

async function collectPushDiagnostics() {
  var diagEl = document.getElementById('push-diagnostics');
  if (!diagEl) return;

  var lines = [];
  lines.push('Protocol: ' + location.protocol);
  lines.push('Secure context: ' + (window.isSecureContext ? 'Yes' : 'No'));
  lines.push('Service Worker support: ' + ('serviceWorker' in navigator ? 'Yes' : 'No'));
  lines.push('PushManager support: ' + ('PushManager' in window ? 'Yes' : 'No'));
  lines.push('Notification support: ' + ('Notification' in window ? 'Yes' : 'No'));

  if ('Notification' in window) {
    lines.push('Notification permission: ' + Notification.permission);
  }

  lines.push('User agent: ' + navigator.userAgent);

  // Check Safari
  var isSafari = /^((?!chrome|android).)*safari/i.test(navigator.userAgent);
  if (isSafari) {
    var match = navigator.userAgent.match(/Version\/(\d+\.\d+)/);
    lines.push('Safari version: ' + (match ? match[1] : 'unknown'));
  }

  // Check VAPID key availability
  try {
    var resp = await authFetch('/api/push/vapid');
    if (resp.ok) {
      var data = await resp.json();
      lines.push('VAPID key: ' + (data.public_key ? 'Available (' + data.public_key.substring(0, 12) + '...)' : 'Missing'));
    } else {
      lines.push('VAPID key: Unavailable (HTTP ' + resp.status + ')');
    }
  } catch (e) {
    lines.push('VAPID key: Error fetching');
  }

  // Check service worker registration & subscription
  if ('serviceWorker' in navigator) {
    try {
      var reg = await navigator.serviceWorker.getRegistration(BASE_PATH + '/sw.js');
      if (reg) {
        lines.push('SW registered: Yes (scope: ' + reg.scope + ')');
        lines.push('SW state: ' + (reg.active ? 'active' : reg.installing ? 'installing' : reg.waiting ? 'waiting' : 'none'));
        var sub = await reg.pushManager.getSubscription();
        lines.push('Push subscription: ' + (sub ? 'Active' : 'None'));
      } else {
        lines.push('SW registered: No');
      }
    } catch (e) {
      lines.push('SW check error: ' + e.message);
    }
  }

  diagEl.textContent = lines.join('\n');
  const section = document.getElementById('push-diagnostics-section');
  if (section) section.hidden = false;
}

function urlBase64ToUint8Array(base64String) {
  var padding = '='.repeat((4 - base64String.length % 4) % 4);
  var base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  var rawData = atob(base64);
  var outputArray = new Uint8Array(rawData.length);
  for (var i = 0; i < rawData.length; ++i) {
    outputArray[i] = rawData.charCodeAt(i);
  }
  return outputArray;
}

function setupSettingsPassword() {
  const saveBtn = document.getElementById('password-save-btn');
  const feedback = document.getElementById('settings-password-feedback');
  if (!saveBtn) return;

  saveBtn.addEventListener('click', async () => {
    if (feedback) { feedback.hidden = true; }
    const currentPass = document.getElementById('settings-current-password')?.value;
    const newPass = document.getElementById('settings-new-password')?.value;
    const confirmPass = document.getElementById('settings-confirm-password')?.value;

    if (!currentPass || !newPass) {
      showSettingsFeedback(feedback, 'Please fill in all password fields.', 'error');
      return;
    }
    if (newPass !== confirmPass) {
      showSettingsFeedback(feedback, 'New passwords do not match.', 'error');
      return;
    }
    if (newPass.length < 6) {
      showSettingsFeedback(feedback, 'New password must be at least 6 characters.', 'error');
      return;
    }

    saveBtn.disabled = true;
    saveBtn.textContent = 'Updating...';

    try {
      const resp = await authFetch('/api/password', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ current_password: currentPass, new_password: newPass }),
      });
      const data = await resp.json();
      if (!resp.ok) {
        showSettingsFeedback(feedback, data.error || 'Failed to update password.', 'error');
      } else {
        showSettingsFeedback(feedback, 'Password updated! Redirecting to login...', 'success');
        setTimeout(() => { window.location.href = BASE_PATH + '/login'; }, 1500);
      }
    } catch (e) {
      showSettingsFeedback(feedback, 'Network error.', 'error');
    } finally {
      saveBtn.disabled = false;
      saveBtn.textContent = 'Update Password';
    }
  });
}

function setupOverrides() {
  const addBtn = document.getElementById('add-override-btn');
  if (addBtn) {
    addBtn.addEventListener('click', () => addOverrideRow('', 'anthropic', 80, 95, false, false, false, false));
  }
}

const _overrideQuotasByProvider = {
  anthropic: [
    { key: 'five_hour', label: '5-Hour Limit' },
    { key: 'seven_day', label: 'Weekly All-Model' },
    { key: 'seven_day_sonnet', label: 'Weekly Sonnet' },
    { key: 'monthly_limit', label: 'Monthly Limit' },
    { key: 'extra_usage', label: 'Extra Usage' },
  ],
  codex: [
    { key: 'five_hour', label: '5-Hour Limit' },
    { key: 'seven_day', label: 'Weekly All-Model' },
    { key: 'code_review', label: 'Review Requests' },
  ],
  copilot: [
    { key: 'premium_interactions', label: 'Premium Requests' },
    { key: 'chat', label: 'Chat' },
    { key: 'completions', label: 'Completions' },
  ],
  minimax: [
    { key: 'coding_plan', label: 'Coding Plan (Shared Pool)' },
  ],
  antigravity: [
    { key: 'antigravity_claude_gpt', label: 'Claude + GPT Quota' },
    { key: 'antigravity_gemini', label: 'Gemini Quota' },
  ],
  gemini: [
    { key: 'gemini-3-pro-preview', label: 'Gemini 3 Pro' },
    { key: 'gemini-2.5-pro', label: 'Gemini 2.5 Pro' },
    { key: 'gemini-3-flash-preview', label: 'Gemini 3 Flash' },
    { key: 'gemini-2.5-flash', label: 'Gemini 2.5 Flash' },
    { key: 'gemini-3.1-flash-lite-preview', label: 'Gemini 3.1 Flash Lite' },
    { key: 'gemini-2.5-flash-lite', label: 'Gemini 2.5 Flash Lite' },
  ],
  synthetic: [
    { key: 'subscription', label: 'Subscription' },
    { key: 'search', label: 'Search Queries' },
    { key: 'toolcall', label: 'Tool Calls' },
  ],
  zai: [
    { key: 'tokens', label: 'Tokens Limit' },
    { key: 'time', label: 'Time Limit' },
  ],
  mistral: [ {key:'api_included',label:'Included API',groupBy:'api_included'}, {key:'vibe_included',label:'Included Vibe Code',groupBy:'vibe_included'} ],
  opencode: [
    { key: 'five_hour', label: '5-Hour Limit' },
    { key: 'weekly', label: 'Weekly Limit' },
    { key: 'monthly', label: 'Monthly Limit' },
  ],
  ollama: [
    { key: 'session', label: 'Session Usage' },
    { key: 'weekly', label: 'Weekly Usage' },
    { key: 'monthly', label: 'Monthly Included Usage' },
  ],
  muse: [
    { key: 'window_5h', label: '5h Prompts' },
    { key: 'weekly', label: 'Weekly' },
  ],
};

function _isAbsoluteProvider(provider) {
  return provider === 'synthetic' || provider === 'zai';
}

function _updateOverrideQuotas(row) {
  const provSelect = row.querySelector('.override-provider-select');
  const quotaSelect = row.querySelector('.override-quota');
  const warnInput = row.querySelector('.override-warning');
  const critInput = row.querySelector('.override-critical');
  const absInput = row.querySelector('.override-is-absolute');
  const provider = provSelect.value;
  const quotas = _overrideQuotasByProvider[provider] || [];
  const prevQuota = quotaSelect.value;

  quotaSelect.innerHTML = '<option value="">Select quota...</option>';
  quotas.forEach(q => {
    const opt = document.createElement('option');
    opt.value = q.key;
    opt.textContent = q.label;
    if (q.key === prevQuota) opt.selected = true;
    quotaSelect.appendChild(opt);
  });

  const isAbs = _isAbsoluteProvider(provider);
  absInput.value = isAbs ? 'true' : 'false';
  if (isAbs) {
    warnInput.removeAttribute('max');
    warnInput.placeholder = 'Warn';
    warnInput.title = 'Warning threshold (absolute value)';
    critInput.removeAttribute('max');
    critInput.placeholder = 'Crit';
    critInput.title = 'Critical threshold (absolute value)';
  } else {
    warnInput.setAttribute('max', '100');
    warnInput.placeholder = 'Warn%';
    warnInput.title = 'Warning threshold (%)';
    critInput.setAttribute('max', '100');
    critInput.placeholder = 'Crit%';
    critInput.title = 'Critical threshold (%)';
  }
}

function addOverrideRow(quotaKey, provider, warning, critical, isAbsolute, disableReset, disableWarning, disableCrit) {
  const list = document.getElementById('override-list');
  if (!list) return;

  // Determine provider from quota key if not provided
  if (!provider && quotaKey) {
    for (const [prov, quotas] of Object.entries(_overrideQuotasByProvider)) {
      if (quotas.some(q => q.key === quotaKey)) { provider = prov; break; }
    }
  }

  const row = document.createElement('div');
  row.className = 'settings-override-row';
  row.innerHTML = `
    <select class="settings-input override-provider-select" style="flex:1">
      <option value="anthropic" ${provider === 'anthropic' ? 'selected' : ''}>Anthropic</option>
      <option value="codex" ${provider === 'codex' ? 'selected' : ''}>Codex</option>
      <option value="copilot" ${provider === 'copilot' ? 'selected' : ''}>Copilot</option>
      <option value="minimax" ${provider === 'minimax' ? 'selected' : ''}>MiniMax</option>
      <option value="antigravity" ${provider === 'antigravity' ? 'selected' : ''}>Antigravity</option>
      <option value="gemini" ${provider === 'gemini' ? 'selected' : ''}>Gemini</option>
      <option value="cursor" ${provider === 'cursor' ? 'selected' : ''}>Cursor</option>
      <option value="openrouter" ${provider === 'openrouter' ? 'selected' : ''}>OpenRouter</option>
      <option value="moonshot" ${provider === 'moonshot' ? 'selected' : ''}>Moonshot</option>
      <option value="deepseek" ${provider === 'deepseek' ? 'selected' : ''}>DeepSeek</option>
      <option value="synthetic" ${provider === 'synthetic' ? 'selected' : ''}>Synthetic</option>
      <option value="zai" ${provider === 'zai' ? 'selected' : ''}>Z.ai</option>
    </select>
    <select class="settings-input override-quota" style="flex:2">
      <option value="">Select quota...</option>
    </select>
    <input type="number" class="settings-input settings-input-sm override-warning" value="${warning}" min="0" placeholder="Warn%">
    <input type="number" class="settings-input settings-input-sm override-critical" value="${critical}" min="0" placeholder="Crit%">
    <label class="override-toggle" title="Send warning notifications"><input type="checkbox" class="override-enable-warning" ${!disableWarning ? 'checked' : ''}> Warn</label>
    <label class="override-toggle" title="Send critical notifications"><input type="checkbox" class="override-enable-critical" ${!disableCrit ? 'checked' : ''}> Crit</label>
    <label class="override-toggle" title="Send reset notifications"><input type="checkbox" class="override-enable-reset" ${!disableReset ? 'checked' : ''}> Reset</label>
    <input type="hidden" class="override-provider" value="${provider || 'anthropic'}">
    <input type="hidden" class="override-is-absolute" value="${isAbsolute ? 'true' : 'false'}">
    <button class="override-remove" title="Remove override" type="button">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18 6L6 18M6 6l12 12"/></svg>
    </button>
  `;

  const provSelect = row.querySelector('.override-provider-select');
  const hiddenProv = row.querySelector('.override-provider');
  provSelect.addEventListener('change', () => {
    hiddenProv.value = provSelect.value;
    _updateOverrideQuotas(row);
  });

  row.querySelector('.override-remove').addEventListener('click', () => row.remove());
  list.appendChild(row);

  // Populate quota options for the selected provider
  _updateOverrideQuotas(row);

  // Re-select the quota key if restoring
  if (quotaKey) {
    const quotaSelect = row.querySelector('.override-quota');
    quotaSelect.value = quotaKey;
  }
}

// ═══════════════════════════════════════════
// NOTIFICATION CENTER
// ═══════════════════════════════════════════

let _notificationAlerts = [];

async function fetchSystemAlerts() {
  try {
    const res = await authFetch('/api/alerts');
    if (!res.ok) return [];
    const data = await res.json();
    return data.alerts || [];
  } catch (err) {
    console.error('Failed to fetch system alerts:', err);
    return [];
  }
}

function formatRelativeTime(dateStr) {
  const date = new Date(dateStr);
  const now = new Date();
  const diffMs = now - date;
  const diffMin = Math.floor(diffMs / 60000);
  const diffHr = Math.floor(diffMin / 60);
  const diffDay = Math.floor(diffHr / 24);

  if (diffMin < 1) return 'Just now';
  if (diffMin < 60) return `${diffMin}m ago`;
  if (diffHr < 24) return `${diffHr}h ago`;
  if (diffDay < 7) return `${diffDay}d ago`;
  return date.toLocaleDateString();
}

function renderNotificationItem(alert) {
  const iconSvg = alert.severity === 'error'
    ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="10"/><path d="M12 8v4M12 16h.01"/></svg>'
    : alert.severity === 'warning'
    ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><path d="M12 9v4M12 17h.01"/></svg>'
    : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/></svg>';

  return `
    <div class="notification-item" data-alert-id="${alert.id}">
      <div class="notification-icon ${alert.severity || 'info'}">
        ${iconSvg}
      </div>
      <div class="notification-content">
        <div class="notification-item-title">${escapeHtml(alert.title)}</div>
        <div class="notification-item-message">${escapeHtml(alert.message)}</div>
        <div class="notification-meta">
          <span class="notification-provider">${escapeHtml(alert.provider || 'system')}</span>
          <span class="notification-time">${formatRelativeTime(alert.createdAt)}</span>
        </div>
      </div>
      <button class="notification-dismiss" data-dismiss-id="${alert.id}" title="Dismiss" aria-label="Dismiss notification">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
          <path d="M18 6L6 18M6 6l12 12"/>
        </svg>
      </button>
    </div>
  `;
}

// escapeHtml is the older settings-page helper. Its callers interpolate into
// attribute values too (data-name="...", value="..."), so it must escape quotes
// as well; the textContent/innerHTML round trip it used to do left them raw.
function escapeHtml(str) {
  if (!str) return '';
  return escapeHTML(str);
}

async function updateNotificationCenter() {
  const alerts = await fetchSystemAlerts();
  _notificationAlerts = alerts;

  const badge = document.getElementById('notification-badge');
  const list = document.getElementById('notification-list');

  if (!badge || !list) return;

  // Update badge
  if (alerts.length > 0) {
    badge.textContent = alerts.length > 99 ? '99+' : alerts.length;
    badge.style.display = 'flex';
  } else {
    badge.style.display = 'none';
  }

  // Update list
  if (alerts.length === 0) {
    list.innerHTML = '<div class="notification-empty">No notifications</div>';
  } else {
    list.innerHTML = alerts.map(renderNotificationItem).join('');

    // Add dismiss handlers
    list.querySelectorAll('.notification-dismiss').forEach(btn => {
      btn.addEventListener('click', async (e) => {
        e.stopPropagation();
        const id = parseInt(btn.dataset.dismissId, 10);
        await dismissAlert(id);
      });
    });
  }
}

async function dismissAlert(id) {
  try {
    const res = await authFetch('/api/alerts/dismiss', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id })
    });
    if (res.ok) {
      await updateNotificationCenter();
    }
  } catch (err) {
    console.error('Failed to dismiss alert:', err);
  }
}

async function dismissAllAlerts() {
  try {
    const res = await authFetch('/api/alerts/dismiss-all', {
      method: 'POST'
    });
    if (res.ok) {
      await updateNotificationCenter();
    }
  } catch (err) {
    console.error('Failed to dismiss all alerts:', err);
  }
}

function initNotificationCenter() {
  const bell = document.getElementById('notification-bell');
  const dropdown = document.getElementById('notification-dropdown');
  const dismissAllBtn = document.getElementById('dismiss-all-alerts');

  if (!bell || !dropdown) return;

  // Toggle dropdown on bell click
  bell.addEventListener('click', (e) => {
    e.stopPropagation();
    const isVisible = dropdown.classList.contains('visible');
    dropdown.classList.toggle('visible', !isVisible);
    bell.setAttribute('aria-expanded', !isVisible);
  });

  // Dismiss all button
  if (dismissAllBtn) {
    dismissAllBtn.addEventListener('click', async (e) => {
      e.stopPropagation();
      await dismissAllAlerts();
    });
  }

  // Close dropdown when clicking outside
  document.addEventListener('click', (e) => {
    if (!bell.contains(e.target) && !dropdown.contains(e.target)) {
      dropdown.classList.remove('visible');
      bell.setAttribute('aria-expanded', 'false');
    }
  });

  // Close dropdown on Escape
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && dropdown.classList.contains('visible')) {
      dropdown.classList.remove('visible');
      bell.setAttribute('aria-expanded', 'false');
      bell.focus(); // Return focus to bell for keyboard users
    }
  });

  // Initial fetch
  updateNotificationCenter();

  // Refresh notifications periodically (every 60 seconds)
  setInterval(updateNotificationCenter, 60000);
}

// ── Init ──

document.addEventListener('DOMContentLoaded', async () => {
  // Register service worker for PWA + push (all pages)
  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register(BASE_PATH + '/sw.js').catch(function() {});
  }

  // Settings page has its own initialization
  if (isSettingsPage()) {
    initTheme();
    initLayoutToggle();
    await initSettingsPage();
    return;
  }

  // Preload provider settings (toggles like codex auto_start_5h/7d) on every
  // dashboard view so live UI indicators (e.g. Auto-start badge) can read them
  // without depending on a prior visit to /settings.
  try {
    const d = await getSettingsData();
    if (d) {
      State.providerSettings = d.provider_settings || {};
      State.providerEnvDefaults = d.provider_env_defaults || {};
    }
  } catch (_) { /* non-critical: badges simply won't render until settings load */ }
  // Redirect to saved default provider if no explicit provider in URL
  // Only when multiple providers are available (tabs exist)
  const urlParams = new URLSearchParams(window.location.search);
  const providerNav = document.getElementById('provider-nav');
  if (!urlParams.has('provider') && providerNav) {
    const savedProvider = loadDefaultProvider();
    if (savedProvider) {
      const availableProviders = [...providerNav.querySelectorAll('.provider-tab[data-provider]')].map(t => t.dataset.provider);
      // Only redirect if saved provider is available and different from server default
      if (availableProviders.includes(savedProvider) && savedProvider !== providerNav.dataset.defaultProvider) {
        window.location.href = `${BASE_PATH}/?provider=${savedProvider}`;
        return;
      }
    }
  }

  // Load persisted state (localStorage only - no API calls before auth check)
  loadHiddenQuotas();
  loadCodexAccount();
  if (getCurrentProvider() === 'codex') {
    await loadCodexProfiles();
  } else {
    updateCodexProfileTabsVisibility();
  }
  initCodexProfileTabs();

  loadMiniMaxAccount();
  if (getCurrentProvider() === 'minimax') {
    await loadMiniMaxAccounts();
  } else {
    updateMiniMaxAccountTabsVisibility();
  }
  initMiniMaxAccountTabs();

  loadAlibabaAccount();
  if (getCurrentProvider() === 'alibaba') {
    await loadAlibabaAccounts();
  } else {
    updateAlibabaAccountTabsVisibility();
  }
  initAlibabaAccountTabs();
  if (getCurrentProvider() === 'anthropic') {
    await loadAnthropicAccounts();
  }
  initAnthropicAccountMenu();
  rememberQuotaGridHeight();
  loadAPIIntegrationsPreferences();

  initTheme();
  initLayoutToggle();
  await initTimezoneBadge();
  setupProviderSelector();
  setupZenmuxUsage();
  setupRangeSelector();
  setupAPIIntegrationsMetricSelector();
  setupCycleFilters();
  setupPasswordToggle();
  setupTableControls();
  initCollapsibleSections();
  await setupOverviewControls();
  setupHeaderActions();
  setupCardModals();
  initNotificationCenter();

  if (document.getElementById('usage-chart') || document.getElementById('both-view') || document.getElementById('all-providers-container')) {
    initChart();

    // Critical path: fetch above-fold data in parallel
    Promise.all([
      loadHiddenInsights(),
      // The reserved card height (see rememberQuotaGridHeight) only holds
      // until the first current-data read settles: a provider with nothing to
      // show must not keep an empty block.
      fetchCurrent().finally(() => {
        document.querySelectorAll('.quota-grid').forEach(g => g.classList.add('quota-grid-settled'));
      }),
      fetchDeepInsights(),
      fetchHistory('6h'),
    ]);

    // Preload providers whose history tables should appear immediately.
    const activeProvider = getCurrentProvider();
    const eagerHistoryProviders = new Set(['antigravity', 'minimax', 'gemini', 'cursor']);
    if (eagerHistoryProviders.has(activeProvider)) {
      if (shouldShowCyclesTable(activeProvider)) {
        _lazyLoaded.add('.cycles-section');
        fetchCycles();
      }
      if (shouldShowSessionsTable(activeProvider)) {
        _lazyLoaded.add('.sessions-section');
        fetchSessions();
      }
      if (shouldShowOverviewTable(activeProvider)) {
        _lazyLoaded.add('.cycle-overview-section');
        fetchCycleOverview();
      }
    }

    // Hide cycle overview section entirely for Gemini
    const overviewSection = document.querySelector('.cycle-overview-section');
    if (overviewSection) {
      overviewSection.style.display = activeProvider === 'gemini' ? 'none' : '';
    }

    // Below-fold: lazy-load when sections scroll into view
    if (shouldShowCyclesTable(activeProvider)) {
      lazyLoadOnVisible('.cycles-section', () => fetchCycles());
    }
    if (shouldShowOverviewTable(activeProvider)) {
      lazyLoadOnVisible('.cycle-overview-section', () => fetchCycleOverview());
    }
    if (shouldShowSessionsTable(activeProvider)) {
      lazyLoadOnVisible('.sessions-section', () => fetchSessions());
    }

    startCountdowns();
    startAutoRefresh();

    // Check for updates on load and every 60 minutes
    checkForUpdate();
    setInterval(checkForUpdate, 3600000);

    // Update button click handler
    const updateBtn = document.getElementById('update-btn');
    if (updateBtn) {
      updateBtn.addEventListener('click', applyUpdate);
    }

    // Update sessions table header for "both" mode
    const provider = getCurrentProvider();
    if (provider === 'both') {
      const sessionsHead = document.querySelector('#sessions-table thead tr');
      if (sessionsHead) {
        sessionsHead.innerHTML = `
          <th data-sort-key="provider" role="button" tabindex="0">Provider <span class="sort-arrow"></span></th>
          <th data-sort-key="id" role="button" tabindex="0">Session <span class="sort-arrow"></span></th>
          <th data-sort-key="start" role="button" tabindex="0">Started <span class="sort-arrow"></span></th>
          <th data-sort-key="end" role="button" tabindex="0">Ended <span class="sort-arrow"></span></th>
          <th data-sort-key="duration" role="button" tabindex="0">Duration <span class="sort-arrow"></span></th>
          <th data-sort-key="snapshots" role="button" tabindex="0">Snapshots <span class="sort-arrow"></span></th>
        `;
      }
      // Update cycles table for "both" - add provider column
      const cyclesHead = document.querySelector('#cycles-table thead tr');
      if (cyclesHead) {
        cyclesHead.innerHTML = `
          <th data-sort-key="provider" role="button" tabindex="0">Provider <span class="sort-arrow"></span></th>
          <th data-sort-key="id" role="button" tabindex="0">Cycle <span class="sort-arrow"></span></th>
          <th data-sort-key="start" role="button" tabindex="0">Start <span class="sort-arrow"></span></th>
          <th data-sort-key="end" role="button" tabindex="0">End <span class="sort-arrow"></span></th>
          <th data-sort-key="duration" role="button" tabindex="0">Duration <span class="sort-arrow"></span></th>
          <th data-sort-key="peak" role="button" tabindex="0">Peak <span class="sort-arrow"></span></th>
          <th data-sort-key="total" role="button" tabindex="0">Total <span class="sort-arrow"></span></th>
          <th data-sort-key="rate" role="button" tabindex="0">Rate <span class="sort-arrow"></span></th>
        `;
      }
      // Re-attach sort event listeners (headers were replaced, losing original listeners)
      document.querySelectorAll('#cycles-table th[data-sort-key]').forEach(th => {
        th.addEventListener('click', () => handleTableSort('cycles', th));
        th.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTableSort('cycles', th); } });
      });
      document.querySelectorAll('#sessions-table th[data-sort-key]').forEach(th => {
        th.addEventListener('click', () => handleTableSort('sessions', th));
        th.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTableSort('sessions', th); } });
      });
    }
  }

});

// Mistral is tracked differently from other providers, so the settings
// window and a one-time panel on the Mistral page explain it in plain words.
// Both render from this one list so they cannot drift apart.
const MISTRAL_INTRO_DISMISSED_KEY = 'onwatch-mistral-intro-dismissed';
function mistralIntroPoints(where) {
  const manual = where === 'settings' ? 'choose <strong>Manual cookies</strong> below' : 'choose <strong>Manual cookies</strong> in Mistral\'s settings';
  return [
    '<strong>Uses your browser login.</strong> Unlike most providers, Mistral isn\'t tracked with an API key. onWatch reads your usage from the Mistral website using the login saved in your browser. It only reads Mistral\'s own login cookies, and never saves them.',
    '<strong>On a Mac, you may see a password prompt.</strong> macOS may ask for your Mac password so onWatch can read your browser\'s saved logins. If browser access is denied, right-click the onWatch menubar icon and choose <strong>Grant Browser Access</strong>, then pick the folder it suggests. onWatch retries after access is granted. You can also use <strong>Retry connection</strong> after signing in or allowing a credential prompt.',
    '<strong>Prefer not to use your browser?</strong> Sign in to Mistral with Firefox, which avoids the password prompt, or ' + manual + ' and paste your Mistral cookie yourself.'
  ];
}
function mistralIntroHTML(where) {
  const items = mistralIntroPoints(where).map(p => `<li>${p}</li>`).join('');
  return `<p class="provider-intro-title">How Mistral tracking works</p><ul class="provider-intro-list">${items}</ul>`;
}
function renderMistralIntro() {
  const panel = document.getElementById('mistral-intro');
  if (!panel || panel.dataset.ready === '1') return;
  panel.dataset.ready = '1';
  let dismissed = false;
  try { dismissed = localStorage.getItem(MISTRAL_INTRO_DISMISSED_KEY) === '1'; } catch (e) { /* storage unavailable: show it */ }
  if (dismissed) return;
  panel.innerHTML = mistralIntroHTML('page') + '<button type="button" class="provider-intro-dismiss">Got it</button>';
  panel.querySelector('.provider-intro-dismiss').addEventListener('click', () => {
    panel.hidden = true;
    try { localStorage.setItem(MISTRAL_INTRO_DISMISSED_KEY, '1'); } catch (e) { /* hide for this visit only */ }
  });
  panel.hidden = false;
}
const mistralDisplayNames = {api_included:'Included API usage',vibe_included:'Included Vibe Code usage'};
const mistralChartColors = {api_included:{border:'#ff7000',bg:'rgba(255,112,0,.08)'},vibe_included:{border:'#f5b400',bg:'rgba(245,180,0,.08)'}};
function mistralMoney(value,currency) {
  if (value == null || !Number.isFinite(value)) return 'Unavailable';
  try {return new Intl.NumberFormat(undefined,{style:'currency',currency}).format(value);} catch {return value.toFixed(2)+' '+(currency || '');}
}
let mistralRecovery = null;
let mistralConnectionData = null;
function renderMistralConnection(data) {
  const element = document.getElementById('mistral-connection-status');
  if (!element) return;
  if (!window.MistralRecovery) { element.textContent = data.connection?.message || ''; return; }
  mistralConnectionData = data;
  if (!mistralRecovery) {
    mistralRecovery = new window.MistralRecovery({
      root:element, endpoint:`${API_BASE}/api/mistral/retry`,
      refresh:async signal => {
        const response = await authFetch(`${API_BASE}/api/current?provider=mistral`, {signal});
        if (!response.ok) throw new Error('Mistral status unavailable');
        const fresh = await response.json();
        renderMistralCards(fresh);
        return fresh.connection;
      },
      render:() => { element.innerHTML = mistralRecovery.markup(mistralConnectionData.connection, mistralConnectionData.status); }
    });
  }
  element.innerHTML = mistralRecovery.markup(data.connection, data.status);
}
function renderMistralCards(data) {
  renderMistralIntro();
  const container=document.getElementById('quota-grid-mistral'); if(!container) return;
  container.replaceChildren();
  const add=(title,value,detail,footer,pct,name)=>{
    const card=document.createElement('article');card.className='quota-card';card.dataset.provider='mistral';
    if(name){card.dataset.quota=name;card.tabIndex=0;card.setAttribute('role','button');}
    const h=document.createElement('h2');h.className='quota-title';h.textContent=title;card.append(h);
    const v=document.createElement('p');v.className='usage-percent';v.textContent=value;card.append(v);
    const d=document.createElement('p');d.className='usage-fraction';d.textContent=detail;card.append(d);
    if(Number.isFinite(pct)){const bar=document.createElement('div');bar.className='progress-bar';bar.setAttribute('role','progressbar');bar.setAttribute('aria-valuemin','0');bar.setAttribute('aria-valuemax','100');bar.setAttribute('aria-valuenow',String(Math.min(100,pct)));const fill=document.createElement('div');fill.className='progress-fill';fill.style.width=Math.max(0,Math.min(100,pct))+'%';bar.append(fill);card.append(bar);}
    const f=document.createElement('p');f.className='reset-time';f.textContent=footer;card.append(f);container.append(card);
  };
  for(const name of ['api_included','vibe_included']){
    const q=(data.quotas||[]).find(q=>q.name===name);
    if(!q){add(mistralDisplayNames[name],'Unavailable','Waiting for allowance data','',null,name);continue;}
    const pct=q.cardPercent ?? q.utilization;
    add(mistralDisplayNames[name],pct.toFixed(1)+'%',q.percentOnly ? 'Allowance amount unavailable' : mistralMoney(q.used,q.currency)+' / '+mistralMoney(q.limit,q.currency)+' · '+mistralMoney(q.remaining,q.currency)+' remaining',(q.isStale?'Stale · ':'')+'Updated '+new Date(q.lastUpdatedAt).toLocaleString()+(q.resetsAt?' · Resets '+new Date(q.resetsAt).toLocaleDateString():''),pct,name);
  }
  const b=data.billing||{};
  if (data.showBilling !== false) {
    add('Pay-as-you-go spend',mistralMoney(b.amount,b.currency),b.amount==null?'Mistral has not returned a reliable spend amount.':new Date(b.periodStart).toLocaleDateString()+' - '+new Date(b.periodEnd).toLocaleDateString(),b.capturedAt&&b.amount!=null?(b.status==='stale'?'Stale · ':'')+'Updated '+new Date(b.capturedAt).toLocaleString():'You can hide PAYG in Settings > Providers > Mistral.',null);
  }
  renderMistralConnection(data);
}
