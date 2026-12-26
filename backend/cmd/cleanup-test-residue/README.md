# cleanup-test-residue

开发库集成测试残留清理工具（30 号“开发库测试残留清理”条目）。

集成测试会为每个测试资产创建 `capture_<asset_code>`（16 个 HASH 分区 + 2 条 RLS 策略 + `qc_scope` 视图），
此前不回收导致 dev 库累积约 2.4 万张 capture 关系 / 2760 条策略，默认 `max_locks_per_transaction` 下
写路径会报 `out of memory (SQLSTATE 53200)`。本工具按“明确的测试资产码规则”回收这些残留，并给集成测试
补了 `t.Cleanup` 回收钩子，后续不再累积。

## 用法

在仓库根目录：

```bash
# 默认 dry-run（只读）：列出将清理的对象、数量与样例
make cleanup-test-residue

# 真正执行：必须同时显式确认当前库名
make cleanup-test-residue APPLY=1 CONFIRM_DB=rpa_governance

# 自定义 DSN / 额外参数
DGP_TEST_DSN="postgres://app:app@localhost:5432/rpa_governance?sslmode=disable" \
  make cleanup-test-residue CLEANUP_ARGS="-sample 20 -show-sql"
```

等价地，在 `backend/` 下直接运行：

```bash
go run ./cmd/cleanup-test-residue                       # dry-run
go run ./cmd/cleanup-test-residue -apply -confirm-database=rpa_governance
go run ./cmd/cleanup-test-residue -prefix "it_,my_legacy_" -allow-any-suffix   # 人工复核后纳入旧残留
```

DSN 优先级：`-dsn` > `DGP_TEST_DSN` > 本地开发库默认值
`postgres://app:app@localhost:5432/rpa_governance?sslmode=disable`。

常用参数：

| 参数 | 说明 |
| --- | --- |
| `-apply` | 真正执行清理；默认 false（dry-run，只读） |
| `-confirm-database` | apply 必填，必须与 `SELECT current_database()` 完全一致 |
| `-prefix` | 逗号分隔的测试资产码前缀；默认使用 `internal/testresidue/rules.go` 的内置清单 |
| `-allow-any-suffix` | 不要求资产码以 `_<数字>` 结尾（仅用于人工复核后的旧残留） |
| `-sample` | 每类展示的样例数量（默认 10） |
| `-show-sql` | dry-run 时打印样例对象将执行的 SQL |
| `-allow-production` | 放行被判定为生产环境/生产库名的连接（默认拒绝） |
| `-allow-non-local` | 放行非本机 DSN 主机（默认仅允许 localhost / 127.0.0.1 / ::1 / Unix socket） |

## 识别规则（保守优先）

只清理满足以下全部条件的对象，**不按 `capture_` 前缀泛删**：

1. **资产码规则**：`data_assets.code` 命中显式测试前缀白名单，且默认以 `_<数字>` 结尾
   （`uniqueAssetCode` / `uniqueTestAssetCode` 的产物形态）。新测试统一使用 `it_` 前缀。
2. **结构规则**：`public.capture_<code>` 必须包含 15 §3.4 的全部治理列
   （`id`、`tenant_id`、`org_unit_id`、`capture_batch_id`、`source_system`、`source_record_id`、
   `data_contract_version`、`capture_task_result_id`、`content_hash`、`captured_at`、`created_at`、`updated_at`）。
3. **依赖规则**：除预期的 `qc_scope.capture_<code>` 视图外，不允许有其它视图依赖该 capture 表；
   `DROP` 语句一律不带 `CASCADE`，出现意外依赖会回滚当前对象而不是级联删除。
4. **孤立表附加规则**（无 `data_assets` 记录时）：必须同时满足测试前缀 + 规范治理列 +
   `relkind='p'`（HASH 分区父表）且有子分区。
5. **保护规则**：`is_system=true` 的资产、结构不符的表、有意外依赖视图的表一律跳过并在 dry-run 中列出。
   apply 前还会检测 `data_assets` / `data_contract_versions` 的外键子表是否超出工具白名单；若有新表，拒绝执行。

内置测试前缀（见 `internal/testresidue/rules.go`）：`it_`、`approval_asset_`、`fill_asset_`、`job_asset_`、`qccfg_asset_`、
`qc_asset_`、`qc_no_contract_`、`qc_scope_asset_`、`qc_unsafe_asset_`、`qc_unsealed_`、
`recheck_missing_`、`async_asset_`、`pkg_asset_`、`pkg_missing_`、`pkg_export_`、
`ver_asset_`、`ver_asset2_`。

## 清理顺序与事务

每个清理对象使用一个独立事务（失败即回滚当前对象，已提交对象保留；修复后可直接重跑，幂等）：

