'use strict';

/**
 * CHANGELOG 分片治理（V5.7）自测。
 *
 * 覆盖：并行 PR 真实 Git 合并无冲突、并发生成文件名不碰撞、重复/非法分片拒绝、
 * 普通 PR 直接改 CHANGELOG 拒绝、合法 Release PR 聚合分片、重复生成逐字节一致、
 * 归档分片不被二次消费、历史版本不可删除/改写、工具失败 fail-closed、
 * 发布说明归档回退、Changie 版本/校验和固定、迁移清单可追溯、不触碰业务代码。
 *
 * 需要 Changie v1.27.0：设置 CHANGIE_BIN 或先运行 scripts/changelog/install-changie.sh；
 * 未找到时相关用例显式 skip（不会伪装成通过）。
 */

const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');

const REPO_ROOT = path.resolve(__dirname, '..', '..');
const CHANGELOG_DIR = path.join(REPO_ROOT, 'scripts', 'changelog');
const lib = require('../changelog/lib');

function isPinnedChangie(bin) {
  const r = spawnSync(bin, ['--version'], { encoding: 'utf8' });
  return r.status === 0 && /v1\.27\.0/.test(`${r.stdout}${r.stderr}`);
}

function findChangie() {
  const candidates = [process.env.CHANGIE_BIN, path.join(REPO_ROOT, '.tools', 'changie', 'changie')];
  for (const bin of candidates) {
    if (bin && fs.existsSync(bin) && isPinnedChangie(bin)) return bin;
  }
  if (isPinnedChangie('changie')) return 'changie';
  return '';
}

const CHANGIE = findChangie();
const NEED_CHANGIE = CHANGIE ? false : '需要 Changie v1.27.0（设置 CHANGIE_BIN 或运行 bash scripts/changelog/install-changie.sh）';
if (CHANGIE) process.env.CHANGIE_BIN = CHANGIE;

function envWith(extra = {}) {
  return { ...process.env, ...(CHANGIE ? { CHANGIE_BIN: CHANGIE } : {}), ...extra };
}

function runNode(script, args, opts = {}) {
  return spawnSync(process.execPath, [path.join(CHANGELOG_DIR, script), ...args], {
    cwd: opts.cwd || REPO_ROOT,
    env: envWith(opts.env),
    encoding: 'utf8',
    maxBuffer: 64 * 1024 * 1024,
  });
}

function git(root, args) {
  return spawnSync('git', [
    '-C', root,
    '-c', 'user.name=Changelog Test',
    '-c', 'user.email=changelog-test@example.com',
    '-c', 'commit.gpgsign=false',
    ...args,
  ], { encoding: 'utf8' });
}

function gitOk(root, args) {
  const r = git(root, args);
  if (r.status !== 0) throw new Error(`git ${args.join(' ')} 失败：${r.stderr || r.stdout}`);
  return r.stdout.trim();
}

function commitAll(root, message) {
  gitOk(root, ['add', '-A']);
  gitOk(root, ['commit', '-q', '-m', message]);
  return gitOk(root, ['rev-parse', 'HEAD']);
}

function fragmentYamlText({
  id,
  kind = 'Fixed',
  body = '修复测试问题说明。',
  time = '2026-12-19T10:00:00+08:00',
  qa = 'QA-0001',
  pr = '#101',
  domain = 'ticket',
  breaking = 'false',
  upgrade = '',
}) {
  return [
    `kind: ${kind}`,
    `body: ${JSON.stringify(body)}`,
    `time: ${time}`,
    'custom:',
    `    Breaking: "${breaking}"`,
    `    Domain: ${domain}`,
    `    ID: ${id}`,
    `    PR: "${pr}"`,
    `    QA: ${qa}`,
    `    Upgrade: ${JSON.stringify(upgrade)}`,
    '',
  ].join('\n');
}

let fragmentSeq = 0;
function addFragment(root, overrides = {}) {
  fragmentSeq += 1;
  const id = overrides.id || `cl-20261219-${fragmentSeq.toString(16).padStart(8, '0')}`;
  const yaml = overrides.raw || fragmentYamlText({ ...overrides, id });
  const file = overrides.file || `${id}.yaml`;
  lib.writeFile(root, `.changes/unreleased/${file}`, yaml);
  return { id, file, yaml };
}

function versionSection(version, date, text) {
  return `## [${version}] - ${date}\n\n### 发布说明\n\n- ${text}\n`;
}

