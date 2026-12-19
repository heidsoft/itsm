#!/usr/bin/env node
'use strict';

/**
 * 创建一个并发安全的 CHANGELOG 变更分片（原生 Changie 分片格式）。
 *
 * 用法：
 *   node scripts/changelog/new.js --kind Fixed --body "用户可理解的变更描述" --domain ticket \
 *     [--qa QA-0361] [--pr "#335"] [--breaking] [--upgrade "升级说明"] [--id cl-...] [--time ISO8601]
 *
 * 并发唯一性：
 *   - ID 默认 = cl-<UTC 日期 YYYYMMDD>-<8 位随机十六进制>；
 *   - 通过 O_EXCL 独占创建占位文件，天然避免多个 Agent 同时生成时互相覆盖；
 *   - 文件名由 .changie.yaml 的 fragmentFileFormat={{.Custom.ID}} 固定为 <ID>.yaml。
 */

const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const lib = require('./lib');

function parseArgs(argv) {
  const opts = {
    kind: '', body: '', domain: '', qa: 'N/A', pr: 'TBD', breaking: false, upgrade: '',
    id: '', time: '', root: '', json: false,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    const next = () => argv[++i] || '';
    if (arg === '--kind') opts.kind = next();
    else if (arg.startsWith('--kind=')) opts.kind = arg.slice(7);
    else if (arg === '--body') opts.body = next();
    else if (arg.startsWith('--body=')) opts.body = arg.slice(7);
    else if (arg === '--domain') opts.domain = next();
    else if (arg.startsWith('--domain=')) opts.domain = arg.slice(9);
    else if (arg === '--qa') opts.qa = next();
    else if (arg.startsWith('--qa=')) opts.qa = arg.slice(5);
    else if (arg === '--pr') opts.pr = next();
    else if (arg.startsWith('--pr=')) opts.pr = arg.slice(5);
    else if (arg === '--upgrade') opts.upgrade = next();
    else if (arg.startsWith('--upgrade=')) opts.upgrade = arg.slice(10);
    else if (arg === '--breaking') opts.breaking = true;
    else if (arg === '--breaking=true') opts.breaking = true;
    else if (arg === '--breaking=false') opts.breaking = false;
    else if (arg === '--id') opts.id = next();
    else if (arg.startsWith('--id=')) opts.id = arg.slice(5);
    else if (arg === '--time') opts.time = next();
    else if (arg.startsWith('--time=')) opts.time = arg.slice(7);
    else if (arg === '--root') opts.root = next();
    else if (arg.startsWith('--root=')) opts.root = arg.slice(7);
    else if (arg === '--json') opts.json = true;
    else if (arg === '--help' || arg === '-h') {
      console.log('用法: node scripts/changelog/new.js --kind <Kind> --body "<描述>" --domain <domain> [--qa QA-xxxx] [--pr "#123"] [--breaking] [--upgrade "<说明>"] [--id cl-...] [--time ISO8601]');
      process.exit(0);
    } else {
      throw new lib.ChangelogError(`未知参数 ${arg}`);
    }
  }
  return opts;
}

function randomId() {
  const day = new Date().toISOString().slice(0, 10).replace(/-/g, '');
  return `cl-${day}-${crypto.randomBytes(4).toString('hex')}`;
}

