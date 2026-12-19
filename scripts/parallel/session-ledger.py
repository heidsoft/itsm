#!/usr/bin/env python3
"""多会话共用一棵工作树时的会话账本与提交前检查。

子命令：
  enter   --id ID [--claim file ...]    记录进入时的 HEAD / 工作树 / 认领文件
                                          （V6.3 §4：原子互斥，冲突即拒绝）
  diff    --id ID                      对比进入快照与当前工作树，区分「我碰过」与「别人 WIP」
  check   --id ID [--commit]            提交前检查：认领冲突 / CHANGELOG 矛盾 / 敏感信息 / HEAD 漂移
  note    --id ID --commit <hash>       提交后写入账本与 HEAD 快照
  push-guard [--expect-head HASH]       push 前核对远端未被并行会话推进
  heartbeat --id ID                    续租当前会话的认领（V6.3 §4）
  release --id ID [--claim file ...]    释放认领（全部或指定）（V6.3 §4）
  status                               列出所有会话账本与活跃认领

账本存放主工作树的 .workbuddy/parallel/（已被 .gitignore 忽略），不入库。
**跨 worktree 共享**（验证点 9）：账本与锁统一解析到 git 主工作树
（`git rev-parse --git-common-dir`），任何 worktree 里的 enter/heartbeat/
release/status 读写的都是同一份认领状态；git 工作树观察（diff/check/snapshot）
仍在脚本自身所在的树里做。可用环境变量 ITSM_PARALLEL_LEDGER 显式覆盖账本位置。
设计原则：只观察、只记账；除账本文件外不碰任何源码。

认领互斥、路径规范化、目录重叠、租约与过期回收的实现见 `claims.py`。
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import claims as claimlib  # noqa: E402

# 路径规范化/git 操作的根：脚本自身所在的工作树。
ROOT = claimlib.script_tree_root(__file__)
# 账本与锁：全仓库共享（主工作树），跨 worktree 可见。
LEDGER = claimlib.shared_ledger_dir(__file__)
SESSIONS = LEDGER / "sessions"
LOCKS = LEDGER / "locks"

# 认领租约时长（秒）；超过未续租视为过期，可被回收。
LEASE_SECONDS = claimlib.DEFAULT_LEASE_SECONDS

SENSITIVE_PATTERNS = [
    (re.compile(r"(?i)(adminprod|rlsadmin)"), "已知明文口令标识"),
    (re.compile(r"(?i)(password|passwd|secret|api[_-]?key|token|credential)\s*[:=]\s*[\"'][^\"']{6,}",), "疑似明文凭据"),
    (re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----"), "私钥块"),
]

# CHANGELOG 里「未触碰 X」这类声明会随并行会话推进而过期，提交时必须复核。
NEGATIVE_CLAIM = re.compile(r"(未触碰|不碰|没有改|未修改|不涉及|不改动)[^。；\n]{0,80}")


def git(*args: str, check: bool = False) -> str:
    r = subprocess.run(["git", *args], cwd=ROOT, text=True, capture_output=True)
    if check and r.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)} 失败: {r.stderr.strip()}")
    return r.stdout


def now() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


def session_path(session_id: str) -> Path:
    safe = re.sub(r"[^A-Za-z0-9._-]", "_", session_id)
    return SESSIONS / f"{safe}.json"


def rel_ledger(p: Path) -> str:
    """账本文件的可读路径（账本可能在主树，不在 ROOT 下，不能 relative_to(ROOT)）。"""
    try:
        return str(p.relative_to(LEDGER))
    except ValueError:
        return str(p)


def load(session_id: str) -> dict:
    p = session_path(session_id)
    if not p.exists():
        sys.exit(f"[FATAL] 会话账本不存在：{p}\n请先运行 enter。")
    return json.loads(p.read_text(encoding="utf-8"))


def save(session_id: str, data: dict) -> Path:
    """原子写账本：写临时文件 + rename，避免并发读到半个 JSON。"""
    SESSIONS.mkdir(parents=True, exist_ok=True)
    p = session_path(session_id)
    tmp = p.with_suffix(f".json.tmp.{os.getpid()}")
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    os.replace(tmp, p)
    return p


def snapshot_worktree() -> dict:
    def lines(*args: str) -> list[str]:
        return [x for x in git(*args).splitlines() if x.strip()]

    return {
        "staged": lines("diff", "--cached", "--name-only"),
        "modified": lines("diff", "--name-only"),
        "untracked": lines("ls-files", "--others", "--exclude-standard"),
    }


def head_info() -> dict:
    return {
        "head": git("rev-parse", "HEAD", check=True).strip(),
        "subject": git("log", "-1", "--format=%s", check=True).strip(),
        "origin_main": git("rev-parse", "--verify", "origin/main").strip() or None,
    }


def file_hashes(paths: list[str]) -> dict[str, str]:
    out = {}
    for rel in paths:
        p = ROOT / rel
        if p.is_file():
            out[rel] = hashlib.sha256(p.read_bytes()).hexdigest()
    return out


def cmd_enter(args: argparse.Namespace) -> int:
    # V6.3 §4：认领必须原子互斥 —— 冲突在「进入」时就拒绝，而不是等到
    # 提交前的 check（那时文件早已被改）。
    requested = claimlib.normalize_claims(args.claim, ROOT)
    SESSIONS.mkdir(parents=True, exist_ok=True)
    LOCKS.mkdir(parents=True, exist_ok=True)

    with claimlib.FileLock(LOCKS / "claims.lock"):
        sessions = claimlib.read_sessions(SESSIONS)
        others = claimlib.active_claims(
            sessions, ROOT, except_id=args.id, lease_seconds=LEASE_SECONDS
        )
        conflicts = claimlib.find_conflicts(requested, others)
        if conflicts and args.force_reclaim:
            # 强制回收（验证点 8：异常退出后的租约必须能够安全回收）：
            # 把冲突持有者身上与我重叠的认领摘除（部分释放），其不重叠的
            # 认领保留；全部摘除则整会话置为 released。用于对方已僵死
            # （异常退出、租约尚未到期）时接管，而非等满 4h 租约。
            doomed: dict[str, set[str]] = {}
            for _mine, other, owners in conflicts:
                for oid in owners:
                    doomed.setdefault(oid, set()).add(other)
            for oid, overlap_paths in sorted(doomed.items()):
                od = sessions.get(oid)
                if not od:
                    continue
                cur = claimlib.normalize_claims(od.get("claims") or [], ROOT)
                reclaimed = [c for c in cur
                             if any(claimlib.paths_overlap(c, p) for p in overlap_paths)]
                keep = [c for c in cur if c not in set(reclaimed)]
                od["claims"] = keep
                if not keep:
                    od["released_at"] = now()
                od["reclaimed_at"] = now()
                od["reclaimed_by"] = args.id
                save(oid, od)
                print(f"[enter] FORCE-RECLAIM 已回收会话 {oid} 的 "
                      f"{len(reclaimed)} 个重叠认领：{', '.join(reclaimed)}")
            # 重新计算冲突（应已清空；若仍残留则按正常冲突拒绝）。
            others = claimlib.active_claims(
                sessions, ROOT, except_id=args.id, lease_seconds=LEASE_SECONDS
            )
            conflicts = claimlib.find_conflicts(requested, others)
        if conflicts:
            print(f"[enter] FAIL  认领冲突（{len(conflicts)} 项），拒绝进入：")
            for mine, other, owners in conflicts:
                print(f"  我的 {mine}  ×  他人的 {other}  <- {', '.join(owners)}")
            print("  处理方式：① 换一个不重叠的文件范围；")
            print("           ② 对方会话已僵死（异常退出、租约未到期）时，"
                  "用 enter --force-reclaim 接管其重叠认领；")
            print("           ③ 若确需协同，请先与对方 Agent 约定分工再重试。")
            return 1

        wt = snapshot_worktree()
        all_paths = sorted(set(wt["staged"]) | set(wt["modified"]) | set(wt["untracked"]))
        data = {
            "id": args.id,
            "entered_at": now(),
            "note": args.note or "",
            # 存规范化后的独立路径（逗号写法已拆开），冲突检测才能匹配到真实文件。
            "claims": requested,
            "lease_renewed_at": now(),
            "lease_seconds": LEASE_SECONDS,
            "released_at": "",
            "baseline": head_info(),
            "worktree_at_enter": wt,
            "hashes_at_enter": file_hashes(all_paths),
            "commits": [],
        }
        p = save(args.id, data)
    total = len(all_paths)
    print(f"[enter] 会话 {args.id} 已记账 -> {rel_ledger(p)}")
    print(f"  HEAD={data['baseline']['head'][:12]} {data['baseline']['subject']}")
    print(f"  origin/main={str(data['baseline']['origin_main'])[:12]}")
    print(f"  进入时工作树 WIP：{total} 个文件（暂存 {len(wt['staged'])} / 修改 {len(wt['modified'])} / 未跟踪 {len(wt['untracked'])}）")
    if data["claims"]:
        print(f"  认领文件（已规范化）：{', '.join(data['claims'])}")
        print(f"  租约：{LEASE_SECONDS}s（用 heartbeat 续租）")
    return 0


def cmd_heartbeat(args: argparse.Namespace) -> int:
    """续租当前会话的认领（V6.3 §4：租约与心跳）。"""
    with claimlib.FileLock(LOCKS / "claims.lock"):
        d = load(args.id)
        if d.get("released_at"):
            print(f"[heartbeat] FAIL  会话 {args.id} 已释放，无法续租")
            return 1
        d["lease_renewed_at"] = now()
        p = save(args.id, d)
    print(f"[heartbeat] 会话 {args.id} 续租至 {d['lease_renewed_at']}（{LEASE_SECONDS}s）")
    return 0


def cmd_release(args: argparse.Namespace) -> int:
    """释放认领（全部或指定路径）（V6.3 §4：任务释放）。"""
    target = claimlib.normalize_claims(args.claim, ROOT)
    with claimlib.FileLock(LOCKS / "claims.lock"):
        d = load(args.id)
        current = claimlib.normalize_claims(d.get("claims") or [], ROOT)
        if target:
            keep = [c for c in current if c not in set(target)]
            released = [c for c in current if c in set(target)]
        else:
            keep = []
            released = current
        if keep:
            d["claims"] = keep
        else:
            d["claims"] = []
            d["released_at"] = now()
        d["lease_renewed_at"] = now()
        save(args.id, d)
    print(f"[release] 会话 {args.id} 释放 {len(released)} 个认领"
          + (f"：{', '.join(released)}" if released else ""))
    if keep:
        print(f"  仍持有 {len(keep)} 个：{', '.join(keep)}")
    return 0


def cmd_diff(args: argparse.Namespace) -> int:
    d = load(args.id)
    wt = snapshot_worktree()
    at_enter = d["worktree_at_enter"]
    old_hashes = d["hashes_at_enter"]

    current = sorted(set(wt["staged"]) | set(wt["modified"]) | set(wt["untracked"]))
    before = sorted(set(at_enter["staged"]) | set(at_enter["modified"]) | set(at_enter["untracked"]))
    now_hashes = file_hashes(current)

    touched = [f for f in current if f not in before or now_hashes.get(f) != old_hashes.get(f)]
    untouched = [f for f in current if f not in touched]
    disappeared = [f for f in before if f not in current]

    print(f"[diff] 会话 {args.id}：进入后工作树变化")
    print(f"  本会话碰过 / 新增（{len(touched)}）：")
    for f in touched:
        print(f"    + {f}")
    print(f"  进入时已有且未变（{len(untouched)}，默认视为他人 WIP）：")
    for f in untouched:
        print(f"    = {f}")
    if disappeared:
        print(f"  进入后消失（{len(disappeared)}，可能是他人提交/回滚）：")
        for f in disappeared:
            print(f"    - {f}")
    return 0


def active_claims(except_id: str, include_expired: bool = False) -> dict[str, list[str]]:
    """当前有效认领：路径 -> 认领者 id 列表。

    V6.3 §4 修复三处：
      1. 旧账本里逗号拼接的整串会被拆成独立路径（否则历史冲突在检测视图里
         凭空消失 —— 27 个会话的 claims 被污染，189 个文件的冲突检测失效）；
      2. 路径规范化（`./docs/x.md`、`docs/../docs/x.md` 与 `docs/x.md` 同文件）；
      3. 目录/文件重叠判定（认领 `docs/` 与认领 `docs/changelog/` 视为冲突）。
    """
    sessions = claimlib.read_sessions(SESSIONS)
    return claimlib.active_claims(
        sessions, ROOT, except_id=except_id,
        lease_seconds=LEASE_SECONDS, include_expired=include_expired,
    )


def staged_diff_text() -> str:
    return git("diff", "--cached", check=True)


def changed_paths_from_diff(diff: str) -> set[str]:
    paths = set()
    for line in diff.splitlines():
        if line.startswith("+++ b/"):
            paths.add(line[6:].strip())
        elif line.startswith("--- a/"):
            paths.add(line[6:].strip())
    return {p for p in paths if p and p != "/dev/null"}


def cmd_check(args: argparse.Namespace) -> int:
    d = load(args.id)
    problems: list[str] = []
    warns: list[str] = []

    staged = git("diff", "--cached", "--name-only").splitlines()
    staged = [x for x in staged if x.strip()]
    if not staged:
        problems.append("暂存区为空；请先显式 git add 本次文件（禁 git add -A）")

    diff = staged_diff_text() if staged else ""
    touched_files = set(staged)

    # 1. 认领冲突：共享文件若被其他会话认领，必须人工确认。
    #    V6.3 §4：改为目录/文件重叠判定 + 路径规范化 + 排除已过期/已释放的会话。
    claims = active_claims(args.id)
    conflicts: list[tuple[str, str, list[str]]] = []
    for f in sorted(touched_files):
        norm = claimlib.normalize_path(f, ROOT)
        if not norm:
            continue
        for other, owners in claims.items():
            if claimlib.paths_overlap(norm, other):
                conflicts.append((f, other, sorted(set(owners))))
    if conflicts:
        seen_msgs = set()
        for mine, other, owners in conflicts:
            key = (mine, other, tuple(owners))
            if key in seen_msgs:
                continue
            seen_msgs.add(key)
            problems.append(
                f"认领冲突：{mine} × {other} <- {','.join(owners)}"
            )

    # 1b. 修改前必须认领（治理验证点 2）：本次暂存的每个文件都必须被
    #     本会话的认领覆盖。只查「与他人冲突」查不出「谁都没认领就动手」。
    my_claims = claimlib.normalize_claims(d.get("claims") or [], ROOT) \
        if not d.get("released_at") else []
    unclaimed = []
    for f in sorted(touched_files):
        norm = claimlib.normalize_path(f, ROOT)
        if not norm:
            continue
        if not any(claimlib.paths_overlap(norm, mc) for mc in my_claims):
            unclaimed.append(f)
    if unclaimed:
        shown = ", ".join(unclaimed[:10]) + (" ..." if len(unclaimed) > 10 else "")
        problems.append(
            f"未认领修改（修改前必须认领）：{shown}"
            " —— 先 session-ledger.py enter --id <本会话> --claim <file...> 登记"
            "（同 id 重入会更新认领）"
        )

    # 2. CHANGELOG 矛盾：本次同时改了代码，但 changelog 里写着「未触碰 X」。
    changelog = ROOT / "CHANGELOG.md"
    if "CHANGELOG.md" in touched_files and changelog.exists():
        staged_text = "\n".join(
            line[1:] for line in diff.splitlines()
            if line.startswith("+") and not line.startswith("+++")
        )
        for m in NEGATIVE_CLAIM.finditer(staged_text):
            segment = m.group(0)
            for token in re.findall(r"[A-Za-z0-9_./-]+\.(?:go|ts|tsx|py|json|md|yml|yaml)", segment):
                name = Path(token).name
                if any(Path(f).name == name for f in touched_files if f != "CHANGELOG.md"):
                    problems.append(f"CHANGELOG 声明「{segment[:60]}」与本次提交文件冲突：{name}")

    # 3. 敏感信息：扫暂存区新增行。
    hits = []
    for line in diff.splitlines():
        if not line.startswith("+") or line.startswith("+++"):
            continue
        for pat, label in SENSITIVE_PATTERNS:
            if pat.search(line):
                hits.append(f"{label}: {line[1:][:120]}")
    if hits:
        problems.append("暂存区敏感信息命中：" + " | ".join(hits[:5]))

    # 4. 进入时已有且本次要提交的文件：可能是别人的 WIP。
    at_enter = d["worktree_at_enter"]
    prior = set(at_enter["staged"]) | set(at_enter["modified"]) | set(at_enter["untracked"])
    prior_now = [f for f in sorted(touched_files & prior) if f != "CHANGELOG.md"]
    if prior_now:
        warns.append("以下文件进入时已在 WIP 中，确认是否属于本次任务：" + ", ".join(prior_now))

    # 5. HEAD / origin 漂移。
    cur = head_info()
    if cur["head"] != d["baseline"]["head"]:
        warns.append(f"HEAD 已从 {d['baseline']['head'][:12]} 变为 {cur['head'][:12]}；提交后 note 会更新账本")
    if d["baseline"]["origin_main"] and cur["origin_main"] != d["baseline"]["origin_main"]:
        warns.append(
            f"origin/main 已从 {d['baseline']['origin_main'][:12]} 变为 {str(cur['origin_main'])[:12]}；"
            "push 前必须 pull --rebase 并核对语义"
        )

    # 6. 提交原子性提示：跨多个顶层目录/主题时提醒拆分。
    topics = set()
    for f in touched_files:
        parts = Path(f).parts
        topics.add("/".join(parts[:3]) if len(parts) > 2 else f)
    if len(touched_files) >= 20 and len(topics) >= 4:
        warns.append(f"本次暂存 {len(touched_files)} 文件、跨 {len(topics)} 个主题目录；建议按主题拆分为多个 commit")

    print(f"[check] 会话 {args.id}：{len(staged)} 个文件在暂存区")
    for w in warns:
        print(f"  WARN  {w}")
    for p in problems:
        print(f"  FAIL  {p}")
    if args.commit and not problems:
        print("  提交前检查 PASS；可执行 git commit（hook 不得跳过）")
    print(f"[check] 结论：{'FAIL(' + str(len(problems)) + ')' if problems else 'PASS'}")
    return 1 if problems else 0


def cmd_note(args: argparse.Namespace) -> int:
    d = load(args.id)
    commit = git("rev-parse", "--verify", args.commit, check=True).strip()
    d.setdefault("commits", []).append({
        "commit": commit,
        "noted_at": now(),
        "head_after": head_info(),
        "files": git("show", "--format=", "--name-only", commit).splitlines(),
    })
    p = save(args.id, d)
    print(f"[note] 会话 {args.id} 记录提交 {commit[:12]} -> {rel_ledger(p)}")
    return 0


def cmd_push_guard(args: argparse.Namespace) -> int:
    cur = head_info()
    expect = args.expect_head
    if not expect:
        sessions = sorted(SESSIONS.glob("*.json")) if SESSIONS.exists() else []
        if sessions:
            newest = max(sessions, key=lambda p: p.stat().st_mtime)
            d = json.loads(newest.read_text(encoding="utf-8"))
            expect = d.get("baseline", {}).get("head")
    print(f"[push-guard] 本地 HEAD={cur['head'][:12]}  origin/main={str(cur['origin_main'])[:12]}")
    if expect and not cur["head"].startswith(expect) and not expect.startswith(cur["head"]):
        print(f"  WARN  会话进入时 HEAD={expect[:12]}，期间 HEAD 已移动；确认本地提交栈仍正确")
    ahead = git("rev-list", "--count", "origin/main..HEAD", check=True).strip()
    behind = git("rev-list", "--count", "HEAD..origin/main", check=True).strip()
    if behind != "0":
        print(f"  FAIL  origin/main 领先本地 {behind} 个提交（并行会话已推送）；先 pull --rebase 再 push")
        return 1
    print(f"  OK    本地领先 {ahead} 个提交，可 push")
    return 0


def cmd_status(args: argparse.Namespace) -> int:
    SESSIONS.mkdir(parents=True, exist_ok=True)
    files = sorted(SESSIONS.glob("*.json"))
    if not files:
        print("[status] 暂无会话账本")
        return 0
    print(f"[status] {len(files)} 个会话账本：")
    for p in files:
        d = json.loads(p.read_text(encoding="utf-8"))
        n = len(d.get("commits", []))
        print(f"  {d.get('id', p.stem):<28} enter={d.get('entered_at', '?')} "
              f"head={str(d.get('baseline', {}).get('head', '?'))[:12]} "
              f"claims={len(d.get('claims', []))} commits={n}")
    claims = active_claims("")
    if claims:
        print("  活跃认领：")
        for f, ids in sorted(claims.items()):
            print(f"    {f} <- {', '.join(ids)}")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("enter", help="记录会话进入基线")
    p.add_argument("--id", required=True, help="会话标识，如 2026-11-20-backend-audit")
    p.add_argument("--claim", action="append", default=[], help="认领文件（可重复）")
    p.add_argument("--note", help="本次任务说明")
    p.add_argument("--force-reclaim", action="store_true",
                   help="强制回收冲突会话的重叠认领（接管僵死会话；慎用，会写入 reclaimed_by 审计字段）")
    p.set_defaults(fn=cmd_enter)

    p = sub.add_parser("diff", help="对比进入快照与当前工作树")
    p.add_argument("--id", required=True)
    p.set_defaults(fn=cmd_diff)

    p = sub.add_parser("check", help="提交前检查")
    p.add_argument("--id", required=True)
    p.add_argument("--commit", action="store_true", help="确认这是提交前检查，通过时打印提示")
    p.set_defaults(fn=cmd_check)

    p = sub.add_parser("note", help="提交后记账")
    p.add_argument("--id", required=True)
    p.add_argument("--commit", required=True, help="提交 hash 或可解析的引用")
    p.set_defaults(fn=cmd_note)

    p = sub.add_parser("push-guard", help="push 前核对远端漂移")
    p.add_argument("--expect-head", help="期望的本地 HEAD（默认取最新会话账本）")
    p.set_defaults(fn=cmd_push_guard)

    p = sub.add_parser("heartbeat", help="续租当前会话的认领")
    p.add_argument("--id", required=True)
    p.set_defaults(fn=cmd_heartbeat)

    p = sub.add_parser("release", help="释放认领（全部或指定）")
    p.add_argument("--id", required=True)
    p.add_argument("--claim", action="append", default=[], help="要释放的路径（可重复）")
    p.set_defaults(fn=cmd_release)

    p = sub.add_parser("status", help="列出会话账本")
    p.set_defaults(fn=cmd_status)

    args = parser.parse_args()
    return args.fn(args)


if __name__ == "__main__":
    sys.exit(main())