function makeFixture(t, opts = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'itsm-changelog-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  fs.copyFileSync(path.join(REPO_ROOT, '.changie.yaml'), path.join(root, '.changie.yaml'));
  lib.writeFile(root, '.changes/header.tpl.md', fs.readFileSync(path.join(REPO_ROOT, '.changes/header.tpl.md'), 'utf8'));
  lib.writeFile(root, '.changes/unreleased/.gitkeep', '');

  const rootVersions = opts.rootVersions || ['1.0.5', '1.0.4', '1.0.3', '1.0.2', '1.0.1'];
  for (const v of rootVersions) {
    const patch = Number(v.split('.')[2]);
    lib.writeFile(root, `.changes/${v}.md`, versionSection(v, `2026-01-${String(patch + 1).padStart(2, '0')}`, `版本 ${v} 的发布说明。`));
  }
  const archivedVersions = opts.archivedVersions || ['1.0.0'];
  for (const v of archivedVersions) {
    lib.writeFile(root, `docs/changelog/archive/${v}.md`, versionSection(v, '2026-01-01', `版本 ${v} 的历史说明。`));
  }
  lib.rebuildArchiveIndex(root);
  for (const f of opts.fragments || []) addFragment(root, f);
  lib.runChangie(root, ['merge']);

  gitOk(root, ['init', '-q', '-b', 'main']);
  gitOk(root, ['add', '-A']);
  gitOk(root, ['commit', '-q', '-m', 'base']);
  return { root, base: gitOk(root, ['rev-parse', 'HEAD']) };
}

function validate(root, base, extra = []) {
  const args = ['--root', root, '--head', 'HEAD', ...extra];
  if (base) args.push('--base', base);
  return runNode('validate.js', args);
}

function listUnreleased(root) {
  const dir = path.join(root, '.changes/unreleased');
  return fs.readdirSync(dir).filter((f) => f.endsWith('.yaml')).sort();
}

test('two independent PR branches add fragments and merge on real Git branches without conflict', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  const changelogBefore = fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8');

  gitOk(root, ['checkout', '-q', '-b', 'pr-a', base]);
  lib.writeFile(root, 'itsm-backend/handlers/ticket/fix_a.go', 'package ticket\n');
  addFragment(root, { body: '修复工单列表筛选在跨页时丢失条件的问题。', pr: '#201', domain: 'ticket' });
  commitAll(root, 'fix(ticket): pr a');
  const va = validate(root, base);
  assert.equal(va.status, 0, va.stdout + va.stderr);

  gitOk(root, ['checkout', '-q', '-b', 'pr-b', base]);
  lib.writeFile(root, 'itsm-backend/handlers/incident/fix_b.go', 'package incident\n');
  addFragment(root, { body: '修复事件升级通知重复发送的问题。', pr: '#202', domain: 'incident' });
  commitAll(root, 'fix(incident): pr b');
  const vb = validate(root, base);
  assert.equal(vb.status, 0, vb.stdout + vb.stderr);

  gitOk(root, ['checkout', '-q', 'pr-a']);
  const merge = git(root, ['merge', '--no-edit', '--no-ff', 'pr-b']);
  assert.equal(merge.status, 0, merge.stdout + merge.stderr);
  assert.doesNotMatch(`${merge.stdout}${merge.stderr}`, /CONFLICT/);
  assert.equal(fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8'), changelogBefore, '普通 PR 不应修改根 CHANGELOG.md');
  assert.equal(listUnreleased(root).length, 2);

  const after = validate(root, base);
  assert.equal(after.status, 0, after.stdout + after.stderr);
});

test('concurrent fragment creation produces unique IDs and no filename collision', { skip: NEED_CHANGIE }, async (t) => {
  const { root } = makeFixture(t);
  const count = 6;
  const runOnce = (i) => new Promise((resolve) => {
    const child = spawn(process.execPath, [
      path.join(CHANGELOG_DIR, 'new.js'),
      '--root', root,
      '--kind', 'Fixed',
      '--domain', 'ticket',
      '--body', `并发创建分片 ${i + 1} 的用户可见说明。`,
      '--qa', 'QA-0002',
      '--pr', '#301',
    ], { env: envWith(), encoding: 'utf8' });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d; });
    child.stderr.on('data', (d) => { stderr += d; });
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });

  const results = await Promise.all(Array.from({ length: count }, (_, i) => runOnce(i)));
  for (const r of results) assert.equal(r.code, 0, r.stderr);
  const files = listUnreleased(root);
  assert.equal(files.length, count);
  const ids = results.map((r) => r.stdout.trim());
  assert.equal(new Set(ids).size, count);
  for (const id of ids) assert.match(id, /^\.changes\/unreleased\/cl-\d{8}-[a-f0-9]{8}\.yaml$/);

  const frag = lib.validateAllFragments(root);
  assert.deepEqual(frag.errors, []);
  assert.equal(frag.unreleased.length, count);
});

