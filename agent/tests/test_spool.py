"""日志 spool 单测（11 §十二：缓冲、补报、损坏行容错、只读目录降级）。"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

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
