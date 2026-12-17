#!/usr/bin/env node
'use strict';

// 发版完备性棘轮：一个版本要算「发版完成」，必须同时满足三件事——
//   1) 受控版本表面全部指向该版本（由 check-version-consistency.js 负责）；
//   2) 能力矩阵已就本次发布复核过（acceptanceVersion 不早于发布日）；
//   3) 该版本的 git tag 已经存在。
//
// 引入原因（2026-12-17 实测）：v1.6.74 的发版 PR 只做了第 1 件事——
// 10 个版本表面全部推进到 1.6.74，但既没复核能力矩阵、也没打 tag。
// 后果是 main 上同时挂两条真红：
//   · backend-ci / Test 红在 TestAcceptanceVersionIsNotBehindLatestRelease
//     （能力矩阵验收基线 2026.12.08 早于发布日 2026-12-17）；
//   · docs / Version Truth 红在 canonical 版本取自 git describe --tags，
//     而 v1.6.74 tag 从未创建，canonical 仍停在 v1.6.73。
// 而「Test」是 main 分支保护的 required check → 两条红一起阻塞所有在途 PR。
//
// 这三件事此前只散落在人的流程记忆里（runbook 写了步骤，但没有任何机器
// 在发版提交上检查过），于是同一个坑在 v1.6.61 / v1.6.73 / v1.6.74 上
// 反复复发。本守卫把「发版提交必须证明三件事齐备」变成可执行检查。
//
// 用法：
//   node scripts/check-release-completeness.js --version=1.6.74 [--changelog=CHANGELOG.md]
//   node scripts/check-release-completeness.js --expect-tag-pending
//
// 语义：
//   · 目标版本从 CHANGELOG 最新带日期发布条目推导（也可显式 --version 指定）；
//   · 能力矩阵基线（acceptanceVersion）不得早于该发布条目的日期；
//   · 版本表面必须已对齐到该版本（复用 check-version-consistency.js 的表面表，
//     避免两处各写一份「哪些文件算版本表面」——同一事实源）；
//   · tag 存在性单独判定：本地或远端任一存在即算通过（tag 由发版流程创建，
//     合并发版 PR 之后才打 tag 是合法顺序，不能因此在 PR 阶段就判红）。
//
// 两种模式：
//   默认模式（CI 用）：tag 缺失即 fail——「版本表面已声明该版本但 tag 不存在」
//     意味着发布产物无法按 tag 构建，发版没有真正完成。
//   --expect-tag-pending（发版脚本用）：跳过 tag 判定，只校验「打 tag 的前置条件」
//     ——版本表面对齐 + 能力矩阵已复核。这样 prepare-release.sh 在**创建 tag 之前**
//     就会拦下「能力矩阵没复核就发版」，而不是等合并后 CI 才红。
//
// 退出码：0 = 齐备；1 = 存在缺口（逐条打印可操作文案）；2 = 用法/输入错误。

const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const ROOT = process.env.VERSION_GUARD_ROOT || process.cwd();

function fail(message) {
  console.error(`FAIL ${message}`);
  return 1;
}

function readFileOrNull(file) {
  const full = path.join(ROOT, file);
  if (!fs.existsSync(full)) return null;
  return fs.readFileSync(full, 'utf8');
}

// CHANGELOG 里带日期的发布条目，取版本号最大的一个作为「本次发布的版本」。
// 格式固定为 "## [1.6.74] - 2026-12-17"。
function latestRelease(changelogText) {
  const re = /^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})\s*$/gm;
  let best = null;
  let m;
  while ((m = re.exec(changelogText)) !== null) {
    if (!best) {
      best = { version: m[1], date: m[2] };
      continue;
    }
    const cmp = compareVersions(m[1], best.version);
    if (cmp > 0) best = { version: m[1], date: m[2] };
  }
  return best;
}

function compareVersions(a, b) {
  const pa = a.split('.').map(Number);
  const pb = b.split('.').map(Number);
  for (let i = 0; i < 3; i += 1) {
    if ((pa[i] || 0) !== (pb[i] || 0)) return (pa[i] || 0) - (pb[i] || 0);
  }
  return 0;
}

