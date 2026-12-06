// Quota cards fade in once, when the page first shows them. The dashboard
// rebuilds card markup on every refresh, tab switch and account switch, and each
// rebuild would replay the entrance (the flicker this fixes), so once the first
// cards are in, <html> gets .cards-settled and style.css stops animating cards.
//
// The first cards stagger by 60ms each, so the class is set shortly after the
// last of their animations ends, with a cap in case a card is replaced before it
// finishes (a removed element never reports its animationend).
//
// No exports: the Go tests run frontend/*.js as one plain script, so this module
// publishes its function on globalThis for the vitest tests, as legacy.js does.

const CARD_ENTRANCE_SETTLE_AFTER_LAST_END_MS = 120;
const CARD_ENTRANCE_SETTLE_CAP_MS = 2000;

function watchCardEntrance(doc) {
  let settleTimer = null;
  let capTimer = null;

  function settle() {
    clearTimeout(settleTimer);
    clearTimeout(capTimer);
    doc.documentElement.classList.add('cards-settled');
    doc.removeEventListener('animationstart', onStart, true);
    doc.removeEventListener('animationend', onEnd, true);
  }
  function onStart(e) {
    if (e.animationName !== 'cardEntrance') return;
    if (capTimer === null) capTimer = setTimeout(settle, CARD_ENTRANCE_SETTLE_CAP_MS);
    clearTimeout(settleTimer);
  }
  function onEnd(e) {
    if (e.animationName !== 'cardEntrance') return;
    clearTimeout(settleTimer);
    settleTimer = setTimeout(settle, CARD_ENTRANCE_SETTLE_AFTER_LAST_END_MS);
  }

  // Capture phase: animation events bubble, but a card handler that stops
  // propagation must not hide them from this watcher.
  doc.addEventListener('animationstart', onStart, true);
  doc.addEventListener('animationend', onEnd, true);
}

Object.assign(globalThis, { watchCardEntrance });

// Listen from the start (app.js is deferred, so this runs before
// DOMContentLoaded): server-rendered cards can begin their entrance early.
if (typeof document !== 'undefined' && document.documentElement && document.documentElement.classList) {
  watchCardEntrance(document);
}