test('explicit fragment ID collision is rejected by exclusive file creation', { skip: NEED_CHANGIE }, (t) => {
  const { root } = makeFixture(t);
  const baseArgs = ['--root', root, '--kind', 'Fixed', '--domain', 'ticket', '--id', 'cl-20261219-deadbeef'];
  const first = runNode('new.js', [...baseArgs, '--body', '显式 ID 独占创建测试。']);
  assert.equal(first.status, 0, first.stderr);
  const second = runNode('new.js', [...baseArgs, '--body', '另一条显式 ID 冲突测试。']);
  assert.notEqual(second.status, 0);
  assert.match(second.stderr, /已存在/);
  assert.equal(listUnreleased(root).length, 1);
});

test('duplicate fragment body and duplicate ID are rejected', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  addFragment(root, { body: '修复知识库搜索结果排序错乱的问题。' });
  addFragment(root, { body: '修复知识库搜索结果排序错乱的问题。' });
  let res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /重复分片正文/);

  // 同一 ID 出现两次
  const dir = path.join(root, '.changes/unreleased');
  for (const f of listUnreleased(root)) fs.unlinkSync(path.join(dir, f));
  const sameId = 'cl-20261219-cafebabe';
  lib.writeFile(root, `.changes/unreleased/${sameId}.yaml`, fragmentYamlText({ id: sameId, body: '第一条唯一正文说明。' }));
  lib.writeFile(root, '.changes/unreleased/cl-20261219-cafebabf.yaml', fragmentYamlText({ id: sameId, body: '第二条唯一正文说明。' }));
  res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /重复分片 ID/);
});

test('invalid fragment YAML and missing required fields are rejected fail-closed', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  const cases = [
    {
      name: 'tab-indent',
      id: 'cl-20261219-aaaaaaaa',
      raw: 'kind: Fixed\n\tbody: bad\n',
      expect: /制表符/,
    },
    {
      name: 'unknown-top-key',
      id: 'cl-20261219-bbbbbbbb',
      raw: `${fragmentYamlText({ id: 'cl-20261219-bbbbbbbb' })}extra: 1\n`,
      expect: /不支持的顶层字段/,
    },
    {
      name: 'missing-custom-fields',
      id: 'cl-20261219-cccccccc',
      raw: 'kind: Fixed\nbody: "缺少必填字段的测试说明"\ntime: 2026-12-19T10:00:00+08:00\ncustom:\n    Domain: ticket\n',
      expect: /缺少必填字段/,
    },
    {
      name: 'bad-time',
      id: 'cl-20261219-dddddddd',
      raw: fragmentYamlText({ id: 'cl-20261219-dddddddd', time: '2026-12-19 10:00' }),
      expect: /time/,
    },
    {
      name: 'breaking-without-upgrade',
      id: 'cl-20261219-eeeeeeee',
      raw: fragmentYamlText({ id: 'cl-20261219-eeeeeeee', kind: 'Removed', body: '移除旧版审批接口且未写升级说明。', breaking: 'true', upgrade: '' }),
      expect: /Upgrade 必填/,
    },
    {
      name: 'filename-mismatch',
      id: 'cl-20261219-ffffffff',
      file: 'wrong-name.yaml',
      raw: fragmentYamlText({ id: 'cl-20261219-ffffffff', body: '文件名与 ID 不一致的测试说明。' }),
      expect: /文件名必须与 custom.ID 一致/,
    },
    {
      name: 'secret-content',
      id: 'cl-20261219-11111111',
      raw: fragmentYamlText({ id: 'cl-20261219-11111111', body: '修复连接配置 password=supersecret123 泄漏的问题。' }),
      expect: /疑似凭据/,
    },
  ];

  for (const c of cases) {
    const dir = path.join(root, '.changes/unreleased');
    for (const f of listUnreleased(root)) fs.unlinkSync(path.join(dir, f));
    addFragment(root, { id: c.id, file: c.file, raw: c.raw });
    const res = validate(root, base);
    assert.equal(res.status, 1, `${c.name} 应当被拒绝`);
    assert.match(res.stderr, c.expect, `${c.name} 的错误信息不符合预期：${res.stderr}`);
  }
});

