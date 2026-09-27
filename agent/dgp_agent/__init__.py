"""DGP Agent 运行时（M8；07-agent-multiprocess-runtime-design-revised.md）。

设计要点：
    - 只用标准库（离线环境可直接运行，无需 pip 安装依赖）；
    - 身份以凭证为准：注册得到 per-agent API Key，之后所有机器面请求带该凭证（16 §3.2）；
    - 任务闭环：心跳 → 领取（租约）→ 执行 → 提交结果（租约 + attempt 校验 + 幂等）；
    - 日志上报失败时落本地 spool，恢复后补报（11 §十二 本地缓冲）。
"""

__version__ = "0.1.0"
