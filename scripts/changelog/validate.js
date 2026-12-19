#!/usr/bin/env node
'use strict';

/**
 * CHANGELOG 治理门禁（Docs Gate C.9）。
 *
 * 用法：
 *   node scripts/changelog/validate.js [--base <ref>] [--head <ref>] [--root <dir>]
 *                                      [--skip-diff] [--skip-generated] [--json]
 *
 * 退出码：0 = 通过；1 = 违规；2 = 用法/内部错误。任何工具失败都 fail-closed。
 */

const lib = require('./lib');

function parseArgs(argv) {
  const opts = { base: '', head: 'HEAD', root: '', skipDiff: false, skipGenerated: false, json: false };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--base') { opts.base = argv[++i] || ''; }
    else if (arg.startsWith('--base=')) { opts.base = arg.slice('--base='.length); }
    else if (arg === '--head') { opts.head = argv[++i] || 'HEAD'; }
    else if (arg.startsWith('--head=')) { opts.head = arg.slice('--head='.length); }
    else if (arg === '--root') { opts.root = argv[++i] || ''; }
    else if (arg.startsWith('--root=')) { opts.root = arg.slice('--root='.length); }
    else if (arg === '--skip-diff') { opts.skipDiff = true; }
    else if (arg === '--skip-generated') { opts.skipGenerated = true; }
    else if (arg === '--json') { opts.json = true; }
    else if (arg === '--help' || arg === '-h') {
      console.log('用法: node scripts/changelog/validate.js [--base <ref>] [--head <ref>] [--root <dir>] [--skip-diff] [--skip-generated] [--json]');
      process.exit(0);
    } else {
      console.error(`FAIL: 未知参数 ${arg}`);
      process.exit(2);
    }
  }
  return opts;
}

function main() {
  const opts = parseArgs(process.argv.slice(2));
  const root = lib.resolveRoot(opts.root);
  let result;
  try {
    result = lib.validateRepo(root, {
      base: opts.base,
      head: opts.head,
      skipDiff: opts.skipDiff,
      skipGenerated: opts.skipGenerated,
    });
  } catch (err) {
    // 任何未捕获异常（含 Changie 无法执行）都必须让门禁失败
    console.error(`FAIL: CHANGELOG 治理检查异常（fail-closed）：${err && err.message ? err.message : err}`);
    process.exit(1);
  }

  if (opts.json) {
    console.log(JSON.stringify(result, null, 2));
  } else {
    console.log('########################################');
    console.log('# Gate C.9 — CHANGELOG 分片与历史保护');
    console.log('########################################');
    console.log(`root: ${root}`);
    if (opts.base) console.log(`base: ${opts.base}  head: ${opts.head}`);
    console.log(`分片: ${result.stats.fragments || 0}（未发布 ${result.stats.unreleasedFragments || 0} / 已归档 ${result.stats.archivedFragments || 0}）`);
    if (result.stats.changelogSha256) console.log(`CHANGELOG 生成校验: OK (sha256=${result.stats.changelogSha256.slice(0, 16)}…)`);
    if (result.warnings.length) {
      for (const w of result.warnings) console.log(`WARN: ${w}`);
    }
    if (result.errors.length) {
      console.error(`\nFAIL: 发现 ${result.errors.length} 项 CHANGELOG 治理违规：`);
      for (const e of result.errors) console.error(`  - ${e}`);
    } else {
      console.log('PASS: CHANGELOG 分片格式、必填字段、重复检测、生成确定性、归档完整性与历史保护检查通过。');
    }
  }
  process.exit(result.ok ? 0 : 1);
}

main();