test('normal PR editing root CHANGELOG.md directly is rejected', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  gitOk(root, ['checkout', '-q', '-b', 'pr-direct', base]);
  const p = path.join(root, 'CHANGELOG.md');
  const text = fs.readFileSync(p, 'utf8').replace('## [Unreleased]\n', '## [Unreleased]\n\n- 手工往 Unreleased 写了一条变更。\n');
  fs.writeFileSync(p, text);
  commitAll(root, 'docs: direct changelog edit');
  const res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /CHANGELOG\.md 与 Changie 生成结果不一致/);
  assert.match(res.stderr, /不得直接修改 CHANGELOG\.md/);
});

test('user-visible code change without fragment is rejected; test/docs-only PRs are exempt', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  gitOk(root, ['checkout', '-q', '-b', 'pr-code-no-frag', base]);
  lib.writeFile(root, 'itsm-backend/handlers/ticket/fix.go', 'package ticket\n');
  commitAll(root, 'fix without fragment');
  const missing = validate(root, base);
  assert.equal(missing.status, 1);
  assert.match(missing.stderr, /未新增\/更新任何变更分片/);

  addFragment(root, { body: '修复工单处理页保存后状态未刷新的问题。', pr: '#203' });
  commitAll(root, 'add fragment');
  const fixed = validate(root, base);
  assert.equal(fixed.status, 0, fixed.stdout + fixed.stderr);

  gitOk(root, ['checkout', '-q', '-b', 'pr-exempt', base]);
  lib.writeFile(root, 'itsm-backend/handlers/ticket/fix_test.go', 'package ticket\n');
  lib.writeFile(root, 'docs/notes/internal.md', '# notes\n');
  lib.writeFile(root, 'scripts/internal-tool.sh', '#!/usr/bin/env bash\n');
  commitAll(root, 'tests and docs only');
  const exempt = validate(root, base);
  assert.equal(exempt.status, 0, exempt.stdout + exempt.stderr);
});

