'use strict';

/**
 * CloudMesh ITSM CHANGELOG 分片治理共享库。
 *
 * 设计原则：
 *  - 变更日志的聚合/合并由固定版本 Changie 负责（不重复实现平台）；
 *  - 本库只做仓库约定层的严格校验、确定性检查、归档索引与 Git 差异判定；
 *  - 所有解析/工具失败一律 fail-closed（抛 ChangelogError 或返回非零退出码）。
 */

const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const { spawnSync } = require('node:child_process');

const CHANGIE_VERSION = 'v1.27.0';
const ROOT_RETENTION = 5;

const FRAGMENT_ID_RE = /^cl-\d{8}-[a-f0-9]{8}$/;
const QA_RE = /^(?:QA-\d{4}|N\/A)$/;
const PR_RE = /^(?:#?\d+(?:,\s*#?\d+)*|TBD|N\/A|commit:[0-9a-f]{7,40})$/;
const TIME_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const VERSION_HEADER_RE = /^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})\s*$/;
const ANY_SECTION_RE = /^## \[([^\]]+)\](?: - (\d{4}-\d{2}-\d{2}))?\s*$/;

const KINDS = ['Security', 'Added', 'Changed', 'Fixed', 'Deprecated', 'Removed', 'Docs', 'Internal'];
const DOMAINS = [
  'ticket', 'incident', 'problem', 'change', 'cmdb', 'knowledge', 'service_catalog',
  'workflow', 'ai', 'reporting', 'platform', 'security', 'connector', 'frontend', 'docs', 'other',
];
const REQUIRED_CUSTOM_KEYS = ['ID', 'QA', 'PR', 'Domain', 'Breaking', 'Upgrade'];
const TOP_LEVEL_KEYS = ['kind', 'body', 'time', 'custom'];

const SECRET_PATTERNS = [
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/,
  /\b(?:password|passwd|pwd|secret|api[_-]?key|access[_-]?key|auth[_-]?token)\s*[:=]\s*["']?[^\s"']{4,}/i,
  /\b(?:ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16})\b/,
  /(?:密码|口令|密钥|令牌)\s*[:=：]\s*[^\s，。;；]{4,}/,
];

const USER_VISIBLE_PREFIXES = [
  'itsm-backend/handlers/',
  'itsm-backend/internal/',
  'itsm-backend/service/',
  'itsm-backend/connector/',
  'itsm-backend/router/',
  'itsm-backend/dto/',
  'itsm-backend/migrations/',
  'itsm-backend/ent/schema/',
  'itsm-backend/main.go',
  'itsm-frontend/src/',
  'itsm-frontend/public/',
  'deploy/',
  'itsm-agent/',
  'itsm-cli/',
  'itsm-ai-service/',
  'itsm-learning/',
  'docker-compose.yml',
  'docker-compose.dev.yml',
  'docker-compose.prod.yml',
  'docker-compose.demo.yml',
  'docker-compose.e2e.yml',
  'docker-compose.fresh-gate.yml',
];

class ChangelogError extends Error {
  constructor(message) {
    super(message);
    this.name = 'ChangelogError';
  }
}

function sha256(input) {
  return crypto.createHash('sha256').update(input).digest('hex');
}

function resolveRoot(explicit) {
  if (explicit) return path.resolve(explicit);
  if (process.env.CHANGELOG_ROOT) return path.resolve(process.env.CHANGELOG_ROOT);
  return path.resolve(__dirname, '..', '..');
}

function readFile(root, rel) {
  return fs.readFileSync(path.join(root, rel), 'utf8');
}

function exists(root, rel) {
  return fs.existsSync(path.join(root, rel));
}

function writeFile(root, rel, content) {
  const full = path.join(root, rel);
  fs.mkdirSync(path.dirname(full), { recursive: true });
  fs.writeFileSync(full, content, 'utf8');
}

function parseSemver(v) {
  const m = /^(\d+)\.(\d+)\.(\d+)$/.exec(String(v));
  if (!m) return null;
  return [Number(m[1]), Number(m[2]), Number(m[3])];
}

function compareSemver(a, b) {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return String(a).localeCompare(String(b));
  for (let i = 0; i < 3; i += 1) {
    if (pa[i] !== pb[i]) return pa[i] - pb[i];
  }
  return 0;
}

function changieBinary(root) {
  if (process.env.CHANGIE_BIN) return process.env.CHANGIE_BIN;
  const local = path.join(root, '.tools', 'changie', 'changie');
  if (fs.existsSync(local)) return local;
  return 'changie';
}

function runChangie(root, args, options = {}) {
  const bin = changieBinary(root);
  const res = spawnSync(bin, args, {
    cwd: root,
    encoding: 'utf8',
    env: { ...process.env, CHANGIE_LEGACY_PROMPTS: 'off' },
    maxBuffer: 128 * 1024 * 1024,
  });
  if (res.error) {
    throw new ChangelogError(`无法执行 Changie（${bin}）：${res.error.message}。请先运行 bash scripts/changelog/install-changie.sh 并设置 CHANGIE_BIN。`);
  }
  if (res.status !== 0) {
    const detail = String(res.stderr || res.stdout || '').trim().slice(0, 1200);
    const message = `Changie 执行失败（${bin} ${args.join(' ')}，exit=${res.status}）：${detail}`;
    if (options.allowFailure) return { ok: false, status: res.status, stdout: res.stdout || '', stderr: res.stderr || '', message };
    throw new ChangelogError(message);
  }
  return { ok: true, status: 0, stdout: res.stdout || '', stderr: res.stderr || '', message: '' };
}

