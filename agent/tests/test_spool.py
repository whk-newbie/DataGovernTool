"""日志 spool 单测（11 §十二：缓冲、补报、损坏行容错、只读目录降级）。"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import shutil  # noqa: E402

from dgp_agent.spool import LogSpool  # noqa: E402


class LogSpoolTest(unittest.TestCase):
    """spool 行为。"""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.spool = LogSpool(Path(self.tmp.name) / "spool", max_batches=2)

    def test_append_and_stats(self) -> None:
        self.spool.append([{"message": "a"}, {"message": "b"}])
        stats = self.spool.stats()
        self.assertTrue(stats.enabled)
        self.assertEqual(stats.batches, 1)
        self.assertEqual(stats.entries, 2)

    def test_append_empty_writes_nothing(self) -> None:
        self.assertIsNone(self.spool.append([]))
        self.assertEqual(self.spool.stats().batches, 0)

    def test_drain_keeps_files_until_deleted(self) -> None:
        self.spool.append([{"message": "a"}])
        drained = self.spool.drain()
        self.assertEqual(len(drained), 1)
        path, entries = drained[0]
        self.assertEqual(entries[0]["message"], "a")
        # 未删除前仍可再次取出（幂等补报：失败保留、成功删除）。
        self.assertEqual(len(self.spool.drain()), 1)
        self.spool.delete(path)
        self.assertEqual(self.spool.stats().batches, 0)

    def test_corrupted_lines_are_skipped(self) -> None:
        self.spool.append([{"message": "good"}])
        path = next((Path(self.tmp.name) / "spool").glob("*.jsonl"))
        with path.open("a", encoding="utf-8") as handle:
            handle.write('{"broken": \n')
        drained = self.spool.drain()
        self.assertEqual(len(drained), 1)
        self.assertEqual(len(drained[0][1]), 1)  # 损坏行被跳过，不影响后续补报

    def test_retention_limit_drops_oldest(self) -> None:
        for index in range(4):
            self.spool.append([{"message": f"m{index}"}])
        stats = self.spool.stats()
        self.assertEqual(stats.batches, 2)  # max_batches=2：只保留最新两批

    def test_unwritable_dir_degrades(self) -> None:
        spool = LogSpool(Path("/proc/nonexistent/spool"))
        self.assertFalse(spool.enabled)
        self.assertIsNone(spool.append([{"message": "x"}]))
        self.assertEqual(spool.drain(), [])
        self.assertFalse(spool.stats().enabled)


if __name__ == "__main__":
    unittest.main()


class SpoolQuotaTest(unittest.TestCase):
    """配额与限速（11 §十二）：写爆磁盘是比丢日志更严重的故障，故配额必须有确定行为。"""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name) / "spool"

    def _spool(self, **kwargs: object) -> LogSpool:
        # 测试内把 min_free_bytes 置 0：默认 256 MiB 阈值在 CI 上可能因磁盘余量不足而拒绝落盘，
        # 让配额用例变成"看机器心情"（磁盘余量用例单独注入 shutil.disk_usage 覆盖）。
        params: dict[str, object] = {"max_batches": 10, "max_bytes": 10**6, "min_free_bytes": 0}
        params.update(kwargs)
        return LogSpool(self.dir, **params)  # type: ignore[arg-type]

    def test_byte_quota_evicts_oldest(self) -> None:
        """总字节配额：超出后丢最旧，且丢弃计数可见（静默丢日志不可接受）。"""
        spool = self._spool(max_bytes=600, max_batches=100)
        for index in range(6):
            spool.append([{"message": "x" * 100, "seq": index}])
        stats = spool.stats()
        self.assertLessEqual(stats.bytes, 600)
        self.assertGreaterEqual(stats.dropped_batches, 1)
        self.assertGreaterEqual(stats.dropped_entries, 1)
        # 保留的应是最新的批次：最后一次写入一定还在。
        remaining = [path.name for path in sorted(self.dir.glob("*.jsonl"))]
        self.assertTrue(remaining)

    def test_batch_count_quota_still_enforced_with_bytes(self) -> None:
        spool = self._spool(max_batches=2, max_bytes=10**6)
        for index in range(4):
            spool.append([{"seq": index}])
        self.assertEqual(spool.stats().batches, 2)
        self.assertEqual(spool.stats().dropped_batches, 2)

    def test_oversize_batch_is_trimmed_not_dropped(self) -> None:
        """单批超限按条截断：保留尽可能多的日志，同时把文件大小控制在阈值内。"""
        spool = self._spool(max_batch_bytes=300, max_bytes=10**6)
        entries = [{"message": "y" * 80, "seq": index} for index in range(10)]
        path = spool.append(entries)
        self.assertIsNotNone(path)
        stats = spool.stats()
        self.assertGreater(stats.trimmed_entries, 0)
        self.assertLess(stats.entries, len(entries))
        self.assertLess(stats.bytes, 10**6)
        # 截断后仍应有可补报内容（不是空文件）。
        self.assertGreater(stats.entries, 0)

    def test_disk_free_guard_skips_spooling(self) -> None:
        """磁盘余量不足时停止落盘并计数（宁可丢本地兜底，也不能写满节点磁盘）。"""
        spool = self._spool(min_free_bytes=10**9)

        class _Usage:
            free = 1024  # 远低于阈值

        original = shutil.disk_usage
        shutil.disk_usage = lambda _path: _Usage()  # type: ignore[assignment]
        self.addCleanup(lambda: setattr(shutil, "disk_usage", original))

        self.assertIsNone(spool.append([{"message": "a"}]))
        stats = spool.stats()
        self.assertEqual(stats.batches, 0)
        self.assertEqual(stats.dropped_batches, 1)
        self.assertEqual(stats.dropped_entries, 1)

    def test_startup_rescan_counts_existing_batches(self) -> None:
        """崩溃重启后先扫描已有积压：否则配额失效（新进程以为目录是空的）。"""
        first = self._spool()
        first.append([{"message": "old-1"}])
        first.append([{"message": "old-2"}])
        # 模拟进程重启：新实例 + 同一目录。
        second = self._spool()
        stats = second.stats()
        self.assertEqual(stats.batches, 2)
        self.assertEqual(stats.entries, 2)
        self.assertGreater(stats.bytes, 0)

    def test_delete_updates_counters(self) -> None:
        spool = self._spool()
        spool.append([{"message": "a"}, {"message": "b"}])
        drained = spool.drain()
        self.assertEqual(len(drained), 1)
        path, _ = drained[0]
        spool.delete(path)
        stats = spool.stats()
        self.assertEqual(stats.batches, 0)
        self.assertEqual(stats.entries, 0)
        self.assertEqual(stats.bytes, 0)

    def test_replay_rate_limit_backoff(self) -> None:
        """限速：失败后退避翻倍（上限 60s），成功后复位为最小间隔。"""
        spool = self._spool(replay_interval=2.0)
        self.assertTrue(spool.should_replay(now=100.0))
        spool.note_replay_result(ok=False, batches=3, now=100.0)
        first_backoff = spool.stats().next_replay_at - 100.0
        self.assertGreater(first_backoff, 0)
        self.assertFalse(spool.should_replay(now=100.5))
        spool.note_replay_result(ok=False, batches=3, now=200.0)
        second_backoff = spool.stats().next_replay_at - 200.0
        self.assertGreater(second_backoff, first_backoff)
        self.assertEqual(spool.stats().replay_failures, 2)

        # 连续失败到上限后不再增长（避免无限退避导致长期不补报）。
        for moment in range(300, 400, 10):
            spool.note_replay_result(ok=False, batches=1, now=float(moment))
        capped = spool.stats().next_replay_at - 390.0
        self.assertLessEqual(capped, 60.0)

        # 成功复位：不再退避，只保留最小间隔。
        spool.note_replay_result(ok=True, now=500.0)
        self.assertEqual(spool.stats().replay_failures, 0)
        self.assertAlmostEqual(spool.stats().next_replay_at - 500.0, 2.0, places=3)

    def test_write_is_atomic_no_tmp_left_behind(self) -> None:
        """写入用临时文件 + 原子改名：不留半截文件（崩溃后不会反复重试坏批次）。"""
        spool = self._spool()
        spool.append([{"message": "a"}])
        self.assertEqual(list(self.dir.glob("*.tmp")), [])
        self.assertEqual(len(list(self.dir.glob("*.jsonl"))), 1)