test('release PR aggregates fragments into a version section and archives consumed fragments', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  const fragA = addFragment(root, { kind: 'Added', domain: 'cmdb', body: '新增配置项影响分析导出功能。', pr: '#401' });
  const fragB = addFragment(root, { kind: 'Security', domain: 'security', body: '修复会话令牌未及时失效的安全问题。', pr: '#402' });
  commitAll(root, 'add fragments');
  const gen = runNode('generate.js', ['--root', root, '--version', '1.0.6', '--date', '2026-12-19', '--json']);
  assert.equal(gen.status, 0, gen.stderr);
  const summary = JSON.parse(gen.stdout);
  assert.equal(summary.version, '1.0.6');
  assert.equal(summary.consumedFragments.length, 2);
  assert.deepEqual(summary.archivedVersions, ['1.0.1']);
  assert.equal(listUnreleased(root).length, 0);
  assert.ok(fs.existsSync(path.join(root, '.changes/archive/1.0.6', `${fragA.id}.yaml`)));
  assert.ok(fs.existsSync(path.join(root, '.changes/archive/1.0.6', `${fragB.id}.yaml`)));

  const changelog = fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8');
  assert.match(changelog, /^## \[1\.0\.6\] - 2026-12-19$/m);
  assert.match(changelog, /### 安全/);
  assert.match(changelog, /### 新增/);
  assert.match(changelog, /新增配置项影响分析导出功能。/);
  assert.doesNotMatch(changelog, /^## \[1\.0\.1\]/m);
  assert.ok(fs.existsSync(path.join(root, 'docs/changelog/archive/1.0.1.md')));
  const index = JSON.parse(fs.readFileSync(path.join(root, 'docs/changelog/archive/index.json'), 'utf8'));
  assert.deepEqual(index.versions.map((v) => v.version).sort(), ['1.0.0', '1.0.1']);

  commitAll(root, 'chore(release): 1.0.6');
  const res = validate(root, base);
  assert.equal(res.status, 0, res.stdout + res.stderr);
});

test('repeated generation is byte-identical across copies, timezones and locales', { skip: NEED_CHANGIE }, (t) => {
  const a = makeFixture(t);
  const b = makeFixture(t);
  const c = makeFixture(t);
  for (const fx of [a, b, c]) {
    addFragment(fx.root, { id: 'cl-20261219-00000001', kind: 'Fixed', body: '修复审批流超时后无法重新提交的问题。', time: '2026-12-19T09:00:00+08:00', pr: '#501' });
    addFragment(fx.root, { id: 'cl-20261219-00000002', kind: 'Added', body: '新增工单批量导出入口。', time: '2026-12-19T09:05:00+08:00', pr: '#502' });
    commitAll(fx.root, 'add fragments');
  }

  const g1 = runNode('generate.js', ['--root', a.root, '--version', '1.0.6', '--date', '2026-12-19'], { env: { TZ: 'UTC', LC_ALL: 'C', LANG: 'C' } });
  assert.equal(g1.status, 0, g1.stderr);
  const g2 = runNode('generate.js', ['--root', b.root, '--version', '1.0.6', '--date', '2026-12-19'], { env: { TZ: 'Asia/Shanghai', LC_ALL: 'en_US.UTF-8', LANG: 'en_US.UTF-8' } });
  assert.equal(g2.status, 0, g2.stderr);

  const snapshot = (root) => {
    const out = {};
    const targets = ['CHANGELOG.md', '.changes/1.0.6.md', '.changes/archive', 'docs/changelog/archive'];
    const walk = (rel) => {
      const full = path.join(root, rel);
      const stat = fs.statSync(full);
      if (stat.isDirectory()) {
        for (const name of fs.readdirSync(full).sort()) walk(path.join(rel, name));
        return;
      }
      out[rel] = crypto.createHash('sha256').update(fs.readFileSync(full)).digest('hex');
    };
    for (const rel of targets) walk(rel);
    return out;
  };
  const s1 = snapshot(a.root);
  const s2 = snapshot(b.root);
  assert.deepEqual(s1, s2);
  assert.ok(Object.keys(s1).length >= 8, `快照文件数量不足：${Object.keys(s1).join(', ')}`);

  const d1 = runNode('generate.js', ['--root', c.root, '--version', '1.0.6', '--date', '2026-12-19', '--dry-run']);
  const d2 = runNode('generate.js', ['--root', c.root, '--version', '1.0.6', '--date', '2026-12-19', '--dry-run']);
  assert.equal(d1.status, 0, d1.stderr);
  assert.equal(d2.status, 0, d2.stderr);
  assert.equal(d1.stdout, d2.stdout, 'dry-run 两次输出必须一致');
  assert.equal(d1.stdout, fs.readFileSync(path.join(a.root, '.changes/1.0.6.md'), 'utf8'), 'dry-run 输出必须与正式生成版本段一致');
  assert.equal(listUnreleased(c.root).length, 2, 'dry-run 不得消费分片');
});

test('archived fragments are never re-consumed by the next release', { skip: NEED_CHANGIE }, (t) => {
  const { root } = makeFixture(t);
  const oldBody = '修复归档后不应再次发布的旧变更。';
  addFragment(root, { body: oldBody, pr: '#601' });
  commitAll(root, 'frag 1');
  let gen = runNode('generate.js', ['--root', root, '--version', '1.0.6', '--date', '2026-12-19']);
  assert.equal(gen.status, 0, gen.stderr);

  addFragment(root, { body: '新增下一版本才应出现的功能说明。', kind: 'Added', pr: '#602' });
  commitAll(root, 'frag 2');
  gen = runNode('generate.js', ['--root', root, '--version', '1.0.7', '--date', '2026-12-20']);
  assert.equal(gen.status, 0, gen.stderr);

  const v17 = fs.readFileSync(path.join(root, '.changes/1.0.7.md'), 'utf8');
  assert.match(v17, /新增下一版本才应出现的功能说明。/);
  assert.doesNotMatch(v17, /修复归档后不应再次发布的旧变更。/);
  assert.match(fs.readFileSync(path.join(root, '.changes/1.0.6.md'), 'utf8'), /修复归档后不应再次发布的旧变更。/);
  assert.ok(fs.existsSync(path.join(root, '.changes/archive/1.0.6')));
  assert.ok(fs.existsSync(path.join(root, '.changes/archive/1.0.7')));

  // 已归档分片正文不得被复制回未发布目录再次发布
  addFragment(root, { body: oldBody, pr: '#603' });
  let res = validate(root, '');
  assert.equal(res.status, 1);
  assert.match(res.stderr, /已归档分片/);
  for (const f of listUnreleased(root)) fs.unlinkSync(path.join(root, '.changes/unreleased', f));

  // 已归档分片 ID 也不得复用
  const archivedIds = fs.readdirSync(path.join(root, '.changes/archive/1.0.6'));
  assert.ok(archivedIds.length >= 1);
  const reused = archivedIds[0].replace(/\.yaml$/, '');
  lib.writeFile(root, `.changes/unreleased/${reused}.yaml`, fragmentYamlText({ id: reused, body: '复用已归档分片 ID 的测试说明。' }));
  res = validate(root, '');
  assert.equal(res.status, 1);
  assert.match(res.stderr, /重复分片 ID/);
  for (const f of listUnreleased(root)) fs.unlinkSync(path.join(root, '.changes/unreleased', f));

  res = validate(root, '');
  assert.equal(res.status, 0, res.stdout + res.stderr);
});

test('history records cannot be deleted or modified; archive tampering is detected', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  const archivePath = path.join(root, 'docs/changelog/archive/1.0.0.md');
  const original = fs.readFileSync(archivePath, 'utf8');

  fs.writeFileSync(archivePath, original.replace('版本 1.0.0 的历史说明。', '被改写的版本 1.0.0 历史说明。'));
  commitAll(root, 'tamper archive');
  let res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /历史版本 1\.0\.0 内容被修改/);
  assert.match(res.stderr, /SHA-256 与 index\.json 不一致/);

  fs.writeFileSync(archivePath, original);
  fs.unlinkSync(archivePath);
  commitAll(root, 'delete archive');
  res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /历史版本 1\.0\.0 被删除|归档索引指向不存在的文件/);

  // 根 CHANGELOG 中删除一个保留版本也必须被拦截
  fs.writeFileSync(archivePath, original);
  const clPath = path.join(root, 'CHANGELOG.md');
  const cl = fs.readFileSync(clPath, 'utf8');
  const idx = cl.indexOf('## [1.0.5]');
  assert.ok(idx > 0);
  fs.writeFileSync(clPath, cl.slice(0, idx));
  commitAll(root, 'delete root version');
  res = validate(root, base);
  assert.equal(res.status, 1);
  assert.match(res.stderr, /历史版本 1\.0\.5 被删除|CHANGELOG\.md 与 Changie 生成结果不一致/);
});