function runGit(root, args, options = {}) {
  const res = spawnSync('git', ['-C', root, ...args], {
    encoding: 'utf8',
    maxBuffer: 64 * 1024 * 1024,
  });
  if (res.error) {
    throw new ChangelogError(`无法执行 git：${res.error.message}`);
  }
  if (res.status !== 0) {
    const detail = String(res.stderr || res.stdout || '').trim().slice(0, 800);
    if (options.allowFailure) return { ok: false, status: res.status, stdout: res.stdout || '', stderr: res.stderr || '', detail };
    throw new ChangelogError(`git 执行失败（git ${args.join(' ')}，exit=${res.status}）：${detail}`);
  }
  return { ok: true, status: 0, stdout: res.stdout || '', stderr: res.stderr || '' };
}

// ---------------------------------------------------------------------------
// 严格 YAML 子集解析（只接受 Changie 生成的分片结构）
// ---------------------------------------------------------------------------

function parseScalar(raw, context) {
  const s = raw.trim();
  if (s === '') return '';
  if (s.startsWith('"')) {
    if (s.length < 2 || !s.endsWith('"')) {
      throw new ChangelogError(`${context}: 双引号字符串未闭合`);
    }
    try {
      return JSON.parse(s);
    } catch (err) {
      throw new ChangelogError(`${context}: 双引号字符串解析失败（${err.message}）`);
    }
  }
  if (s.startsWith("'")) {
    if (s.length < 2 || !s.endsWith("'")) {
      throw new ChangelogError(`${context}: 单引号字符串未闭合`);
    }
    return s.slice(1, -1).replace(/''/g, "'");
  }
  if (/^[|>]/.test(s)) {
    throw new ChangelogError(`${context}: 块标量只能出现在键值后单独解析`);
  }
  return s;
}

function parseBlockScalar(lines, startIndex, indicator, parentIndent, context) {
  const collected = [];
  let i = startIndex;
  let minIndent = Infinity;
  while (i < lines.length) {
    const line = lines[i];
    if (line.trim() === '') {
      collected.push('');
      i += 1;
      continue;
    }
    if (line.includes('\t')) throw new ChangelogError(`${context}:${i + 1}: 不允许制表符缩进`);
    const indent = /^\s*/.exec(line)[0].length;
    if (indent <= parentIndent) break;
    if (indent < minIndent) minIndent = indent;
    collected.push(line);
    i += 1;
  }
  if (minIndent === Infinity) minIndent = 0;
  const content = collected.map((line) => (line.trim() === '' ? '' : line.slice(minIndent)));
  let value;
  if (indicator.startsWith('|')) {
    value = content.join('\n');
  } else {
    value = content.join(' ').replace(/\n+/g, '\n');
  }
  if (indicator.endsWith('-')) {
    value = value.replace(/\n+$/, '');
  } else if (indicator.endsWith('+')) {
    value = `${value}\n`;
  } else {
    value = `${value.replace(/\n+$/, '')}\n`;
  }
  return { value, next: i };
}

function parseFragmentYaml(text, filename = '<fragment>') {
  if (typeof text !== 'string') throw new ChangelogError(`${filename}: 分片内容不是文本`);
  const normalized = text.replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');
  while (lines.length && lines[lines.length - 1].trim() === '') lines.pop();
  if (!lines.length) throw new ChangelogError(`${filename}: 分片为空`);

  const obj = {};
  const custom = {};
  let hasCustom = false;
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    if (line.includes('\t')) throw new ChangelogError(`${filename}:${i + 1}: 不允许制表符缩进`);
    if (line.trim() === '') { i += 1; continue; }
    if (/^\s/.test(line)) {
      throw new ChangelogError(`${filename}:${i + 1}: 意外的缩进（顶层键必须顶格）`);
    }
    const m = /^([A-Za-z][A-Za-z0-9_]*):(.*)$/.exec(line);
    if (!m) throw new ChangelogError(`${filename}:${i + 1}: 无法解析的行：${line.slice(0, 80)}`);
    const key = m[1];
    const rest = m[2];
    if (!TOP_LEVEL_KEYS.includes(key)) {
      throw new ChangelogError(`${filename}:${i + 1}: 不支持的顶层字段 ${key}（只允许 ${TOP_LEVEL_KEYS.join(', ')}）`);
    }
    if (Object.prototype.hasOwnProperty.call(obj, key) || (key === 'custom' && hasCustom)) {
      throw new ChangelogError(`${filename}:${i + 1}: 重复字段 ${key}`);
    }
    if (key === 'custom') {
      if (rest.trim() !== '') throw new ChangelogError(`${filename}:${i + 1}: custom 必须是映射`);
      hasCustom = true;
      i += 1;
      let nestedIndent = null;
      while (i < lines.length) {
        const sub = lines[i];
        if (sub.trim() === '') { i += 1; continue; }
        const indentMatch = /^\s*/.exec(sub)[0];
        if (indentMatch.length === 0) break;
        if (nestedIndent === null) nestedIndent = indentMatch.length;
        if (indentMatch.length !== nestedIndent) {
          throw new ChangelogError(`${filename}:${i + 1}: custom 字段缩进不一致`);
        }
        const sm = /^\s*([A-Za-z][A-Za-z0-9_]*):(.*)$/.exec(sub);
        if (!sm) throw new ChangelogError(`${filename}:${i + 1}: 无法解析 custom 行`);
        const ckey = sm[1];
        if (Object.prototype.hasOwnProperty.call(custom, ckey)) {
          throw new ChangelogError(`${filename}:${i + 1}: custom 重复字段 ${ckey}`);
        }
        const cremain = sm[2];
        const ctrim = cremain.trim();
        if (/^[|>][+-]?$/.test(ctrim)) {
          const block = parseBlockScalar(lines, i + 1, ctrim, nestedIndent, filename);
          custom[ckey] = block.value;
          i = block.next;
        } else {
          custom[ckey] = parseScalar(cremain, `${filename}:${i + 1} custom.${ckey}`);
          i += 1;
        }
      }
      continue;
    }
    const trimmed = rest.trim();
    if (/^[|>][+-]?$/.test(trimmed)) {
      const block = parseBlockScalar(lines, i + 1, trimmed, 0, filename);
      obj[key] = block.value;
      i = block.next;
    } else {
      obj[key] = parseScalar(rest, `${filename}:${i + 1} ${key}`);
      i += 1;
    }
  }

  if (!hasCustom) throw new ChangelogError(`${filename}: 缺少 custom 字段`);
  obj.custom = custom;
  for (const key of TOP_LEVEL_KEYS) {
    if (!Object.prototype.hasOwnProperty.call(obj, key)) {
      throw new ChangelogError(`${filename}: 缺少必填字段 ${key}`);
    }
  }
  return obj;
}

