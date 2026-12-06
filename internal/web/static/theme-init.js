// Theme initialization - runs synchronously to prevent flash of unstyled content
(function() {
    const saved = localStorage.getItem('onwatch-theme');
    const prefersDark = window.matchMedia('(prefers-color-scheme: dark)').matches;
    const theme = saved || (prefersDark ? 'dark' : 'light');
    document.documentElement.setAttribute('data-theme', theme);
})();

// Reserve the quota cards' height from the last visit before the first paint,
// so the chart and insights below them do not jump down when the cards
// arrive. The key must match quotaGridHeightKey() in the dashboard script.
(function() {
    try {
        const provider = new URLSearchParams(window.location.search).get('provider') || '';
        const key = 'onwatch-grid-h:' + provider + ':' + Math.round(window.innerWidth / 100);
        const height = parseInt(localStorage.getItem(key), 10);
        if (height > 0 && height < 4000) {
            document.documentElement.style.setProperty('--quota-grid-reserve', height + 'px');
        }
    } catch (e) {
        // Storage disabled: the cards simply take their space when they arrive.
    }
})();
