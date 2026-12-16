'use strict';

const assert = require('node:assert/strict');
const { execFile } = require('node:child_process');
const { createServer } = require('node:http');
const { resolve } = require('node:path');
const test = require('node:test');
const { promisify } = require('node:util');

const run = promisify(execFile);
const probe = resolve(__dirname, '../../itsm-frontend/scripts/dev-ready.mjs');

test('dev startup checks the login page and readiness via the same origin', async t => {
  let loginStatus = 200;
  let apiStatus = 200;
  let body = '{"ready":true}';
  const server = createServer((req, res) => {
    if (req.url === '/login') {
      res.writeHead(loginStatus, { 'Content-Type': 'text/html' }).end('<html>Login</html>');
    } else if (req.url === '/api/v1/readyz') {
      res.writeHead(apiStatus, { 'Content-Type': 'application/json' }).end(body);
    } else {
      res.writeHead(404).end();
    }
  });
  await new Promise(done => server.listen(0, '127.0.0.1', done));
  t.after(() => server.close());
  const check = () => run(process.execPath, [probe], {
    env: { ...process.env, PORT: String(server.address().port) },
  });
  await check();
  loginStatus = 500;
  await assert.rejects(check(), /login.*500/);
  loginStatus = 200;
  apiStatus = 503;
  await assert.rejects(check(), /readyz.*503/);
  apiStatus = 200;
  for (body of ['{"ready":false}', '{"ready":"true"}', 'invalid']) {
    await assert.rejects(check(), /readyz/);
  }
});

test('dev-clean refuses missing or negative confirmation with a POSIX shell', async t => {
  const { mkdtempSync, writeFileSync, rmSync, existsSync } = require('node:fs');
  const { tmpdir } = require('node:os');
  const { spawnSync } = require('node:child_process');
  const dir = mkdtempSync(resolve(tmpdir(), 'itsm-dev-clean-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(resolve(dir, 'docker'), '#!/bin/sh\ntouch invoked\n', { mode: 0o755 });
  const makefile = resolve(__dirname, '../../Makefile');
  for (const input of ['', 'n\n', 'yes\n', 'y\n']) {
    const result = spawnSync('make', ['-f', makefile, 'dev-clean', 'SHELL=/bin/sh'], {
      cwd: dir, input, env: { ...process.env, PATH: dir + ':' + process.env.PATH },
    });
    assert.equal(result.status === 0, input === 'y\n');
    assert.equal(existsSync(resolve(dir, 'invoked')), input === 'y\n');
  }
});
