// Settings treats a tab label equal to the built-in default as "no custom
// label", so the JS defaults must match the server's defaultProviderTabLabel
// exactly: a stale JS default ('OpenCode' after the server moved to
// 'OpenCode Go') silently drops a user's label when it equals the old default.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

// vitest runs from internal/web/frontend (see package.json / app.sh).
const webDir = resolve(process.cwd(), '..');
const read = (rel) => readFileSync(resolve(webDir, rel), 'utf8');

function goDefaultLabels() {
  const src = read('dashboard_tabs.go');
  const start = src.indexOf('func defaultProviderTabLabel(');
  const body = src.slice(start, src.indexOf('\n}\n', start));
  return Object.fromEntries(
    [...body.matchAll(/case "([^"]+)":\s*\n\s*return "([^"]*)"/g)].map((m) => [m[1], m[2]]),
  );
}

// The entries of a top-level `const <name> = { key: 'Label', ... };` in legacy.js.
function jsObjectLiteral(name) {
  const src = read('frontend/legacy.js');
  const start = src.indexOf(`const ${name} = {`);
  if (start < 0) throw new Error(`no ${name} in legacy.js`);
  const body = src.slice(start, src.indexOf('\n};', start));
  return Object.fromEntries(
    [...body.matchAll(/^\s*'?([\w-]+)'?:\s*'([^']*)',?\s*$/gm)].map((m) => [m[1], m[2]]),
  );
}

describe('default provider tab labels', () => {
  const goLabels = goDefaultLabels();

  it('parses the server defaults', () => {
    expect(goLabels.opencode).toBe('OpenCode Go');
    expect(Object.keys(goLabels).length).toBeGreaterThan(15);
  });

  it('agree between the server and the dashboard for every provider', () => {
    expect(jsObjectLiteral('DEFAULT_PROVIDER_TAB_LABELS')).toEqual(goLabels);
  });

  it('title the All view OpenCode Go card with the product name', () => {
    expect(jsObjectLiteral('bothProviderNames').opencode).toBe(goLabels.opencode);
  });
});
