#!/usr/bin/env python3
"""会话认领的原子互斥与租约管理。

背景（V6.3 §4 根因复核）：
  原 `session-ledger.py` 的认领有五处缺陷，导致「两个 Agent 同时认领同一文件」
  长期无人察觉：
    1. `--claim` 是 `action="append"`（单值），传入 `"a,b,c"` 时逗号不被拆分，
       整个字符串被当成一个字面路径存进账本 → 冲突检测永远匹配不到真实路径；
    2. `cmd_enter` 完全不做冲突检查 —— 冲突检测只在提交前的 `cmd_check` 里做，
       冲突已经晚到「文件已被改」之后；
    3. 认领路径不做规范化 → `docs/x.md` 与 `./docs/x.md`、`docs/../docs/x.md`
       被当成不同文件；
    4. 目录认领与文件认领不判定重叠 → 认领 `docs/` 的人与认领
       `docs/changelog/` 的人互不可见；
    5. 无租约 / 心跳 / 过期回收 / 释放 → 陈旧认领永久占用文件，
       后来的 Agent 无法判断「这个认领还活着吗」。

本模块提供：
  - claim 拆分（兼容逗号写法）与路径规范化；
  - 文件/目录重叠判定（双向）；
  - 基于文件锁 + `O_EXCL` 的原子认领；
  - 租约（lease）与心跳；
  - 过期认领回收；
  - 任务释放。

设计原则：账本只观察、只记账；本模块除账本文件与锁文件外不碰任何源码。
"""

from __future__ import annotations

import errno
import fcntl
import json
import os
import re
import subprocess
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path

# 认领租约时长（秒）。超过此时长未心跳视为可回收的过期认领。
DEFAULT_LEASE_SECONDS = 4 * 60 * 60


class ClaimError(Exception):
    """认领被拒绝（冲突、锁超时、参数非法等）。"""


def now() -> datetime:
    return datetime.now(timezone.utc).astimezone()


def iso(dt: datetime | None = None) -> str:
    return (dt or now()).isoformat(timespec="seconds")


def parse_iso(value: str | None) -> datetime | None:
    if not value:
        return None
    try:
        return datetime.fromisoformat(value)
    except ValueError:
        return None


# ---------------------------------------------------------------------------
# 拆分与规范化
# ---------------------------------------------------------------------------

def split_claim_args(values: list[str] | None) -> list[str]:
    """把 `--claim` 的原始参数拆成独立路径。

    兼容两种写法：
      --claim a --claim b          -> ['a', 'b']
      --claim "a,b" --claim "c,d"  -> ['a', 'b', 'c', 'd']

    旧写法把 `"a,b,c"` 整体当成一个字面路径，导致冲突检测匹配不到任何真实文件
    —— 这是 V6.3 §4 要求复核的根因之一。
    """
    out: list[str] = []
    for raw in values or []:
        for piece in re.split(r"[,\n]", raw):
            piece = piece.strip()
            if piece:
                out.append(piece)
    # 去重但保留稳定顺序
    seen: set[str] = set()
    ordered: list[str] = []
    for p in out:
        if p not in seen:
            seen.add(p)
            ordered.append(p)
    return ordered


def normalize_path(path: str, root: Path) -> str:
    """规范化认领路径：统一分隔符、去掉 `./`、解析 `..`、转绝对相对路径。

    旧实现直接用原字符串做 key，导致 `docs/x.md`、`./docs/x.md`、
    `docs/../docs/x.md` 被当成三个不同文件 → 同文件认领可以互相绕过。

    目录认领的尾斜杠必须保留：它承载「这是目录而非文件」的语义，
    目录/文件重叠判定依赖它。os.path.normpath 会吃掉尾斜杠，故在此补回。
    """
    raw = str(path).strip().replace("\\", "/")
    if not raw:
        return ""
    is_dir_claim = raw.endswith("/")
    candidate = Path(raw)
    if candidate.is_absolute():
        try:
            candidate = candidate.relative_to(root)
        except ValueError:
            # 仓库外的绝对路径：保留原样但去掉多余分隔符
            return raw
    norm = os.path.normpath(str(candidate)).replace("\\", "/")
    if norm == ".":
        return ""
    if not is_dir_claim:
        # 仓库里真实存在的目录（写成 `docs` 而非 `docs/`）同样按目录认领处理，
        # 否则「认领 docs」与「认领 docs/x.md」会互不可见。
        try:
            if (root / norm).is_dir():
                is_dir_claim = True
        except OSError:
            pass
    if is_dir_claim and not norm.endswith("/"):
        norm += "/"
    return norm


def normalize_claims(values: list[str] | None, root: Path) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for raw in split_claim_args(values):
        n = normalize_path(raw, root)
        if n and n not in seen:
            seen.add(n)
            out.append(n)
    return out