1. `DROP POLICY IF EXISTS`：显式删除父表上的 RLS 策略（`tenant_isolation*`）；
2. `DROP VIEW IF EXISTS qc_scope.capture_<code>`；
3. `DROP TABLE IF EXISTS public.capture_<code>`：HASH 子分区由 PostgreSQL 随父表自动删除；
4. 关联测试资产的元数据（按子表/关联表 → 资产本体的顺序）：
   `workflow_asset_bindings`、`tenant_asset_bindings`、`capture_batch_assets`、
   `data_asset_storage_bindings`、`capture_mapping_entries`/`capture_mapping_profile_versions`、
   `data_contract_version_fields`/`data_contract_versions`、`capture_record_refs`、
   `qc_template_asset_bindings`、`remediation_items`、`qc_issues`、`data_assets`。
   无 `data_assets` 记录的孤立测试码（孤立 capture 表/视图，或仅剩 `asset_code` 关联行的测试码）
   只删除最后四张 code-keyed 元数据表：`capture_record_refs`、`qc_template_asset_bindings`、
   `remediation_items`、`qc_issues`（`remediation_items` 先于 `qc_issues`），不触碰按资产 id 关联的表。

> 为什么不是一个大事务：dev 库曾有约 1380 个 capture 父表 × 17 个关系；单事务 DROP 会累计持有大量表锁，
> 再次触发 `max_locks_per_transaction` 的 53200。按对象提交既避免锁累积，也保证单点失败不影响已确认对象。

## apply 安全保护

- 默认 dry-run；只有显式 `-apply` 才写库。
- `-apply` 必须同时提供 `-confirm-database=<当前库名>`，且与实际连接库名完全一致。
- 环境变量 `DGP_ENV` / `APP_ENV` / `GO_ENV` / `ENVIRONMENT` 为生产、库名含 `prod`/`production` 时默认拒绝。
- DSN 主机必须是本机地址（`localhost` / `127.0.0.1` / `::1` / Unix socket），否则默认拒绝。
- 连接角色必须是超级用户或带 `BYPASSRLS`：多数表启用了 `FORCE RLS`，否则清理会静默删 0 行或看不到数据。
- apply 前会在事务内复核：资产 `id/code/is_system`、表结构、依赖视图、孤立残留的同名资产是否重新出现。

这些保护用于避免“把开发清理命令跑到生产连接上”，不能替代操作者对目标库的确认。
执行 apply 前请确认没有集成测试正在并发写同一库，并建议先做备份（`make backup`）。

## 明确不自动清理的边界

以下对象无法仅凭测试资产码安全归属，或属于共享配置/审计数据，工具**不会**自动删除：

- `capture_batches`、`business_batches`、`execution_batches`、`task_queue`、`task_results` 等批次/任务数据；
- `qc_runs`、`qc_summaries`、`qc_snapshots`、`qc_rule_versions`、`qc_template_versions` 等 QC 运行与配置本体
  （仅清理按 `asset_code` 直接关联测试资产的 `qc_issues`、`qc_template_asset_bindings` 行）；
- `fill_template_definitions`、`remediation_batches`、`recheck_runs`、`fill_execution_logs` 等历史归档表
  （仅 `remediation_items` 中按 `asset_code` 关联测试资产的行会随 `qc_issues` 一起清理）；
- `audit_logs`、`object_change_logs`（审计留痕，不回收）；
- 名称不命中测试前缀的孤立 capture 表/视图，以及结构/依赖校验不通过的表：dry-run 会列出并保留，
  人工确认后可用 `-prefix` / `-allow-any-suffix` 重新纳入，或手工处理。

## 测试回收钩子

`tests/integration/test_residue_helper.go` 提供：

- `uniqueTestAssetCode(t, prefix)`：生成 `it_<prefix>_<时间戳>_<序号>` 并注册 `t.Cleanup`；
- `registerTestAssetCleanup(t, code)`：用例结束时按显式资产码清理（与 CLI 共用 `internal/testresidue` 逻辑），
  只清理本用例生成的代码，不按前缀扫描，不改变用例断言语义；清理失败仅记录日志。

`uniqueAssetCode` 已委托给上述 helper，所有原先用 `uniqueCode` 生成资产码的集成用例也已切换。
调试时可用 `DGP_TEST_KEEP_RESIDUE=1` 保留残留（用于验证本清理工具）。

## 单元测试

```bash
cd backend && go test ./internal/testresidue/...
```

覆盖：测试前缀/数字后缀匹配、capture 表名匹配、结构/依赖/系统资产保护判定、清理语句顺序与安全断言
（禁止 CASCADE/TRUNCATE）、apply 前置确认/生产/远程/RLS 保护、外键白名单与元数据清理清单一致性。
