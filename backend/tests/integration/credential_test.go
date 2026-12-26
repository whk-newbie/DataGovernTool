//go:build integration

// Package integration 的目标系统凭证用例（20 §七、25 §3.6；迁移 000027）。
//
// 覆盖：非法引用（裸明文）被拒 → 登记（版本 1）→ 同租户重复引用冲突 → 跨租户不可见
// → 轮换（版本 2、旧版本退役保留）→ 吊销（终态）→ 吊销后轮换被拒（不可恢复）
// → 列表状态筛选 → credential.* 审计落库（异步，轮询等待）。
//
// 说明：用例只登记引用（env:DGP_IT_CRED_*），不解析、不读取任何密钥值；
// 凭证不会注入 Agent 运行时（本任务边界，见实现说明）。
package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// credentialEnv 聚合凭证被测依赖。
type credentialEnv struct {
	pool    *pgxpool.Pool
	service *service.CredentialService
	audit   *service.AuditService
}

// newCredentialEnv 装配凭证服务（需要 PostgreSQL + 已应用 000027 迁移）。
func newCredentialEnv(t *testing.T) *credentialEnv {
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

	svc := service.NewCredentialService(pool, repository.NewCredentialRepository(), audit, testLogger())
	return &credentialEnv{pool: pool, service: svc, audit: audit}
}

// waitCredentialAudit 轮询等待指定凭证动作的审计落库（审计为异步队列写入）。
func waitCredentialAudit(t *testing.T, env *credentialEnv, scope database.Scope, action, resourceName string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		records, _, err := env.audit.SearchAuditLogs(ctx, scope, repository.AuditQuery{
			Action: action, ResourceType: "target_credential", Page: 1, PageSize: 20,
		})
		if err != nil {
			t.Fatalf("查询审计失败: %v", err)
		}
		for _, record := range records {
			if record.ResourceName == resourceName {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("未在时限内查到审计：action=%s name=%s", action, resourceName)
}

// TestCredentialRegistryLifecycle 覆盖凭证登记/轮换/吊销与租户隔离、审计。
func TestCredentialRegistryLifecycle(t *testing.T) {
	env := newCredentialEnv(t)
	ctx := context.Background()
	actor := testActor()
	scope1 := database.TenantScope(1)
	scope2 := database.TenantScope(2)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	name := "it_cred_" + suffix
	refV1 := "env:DGP_IT_CRED_V1_" + suffix
	refV2 := "env:DGP_IT_CRED_V2_" + suffix

	// 1) 裸明文（无受支持前缀）必须被拒绝：凭证表只接收 secret 引用。
	if _, err := env.service.CreateCredential(ctx, service.CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: name + "_bad", SecretRef: "raw-password-value",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("裸明文引用应被拒绝，实际: %v", err)
	}

	// 2) 登记：版本 1、active。
	created, err := env.service.CreateCredential(ctx, service.CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: name, TargetSystem: "it_system",
		Description: "integration credential", SecretRef: refV1,
	})
	if err != nil {
		t.Fatalf("登记凭证失败: %v", err)
	}
	if created.CurrentVersion != 1 || created.SecretRef != refV1 ||
		created.Status != repository.CredentialStatusActive {
		t.Fatalf("登记结果不符: %+v", created)
	}

	// 3) 同租户同引用冲突（同一租户引用唯一）。
	if _, err := env.service.CreateCredential(ctx, service.CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: name + "_dup", SecretRef: refV1,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("同租户同引用应冲突，实际: %v", err)
	}

	// 4) 租户隔离：另一个租户看不到、改不了。
	if _, _, err := env.service.GetCredential(ctx, scope2, created.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户详情应不存在，实际: %v", err)
	}
	if _, err := env.service.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, Reason: "越权",
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户吊销应不存在，实际: %v", err)
	}

	// 5) 轮换：版本推进到 2；旧版本退役保留。
	rotated, err := env.service.RotateCredential(ctx, service.RotateTargetCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID, SecretRef: refV2, Reason: "integration rotate",
	})
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	if rotated.CurrentVersion != 2 || rotated.SecretRef != refV2 {
		t.Fatalf("轮换结果不符: %+v", rotated)
	}
	_, versions, err := env.service.GetCredential(ctx, scope1, created.ID)
	if err != nil {
		t.Fatalf("查询版本失败: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("轮换后应有 2 个版本，实际 %d", len(versions))
	}
	statusByVersion := map[int]string{}
	for _, version := range versions {
		statusByVersion[version.Version] = version.Status
	}
	if statusByVersion[1] != repository.CredentialVersionRetired || statusByVersion[2] != repository.CredentialVersionActive {
		t.Fatalf("版本状态不符: %v", statusByVersion)
	}

	// 6) 吊销：终态；原因必填。
	if _, err := env.service.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("吊销缺原因应被拒绝，实际: %v", err)
	}
	revoked, err := env.service.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID, Reason: "integration revoke",
	})
	if err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if revoked.Status != repository.CredentialStatusRevoked || revoked.RevokedAt == nil {
		t.Fatalf("吊销结果不符: %+v", revoked)
	}

	// 7) 吊销不可恢复：轮换与重复吊销都被拒绝。
	if _, err := env.service.RotateCredential(ctx, service.RotateTargetCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID,
		SecretRef: "env:DGP_IT_CRED_V3_" + suffix,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已吊销凭证不可轮换，实际: %v", err)
	}
	if _, err := env.service.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID, Reason: "再次吊销",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已吊销凭证不可重复吊销，实际: %v", err)
	}

	// 8) 列表筛选：按名称 + 状态 revoked。
	list, total, err := env.service.ListCredentials(ctx, service.ListCredentialsInput{
		Scope: scope1, Keyword: name, Status: repository.CredentialStatusRevoked, Page: 1, PageSize: 20,
	})
	if err != nil {
		t.Fatalf("查询列表失败: %v", err)
	}
	if total != 1 || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("列表筛选不符: total=%d items=%+v", total, list)
	}

	// 9) 审计：create / rotate / revoke 落库（异步，轮询等待）。
	for _, action := range []string{
		service.AuditActionCredentialCreate, service.AuditActionCredentialRotate,
		service.AuditActionCredentialRevoke,
	} {
		waitCredentialAudit(t, env, scope1, action, name)
	}
}