test('tool failures fail closed and are never reported as passing', { skip: NEED_CHANGIE }, (t) => {
  const { root, base } = makeFixture(t);
  const missingBin = path.join(root, 'no-such-changie');
  const bad = runNode('validate.js', ['--root', root, '--base', base, '--head', 'HEAD'], { env: { CHANGIE_BIN: missingBin } });
  assert.equal(bad.status, 1, bad.stdout + bad.stderr);
  assert.match(bad.stderr, /FAIL/);

  const badRef = validate(root, 'no-such-ref');
  assert.equal(badRef.status, 1);
  assert.match(badRef.stderr, /fail-closed/);

  // 门禁入口脚本（真实仓库 + 不可用 Changie）同样必须失败
  const gate = spawnSync('bash', [path.join(REPO_ROOT, 'scripts/docs-gate/check-changelog-governance.sh')], {
    cwd: REPO_ROOT,
    env: envWith({ CHANGIE_BIN: missingBin, CHANGELOG_BASE_REF: '', CHANGELOG_HEAD_REF: 'HEAD' }),
    encoding: 'utf8',
  });
  assert.notEqual(gate.status, 0, '门禁在 Changie 不可用时不得通过');
  assert.match(gate.stdout + gate.stderr, /FAIL/);
});

test('release-notes.sh falls back to docs/changelog/archive for older tags', { skip: NEED_CHANGIE }, (t) => {
  const { root } = makeFixture(t);
  const ok = spawnSync('bash', [path.join(REPO_ROOT, 'scripts/release-notes.sh'), 'v1.0.0'], { cwd: root, encoding: 'utf8' });
  assert.equal(ok.status, 0, ok.stderr);
  assert.equal(ok.stdout, '- 版本 1.0.0 的历史说明。\n');
  const missing = spawnSync('bash', [path.join(REPO_ROOT, 'scripts/release-notes.sh'), 'v9.9.9'], { cwd: root, encoding: 'utf8' });
  assert.equal(missing.status, 1);
});