function scanSecrets(text, filename) {
  for (const pattern of SECRET_PATTERNS) {
    if (pattern.test(text)) {
      throw new ChangelogError(`${filename}: 检测到疑似凭据/密钥内容，禁止写入变更分片（${pattern}）`);
    }
  }
}

function validateFragmentObject(fragment, filename, options = {}) {
  const errors = [];
  const { checkFilename = true } = options;
  const fileName = options.fileName || filename;

  if (!KINDS.includes(fragment.kind)) {
    errors.push(`${filename}: kind=${JSON.stringify(fragment.kind)} 不在允许集合（${KINDS.join(', ')}）`);
  }
  const body = typeof fragment.body === 'string' ? fragment.body.trim() : '';
  if (body.length < 4) errors.push(`${filename}: body 为空或过短（至少 4 个字符）`);
  if (body.length > 4000) errors.push(`${filename}: body 过长（${body.length} 字符，上限 4000）`);
  if (/(^|\n)\s*(<<<<<<<|=======|>>>>>>>)/m.test(body)) {
    errors.push(`${filename}: body 含 Git 冲突标记`);
  }
  if (!TIME_RE.test(String(fragment.time || ''))) {
    errors.push(`${filename}: time 必须是带时区的 ISO-8601 时间（实际 ${JSON.stringify(fragment.time)}）`);
  } else if (Number.isNaN(Date.parse(fragment.time))) {
    errors.push(`${filename}: time 不是合法时间（${fragment.time}）`);
  }

  const custom = fragment.custom || {};
  for (const key of REQUIRED_CUSTOM_KEYS) {
    if (!Object.prototype.hasOwnProperty.call(custom, key)) {
      errors.push(`${filename}: custom 缺少必填字段 ${key}`);
    }
  }
  for (const key of Object.keys(custom)) {
    if (!REQUIRED_CUSTOM_KEYS.includes(key)) {
      errors.push(`${filename}: custom 含未知字段 ${key}`);
    }
  }

  const id = custom.ID || '';
  if (!FRAGMENT_ID_RE.test(id)) {
    errors.push(`${filename}: custom.ID=${JSON.stringify(id)} 不符合 cl-YYYYMMDD-xxxxxxxx`);
  }
  if (checkFilename && id && fileName !== `${id}.yaml`) {
    errors.push(`${filename}: 文件名必须与 custom.ID 一致（期望 ${id}.yaml，实际 ${fileName}）`);
  }
  if (!QA_RE.test(custom.QA || '')) {
    errors.push(`${filename}: custom.QA=${JSON.stringify(custom.QA)} 必须匹配 QA-xxxx 或 N/A`);
  }
  if (!PR_RE.test(custom.PR || '')) {
    errors.push(`${filename}: custom.PR=${JSON.stringify(custom.PR)} 必须匹配 #123 / commit:<sha> / TBD / N/A`);
  }
  if (!DOMAINS.includes(custom.Domain)) {
    errors.push(`${filename}: custom.Domain=${JSON.stringify(custom.Domain)} 不在允许集合（${DOMAINS.join(', ')}）`);
  }
  if (!['true', 'false'].includes(custom.Breaking)) {
    errors.push(`${filename}: custom.Breaking=${JSON.stringify(custom.Breaking)} 必须是 "true" 或 "false"`);
  }
  if (custom.Breaking === 'true' && !String(custom.Upgrade || '').trim()) {
    errors.push(`${filename}: Breaking=true 时 custom.Upgrade 必填`);
  }

  try {
    scanSecrets([body, custom.Upgrade || '', custom.QA || '', custom.PR || ''].join('\n'), filename);
  } catch (err) {
    errors.push(err.message);
  }

  return errors;
}

function walkYamlFiles(dir) {
  const out = [];
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walkYamlFiles(full));
    else if (entry.isFile() && entry.name.endsWith('.yaml')) out.push(full);
  }
  return out.sort();
}

