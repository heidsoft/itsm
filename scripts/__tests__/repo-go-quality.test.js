'use strict';

/**
 * QA-0363 — repo-level Go quality gate guard.
 *
 * The gate (scripts/static-gates/check-repo-go-quality.sh) exists because the
 * old CI check was `cd itsm-backend && gofumpt -l .`: a subtree scope that
 * left itsm-agent/ and scripts/*.go outside every Lint gate (three files
 * drifted into main unnoticed). This test proves the new gate discriminates:
 *
 *   1. zero discovered modules        -> non-zero exit (never vacuous pass)
 *   2. missing gofumpt (GOFUMPT_BIN)  -> non-zero exit (fail-closed)
 *   3. clean two-module fixture        -> exit 0            [needs Go]
 *   4. format error in the SECOND
 *      (non-backend) module           -> non-zero + file named [needs Go]
 *   5. format error in a loose .go
 *      file outside any module        -> non-zero + file named [needs Go]
 *   6. compile error in a module      -> non-zero exit      [needs Go]
 *
 * Cases 3-6 are only defined when a Go toolchain is present. That is not a
 * silent skip: backend-ci's Lint job (which has Go) runs this file as a
 * required step, so the discrimination proof always executes in CI. In
 * toolchain-less runners (docs-gate) cases 1-2 still assert fail-closed
 * behavior. Case 2 also covers "gofumpt disappeared" on any runner.
 *
 * It additionally locks the CI wiring: the Lint job must call the repo-level
 * script (not the old subtree check), and backend-ci's push paths must cover
 * itsm-agent/ and scripts/ so those trees cannot silently fall out again.
 */

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const test = require('node:test');

const root = path.resolve(__dirname, '..', '..');
const SCRIPT_REL = path.join('scripts', 'static-gates', 'check-repo-go-quality.sh');
const scriptSrc = path.join(root, SCRIPT_REL);
const backendCi = fs.readFileSync(path.join(root, '.github', 'workflows', 'backend-ci.yml'), 'utf8');

const CLEAN_MAIN = 'package main\n\nfunc main() {}\n';
const DIRTY_MAIN = 'package main\n\nvar x=1\n\nfunc main() { _ = x }\n';
const BROKEN_MAIN = 'package main\n\nfunc main( {\n';

function goMod(name) {
  return `module example.com/${name}\n\ngo 1.22\n`;
}

/** Build a fixture repo containing a byte-identical copy of the real gate. */
function makeFixture({ modules, looseFiles = {} } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'repo-go-gate-'));
  const scriptDst = path.join(dir, SCRIPT_REL);
  fs.mkdirSync(path.dirname(scriptDst), { recursive: true });
  fs.copyFileSync(scriptSrc, scriptDst);
  for (const [name, files] of Object.entries(modules || {})) {
    const modDir = path.join(dir, name);
    fs.mkdirSync(modDir, { recursive: true });
    fs.writeFileSync(path.join(modDir, 'go.mod'), goMod(name.replace(/[^a-z0-9]/gi, '')));
    for (const [rel, content] of Object.entries(files)) {
      const p = path.join(modDir, rel);
      fs.mkdirSync(path.dirname(p), { recursive: true });
      fs.writeFileSync(p, content);
    }
  }
  for (const [rel, content] of Object.entries(looseFiles)) {
    const p = path.join(dir, rel);
    fs.mkdirSync(path.dirname(p), { recursive: true });
    fs.writeFileSync(p, content);
  }
  return dir;
}

function runGate(fixture, args = [], env = {}) {
  const res = spawnSync('bash', [path.join(fixture, SCRIPT_REL), ...args], {
    cwd: fixture,
    encoding: 'utf8',
    env: { ...process.env, ...env },
    timeout: 300000,
  });
  return {
    status: res.status,
    out: `${res.stdout || ''}${res.stderr || ''}`,
  };
}

function hasGo() {
  const res = spawnSync('go', ['version'], { encoding: 'utf8' });
  return res.status === 0;
}

// ---------------------------------------------------------------------------
// Fail-closed cases (run on every runner, toolchain or not)
// ---------------------------------------------------------------------------

test('zero discovered modules fails instead of passing vacuously', () => {
  const fixture = makeFixture({ modules: {} }); // script only, no go.mod
  const { status, out } = runGate(fixture, ['--format-only']);
  assert.notEqual(status, 0, `gate must fail on empty discovery, got exit ${status}\n${out}`);
  assert.match(out, /no go\.mod discovered/);
});

test('missing gofumpt fails closed (GOFUMPT_BIN points nowhere)', () => {
  const fixture = makeFixture({ modules: { 'mod-a': { 'main.go': CLEAN_MAIN } } });
  const { status, out } = runGate(fixture, ['--format-only'], {
    GOFUMPT_BIN: path.join(fixture, 'no-such-gofumpt'),
  });
  assert.notEqual(status, 0, `gate must fail when gofumpt is unavailable, got exit ${status}\n${out}`);
  assert.match(out, /failing closed/);
});

