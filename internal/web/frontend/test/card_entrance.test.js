// Quota cards fade in when the page first shows them, and only then: the
// dashboard rebuilds card markup on every refresh and account switch, and
// replaying the entrance each time is the flicker this guards against.
// card-entrance.js marks <html> .cards-settled once the first cards are in, and
// style.css turns the entrance off under that class.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

await import('../card-entrance.js');

const { watchCardEntrance } = globalThis;

function animationEvent(type, animationName, target = document.body) {
  const event = new Event(type, { bubbles: true });
  Object.defineProperty(event, 'animationName', { value: animationName });
  target.dispatchEvent(event);
}

beforeEach(() => {
  vi.useFakeTimers();
  document.documentElement.classList.remove('cards-settled');
});

afterEach(() => {
  vi.useRealTimers();
  document.documentElement.classList.remove('cards-settled');
});

// A separate document per test, so the watcher the module starts on import
// (already settled by the first test) cannot interfere.
function freshDoc() {
  const doc = document.implementation.createHTMLDocument('cards');
  watchCardEntrance(doc);
  return doc;
}

describe('card entrance', () => {
  it('starts watching on import', () => {
    animationEvent('animationstart', 'cardEntrance');
    animationEvent('animationend', 'cardEntrance');
    vi.advanceTimersByTime(1000);

    expect(document.documentElement.classList.contains('cards-settled')).toBe(true);
  });

  it('lets the whole first staggered batch finish before settling', () => {
    const doc = freshDoc();
    const settled = () => doc.documentElement.classList.contains('cards-settled');

    // Three cards 60ms apart, 400ms each.
    animationEvent('animationstart', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(60);
    animationEvent('animationstart', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(60);
    animationEvent('animationstart', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(280);
    animationEvent('animationend', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(60);
    animationEvent('animationend', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(60);
    expect(settled()).toBe(false);
    animationEvent('animationend', 'cardEntrance', doc.body);
    expect(settled()).toBe(false);

    vi.advanceTimersByTime(200);
    expect(settled()).toBe(true);
  });

  it('ignores other animations', () => {
    const doc = freshDoc();

    animationEvent('animationstart', 'spin', doc.body);
    animationEvent('animationend', 'spin', doc.body);
    vi.advanceTimersByTime(5000);

    expect(doc.documentElement.classList.contains('cards-settled')).toBe(false);
  });

  it('settles by the cap when a card is replaced before it finishes', () => {
    const doc = freshDoc();

    animationEvent('animationstart', 'cardEntrance', doc.body);
    vi.advanceTimersByTime(2000);

    expect(doc.documentElement.classList.contains('cards-settled')).toBe(true);
  });
});
