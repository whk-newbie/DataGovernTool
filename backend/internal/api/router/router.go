// Package router 负责 HTTP 路由装配。
//
// 路由分组：
//   - 运维面：/healthz、/readyz、/metrics
//   - 用户面：/api/v1/*（JWT 鉴权，19 §五）
//   - 机器面：/agent/v1/*（AgentAuth，16 §三；不暴露公网）
//
// M0 仅落地运维面与分组骨架，业务路由随里程碑补入并在此登记。
package router

import (
	"log/slog"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// Options 是路由装配所需依赖。
type Options struct {
	Config  *config.Config
	Logger  *slog.Logger
	Health  *handler.Health
	Metrics *metrics.Metrics
	// Auth 为用户面鉴权提供令牌校验（nil 时用户面仅开放公开路由）。
	Auth middleware.TokenValidator
	// AuthHandler 提供登录/刷新/登出/会话接口（M1）。
	AuthHandler *handler.AuthHandler
	// AuditHandler 提供审计检索接口（M1）。
	AuditHandler *handler.AuditHandler
	// AssetHandler 提供资产与契约生命周期接口（M2）。
	AssetHandler *handler.AssetHandler
	// TaskHandler 提供用户面任务/run/Agent 管理接口（M3）。
	TaskHandler *handler.TaskHandler
	// DispatchTemplateHandler 提供下发模板 CRUD（08 §六）。
	DispatchTemplateHandler *handler.DispatchTemplateHandler
	// ExportApprovalHandler 提供导出审批（20 §4.2）。
	ExportApprovalHandler *handler.ExportApprovalHandler
	// SettingHandler 提供平台配置（19 §二 setting:manage）。
	SettingHandler *handler.SettingHandler
	// AgentHandler 提供机器面接口（M3）。
	AgentHandler *handler.AgentHandler
	// AgentAuth 为机器面提供凭证解析（M3）。
	AgentAuth middleware.AgentAuthenticator
	// QcHandler 提供质控运行与问题查询接口（M4）。
	QcHandler *handler.QcHandler
	// TaskLogHandler 提供运行日志上报/检索/SSE（M5）。
	TaskLogHandler *handler.TaskLogHandler
	// QcPackageHandler 提供规则包导入导出接口（M5）。
	QcPackageHandler *handler.QcPackageHandler
	// StreamHandler 提供 SSE 网关与运行日志导出（M6）。
	StreamHandler *handler.StreamHandler
	// JobHandler 提供后台作业查询（03 §7.1，M6）。
	JobHandler *handler.JobHandler
	// BatchHandler 提供采集批次查询与封存/解封（18 §3.2）。
	BatchHandler *handler.BatchHandler
	// SystemHandler 提供系统管理（用户/角色/权限点/租户/组织/字典，25 §3.6）。
	SystemHandler *handler.SystemHandler
	// CredentialHandler 提供目标系统凭证登记/轮换/吊销（20 §七、25 §3.6；迁移 000027）。
	CredentialHandler *handler.CredentialHandler
	// Audit 为写操作记录 HTTP 级审计（11 §4.2）。
	Audit middleware.AuditRecorder
}

// New 构建 gin 引擎并装配中间件与路由。
func New(opts Options) *gin.Engine {
	gin.SetMode(ginMode(opts.Config.Server.Mode))

	engine := gin.New()
	engine.RedirectTrailingSlash = true

	// 中间件顺序：Recovery 最外层，其后链路 ID、指标、访问日志。
	engine.Use(middleware.Recovery(opts.Logger))
	engine.Use(middleware.RequestID())
	if opts.Metrics != nil {
		engine.Use(opts.Metrics.Middleware())
	}
	engine.Use(middleware.Logging(opts.Logger, "/healthz", "/readyz", "/metrics"))

	// ---- 运维面 ----
	engine.GET("/healthz", opts.Health.Live)
	engine.GET("/readyz", opts.Health.Ready)
	if opts.Metrics != nil && opts.Config.Metrics.Enabled {
		engine.GET(opts.Config.Metrics.Path, opts.Metrics.Handler())
	}

	// ---- 用户面（契约见 14 §4.9 与 19 §二）----
	apiV1 := engine.Group("/api/v1")
	apiV1.GET("/ping", func(c *gin.Context) { c.String(200, "pong") })

	// 审计中间件：挂在业务路由之前，记录写操作的 HTTP 级审计（11 §4.2）。
	if opts.Audit != nil {
		apiV1.Use(middleware.Audit(opts.Audit))
	}

	// M1：认证（公开）
	if opts.AuthHandler != nil {
		authGroup := apiV1.Group("/auth")
		authGroup.POST("/login", opts.AuthHandler.Login)
		authGroup.POST("/refresh", opts.AuthHandler.Refresh)
		authGroup.POST("/logout", middleware.AuthMiddleware(opts.Auth), opts.AuthHandler.Logout)
	}

	// M1：受保护接口
	if opts.AuthHandler != nil && opts.Auth != nil {
		secured := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		secured.GET("/me", opts.AuthHandler.Me)
		secured.GET("/permissions", middleware.RequirePermission("system:role.manage"), opts.AuthHandler.Permissions)

		// 审计检索（19 §二 audit:view / audit:export）
		if opts.AuditHandler != nil {
			auditGroup := secured.Group("/audit")
			auditGroup.GET("/logs", middleware.RequirePermission("audit:view"), opts.AuditHandler.ListLogs)
			auditGroup.GET("/objects", middleware.RequirePermission("audit:view"), opts.AuditHandler.ListObjectChanges)
		}
	}
	// M2：资产与契约生命周期（02 §4、06 §十~§十九）
	if opts.AssetHandler != nil && opts.Auth != nil {
		assetGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))

		assetGroup.POST("/assets", middleware.RequirePermission("asset:create"), opts.AssetHandler.CreateAsset)
		assetGroup.GET("/assets", middleware.RequirePermission("asset:view"), opts.AssetHandler.ListAssets)
		assetGroup.GET("/assets/:asset_id", middleware.RequirePermission("asset:view"), opts.AssetHandler.GetAsset)
		assetGroup.PUT("/assets/:asset_id", middleware.RequirePermission("asset:create"), opts.AssetHandler.UpdateAsset)

		// 契约上报（Agent 上报入口在 M3 复用同一服务；此处为用户面等价入口）
		assetGroup.POST("/assets/:asset_id/contracts", middleware.RequirePermission("asset:create"), opts.AssetHandler.SubmitContract)
		assetGroup.GET("/assets/:asset_id/contracts", middleware.RequirePermission("asset:view"), opts.AssetHandler.ListContracts)
		assetGroup.POST("/assets/:asset_id/verify-fields", middleware.RequirePermission("asset:view"), opts.AssetHandler.VerifyFields)

		contractGroup := assetGroup.Group("/contracts")
		// 跨资产契约列表（审批页待审清单：status=in_review）；查看权限 asset:view，
		// 审批动作由 approve/reject 各自校验 asset:contract.review（19 §二）。
		contractGroup.GET("", middleware.RequirePermission("asset:view"), opts.AssetHandler.ListAllContracts)
		contractGroup.GET("/:contract_version_id", middleware.RequirePermission("asset:view"), opts.AssetHandler.GetContract)
		contractGroup.POST("/:contract_version_id/review", middleware.RequirePermission("asset:contract.review"), opts.AssetHandler.ReviewContract)
		contractGroup.POST("/:contract_version_id/approve", middleware.RequirePermission("asset:contract.review"), opts.AssetHandler.ApproveContract)
		contractGroup.POST("/:contract_version_id/reject", middleware.RequirePermission("asset:contract.review"), opts.AssetHandler.RejectContract)
		contractGroup.POST("/:contract_version_id/publish", middleware.RequirePermission("asset:contract.publish"), opts.AssetHandler.PublishContract)
		contractGroup.POST("/:contract_version_id/deprecate", middleware.RequirePermission("asset:contract.deprecate"), opts.AssetHandler.DeprecateContract)

		assetGroup.POST("/tenant-assets/:asset_id/bind", middleware.RequirePermission("asset:contract.publish"), opts.AssetHandler.BindTenantContract)
	}
	// TODO(M3): /api/v1/tasks/*、/api/v1/batches/*、/api/v1/agents/*
	// M4：质控引擎（02 §5、05、21）
	if opts.QcHandler != nil && opts.Auth != nil {
		qcGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		// 工作台聚合（25 §三）：一次请求返回多块；内容按权限裁剪，故只要求登录。
		qcGroup.GET("/dashboard/summary", opts.QcHandler.GetDashboardSummary)
		// 场景菜单（用户侧）：登录即可，内容按权限过滤。
		qcGroup.GET("/scene-menus", opts.QcHandler.ListSceneMenus)
		qcGroup.POST("/qc/runs", middleware.RequirePermission("qc_run:execute"), opts.QcHandler.RunQc)
		qcGroup.GET("/qc/runs", middleware.RequirePermission("qc_run:view"), opts.QcHandler.ListRuns)
		qcGroup.GET("/qc/runs/:run_id", middleware.RequirePermission("qc_run:view"), opts.QcHandler.GetRun)
		qcGroup.GET("/qc/issues", middleware.RequirePermission("qc_issue:view"), opts.QcHandler.ListIssues)
		// 21 §二：QC 配置读取（规则/模板版本与状态统计；变更历史走 /audit/objects）。
		// 注意：gin 的同一路径位置只允许**同名通配符**，故"按编码查版本"用独立前缀
		// /qc/rule-codes/:rule_code/versions，而不是 /qc/rules/:rule_code/versions
		//（与 /qc/rules/:rule_version_id 的通配符名冲突会直接 panic）。
		qcGroup.GET("/qc/rules", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.ListRules)
		qcGroup.GET("/qc/rules/:rule_version_id", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.GetRule)
		qcGroup.GET("/qc/rule-codes/:rule_code/versions", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.ListRuleVersions)
		qcGroup.GET("/qc/templates", middleware.RequirePermission("qc_template:view"), opts.QcHandler.ListTemplates)
		qcGroup.GET("/qc/rule-groups", middleware.RequirePermission("qc_rule_group:view"), opts.QcHandler.ListRuleGroups)
		qcGroup.GET("/qc/rule-groups/:group_version_id/rules", middleware.RequirePermission("qc_rule_group:view"), opts.QcHandler.ListRuleGroupMembers)
		// 21 §二/§三：规则版本写路径（草稿保存 / 发布闸口 / 废弃），逐对象写变更历史（11 §4.5）。
		qcGroup.PUT("/qc/rules/:rule_version_id/draft", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.SaveRuleDraft)
		// 质控配置"可新增"（21 §二；此前只能靠规则包导入）：
		//   规则：新建/编辑草稿/删除草稿；规则组与模板：新建/编辑/删除 + 成员增删；模板另支持复制与锁定。
		qcGroup.POST("/qc/rules", middleware.RequirePermission("qc_rule:create"), opts.QcHandler.CreateRule)
		qcGroup.PUT("/qc/rules/:rule_version_id", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.UpdateRuleDraft)
		qcGroup.DELETE("/qc/rules/:rule_version_id", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.DeleteRule)
		qcGroup.POST("/qc/rule-groups", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.CreateRuleGroup)
		qcGroup.PUT("/qc/rule-groups/:group_version_id", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.UpdateRuleGroup)
		qcGroup.DELETE("/qc/rule-groups/:group_version_id", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.DeleteRuleGroup)
		qcGroup.POST("/qc/rule-groups/:group_version_id/rules", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.AddRuleGroupMember)
		qcGroup.DELETE("/qc/rule-groups/:group_version_id/rules/:rule_version_id", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.RemoveRuleGroupMember)
		qcGroup.POST("/qc/templates", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.CreateTemplate)
		qcGroup.PUT("/qc/templates/:template_version_id", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.UpdateTemplate)
		qcGroup.DELETE("/qc/templates/:template_version_id", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.DeleteTemplate)
		qcGroup.POST("/qc/templates/:template_version_id/lock", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.LockTemplate)
		// 规则模板类别（000022）：类别独立成表，模板的"类别"由此下拉选择。
		qcGroup.GET("/qc/template-categories", middleware.RequirePermission("qc_template:view"), opts.QcHandler.ListTemplateCategories)
		qcGroup.POST("/qc/template-categories", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.SaveTemplateCategory)
		qcGroup.PUT("/qc/template-categories/:category_id", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.SaveTemplateCategory)
		qcGroup.DELETE("/qc/template-categories/:category_id", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.DeleteTemplateCategory)
		// 启用开关（000019）：运行期启停，与版本状态正交。
		qcGroup.PATCH("/qc/rules/:rule_version_id/enabled", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.SetRuleEnabled)
		qcGroup.PATCH("/qc/rule-groups/:group_version_id/enabled", middleware.RequirePermission("qc_rule_group:edit"), opts.QcHandler.SetRuleGroupEnabled)
		qcGroup.PATCH("/qc/templates/:template_version_id/enabled", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.SetTemplateEnabled)
		qcGroup.POST("/qc/templates/:template_version_id/duplicate", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.DuplicateTemplate)
		qcGroup.POST("/qc/templates/:template_version_id/members", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.AddTemplateMember)
		qcGroup.DELETE("/qc/templates/:template_version_id/members/:member_id", middleware.RequirePermission("qc_template:edit"), opts.QcHandler.RemoveTemplateMember)
		qcGroup.POST("/qc/rules/:rule_version_id/publish", middleware.RequirePermission("qc_rule:publish"), opts.QcHandler.PublishRule)
		qcGroup.POST("/qc/rules/:rule_version_id/deprecate", middleware.RequirePermission("qc_rule:deprecate"), opts.QcHandler.DeprecateRule)
		// 规则变更审批（000026；approval.qc_rule_change.required）：
		// 提交/撤回 = qc_rule:edit；审批/驳回 = qc_rule:publish；查询 = qc_rule:view。
		// 注意：/latest 静态段与 /:request_id 参数段同层注册（gin 静态优先），
		// 路由注册期 panic 由 router_test.go 守护。
		qcGroup.GET("/qc/rule-change-requests", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.ListRuleChangeRequests)
		qcGroup.GET("/qc/rule-change-requests/latest", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.LatestRuleChangeRequests)
		qcGroup.GET("/qc/rule-change-requests/:request_id", middleware.RequirePermission("qc_rule:view"), opts.QcHandler.GetRuleChangeRequest)
		qcGroup.POST("/qc/rule-change-requests", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.SubmitRuleChangeRequest)
		qcGroup.POST("/qc/rule-change-requests/:request_id/approve", middleware.RequirePermission("qc_rule:publish"), opts.QcHandler.ApproveRuleChangeRequest)
		qcGroup.POST("/qc/rule-change-requests/:request_id/reject", middleware.RequirePermission("qc_rule:publish"), opts.QcHandler.RejectRuleChangeRequest)
		qcGroup.POST("/qc/rule-change-requests/:request_id/withdraw", middleware.RequirePermission("qc_rule:edit"), opts.QcHandler.WithdrawRuleChangeRequest)
		qcGroup.POST("/qc/templates/:template_version_id/publish",
			middleware.RequirePermission("qc_template:publish"), opts.QcHandler.PublishTemplate)
	}
	// M5：任务运行日志（11 §5.6）——按任务 id / 任务名 / run_id 区分
	if opts.TaskLogHandler != nil && opts.Auth != nil {
		logGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		logGroup.GET("/task-logs", middleware.RequirePermission("task_log:view"), opts.TaskLogHandler.List)
		logGroup.GET("/task-logs/stream", middleware.RequirePermission("task_log:view"), opts.TaskLogHandler.Stream)
		if opts.StreamHandler != nil {
			logGroup.GET("/task-logs/export", middleware.RequirePermission("task_log:export"), opts.StreamHandler.ExportTaskLogs)
		}
	}

	// M5：回填（补救）闭环（03 §6）
	// M6：SSE 统一网关（24 §6.1）——ticket 鉴权 + 频道订阅
	if opts.StreamHandler != nil {
		streamGroup := apiV1.Group("/stream", middleware.AuthMiddleware(opts.Auth))
		streamGroup.GET("/ticket", opts.StreamHandler.IssueTicket)
		// 订阅端点用 ticket 鉴权，故不挂 AuthMiddleware（EventSource 无法带 Header）。
		apiV1.GET("/stream/:channel", opts.StreamHandler.Stream)
	}

	// M5：规则包导入导出（12 §四/§5）
	if opts.QcPackageHandler != nil {
		packageGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		packageGroup.POST("/qc/packages/import", middleware.RequirePermission("qc_package:import"), opts.QcPackageHandler.PreviewImport)
		packageGroup.GET("/qc/packages/imports", middleware.RequirePermission("qc_package:preview"), opts.QcPackageHandler.ListImports)
		packageGroup.GET("/qc/packages/imports/:import_batch_id", middleware.RequirePermission("qc_package:preview"), opts.QcPackageHandler.GetImport)
		packageGroup.POST("/qc/packages/imports/:import_batch_id/apply", middleware.RequirePermission("qc_package:import"), opts.QcPackageHandler.ApplyImport)
		// 12 §5.3.3：复核（重新核验 + needs_verify 清位）与字段核验明细。
		packageGroup.POST("/qc/packages/imports/:import_batch_id/recheck", middleware.RequirePermission("qc_package:recheck"), opts.QcPackageHandler.RecheckImport)
		packageGroup.GET("/qc/packages/imports/:import_batch_id/field-report", middleware.RequirePermission("qc_package:preview"), opts.QcPackageHandler.FieldReport)
		packageGroup.POST("/qc/packages/export", middleware.RequirePermission("qc_package:export"), opts.QcPackageHandler.ExportPackage)
		packageGroup.GET("/qc/packages/exports", middleware.RequirePermission("qc_package:export"), opts.QcPackageHandler.ListExports)
		// 03 §7.1：后台作业查询（进度经 SSE pkg_import_progress 推送）。
		if opts.JobHandler != nil {
			packageGroup.GET("/jobs", middleware.RequirePermission("task:view"), opts.JobHandler.List)
			packageGroup.GET("/jobs/:job_id", middleware.RequirePermission("task:view"), opts.JobHandler.Get)
		}
	}

	// 18 §3.2 / 25 §3.2：采集批次查询与封存/解封。
	if opts.BatchHandler != nil && opts.Auth != nil {
		batchGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		batchGroup.GET("/batches", middleware.RequirePermission("batch:view"), opts.BatchHandler.List)
		batchGroup.GET("/batches/:batch_id", middleware.RequirePermission("batch:view"), opts.BatchHandler.Get)
		batchGroup.POST("/batches/:batch_id/seal", middleware.RequirePermission("batch:seal"), opts.BatchHandler.Seal)
		batchGroup.POST("/batches/:batch_id/unseal", middleware.RequirePermission("batch:unseal"), opts.BatchHandler.Unseal)
	}

	// 19 §五/§六、25 §3.6：系统管理（用户/角色/权限点/租户/组织/字典）。
	if opts.SystemHandler != nil && opts.Auth != nil {
		systemGroup := apiV1.Group("/system", middleware.AuthMiddleware(opts.Auth))
		systemGroup.GET("/users", middleware.RequirePermission("system:user.manage"), opts.SystemHandler.ListUsers)
		systemGroup.PATCH("/users/:user_id/status", middleware.RequirePermission("system:user.manage"), opts.SystemHandler.UpdateUserStatus)
		systemGroup.GET("/roles", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.ListRoles)
		systemGroup.PUT("/roles/:role_id/permissions", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.UpdateRolePermissions)
		// 角色管理：支持新建自定义角色与自定义权限（19 §二；系统内置角色不可删）。
		systemGroup.POST("/roles", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.CreateRole)
		systemGroup.PUT("/roles/:role_id", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.UpdateRole)
		systemGroup.DELETE("/roles/:role_id", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.DeleteRole)
		systemGroup.GET("/roles/:role_id/permissions", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.ListRolePermissions)
		systemGroup.GET("/permissions", middleware.RequirePermission("system:role.manage"), opts.SystemHandler.ListPermissions)
		systemGroup.GET("/tenants", middleware.RequirePermission("system:tenant.manage"), opts.SystemHandler.ListTenants)
		systemGroup.GET("/orgs", middleware.RequirePermission("org:view"), opts.SystemHandler.ListOrgUnits)
		systemGroup.GET("/dicts", middleware.RequirePermission("dictionary:view"), opts.SystemHandler.ListDictionaries)
		systemGroup.GET("/dicts/:dict_id/entries", middleware.RequirePermission("dictionary:view"), opts.SystemHandler.ListDictionaryEntries)
	}

	// 20 §七、25 §3.6：目标系统凭证管理（只登记 secret 引用，不接收/不显示明文）。
	// 权限按页面口径统一为 setting:manage（平台配置）；凭证按租户隔离，平台管理员需先选目标租户。
	if opts.CredentialHandler != nil && opts.Auth != nil {
		credentialGroup := apiV1.Group("/system", middleware.AuthMiddleware(opts.Auth))
		credentialGroup.GET("/credentials",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.List)
		credentialGroup.POST("/credentials",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.Create)
		credentialGroup.GET("/credentials/:credential_id",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.Get)
		credentialGroup.PUT("/credentials/:credential_id",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.Update)
		credentialGroup.POST("/credentials/:credential_id/rotate",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.Rotate)
		credentialGroup.POST("/credentials/:credential_id/revoke",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.Revoke)
		// 引用可用性检查：独立资源前缀（避免与 /credentials/:credential_id 的通配符冲突）。
		credentialGroup.POST("/credential-refs/check",
			middleware.RequirePermission("setting:manage"), opts.CredentialHandler.CheckRef)
	}

	// M3：用户面任务编排与 Agent 管理
	if opts.TaskHandler != nil && opts.Auth != nil {
		taskGroup := apiV1.Group("", middleware.AuthMiddleware(opts.Auth))
		taskGroup.POST("/tasks/dispatch", middleware.RequirePermission("task:dispatch"), opts.TaskHandler.Dispatch)
		taskGroup.GET("/workflows", middleware.RequirePermission("workflow:view"), opts.TaskHandler.ListWorkflows)

		// 平台配置（19 §二）：管理页需 setting:manage；策略快照对登录用户开放。
		if opts.SettingHandler != nil {
			settingGroup := apiV1.Group("/settings", middleware.AuthMiddleware(opts.Auth))
			settingGroup.GET("", middleware.RequirePermission("setting:manage"), opts.SettingHandler.List)
			settingGroup.PUT("", middleware.RequirePermission("setting:manage"), opts.SettingHandler.Update)
			settingGroup.GET("/policies", opts.SettingHandler.Policies)
		}

		// 导出审批（20 §4.2）：提交/撤回只需登录（审批不授予导出权限），决策需 export:approve。
		if opts.ExportApprovalHandler != nil {
			approvalGroup := apiV1.Group("/export-approvals", middleware.AuthMiddleware(opts.Auth))
			approvalGroup.GET("", opts.ExportApprovalHandler.List)
			approvalGroup.POST("", opts.ExportApprovalHandler.Submit)
			approvalGroup.GET("/:approval_id", opts.ExportApprovalHandler.Get)
			approvalGroup.POST("/:approval_id/cancel", opts.ExportApprovalHandler.Cancel)
			approvalGroup.POST("/:approval_id/approve",
				middleware.RequirePermission("export:approve"), opts.ExportApprovalHandler.Approve)
			approvalGroup.POST("/:approval_id/reject",
				middleware.RequirePermission("export:approve"), opts.ExportApprovalHandler.Reject)
		}

		// 下发模板 CRUD（08 §六）：模板是下发配置的复用件，故统一要求 task:dispatch。
		if opts.DispatchTemplateHandler != nil {
			templateGroup := apiV1.Group("/dispatch-templates", middleware.AuthMiddleware(opts.Auth))
			templateGroup.GET("", middleware.RequirePermission("task:dispatch"), opts.DispatchTemplateHandler.List)
			templateGroup.POST("", middleware.RequirePermission("task:dispatch"), opts.DispatchTemplateHandler.Create)
			templateGroup.GET("/:template_id", middleware.RequirePermission("task:dispatch"), opts.DispatchTemplateHandler.Get)
			templateGroup.PUT("/:template_id", middleware.RequirePermission("task:dispatch"), opts.DispatchTemplateHandler.Update)
			templateGroup.DELETE("/:template_id", middleware.RequirePermission("task:dispatch"), opts.DispatchTemplateHandler.Delete)
		}
		taskGroup.GET("/runs", middleware.RequirePermission("task:view"), opts.TaskHandler.ListRuns)
		taskGroup.GET("/runs/:run_id", middleware.RequirePermission("task:view"), opts.TaskHandler.GetRun)
		taskGroup.POST("/runs/:run_id/cancel", middleware.RequirePermission("task:cancel"), opts.TaskHandler.CancelRun)
		// 注册码在 Agent 存在之前签发（绑定 tenant_id + agent_name），故不挂 agent_id 路径参数。
		taskGroup.POST("/agents/enrollment", middleware.RequirePermission("agent:register"), opts.TaskHandler.CreateEnrollment)
		taskGroup.POST("/agents/:agent_id/revoke", middleware.RequirePermission("agent:revoke"), opts.TaskHandler.RevokeAgent)
		// 凭证轮换（16 §四：管理端 regenerate）——属"管理"动作，故要求 agent:manage。
		taskGroup.POST("/agents/:agent_id/rotate", middleware.RequirePermission("agent:manage"), opts.TaskHandler.RotateAgentCredential)
		// 客户端证书绑定（16 §4.1 mTLS 主方案）：与轮换同权限域。
		taskGroup.POST("/agents/:agent_id/certificate", middleware.RequirePermission("agent:manage"), opts.TaskHandler.BindAgentCertificate)
		if opts.AgentHandler != nil {
			// 09 §5：Agent 监控视图与资源曲线。
			taskGroup.GET("/agents/monitor", middleware.RequirePermission("agent:view"), opts.AgentHandler.Overview)
			taskGroup.GET("/agents/:agent_id/metrics", middleware.RequirePermission("agent:view"), opts.AgentHandler.MetricsHistory)
		}
	}

	// ---- 机器面（14 §4.3~§4.6、16 §三）：独立凭证通道，不接收用户 JWT ----
	agentV1 := engine.Group("/agent/v1")
	// 引导接口：无凭证，靠一次性 enrollment_token 防护（16 §3.1）。
	if opts.AgentHandler != nil {
		agentV1.POST("/register", opts.AgentHandler.Register)
	}
	if opts.AgentHandler != nil && opts.AgentAuth != nil {
		// 机器面鉴权策略（16 §S-2）：启用 mTLS 时按证书解析身份，token 回退默认关闭。
		agentPolicy := middleware.AgentAuthPolicy{
			MTLSPrimary:        opts.Config != nil && opts.Config.Auth.Agent.MTLSEnabled,
			AllowTokenFallback: opts.Config == nil || opts.Config.Auth.Agent.AllowTokenFallback,
			TrustedProxyHeader: opts.Config != nil && opts.Config.Auth.Agent.TrustedProxyHeader,
		}
		agentSecured := agentV1.Group("", middleware.AgentAuthMiddleware(opts.AgentAuth, agentPolicy))
		// 心跳：吊销后仍可用（排空状态机，16 §3.3）。
		agentSecured.POST("/heartbeat", opts.AgentHandler.Heartbeat)
		// 证书续期（16 §4.1）：当前客户端证书认证下提交新 CSR；吊销后不可续期（handler 校验仅 mTLS 可续期）。
		agentSecured.POST("/certificate/renew", middleware.RequireAgentNotRevoked(), opts.AgentHandler.RenewCertificate)
		// 业务端点：需凭证有效且未被吊销、非 offline。
		active := agentSecured.Group("", middleware.RequireAgentNotRevoked(), middleware.RequireAgentActive())
		active.POST("/tasks:claim", opts.AgentHandler.Claim)
		active.POST("/capture-results", opts.AgentHandler.SubmitResult)
		// 目标凭证取用（20 §七、task-12）：Agent 已注册、非吊销、非 offline；身份/租户取自
		// 机器面凭证；默认关闭（503），开启后每次成功取用同步写 credential.use 审计。
		active.POST("/credentials:acquire", opts.AgentHandler.AcquireCredentials)
		// 工作流注册与契约上报（06 §2.2-2.3/§十六、16 §3.3）：Agent 已注册、非吊销、
		// 非 offline；身份取自凭证，契约走既有生命周期，工作流版本/绑定同事务落库。
		active.POST("/workflows/register", opts.AgentHandler.RegisterWorkflow)
		// 场景菜单上报（25 §三）：workflow 侧声明它负责的业务场景菜单，
		// 平台校验（路由白名单/https/权限点存在性）后按租户+权限展示。
		active.PUT("/scene-menus", opts.AgentHandler.ReportSceneMenus)
		active.POST("/runs/:run_id/accept", opts.AgentHandler.HandleRunLifecycle(service.RunAccept))
		active.POST("/runs/:run_id/reject", opts.AgentHandler.HandleRunLifecycle(service.RunReject))
		active.POST("/runs/:run_id/complete", opts.AgentHandler.HandleRunLifecycle(service.RunComplete))
		active.POST("/runs/:run_id/failed", opts.AgentHandler.HandleRunLifecycle(service.RunFailed))
		active.POST("/runs/:run_id/progress", opts.AgentHandler.HandleRunLifecycle(service.RunAccept))
		if opts.TaskLogHandler != nil {
			// 日志上报（11 §5.3）：机器面凭证，tenant/agent 由服务端解析。
			active.POST("/logs", opts.TaskLogHandler.Report)
		}
	}

	return engine
}

// ginMode 把配置模式映射为 gin 运行模式。
func ginMode(mode string) string {
	if mode == "release" {
		return gin.ReleaseMode
	}
	return gin.DebugMode
}
