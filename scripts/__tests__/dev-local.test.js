'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { mkdtempSync, writeFileSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { spawnSync } = require('node:child_process');

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'itsm-local-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, 'docker'), `#!/bin/sh
case "$*" in
  *"up -d --wait postgres redis") exit 0 ;;
  *"run --rm --build --no-deps itsm-init") echo bootstrap; exit "$INIT_RESULT" ;;
  *"port postgres 5432") echo 127.0.0.1:15586 ;;
  *"port redis 6379") echo "$CACHE_ADDRESS" ;;
  *) exit 2 ;;
esac
`, { mode: 0o755 });
  writeFileSync(join(dir, 'go'), `#!/bin/sh
test "$ITSM_LOCAL_ONLY" = true || exit 3
echo "invoked $* $DB_HOST:$DB_PORT $DB_USER $REDIS_HOST:$REDIS_PORT $ITSM_AUTO_MIGRATE $ITSM_AUTO_SEED"
`, { mode: 0o755 });
  return (target, env = {}) => spawnSync('make', [target], {
    cwd: resolve(__dirname, '../..'), encoding: 'utf8',
    env: { ...process.env, PATH: dir + ':' + process.env.PATH, GO: 'go',
      INIT_RESULT: '0', CACHE_ADDRESS: '127.0.0.1:16586', ...env },
  });
}

test('local setup waits for bootstrap and propagates failure', t => {
  const run = fixture(t);
  const ok = run('dev-start-local');
  assert.equal(ok.status, 0, ok.stderr);
  assert.match(ok.stdout, /bootstrap/);
  assert.match(ok.stdout, /npm ci --legacy-peer-deps/);
  const failed = run('dev-start-local', { INIT_RESULT: '1' });
  assert.notEqual(failed.status, 0);
  assert.doesNotMatch(failed.stdout, /make dev-run-api/);
});

test('native API uses published development ports and refuses missing mappings', t => {
  const run = fixture(t);
  const ok = run('dev-run-api', { DB_PORT: '5432', REDIS_PORT: '6379' });
  assert.equal(ok.status, 0, ok.stderr);
  assert.match(ok.stdout, /invoked run \. 127\.0\.0\.1:15586 itsm_user 127\.0\.0\.1:16586 false false/);
  const failed = run('dev-run-api', { CACHE_ADDRESS: '' });
  assert.notEqual(failed.status, 0);
  assert.doesNotMatch(failed.stdout, /invoked/);
});
