#!/usr/bin/env node
'use strict';

/**
 * 生成候选发布版本：消费未发布分片 → 生成 .changes/<version>.md → 归档已消费分片
 * → 根目录仅保留最近 5 个正式版本 → 重新生成 CHANGELOG.md。
 *
 * 用法：
 *   node scripts/changelog/generate.js --version 1.6.75 [--date 2026-12-19] [--dry-run] [--json]
 *
 * 确定性：
 *   - 版本日期由 --date 指定（默认 UTC 当日），不依赖本机时区；
 *   - 连续执行相同输入得到逐字节一致的 CHANGELOG.md 与版本文件；
 *   - 归档分片位于 .changes/archive/<version>/，不会再次进入下一版本。
 */

const fs = require('node:fs');
const path = require('node:path');
const lib = require('./lib');

function parseArgs(argv) {
  const opts = { version: '', date: '', dryRun: false, root: '', json: false };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--version') opts.version = argv[++i] || '';
    else if (arg.startsWith('--version=')) opts.version = arg.slice('--version='.length);
    else if (arg === '--date') opts.date = argv[++i] || '';
    else if (arg.startsWith('--date=')) opts.date = arg.slice('--date='.length);
    else if (arg === '--dry-run') opts.dryRun = true;
    else if (arg === '--root') opts.root = argv[++i] || '';
    else if (arg.startsWith('--root=')) opts.root = arg.slice('--root='.length);
    else if (arg === '--json') opts.json = true;
    else if (arg === '--help' || arg === '-h') {
      console.log('用法: node scripts/changelog/generate.js --version <x.y.z> [--date YYYY-MM-DD] [--dry-run] [--json]');
      process.exit(0);
    } else {
      throw new lib.ChangelogError(`未知参数 ${arg}`);
    }
  }
  return opts;
}

function validDate(date) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date)) return false;
  const parsed = new Date(`${date}T00:00:00Z`);
  return !Number.isNaN(parsed.getTime()) && parsed.toISOString().slice(0, 10) === date;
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
    const version = String(opts.version || '').replace(/^v/, '');
    if (!lib.parseSemver(version)) throw new lib.ChangelogError('--version 必须是 x.y.z 形式的语义化版本');
    const date = opts.date || new Date().toISOString().slice(0, 10);
    if (!validDate(date)) throw new lib.ChangelogError('--date 必须是合法的 YYYY-MM-DD');

    const frag = lib.validateAllFragments(root);
    if (frag.errors.length) throw new lib.ChangelogError(`分片校验失败：\n${frag.errors.join('\n')}`);
    if (frag.unreleased.length === 0) throw new lib.ChangelogError('没有可发布的未发布分片（.changes/unreleased/*.yaml）');

    const allVersions = [...lib.versionFiles(root).keys(), ...lib.archiveFiles(root).keys()];
    const latest = allVersions.sort((a, b) => lib.compareSemver(a, b)).pop();
    if (latest && lib.compareSemver(version, latest) <= 0) {
      throw new lib.ChangelogError(`版本 ${version} 必须大于当前最新版本 ${latest}`);
    }
    if (lib.exists(root, `.changes/${version}.md`) || lib.exists(root, `docs/changelog/archive/${version}.md`)) {
      throw new lib.ChangelogError(`版本 ${version} 已存在，拒绝重复生成`);
    }

    if (opts.dryRun) {
      const out = lib.runChangie(root, ['batch', version, '--dry-run']).stdout;
      const lines = out.replace(/\r\n/g, '\n').split('\n');
      if (!/^## \[/.test(lines[0])) throw new lib.ChangelogError('Changie batch --dry-run 输出缺少版本标题');
      lines[0] = `## [${version}] - ${date}`;
      process.stdout.write(lines.join('\n'));
      return;
    }

    const consumed = frag.unreleased.map((f) => ({ id: f.fragment.custom.ID, file: f.fileName }));
    lib.runChangie(root, ['batch', version, '--move-dir', `archive/${version}`]);

    const versionRel = `.changes/${version}.md`;
    if (!lib.exists(root, versionRel)) throw new lib.ChangelogError(`Changie batch 未生成 ${versionRel}`);
    const raw = lib.readFile(root, versionRel).replace(/\r\n/g, '\n');
    const lines = raw.split('\n');
    if (!/^## \[/.test(lines[0])) throw new lib.ChangelogError(`${versionRel} 缺少版本标题`);
    lines[0] = `## [${version}] - ${date}`;
    const normalized = lib.normalizeSection(lines.join('\n'));
    lib.parseVersionSection(normalized, versionRel);
    lib.writeFile(root, versionRel, normalized);

    const archivedVersions = lib.enforceRetention(root);
    lib.rebuildArchiveIndex(root);
    lib.runChangie(root, ['merge']);

    const after = lib.validateAllFragments(root);
    if (after.errors.length) throw new lib.ChangelogError(`发布后分片校验失败：\n${after.errors.join('\n')}`);
    if (after.unreleased.length !== 0) throw new lib.ChangelogError('已消费分片仍留在 .changes/unreleased/，拒绝继续');
    for (const c of consumed) {
      if (!lib.exists(root, `.changes/archive/${version}/${c.file}`)) {
        throw new lib.ChangelogError(`已消费分片 ${c.file} 未归档到 .changes/archive/${version}/`);
      }
    }

    const validation = lib.validateRepo(root, { skipDiff: true });
    if (!validation.ok) throw new lib.ChangelogError(`生成后仓库校验失败：\n${validation.errors.join('\n')}`);

    const changelogSha = lib.sha256(lib.readFile(root, 'CHANGELOG.md'));
    const summary = {
      version,
      date,
      consumedFragments: consumed,
      archivedVersions,
      changelogSha256: changelogSha,
      versionFile: versionRel,
      archiveDir: `.changes/archive/${version}/`,
    };
    if (opts.json) console.log(JSON.stringify(summary, null, 2));
    else {
      console.log(`Generated ${version} (${date})`);
      console.log(`  consumed fragments: ${consumed.length}`);
      console.log(`  archived versions: ${archivedVersions.join(', ') || '(none)'}`);
      console.log(`  version file: ${versionRel}`);
      console.log(`  changelog sha256: ${changelogSha}`);
    }
  } catch (err) {
    console.error(`FAIL: ${err.message}`);
    process.exit(1);
  }
}

main();