function idExistsInArchive(root, id) {
  const archiveRoot = path.join(root, '.changes', 'archive');
  if (!fs.existsSync(archiveRoot)) return false;
  const target = `${id}.yaml`;
  const stack = [archiveRoot];
  while (stack.length) {
    const dir = stack.pop();
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) stack.push(full);
      else if (entry.name === target) return true;
    }
  }
  return false;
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
  const unreleasedDir = path.join(root, '.changes', 'unreleased');
  let reservedPath = null;
  try {
    if (!fs.existsSync(path.join(root, '.changie.yaml'))) throw new lib.ChangelogError('缺少 .changie.yaml');
    if (!fs.existsSync(unreleasedDir)) throw new lib.ChangelogError('缺少 .changes/unreleased 目录');
    if (!opts.kind) throw new lib.ChangelogError('缺少 --kind');
    if (!opts.body) throw new lib.ChangelogError('缺少 --body');
    if (!opts.domain) throw new lib.ChangelogError('缺少 --domain');
    if (!lib.KINDS.includes(opts.kind)) throw new lib.ChangelogError(`--kind 必须是 ${lib.KINDS.join('/')} 之一`);
    if (!lib.DOMAINS.includes(opts.domain)) throw new lib.ChangelogError(`--domain 必须是 ${lib.DOMAINS.join('/')} 之一`);
    if (!lib.QA_RE.test(opts.qa)) throw new lib.ChangelogError('--qa 必须匹配 QA-xxxx 或 N/A');
    if (!lib.PR_RE.test(opts.pr)) throw new lib.ChangelogError('--pr 必须匹配 #123 / commit:<sha> / TBD / N/A');
    if (opts.breaking && !String(opts.upgrade || '').trim()) throw new lib.ChangelogError('--breaking 时 --upgrade 必填');
    if (opts.time && !lib.TIME_RE.test(opts.time)) throw new lib.ChangelogError('--time 必须是带时区的 ISO-8601 时间');

    let id = opts.id;
    if (id) {
      if (!lib.FRAGMENT_ID_RE.test(id)) throw new lib.ChangelogError('--id 必须匹配 cl-YYYYMMDD-xxxxxxxx');
      const candidate = path.join(unreleasedDir, `${id}.yaml`);
      try {
        const fd = fs.openSync(candidate, 'wx');
        fs.closeSync(fd);
        reservedPath = candidate;
      } catch (err) {
        if (err.code === 'EEXIST') throw new lib.ChangelogError(`分片 ${id}.yaml 已存在`);
        throw err;
      }
    } else {
      for (let attempt = 0; attempt < 32; attempt += 1) {
        const candidateId = randomId();
        if (idExistsInArchive(root, candidateId)) continue;
        const candidate = path.join(unreleasedDir, `${candidateId}.yaml`);
        try {
          const fd = fs.openSync(candidate, 'wx');
          fs.closeSync(fd);
          reservedPath = candidate;
          id = candidateId;
          break;
        } catch (err) {
          if (err.code !== 'EEXIST') throw err;
        }
      }
      if (!reservedPath) throw new lib.ChangelogError('无法生成唯一分片 ID（重试 32 次仍碰撞）');
    }

    const breaking = opts.breaking ? 'true' : 'false';
    lib.runChangie(root, [
      'new', '--interactive=false',
      `--kind=${opts.kind}`,
      `--body=${opts.body}`,
      `--custom=ID=${id}`,
      `--custom=QA=${opts.qa}`,
      `--custom=PR=${opts.pr}`,
      `--custom=Domain=${opts.domain}`,
      `--custom=Breaking=${breaking}`,
      `--custom=Upgrade=${opts.upgrade}`,
    ]);

    if (!fs.existsSync(reservedPath)) {
      throw new lib.ChangelogError(`Changie 未生成预期分片 ${reservedPath}`);
    }
    if (opts.time) {
      const text = fs.readFileSync(reservedPath, 'utf8');
      if (!/^time: .*$/m.test(text)) throw new lib.ChangelogError('分片缺少 time 字段，无法覆盖时间');
      fs.writeFileSync(reservedPath, text.replace(/^time: .*$/m, `time: ${opts.time}`), 'utf8');
    }

    const rel = path.relative(root, reservedPath).split(path.sep).join('/');
    const parsed = lib.parseFragmentYaml(fs.readFileSync(reservedPath, 'utf8'), rel);
    const errors = lib.validateFragmentObject(parsed, path.basename(reservedPath));
    if (errors.length) {
      throw new lib.ChangelogError(errors.join('; '));
    }
    if (opts.json) console.log(JSON.stringify({ id, file: rel }, null, 2));
    else console.log(rel);
  } catch (err) {
    if (reservedPath && fs.existsSync(reservedPath)) {
      try {
        const text = fs.readFileSync(reservedPath, 'utf8');
        if (text.trim() === '') fs.unlinkSync(reservedPath);
      } catch { /* best effort cleanup */ }
    }
    console.error(`FAIL: ${err.message}`);
    process.exit(1);
  }
}

main();