# ---------------------------------------------------------------------------
# 重叠判定
# ---------------------------------------------------------------------------

def is_dir_claim(path: str) -> bool:
    """目录认领的判据：末尾带 `/`，或以 `docs/`、`scripts/` 这类目录前缀出现。

    显式 `/` 结尾最可靠；无法判定的普通路径按文件处理（保守：文件认领不
    阻止他人认领其父目录，避免误伤）。
    """
    return path.endswith("/")


def paths_overlap(a: str, b: str) -> bool:
    """两个认领路径是否指向同一资源（含目录/文件双向包含）。

    - 完全相同 → 重叠
    - a 是目录且 b 在 a 之下 → 重叠
    - b 是目录且 a 在 b 之下 → 重叠
    """
    if not a or not b:
        return False
    if a == b:
        return True
    if a.endswith("/"):
        prefix = a
        return b.startswith(prefix)
    if b.endswith("/"):
        prefix = b
        return a.startswith(prefix)
    return False


def find_conflicts(
    mine: list[str],
    others: dict[str, list[str]],
) -> list[tuple[str, str, list[str]]]:
    """找出我的认领与他人认领的重叠。

    返回 [(我的路径, 他人路径, 认领者 id 列表), ...]
    """
    hits: list[tuple[str, str, list[str]]] = []
    for my in mine:
        for other, owners in others.items():
            if paths_overlap(my, other):
                hits.append((my, other, sorted(set(owners))))
    return hits


# ---------------------------------------------------------------------------
# 原子锁
# ---------------------------------------------------------------------------

class FileLock:
    """基于 fcntl.flock 的进程间互斥锁（跨 Agent 有效）。

    flock 是内核级锁：即使两个进程同时进入临界区，也只有一个能拿到。
    对比 O_EXCL 方案：O_EXCL 只在创建瞬间互斥，若持锁者崩溃留下文件，
    后续者永远拿不到 —— 因此这里用 flock（崩溃后由内核自动释放），
    O_EXCL 仅作为「锁文件首次创建」的辅助标记。
    """

    def __init__(self, path: Path, timeout: float = 10.0):
        self.path = path
        self.timeout = timeout
        self._fd: int | None = None

    def __enter__(self) -> "FileLock":
        self.path.parent.mkdir(parents=True, exist_ok=True)
        deadline = time.monotonic() + self.timeout
        while True:
            try:
                fd = os.open(self.path, os.O_CREAT | os.O_EXCL | os.O_RDWR, 0o644)
                self._fd = fd
                # O_EXCL 已保证独占创建；再叠一层 flock 以覆盖「文件已存在
                # 但无人持锁」的陈旧锁文件场景。
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                os.ftruncate(fd, 0)
                os.write(fd, f"{os.getpid()}\n".encode())
                return self
            except FileExistsError:
                # 锁文件已存在：尝试 flock 接管（上一个持有者可能已崩溃）
                try:
                    fd = os.open(self.path, os.O_RDWR)
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    self._fd = fd
                    os.ftruncate(fd, 0)
                    os.write(fd, f"{os.getpid()}\n".encode())
                    return self
                except FileNotFoundError:
                    # TOCTOU 竞态：O_EXCL 报「已存在」之后、本行 open 之前，
                    # 持有者恰好在 __exit__ 里 unlink 了锁文件。
                    # 旧实现只捕 (BlockingIOError, OSError) 且 errno=ENOENT
                    # 不在白名单 → 直接把 traceback 抛给败者，败者收到的不是
                    # 「认领冲突」而是崩溃（并发 enter 回归测试实测复现）。
                    # 正确行为：回到循环顶部重走 O_EXCL 创建路径。
                    if time.monotonic() >= deadline:
                        raise ClaimError(
                            f"认领锁获取超时（{self.timeout}s）：{self.path}"
                        ) from exc
                    continue
                except (BlockingIOError, OSError) as exc:
                    if exc.errno not in (errno.EACCES, errno.EAGAIN):
                        raise
                    if time.monotonic() >= deadline:
                        raise ClaimError(
                            f"认领锁获取超时（{self.timeout}s）：{self.path}。"
                            "可能有并行 Agent 正持有锁，稍后重试。"
                        ) from exc
                    time.sleep(0.05)
            except OSError as exc:
                if exc.errno not in (errno.EACCES, errno.EAGAIN):
                    raise
                if time.monotonic() >= deadline:
                    raise ClaimError(f"认领锁获取超时：{self.path}") from exc
                time.sleep(0.05)

    def __exit__(self, *exc_info) -> None:
        if self._fd is not None:
            try:
                fcntl.flock(self._fd, fcntl.LOCK_UN)
            finally:
                os.close(self._fd)
                self._fd = None
            # 锁文件本身删除，让后续 Agent 能走 O_EXCL 快速路径。
            try:
                self.path.unlink()
            except OSError:
                pass


