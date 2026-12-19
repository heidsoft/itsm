#!/usr/bin/env node
'use strict';

/**
 * V5.7 一次性 CHANGELOG 迁移脚本（可追溯、可复现）。
 *
 * 做什么：
 *   1. 读取基线 CHANGELOG.md，按版本段拆分；
 *   2. 最近 5 个正式版本写入 .changes/<version>.md（由 Changie merge 生成根 CHANGELOG）；
 *   3. 更早版本原样写入 docs/changelog/archive/<version>.md，并生成索引；
 *   4. 当前 [Unreleased] 的 8 条真实未发布记录转换为独立 Changie 分片；
 *      第 9 条（r105 发版流程）已随 v1.6.74 tag 交付、属遗留条目，原样归档为历史文件而不重复发布；
 *   5. 写入 docs/changelog/migration-manifest.json（逐版本/逐条目 SHA-256 证据）。
 *
 * 用法：
 *   node scripts/changelog/migrate.js [--base origin/main] [--force]
 *
 * 约束：不修改任何正式版本内容，不删除历史记录，不改写 Git 历史或 tag。
 */

const fs = require('node:fs');
const path = require('node:path');
const lib = require('./lib');

const MIGRATION_DATE = '2026-12-19';

const UNRELEASED_META = [
  {
    match: '修复知识搜索命中后页面仍报错',
    commit: '8f6f90c11',
    kind: 'Fixed',
    domain: 'ai',
    breaking: 'true',
    upgrade: '自定义客户端改用 objectType/searchType；历史事件检索需 incident:read，详见 UPGRADE.md。',
  },
  {
    match: 'AI 助手续写前验证会话归属',
    commit: '6d6eb37e6',
    kind: 'Fixed',
    domain: 'ai',
    breaking: 'false',
    upgrade: '',
  },
  {
    match: 'CMDB 云资源核对新增退役复核清单',
    commit: 'aa2ba732f',
    kind: 'Added',
    domain: 'cmdb',
    breaking: 'false',
    upgrade: '',
  },
  {
    match: '修复规则预测在短窗口和无经办人时产生无穷值',
    commit: 'b92a46279',
    kind: 'Fixed',
    domain: 'reporting',
    breaking: 'false',
    upgrade: '预测文件注明置信度未经校准，详见 UPGRADE.md。',
  },
  {
    match: '工单分析和趋势预测导出在发送 CSV 或 Excel 前写入文件摘要审计',
    commit: 'f03819414',
    kind: 'Fixed',
    domain: 'reporting',
    breaking: 'false',
    upgrade: '',
  },
  {
    match: 'CMDB 数据认证支持按租户、配置项类型和重要性周期派单',
    commit: '3f1b3ae75',
    kind: 'Added',
    domain: 'cmdb',
    breaking: 'false',
    upgrade: '自定义客户端应省略空筛选；非法状态值返回 HTTP 400，详见 UPGRADE.md。',
  },
  {
    match: 'CMDB 配置项类型页按读取、写入、删除权限显示操作',
    commit: '21be2eda4',
    kind: 'Fixed',
    domain: 'cmdb',
    breaking: 'false',
    upgrade: '',
  },
  {
    match: '手动启动 BPMN 流程时使用当前登录用户作为发起人',
    commit: 'b79330eae',
    kind: 'Fixed',
    domain: 'workflow',
    breaking: 'true',
    upgrade: '自定义调用方不得再改写流程发起人，详见 UPGRADE.md。',
  },
  {
    match: '发版流程不完整 / main 分支双红阻塞所有在途 PR',
    legacyFile: 'docs/changelog/archive/legacy-unreleased-r105.md',
    reason: '该条目描述的发版流程修复已包含在 v1.6.74 tag 提交中（tag 内仍位于 Unreleased，未进入 1.6.74 发布说明）；保留原文以追溯，不再作为新分片重复发布。',
  },
];

const RELEASE_GAPS = [
  ['v1.0.1', '2026-06-19'], ['v1.0.2', '2026-06-19'], ['v1.1.0', '2026-08-19'],
  ['v1.2.0', '2026-08-19'], ['v1.3.0', '2026-07-30'], ['v1.3.1', '2026-06-19'],
  ['v1.4.0', '2026-06-27'], ['v1.4.1', '2026-08-19'], ['v1.4.2', '2026-08-19'],
  ['v1.4.3', '2026-08-19'], ['v1.5.1', '2026-07-31'], ['v1.6.1', '2026-08-19'],
  ['v1.6.12', '2026-10-04'], ['v1.6.2', '2026-08-02'], ['v1.6.57', '2026-11-12'],
  ['v1.6.58', '2026-11-17'], ['v1.6.59', '2026-11-20'],
].map(([tag, publishedAt]) => ({
  tag,
  publishedAt,
  reason: 'GitHub Release 存在但 CHANGELOG.md 无对应版本段；未编造内容，见 releaseUrl',
  releaseUrl: `https://github.com/heidsoft/itsm/releases/tag/${tag}`,
}));

