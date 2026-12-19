#!/usr/bin/env python3
"""认领互斥回归测试（V6.3 §4）。

覆盖九个维度：
  1. 原子认领（并发 enter 同一文件，只有一个成功）
  2. 文件锁（跨进程互斥）
  3. 路径规范化
  4. 文件与目录认领重叠
  5. Agent 身份（会话 id 隔离）
  6. 租约
  7. 心跳
  8. 过期回收
  9. 任务释放
  10. 并发冲突拒绝
  11. 逗号写法拆分（V6.3 §4 要求复核的根因）
  12. --force-reclaim 强制回收与审计留痕（验证点 8：异常退出租约安全回收）
  13. 锁文件在 TOCTOU 窗口消失时重试而非崩溃（并发 enter 败者必须收到冲突信息）
  14. 跨 worktree 共享账本（验证点 9：主树 + 独立 worktree 真实进程验证）
  15. check 对「未认领的暂存修改」FAIL（验证点 2 的提交侧兜底）
  16. Claude Code PreToolUse hook 真实执行（验证点 2/3 的工具层强制，
      含 strict 模式与目录认领覆盖）

判别力要求：每条用例必须能真实失败。用例全部走 `claims.py` 的真实实现，
不使用复刻逻辑；断言用 `unittest`，不引入额外依赖。
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from datetime import timedelta
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
import claims as claimlib  # noqa: E402

# 与被测脚本同源的租约时长。
LEASE = claimlib.DEFAULT_LEASE_SECONDS


class TestClaimSplitAndNormalize(unittest.TestCase):
    """维度 3（路径规范化）+ §4 根因（逗号写法）。"""

    def test_split_claim_args_splits_comma_written_form(self):
        # 旧实现把 "--claim a,b,c" 整体当成一个字面路径存进账本，
        # 冲突检测永远匹配不到真实文件。
        got = claimlib.split_claim_args(["docs/a.md,docs/b.md", "docs/c.md"])
        self.assertEqual(got, ["docs/a.md", "docs/b.md", "docs/c.md"])

    def test_split_claim_args_dedupes_preserving_order(self):
        got = claimlib.split_claim_args(["b", "a", "b", "a"])
        self.assertEqual(got, ["b", "a"])

    def test_normalize_path_collapses_dot_and_dotdot(self):
        root = Path("/repo")
        self.assertEqual(claimlib.normalize_path("docs/x.md", root), "docs/x.md")
        self.assertEqual(claimlib.normalize_path("./docs/x.md", root), "docs/x.md")
        self.assertEqual(claimlib.normalize_path("docs/../docs/x.md", root), "docs/x.md")
        self.assertEqual(claimlib.normalize_path("docs\\x.md", root), "docs/x.md")

    def test_normalize_path_outside_root_kept_as_is(self):
        root = Path("/repo")
        self.assertEqual(claimlib.normalize_path("/etc/passwd", root), "/etc/passwd")

    def test_normalize_claims_dedupes_after_normalization(self):
        root = Path("/repo")
        got = claimlib.normalize_claims(["docs/x.md", "./docs/x.md"], root)
        self.assertEqual(got, ["docs/x.md"])


class TestOverlapDetection(unittest.TestCase):
    """维度 4（文件与目录认领重叠）。"""

    def test_same_path_overlaps(self):
        self.assertTrue(claimlib.paths_overlap("docs/x.md", "docs/x.md"))

    def test_dir_claim_covers_file_inside(self):
        self.assertTrue(claimlib.paths_overlap("docs/x.md", "docs/"))

    def test_file_claim_inside_dir_also_overlaps(self):
        self.assertTrue(claimlib.paths_overlap("docs/", "docs/x.md"))

    def test_nested_dir_overlaps(self):
        self.assertTrue(claimlib.paths_overlap("docs/", "docs/changelog/"))

    def test_sibling_paths_do_not_overlap(self):
        self.assertFalse(claimlib.paths_overlap("docs/a.md", "docs/b.md"))

    def test_prefix_without_slash_does_not_overlap(self):
        # "docs" 与 "docs-extra/x.md" 不是同一目录，必须不判为重叠。
        self.assertFalse(claimlib.paths_overlap("docs/", "docs-extra/x.md"))

    def test_find_conflicts_reports_owner_ids(self):
        others = {"docs/x.md": ["agent-a", "agent-b"]}
        hits = claimlib.find_conflicts(["docs/x.md"], others)
        self.assertEqual(len(hits), 1)
        mine, other, owners = hits[0]
        self.assertEqual(mine, "docs/x.md")
        self.assertEqual(other, "docs/x.md")
        self.assertEqual(owners, ["agent-a", "agent-b"])

    def test_find_conflicts_empty_when_no_overlap(self):
        others = {"docs/x.md": ["agent-a"]}
        self.assertEqual(claimlib.find_conflicts(["docs/y.md"], others), [])


class TestLeaseLifecycle(unittest.TestCase):
    """维度 6/7/8/9：租约、心跳、过期回收、任务释放。"""

    def _session(self, entered_at=None, renewed_at=None, released_at=None):
        return {
            "id": "s1",
            "entered_at": entered_at or claimlib.iso(),
            "lease_renewed_at": renewed_at,
            "released_at": released_at,
            "claims": ["docs/x.md"],
        }

    def test_fresh_session_is_active(self):
        self.assertEqual(claimlib.lease_state(self._session()), "ACTIVE")

    def test_session_older_than_lease_is_expired(self):
        old = claimlib.iso(claimlib.now() - timedelta(seconds=LEASE + 60))
        self.assertEqual(claimlib.lease_state(self._session(entered_at=old)), "EXPIRED")

    def test_renewal_keeps_session_active(self):
        old = claimlib.iso(claimlib.now() - timedelta(seconds=LEASE + 60))
        renewed = claimlib.iso()
        s = self._session(entered_at=old, renewed_at=renewed)
        self.assertEqual(claimlib.lease_state(s), "ACTIVE")

    def test_released_session_is_released(self):
        s = self._session(released_at=claimlib.iso())
        self.assertEqual(claimlib.lease_state(s), "RELEASED")

    def test_active_claims_excludes_expired_sessions(self):
        root = Path("/repo")
        old = claimlib.iso(claimlib.now() - timedelta(seconds=LEASE + 60))
        sessions = {"stale": self._session(entered_at=old)}
        got = claimlib.active_claims(sessions, root, lease_seconds=LEASE)
        self.assertEqual(got, {})

    def test_active_claims_includes_expired_when_requested(self):
        root = Path("/repo")
        old = claimlib.iso(claimlib.now() - timedelta(seconds=LEASE + 60))
        sessions = {"stale": self._session(entered_at=old)}
        got = claimlib.active_claims(sessions, root, lease_seconds=LEASE, include_expired=True)
        self.assertIn("docs/x.md", got)

    def test_active_claims_excludes_released_sessions(self):
        root = Path("/repo")
        sessions = {"done": self._session(released_at=claimlib.iso())}
        got = claimlib.active_claims(sessions, root, lease_seconds=LEASE)
        self.assertEqual(got, {})

    def test_active_claims_splits_legacy_comma_claims(self):
        # 旧账本里逗号拼接的整串必须在检测视图中还原成独立路径，
        # 否则历史冲突会凭空消失。
        root = Path("/repo")
        sessions = {"legacy": {"id": "legacy", "entered_at": claimlib.iso(),
                               "claims": ["docs/a.md,docs/b.md"]}}
        got = claimlib.active_claims(sessions, root, lease_seconds=LEASE)
        self.assertIn("docs/a.md", got)
        self.assertIn("docs/b.md", got)


class TestFileLock(unittest.TestCase):
    """维度 2：文件锁（跨进程互斥）。"""

    def test_lock_is_exclusive_across_processes(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock_path = Path(tmp) / "claims.lock"
            # 子进程持锁 1.2s；父进程必须在它释放后才能拿到。
            script = (
                "import sys, time; sys.path.insert(0, %r); import claims; "
                "lock = claims.FileLock(__import__('pathlib').Path(%r), timeout=20); "
                "lock.__enter__(); print('held', flush=True); time.sleep(1.2)"
                % (str(Path(__file__).resolve().parent.parent), str(lock_path))
            )
            child = subprocess.Popen([sys.executable, "-c", script],
                                     stdout=subprocess.PIPE, text=True)
            try:
                self.assertEqual(child.stdout.readline().strip(), "held")
                t0 = time.monotonic()
                with claimlib.FileLock(lock_path, timeout=20):
                    waited = time.monotonic() - t0
                # 必须在子进程释放之后才拿到锁（而不是立刻拿到）。
                self.assertGreater(waited, 0.5,
                                   "父进程在子进程持锁期间就拿到了锁 —— 互斥失效")
            finally:
                child.wait(timeout=20)

    def test_lock_timeout_raises_claim_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock_path = Path(tmp) / "claims.lock"
            script = (
                "import sys, time; sys.path.insert(0, %r); import claims; "
                "lock = claims.FileLock(__import__('pathlib').Path(%r), timeout=20); "
                "lock.__enter__(); print('held', flush=True); time.sleep(5)"
                % (str(Path(__file__).resolve().parent.parent), str(lock_path))
            )
            child = subprocess.Popen([sys.executable, "-c", script],
                                     stdout=subprocess.PIPE, text=True)
            try:
                self.assertEqual(child.stdout.readline().strip(), "held")
                with self.assertRaises(claimlib.ClaimError):
                    claimlib.FileLock(lock_path, timeout=0.3).__enter__()
            finally:
                child.kill()
                child.wait(timeout=20)


class TestSessionLedgerEnterMutualExclusion(unittest.TestCase):
    """维度 1/5/10：enter 阶段的原子互斥、Agent 身份隔离、冲突拒绝。

    走真实 CLI（session-ledger.py），不复刻逻辑。
    """

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = Path(self.tmp.name)
        (self.repo / "scripts" / "parallel").mkdir(parents=True)
        (self.repo / ".workbuddy" / "parallel" / "sessions").mkdir(parents=True)
        # 复制被测脚本到临时仓库（脚本用 __file__ 推导 ROOT）
        src = Path(__file__).resolve().parent.parent
        for name in ("session-ledger.py", "claims.py"):
            (self.repo / "scripts" / "parallel" / name).write_text(
                (src / name).read_text(encoding="utf-8"), encoding="utf-8")
        self.script = self.repo / "scripts" / "parallel" / "session-ledger.py"
        # 账本会记录 HEAD / origin_main —— 夹具必须是真实 git 仓库。
        env = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null"}
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.repo)], check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.email", "t@example.com"],
                       check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.name", "T"], check=True, env=env)
        (self.repo / "README.md").write_text("fixture\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(self.repo), "add", "-A"], check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "commit", "-q", "-m", "fixture"], check=True, env=env)

    def tearDown(self):
        self.tmp.cleanup()

    def _run(self, *args, expect_ok=True):
        r = subprocess.run([sys.executable, str(self.script), *args],
                           cwd=self.repo, capture_output=True, text=True)
        if expect_ok:
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        return r

    def test_enter_succeeds_when_no_conflict(self):
        r = self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        self.assertIn("已记账", r.stdout)

    def test_enter_rejects_conflicting_claim(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/a.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("认领冲突", r.stdout)
        self.assertIn("agent-a", r.stdout)

    def test_enter_accepts_non_overlapping_claim(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/b.md")
        self.assertIn("已记账", r.stdout)

    def test_enter_rejects_dir_vs_file_overlap(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/")
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/x.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("认领冲突", r.stdout)

    def test_enter_rejects_normalized_same_file(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("enter", "--id", "agent-b", "--claim", "./docs/a.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("认领冲突", r.stdout)

    def test_enter_splits_comma_form_and_detects_conflict(self):
        # 这是 §4 要求复核的根因：旧实现把 "a,b" 当一个字面路径，
        # 于是 agent-b 认领 "a" 不会被识别为冲突。
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md,docs/b.md")
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/a.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("认领冲突", r.stdout)

    def test_enter_is_reentrant_for_same_session_id(self):
        # 同一 Agent 重入自己的会话不应自我冲突。
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        self.assertIn("已记账", r.stdout)

    def test_release_frees_claim_for_next_agent(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("release", "--id", "agent-a")
        self.assertIn("释放", r.stdout)
        r2 = self._run("enter", "--id", "agent-b", "--claim", "docs/a.md")
        self.assertIn("已记账", r2.stdout)

    def test_release_partial_keeps_other_claims(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md", "--claim", "docs/b.md")
        self._run("release", "--id", "agent-a", "--claim", "docs/a.md")
        # docs/b.md 仍被持有 → 另一个 Agent 认领它应被拒。
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/b.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        # docs/a.md 已释放 → 可以认领。
        r2 = self._run("enter", "--id", "agent-c", "--claim", "docs/a.md")
        self.assertIn("已记账", r2.stdout)

    def test_heartbeat_renews_lease(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        r = self._run("heartbeat", "--id", "agent-a")
        self.assertIn("续租", r.stdout)

    def test_heartbeat_on_released_session_fails(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        self._run("release", "--id", "agent-a")
        r = self._run("heartbeat", "--id", "agent-a", expect_ok=False)
        self.assertEqual(r.returncode, 1)

    def test_concurrent_enters_same_file_only_one_wins(self):
        # 维度 1/10：并发认领同一文件，只能有一个成功。
        procs = []
        for i in range(4):
            procs.append(subprocess.Popen(
                [sys.executable, str(self.script), "enter", "--id", f"agent-{i}",
                 "--claim", "docs/hot.md"],
                cwd=self.repo, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True))
        results = []
        for p in procs:
            out, err = p.communicate(timeout=60)
            results.append((p.returncode, out, err))
        winners = [r for r in results if r[0] == 0]
        losers = [r for r in results if r[0] != 0]
        self.assertEqual(len(winners), 1, f"应恰好 1 个成功，实际 {len(winners)}: {results}")
        self.assertEqual(len(losers), 3)
        for _, out, _ in losers:
            self.assertIn("认领冲突", out)
            # 冲突信息必须点名持有者，便于人工判断该找谁协调。
            self.assertRegex(out, r"agent-\d")

    def test_status_shows_normalized_claims(self):
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md,docs/b.md")
        r = self._run("status")
        self.assertIn("docs/a.md", r.stdout)
        self.assertIn("docs/b.md", r.stdout)
        self.assertNotIn("docs/a.md,docs/b.md", r.stdout)

    def test_check_fails_on_unclaimed_staged_file(self):
        # 治理验证点 2 的提交侧兜底：暂存文件必须被本会话认领覆盖。
        self._run("enter", "--id", "agent-a")  # 登记身份但没有认领
        (self.repo / "new_file.md").write_text("x\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(self.repo), "add", "new_file.md"], check=True)
        r = self._run("check", "--id", "agent-a", expect_ok=False)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("未认领修改", r.stdout)
        self.assertIn("new_file.md", r.stdout)

    def test_check_passes_when_staged_file_claimed(self):
        self._run("enter", "--id", "agent-a", "--claim", "new_file.md")
        (self.repo / "new_file.md").write_text("x\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(self.repo), "add", "new_file.md"], check=True)
        r = self._run("check", "--id", "agent-a", "--commit")
        self.assertIn("PASS", r.stdout)
        self.assertNotIn("未认领修改", r.stdout)

    def test_force_reclaim_takes_over_only_overlapping_claims(self):
        # 验证点 8：异常退出后的租约必须能够安全回收 —— --force-reclaim
        # 接管冲突持有者的重叠认领，但保留其不重叠的认领（部分释放）。
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md", "--claim", "docs/g.md")
        r = self._run("enter", "--id", "agent-b", "--claim", "docs/a.md", "--force-reclaim")
        self.assertIn("FORCE-RECLAIM", r.stdout)
        self.assertIn("agent-a", r.stdout)
        # docs/a.md 已归 agent-b：第三方再认领必须被拒且点名 agent-b。
        r = self._run("enter", "--id", "agent-c", "--claim", "docs/a.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("认领冲突", r.stdout)
        self.assertIn("agent-b", r.stdout)
        # docs/g.md 仍归 agent-a（未被误回收）。
        r = self._run("enter", "--id", "agent-c", "--claim", "docs/g.md", expect_ok=False)
        self.assertEqual(r.returncode, 1)
        self.assertIn("agent-a", r.stdout)

    def test_force_reclaim_writes_audit_fields(self):
        # 接管必须留痕：reclaimed_by / reclaimed_at 写进被回收方账本。
        self._run("enter", "--id", "agent-a", "--claim", "docs/a.md")
        self._run("enter", "--id", "agent-b", "--claim", "docs/a.md", "--force-reclaim")
        ledger = claimlib.shared_ledger_dir(self.script)
        od = json.loads((ledger / "sessions" / "agent-a.json").read_text(encoding="utf-8"))
        self.assertEqual(od.get("reclaimed_by"), "agent-b")
        self.assertTrue(od.get("reclaimed_at"))
        self.assertEqual(od.get("claims"), [])

    def test_lock_file_vanished_in_fallback_window_retries_not_crash(self):
        # TOCTOU 回归：O_EXCL 报「已存在」后、fallback open 前锁文件被持有者
        # unlink（__exit__ 的清理窗口）。旧实现把 FileNotFoundError 抛给败者
        # （traceback 而非「认领冲突」）。此处确定性注入该窗口。
        from unittest import mock
        with tempfile.TemporaryDirectory() as tmp:
            lock_path = Path(tmp) / "claims.lock"
            lock_path.write_text("stale\n", encoding="utf-8")
            real_open = os.open
            fired = {"n": 0}

            def flaky_open(path, flags, *args, **kwargs):
                # 只拦截锁文件的 fallback open（无 O_CREAT）第一次调用。
                if (flags & os.O_CREAT) == 0 and str(path).endswith("claims.lock") and fired["n"] == 0:
                    fired["n"] += 1
                    raise FileNotFoundError(2, "No such file or directory", str(path))
                return real_open(path, flags, *args, **kwargs)

            with mock.patch.object(claimlib.os, "open", flaky_open):
                with claimlib.FileLock(lock_path, timeout=5):
                    pass  # 必须重试成功，而不是抛 FileNotFoundError
            self.assertEqual(fired["n"], 1, "竞态窗口未被触发，本用例无判别力")


class TestSharedLedgerAcrossWorktrees(unittest.TestCase):
    """验证点 9：不同 worktree 必须共享同一有效认领状态。

    旧实现 `LEDGER = Path(__file__).parents[2]/.workbuddy/parallel` 是
    per-worktree 的 —— 每棵树独立维护锁与认领记录，worktree A 的认领对
    worktree B 完全不可见。本类用「主树 + 独立 worktree 检出 + 独立进程」
    做真实并发验证：两边读写同一份账本。
    """

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.repo = self.root / "main"
        (self.repo / "scripts" / "parallel").mkdir(parents=True)
        src = Path(__file__).resolve().parent.parent
        for name in ("session-ledger.py", "claims.py"):
            (self.repo / "scripts" / "parallel" / name).write_text(
                (src / name).read_text(encoding="utf-8"), encoding="utf-8")
        self.env = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null",
                    "GIT_CONFIG_SYSTEM": "/dev/null"}
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.repo)],
                       check=True, env=self.env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.email", "t@example.com"],
                       check=True, env=self.env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.name", "T"],
                       check=True, env=self.env)
        (self.repo / "README.md").write_text("fixture\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(self.repo), "add", "-A"], check=True, env=self.env)
        subprocess.run(["git", "-C", str(self.repo), "commit", "-q", "-m", "fixture"],
                       check=True, env=self.env)
        # 第二棵独立 worktree（独立目录、独立检出、独立进程执行）。
        self.wt = self.root / "wt2"
        subprocess.run(["git", "-C", str(self.repo), "worktree", "add", "-q",
                        "-b", "wt2", str(self.wt)], check=True, env=self.env)
        self.main_script = self.repo / "scripts" / "parallel" / "session-ledger.py"
        self.wt_script = self.wt / "scripts" / "parallel" / "session-ledger.py"
        self.assertTrue(self.wt_script.exists(), "worktree 检出缺少被测脚本")

    def tearDown(self):
        self.tmp.cleanup()

    def _run(self, script, cwd, *args, expect_ok=True):
        r = subprocess.run([sys.executable, str(script), *args], cwd=str(cwd),
                           capture_output=True, text=True, env=self.env)
        if expect_ok:
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        return r

    def test_both_worktrees_resolve_same_ledger_dir(self):
        # 前提断言：两棵树的脚本解析出同一账本目录。
        src = str(Path(__file__).resolve().parent.parent)
        code = (
            "import sys; sys.path.insert(0, %r); import claims; "
            "a = claims.shared_ledger_dir(%r); b = claims.shared_ledger_dir(%r); "
            "print(a); print(b); sys.exit(0 if a == b else 1)"
            % (src, str(self.main_script), str(self.wt_script))
        )
        r = subprocess.run([sys.executable, "-c", code], cwd=str(self.wt),
                           capture_output=True, text=True, env=self.env)
        self.assertEqual(r.returncode, 0,
                         f"两棵树解析出不同账本：{r.stdout}{r.stderr}")

    def test_claim_in_main_rejects_enter_in_worktree(self):
        self._run(self.main_script, self.repo,
                  "enter", "--id", "agent-main", "--claim", "docs/a.md")
        r = self._run(self.wt_script, self.wt,
                      "enter", "--id", "agent-wt", "--claim", "docs/a.md",
                      expect_ok=False)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("认领冲突", r.stdout)
        self.assertIn("agent-main", r.stdout)

    def test_claim_in_worktree_rejects_enter_in_main(self):
        # 反向同样成立：worktree 里的认领对主树可见。
        self._run(self.wt_script, self.wt,
                  "enter", "--id", "agent-wt", "--claim", "docs/b.md")
        r = self._run(self.main_script, self.repo,
                      "enter", "--id", "agent-main", "--claim", "docs/b.md",
                      expect_ok=False)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("认领冲突", r.stdout)
        self.assertIn("agent-wt", r.stdout)

    def test_status_visible_from_both_worktrees(self):
        self._run(self.main_script, self.repo,
                  "enter", "--id", "agent-main", "--claim", "docs/a.md")
        r = self._run(self.wt_script, self.wt, "status")
        self.assertIn("agent-main", r.stdout)
        self.assertIn("docs/a.md", r.stdout)

    def test_release_in_worktree_frees_claim_for_main(self):
        self._run(self.wt_script, self.wt,
                  "enter", "--id", "agent-wt", "--claim", "docs/b.md")
        self._run(self.wt_script, self.wt, "release", "--id", "agent-wt")
        r = self._run(self.main_script, self.repo,
                      "enter", "--id", "agent-main", "--claim", "docs/b.md")
        self.assertIn("已记账", r.stdout)


class TestPreToolUseClaimHook(unittest.TestCase):
    """工具层强制执行点：Claude Code PreToolUse hook（验证点 2/3）。

    走真实 hook 脚本（stdin JSON -> exit code），不复刻逻辑。
    """

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = Path(self.tmp.name)
        (self.repo / "scripts" / "parallel" / "hooks").mkdir(parents=True)
        src = Path(__file__).resolve().parent.parent
        for rel in ("session-ledger.py", "claims.py", "hooks/pretooluse_claim.py"):
            dst = self.repo / "scripts" / "parallel" / rel
            dst.write_text((src / rel).read_text(encoding="utf-8"), encoding="utf-8")
        self.script = self.repo / "scripts" / "parallel" / "session-ledger.py"
        self.hook = self.repo / "scripts" / "parallel" / "hooks" / "pretooluse_claim.py"
        env = self._env()
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.repo)], check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.email", "t@example.com"],
                       check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "config", "user.name", "T"],
                       check=True, env=env)
        (self.repo / "README.md").write_text("fixture\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(self.repo), "add", "-A"], check=True, env=env)
        subprocess.run(["git", "-C", str(self.repo), "commit", "-q", "-m", "fixture"],
                       check=True, env=env)

    def tearDown(self):
        self.tmp.cleanup()

    def _env(self, extra: dict | None = None) -> dict:
        env = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null",
               "GIT_CONFIG_SYSTEM": "/dev/null"}
        env.pop("ITSM_SESSION_ID", None)
        env.pop("ITSM_CLAIM_HOOK_STRICT", None)
        if extra:
            env.update(extra)
        return env

    def _enter(self, *args):
        r = subprocess.run([sys.executable, str(self.script), "enter", *args],
                           cwd=str(self.repo), capture_output=True, text=True,
                           env=self._env())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def _hook(self, rel_path, extra_env=None, tool="Write"):
        payload = json.dumps({
            "session_id": "claude-test",
            "tool_name": tool,
            "tool_input": {"file_path": str(self.repo / rel_path)},
            "cwd": str(self.repo),
        })
        return subprocess.run([sys.executable, str(self.hook)], input=payload,
                              capture_output=True, text=True, cwd=str(self.repo),
                              env=self._env(extra_env))

    def test_unclaimed_file_allowed_by_default(self):
        r = self._hook("docs/free.md")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_file_claimed_by_other_session_blocked(self):
        self._enter("--id", "agent-a", "--claim", "docs/x.md")
        r = self._hook("docs/x.md")
        self.assertEqual(r.returncode, 2, r.stdout + r.stderr)
        self.assertIn("agent-a", r.stderr)

    def test_owner_session_allowed(self):
        self._enter("--id", "agent-a", "--claim", "docs/x.md")
        r = self._hook("docs/x.md", extra_env={"ITSM_SESSION_ID": "agent-a"})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_strict_mode_blocks_unclaimed_file(self):
        # agent-enter.sh 启动的会话开启 strict：修改前必须认领。
        r = self._hook("docs/free.md", extra_env={"ITSM_CLAIM_HOOK_STRICT": "1"})
        self.assertEqual(r.returncode, 2, r.stdout + r.stderr)
        self.assertIn("未被本会话认领", r.stderr)

    def test_strict_mode_allows_own_claim(self):
        self._enter("--id", "agent-a", "--claim", "docs/x.md")
        r = self._hook("docs/x.md", extra_env={
            "ITSM_CLAIM_HOOK_STRICT": "1", "ITSM_SESSION_ID": "agent-a"})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_strict_dir_claim_covers_files_inside(self):
        # 目录认领覆盖其下文件（验证点 4 的 hook 侧同构）。
        self._enter("--id", "agent-a", "--claim", "docs/")
        r = self._hook("docs/deep/nested.md", extra_env={
            "ITSM_CLAIM_HOOK_STRICT": "1", "ITSM_SESSION_ID": "agent-a"})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_read_tools_never_blocked(self):
        self._enter("--id", "agent-a", "--claim", "docs/x.md")
        r = self._hook("docs/x.md", tool="Read")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
