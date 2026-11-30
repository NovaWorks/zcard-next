const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

(async () => {
  const code = ts.transpileModule(
    fs.readFileSync(path.join(__dirname, '../src/auth-redirect.ts'), 'utf8'),
    { compilerOptions: { module: ts.ModuleKind.ES2022, target: ts.ScriptTarget.ES2022 } },
  ).outputText;
  const { authRedirect } = await import('data:text/javascript;base64,' + Buffer.from(code).toString('base64'));
  for (const value of ['/adaan', '/numbers-alpha', '/custom-channel?tab=history#orders', '/product/2']) {
    assert.equal(authRedirect(value), value, 'preserve channel and main shop return paths');
  }
  for (const value of [undefined, null, [], '/login', '/login/', '/register?redirect=/adaan', '/forgot-password',
    '/service-page/login?redirect=/adaan', 'https://example.com', '//example.com', '/\\example.com',
    '/path/..//example.com', '/%2e%2e//example.com', '/\n/example.com', '/\t/example.com']) {
    assert.equal(authRedirect(value), '/member', 'reject unsafe or looping redirect: ' + String(value));
  }
  console.log('Authentication return path checks passed');
})();