function parseArgs(argv) {
  const opts = { base: 'origin/main', force: false, root: '' };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--base') opts.base = argv[++i] || 'origin/main';
    else if (arg.startsWith('--base=')) opts.base = arg.slice('--base='.length);
    else if (arg === '--force') opts.force = true;
    else if (arg === '--root') opts.root = argv[++i] || '';
    else if (arg.startsWith('--root=')) opts.root = arg.slice('--root='.length);
    else throw new lib.ChangelogError(`未知参数 ${arg}`);
  }
  return opts;
}

function yamlQuote(value) {
  return JSON.stringify(String(value));
}

function writeFragmentDirect(root, file, fragment) {
  const c = fragment.custom;
  const body = String(fragment.body);
  const lines = [
    `kind: ${fragment.kind}`,
    'body: |-',
    ...body.split('\n').map((l) => `    ${l}`),
    `time: ${fragment.time}`,
    'custom:',
    `    Breaking: ${yamlQuote(c.Breaking)}`,
    `    Domain: ${yamlQuote(c.Domain)}`,
    `    ID: ${yamlQuote(c.ID)}`,
    `    PR: ${yamlQuote(c.PR)}`,
    `    QA: ${yamlQuote(c.QA)}`,
    `    Upgrade: ${yamlQuote(c.Upgrade)}`,
    '',
  ];
  lib.writeFile(root, `.changes/unreleased/${file}`, lines.join('\n'));
}

