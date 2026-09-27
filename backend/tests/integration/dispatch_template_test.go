//go:build integration

// Package integration 的任务下发模板用例（08 §六）。
//
// 覆盖：创建 → 列表/详情 → 更新 → 同名冲突（可操作提示） → 执行配置越界被拒 →
// 删除 → 删除后读取 404。
package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// newDispatchTemplateEnv 装配下发模板服务。
func newDispatchTemplateEnv(t *testing.T) (*service.DispatchTemplateService, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	svc := service.NewDispatchTemplateService(pool, repository.NewDispatchTemplateRepository(), audit, testLogger())
	return svc, pool
}

// TestDispatchTemplateCRUD 覆盖模板 CRUD 全链路与约束。
func TestDispatchTemplateCRUD(t *testing.T) {
	svc, _ := newDispatchTemplateEnv(t)
	ctx := context.Background()
	name := uniqueCode("tmpl_dispatch")

	input := service.DispatchTemplateInput{
		TenantID:     1,
		TemplateName: name,
		WorkflowCode: "wf_capture_basic",
		AgentExecutionConfig: map[string]any{
			"process_count": 4, "task_timeout_seconds": 300, "max_retries": 2,
		},
		WorkflowRuntimeConfig: map[string]any{"page_size": 500},
		DataSourceType:        "query",
		Actor:                 testActor(),
	}

	created, err := svc.CreateDispatchTemplate(ctx, input)
	if err != nil {
		t.Fatalf("创建模板失败: %v", err)
	}
	if created.ID <= 0 || created.TemplateName != name {
		t.Fatalf("创建结果不正确: %+v", created)
	}
	// jsonb 往返：数值与嵌套结构都要还原（前端靠它回填表单）。
	if created.AgentExecutionConfig["process_count"] != float64(4) {
		t.Fatalf("执行配置未正确回读: %+v", created.AgentExecutionConfig)
	}
	if created.WorkflowRuntimeConfig["page_size"] != float64(500) {
		t.Fatalf("运行时配置未正确回读: %+v", created.WorkflowRuntimeConfig)
	}

	// 列表应包含该模板。
	list, total, err := svc.ListDispatchTemplates(ctx, 1, 1, 200)
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	if total == 0 {
		t.Fatal("列表总数应 > 0")
	}
	found := false
	for _, item := range list {
		if item.ID == created.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("列表未包含新建模板 #%d", created.ID)
	}

	// 详情。
	detail, err := svc.GetDispatchTemplate(ctx, 1, created.ID)
	if err != nil || detail.ID != created.ID {
		t.Fatalf("详情读取失败: %+v err=%v", detail, err)
	}

	// 同名冲突 → 业务冲突且提示可操作。
	_, err = svc.CreateDispatchTemplate(ctx, input)
	if err == nil {
		t.Fatal("同名模板应被拒绝")
	}
	if apperr.CodeOf(err) != apperr.CodeCommonConflict || !strings.Contains(err.Error(), "同名") {
		t.Fatalf("同名冲突应给出可操作提示，实际: %v", err)
	}

	// 执行配置越界：process_count=99 应被拒（模板是复用件，存进去会污染后续每次下发）。
	if _, err := svc.CreateDispatchTemplate(ctx, service.DispatchTemplateInput{
		TenantID: 1, TemplateName: name + "_bad", WorkflowCode: "wf_capture_basic",
		AgentExecutionConfig: map[string]any{"process_count": 99, "task_timeout_seconds": 300},
		Actor:                testActor(),
	}); err == nil || !strings.Contains(err.Error(), "process_count") {
		t.Fatalf("越界 process_count 应被拒，实际: %v", err)
	}
	// task_timeout_seconds < 30 同样被拒。
	if _, err := svc.CreateDispatchTemplate(ctx, service.DispatchTemplateInput{
		TenantID: 1, TemplateName: name + "_bad2", WorkflowCode: "wf_capture_basic",
		AgentExecutionConfig: map[string]any{"process_count": 2, "task_timeout_seconds": 5},
		Actor:                testActor(),
	}); err == nil || !strings.Contains(err.Error(), "task_timeout_seconds") {
		t.Fatalf("超时过小应被拒，实际: %v", err)
	}

	// 更新（改名 + 改配置）。
	updated, err := svc.UpdateDispatchTemplate(ctx, service.DispatchTemplateInput{
		TenantID: 1, TemplateID: created.ID, TemplateName: name + "_v2", WorkflowCode: "wf_capture_basic",
		AgentExecutionConfig:  map[string]any{"process_count": 8, "task_timeout_seconds": 600},
		WorkflowRuntimeConfig: map[string]any{"page_size": 1000},
		DataSourceType:        "query",
		Actor:                 testActor(),
	})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if updated.TemplateName != name+"_v2" || updated.AgentExecutionConfig["process_count"] != float64(8) {
		t.Fatalf("更新结果不正确: %+v", updated)
	}

	// 删除 → 再读 404。
	if err := svc.DeleteDispatchTemplate(ctx, 1, created.ID, testActor()); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := svc.GetDispatchTemplate(ctx, 1, created.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("删除后应 404，实际: %v", err)
	}
	// 重复删除 → 404（幂等语义由调用方决定，这里断言明确报错而不是静默成功）。
	if err := svc.DeleteDispatchTemplate(ctx, 1, created.ID, testActor()); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("重复删除应报不存在，实际: %v", err)
	}
}

// TestDispatchTemplateTenantIsolation 验证模板按租户隔离（RLS + 显式校验）。
func TestDispatchTemplateTenantIsolation(t *testing.T) {
	svc, pool := newDispatchTemplateEnv(t)
	ctx := context.Background()

	name := uniqueCode("tmpl_tenant")
	created, err := svc.CreateDispatchTemplate(ctx, service.DispatchTemplateInput{
		TenantID: 1, TemplateName: name, WorkflowCode: "wf_capture_basic",
		AgentExecutionConfig: map[string]any{"process_count": 1, "task_timeout_seconds": 60},
		Actor:                testActor(),
	})
	if err != nil {
		t.Fatalf("创建模板失败: %v", err)
	}

	// 另一租户读取：既不是自己的模板，走 RLS 后应为 404（不泄露存在性）。
	otherTenant := int64(2)
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1)`, otherTenant).Scan(&exists); err != nil {
		t.Fatalf("查询租户失败: %v", err)
	}
	if !exists {
		t.Skip("集成库中不存在租户 2，跳过跨租户断言")
	}
	if _, err := svc.GetDispatchTemplate(ctx, otherTenant, created.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户读取应为 404（不泄露存在性），实际: %v", err)
	}
	// 收尾：删除本租户模板，避免污染列表。
	if err := svc.DeleteDispatchTemplate(ctx, 1, created.ID, testActor()); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
}