# ---------------------------------------------------------------------------
# 账本定位（跨 worktree 共享）
# ---------------------------------------------------------------------------

def script_tree_root(script_file: str | Path) -> Path:
    """脚本所在的工作树根（`<tree>/scripts/parallel/x.py` → `<tree>`）。

    用于路径规范化与 git 操作 —— 命令在哪个树里执行就观察哪个树。
    """
    return Path(script_file).resolve().parents[2]


def shared_ledger_dir(script_file: str | Path) -> Path:
    """解析「全仓库共享」的账本目录：主工作树的 `.workbuddy/parallel/`。

    验证点 9：不同 worktree 必须共享同一有效认领状态，而不是每个 worktree
    独立维护自己的锁和认领记录。旧实现用 `Path(__file__).parents[2]` 直接
    推导 → 每棵树一份账本，worktree A 的认领对 worktree B 完全不可见。

    解析顺序：
      1. 环境变量 `ITSM_PARALLEL_LEDGER`（测试/特殊布局显式指定）；
      2. `git rev-parse --git-common-dir`（以脚本所在目录为 cwd）→ 主树
         `.git` → 主工作树根 → `.workbuddy/parallel/`。linked worktree 里
         该命令返回主树 .git 的绝对路径，主树里返回相对路径（相对 cwd），
         两者都按脚本所在目录解析；
      3. 兜底：脚本自身树（保持旧行为，非 git 环境不炸）。
    """
    env = os.environ.get("ITSM_PARALLEL_LEDGER")
    if env:
        return Path(env)
    tree = script_tree_root(script_file)
    script_dir = Path(script_file).resolve().parent
    try:
        r = subprocess.run(
            ["git", "rev-parse", "--git-common-dir"],
            cwd=script_dir, text=True, capture_output=True, check=True, timeout=10,
        )
        common = Path(r.stdout.strip())
        if not common.is_absolute():
            common = script_dir / common
        common = common.resolve()
        if common.name == ".git" and common.is_dir():
            return common.parent / ".workbuddy" / "parallel"
    except Exception:
        pass
    return tree / ".workbuddy" / "parallel"


# ---------------------------------------------------------------------------
# 账本访问
# ---------------------------------------------------------------------------

def read_sessions(sessions_dir: Path) -> dict[str, dict]:
    out: dict[str, dict] = {}
    if not sessions_dir.exists():
        return out
    for p in sessions_dir.glob("*.json"):
        try:
            d = json.loads(p.read_text(encoding="utf-8"))
        except (json.JSONDecodeError, OSError):
            continue
        sid = d.get("id") or p.stem
        out[sid] = d
    return out


def session_claims(sessions: dict[str, dict], root: Path) -> dict[str, list[str]]:
    """汇总所有会话的有效认领（规范化 + 拆分逗号写法）。

    兼容旧账本：旧数据里可能存在逗号拼接的整串，这里统一拆开并规范化，
    否则历史冲突在检测视图里会凭空消失。
    """
    result: dict[str, list[str]] = {}
    for sid, d in sessions.items():
        raw = d.get("claims") or []
        for n in normalize_claims(raw, root):
            result.setdefault(n, []).append(sid)
    return result


def lease_state(session: dict, lease_seconds: int = DEFAULT_LEASE_SECONDS) -> str:
    """会话认领的租约状态：ACTIVE / EXPIRED / RELEASED。"""
    if session.get("released_at"):
        return "RELEASED"
    renewed = parse_iso(session.get("lease_renewed_at"))
    entered = parse_iso(session.get("entered_at"))
    ref = renewed or entered
    if ref is None:
        return "EXPIRED"
    if now() - ref > timedelta(seconds=lease_seconds):
        return "EXPIRED"
    return "ACTIVE"


def active_claims(
    sessions: dict[str, dict],
    root: Path,
    except_id: str = "",
    lease_seconds: int = DEFAULT_LEASE_SECONDS,
    include_expired: bool = False,
) -> dict[str, list[str]]:
    """返回「当前有效」的认领映射：路径 -> 认领者 id 列表。

    默认排除已释放与已过期的会话（过期认领可被回收，不应阻止后来者）。
    """
    result: dict[str, list[str]] = {}
    for sid, d in sessions.items():
        if sid == except_id:
            continue
        raw = d.get("claims") or []
        if not raw:
            continue
        state = lease_state(d, lease_seconds)
        if state == "RELEASED":
            continue
        if state == "EXPIRED" and not include_expired:
            continue
        for n in normalize_claims(raw, root):
            result.setdefault(n, []).append(sid)
    return result
