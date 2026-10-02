// 工作台聚合仓储（25 §三 总览页）。
//
// 设计：用**单条 SQL + 标量子查询**一次取回所有计数，避免前端打 6~8 个接口拼数字
// （多接口不仅慢，各块数据还可能来自不同瞬间，口径不一致）。
// 全部为只读查询；租户维度由 tenant_id 与调用方的 RLS 上下文共同约束。
package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DashboardCounts 是工作台各区块的计数（一次查询返回）。
type DashboardCounts struct {
	// 待办
	PendingApprovals int64
	PendingContracts int64
	DraftRules       int64
	OpenIssues       int64
	// 质控
	RunsInRange   int64
	IssuesInRange int64
	AvgPassRate   float64
	IssuesError   int64
	IssuesWarning int64
	IssuesInfo    int64
	FailedRuns    int64
	// 数据资产与契约
	AssetsTotal        int64
	ContractsPublished int64
	ContractsInReview  int64
	// 配置
	RulesEnabled    int64
	RulesDisabled   int64
	TemplatesTotal  int64
	CategoriesTotal int64
	// TemplatesUnbound 已发布但未绑定资产的模板数（异常提示）。
	TemplatesUnbound int64
	// 运行中（工作台"运行中"卡片）：质控运行 pending/running；采集任务 leased/pending。
	// 口径说明：任务以 **task_queue** 的领取状态为准（leased=worker 正在跑），
	// 因为 task_runs 记录的是执行明细，同一任务可能有多条 attempt。
	QcRunsRunning int64
	TasksRunning  int64
	TasksPending  int64
}

// DashboardSummary 汇总工作台计数。
//
// rangeDays 用于"近 N 天"口径（质控运行与问题）；<=0 时按 7 天。
func (r *QcConfigRepository) DashboardSummary(ctx context.Context, tx pgx.Tx, tenantID int64,
	rangeDays int) (DashboardCounts, error) {
	if rangeDays <= 0 {
		rangeDays = 7
	}
	const query = `
		SELECT
		  (SELECT COUNT(*) FROM export_approvals WHERE tenant_id = $1 AND status = 'pending'),
		  (SELECT COUNT(*) FROM data_contract_versions v
		     JOIN data_assets a ON a.id = v.data_asset_id
		    WHERE v.status = 'in_review'),
		  (SELECT COUNT(*) FROM qc_rule_versions WHERE tenant_id = $1 AND status = 'draft'),
		  (SELECT COUNT(*) FROM qc_issues WHERE tenant_id = $1 AND status = 'open'),
		  (SELECT COUNT(*) FROM qc_runs
		    WHERE tenant_id = $1 AND created_at >= NOW() - make_interval(days => $2)),
		  (SELECT COUNT(*) FROM qc_issues
		    WHERE tenant_id = $1 AND created_at >= NOW() - make_interval(days => $2)),
		  (SELECT COALESCE(AVG(s.pass_rate), 0) FROM qc_summaries s
		     JOIN qc_runs r2 ON r2.id = s.qc_run_id
		    WHERE s.tenant_id = $1 AND r2.created_at >= NOW() - make_interval(days => $2)),
		  (SELECT COUNT(*) FROM qc_issues
		    WHERE tenant_id = $1 AND severity = 'error' AND status = 'open'),
		  (SELECT COUNT(*) FROM qc_issues
		    WHERE tenant_id = $1 AND severity = 'warning' AND status = 'open'),
		  (SELECT COUNT(*) FROM qc_issues
		    WHERE tenant_id = $1 AND severity = 'info' AND status = 'open'),
		  (SELECT COUNT(*) FROM qc_runs
		    WHERE tenant_id = $1 AND status = 'failed'
		      AND created_at >= NOW() - make_interval(days => $2)),
		  -- 资产是平台级（data_assets 无 tenant_id），故此处为全局计数
		  (SELECT COUNT(*) FROM data_assets),
		  (SELECT COUNT(*) FROM data_contract_versions v
		     JOIN data_assets a ON a.id = v.data_asset_id
		    WHERE v.status = 'published'),
		  (SELECT COUNT(*) FROM data_contract_versions v
		     JOIN data_assets a ON a.id = v.data_asset_id
		    WHERE v.status = 'in_review'),
		  (SELECT COUNT(*) FROM qc_rule_versions WHERE tenant_id = $1 AND is_enabled),
		  (SELECT COUNT(*) FROM qc_rule_versions WHERE tenant_id = $1 AND NOT is_enabled),
		  (SELECT COUNT(*) FROM qc_template_versions WHERE tenant_id = $1),
		  (SELECT COUNT(*) FROM qc_template_categories WHERE tenant_id = $1),
		  (SELECT COUNT(*) FROM qc_runs
		    WHERE tenant_id = $1 AND status IN ('pending', 'running')),
		  (SELECT COUNT(*) FROM task_queue
		    WHERE tenant_id = $1 AND status = 'leased'),
		  (SELECT COUNT(*) FROM task_queue
		    WHERE tenant_id = $1 AND status = 'pending'),
		  -- 异常提示用：未绑定任何资产的模板（这类模板发布后无法执行）
		  (SELECT COUNT(*) FROM qc_template_versions t2
		    WHERE t2.tenant_id = $1 AND t2.status = 'published'
		      AND NOT EXISTS (SELECT 1 FROM qc_template_asset_bindings ab
		                       WHERE ab.template_version_id = t2.id))`
	var counts DashboardCounts
	err := tx.QueryRow(ctx, query, tenantID, rangeDays).Scan(
		&counts.PendingApprovals, &counts.PendingContracts, &counts.DraftRules, &counts.OpenIssues,
		&counts.RunsInRange, &counts.IssuesInRange, &counts.AvgPassRate,
		&counts.IssuesError, &counts.IssuesWarning, &counts.IssuesInfo, &counts.FailedRuns,
		&counts.AssetsTotal, &counts.ContractsPublished, &counts.ContractsInReview,
		&counts.RulesEnabled, &counts.RulesDisabled, &counts.TemplatesTotal, &counts.CategoriesTotal,
		&counts.QcRunsRunning, &counts.TasksRunning, &counts.TasksPending, &counts.TemplatesUnbound)
	if err != nil {
		return DashboardCounts{}, fmt.Errorf("查询工作台汇总失败: %w", err)
	}
	return counts, nil
}

