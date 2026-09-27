"""本地日志 spool（11 §十二：后端不可用时的本地缓冲与恢复补报）。

形态：每个批次一个 JSONL 文件（`<spool_dir>/<timestamp>-<seq>.jsonl`），补报成功后删除文件。
上限：最多保留 `spool_max_batches` 个批次，超出时丢弃最旧的（避免磁盘无限增长）。
"""

from __future__ import annotations

import json
import logging
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any


logger = logging.getLogger("dgp_agent.spool")


@dataclass
class SpoolStats:
    """spool 现状。"""

    batches: int
    entries: int
    # enabled=false 表示 spool 目录不可用（只读根文件系统/权限不足），此时日志仅记本地日志。
    enabled: bool = True


class LogSpool:
    """日志本地缓冲。"""

    def __init__(self, spool_dir: Path, max_batches: int = 200) -> None:
        self.spool_dir = Path(spool_dir)
        self.max_batches = max_batches
        self._seq = 0
        self.enabled = True
        try:
            self.spool_dir.mkdir(parents=True, exist_ok=True)
        except OSError as error:
            # 目录不可写（只读根文件系统、权限不足等）不应让 Agent 启动失败：
            # 降级为"不落盘"，日志上报失败时只记本地日志并告警（11 §十二 的可用性下限）。
            self.enabled = False
            logger.warning("日志 spool 目录不可用，降级为不落盘：%s（%s）", self.spool_dir, error)

    def _next_path(self) -> Path:
        self._seq += 1
        stamp = time.strftime("%Y%m%dT%H%M%S", time.gmtime())
        return self.spool_dir / f"{stamp}-{self._seq:04d}.jsonl"

    def append(self, entries: list[dict[str, Any]]) -> Path | None:
        """写入一个批次；空列表不落盘。"""
        if not entries or not self.enabled:
            return None
        path = self._next_path()
        with path.open("w", encoding="utf-8") as handle:
            for entry in entries:
                handle.write(json.dumps(entry, ensure_ascii=False) + "\n")
        self._enforce_limit()
        return path

    def _enforce_limit(self) -> None:
        if not self.enabled:
            return
        batches = sorted(self.spool_dir.glob("*.jsonl"))
        if len(batches) <= self.max_batches:
            return
        for path in batches[: len(batches) - self.max_batches]:
            path.unlink(missing_ok=True)

    def drain(self, limit: int = 10) -> list[tuple[Path, list[dict[str, Any]]]]:
        """按时间顺序取出待补报批次（**不删除**，由调用方在成功后 delete）。"""
        result: list[tuple[Path, list[dict[str, Any]]]] = []
        if not self.enabled:
            return result
        for path in sorted(self.spool_dir.glob("*.jsonl"))[:limit]:
            entries: list[dict[str, Any]] = []
            with path.open("r", encoding="utf-8") as handle:
                for line in handle:
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        parsed = json.loads(line)
                    except json.JSONDecodeError:
                        # 半截写入（进程被杀）时跳过损坏行，不阻塞后续补报。
                        continue
                    if isinstance(parsed, dict):
                        entries.append(parsed)
            result.append((path, entries))
        return result

    def delete(self, path: Path) -> None:
        """补报成功后删除批次。"""
        Path(path).unlink(missing_ok=True)

    def stats(self) -> SpoolStats:
        """统计当前积压（批次/条目），用于心跳与日志展示。"""
        if not self.enabled:
            return SpoolStats(batches=0, entries=0, enabled=False)
        batches = sorted(self.spool_dir.glob("*.jsonl"))
        entries = 0
        for path in batches:
            with path.open("r", encoding="utf-8") as handle:
                entries += sum(1 for line in handle if line.strip())
        return SpoolStats(batches=len(batches), entries=entries, enabled=True)