function readFragmentFile(root, absPath, dirKind, archiveVersion) {
  const rel = path.relative(root, absPath).split(path.sep).join('/');
  const base = path.basename(absPath);
  const text = fs.readFileSync(absPath, 'utf8');
  const fragment = parseFragmentYaml(text, rel);
  return { relPath: rel, fileName: base, dirKind, archiveVersion: archiveVersion || null, fragment, raw: text };
}

function validateAllFragments(root) {
  const errors = [];
  const fragments = [];

  const unreleasedDir = path.join(root, '.changes', 'unreleased');
  const archiveRoot = path.join(root, '.changes', 'archive');
  if (!fs.existsSync(unreleasedDir)) {
    errors.push('缺少 .changes/unreleased 目录（变更分片目录）');
  }

  const unreleasedFiles = fs.existsSync(unreleasedDir)
    ? fs.readdirSync(unreleasedDir, { withFileTypes: true })
      .filter((e) => e.isFile() && e.name.endsWith('.yaml'))
      .map((e) => path.join(unreleasedDir, e.name))
      .sort()
    : [];
  for (const abs of unreleasedFiles) {
    try {
      const item = readFragmentFile(root, abs, 'unreleased', null);
      item.errors = validateFragmentObject(item.fragment, item.relPath, { fileName: item.fileName });
      errors.push(...item.errors);
      fragments.push(item);
    } catch (err) {
      errors.push(`${path.relative(root, abs)}: ${err.message}`);
    }
  }

  for (const abs of walkYamlFiles(archiveRoot)) {
    const rel = path.relative(root, abs).split(path.sep).join('/');
    const parts = rel.split('/');
    const archiveVersion = parts.length >= 4 ? parts[2] : 'unknown';
    try {
      const item = readFragmentFile(root, abs, 'archive', archiveVersion);
      item.errors = validateFragmentObject(item.fragment, item.relPath, { fileName: item.fileName });
      errors.push(...item.errors);
      fragments.push(item);
    } catch (err) {
      errors.push(`${rel}: ${err.message}`);
    }
  }

  // 重复标识：unreleased + archive 全局唯一
  const byId = new Map();
  for (const item of fragments) {
    const id = item.fragment.custom && item.fragment.custom.ID;
    if (!id) continue;
    if (byId.has(id)) {
      errors.push(`重复分片 ID ${id}: ${byId.get(id).relPath} 与 ${item.relPath}`);
    } else {
      byId.set(id, item);
    }
  }

  // 重复正文：未发布之间、未发布与已归档之间均视为重复（防止已归档分片被复制回来重复发布）
  const normBody = (b) => String(b || '').replace(/\s+/g, ' ').trim().toLowerCase();
  const seenBody = new Map();
  for (const item of fragments) {
    if (item.dirKind !== 'unreleased') continue;
    const key = normBody(item.fragment.body);
    if (!key) continue;
    if (seenBody.has(key)) {
      errors.push(`重复分片正文：${seenBody.get(key).relPath} 与 ${item.relPath} 描述相同`);
    } else {
      seenBody.set(key, item);
    }
  }
  for (const item of fragments) {
    if (item.dirKind !== 'archive') continue;
    const key = normBody(item.fragment.body);
    if (!key) continue;
    const conflict = seenBody.get(key);
    if (conflict) {
      errors.push(`未发布分片 ${conflict.relPath} 与已归档分片 ${item.relPath} 正文重复（已消费分片不得重复进入下一版本）`);
    }
  }

  return { fragments, unreleased: fragments.filter((f) => f.dirKind === 'unreleased'), archive: fragments.filter((f) => f.dirKind === 'archive'), errors };
}

// ---------------------------------------------------------------------------
// CHANGELOG 解析与归档
// ---------------------------------------------------------------------------

function normalizeSection(text) {
  return `${String(text).replace(/\r\n/g, '\n').replace(/\s+$/, '')}\n`;
}

function splitChangelog(text) {
  const normalized = String(text).replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');
  const sections = [];
  let current = null;
  for (let i = 0; i < lines.length; i += 1) {
    const m = ANY_SECTION_RE.exec(lines[i]);
    if (m) {
      if (current) {
        current.end = i;
        sections.push(current);
      }
      current = { version: m[1], date: m[2] || null, header: lines[i], start: i, end: lines.length };
    }
  }
  if (current) sections.push(current);
  for (const s of sections) {
    s.content = normalizeSection(lines.slice(s.start, s.end).join('\n'));
    s.body = lines.slice(s.start + 1, s.end).join('\n').replace(/^\n+/, '').replace(/\s+$/, '');
  }
  const preamble = sections.length ? lines.slice(0, sections[0].start).join('\n') : normalized;
  const formal = sections.filter((s) => VERSION_HEADER_RE.test(s.header));
  const unreleased = sections.find((s) => s.version === 'Unreleased') || null;
  return { preamble, sections, formal, unreleased };
}

function splitUnreleasedEntries(body) {
  const lines = String(body || '').replace(/\r\n/g, '\n').split('\n');
  const entries = [];
  let cur = null;
  for (const line of lines) {
    if (line.startsWith('- ')) {
      if (cur !== null) entries.push(cur);
      cur = line;
    } else if (line.trim() !== '') {
      if (cur === null) cur = line;
      else cur += `\n${line}`;
    }
  }
  if (cur !== null) entries.push(cur);
  return entries.map((e) => e.replace(/\s+$/, ''));
}