test('Changie version and checksums are pinned for macOS and Linux; installer fails closed', (t) => {
  assert.equal(fs.readFileSync(path.join(CHANGELOG_DIR, 'changie-version.txt'), 'utf8').trim(), 'v1.27.0');
  const checksums = fs.readFileSync(path.join(CHANGELOG_DIR, 'changie-checksums.txt'), 'utf8');
  for (const asset of [
    'changie_1.27.0_darwin_amd64.tar.gz',
    'changie_1.27.0_darwin_arm64.tar.gz',
    'changie_1.27.0_linux_amd64.tar.gz',
    'changie_1.27.0_linux_arm64.tar.gz',
  ]) {
    const line = checksums.split('\n').find((l) => l.trim().endsWith(asset));
    assert.ok(line, `缺少 ${asset} 的校验和`);
    assert.match(line, /^[a-f0-9]{64}\s+/);
  }

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'itsm-changie-install-'));
  t.after(() => fs.rmSync(tmp, { recursive: true, force: true }));
  fs.mkdirSync(path.join(tmp, 'scripts', 'changelog'), { recursive: true });
  fs.copyFileSync(path.join(CHANGELOG_DIR, 'install-changie.sh'), path.join(tmp, 'scripts', 'changelog', 'install-changie.sh'));
  const res = spawnSync('bash', [path.join(tmp, 'scripts', 'changelog', 'install-changie.sh')], { encoding: 'utf8' });
  assert.equal(res.status, 1);
  assert.match(res.stderr, /FAIL/);
});

test('repository migration preserves every historical version and converts unreleased entries to fragments', { skip: NEED_CHANGIE }, () => {
  const manifestPath = path.join(REPO_ROOT, 'docs/changelog/migration-manifest.json');
  assert.ok(fs.existsSync(manifestPath), '缺少迁移清单 docs/changelog/migration-manifest.json');
  const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
  assert.equal(manifest.sourceVersionCount, 30);
  assert.equal(manifest.retainedInRoot.length, 5);
  assert.equal(manifest.archived.length, 25);
  assert.equal(manifest.unreleasedEntries, 9);
  assert.equal(manifest.unreleasedFragments.length, 8);
  assert.equal(manifest.legacyArchived.length, 1);

  // 迁移前的基线提交仍在本地对象库时，核对清单记录的源 CHANGELOG 哈希
  const hasBase = spawnSync('git', ['-C', REPO_ROOT, 'cat-file', '-e', `${manifest.baseSha}^{commit}`]).status === 0;
  if (hasBase) {
    const src = spawnSync('git', ['-C', REPO_ROOT, 'show', `${manifest.baseSha}:CHANGELOG.md`], { encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 });
    assert.equal(src.status, 0, src.stderr);
    assert.equal(lib.sha256(src.stdout), manifest.sourceChangelog.sha256, '迁移清单的源 CHANGELOG 哈希与基线不一致');
  }

  const res = runNode('validate.js', ['--root', REPO_ROOT, '--skip-diff']);
  assert.equal(res.status, 0, res.stdout + res.stderr);

  const origin = spawnSync('git', ['-C', REPO_ROOT, 'rev-parse', '--verify', '--quiet', 'origin/main'], { encoding: 'utf8' });
  if (origin.status === 0 && origin.stdout.trim()) {
    const withBase = runNode('validate.js', ['--root', REPO_ROOT, '--base', origin.stdout.trim(), '--head', 'HEAD']);
    assert.equal(withBase.status, 0, withBase.stdout + withBase.stderr);
  }
});

