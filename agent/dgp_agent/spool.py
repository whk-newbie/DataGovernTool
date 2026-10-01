"""本地日志 spool（11 §十二：后端不可用时的本地缓冲与恢复补报）。

形态：每个批次一个 JSONL 文件（`<spool_dir>/<时间戳>-<序号>.jsonl`），补报成功后删除。
写入用"临时文件 + 原子改名"，避免进程被杀留下半截批次被反复重试。

**配额与限速（本文件的两个核心约束）**：

1. 空间配额四道闸（防止 Agent 写爆节点磁盘——节点磁盘写满会连带影响同节点其它 Pod）：
   - `max_batches`：批次数上限；
   - `max_bytes`：spool 目录总字节上限；
   - `max_batch_bytes`：单批次上限（超限时**按条截断**并计数，而不是整批丢弃——
     保留尽可能多的日志，同时保证单文件可控）；
   - `min_free_bytes`：磁盘剩余空间下限，低于该值**停止落盘**并计数告警（宁可丢本地兜底，
     也不能把节点写满导致更严重的故障）。
   超出配额一律**丢最旧**（新日志价值高于旧日志：故障排查看的是最近一次运行）。

2. 补报限速：`should_replay()` + `note_replay_result()` 实现"间隔 + 指数退避"，
   后端不可用时不会每个心跳周期都重试（否则既打爆后端，也让 Agent 日志刷屏）。

所有丢弃/截断/跳过都进计数器（`SpoolStats`），随心跳上报——**静默丢日志是不可接受的**：
平台侧需要据此告警"某 Agent 的日志兜底已丢弃 N 批"（11 §五 链路可观测性）。
"""

from __future__ import annotations

import json
import logging
import os
import shutil
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

logger = logging.getLogger("dgp_agent.spool")

# 补报退避上限（秒）：连续失败时按 2 倍退避到该值后不再增长（11 §十二 指数退避）。
MAX_REPLAY_BACKOFF_SECONDS = 60.0


@dataclass
class SpoolStats:
    """spool 现状与生命周期计数（随心跳上报，便于平台侧告警）。"""

    batches: int = 0
    entries: int = 0
    bytes: int = 0
    # enabled=false 表示 spool 目录不可用（只读根文件系统/权限不足），此时日志仅记本地日志。
    enabled: bool = True
    # disabled_reason 说明降级原因（"目录不可写" / "磁盘余量不足"），用于日志与心跳排障。
    disabled_reason: str = ""
    # 累计丢弃（配额淘汰 / 磁盘余量不足跳过）与截断（单批超限）。
    dropped_batches: int = 0
    dropped_entries: int = 0
    trimmed_entries: int = 0
    # 连续补报失败次数与下次允许补报的时间（限速状态，便于心跳里看出"后端长期不可达"）。
    replay_failures: int = 0
    next_replay_at: float = 0.0
    extra: dict[str, Any] = field(default_factory=dict)


