// 工作台聚合服务（25 §三 总览页）。
//
// 设计要点：
//  1. **一次请求返回多块**：前端不再打 6~8 个接口拼数字（慢且口径不一致）；
//  2. **按权限裁剪**：无权限的块不返回（而不是返回后由前端隐藏）——
//     否则普通用户会看到一片空白卡片，比没有更让人困惑；
//  3. 只读：不写审计（看板不是业务动作）。
package service

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// DashboardTodo 是"我现在要做什么"的一块待办（可点击直达）。
type DashboardTodo struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int64  `json:"count"`
	// Route 是前端点击后的直达路径（含筛选条件），减少"进菜单再筛"的操作。
	Route string `json:"route"`
}

// DashboardQc 是质控概览。
type DashboardQc struct {
	RunsInRange   int64   `json:"runs_in_range"`
	IssuesInRange int64   `json:"issues_in_range"`
	FailedRuns    int64   `json:"failed_runs"`
	OpenIssues    int64   `json:"open_issues"`
	AvgPassRate   float64 `json:"avg_pass_rate"`
	IssuesError   int64   `json:"issues_error"`
	IssuesWarning int64   `json:"issues_warning"`
	IssuesInfo    int64   `json:"issues_info"`
}

// DashboardData 是数据资产与契约概览。
type DashboardData struct {
	AssetsTotal        int64 `json:"assets_total"`
	ContractsPublished int64 `json:"contracts_published"`
	ContractsInReview  int64 `json:"contracts_in_review"`
}

// DashboardConfig 是质控配置概览。
type DashboardConfig struct {
	RulesEnabled    int64 `json:"rules_enabled"`
	RulesDisabled   int64 `json:"rules_disabled"`
	DraftRules      int64 `json:"draft_rules"`
	TemplatesTotal  int64 `json:"templates_total"`
	CategoriesTotal int64 `json:"categories_total"`
}

// DashboardHint 是异常提示（有行动指向，不做无意义指标展示）。
type DashboardHint struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Count    int64  `json:"count"`
	Route    string `json:"route"`
	Severity string `json:"severity"` // warning | info
}

// DashboardRunning 是"运行中"概览（进行中的质控与采集任务）。
type DashboardRunning struct {
	QcRunsRunning int64 `json:"qc_runs_running"`
	TasksRunning  int64 `json:"tasks_running"`
	TasksPending  int64 `json:"tasks_pending"`
}

// DashboardSummary 是工作台响应（各块按权限可选）。
type DashboardSummary struct {
	RangeDays int              `json:"range_days"`
	Todos     []DashboardTodo  `json:"todos"`
	Qc        *DashboardQc     `json:"qc,omitempty"`
	Data      *DashboardData   `json:"data,omitempty"`
	Config    *DashboardConfig `json:"config,omitempty"`
	// Trend 是最近若干次运行的合格率（正序，供折线/迷你图使用）。
	Trend []repository.DashboardTrendPoint `json:"trend,omitempty"`
	// Hints 是异常提示：每条都可点击去处理。
	Hints []DashboardHint `json:"hints,omitempty"`
	// Running 是"运行中"卡片（进行中的质控运行与采集任务）。
	Running *DashboardRunning `json:"running,omitempty"`
}

