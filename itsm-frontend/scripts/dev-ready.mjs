// Run inside the Next.js dev container so a different stack on the host
// cannot satisfy the check. Exercise the same proxy path as the browser.
const origin = 'http://127.0.0.1:' + (process.env.PORT || '3000');
const signal = AbortSignal.timeout(45000);
let path = '/login';

try {
  for (path of ['/login', '/api/v1/readyz']) {
    const response = await fetch(origin + path, { redirect: 'manual', signal });
    if (response.status !== 200) throw new Error('HTTP ' + response.status);
    if (path === '/login') {
      if (!response.headers.get('content-type')?.startsWith('text/html') ||
          !(await response.text()).trim()) throw new Error('expected login HTML');
    } else {
      const result = await response.json().catch(() => null);
      if (result?.ready !== true) throw new Error('initialization not ready');
    }
  }
  process.stdout.write('OK /login + /api/v1/readyz\n');
} catch (error) {
  process.stderr.write(path + ' ' + error.message + '\n');
  process.exitCode = 1;
}