// ---------------------------------------------------------------------------
// Discrimination cases (defined only where a Go toolchain exists; backend-ci
// Lint job always runs them — see file header)
// ---------------------------------------------------------------------------

if (hasGo()) {
  test('clean two-module fixture passes', () => {
    const fixture = makeFixture({
      modules: {
        'mod-a': { 'main.go': CLEAN_MAIN },
        'mod-b': { 'pkg/util.go': 'package util\n\nfunc Add(a, b int) int { return a + b }\n' },
      },
      looseFiles: { 'tools/helper.go': 'package main\n\nfunc main() {}\n' },
    });
    const { status, out } = runGate(fixture, ['--format-only']);
    assert.equal(status, 0, `clean fixture must pass, got exit ${status}\n${out}`);
    assert.match(out, /repo-go-gate: PASS/);
    // Explicit skips must be visible, never counted as PASS.
    assert.match(out, /SKIP\[explicit\]/);
  });

  test('format error in the second (non-backend) module fails the gate and names the file', () => {
    const fixture = makeFixture({
      modules: {
        'mod-a': { 'main.go': CLEAN_MAIN },
        'mod-b': { 'pkg/util.go': 'package util\n\nvar n=1\n' },
      },
    });
    const { status, out } = runGate(fixture, ['--format-only']);
    assert.notEqual(status, 0, `format drift in mod-b must fail the gate\n${out}`);
    assert.match(out, /mod-b[/\\]pkg[/\\]util\.go/, `output must name the drifting file\n${out}`);
    assert.match(out, /FAIL: format/);
  });

  test('format error in a loose .go file outside any module fails the gate', () => {
    const fixture = makeFixture({
      modules: { 'mod-a': { 'main.go': CLEAN_MAIN } },
      looseFiles: { 'tools/helper.go': 'package main\n\nvar y=2\n' },
    });
    const { status, out } = runGate(fixture, ['--format-only']);
    assert.notEqual(status, 0, `loose-file drift must fail the gate\n${out}`);
    assert.match(out, /tools[/\\]helper\.go/, `output must name the loose file\n${out}`);
  });

  test('compile error in a module propagates a non-zero exit (no pipeline masking)', () => {
    const fixture = makeFixture({
      modules: {
        'mod-a': { 'main.go': CLEAN_MAIN },
        'mod-b': { 'broken.go': BROKEN_MAIN },
      },
    });
    const { status, out } = runGate(fixture, []);
    assert.notEqual(status, 0, `build failure must propagate exit code\n${out}`);
    assert.match(out, /FAIL: build/);
  });
}

// ---------------------------------------------------------------------------
// CI wiring contracts
// ---------------------------------------------------------------------------

test('backend-ci Lint job runs the repo-level gate, not the old subtree check', () => {
  // The executable code (comments stripped) must call the repo gate with
  // --format-only, and must NOT contain the old `cd itsm-backend` gofumpt
  // subtree check that created the blind zone.
  const code = backendCi
    .split('\n')
    .filter((line) => !/^\s*#/.test(line))
    .join('\n');
  assert.match(
    code,
    /bash scripts\/static-gates\/check-repo-go-quality\.sh --format-only/,
    'Lint job must invoke the repo-level quality gate'
  );
  assert.doesNotMatch(
    code,
    /cd itsm-backend\n\s*test -z "\$\(gofumpt/,
    'old subtree-scoped gofumpt check must stay removed'
  );
  // The guard self-test must run where the toolchain exists.
  assert.match(code, /node --test scripts\/__tests__\/repo-go-quality\.test\.js/);
});

test('backend-ci push paths cover every tree that holds Go code', () => {
  // Without these entries a push touching only itsm-agent/ or scripts/*.go
  // triggers no backend-ci run at all — the exact false-green that let three
  // drifted files reach main (QA-0363).
  for (const p of ["- 'itsm-agent/**'", "- 'scripts/**'"]) {
    assert.ok(backendCi.includes(p), `backend-ci push paths must include ${p}`);
  }
});

test('the gate script itself keeps the fail-closed shell contract', () => {
  const src = fs.readFileSync(scriptSrc, 'utf8');
  assert.match(src, /set -euo pipefail/, 'gate must run under errexit+pipefail');
  // `|| true` is only tolerated on display-only diffs, never on a check.
  const checkLines = src
    .split('\n')
    .filter((l) => /gofumpt|go vet|go build|entgen|swag init/.test(l));
  for (const line of checkLines) {
    assert.ok(
      !/\|\|\s*true/.test(line),
      `check line must not mask failures with || true: ${line}`
    );
  }
});