// DashboardSummary 汇总工作台数据；可访问的范围由 actor 权限决定。
func (s *QcConfigService) DashboardSummary(ctx context.Context, tenantID int64, rangeDays int,
	can func(string) bool) (*DashboardSummary, error) {
	if tenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"平台管理员需先选择目标租户（工作台按租户统计）")
	}
	var counts repository.DashboardCounts
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		current, err := s.config.DashboardSummary(ctx, tx, tenantID, rangeDays)
		if err != nil {
			return err
		}
		counts = current
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询工作台汇总失败", err)
	}

	// 合格率趋势：失败不阻断（工作台其余部分仍可用），仅少一条趋势线。
	var trend []repository.DashboardTrendPoint
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		points, trendErr := s.config.DashboardTrend(ctx, tx, tenantID, 10)
		if trendErr != nil {
			return trendErr
		}
		trend = points
		return nil
	}); err != nil {
		// 趋势失败不影响其余区块：工作台仍可用，只是少一条趋势线（不向用户抛错）。
		_ = err
	}

	summary := &DashboardSummary{
		RangeDays: rangeDays, Todos: make([]DashboardTodo, 0, 4), Trend: trend,
		Hints: make([]DashboardHint, 0, 3),
	}
	// 待办：按权限逐项加入（无权限的操作不该出现在"我要做什么"里）。
	if can("export:approve") {
		summary.Todos = append(summary.Todos, DashboardTodo{
			Key: "pending_approvals", Label: "待审批导出", Count: counts.PendingApprovals,
			Route: "/approval/inbox",
		})
	}
	if can("asset:contract.review") {
		summary.Todos = append(summary.Todos, DashboardTodo{
			Key: "pending_contracts", Label: "待审契约", Count: counts.PendingContracts,
			Route: "/asset/contracts/review",
		})
	}
	if can("qc_rule:view") {
		summary.Todos = append(summary.Todos, DashboardTodo{
			Key: "draft_rules", Label: "规则草稿待发布", Count: counts.DraftRules,
			Route: "/qc/rules?status=draft",
		})
	}
	if can("qc_issue:view") {
		summary.Todos = append(summary.Todos, DashboardTodo{
			Key: "open_issues", Label: "待处置质控问题", Count: counts.OpenIssues,
			Route: "/qc/issues?status=open",
		})
	}

	// 运行中：有质控或任务查看权限即可见（含 pending：排队中也是"在跑"的一环）
	if can("qc_run:view") || can("task:view") {
		summary.Running = &DashboardRunning{
			QcRunsRunning: counts.QcRunsRunning, TasksRunning: counts.TasksRunning,
			TasksPending: counts.TasksPending,
		}
	}
	if can("qc_run:view") || can("qc_issue:view") {
		summary.Qc = &DashboardQc{
			RunsInRange: counts.RunsInRange, IssuesInRange: counts.IssuesInRange,
			FailedRuns: counts.FailedRuns, OpenIssues: counts.OpenIssues,
			AvgPassRate: counts.AvgPassRate, IssuesError: counts.IssuesError,
			IssuesWarning: counts.IssuesWarning, IssuesInfo: counts.IssuesInfo,
		}
	}
	if can("asset:view") {
		summary.Data = &DashboardData{
			AssetsTotal: counts.AssetsTotal, ContractsPublished: counts.ContractsPublished,
			ContractsInReview: counts.ContractsInReview,
		}
	}
	// 异常提示：只在真的有问题时出现，且每条都给出可点击的处理入口。
	if can("qc_template:view") && counts.TemplatesUnbound > 0 {
		summary.Hints = append(summary.Hints, DashboardHint{
			Key: "templates_unbound", Label: "已发布但未绑定资产的模板（无法执行）",
			Count: counts.TemplatesUnbound, Route: "/qc/templates", Severity: "warning",
		})
	}
	if can("qc_rule:view") && counts.RulesDisabled > 0 {
		summary.Hints = append(summary.Hints, DashboardHint{
			Key: "rules_disabled", Label: "已停用的规则（不参与执行）",
			Count: counts.RulesDisabled, Route: "/qc/rules?enabled=false", Severity: "info",
		})
	}
	if can("qc_run:view") && counts.FailedRuns > 0 {
		summary.Hints = append(summary.Hints, DashboardHint{
			Key: "failed_runs", Label: "近段时间失败的质控运行",
			Count: counts.FailedRuns, Route: "/qc/runs?status=failed", Severity: "warning",
		})
	}
	if can("qc_rule:view") || can("qc_template:view") {
		summary.Config = &DashboardConfig{
			RulesEnabled: counts.RulesEnabled, RulesDisabled: counts.RulesDisabled,
			DraftRules: counts.DraftRules, TemplatesTotal: counts.TemplatesTotal,
			CategoriesTotal: counts.CategoriesTotal,
		}
	}
	return summary, nil
}
