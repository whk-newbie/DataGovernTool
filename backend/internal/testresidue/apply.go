package testresidue

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Failure 记录单个候选对象的清理失败信息。
type Failure struct {
	AssetCode    string
	CaptureTable string
	Error        string
}

// ApplyReport 是 apply 的最终报告。
type ApplyReport struct {
	Attempted         int
	Cleaned           int
	Failed            int
	TablesDropped     int
	PartitionsDropped int
	PoliciesDropped   int
	ViewsDropped      int
	MetadataRows      int64
	MetadataByTable   map[string]int64
	Failures          []Failure
}

// CandidateResult 是单个候选对象清理的行数结果。
type CandidateResult struct {
	MetadataRows map[string]int64
}

// Apply 逐个候选对象执行清理：每个候选对象一个事务（DROP 策略/视图/表 + 删除元数据 + 资产本体），
// 失败即回滚当前对象并停止后续对象，已提交的对象保留；修复后可直接重跑（幂等）。
//
// 为什么不是所有对象一个大事务：dev 库曾有约 2.4 万张 capture 关系（约 1380 个父表 × 17），
// 单事务 DROP 会累计持有大量表锁并再次触发 max_locks_per_transaction 的 53200；按对象提交既避免
// 锁累积，也保证单个失败不影响已确认可清理的对象。
func Apply(ctx context.Context, pool *pgxpool.Pool, plan *Plan) (*ApplyReport, error) {
	if plan == nil {
		return nil, errors.New("清理计划为空")
	}
	if len(plan.UnknownForeignKeys) > 0 {
		return nil, fmt.Errorf("检测到未纳入清理清单的外键依赖表（%s），拒绝执行；请同步更新清理工具白名单",
			strings.Join(plan.UnknownForeignKeys, ", "))
	}
	report := &ApplyReport{MetadataByTable: map[string]int64{}}
	for _, candidate := range plan.Candidates {
		if !candidate.Cleanable() {
			continue
		}
		report.Attempted++
		result, err := CleanupCandidate(ctx, pool, candidate)
		if err != nil {
			report.Failed++
			report.Failures = append(report.Failures, Failure{
				AssetCode:    candidate.AssetCode,
				CaptureTable: candidate.CaptureTable,
				Error:        err.Error(),
			})
			return report, fmt.Errorf("清理 %s 失败：%w（当前对象事务已回滚；此前成功的对象已提交，修复后可重新运行）", candidate.AssetCode, err)
		}
		report.Cleaned++
		if candidate.TableExists {
			report.TablesDropped++
			report.PartitionsDropped += candidate.PartitionCount
		}
		report.PoliciesDropped += len(candidate.PolicyNames)
		if candidate.ViewExists {
			report.ViewsDropped++
		}
		for table, rows := range result.MetadataRows {
			report.MetadataByTable[table] += rows
			report.MetadataRows += rows
		}
	}
	return report, nil
}

// CleanupCandidate 在单个事务内清理一个候选对象。
func CleanupCandidate(ctx context.Context, pool *pgxpool.Pool, candidate Candidate) (*CandidateResult, error) {
	statements, err := BuildStatements(candidate)
	if err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := verifyCandidateState(ctx, tx, candidate); err != nil {
		return nil, err
	}
	result := &CandidateResult{MetadataRows: make(map[string]int64)}
	for _, statement := range statements {
		tag, err := tx.Exec(ctx, statement.SQL, statement.Args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", statement.Description, err)
		}
		if statement.Kind == KindDeleteMetadata {
			result.MetadataRows[statement.MetadataTable] += tag.RowsAffected()
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("提交清理事务失败: %w", err)
	}
	return result, nil
}

// verifyCandidateState 在事务内复核计划时的判断，防止计划生成后对象被并发修改：
//   - 关联测试资产：锁定 data_assets 行并确认 id/code/is_system；表仍在时必须仍是规范治理列且只有 qc_scope 视图依赖；
//   - 孤立残留：确认同名资产确实不存在（避免清理窗口内新建的合法资产）。
func verifyCandidateState(ctx context.Context, tx pgx.Tx, candidate Candidate) error {
	if candidate.Linked {
		var (
			code     string
			isSystem bool
		)
		err := tx.QueryRow(ctx, `
			SELECT code, COALESCE(is_system, false)
			FROM public.data_assets WHERE id = $1 FOR UPDATE`, candidate.AssetID).
			Scan(&code, &isSystem)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("资产 id=%d 已不存在（可能已被并发清理），请重新运行 dry-run", candidate.AssetID)
		}
		if err != nil {
			return fmt.Errorf("复核资产 id=%d 失败: %w", candidate.AssetID, err)
		}
		if code != candidate.AssetCode {
			return fmt.Errorf("资产 id=%d 的编码为 %q，与计划 %q 不一致，拒绝清理", candidate.AssetID, code, candidate.AssetCode)
		}
		if isSystem {
			return errors.New("资产 is_system=true（系统资产受保护），拒绝清理")
		}
	} else {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.data_assets WHERE code = $1)`, candidate.AssetCode).Scan(&exists); err != nil {
			return fmt.Errorf("复核同名资产失败: %w", err)
		}
		if exists {
			return fmt.Errorf("同名资产 %q 在计划后出现，拒绝按孤立残留清理，请重新运行 dry-run", candidate.AssetCode)
		}
	}

	if candidate.TableExists {
		columns, err := loadTableColumns(ctx, tx, candidate.CaptureTable)
		if err != nil {
			return err
		}
		if missing := missingGovernanceColumns(columns); len(missing) > 0 {
			return fmt.Errorf("capture 表 %s 结构已变化（缺少治理列 %s），拒绝清理",
				candidate.CaptureTable, strings.Join(missing, ", "))
		}
		dependents, err := loadTableDependentViews(ctx, tx, candidate.CaptureTable)
		if err != nil {
			return err
		}
		if unexpected := unexpectedDependents(candidate.CaptureTable, dependents); len(unexpected) > 0 {
			return fmt.Errorf("capture 表 %s 出现未纳入清理的依赖视图 %s，拒绝清理",
				candidate.CaptureTable, strings.Join(unexpected, ", "))
		}
	}
	return nil
}

// CleanupCodes 按显式资产码精确清理（集成测试 t.Cleanup hook 使用）。
// 与 CLI 的批量发现共用同一套识别/结构校验/语句生成逻辑；没有残留时静默跳过。
func CleanupCodes(ctx context.Context, pool *pgxpool.Pool, codes []string, opts MatchOptions) error {
	opts = opts.withDefaults()
	var problems []error
	seen := make(map[string]struct{}, len(codes))
	for _, raw := range codes {
		code := strings.TrimSpace(raw)
		if code == "" {
			continue
		}
		if _, duplicate := seen[code]; duplicate {
			continue
		}
		seen[code] = struct{}{}

		candidate, err := InspectCode(ctx, pool, code, opts)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", code, err))
			continue
		}
		if candidate.SkipReason == skipNoResidue {
			continue
		}
		if !candidate.Cleanable() {
			problems = append(problems, fmt.Errorf("%s: 跳过清理（%s）", code, candidate.SkipReason))
			continue
		}
		if !candidate.HasWork() {
			continue
		}
		if _, err := CleanupCandidate(ctx, pool, candidate); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", code, err))
		}
	}
	return errors.Join(problems...)
}
