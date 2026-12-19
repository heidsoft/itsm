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


if __name__ == "__main__":
    unittest.main(verbosity=2)