class LogSpool:
    """日志本地缓冲（配额 + 限速）。"""

    def __init__(
        self,
        spool_dir: Path,
        max_batches: int = 200,
        max_bytes: int = 64 * 1024 * 1024,
        max_batch_bytes: int = 4 * 1024 * 1024,
        min_free_bytes: int = 256 * 1024 * 1024,
        replay_interval: float = 5.0,
    ) -> None:
        self.spool_dir = Path(spool_dir)
        self.max_batches = max(1, int(max_batches))
        self.max_bytes = max(1, int(max_bytes))
        self.max_batch_bytes = max(1024, int(max_batch_bytes))
        self.min_free_bytes = max(0, int(min_free_bytes))
        self.replay_interval = max(0.0, float(replay_interval))

        self.enabled = True
        self.disabled_reason = ""
        self._seq = 0
        self._bytes = 0
        self._entries = 0
        self._dropped_batches = 0
        self._dropped_entries = 0
        self._trimmed_entries = 0
        self._replay_failures = 0
        self._next_replay_at = 0.0

        try:
            self.spool_dir.mkdir(parents=True, exist_ok=True)
        except OSError as error:
            # 目录不可写（只读根文件系统、权限不足等）不应让 Agent 启动失败：
            # 降级为"不落盘"，日志上报失败时只记本地日志并告警（11 §十二 的可用性下限）。
            self.enabled = False
            self.disabled_reason = f"目录不可写：{error}"
            logger.warning("日志 spool 目录不可用，降级为不落盘：%s（%s）", self.spool_dir, error)
            return
        # 启动扫描：进程崩溃/重启后目录里已有积压，必须先纳入计数（否则配额失效）。
        self.rescan()
        if self._bytes or self._entries:
            logger.info("spool 启动扫描：%s 批 / %s 条 / %s 字节", len(self._batch_paths()), self._entries, self._bytes)

    # ---------- 内部工具 ----------

    def _batch_paths(self) -> list[Path]:
        """按写入顺序（文件名即时间戳+序号）返回批次文件。"""
        return sorted(self.spool_dir.glob("*.jsonl"))

    def _free_bytes(self) -> int | None:
        """磁盘剩余字节（不可用时返回 None，表示不做余量判断）。"""
        try:
            return shutil.disk_usage(self.spool_dir).free
        except OSError:
            return None

    def _next_path(self) -> Path:
        self._seq += 1
        stamp = time.strftime("%Y%m%dT%H%M%S", time.gmtime())
        return self.spool_dir / f"{stamp}-{self._seq:04d}.jsonl"

    def _count_entries(self, path: Path) -> tuple[int, int]:
        """统计单文件（条数, 字节数）；损坏行按条数忽略（字节仍计入配额）。"""
        entries = 0
        try:
            size = path.stat().st_size
            with path.open("r", encoding="utf-8") as handle:
                entries = sum(1 for line in handle if line.strip())
        except OSError:
            return 0, 0
        return entries, size

    def rescan(self) -> None:
        """重新统计目录（启动时与外部改动后调用）。"""
        self._bytes = 0
        self._entries = 0
        for path in self._batch_paths():
            entries, size = self._count_entries(path)
            self._entries += entries
            self._bytes += size

    # ---------- 写入 ----------

    def append(self, entries: list[dict[str, Any]]) -> Path | None:
        """写入一个批次；返回落盘路径（未落盘时返回 None 并计数）。

        落盘条件（任一不满足则不落盘，计数器留痕）：
          1. 目录可用；2. 非空批次；3. 磁盘余量 ≥ min_free_bytes。
        单批次超过 max_batch_bytes 时**按条截断**（保留前 N 条），确保"大日志不撑爆单文件"。
        """
        if not entries or not self.enabled:
            return None
        free = self._free_bytes()
        if free is not None and free < self.min_free_bytes:
            self._dropped_batches += 1
            self._dropped_entries += len(entries)
            logger.warning("磁盘余量不足（剩余 %s 字节 < 阈值 %s），跳过落盘并丢弃 %s 条日志",
                           free, self.min_free_bytes, len(entries))
            return None

        payload, trimmed = self._encode(entries)
        if not payload:
            self._dropped_batches += 1
            self._dropped_entries += len(entries)
            return None
        self._trimmed_entries += trimmed

        path = self._next_path()
        tmp_path = path.with_suffix(".jsonl.tmp")
        try:
            with tmp_path.open("w", encoding="utf-8") as handle:
                handle.write(payload)
            os.replace(tmp_path, path)  # 原子改名：进程被杀不会留下半截批次
        except OSError as error:
            tmp_path.unlink(missing_ok=True)
            self._dropped_batches += 1
            self._dropped_entries += len(entries)
            logger.warning("写入 spool 失败，丢弃该批次（%s 条）：%s", len(entries), error)
            return None

        self._bytes += len(payload.encode("utf-8"))
        self._entries += len(entries) - trimmed
        self._enforce_quota()
        return path

    def _encode(self, entries: list[dict[str, Any]]) -> tuple[str, int]:
        """序列化为 JSONL；超单批上限时按条截断，返回 (文本, 截断条数)。"""
        lines: list[str] = []
        size = 0
        for index, entry in enumerate(entries):
            line = json.dumps(entry, ensure_ascii=False) + "\n"
            line_bytes = len(line.encode("utf-8"))
            if size + line_bytes > self.max_batch_bytes:
                return "".join(lines), len(entries) - index
            lines.append(line)
            size += line_bytes
        return "".join(lines), 0

    def _enforce_quota(self) -> None:
        """按"丢最旧"把 spool 压回配额内（批次数 + 总字节双约束）。"""
        if not self.enabled:
            return
        paths = self._batch_paths()
        while paths and (len(paths) > self.max_batches or self._bytes > self.max_bytes):
            oldest = paths.pop(0)
            entries, size = self._count_entries(oldest)
            oldest.unlink(missing_ok=True)
            self._bytes = max(self._bytes - size, 0)
            self._entries = max(self._entries - entries, 0)
            self._dropped_batches += 1
            self._dropped_entries += entries
            reason = "批次数" if len(paths) + 1 > self.max_batches else "总字节"
            logger.warning("spool 超出配额（%s），丢弃最旧批次 %s（%s 条 / %s 字节）",
                           reason, oldest.name, entries, size)

    # ---------- 补报 ----------

    def should_replay(self, now: float | None = None) -> bool:
        """是否允许尝试补报（间隔 + 指数退避限速，11 §十二）。"""
        if not self.enabled:
            return False
        moment = time.monotonic() if now is None else now
        return moment >= self._next_replay_at

    def note_replay_result(self, ok: bool, batches: int = 0, now: float | None = None) -> None:
        """记录一次补报结果，更新限速状态。

        成功 → 复位退避；失败 → 退避翻倍（上限 MAX_REPLAY_BACKOFF_SECONDS）。
        注意：失败**不删除**批次（磁盘是最后一道防线，宁可占空间也不能丢）。
        """
        moment = time.monotonic() if now is None else now
        if ok:
            self._replay_failures = 0
            self._next_replay_at = moment + self.replay_interval
            return
        self._replay_failures += 1
        backoff = min(self.replay_interval * (2 ** self._replay_failures), MAX_REPLAY_BACKOFF_SECONDS)
        self._next_replay_at = moment + backoff
        logger.warning("spool 补报失败 %s 次，下次补报延后 %.1fs（保留 %s 批）",
                       self._replay_failures, backoff, batches)

    def drain(self, limit: int = 10) -> list[tuple[Path, list[dict[str, Any]]]]:
        """按时间顺序取出待补报批次（**不删除**，由调用方在成功后 delete）。"""
        result: list[tuple[Path, list[dict[str, Any]]]] = []
        if not self.enabled:
            return result
        for path in self._batch_paths()[:limit]:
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
        """补报成功后删除批次（同步扣减计数，避免 stats 失真）。"""
        target = Path(path)
        entries, size = self._count_entries(target)
        target.unlink(missing_ok=True)
        self._bytes = max(self._bytes - size, 0)
        self._entries = max(self._entries - entries, 0)

    # ---------- 观测 ----------

    def stats(self) -> SpoolStats:
        """统计当前积压（批次/条目/字节 + 生命周期计数），用于心跳与日志展示。"""
        if not self.enabled:
            return SpoolStats(enabled=False, disabled_reason=self.disabled_reason,
                              dropped_batches=self._dropped_batches, dropped_entries=self._dropped_entries,
                              trimmed_entries=self._trimmed_entries)
        batches = self._batch_paths()
        return SpoolStats(
            batches=len(batches),
            entries=self._entries,
            bytes=self._bytes,
            enabled=True,
            dropped_batches=self._dropped_batches,
            dropped_entries=self._dropped_entries,
            trimmed_entries=self._trimmed_entries,
            replay_failures=self._replay_failures,
            next_replay_at=self._next_replay_at,
        )