// DashboardTrendPoint 是合格率趋势上的一个点（一次运行）。
type DashboardTrendPoint struct {
	RunID    int64   `json:"run_id"`
	RunNo    string  `json:"run_no"`
	PassRate float64 `json:"pass_rate"`
}

// DashboardTrend 取最近 N 次运行的合格率（按时间**正序**返回，便于直接画折线）。
//
// 口径：一次运行可能有多条规则汇总，故按运行聚合平均合格率——
// 与工作台"平均合格率"卡片保持一致，避免同一页面两个数字互相矛盾。
func (r *QcConfigRepository) DashboardTrend(ctx context.Context, tx pgx.Tx, tenantID int64,
	limit int) ([]DashboardTrendPoint, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	const query = `
		SELECT r.id, r.run_no, COALESCE(AVG(s.pass_rate), 0)
		FROM qc_runs r
		LEFT JOIN qc_summaries s ON s.qc_run_id = r.id
		WHERE r.tenant_id = $1
		GROUP BY r.id, r.run_no, r.created_at
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT $2`
	rows, err := tx.Query(ctx, query, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询合格率趋势失败: %w", err)
	}
	defer rows.Close()

	points := make([]DashboardTrendPoint, 0, limit)
	for rows.Next() {
		var point DashboardTrendPoint
		if err := rows.Scan(&point.RunID, &point.RunNo, &point.PassRate); err != nil {
			return nil, fmt.Errorf("扫描合格率趋势失败: %w", err)
		}
		points = append(points, point)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(points)-1; i < j; i, j = i+1, j-1 {
		points[i], points[j] = points[j], points[i]
	}
	return points, nil
}
