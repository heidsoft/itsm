#!/usr/bin/env python3
"""stash-registry.py — stash 归属登记（K1.4 P0-C：Stash Isolation）

规则（AGENTS.md 增补，见 docs/engineering/multi-agent-isolation-guards.md）：
  1. 共享仓库默认禁止 git stash pop——用独立 WIP commit 或归属明确的 patch 文件。
  2. 确需 stash：先 `git stash create` / `git stash store` 拿到**唯一对象 SHA**，
     再用本脚本 register 登记 owner / 用途；恢复时按 SHA `git stash apply <sha>`，
     禁止通过动态变化的 stash@{0} 判断归属。
  3. apply 后 verify 校验该 SHA 仍存在且登记 owner 与当前会话一致。

用法：
  stash-registry.py register <sha> --owner <session-id> --note "<用途>"
  stash-registry.py apply <sha> --owner <session-id>   # 校验归属并打印恢复命令
  stash-registry.py list
  stash-registry.py gc                                  # 清理对象已不存在的登记
"""

import argparse
import json
import pathlib
import subprocess
import sys

REPO = pathlib.Path(__file__).resolve().parent.parent.parent
REG = REPO / ".workbuddy/parallel/stash-registry.json"


def load() -> list:
    if REG.exists():
        return json.loads(REG.read_text(encoding="utf-8"))
    return []


def save(entries: list) -> None:
    REG.parent.mkdir(parents=True, exist_ok=True)
    REG.write_text(json.dumps(entries, ensure_ascii=False, indent=2), encoding="utf-8")


def sha_exists(sha: str) -> bool:
    r = subprocess.run(["git", "cat-file", "-t", sha], capture_output=True, text=True)
    return r.returncode == 0 and r.stdout.strip() in ("commit", "tag")


def main() -> int:
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    p_r = sub.add_parser("register"); p_r.add_argument("sha"); p_r.add_argument("--owner", required=True); p_r.add_argument("--note", required=True)
    p_a = sub.add_parser("apply"); p_a.add_argument("sha"); p_a.add_argument("--owner", required=True)
    sub.add_parser("list"); sub.add_parser("gc")
    args = ap.parse_args()

    entries = load()
    if args.cmd == "register":
        if not sha_exists(args.sha):
            print(f"[stash-reg] ❌ 对象不存在: {args.sha}", file=sys.stderr); return 1
        entries.append({"sha": args.sha, "owner": args.owner, "note": args.note})
        save(entries)
        print(f"[stash-reg] 已登记 {args.sha[:12]} owner={args.owner}。恢复用: git stash apply {args.sha}")
        return 0
    if args.cmd == "apply":
        rec = next((e for e in entries if e["sha"].startswith(args.sha)), None)
        if not rec:
            print(f"[stash-reg] ❌ 未登记的 stash 对象 {args.sha}——禁止按 stash@{{N}} 盲恢复。", file=sys.stderr); return 1
        if rec["owner"] != args.owner:
            print(f"[stash-reg] ❌ {args.sha[:12]} 属于 {rec['owner']}，与当前会话 {args.owner} 不一致，拒绝操作。", file=sys.stderr); return 1
        if not sha_exists(args.sha):
            print(f"[stash-reg] ⚠️ 对象已不存在（可能已被 drop）。", file=sys.stderr); return 1
        print(f"[stash-reg] 归属校验通过。执行: git stash apply {args.sha}")
        return 0
    if args.cmd == "list":
        for e in entries:
            live = "live" if sha_exists(e["sha"]) else "GONE"
            print(f"{e['sha'][:12]}\t{e['owner']}\t{live}\t{e['note']}")
        return 0
    if args.cmd == "gc":
        before = len(entries)
        entries = [e for e in entries if sha_exists(e["sha"])]
        save(entries)
        print(f"[stash-reg] 清理 {before - len(entries)} 条失效登记，剩余 {len(entries)}。")
        return 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