test('migration slice does not modify business code', (t) => {
  // 迁移切片 = 迁移基线(manifest.baseSha) → 迁移分支末端，与「当前分支」无关。
  // 反例（#331 实测，2026-12-19）：旧实现 diff origin/main...HEAD，把任何
  // 「同时触发本 suite 的业务 PR」当成迁移切片 → 误伤正常业务分支；且 shallow
  // checkout 下 origin/main 缺失时静默 return → 守卫在 CI 恒空过（假绿）。
  const manifestPath = path.join(REPO_ROOT, 'docs', 'changelog', 'migration-manifest.json');
  const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
  const base = manifest.baseSha;
  const g = (...args) => spawnSync('git', ['-C', REPO_ROOT, ...args], { encoding: 'utf8' });

  // 端点①：加入迁移清单的提交（迁移本体 af22bb7a9）
  const addSha = (g('log', '--diff-filter=A', '--format=%H', '--', 'docs/changelog/migration-manifest.json').stdout || '')
    .trim().split('\n').map((s) => s.trim()).filter(Boolean).pop() || '';
  // 端点②（覆盖迁移 PR 内清单之后的修复提交）：#338 merge 的分支侧最后一个非 merge 提交
  const mergeSha = (g('log', '--format=%H', '--merges', '--grep=Merge pull request #338', '--max-count=1').stdout || '').trim();
  let endpoint = addSha;
  if (mergeSha) {
    const tip = (g('rev-list', '--no-merges', '--max-count=1', `${mergeSha}^2`).stdout || '').trim();
    if (tip) endpoint = tip;
  }

  for (const [label, sha] of [['base', base], ['endpoint', endpoint]]) {
    const ok = sha && g('cat-file', '-e', `${sha}^{commit}`).status === 0;
    if (!ok) {
      // 显式 skip 而非静默通过：shallow 缺历史必须可见（假绿哨兵）
      t.skip(`迁移切片校验需要完整 git 历史（${label}=${sha || 'missing'} 不在对象库）`);
      return;
    }
  }

  const diff = g('diff', '--name-only', base, endpoint);
  assert.equal(diff.status, 0, diff.stderr);
  const files = diff.stdout.split('\n').map((s) => s.trim()).filter(Boolean);
  const offenders = files.filter((f) =>
    /^(itsm-backend|itsm-frontend)\//.test(f) && !/_test\.go$|\.(test|spec)\.[cm]?[jt]sx?$/.test(f));
  assert.deepEqual(offenders, [], `CHANGELOG 迁移切片不应改动业务代码：${offenders.join(', ')}`);
});

test('release workflow uses least privilege, main-only dispatch, explicit release dispatch and idempotent tag retry', () => {
  const wf = fs.readFileSync(path.join(REPO_ROOT, '.github/workflows/changelog-release.yml'), 'utf8');
  // 顶层不授予权限，权限按 job 最小化
  assert.match(wf, /^permissions: \{\}$/m);
  assert.match(wf, /prepare:[\s\S]*?permissions:\n\s+contents: write\n\s+pull-requests: write\n(?:\s+#[^\n]*\n)*\s+actions: write/);
  assert.match(wf, /publish:[\s\S]*?environment: release\n\s+permissions:\n\s+contents: write\n\s+actions: write/);
  // GITHUB_TOKEN 创建的 Release PR 不触发 pull_request 工作流：必须显式 dispatch 必需检查
  assert.match(wf, /gh workflow run backend-ci\.yml --repo "\$\{GITHUB_REPOSITORY\}" --ref "\$\{BRANCH\}"/);
  assert.match(wf, /gh workflow run frontend-ci\.yml --repo "\$\{GITHUB_REPOSITORY\}" --ref "\$\{BRANCH\}"/);
  // workflow_dispatch 可从任意 ref 运行该 ref 的工作流文件：两个 job 必须限定 main
  const mainGuards = wf.match(/if: github\.ref == 'refs\/heads\/main' && inputs\.mode == '(prepare|publish)'/g) || [];
  assert.equal(mainGuards.length, 2, 'prepare/publish 都必须限制从 main 触发');
  // 固定并发组串行执行（避免不同版本并发创建多个 Release PR / 并发打 tag）
  assert.match(wf, /group: changelog-release-prepare/);
  assert.match(wf, /group: changelog-release-publish/);
  // GITHUB_TOKEN 推送 tag 不触发 push 事件工作流：必须显式 dispatch release.yml
  assert.match(wf, /gh workflow run release\.yml --repo "\$\{GITHUB_REPOSITORY\}" --ref main -f "tag=v\$\{VERSION\}"/);
  // 重复发布保护 + 幂等重试 + Release PR 合并后 main 前进策略
  assert.match(wf, /拒绝重复发布/);
  assert.match(wf, /幂等重试/);
  assert.match(wf, /Release PR 合并后 main 又改动了发布相关文件/);
  // 发布流程不创建/修改 Release，只打 tag 并触发 release.yml（Release 由 release.yml 创建）
  assert.doesNotMatch(wf, /action-gh-release/);
  // release.yml 必须保留 workflow_dispatch + tag 输入，显式 dispatch 才能工作
  const release = fs.readFileSync(path.join(REPO_ROOT, '.github/workflows/release.yml'), 'utf8');
  assert.match(release, /workflow_dispatch:\n\s+inputs:\n\s+tag:/);
});