// 能力矩阵验收基线：与 handlers/capability/handler.go 的常量同源。
// 这里是**读取**那份真实常量，而不是另抄一份——另抄一份就会漂移，
// 漂移后的守卫会给出错误结论（比没有守卫更危险）。
function readAcceptanceVersion() {
  const source = readFileOrNull('itsm-backend/handlers/capability/handler.go');
  if (source === null) return null;
  const m = source.match(/const\s+acceptanceVersion\s*=\s*"([^"]+)"/);
  return m ? m[1] : null;
}

// 能力矩阵验收基线必须与商业契约文档同源：三处（Go 常量 / 商业契约 /
// current-state 表格）任一漏改都会让对客承诺与代码事实脱节。
function readContractAcceptanceVersion() {
  const doc = readFileOrNull('docs/product/itsm-commercial-capability-contract.md');
  if (doc === null) return null;
  // 文档里写成「…（`YYYY.MM.DD`，当前 `2026.12.08`）」——「当前」两个字
  // 落在两个反引号片段**之间**。所以要在整行文本上找「当前」，
  // 再取它后面第一个反引号包裹的日期。
  // 注意不能用 /`acceptanceVersion`[^`]*当前\s*`([\d.]+)`/：
  // [^`]* 会在第一个反引号处停下（2026-12-17 实测踩过：匹配恒为 null，
  // 守卫静默失效），这类「匹配不上就当没有」的守卫比没有守卫更危险。
  const lines = doc.split('\n').filter((line) => line.includes('`acceptanceVersion`'));
  for (const line of lines) {
    const m = line.match(/当前[^`]*`(\d{4}\.\d{2}\.\d{2})`/);
    if (m) return m[1];
  }
  return null;
}

// 版本表面清单：直接复用 check-version-consistency.js 导出的 SURFACES 与
// 读取函数，不另抄一份。理由：两份「哪些文件算版本表面」的清单一旦漂移，
// 完备性守卫就会对着一份过时的清单下结论——它会「通过」而实际漏检，
// 比没有守卫更危险。
function loadVersionSurfaces() {
  const checker = path.join(ROOT, 'scripts', 'check-version-consistency.js');
  if (!fs.existsSync(checker)) return null;
  // 用子进程 require 无法跨测试夹具（临时目录）加载真实脚本，
  // 因此这里按模块加载：脚本在被 require 时导出 SURFACES/readSurface。
  const mod = require(checker);
  if (!mod || !Array.isArray(mod.SURFACES) || typeof mod.readSurface !== 'function') return null;
  return mod;
}

// tag 是否存在：本地与远端任一存在即算通过。
// 发版 PR 合并之后才打 tag 是合法顺序，所以这里不能只看本地。
function tagExists(version) {
  const tag = `v${version}`;
  const local = spawnSync('git', ['rev-parse', '-q', '--verify', `refs/tags/${tag}`], {
    cwd: ROOT,
    encoding: 'utf8',
  });
  if (local.status === 0) return true;
  const remote = spawnSync('git', ['ls-remote', '--tags', 'origin', `refs/tags/${tag}`], {
    cwd: ROOT,
    encoding: 'utf8',
  });
  if (remote.status === 0 && remote.stdout && remote.stdout.trim() !== '') return true;
  return false;
}

function main() {
  const args = process.argv.slice(2);
  const versionArg = args.find((a) => a.startsWith('--version='));
  const changelogArg = args.find((a) => a.startsWith('--changelog='));
  const expectTagPending = args.includes('--expect-tag-pending');
  if (args.includes('--help')) {
    console.log(
      '用法: node scripts/check-release-completeness.js [--version=1.6.74] [--changelog=CHANGELOG.md] [--expect-tag-pending]',
    );
    process.exit(0);
  }

  const changelogFile = changelogArg ? changelogArg.slice('--changelog='.length) : 'CHANGELOG.md';
  const changelogText = readFileOrNull(changelogFile);
  if (changelogText === null) {
    console.error(`FAIL ${changelogFile} 不存在，无法判定本次发布版本`);
    process.exit(2);
  }

  let release = latestRelease(changelogText);
  if (versionArg) {
    const wanted = versionArg.slice('--version='.length).replace(/^v/, '');
    if (!release || release.version !== wanted) {
      const declared = release ? release.version : '无';
      if (fail(`指定版本 ${wanted} 与 ${changelogFile} 最新发布条目 ${declared} 不一致`)) {
        process.exit(1);
      }
    }
    const header = new RegExp(`^## \\[${wanted}\\] - (\\d{4}-\\d{2}-\\d{2})\\s*$`, 'm').exec(changelogText);
    if (!header) {
      console.error(`FAIL ${changelogFile} 中找不到 "## [${wanted}] - YYYY-MM-DD" 形式的发布条目`);
      process.exit(2);
    }
    release = { version: wanted, date: header[1] };
  }

  if (!release) {
    console.error(`FAIL ${changelogFile} 中找不到 "## [x.y.z] - YYYY-MM-DD" 形式的发布条目`);
    process.exit(2);
  }

  let problems = 0;

  // 1) 版本表面对齐
  const versionModule = loadVersionSurfaces();
  if (!versionModule) {
    problems += fail('无法从 scripts/check-version-consistency.js 加载版本表面清单');
  } else {
    for (const surface of versionModule.SURFACES) {
      const { value, error } = versionModule.readSurface(surface);
      if (error) {
        problems += fail(`${surface.name}（${surface.file}）：${error}`);
        continue;
      }
      if (value !== release.version) {
        problems += fail(`${surface.name}（${surface.file}）：${value} 未对齐本次发布版本 ${release.version}`);
      }
    }
  }

  // 2) 能力矩阵已复核
  const acceptance = readAcceptanceVersion();
  if (!acceptance) {
    problems += fail('itsm-backend/handlers/capability/handler.go：无法解析 acceptanceVersion');
  } else {
    // 比较前把两种日期写法归一：acceptanceVersion 用点（2026.12.17），
    // CHANGELOG 发布日用横杠（2026-12-17）。直接做字符串比较会因为
    // '.'(0x2E) > '-'(0x2D) 而把「更早的日期」判成「不早」——
    // 守卫一旦这样静默放行，就等于没有守卫。
    const normalized = acceptance.replace(/\./g, '-');
    if (!/^\d{4}-\d{2}-\d{2}$/.test(normalized)) {
      problems += fail(
        `能力矩阵验收基线 ${acceptance} 不是 YYYY.MM.DD 形式，无法与发布日比较`,
      );
    } else if (normalized < release.date) {
      problems += fail(
        `能力矩阵验收基线 ${acceptance} 早于本次发布日 ${release.date}（${release.version}）：` +
          '发版必须复核能力矩阵并同批更新 itsm-backend/handlers/capability/handler.go、' +
          'docs/product/itsm-commercial-capability-contract.md 与 docs/product/current-state.md',
      );
    }
    const contract = readContractAcceptanceVersion();
    if (contract && contract !== acceptance) {
      problems += fail(
        `能力矩阵验收基线三处不同源：代码 ${acceptance} vs 商业契约 ${contract}：` +
          '对客承诺与代码事实脱节，必须同批同步',
      );
    }
  }

  // 3) tag 已存在
  if (!expectTagPending && !tagExists(release.version)) {
    problems += fail(
      `版本 ${release.version} 的 git tag 不存在：版本表面已声明该版本为当前版本，` +
        `但发布产物无法按 tag 构建（release.yml 由 tag 触发）。` +
        `请执行 scripts/prepare-release.sh v${release.version} --tag-only`,
    );
  }

  if (problems > 0) {
    console.error(`发版完备性检查未通过（${problems} 项缺口，版本 ${release.version}）`);
    process.exit(1);
  }
  console.log(
    `发版完备性检查通过（版本 ${release.version}，发布日 ${release.date}` +
      `${expectTagPending ? '，tag 待创建' : ''}）`,
  );
}

main();
