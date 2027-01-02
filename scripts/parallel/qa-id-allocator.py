#!/usr/bin/env python3
"""qa-id-allocator.py — 统一缺陷编号分配器（K1.4 P0-C）

背景：QA-0506/QA-0507 曾被不同会话并行占用（SLA 线 vs 审批内核线），
#547/#549 的 PR 标题与主干 defect-backlog 已有条目冲突，QA-0508 曾被迫
从 QA-0508 改号 QA-0515 腾位。本脚本把「下一个可用 QA 编号」的确定变成
带文件锁的原子操作，并在分配后立即登记占用者，防止再次撞号。

用法：
  qa-id-allocator.py allocate --owner <session-id> --summary "<一句话>"   # 分配并登记
  qa-id-allocator.py verify                                              # 校验台账无重复
  qa-id-allocator.py register <ID> --owner <session-id> --summary "..."  # 手工登记既有编号
  qa-id-allocator.py list                                                # 列出登记记录

登记文件：.workbuddy/parallel/qa-id-registry.json（flock 保证原子性）。
编号唯一性以 docs/quality/defect-backlog.md 的 '^## QA-XXXX' 标题 + 登记文件双源校验。
"""

import argparse
import fcntl
import json
import pathlib
import re
import sys

REPO = pathlib.Path(__file__).resolve().parent.parent.parent
BACKLOG = REPO / "docs/quality/defect-backlog.md"
REGISTRY = REPO / ".workbuddy/parallel/qa-id-registry.json"
QA_RE = re.compile(r"^## (QA-\d{4})\b")
QA_ANY_RE = re.compile(r"QA-\d{4}")


def backlog_ids() -> dict:
    """返回台账中已存在的 QA 编号 -> 首次出现的行号（标题）。

    另返回 backlog_all_ids()：正文任意位置出现过的编号集合。分配必须避开
    两者——编号可能先在正文/PR 讨论中被引用而无标题条目（历史撞号根因）。
    """
    ids = {}
    if BACKLOG.exists():
        for i, line in enumerate(BACKLOG.read_text(encoding="utf-8").splitlines(), 1):
            m = QA_RE.match(line)
            if m and m.group(1) not in ids:
                ids[m.group(1)] = i
    return ids


def backlog_all_ids() -> set:
    if BACKLOG.exists():
        return set(QA_ANY_RE.findall(BACKLOG.read_text(encoding="utf-8")))
    return set()


def registry_ids() -> list:
    if REGISTRY.exists():
        return json.loads(REGISTRY.read_text(encoding="utf-8"))
    return []


def save_registry(entries: list) -> None:
    REGISTRY.parent.mkdir(parents=True, exist_ok=True)
    REGISTRY.write_text(json.dumps(entries, ensure_ascii=False, indent=2), encoding="utf-8")


def next_id(existing: set) -> int:
    """从「台账/登记表中已出现的最大编号」起算下一个可用编号。

    不能从固定 500 起算：台账可能从更高编号起步，或编号在正文中被引用而
    无 '## QA-XXXX' 标题（历史治理条目），固定起点会撞上已被占用的号。
    """
    import re as _re
    nums = [int(m.group(1)) for x in existing if (m := _re.fullmatch(r"QA-(\d{4})", x))]
    n = max(nums, default=499) + 1
    while f"QA-{n:04d}" in existing:
        n += 1
    return n


def main() -> int:
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)

    p_alloc = sub.add_parser("allocate")
    p_alloc.add_argument("--owner", required=True)
    p_alloc.add_argument("--summary", required=True)
    p_alloc.add_argument("--pr", default="")

    p_reg = sub.add_parser("register")
    p_reg.add_argument("qa_id")
    p_reg.add_argument("--owner", required=True)
    p_reg.add_argument("--summary", required=True)
    p_reg.add_argument("--pr", default="")

    sub.add_parser("verify")
    sub.add_parser("list")

    args = ap.parse_args()
    # 单写者：registry 文件 flock，读-改-写原子化
    REGISTRY.parent.mkdir(parents=True, exist_ok=True)
    lock_path = str(REGISTRY) + ".lock"
    with open(lock_path, "w") as lockfh:
        fcntl.flock(lockfh, fcntl.LOCK_EX)
        entries = registry_ids()
        bl = backlog_ids()

        if args.cmd == "allocate":
            taken = set(bl) | backlog_all_ids() | {e["id"] for e in entries}
            nid = next_id(taken)
            qa = f"QA-{nid:04d}"
            entries.append({"id": qa, "owner": args.owner,
                            "summary": args.summary, "pr": args.pr,
                            "allocated_at": __import__("datetime").datetime.now().isoformat(timespec="seconds")})
            save_registry(entries)
            print(f"[qa-id] 分配 {qa} 给 {args.owner}（登记于 {REGISTRY.name}）。"
                  f"请在 defect-backlog.md 以 '## {qa}' 落条目并回填 PR 号。")
            return 0

        if args.cmd == "register":
            qa = args.qa_id.upper()
            if not re.fullmatch(r"QA-\d{4}", qa):
                print(f"[qa-id] 编号格式非法: {qa}", file=sys.stderr)
                return 2
            owners = {e["id"]: e["owner"] for e in entries}
            if qa in owners and owners[qa] != args.owner:
                print(f"[qa-id] ❌ {qa} 已被 {owners[qa]} 登记，"
                      f"不得覆盖——保留历史追溯关系，请改号（allocate）。", file=sys.stderr)
                return 1
            if qa in bl and not any(e["id"] == qa for e in entries):
                # 台账已有但从未登记：补登记而非拒绝，保留连续性
                pass
            entries.append({"id": qa, "owner": args.owner, "summary": args.summary,
                            "pr": args.pr,
                            "allocated_at": __import__("datetime").datetime.now().isoformat(timespec="seconds")})
            save_registry(entries)
            print(f"[qa-id] 已登记 {qa}（owner={args.owner}）。")
            return 0

        if args.cmd == "verify":
            dup_entries = {}
            for e in entries:
                dup_entries.setdefault(e["id"], []).append(e["owner"])
            conflicts = {k: v for k, v in dup_entries.items() if len(set(v)) > 1}
            in_bl = {e["id"] for e in entries} & set(bl)
            if conflicts:
                print(f"[qa-id] ❌ 登记表内编号冲突（多 owner）: {conflicts}", file=sys.stderr)
                return 1
            if len(bl) != len(set(bl)):
                print("[qa-id] ❌ defect-backlog.md 存在重复 QA 标题，请排查。", file=sys.stderr)
                return 1
            print(f"[qa-id] ✅ 登记表 {len(entries)} 条、台账 {len(bl)} 个编号，"
                  f"已落台账的登记 {len(in_bl)} 条，无多 owner 冲突。")
            return 0

        if args.cmd == "list":
            for e in entries:
                print(f"{e['id']}\t{e['owner']}\t{e.get('pr') or '-'}\t{e['summary']}")
            return 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
