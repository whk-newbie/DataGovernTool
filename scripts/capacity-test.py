#!/usr/bin/env python3
"""容量/性能基线压测（24 §五 SLO、§十七 容量基线）。

为什么自带实现：环境可能没有 wrk/ab/k6，也不希望为一次基线引入依赖；本脚本只用标准库，
按"登录一次 → 预热 → 并发压测 → 分位统计"的方式给出可复现的基线数字。

用法：
    scripts/capacity-test.py --base http://127.0.0.1:8080 --concurrency 8 --duration 20
    scripts/capacity-test.py --endpoint /api/v1/qc/rules --concurrency 16 --duration 30

退出码：0 通过（无 5xx 且各端点 p95 未超过 --p95-budget-ms）；1 未达标；2 环境不可用。
"""

from __future__ import annotations

import argparse
import json
import statistics
import sys
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field

# 默认压测端点：覆盖读多写少的典型业务面（列表类接口）。
DEFAULT_ENDPOINTS = [
    "/api/v1/jobs?page_size=20",
    "/api/v1/qc/rules?page_size=20",
    "/api/v1/batches?page_size=20",
    "/api/v1/assets?page_size=20",
]


@dataclass
class EndpointStat:
    """单端点统计。"""

    path: str
    latencies_ms: list[float] = field(default_factory=list)
    statuses: dict[int, int] = field(default_factory=dict)

    def record(self, status: int, elapsed_ms: float) -> None:
        self.latencies_ms.append(elapsed_ms)
        self.statuses[status] = self.statuses.get(status, 0) + 1

    def percentile(self, ratio: float) -> float:
        if not self.latencies_ms:
            return 0.0
        ordered = sorted(self.latencies_ms)
        index = min(int(len(ordered) * ratio), len(ordered) - 1)
        return ordered[index]

    def errors(self) -> int:
        return sum(count for status, count in self.statuses.items() if status >= 500)

    def report(self) -> dict[str, object]:
        return {
            "path": self.path,
            "requests": len(self.latencies_ms),
            "rps": round(len(self.latencies_ms) / max(self.duration_seconds, 0.001), 2)
            if hasattr(self, "duration_seconds")
            else 0,
            "p50_ms": round(self.percentile(0.50), 2),
            "p95_ms": round(self.percentile(0.95), 2),
            "p99_ms": round(self.percentile(0.99), 2),
            "max_ms": round(max(self.latencies_ms), 2) if self.latencies_ms else 0.0,
            "errors_5xx": self.errors(),
            "statuses": {str(key): value for key, value in sorted(self.statuses.items())},
        }


def login(base: str, username: str, password: str) -> str:
    """登录取令牌（压测只做一次，避免把登录本身计入业务面）。"""
    request = urllib.request.Request(
        f"{base.rstrip('/')}/api/v1/auth/login",
        data=json.dumps({"username": username, "password": password}).encode(),
        method="POST",
    )
    request.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(request, timeout=15) as response:
        envelope = json.loads(response.read().decode())
    return envelope["data"]["tokens"]["access_token"]


def worker(base: str, token: str, endpoints: list[str], deadline: float,
           stats: dict[str, EndpointStat], lock: threading.Lock) -> None:
    """压测线程：轮转端点直到截止时间。"""
    index = 0
    while time.monotonic() < deadline:
        path = endpoints[index % len(endpoints)]
        index += 1
        request = urllib.request.Request(f"{base.rstrip('/')}{path}")
        request.add_header("Authorization", f"Bearer {token}")
        started = time.perf_counter()
        status = 0
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                response.read()
                status = response.status
        except urllib.error.HTTPError as error:
            error.read()
            status = error.code
        except Exception:  # noqa: BLE001（网络异常统一记为 0）
            status = 0
        elapsed_ms = (time.perf_counter() - started) * 1000
        with lock:
            stats[path].record(status, elapsed_ms)


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="DGP 容量/性能基线压测（标准库实现）")
    parser.add_argument("--base", default="http://127.0.0.1:8080")
    parser.add_argument("--endpoint", action="append", default=None,
                        help="压测端点（可多次指定；默认读多写少的列表接口）")
    parser.add_argument("--concurrency", type=int, default=8)
    parser.add_argument("--duration", type=int, default=20, help="压测时长（秒）")
    parser.add_argument("--warmup", type=int, default=3, help="预热秒数（不计入统计）")
    parser.add_argument("--p95-budget-ms", type=float, default=500.0,
                        help="p95 预算（毫秒）；超过即未达标（默认 500ms，生产按 24 §五 收紧）")
    parser.add_argument("--username", default="admin")
    parser.add_argument("--password", default="Admin@12345")
    parser.add_argument("--json", action="store_true", help="以 JSON 输出（便于留档比对）")
    args = parser.parse_args(argv)

    endpoints = args.endpoint or DEFAULT_ENDPOINTS
    try:
        token = login(args.base, args.username, args.password)
    except Exception as error:  # noqa: BLE001
        print(f"SKIP  后端不可用（{args.base}）：{error}", file=sys.stderr)
        return 2

    stats = {path: EndpointStat(path=path) for path in endpoints}
    lock = threading.Lock()

    # 预热：让连接池/缓存/编译计划就绪，避免把冷启动计入基线。
    if args.warmup > 0:
        warm_deadline = time.monotonic() + args.warmup
        worker(args.base, token, endpoints, warm_deadline, {path: EndpointStat(path) for path in endpoints}, lock)

    started = time.monotonic()
    deadline = started + args.duration
    threads = [
        threading.Thread(target=worker, args=(args.base, token, endpoints, deadline, stats, lock), daemon=True)
        for _ in range(max(args.concurrency, 1))
    ]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    elapsed = time.monotonic() - started

    reports = []
    for path in endpoints:
        stat = stats[path]
        stat.duration_seconds = elapsed  # type: ignore[attr-defined]
        reports.append(stat.report())

    total_requests = sum(item["requests"] for item in reports)  # type: ignore[misc]
    total_errors = sum(item["errors_5xx"] for item in reports)  # type: ignore[misc]
    worst_p95 = max((item["p95_ms"] for item in reports), default=0.0)  # type: ignore[arg-type]

    ok = total_errors == 0 and worst_p95 <= args.p95_budget_ms
    if args.json:
        # JSON 模式下只输出 JSON（含结论），便于管道解析与留档比对。
        print(json.dumps({
            "base": args.base, "concurrency": args.concurrency, "duration_seconds": round(elapsed, 2),
            "total_requests": total_requests, "rps": round(total_requests / max(elapsed, 0.001), 2),
            "errors_5xx": total_errors, "worst_p95_ms": worst_p95, "p95_budget_ms": args.p95_budget_ms,
            "passed": ok, "endpoints": reports,
        }, ensure_ascii=False, indent=2))
        return 0 if ok else 1
    else:
        print(f"压测：{args.base}  并发={args.concurrency}  时长={elapsed:.1f}s  "
              f"总请求={total_requests}  吞吐={total_requests / max(elapsed, 0.001):.1f} req/s")
        print(f"{'端点':<34}{'请求':>7}{'p50':>9}{'p95':>9}{'p99':>9}{'max':>9}{'5xx':>6}")
        for item in reports:
            print(f"{item['path']:<34}{item['requests']:>7}{item['p50_ms']:>9}{item['p95_ms']:>9}"
                  f"{item['p99_ms']:>9}{item['max_ms']:>9}{item['errors_5xx']:>6}")

    print(f"{'PASS' if ok else 'FAIL'}  5xx={total_errors}  最差 p95={worst_p95}ms（预算 {args.p95_budget_ms}ms）")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