function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    console.error(`FAIL: ${err.message}`);
    process.exit(2);
  }
  const root = lib.resolveRoot(opts.root);
  try {
    const existing = [...lib.versionFiles(root).keys(), ...lib.archiveFiles(root).keys()];
    if (existing.length && !opts.force) {
      throw new lib.ChangelogError('仓库已有迁移后的版本文件/归档；如需重跑迁移请先清理或显式加 --force（会覆盖 .changes 与归档）');
    }
    if (opts.force) {
      const changesDir = path.join(root, '.changes');
      if (!fs.existsSync(path.join(changesDir, 'header.tpl.md'))) {
        throw new lib.ChangelogError('--force 需要保留 .changes/header.tpl.md；请先恢复模板');
      }
      for (const name of fs.readdirSync(changesDir)) {
        if (name === 'header.tpl.md') continue;
        fs.rmSync(path.join(changesDir, name), { recursive: true, force: true });
      }
      fs.rmSync(path.join(root, 'docs/changelog/archive'), { recursive: true, force: true });
    }

    const baseSha = lib.runGit(root, ['rev-parse', opts.base]).stdout.trim();
    const sourceText = lib.runGit(root, ['show', `${opts.base}:CHANGELOG.md`]).stdout;
    const sourceSha = lib.sha256(sourceText);
    const parsed = lib.splitChangelog(sourceText);
    if (!parsed.formal.length) throw new lib.ChangelogError('源 CHANGELOG 没有解析到任何正式版本');

    const formalSorted = [...parsed.formal].sort((a, b) => lib.compareSemver(b.version, a.version));
    const retained = formalSorted.slice(0, lib.ROOT_RETENTION);
    const archived = formalSorted.slice(lib.ROOT_RETENTION);

    const retainedManifest = [];
    for (const s of retained) {
      lib.parseVersionSection(s.content, `source ${s.version}`);
      lib.writeFile(root, `.changes/${s.version}.md`, s.content);
      retainedManifest.push({ version: s.version, date: s.date, sha256: lib.sha256(s.content) });
    }
    const archivedManifest = [];
    for (const s of archived) {
      lib.parseVersionSection(s.content, `source ${s.version}`);
      lib.writeFile(root, `docs/changelog/archive/${s.version}.md`, s.content);
      archivedManifest.push({ version: s.version, date: s.date, sha256: lib.sha256(s.content), file: `${s.version}.md` });
    }

    fs.mkdirSync(path.join(root, '.changes', 'unreleased'), { recursive: true });
    const gitkeep = path.join(root, '.changes', 'unreleased', '.gitkeep');
    if (!fs.existsSync(gitkeep)) fs.writeFileSync(gitkeep, '', 'utf8');

    const entries = lib.splitUnreleasedEntries(parsed.unreleased ? parsed.unreleased.body : '');
    if (entries.length !== 9) {
      throw new lib.ChangelogError(`预期 [Unreleased] 有 9 条记录，实际解析到 ${entries.length} 条；请人工核对后更新迁移映射`);
    }

    const fragmentManifest = [];
    const legacyManifest = [];
    const usedMeta = new Set();
    for (const entry of entries) {
      const meta = UNRELEASED_META.find((m) => entry.includes(m.match));
      if (!meta) throw new lib.ChangelogError(`未映射的 Unreleased 条目：${entry.slice(0, 80)}`);
      if (usedMeta.has(meta.match)) throw new lib.ChangelogError(`Unreleased 条目映射重复：${meta.match}`);
      usedMeta.add(meta.match);
      const sourceEntrySha = lib.sha256(entry);

      if (meta.legacyFile) {
        const content = [
          '# 历史 Unreleased 遗留条目（V4.0 r105）',
          '',
          '> Status: historical',
          `> 迁移日期：${MIGRATION_DATE}`,
          `> 来源：CHANGELOG.md [Unreleased]（基线 ${baseSha.slice(0, 10)}，源条目 SHA-256：${sourceEntrySha}）`,
          `> 原因：${meta.reason}`,
          '',
          entry,
          '',
        ].join('\n');
        lib.writeFile(root, meta.legacyFile, content);
        legacyManifest.push({
          file: meta.legacyFile,
          sha256: lib.sha256(content),
          sourceEntrySha256: sourceEntrySha,
          reason: meta.reason,
        });
        continue;
      }

      const id = `cl-${MIGRATION_DATE.replace(/-/g, '')}-${meta.commit.slice(0, 8)}`;
      const file = `${id}.yaml`;
      if (lib.exists(root, `.changes/unreleased/${file}`)) throw new lib.ChangelogError(`分片 ${file} 已存在`);
      const time = lib.runGit(root, ['show', '-s', '--format=%cI', meta.commit]).stdout.trim();
      if (!lib.TIME_RE.test(time)) throw new lib.ChangelogError(`提交 ${meta.commit} 的时间格式异常：${time}`);
      const body = entry.startsWith('- ') ? entry.slice(2) : entry;
      const fragment = {
        kind: meta.kind,
        body,
        time,
        custom: {
          ID: id,
          QA: 'N/A',
          PR: `commit:${meta.commit}`,
          Domain: meta.domain,
          Breaking: meta.breaking,
          Upgrade: meta.upgrade,
        },
      };
      const errors = lib.validateFragmentObject(fragment, file);
      if (errors.length) throw new lib.ChangelogError(`迁移分片校验失败：${errors.join('; ')}`);
      writeFragmentDirect(root, file, fragment);
      fragmentManifest.push({
        id,
        file,
        sourceEntrySha256: sourceEntrySha,
        bodySha256: lib.sha256(body),
        commit: meta.commit,
      });
    }

    lib.rebuildArchiveIndex(root);
    lib.runChangie(root, ['merge']);

    // 验证迁移完整性：所有源正式版本段、Unreleased 条目均可追溯
    const sourceHashes = new Map();
    for (const s of parsed.formal) sourceHashes.set(s.version, lib.sha256(s.content));
    const migrated = new Map();
    for (const [v, c] of lib.versionFiles(root)) migrated.set(v, lib.sha256(c));
    for (const [v, c] of lib.archiveFiles(root)) migrated.set(v, lib.sha256(c));
    for (const [v, h] of sourceHashes) {
      if (migrated.get(v) !== h) throw new lib.ChangelogError(`迁移完整性校验失败：版本 ${v} 哈希不一致`);
    }
    const fragmentBodies = new Set(fragmentManifest.map((f) => f.bodySha256));
    const legacyHashes = new Set(legacyManifest.map((l) => l.sourceEntrySha256));
    for (const entry of entries) {
      const h = lib.sha256(entry);
      const body = entry.startsWith('- ') ? entry.slice(2) : entry;
      if (!fragmentBodies.has(lib.sha256(body)) && !legacyHashes.has(h)) {
        throw new lib.ChangelogError(`迁移完整性校验失败：Unreleased 条目未保留（${entry.slice(0, 60)}）`);
      }
    }

    const manifest = {
      schemaVersion: 1,
      migratedAt: MIGRATION_DATE,
      baseRef: opts.base,
      baseSha,
      sourceChangelog: {
        path: 'CHANGELOG.md',
        sha256: sourceSha,
        lines: sourceText.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length,
        bytes: Buffer.byteLength(sourceText, 'utf8'),
      },
      sourceVersionCount: parsed.formal.length,
      retainedInRoot: retainedManifest,
      archived: archivedManifest,
      unreleasedEntries: entries.length,
      unreleasedFragments: fragmentManifest,
      legacyArchived: legacyManifest,
      releaseGaps: RELEASE_GAPS,
    };
    lib.writeFile(root, 'docs/changelog/migration-manifest.json', `${JSON.stringify(manifest, null, 2)}\n`);

    const validation = lib.validateRepo(root, { skipDiff: true });
    if (!validation.ok) throw new lib.ChangelogError(`迁移后校验失败：\n${validation.errors.join('\n')}`);

    console.log(`Migrated ${parsed.formal.length} versions (retained ${retained.length}, archived ${archived.length})`);
    console.log(`Converted ${fragmentManifest.length} Unreleased entries to fragments; archived ${legacyManifest.length} legacy entry`);
    console.log(`Source CHANGELOG sha256: ${sourceSha}`);
  } catch (err) {
    console.error(`FAIL: ${err.message}`);
    process.exit(1);
  }
}

main();
