#!/usr/bin/env bash
# 提交信息校验：Conventional Commits（英文 type/scope + 中文简述）
# 用法：由 pre-commit 的 commit-msg 阶段调用，参数为提交信息文件路径
# 规范见 30-development-plan.md §3.2
set -euo pipefail

msg_file="${1:?用法: check_commit_msg.sh <commit-msg-file>}"
first_line="$(head -n 1 "$msg_file")"

# 允许合并/回滚类自动信息
if [[ "$first_line" =~ ^(Merge|Revert)\  ]]; then
  exit 0
fi

pattern='^(feat|fix|refactor|perf|test|docs|build|ci|chore|revert)\(([a-z0-9/_-]+)\): .{2,}$'
if [[ ! "$first_line" =~ $pattern ]]; then
  echo "✖ 提交信息不符合规范：$first_line"
  echo "  格式：<type>(<scope>): <简述>"
  echo "  type  : feat|fix|refactor|perf|test|docs|build|ci|chore|revert"
  echo "  scope : backend/auth | backend/task | frontend/... | agent | deploy | docs"
  echo "  示例  : feat(backend/task): 实现 claim 单任务领取与 attempt 自增"
  exit 1
fi

# 简述长度限制，避免一行提交塞入过多内容
if [[ ${#first_line} -gt 100 ]]; then
  echo "✖ 提交信息首行过长（>100 字符）：${#first_line}"
  exit 1
fi