function versionFiles(root) {
  const dir = path.join(root, '.changes');
  const out = new Map();
  if (!fs.existsSync(dir)) return out;
  for (const name of fs.readdirSync(dir)) {
    const m = /^(\d+\.\d+\.\d+)\.md$/.exec(name);
    if (!m) continue;
    const content = fs.readFileSync(path.join(dir, name), 'utf8');
    out.set(m[1], normalizeSection(content));
  }
  return out;
}

function archiveFiles(root) {
  const dir = path.join(root, 'docs', 'changelog', 'archive');
  const out = new Map();
  if (!fs.existsSync(dir)) return out;
  for (const name of fs.readdirSync(dir)) {
    const m = /^(\d+\.\d+\.\d+)\.md$/.exec(name);
    if (!m) continue;
    const content = fs.readFileSync(path.join(dir, name), 'utf8');
    out.set(m[1], normalizeSection(content));
  }
  return out;
}

function parseVersionSection(content, label) {
  const firstLine = String(content).replace(/\r\n/g, '\n').split('\n')[0];
  const m = VERSION_HEADER_RE.exec(firstLine);
  if (!m) throw new ChangelogError(`${label}: 首行不是合法的版本标题（期望 ## [x.y.z] - YYYY-MM-DD）`);
  const sectionCount = String(content).replace(/\r\n/g, '\n').split('\n').filter((l) => /^## \[/.test(l)).length;
  if (sectionCount !== 1) throw new ChangelogError(`${label}: 版本文件必须且只能包含一个 ## [version] 段`);
  return { version: m[1], date: m[2] };
}

function archiveIndexPath(root) {
  return path.join(root, 'docs', 'changelog', 'archive', 'index.json');
}

function buildArchiveIndex(root) {
  const dir = path.join(root, 'docs', 'changelog', 'archive');
  const versions = [];
  if (fs.existsSync(dir)) {
    for (const name of fs.readdirSync(dir).sort()) {
      const m = /^(\d+\.\d+\.\d+)\.md$/.exec(name);
      if (!m) continue;
      const content = normalizeSection(fs.readFileSync(path.join(dir, name), 'utf8'));
      const meta = parseVersionSection(content, `docs/changelog/archive/${name}`);
      const lines = content.split('\n').filter((l, idx, arr) => !(idx === arr.length - 1 && l === '')).length;
      versions.push({
        version: meta.version,
        date: meta.date,
        file: name,
        sha256: sha256(content),
        lines,
        bytes: Buffer.byteLength(content, 'utf8'),
        bullets: content.split('\n').filter((l) => l.startsWith('- ')).length,
      });
    }
  }
  versions.sort((a, b) => compareSemver(b.version, a.version));
  const index = {
    schemaVersion: 1,
    generatedBy: 'scripts/changelog/lib.js (buildArchiveIndex)',
    retention: { rootVersions: ROOT_RETENTION },
    versions,
  };
  const readmeLines = [
    '# CHANGELOG 历史归档',
    '',
    '> Status: generated',
    '> 本目录由 `scripts/changelog/lib.js` 生成，请勿手工修改。',
    '',
    `根目录 [CHANGELOG.md](../../../CHANGELOG.md) 仅保留最近 ${ROOT_RETENTION} 个正式版本；本目录保存更早版本的完整记录。`,
    '迁移来源、逐版本 SHA-256 与未发布条目转换关系见 [migration-manifest.json](../migration-manifest.json)。',
    '',
    '| 版本 | 发布日期 | 文件 | 条目数 | SHA-256（前 16 位） |',
    '|:---|:---|:---|---:|:---|',
  ];
  for (const v of versions) {
    readmeLines.push(`| ${v.version} | ${v.date} | [${v.file}](./${v.file}) | ${v.bullets} | \`${v.sha256.slice(0, 16)}\` |`);
  }
  if (!versions.length) readmeLines.push('| — | — | — | 0 | — |');
  readmeLines.push('');
  return { index, indexText: `${JSON.stringify(index, null, 2)}\n`, readmeText: readmeLines.join('\n') };
}

function rebuildArchiveIndex(root) {
  const { indexText, readmeText } = buildArchiveIndex(root);
  writeFile(root, 'docs/changelog/archive/index.json', indexText);
  writeFile(root, 'docs/changelog/archive/README.md', readmeText);
  return JSON.parse(indexText);
}

function enforceRetention(root) {
  const files = versionFiles(root);
  const sorted = [...files.keys()].sort((a, b) => compareSemver(b, a));
  const keep = new Set(sorted.slice(0, ROOT_RETENTION));
  const archived = [];
  for (const version of sorted) {
    if (keep.has(version)) continue;
    const content = files.get(version);
    const archiveRel = `docs/changelog/archive/${version}.md`;
    if (exists(root, archiveRel)) {
      const existing = normalizeSection(readFile(root, archiveRel));
      if (existing !== content) {
        throw new ChangelogError(`归档冲突：${archiveRel} 已存在且内容与 .changes/${version}.md 不一致，拒绝覆盖历史记录`);
      }
    } else {
      writeFile(root, archiveRel, content);
    }
    fs.unlinkSync(path.join(root, '.changes', `${version}.md`));
    archived.push(version);
  }
  return archived;
}

function verifyArchive(root) {
  const errors = [];
  const idxPath = archiveIndexPath(root);
  if (!fs.existsSync(idxPath)) {
    errors.push('缺少 docs/changelog/archive/index.json（运行 node scripts/changelog/generate.js 或 migrate.js 生成）');
    return errors;
  }
  let index;
  try {
    index = JSON.parse(fs.readFileSync(idxPath, 'utf8'));
  } catch (err) {
    errors.push(`docs/changelog/archive/index.json 不是合法 JSON：${err.message}`);
    return errors;
  }
  if (!Array.isArray(index.versions)) {
    errors.push('docs/changelog/archive/index.json 缺少 versions 数组');
    return errors;
  }

  const archiveDir = path.join(root, 'docs', 'changelog', 'archive');
  const indexed = new Map();
  for (const entry of index.versions) {
    if (!entry || typeof entry.version !== 'string' || typeof entry.file !== 'string') {
      errors.push('archive/index.json 存在非法条目');
      continue;
    }
    indexed.set(entry.version, entry);
    const full = path.join(archiveDir, entry.file);
    if (!fs.existsSync(full)) {
      errors.push(`归档索引指向不存在的文件：${entry.file}`);
      continue;
    }
    const content = normalizeSection(fs.readFileSync(full, 'utf8'));
    if (sha256(content) !== entry.sha256) {
      errors.push(`归档文件 ${entry.file} 的 SHA-256 与 index.json 不一致（历史记录被修改）`);
    }
    try {
      const meta = parseVersionSection(content, `docs/changelog/archive/${entry.file}`);
      if (meta.version !== entry.version || meta.date !== entry.date) {
        errors.push(`归档文件 ${entry.file} 的版本/日期与 index.json 不一致`);
      }
    } catch (err) {
      errors.push(err.message);
    }
  }
  if (fs.existsSync(archiveDir)) {
    for (const name of fs.readdirSync(archiveDir)) {
      const m = /^(\d+\.\d+\.\d+)\.md$/.exec(name);
      if (m && !indexed.has(m[1])) {
        errors.push(`归档目录存在未登记版本文件：docs/changelog/archive/${name}`);
      }
    }
  }

  const rootFiles = versionFiles(root);
  const archived = archiveFiles(root);
  const all = new Map();
  for (const [v, c] of archived) {
    if (rootFiles.has(v)) errors.push(`版本 ${v} 同时存在于根目录保留区与归档区`);
    all.set(v, c);
  }
  for (const [v, c] of rootFiles) all.set(v, c);

  const sorted = [...all.keys()].sort((a, b) => compareSemver(b, a));
  const expectedRoot = sorted.slice(0, ROOT_RETENTION);
  const actualRoot = [...rootFiles.keys()].sort((a, b) => compareSemver(b, a));
  if (actualRoot.join(',') !== expectedRoot.join(',')) {
    errors.push(`根目录应保留最近 ${ROOT_RETENTION} 个正式版本（期望 ${expectedRoot.join(', ') || '无'}，实际 ${actualRoot.join(', ') || '无'}）`);
  }

  const changelogPath = path.join(root, 'CHANGELOG.md');
  if (!fs.existsSync(changelogPath)) {
    errors.push('缺少 CHANGELOG.md');
    return errors;
  }
  const parsed = splitChangelog(fs.readFileSync(changelogPath, 'utf8'));
  const changelogVersions = parsed.formal.map((s) => s.version);
  if (changelogVersions.join(',') !== actualRoot.join(',')) {
    errors.push(`CHANGELOG.md 中的正式版本（${changelogVersions.join(', ') || '无'}）与 .changes/*.md（${actualRoot.join(', ') || '无'}）不一致`);
  }
  for (const s of parsed.formal) {
    const vf = rootFiles.get(s.version);
    if (vf && vf !== s.content) {
      errors.push(`CHANGELOG.md 中版本 ${s.version} 与 .changes/${s.version}.md 内容不一致`);
    }
  }
  for (const [v, c] of archived) {
    if (parsed.formal.some((s) => s.version === v)) {
      errors.push(`已归档版本 ${v} 不应再出现在根目录 CHANGELOG.md`);
    }
    const idx = indexed.get(v);
    if (!idx) errors.push(`归档版本 ${v} 未登记在 index.json`);
    else if (sha256(c) !== idx.sha256) errors.push(`归档版本 ${v} 内容与 index.json 不一致`);
  }
  return errors;
}

function verifyMigrationManifest(root) {
  const errors = [];
  const rel = 'docs/changelog/migration-manifest.json';
  if (!exists(root, rel)) return errors;
  let manifest;
  try {
    manifest = JSON.parse(readFile(root, rel));
  } catch (err) {
    return [`${rel} 不是合法 JSON：${err.message}`];
  }
  const archivedFragmentExists = (file) => {
    const archiveRoot = path.join(root, '.changes', 'archive');
    if (!fs.existsSync(archiveRoot)) return false;
    for (const entry of fs.readdirSync(archiveRoot, { withFileTypes: true })) {
      if (entry.isDirectory() && fs.existsSync(path.join(archiveRoot, entry.name, file))) return true;
    }
    return false;
  };
  for (const item of manifest.retainedInRoot || []) {
    const p = `.changes/${item.version}.md`;
    const archiveP = `docs/changelog/archive/${item.version}.md`;
    if (exists(root, p)) {
      if (sha256(normalizeSection(readFile(root, p))) !== item.sha256) errors.push(`${rel}: 保留版本 ${item.version} 的 SHA-256 与迁移清单不一致`);
    } else if (exists(root, archiveP)) {
      if (sha256(normalizeSection(readFile(root, archiveP))) !== item.sha256) errors.push(`${rel}: 已转入归档的版本 ${item.version} 的 SHA-256 与迁移清单不一致`);
    } else {
      errors.push(`${rel}: 保留版本 ${item.version} 既不在 .changes/ 也不在 docs/changelog/archive/`);
    }
  }
  for (const item of manifest.archived || []) {
    const p = `docs/changelog/archive/${item.version}.md`;
    if (!exists(root, p)) errors.push(`${rel}: 归档版本 ${item.version} 缺少 ${p}`);
    else if (sha256(normalizeSection(readFile(root, p))) !== item.sha256) errors.push(`${rel}: 归档版本 ${item.version} 的 SHA-256 与迁移清单不一致`);
  }
  for (const item of manifest.unreleasedFragments || []) {
    const p = `.changes/unreleased/${item.file}`;
    if (!exists(root, p) && !archivedFragmentExists(item.file)) {
      errors.push(`${rel}: 未发布条目转换的分片 ${item.file} 既不在 unreleased 也不在归档目录`);
    }
  }
  for (const item of manifest.legacyArchived || []) {
    if (!exists(root, item.file)) errors.push(`${rel}: 历史遗留条目文件 ${item.file} 不存在`);
    else if (sha256(readFile(root, item.file)) !== item.sha256) errors.push(`${rel}: 历史遗留条目文件 ${item.file} 的 SHA-256 不一致`);
  }
  return errors;
}

// ---------------------------------------------------------------------------
// 生成确定性 / 历史保护 / PR 差异检查
// ---------------------------------------------------------------------------

function checkGenerated(root) {
  const out1 = runChangie(root, ['merge', '--dry-run']).stdout;
  const out2 = runChangie(root, ['merge', '--dry-run']).stdout;
  if (out1 !== out2) {
    throw new ChangelogError('变更日志生成不确定：连续两次 changie merge --dry-run 输出不一致');
  }
  if (!exists(root, 'CHANGELOG.md')) {
    throw new ChangelogError('缺少 CHANGELOG.md');
  }
  const committed = fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8');
  if (out1 !== committed) {
    throw new ChangelogError(
      'CHANGELOG.md 与 Changie 生成结果不一致：普通 PR 不得直接修改 CHANGELOG.md；' +
      '请在 .changes/unreleased/ 新增分片，或由发布流程运行 node scripts/changelog/generate.js 重新生成。',
    );
  }
  return { sha256: sha256(out1), bytes: Buffer.byteLength(out1, 'utf8') };
}

function checkHistoricalProtection(root, baseRef) {
  const errors = [];
  const base = String(baseRef || '').trim();
  if (!base || /^0+$/.test(base)) return errors;

  const showBase = (p) => {
    const r = runGit(root, ['show', `${base}:${p}`], { allowFailure: true });
    return r.ok ? r.stdout : null;
  };
  const baseChangelog = showBase('CHANGELOG.md');
  if (baseChangelog === null) {
    return [`无法读取基线 ${base} 的 CHANGELOG.md（历史版本保护无法执行，fail-closed）`];
  }
  const baseVersions = new Map();
  for (const s of splitChangelog(baseChangelog).formal) baseVersions.set(s.version, s.content);

  const tree = runGit(root, ['ls-tree', '-r', '--name-only', base, '--', 'docs/changelog/archive'], { allowFailure: true });
  if (tree.ok) {
    for (const p of tree.stdout.split('\n').map((x) => x.trim()).filter(Boolean)) {
      const m = /^docs\/changelog\/archive\/(\d+\.\d+\.\d+)\.md$/.exec(p);
      if (!m) continue;
      const content = showBase(p);
      if (content === null) continue;
      baseVersions.set(m[1], normalizeSection(content));
    }
  }

  const headRoot = splitChangelog(fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8'));
  const headVersions = new Map();
  for (const s of headRoot.formal) headVersions.set(s.version, s.content);
  for (const [v, c] of archiveFiles(root)) headVersions.set(v, c);

  for (const [version, baseContent] of baseVersions) {
    const headContent = headVersions.get(version);
    if (!headContent) {
      errors.push(`历史版本 ${version} 被删除（基线 ${base.slice(0, 10)} 中存在，当前根目录与归档均找不到）`);
    } else if (headContent !== baseContent) {
      errors.push(`历史版本 ${version} 内容被修改（禁止改写历史版本记录；如为迁移请原样移动到 docs/changelog/archive/）`);
    }
  }
  return errors;
}

function changedFiles(root, base, head = 'HEAD') {
  const b = String(base || '').trim();
  if (!b || /^0+$/.test(b)) return [];
  const res = runGit(root, ['diff', '--name-status', '--no-renames', `${b}...${head}`]);
  const out = [];
  for (const line of res.stdout.split('\n')) {
    if (!line.trim()) continue;
    const parts = line.split('\t');
    if (parts.length < 2) continue;
    out.push({ status: parts[0].trim(), path: parts.slice(1).join('\t').trim() });
  }
  return out;
}

function isTestPath(p) {
  return (
    p.endsWith('_test.go') ||
    /(^|\/)(__tests__|tests?)\//.test(p) ||
    /\.(test|spec)\.[cm]?[jt]sx?$/.test(p) ||
    p.startsWith('scripts/__tests__/')
  );
}

function isExemptPath(p) {
  if (isTestPath(p)) return true;
  if (p.endsWith('.md') || p.endsWith('.mdx')) return true;
  if (p.startsWith('docs/')) return true;
  if (p.startsWith('.github/') || p.startsWith('.changes/') || p.startsWith('.workbuddy/') || p.startsWith('plans/')) return true;
  if (p === '.changie.yaml' || p.startsWith('scripts/')) return true;
  if (p === 'Makefile' || p === 'mkdocs.yml' || p === 'requirements-docs.txt') return true;
  return false;
}

function isUserVisiblePath(p) {
  if (isExemptPath(p)) return false;
  return USER_VISIBLE_PREFIXES.some((prefix) => p === prefix || p.startsWith(prefix));
}

function addedFormalVersions(root, base) {
  const b = String(base || '').trim();
  if (!b || /^0+$/.test(b)) return [];
  const baseText = runGit(root, ['show', `${b}:CHANGELOG.md`]).stdout;
  const baseSet = new Set(splitChangelog(baseText).formal.map((s) => s.version));
  const head = splitChangelog(fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8')).formal;
  return head.filter((s) => !baseSet.has(s.version)).map((s) => s.version);
}

function checkMissingFragment(root, base, head = 'HEAD', options = {}) {
  const errors = [];
  const changed = changedFiles(root, base, head);
  if (!changed.length) return { errors, changedCount: 0, userVisible: [] };
  const userVisible = changed.map((c) => c.path).filter(isUserVisiblePath);
  const fragmentChanges = changed.filter((c) => c.path.startsWith('.changes/unreleased/') && /\.yaml$/.test(c.path) && ['A', 'M', 'R'].includes(c.status));
  if (userVisible.length > 0 && fragmentChanges.length === 0) {
    if (options.allowRelease) {
      return { errors, changedCount: changed.length, userVisible, releaseExempt: true };
    }
    const sample = userVisible.slice(0, 12).map((p) => `  - ${p}`).join('\n');
    errors.push(
      `检测到用户可见代码变更但 PR 未新增/更新任何变更分片（.changes/unreleased/*.yaml）。\n` +
      `请运行：node scripts/changelog/new.js --kind <Fixed|Added|Changed|Security|Docs|Internal> --body "<用户可理解的描述>" --domain <domain>\n` +
      `变更文件（前 ${Math.min(12, userVisible.length)} 个）：\n${sample}`,
    );
  }
  return { errors, changedCount: changed.length, userVisible };
}

function validateRepo(root, options = {}) {
  const errors = [];
  const warnings = [];
  const stats = {};

  const requiredFiles = ['.changie.yaml', '.changes/header.tpl.md', 'CHANGELOG.md'];
  for (const rel of requiredFiles) {
    if (!exists(root, rel)) errors.push(`缺少 ${rel}`);
  }
  if (errors.length) return { ok: false, errors, warnings, stats };

  const fragResult = validateAllFragments(root);
  errors.push(...fragResult.errors);
  stats.fragments = fragResult.fragments.length;
  stats.unreleasedFragments = fragResult.unreleased.length;
  stats.archivedFragments = fragResult.archive.length;

  if (options.skipGenerated) {
    warnings.push('已跳过 Changie 生成确定性检查（--skip-generated）');
  } else {
    try {
      const gen = checkGenerated(root);
      stats.changelogSha256 = gen.sha256;
      stats.changelogBytes = gen.bytes;
    } catch (err) {
      errors.push(err.message);
    }
  }

  errors.push(...verifyArchive(root));
  errors.push(...verifyMigrationManifest(root));

  const base = options.base || '';
  if (base && !/^0+$/.test(base)) {
    try {
      errors.push(...checkHistoricalProtection(root, base));
    } catch (err) {
      errors.push(`历史版本保护检查失败（fail-closed）：${err.message}`);
    }
    if (!options.skipDiff) {
      try {
        const newVersions = addedFormalVersions(root, base);
        const missing = checkMissingFragment(root, base, options.head || 'HEAD', { allowRelease: newVersions.length > 0 });
        errors.push(...missing.errors);
        stats.changedFiles = missing.changedCount;
        stats.userVisibleChangedFiles = missing.userVisible.length;
        if (newVersions.length) stats.newFormalVersions = newVersions;
      } catch (err) {
        errors.push(`变更文件检查失败（fail-closed）：${err.message}`);
      }
    }
  } else if (!options.skipDiff) {
    warnings.push('未提供 --base：跳过 PR 差异相关检查（用户可见变更缺分片 / 历史版本保护）');
  }

  return { ok: errors.length === 0, errors, warnings, stats };
}

module.exports = {
  CHANGIE_VERSION,
  ROOT_RETENTION,
  FRAGMENT_ID_RE,
  QA_RE,
  PR_RE,
  TIME_RE,
  KINDS,
  DOMAINS,
  REQUIRED_CUSTOM_KEYS,
  ChangelogError,
  sha256,
  resolveRoot,
  readFile,
  exists,
  writeFile,
  parseSemver,
  compareSemver,
  changieBinary,
  runChangie,
  runGit,
  parseFragmentYaml,
  validateFragmentObject,
  validateAllFragments,
  normalizeSection,
  splitChangelog,
  splitUnreleasedEntries,
  versionFiles,
  archiveFiles,
  parseVersionSection,
  buildArchiveIndex,
  rebuildArchiveIndex,
  enforceRetention,
  verifyArchive,
  verifyMigrationManifest,
  checkGenerated,
  checkHistoricalProtection,
  addedFormalVersions,
  changedFiles,
  isTestPath,
  isExemptPath,
  isUserVisiblePath,
  checkMissingFragment,
  validateRepo,
};
