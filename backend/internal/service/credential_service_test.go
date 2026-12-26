package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// ---- 内存仓储：模拟 000027 的约束与租户隔离（单测不依赖 PostgreSQL）----

type fakeCredentialRepo struct {
	nextID        int64
	nextVersionID int64
	creds         map[int64]*repository.Credential
	versions      map[int64][]*repository.CredentialVersion
}

func newFakeCredentialRepo() *fakeCredentialRepo {
	return &fakeCredentialRepo{
		creds:    map[int64]*repository.Credential{},
		versions: map[int64][]*repository.CredentialVersion{},
	}
}

func cloneCredential(c repository.Credential) repository.Credential {
	copyCred := c
	if c.LastRotatedAt != nil {
		value := *c.LastRotatedAt
		copyCred.LastRotatedAt = &value
	}
	if c.NextRotationAt != nil {
		value := *c.NextRotationAt
		copyCred.NextRotationAt = &value
	}
	if c.RevokedAt != nil {
		value := *c.RevokedAt
		copyCred.RevokedAt = &value
	}
	return copyCred
}

func cloneVersion(v repository.CredentialVersion) repository.CredentialVersion {
	copyVersion := v
	if v.RetiredAt != nil {
		value := *v.RetiredAt
		copyVersion.RetiredAt = &value
	}
	return copyVersion
}

// versionRefExistsLocked 判断租户内版本表是否已登记该引用。
func (f *fakeCredentialRepo) versionRefExistsLocked(tenantID int64, ref string) bool {
	for _, list := range f.versions {
		for _, item := range list {
			if item.TenantID == tenantID && item.SecretRef == ref {
				return true
			}
		}
	}
	return false
}

func (f *fakeCredentialRepo) List(_ context.Context, _ pgx.Tx, filter repository.CredentialFilter) ([]repository.Credential, int64, error) {
	keyword := strings.ToLower(filter.Keyword)
	matched := make([]repository.Credential, 0)
	for _, cred := range f.creds {
		if cred.TenantID != filter.TenantID {
			continue
		}
		if filter.Status != "" && cred.Status != filter.Status {
			continue
		}
		if filter.TargetSystem != "" && cred.TargetSystem != filter.TargetSystem {
			continue
		}
		if keyword != "" {
			haystack := strings.ToLower(cred.Name + " " + cred.TargetSystem + " " + cred.SecretRef + " " + cred.Description)
			if !strings.Contains(haystack, keyword) {
				continue
			}
		}
		matched = append(matched, cloneCredential(*cred))
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].ID > matched[j].ID })
	total := int64(len(matched))
	page, pageSize := filter.Page, filter.PageSize
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	start := (page - 1) * pageSize
	if start >= len(matched) {
		return []repository.Credential{}, total, nil
	}
	end := start + pageSize
	if end > len(matched) {
		end = len(matched)
	}
	return matched[start:end], total, nil
}

func (f *fakeCredentialRepo) Find(_ context.Context, _ pgx.Tx, tenantID, credentialID int64) (*repository.Credential, error) {
	cred, ok := f.creds[credentialID]
	if !ok || cred.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	copyCred := cloneCredential(*cred)
	return &copyCred, nil
}

func (f *fakeCredentialRepo) ListVersions(_ context.Context, _ pgx.Tx, tenantID, credentialID int64) ([]repository.CredentialVersion, error) {
	cred, ok := f.creds[credentialID]
	if !ok || cred.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	list := append([]*repository.CredentialVersion(nil), f.versions[credentialID]...)
	sort.Slice(list, func(i, j int) bool { return list[i].Version > list[j].Version })
	result := make([]repository.CredentialVersion, 0, len(list))
	for _, item := range list {
		result = append(result, cloneVersion(*item))
	}
	return result, nil
}

func (f *fakeCredentialRepo) ExistsByName(_ context.Context, _ pgx.Tx, tenantID int64, name string, excludeID int64) (bool, error) {
	for _, cred := range f.creds {
		if cred.TenantID == tenantID && cred.Name == name && cred.ID != excludeID {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeCredentialRepo) RefExists(_ context.Context, _ pgx.Tx, tenantID int64, secretRef string) (bool, error) {
	if f.versionRefExistsLocked(tenantID, secretRef) {
		return true, nil
	}
	for _, cred := range f.creds {
		if cred.TenantID == tenantID && cred.SecretRef == secretRef {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeCredentialRepo) Insert(_ context.Context, _ pgx.Tx, cred repository.Credential) (*repository.Credential, error) {
	for _, other := range f.creds {
		if other.TenantID == cred.TenantID && other.Name == cred.Name {
			return nil, repository.ErrConflict
		}
		if other.TenantID == cred.TenantID && other.Status == repository.CredentialStatusActive && other.SecretRef == cred.SecretRef {
			return nil, repository.ErrConflict
		}
	}
	f.nextID++
	now := time.Now().UTC()
	stored := cred
	stored.ID = f.nextID
	stored.Status = repository.CredentialStatusActive
	stored.CurrentVersion = 1
	stored.LastRotatedAt = nil
	stored.RevokedAt = nil
	stored.RevokedBy = ""
	stored.RevokeReason = ""
	stored.UpdatedBy = cred.CreatedBy
	stored.CreatedAt = now
	stored.UpdatedAt = now
	f.creds[stored.ID] = &stored
	copyCred := cloneCredential(stored)
	return &copyCred, nil
}

func (f *fakeCredentialRepo) InsertVersion(_ context.Context, _ pgx.Tx, version repository.CredentialVersion) (*repository.CredentialVersion, error) {
	cred, ok := f.creds[version.CredentialID]
	if !ok || cred.TenantID != version.TenantID {
		return nil, repository.ErrNotFound
	}
	hasActive := false
	for _, existing := range f.versions[version.CredentialID] {
		if existing.Version == version.Version {
			return nil, repository.ErrConflict
		}
		if existing.Status == repository.CredentialVersionActive {
			hasActive = true
		}
	}
	if hasActive || f.versionRefExistsLocked(version.TenantID, version.SecretRef) {
		return nil, repository.ErrConflict
	}
	f.nextVersionID++
	stored := version
	stored.ID = f.nextVersionID
	stored.Status = repository.CredentialVersionActive
	stored.CreatedAt = time.Now().UTC()
	f.versions[version.CredentialID] = append(f.versions[version.CredentialID], &stored)
	copyVersion := cloneVersion(stored)
	return &copyVersion, nil
}

func (f *fakeCredentialRepo) UpdateMetadata(_ context.Context, _ pgx.Tx, in repository.CredentialMetadataUpdate) (*repository.Credential, error) {
	cred, ok := f.creds[in.CredentialID]
	if !ok || cred.TenantID != in.TenantID {
		return nil, repository.ErrNotFound
	}
	for _, other := range f.creds {
		if other.TenantID == in.TenantID && other.Name == in.Name && other.ID != cred.ID {
			return nil, repository.ErrConflict
		}
	}
	cred.Name = in.Name
	cred.TargetSystem = in.TargetSystem
	cred.Description = in.Description
	cred.NextRotationAt = in.NextRotationAt
	cred.UpdatedBy = in.UpdatedBy
	cred.UpdatedAt = time.Now().UTC()
	copyCred := cloneCredential(*cred)
	return &copyCred, nil
}

func (f *fakeCredentialRepo) Rotate(_ context.Context, _ pgx.Tx, in repository.CredentialRotation) (*repository.Credential, error) {
	cred, ok := f.creds[in.CredentialID]
	if !ok || cred.TenantID != in.TenantID {
		return nil, repository.ErrNotFound
	}
	if cred.Status != repository.CredentialStatusActive || cred.CurrentVersion != in.FromVersion {
		return nil, repository.ErrConflict
	}
	if f.versionRefExistsLocked(in.TenantID, in.NewSecretRef) {
		return nil, repository.ErrConflict
	}
	now := time.Now().UTC()
	retired := false
	for _, item := range f.versions[in.CredentialID] {
		if item.Version == in.FromVersion && item.Status == repository.CredentialVersionActive {
			item.Status = repository.CredentialVersionRetired
			item.RetiredAt = &now
			item.RetiredBy = in.Actor
			item.RetireReason = in.Reason
			retired = true
		}
	}
	if !retired {
		return nil, repository.ErrConflict
	}
	f.nextVersionID++
	f.versions[in.CredentialID] = append(f.versions[in.CredentialID], &repository.CredentialVersion{
		ID: f.nextVersionID, TenantID: in.TenantID, CredentialID: in.CredentialID,
		Version: in.ToVersion, SecretRef: in.NewSecretRef, Status: repository.CredentialVersionActive,
		Note: in.Reason, CreatedBy: in.Actor, CreatedAt: now,
	})
	cred.SecretRef = in.NewSecretRef
	cred.CurrentVersion = in.ToVersion
	cred.LastRotatedAt = &now
	cred.NextRotationAt = in.NextRotationAt
	cred.UpdatedBy = in.Actor
	cred.UpdatedAt = now
	copyCred := cloneCredential(*cred)
	return &copyCred, nil
}

func (f *fakeCredentialRepo) Revoke(_ context.Context, _ pgx.Tx, in repository.CredentialRevocation) (*repository.Credential, error) {
	cred, ok := f.creds[in.CredentialID]
	if !ok || cred.TenantID != in.TenantID {
		return nil, repository.ErrNotFound
	}
	if cred.Status != repository.CredentialStatusActive || cred.CurrentVersion != in.ExpectedVersion {
		return nil, repository.ErrConflict
	}
	now := time.Now().UTC()
	retired := false
	for _, item := range f.versions[in.CredentialID] {
		if item.Version == in.ExpectedVersion && item.Status == repository.CredentialVersionActive {
			item.Status = repository.CredentialVersionRetired
			item.RetiredAt = &now
			item.RetiredBy = in.Actor
			item.RetireReason = in.Reason
			retired = true
		}
	}
	if !retired {
		return nil, repository.ErrConflict
	}
	cred.Status = repository.CredentialStatusRevoked
	cred.RevokedAt = &now
	cred.RevokedBy = in.Actor
	cred.RevokeReason = in.Reason
	cred.UpdatedBy = in.Actor
	cred.UpdatedAt = now
	copyCred := cloneCredential(*cred)
	return &copyCred, nil
}

// fakeCredentialAuditor 捕获审计条目（替代 *AuditService，避免真实落库）。
type fakeCredentialAuditor struct {
	entries []repository.AuditEntry
}

func (f *fakeCredentialAuditor) RecordAsync(_ context.Context, entry repository.AuditEntry) {
	f.entries = append(f.entries, entry)
}

// credentialTestEnv 聚合被测服务、假仓储、假审计与日志缓冲。
type credentialTestEnv struct {
	service *CredentialService
	repo    *fakeCredentialRepo
	audit   *fakeCredentialAuditor
	logs    *bytes.Buffer
	scopes  []database.Scope
}

func newCredentialTestEnv(t *testing.T) *credentialTestEnv {
	t.Helper()
	return newCredentialTestEnvWithResolver(t, secret.Resolver{AllowLiteral: false})
}

// newCredentialTestEnvWithResolver 允许注入带 Vault 客户端的 Resolver（用于 vault:// 用例）。
func newCredentialTestEnvWithResolver(t *testing.T, resolver secret.Resolver) *credentialTestEnv {
	t.Helper()
	repo := newFakeCredentialRepo()
	auditor := &fakeCredentialAuditor{}
	logs := &bytes.Buffer{}
	env := &credentialTestEnv{repo: repo, audit: auditor, logs: logs}
	svc := &CredentialService{
		repo: repo, audit: auditor,
		log:      slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		resolver: resolver,
	}
	svc.runTx = func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error {
		// 凭证服务只能以**租户范围**访问数据库：不得用平台范围绕过租户边界。
		if scope.PlatformAdmin || scope.TenantID <= 0 {
			return fmt.Errorf("凭证服务不得使用非租户范围: %+v", scope)
		}
		env.scopes = append(env.scopes, scope)
		return fn(nil)
	}
	env.service = svc
	return env
}

func testCredentialActor() Actor {
	return Actor{UserID: 7, Username: "sysadmin", RequestIP: "127.0.0.1", TraceID: "trace-cred-1"}
}

func tenantScope(tenantID int64) database.Scope {
	return database.TenantScope(tenantID)
}

// ---- 纯逻辑：引用格式校验 ----

func TestValidateSecretRefAcceptsSupportedRefs(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		wantValue  string
		wantPrefix string
	}{
		{"env", "env:TARGET_PASSWORD", "env:TARGET_PASSWORD", CredentialRefKindEnv},
		{"env 去首尾空白", "  env:lower_case_var  ", "env:lower_case_var", CredentialRefKindEnv},
		{"file", "file:///run/secrets/target", "file:///run/secrets/target", CredentialRefKindFile},
		{"file 深路径", "file:///var/run/secrets/data.json", "file:///var/run/secrets/data.json", CredentialRefKindFile},
		{"vault", "vault://secret/target#password", "vault://secret/target#password", CredentialRefKindVault},
		{"vault 多段路径去空白", "  vault://kv/team/app/prod#api_key  ", "vault://kv/team/app/prod#api_key", CredentialRefKindVault},
		{"vault 字段含点/短横线/@", "vault://secret/a.b_c-d#pass.word-1@x", "vault://secret/a.b_c-d#pass.word-1@x", CredentialRefKindVault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := ValidateSecretRef(tc.input)
			if err != nil {
				t.Fatalf("应通过校验，实际报错: %v", err)
			}
			if ref.Value != tc.wantValue || ref.Prefix != tc.wantPrefix {
				t.Fatalf("归一化结果不符: %+v", ref)
			}
		})
	}
}

func TestValidateSecretRefRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"空":               "",
		"纯空白":             "   ",
		"裸明文":             "plain-secret-value",
		"env 缺变量名":        "env:",
		"env 非法变量名(数字开头)": "env:1ABC",
		"env 非法变量名(短横线)":  "env:A-B",
		"env 含空格":         "env:A B",
		"env 含换行":         "env:FOO\nbar",
		"file 缺路径":        "file://",
		"file 相对路径":       "file://relative/path",
		"file 目录":         "file:///run/secrets/",
		"file 上级路径段":      "file:///run/../etc/passwd",
		"file 当前路径段":      "file:///run/./secret",
		"vault 缺字段":       "vault://mysecret/target",
		"vault 缺路径":       "vault://mysecret#password",
		"vault 空挂载":       "vault:///target#password",
		"vault 空路径段":      "vault://mysecret//target#password",
		"vault 结尾斜杠":      "vault://mysecret/target/#password",
		"vault .. 路径段":    "vault://mysecret/../target#password",
		"vault 空字段":       "vault://mysecret/target#",
		"vault 多个 #":      "vault://mysecret/target#a#b",
		"vault 字段含 /":     "vault://mysecret/target#a/b",
		"vault 字段含 ?":     "vault://mysecret/target#a?b",
		"vault 字段含 &":     "vault://mysecret/target#a&b",
		"vault 挂载含非法字符":   "vault://se@cret/target#password",
		"vault 含空白":       "vault://se cret/target#password",
		"超长":              "env:" + strings.Repeat("A", maxCredentialSecretRefLength),
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateSecretRef(input); err == nil {
				t.Fatalf("非法引用 %q 应被拒绝", input)
			} else if apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
				t.Fatalf("应返回参数错误，实际 %v", err)
			}
		})
	}
}

// TestValidateSecretRefNeverEchoesInput 守住「误贴明文不泄漏」：格式错误信息不得回显用户输入。
func TestValidateSecretRefNeverEchoesInput(t *testing.T) {
	inputs := []string{
		"plain-secret-value",
		"P@ssw0rd-raw-password",
		"vault://topsecret#value",
		"vault://secret/target#bad field",
		"vault://mysecret/../credential-xyz",
		"file://relative/secret-xyz",
		"env:bad-name-xyz",
	}
	for _, input := range inputs {
		_, err := ValidateSecretRef(input)
		if err == nil {
			t.Fatalf("输入 %q 应被拒绝", input)
		}
		if strings.Contains(err.Error(), input) {
			t.Fatalf("错误信息不得回显输入 %q，实际: %s", input, err.Error())
		}
	}
}

func TestCredentialFieldValidation(t *testing.T) {
	if name, err := ValidateCredentialName("  广州妇幼登录凭证  "); err != nil || name != "广州妇幼登录凭证" {
		t.Fatalf("名称应被 trim 且通过: name=%q err=%v", name, err)
	}
	if _, err := ValidateCredentialName("   "); err == nil {
		t.Fatal("空名称应被拒绝")
	}
	if _, err := ValidateCredentialName(strings.Repeat("名", maxCredentialNameLength+1)); err == nil {
		t.Fatal("超长名称应被拒绝")
	}
	if _, err := ValidateCredentialName("名称\n换行"); err == nil {
		t.Fatal("名称含控制字符应被拒绝")
	}
	if value, err := ValidateTargetSystem(""); err != nil || value != "" {
		t.Fatalf("目标系统可空: value=%q err=%v", value, err)
	}
	if _, err := ValidateTargetSystem(strings.Repeat("x", maxCredentialTargetSystemLen+1)); err == nil {
		t.Fatal("超长目标系统应被拒绝")
	}
	if value, err := ValidateCredentialDescription("说明\n第二行"); err != nil || value != "说明\n第二行" {
		t.Fatalf("说明允许多行: value=%q err=%v", value, err)
	}
	if _, err := ValidateCredentialDescription(strings.Repeat("说", maxCredentialDescriptionLength+1)); err == nil {
		t.Fatal("超长说明应被拒绝")
	}
	if _, err := ValidateCredentialReason("  ", true); err == nil {
		t.Fatal("吊销原因必填")
	}
	if _, err := ValidateCredentialReason("  ", false); err != nil {
		t.Fatalf("轮换原因可空: %v", err)
	}
	if reason, err := ValidateCredentialReason(" 季度轮换 ", false); err != nil || reason != "季度轮换" {
		t.Fatalf("原因应被 trim: %q err=%v", reason, err)
	}
}

func TestCredentialTenantContextAndStateRules(t *testing.T) {
	if _, err := credentialTenantID(database.PlatformScope()); err == nil ||
		!strings.Contains(err.Error(), "选择目标租户") {
		t.Fatalf("平台管理员未选目标租户应被拒绝并给出指引，实际: %v", err)
	}
	// 即使 scope 标了 PlatformAdmin，只要带 TenantID 也只看该租户。
	tenantID, err := credentialTenantID(database.Scope{TenantID: 9, PlatformAdmin: true})
	if err != nil || tenantID != 9 {
		t.Fatalf("应只取 TenantID=9，实际 tenant=%d err=%v", tenantID, err)
	}
	if err := ensureCredentialMutable(repository.CredentialStatusActive); err != nil {
		t.Fatalf("active 应可变更: %v", err)
	}
	if err := ensureCredentialMutable(repository.CredentialStatusRevoked); err == nil ||
		!strings.Contains(err.Error(), "不可恢复") {
		t.Fatalf("revoked 应拒绝变更并说明不可恢复，实际: %v", err)
	}
	if nextCredentialVersion(1) != 2 || nextCredentialVersion(2) != 3 || nextCredentialVersion(0) != 1 {
		t.Fatal("版本推进规则不符（每次轮换 +1）")
	}
}

// ---- 服务：登记 → 轮换 → 吊销（版本推进 / 吊销不可恢复 / 审计 / 无明文）----

func TestCredentialLifecycleVersionsRevokeAndAudit(t *testing.T) {
	const (
		secretV1 = "first-super-secret-value-AAA"
		secretV2 = "second-super-secret-value-BBB"
	)
	t.Setenv("DGP_CRED_SECRET_V1", secretV1)
	t.Setenv("DGP_CRED_SECRET_V2", secretV2)
	env := newCredentialTestEnv(t)
	ctx := context.Background()
	actor := testCredentialActor()
	scope := tenantScope(1)

	// 1) 登记（初始版本 1）。
	created, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope, Actor: actor, Name: "广州妇幼登录凭证", TargetSystem: "gz_jcws",
		Description: "窗口采集登录", SecretRef: "env:DGP_CRED_SECRET_V1",
	})
	if err != nil {
		t.Fatalf("登记凭证失败: %v", err)
	}
	if created.ID <= 0 || created.Status != repository.CredentialStatusActive || created.CurrentVersion != 1 {
		t.Fatalf("登记结果不符: %+v", created)
	}
	if created.SecretRef != "env:DGP_CRED_SECRET_V1" || created.TenantID != 1 || created.CreatedBy != actor.Username {
		t.Fatalf("登记字段不符: %+v", created)
	}
	if created.LastRotatedAt != nil {
		t.Fatal("初始登记不算轮换，last_rotated_at 应为空")
	}

	// 详情：版本 1 条且为 active、备注初始登记。
	detail, versions, err := env.service.GetCredential(ctx, scope, created.ID)
	if err != nil {
		t.Fatalf("查询详情失败: %v", err)
	}
	if detail.ID != created.ID || len(versions) != 1 {
		t.Fatalf("详情不符: detail=%+v versions=%+v", detail, versions)
	}
	if versions[0].Version != 1 || versions[0].Status != repository.CredentialVersionActive ||
		versions[0].Note != "初始登记" {
		t.Fatalf("初始版本不符: %+v", versions[0])
	}

	// 2) 非法轮换：与当前引用相同 → 参数错误。
	if _, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, SecretRef: "env:DGP_CRED_SECRET_V1",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("轮换回当前引用应被拒绝，实际: %v", err)
	}

	// 3) 轮换：推进版本、旧版本退役保留。
	nextAt := time.Now().UTC().Add(90 * 24 * time.Hour).Truncate(time.Second)
	rotated, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID,
		SecretRef: "env:DGP_CRED_SECRET_V2", Reason: "季度轮换", NextRotationAt: &nextAt,
	})
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	if rotated.CurrentVersion != 2 || rotated.SecretRef != "env:DGP_CRED_SECRET_V2" ||
		rotated.Status != repository.CredentialStatusActive {
		t.Fatalf("轮换结果不符: %+v", rotated)
	}
	if rotated.LastRotatedAt == nil {
		t.Fatal("轮换后应有 last_rotated_at")
	}
	if rotated.NextRotationAt == nil || !rotated.NextRotationAt.Equal(nextAt) {
		t.Fatalf("下次轮换时间不符: %v", rotated.NextRotationAt)
	}

	_, versions, err = env.service.GetCredential(ctx, scope, created.ID)
	if err != nil {
		t.Fatalf("轮换后查询详情失败: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("轮换后应保留 2 个版本，实际 %d", len(versions))
	}
	byVersion := map[int]repository.CredentialVersion{}
	for _, item := range versions {
		byVersion[item.Version] = item
	}
	if byVersion[2].Status != repository.CredentialVersionActive ||
		byVersion[2].SecretRef != "env:DGP_CRED_SECRET_V2" || byVersion[2].Note != "季度轮换" {
		t.Fatalf("新版本记录不符: %+v", byVersion[2])
	}
	if byVersion[1].Status != repository.CredentialVersionRetired ||
		byVersion[1].SecretRef != "env:DGP_CRED_SECRET_V1" {
		t.Fatalf("旧版本应退役保留: %+v", byVersion[1])
	}
	if byVersion[1].RetiredAt == nil || byVersion[1].RetiredBy != actor.Username ||
		byVersion[1].RetireReason != "季度轮换" {
		t.Fatalf("旧版本退役信息不符: %+v", byVersion[1])
	}

	// 4) 试图轮换回已退役的旧引用 → 引用唯一（含历史版本）拦截。
	if _, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, SecretRef: "env:DGP_CRED_SECRET_V1",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("复用历史引用应被拒绝，实际: %v", err)
	}

	// 5) 吊销：必须先填原因。
	if _, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("吊销缺原因应被拒绝，实际: %v", err)
	}
	revoked, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Reason: "疑似泄露，立即吊销",
	})
	if err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if revoked.Status != repository.CredentialStatusRevoked || revoked.RevokedAt == nil ||
		revoked.RevokedBy != actor.Username || revoked.RevokeReason != "疑似泄露，立即吊销" {
		t.Fatalf("吊销结果不符: %+v", revoked)
	}
	if revoked.CurrentVersion != 2 || revoked.SecretRef != "env:DGP_CRED_SECRET_V2" {
		t.Fatalf("吊销不应改变版本/引用: %+v", revoked)
	}

	// 版本历史仍保留：2 条、全部 retired（当前版本也被退役）。
	_, versions, err = env.service.GetCredential(ctx, scope, created.ID)
	if err != nil {
		t.Fatalf("吊销后查询详情失败: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("吊销后版本记录应保留 2 条，实际 %d", len(versions))
	}
	for _, item := range versions {
		if item.Status != repository.CredentialVersionRetired {
			t.Fatalf("吊销后所有版本都应为 retired: %+v", item)
		}
	}

	// 6) 吊销不可恢复：轮换 / 重复吊销 / 修改元数据全部拒绝。
	if _, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, SecretRef: "env:DGP_CRED_SECRET_NEW",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict || !strings.Contains(err.Error(), "不可恢复") {
		t.Fatalf("已吊销凭证不可轮换，实际: %v", err)
	}
	if _, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Reason: "重复吊销",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已吊销凭证不可重复吊销，实际: %v", err)
	}
	if _, err := env.service.UpdateCredential(ctx, UpdateCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Name: "改名试探",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已吊销凭证不可修改，实际: %v", err)
	}
	// 终态未被这些尝试改变。
	after, _, err := env.service.GetCredential(ctx, scope, created.ID)
	if err != nil {
		t.Fatalf("终态复查失败: %v", err)
	}
	if after.Status != repository.CredentialStatusRevoked || after.CurrentVersion != 2 ||
		after.Name != "广州妇幼登录凭证" {
		t.Fatalf("吊销后的拒绝操作不应改变状态: %+v", after)
	}

	// 7) 审计：create / rotate / revoke 各一条（失败的尝试不产生审计），且不含任何密钥值。
	actions := make([]string, 0, len(env.audit.entries))
	for _, entry := range env.audit.entries {
		actions = append(actions, entry.Action)
		if entry.ResourceType != "target_credential" || entry.ResourceID == nil ||
			*entry.ResourceID != created.ID || entry.ResourceName != "广州妇幼登录凭证" {
			t.Fatalf("审计资源字段不符: %+v", entry)
		}
		if entry.TenantID == nil || *entry.TenantID != 1 || entry.Username != actor.Username ||
			entry.UserID == nil || *entry.UserID != actor.UserID || entry.ActionResult != "success" {
			t.Fatalf("审计主体字段不符: %+v", entry)
		}
		if strings.Contains(string(entry.RequestPayload), secretV1) ||
			strings.Contains(string(entry.RequestPayload), secretV2) {
			t.Fatalf("审计载荷不得包含密钥值: %s", string(entry.RequestPayload))
		}
	}
	wantActions := []string{AuditActionCredentialCreate, AuditActionCredentialRotate, AuditActionCredentialRevoke}
	if strings.Join(actions, ",") != strings.Join(wantActions, ",") {
		t.Fatalf("审计动作序列不符: got=%v want=%v", actions, wantActions)
	}

	// 载荷内容：登记含引用；轮换含新旧版本/引用/原因；吊销含版本/引用/原因。
	var createPayload, rotatePayload, revokePayload map[string]any
	if err := json.Unmarshal(env.audit.entries[0].RequestPayload, &createPayload); err != nil {
		t.Fatalf("登记审计载荷非 JSON: %v", err)
	}
	if createPayload["secret_ref"] != "env:DGP_CRED_SECRET_V1" || createPayload["version"].(float64) != 1 {
		t.Fatalf("登记审计载荷不符: %v", createPayload)
	}
	if err := json.Unmarshal(env.audit.entries[1].RequestPayload, &rotatePayload); err != nil {
		t.Fatalf("轮换审计载荷非 JSON: %v", err)
	}
	if rotatePayload["from_version"].(float64) != 1 || rotatePayload["to_version"].(float64) != 2 ||
		rotatePayload["old_secret_ref"] != "env:DGP_CRED_SECRET_V1" ||
		rotatePayload["new_secret_ref"] != "env:DGP_CRED_SECRET_V2" || rotatePayload["reason"] != "季度轮换" {
		t.Fatalf("轮换审计载荷不符: %v", rotatePayload)
	}
	if err := json.Unmarshal(env.audit.entries[2].RequestPayload, &revokePayload); err != nil {
		t.Fatalf("吊销审计载荷非 JSON: %v", err)
	}
	if revokePayload["version"].(float64) != 2 || revokePayload["secret_ref"] != "env:DGP_CRED_SECRET_V2" ||
		revokePayload["reason"] != "疑似泄露，立即吊销" {
		t.Fatalf("吊销审计载荷不符: %v", revokePayload)
	}

	// 8) 响应/日志不泄漏明文：日志缓冲与详情 JSON 都不含密钥值。
	logText := env.logs.String()
	if strings.Contains(logText, secretV1) || strings.Contains(logText, secretV2) {
		t.Fatalf("日志不得包含密钥值: %s", logText)
	}
	if !strings.Contains(logText, "广州妇幼登录凭证") {
		t.Fatalf("日志应包含凭证名称便于排障: %s", logText)
	}
	detailJSON, _ := json.Marshal(detail)
	if strings.Contains(string(detailJSON), secretV1) {
		t.Fatalf("详情响应不得包含密钥值: %s", string(detailJSON))
	}
	if strings.Contains(string(detailJSON), `"secret_value"`) {
		t.Fatalf("详情响应不应存在明文字段: %s", string(detailJSON))
	}
}

// TestCredentialTenantIsolation 验证租户隔离（应用层过滤 + 只允许租户范围访问）与租户内唯一。
func TestCredentialTenantIsolation(t *testing.T) {
	env := newCredentialTestEnv(t)
	ctx := context.Background()
	actor := testCredentialActor()
	scope1, scope2 := tenantScope(1), tenantScope(2)

	created, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: "共享名称", SecretRef: "env:DGP_CRED_TENANT_SECRET",
	})
	if err != nil {
		t.Fatalf("租户 1 登记失败: %v", err)
	}

	// 租户 2：列表看不到；详情/轮换/吊销/修改都按「不存在」处理（不泄漏存在性）。
	list, total, err := env.service.ListCredentials(ctx, ListCredentialsInput{Scope: scope2, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("租户 2 列表失败: %v", err)
	}
	if total != 0 || len(list) != 0 {
		t.Fatalf("租户 2 不应看到租户 1 的凭证: total=%d items=%+v", total, list)
	}
	if _, _, err := env.service.GetCredential(ctx, scope2, created.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户详情应 404，实际: %v", err)
	}
	if _, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, SecretRef: "env:DGP_OTHER",
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户轮换应 404，实际: %v", err)
	}
	if _, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, Reason: "越权尝试",
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户吊销应 404，实际: %v", err)
	}
	if _, err := env.service.UpdateCredential(ctx, UpdateCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, Name: "越权改名",
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户修改应 404，实际: %v", err)
	}

	// 租户 1 未被越权操作影响。
	still, _, err := env.service.GetCredential(ctx, scope1, created.ID)
	if err != nil || still.Status != repository.CredentialStatusActive || still.CurrentVersion != 1 {
		t.Fatalf("租户 1 凭证不应被跨租户操作改变: %+v err=%v", still, err)
	}

	// 唯一性按租户隔离：租户 2 可以用同名与同一引用登记。
	other, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope2, Actor: actor, Name: "共享名称", SecretRef: "env:DGP_CRED_TENANT_SECRET",
	})
	if err != nil {
		t.Fatalf("不同租户应允许同名同引用: %v", err)
	}
	if other.TenantID != 2 {
		t.Fatalf("租户 2 凭证归属错误: %+v", other)
	}

	// 同一租户内：同名冲突、同引用冲突。
	if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: "共享名称", SecretRef: "env:DGP_CRED_ANOTHER",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("同租户同名应冲突，实际: %v", err)
	}
	if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: "另一个名称", SecretRef: "env:DGP_CRED_TENANT_SECRET",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("同租户同引用应冲突，实际: %v", err)
	}

	// 平台管理员未选目标租户：直接拒绝，且不得触达仓储。
	before := len(env.scopes)
	if _, _, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: database.PlatformScope(), Page: 1, PageSize: 20,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("平台范围无目标租户应被拒绝，实际: %v", err)
	}
	if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: database.PlatformScope(), Actor: actor, Name: "x", SecretRef: "env:X",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("平台范围登记应被拒绝，实际: %v", err)
	}
	if len(env.scopes) != before {
		t.Fatalf("被拒绝的平台范围请求不得触达仓储: %d -> %d", before, len(env.scopes))
	}

	// 所有触达仓储的事务都只能是租户范围（服务不使用平台范围绕过租户边界）。
	for _, scope := range env.scopes {
		if scope.PlatformAdmin || scope.TenantID <= 0 {
			t.Fatalf("凭证服务使用了非租户范围: %+v", scope)
		}
	}
}

// TestCredentialUpdateMetadata 验证元数据修改：不动引用/版本，且不允许借元数据接口改引用。
func TestCredentialUpdateMetadata(t *testing.T) {
	t.Setenv("DGP_CRED_SECRET_A", "secret-a-value")
	env := newCredentialTestEnv(t)
	ctx := context.Background()
	actor := testCredentialActor()
	scope := tenantScope(1)

	created, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope, Actor: actor, Name: "旧名称", SecretRef: "env:DGP_CRED_SECRET_A",
	})
	if err != nil {
		t.Fatalf("登记失败: %v", err)
	}

	nextAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	updated, err := env.service.UpdateCredential(ctx, UpdateCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Name: "新名称",
		TargetSystem: "sys-a", Description: "新说明", NextRotationAt: &nextAt,
	})
	if err != nil {
		t.Fatalf("修改元数据失败: %v", err)
	}
	if updated.Name != "新名称" || updated.TargetSystem != "sys-a" || updated.Description != "新说明" ||
		updated.CurrentVersion != 1 || updated.SecretRef != "env:DGP_CRED_SECRET_A" {
		t.Fatalf("元数据修改结果不符: %+v", updated)
	}
	if updated.NextRotationAt == nil || !updated.NextRotationAt.Equal(nextAt) {
		t.Fatalf("下次轮换时间未更新: %v", updated.NextRotationAt)
	}
	if updated.UpdatedBy != actor.Username {
		t.Fatalf("updated_by 不符: %q", updated.UpdatedBy)
	}
	// 版本历史不受影响（仍只有 1 条），引用未被改动。
	_, versions, err := env.service.GetCredential(ctx, scope, created.ID)
	if err != nil || len(versions) != 1 || versions[0].SecretRef != "env:DGP_CRED_SECRET_A" {
		t.Fatalf("修改元数据不应改变版本历史: versions=%+v err=%v", versions, err)
	}

	// 借元数据接口改引用 → 明确拒绝（引用只能走轮换）。
	if _, err := env.service.UpdateCredential(ctx, UpdateCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Name: "新名称", SecretRef: "env:DGP_CRED_SECRET_B",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument || !strings.Contains(err.Error(), "轮换") {
		t.Fatalf("元数据接口不得修改引用，实际: %v", err)
	}

	// 改名撞另一凭证 → 冲突。
	if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope, Actor: actor, Name: "占用名称", SecretRef: "env:DGP_CRED_SECRET_C",
	}); err != nil {
		t.Fatalf("第二条凭证登记失败: %v", err)
	}
	if _, err := env.service.UpdateCredential(ctx, UpdateCredentialInput{
		Scope: scope, Actor: actor, CredentialID: created.ID, Name: "占用名称",
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("改名撞名应冲突，实际: %v", err)
	}

	// 审计：仅一条 credential.update，含改动前后；不含密钥值。
	if len(env.audit.entries) != 3 { // create + create + update
		t.Fatalf("审计条数不符: %d", len(env.audit.entries))
	}
	var updateEntry repository.AuditEntry
	updateCount := 0
	for _, entry := range env.audit.entries {
		if entry.Action == AuditActionCredentialUpdate {
			updateEntry = entry
			updateCount++
		}
	}
	if updateCount != 1 || updateEntry.ResourceName != "新名称" {
		t.Fatalf("应恰好一条 credential.update 且资源名为新名称: count=%d entry=%+v", updateCount, updateEntry)
	}
	var payload map[string]any
	if err := json.Unmarshal(updateEntry.RequestPayload, &payload); err != nil {
		t.Fatalf("审计载荷非 JSON: %v", err)
	}
	before, _ := payload["before"].(map[string]any)
	after, _ := payload["after"].(map[string]any)
	if before["name"] != "旧名称" || after["name"] != "新名称" {
		t.Fatalf("审计应包含改动前后名称: %v", payload)
	}
	if strings.Contains(string(updateEntry.RequestPayload), "secret-a-value") {
		t.Fatalf("审计不得包含密钥值: %s", string(updateEntry.RequestPayload))
	}
}

// TestListCredentialsFiltersAndPaging 验证列表过滤、分页与非法状态筛选。
func TestListCredentialsFiltersAndPaging(t *testing.T) {
	t.Setenv("DGP_CRED_SECRET_X", "x-secret")
	env := newCredentialTestEnv(t)
	ctx := context.Background()
	actor := testCredentialActor()
	scope := tenantScope(1)

	for index, name := range []string{"凭证一", "凭证二", "凭证三"} {
		if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
			Scope: scope, Actor: actor, Name: name, TargetSystem: "sys-a",
			SecretRef: fmt.Sprintf("env:DGP_CRED_SECRET_X_%d", index),
		}); err != nil {
			t.Fatalf("登记 %s 失败: %v", name, err)
		}
	}
	// 吊销其中一条，验证状态筛选。
	list, _, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, Keyword: "凭证三", Page: 1, PageSize: 20,
	})
	if err != nil || len(list) != 1 {
		t.Fatalf("关键字筛选失败: items=%d err=%v", len(list), err)
	}
	if _, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope, Actor: actor, CredentialID: list[0].ID, Reason: "退役",
	}); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	active, activeTotal, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, Status: repository.CredentialStatusActive, Page: 1, PageSize: 20,
	})
	if err != nil || activeTotal != 2 || len(active) != 2 {
		t.Fatalf("active 筛选不符: total=%d items=%d err=%v", activeTotal, len(active), err)
	}
	revoked, revokedTotal, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, Status: repository.CredentialStatusRevoked, Page: 1, PageSize: 20,
	})
	if err != nil || revokedTotal != 1 || len(revoked) != 1 || revoked[0].Status != repository.CredentialStatusRevoked {
		t.Fatalf("revoked 筛选不符: %+v err=%v", revoked, err)
	}
	// 分页：page_size=2 → 第二页 1 条；total 仍为 3。
	page2, total, err := env.service.ListCredentials(ctx, ListCredentialsInput{Scope: scope, Page: 2, PageSize: 2})
	if err != nil || total != 3 || len(page2) != 1 {
		t.Fatalf("分页不符: total=%d items=%d err=%v", total, len(page2), err)
	}
	// 非法状态筛选 → 参数错误。
	if _, _, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, Status: "deleted",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法状态筛选应被拒绝，实际: %v", err)
	}
	// 目标系统筛选。
	filtered, filteredTotal, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, TargetSystem: "sys-a", Page: 1, PageSize: 20,
	})
	if err != nil || filteredTotal != 3 || len(filtered) != 3 {
		t.Fatalf("目标系统筛选不符: total=%d err=%v", filteredTotal, err)
	}
	other, otherTotal, err := env.service.ListCredentials(ctx, ListCredentialsInput{
		Scope: scope, TargetSystem: "sys-b", Page: 1, PageSize: 20,
	})
	if err != nil || otherTotal != 0 || len(other) != 0 {
		t.Fatalf("未匹配目标系统应为空: total=%d err=%v", otherTotal, err)
	}
}

// TestCheckReferenceNeverReturnsValue 验证引用可用性检查只给布尔/原因，不回显明文。
func TestCheckReferenceNeverReturnsValue(t *testing.T) {
	const secretValue = "check-super-secret-value-CCC"
	t.Setenv("DGP_CHECK_CRED_SECRET", secretValue)
	env := newCredentialTestEnv(t)
	ctx := context.Background()

	ok := env.service.CheckReference(ctx, "env:DGP_CHECK_CRED_SECRET")
	if !ok.FormatValid || !ok.Resolvable || ok.SecretRef != "env:DGP_CHECK_CRED_SECRET" ||
		ok.Prefix != CredentialRefKindEnv || ok.Reason != "" {
		t.Fatalf("可解析引用检查结果不符: %+v", ok)
	}
	encoded, _ := json.Marshal(ok)
	if strings.Contains(string(encoded), secretValue) {
		t.Fatalf("检查结果不得包含密钥值: %s", string(encoded))
	}

	missing := env.service.CheckReference(ctx, "env:DGP_NOT_CONFIGURED_SECRET")
	if !missing.FormatValid || missing.Resolvable || missing.Reason == "" {
		t.Fatalf("未配置引用检查结果不符: %+v", missing)
	}
	if strings.Contains(missing.Reason, secretValue) {
		t.Fatalf("失败原因不得包含密钥值: %q", missing.Reason)
	}

	// 误贴明文：格式非法，且响应不回显输入（SecretRef 留空）。
	rawPlain := "MyRawP@ssw0rd-123"
	invalid := env.service.CheckReference(ctx, rawPlain)
	if invalid.FormatValid || invalid.Resolvable || invalid.SecretRef != "" || invalid.Prefix != "" {
		t.Fatalf("明文输入应按格式非法处理且不回显: %+v", invalid)
	}
	encodedInvalid, _ := json.Marshal(invalid)
	if strings.Contains(string(encodedInvalid), rawPlain) {
		t.Fatalf("检查结果不得回显明文输入: %s", string(encodedInvalid))
	}

	// vault:// 格式合法，但未配置 Vault 时不可解析：给出可操作原因，不回显密钥值。
	vault := env.service.CheckReference(ctx, "vault://secret/target#password")
	if !vault.FormatValid || vault.Resolvable || vault.SecretRef != "vault://secret/target#password" ||
		vault.Prefix != CredentialRefKindVault {
		t.Fatalf("未配置 Vault 时 vault:// 应格式合法但不可解析: %+v", vault)
	}
	if !strings.Contains(vault.Reason, "Vault 未配置") || strings.Contains(vault.Reason, "尚未接入") {
		t.Fatalf("vault:// 原因应说明未配置 Vault 且不再声称未接入: %q", vault.Reason)
	}
	if strings.Contains(vault.Reason, secretValue) {
		t.Fatalf("vault:// 原因不得包含密钥值: %q", vault.Reason)
	}
}

// TestBuildCredentialAuditEntryFields 校验审计条目主体字段（租户/用户/资源/载荷）。
func TestBuildCredentialAuditEntryFields(t *testing.T) {
	actor := testCredentialActor()
	cred := repository.Credential{ID: 42, Name: "凭证甲", SecretRef: "env:FOO", CurrentVersion: 3}
	entry := buildCredentialAuditEntry(5, actor, AuditActionCredentialRotate, cred,
		credentialRotateAuditPayload(
			repository.Credential{ID: 42, Name: "凭证甲", SecretRef: "env:OLD", CurrentVersion: 2},
			cred, "轮换"))
	if entry.TenantID == nil || *entry.TenantID != 5 {
		t.Fatalf("租户不符: %+v", entry.TenantID)
	}
	if entry.UserID == nil || *entry.UserID != actor.UserID || entry.Username != actor.Username {
		t.Fatalf("用户字段不符: %+v", entry)
	}
	if entry.Action != AuditActionCredentialRotate || entry.ResourceType != "target_credential" ||
		entry.ResourceID == nil || *entry.ResourceID != 42 || entry.ResourceName != "凭证甲" {
		t.Fatalf("资源字段不符: %+v", entry)
	}
	if entry.RequestIP != actor.RequestIP || entry.TraceID != actor.TraceID || entry.ActionResult != "success" {
		t.Fatalf("上下文/结果不符: %+v", entry)
	}
	var payload map[string]any
	if err := json.Unmarshal(entry.RequestPayload, &payload); err != nil {
		t.Fatalf("载荷非 JSON: %v", err)
	}
	if payload["from_version"].(float64) != 2 || payload["to_version"].(float64) != 3 ||
		payload["old_secret_ref"] != "env:OLD" || payload["new_secret_ref"] != "env:FOO" {
		t.Fatalf("轮换载荷不符: %v", payload)
	}
	// 无 UserID 时不写 user_id（匿名/系统动作容错）。
	anonymous := buildCredentialAuditEntry(5, Actor{Username: "system"}, AuditActionCredentialCreate, cred,
		credentialCreateAuditPayload(cred))
	if anonymous.UserID != nil {
		t.Fatalf("无 UserID 不应写 user_id: %+v", anonymous.UserID)
	}
}

// ---- vault:// 引用（Vault KV v2，假 Vault 服务器） ----

const (
	credVaultToken = "hvs.cred-vault-token-7c1e"
	credVaultValue = "cred-vault-secret-value-XYZ"
)

// writeCredKVv2 写 KV v2 响应。
func writeCredKVv2(w http.ResponseWriter, fields map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"data": fields, "metadata": map[string]any{"version": 1}},
	})
}

// newCredentialEnvWithVault 构造带假 Vault 的凭证测试环境（token 走 env 引用）。
func newCredentialEnvWithVault(t *testing.T, server *httptest.Server) *credentialTestEnv {
	t.Helper()
	client, err := secret.NewVaultClient(secret.VaultConfig{
		Address: server.URL, TokenRef: "env:DGP_TEST_CRED_VAULT_TOKEN", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("构造 Vault 客户端失败: %v", err)
	}
	return newCredentialTestEnvWithResolver(t, secret.Resolver{Vault: client})
}

// TestCheckReferenceVaultResolveAndNoLeak 验证 vault:// 可用性检查：成功/缺字段/非字符串/403/
// 格式非法都只返回布尔与安全原因，绝不泄露解析值、token 或误贴输入。
func TestCheckReferenceVaultResolveAndNoLeak(t *testing.T) {
	t.Setenv("DGP_TEST_CRED_VAULT_TOKEN", credVaultToken)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/forbidden") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["denied for token ` + credVaultToken + `"]}`))
			return
		}
		writeCredKVv2(w, map[string]any{
			"password": credVaultValue,
			"nested":   map[string]any{"x": credVaultValue},
			"num":      7,
		})
	}))
	defer server.Close()
	env := newCredentialEnvWithVault(t, server)
	ctx := context.Background()

	assertNoLeak := func(t *testing.T, check CredentialRefCheck) {
		t.Helper()
		encoded, _ := json.Marshal(check)
		text := string(encoded)
		if strings.Contains(text, credVaultValue) || strings.Contains(text, credVaultToken) {
			t.Fatalf("可用性检查结果不得包含密钥值或 token: %s", text)
		}
	}

	// 成功：只返回 bool 与引用，不返回值。
	ok := env.service.CheckReference(ctx, "vault://secret/target#password")
	if !ok.FormatValid || !ok.Resolvable || ok.Prefix != CredentialRefKindVault ||
		ok.SecretRef != "vault://secret/target#password" || ok.Reason != "" {
		t.Fatalf("vault:// 可解析检查结果不符: %+v", ok)
	}
	assertNoLeak(t, ok)

	// 缺字段 / 非字符串：格式合法但不可解析；原因指出问题且不泄露值。
	for _, tc := range []struct {
		ref  string
		want string
	}{
		{"vault://secret/target#missing", "不存在字段"},
		{"vault://secret/target#nested", "不是字符串"},
		{"vault://secret/target#num", "不是字符串"},
	} {
		check := env.service.CheckReference(ctx, tc.ref)
		if !check.FormatValid || check.Resolvable || !strings.Contains(check.Reason, tc.want) {
			t.Fatalf("引用 %s 检查结果不符: %+v", tc.ref, check)
		}
		assertNoLeak(t, check)
	}

	// 403：给出权限/namespace 提示，不泄露响应体中的 token。
	forbidden := env.service.CheckReference(ctx, "vault://secret/forbidden#password")
	if !forbidden.FormatValid || forbidden.Resolvable || !strings.Contains(forbidden.Reason, "403") {
		t.Fatalf("403 检查结果不符: %+v", forbidden)
	}
	assertNoLeak(t, forbidden)

	// 格式非法：FormatValid=false、不回显整条输入。
	malformed := env.service.CheckReference(ctx, "vault://topsecret#value")
	if malformed.FormatValid || malformed.Resolvable || malformed.SecretRef != "" ||
		malformed.Prefix != CredentialRefKindVault || malformed.Reason == "" {
		t.Fatalf("非法 vault:// 检查结果不符: %+v", malformed)
	}
	if strings.Contains(malformed.Reason, "vault://topsecret#value") {
		t.Fatalf("格式错误不得回显输入: %q", malformed.Reason)
	}
	assertNoLeak(t, malformed)
}

// TestCredentialVaultRefLifecycleAndTenantIsolation 验证 vault:// 凭证的登记/轮换/租户隔离/审计，
// 并断言解析值只存在于 Vault，不进入仓储、审计、日志或检查结果（登记只保存引用）。
func TestCredentialVaultRefLifecycleAndTenantIsolation(t *testing.T) {
	t.Setenv("DGP_TEST_CRED_VAULT_TOKEN", credVaultToken)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeCredKVv2(w, map[string]any{"password": credVaultValue, "api_key": credVaultValue})
	}))
	defer server.Close()
	env := newCredentialEnvWithVault(t, server)
	ctx := context.Background()
	actor := testCredentialActor()
	scope1, scope2 := tenantScope(1), tenantScope(2)

	refV1 := "vault://secret/target#password"
	refV2 := "vault://secret/target-v2#password"

	// 1) 登记：只保存引用（版本 1）。
	created, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: "vault 凭证", TargetSystem: "gz_jcws",
		Description: "vault 引用", SecretRef: refV1,
	})
	if err != nil {
		t.Fatalf("vault:// 凭证登记失败: %v", err)
	}
	if created.SecretRef != refV1 || created.CurrentVersion != 1 || created.Status != repository.CredentialStatusActive {
		t.Fatalf("vault:// 凭证登记结果不符: %+v", created)
	}
	// 可用性检查会触发 Vault 读取，但结果只含布尔。
	check := env.service.CheckReference(ctx, refV1)
	if !check.FormatValid || !check.Resolvable || check.Reason != "" {
		t.Fatalf("vault:// 凭证可用性检查不符: %+v", check)
	}

	// 2) 租户隔离：其他租户不可见、不可轮换/吊销。
	if _, _, err := env.service.GetCredential(ctx, scope2, created.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户详情应 404，实际: %v", err)
	}
	if _, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, SecretRef: refV2,
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户轮换应 404，实际: %v", err)
	}
	if _, err := env.service.RevokeCredential(ctx, RevokeCredentialInput{
		Scope: scope2, Actor: actor, CredentialID: created.ID, Reason: "越权",
	}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户吊销应 404，实际: %v", err)
	}

	// 3) 轮换到新的 vault:// 引用：版本推进、旧版本退役保留。
	rotated, err := env.service.RotateCredential(ctx, RotateTargetCredentialInput{
		Scope: scope1, Actor: actor, CredentialID: created.ID, SecretRef: refV2, Reason: "vault 轮换",
	})
	if err != nil {
		t.Fatalf("vault:// 轮换失败: %v", err)
	}
	if rotated.CurrentVersion != 2 || rotated.SecretRef != refV2 {
		t.Fatalf("vault:// 轮换结果不符: %+v", rotated)
	}
	_, versions, err := env.service.GetCredential(ctx, scope1, created.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("vault:// 轮换后版本不符: versions=%+v err=%v", versions, err)
	}

	// 4) 非法 vault:// 引用：参数错误且不回显输入。
	if _, err := env.service.CreateCredential(ctx, CreateCredentialInput{
		Scope: scope1, Actor: actor, Name: "bad vault", SecretRef: "vault://topsecret#value",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法 vault:// 引用应被拒绝，实际: %v", err)
	} else if strings.Contains(err.Error(), "vault://topsecret#value") {
		t.Fatalf("vault:// 格式错误不得回显输入: %v", err)
	}

	// 5) 不泄露：仓储、审计载荷、日志缓冲、序列化响应都不得出现解析值或 token。
	for _, cred := range env.repo.creds {
		if cred.SecretRef != refV1 && cred.SecretRef != refV2 {
			t.Fatalf("仓储只应保存引用，实际 secret_ref=%q", cred.SecretRef)
		}
		if strings.Contains(cred.SecretRef, credVaultValue) || strings.Contains(cred.SecretRef, credVaultToken) {
			t.Fatalf("仓储泄露了密钥值或 token: %q", cred.SecretRef)
		}
	}
	for _, list := range env.repo.versions {
		for _, version := range list {
			if version.SecretRef != refV1 && version.SecretRef != refV2 {
				t.Fatalf("版本历史只应保存引用，实际 secret_ref=%q", version.SecretRef)
			}
		}
	}
	if len(env.audit.entries) == 0 {
		t.Fatal("应产生 credential.* 审计")
	}
	for _, entry := range env.audit.entries {
		payload := string(entry.RequestPayload)
		if strings.Contains(payload, credVaultValue) || strings.Contains(payload, credVaultToken) {
			t.Fatalf("审计载荷泄露了密钥值或 token: %s", payload)
		}
		if !strings.Contains(payload, refV1) && !strings.Contains(payload, refV2) {
			t.Fatalf("审计载荷应记录 secret_ref 引用: %s", payload)
		}
	}
	logs := env.logs.String()
	if strings.Contains(logs, credVaultValue) || strings.Contains(logs, credVaultToken) {
		t.Fatalf("日志泄露了密钥值或 token: %s", logs)
	}
	encoded, _ := json.Marshal(created)
	if strings.Contains(string(encoded), credVaultValue) || strings.Contains(string(encoded), credVaultToken) {
		t.Fatalf("凭证响应序列化泄露了密钥值或 token: %s", string(encoded))
	}
}

// TestNewCredentialServiceForcesLiteralOff 验证凭证服务构造时强制关闭字面量（即使 debug 解析器允许）。
func TestNewCredentialServiceForcesLiteralOff(t *testing.T) {
	client, err := secret.NewVaultClient(secret.VaultConfig{
		Address: "http://127.0.0.1:1", TokenRef: "env:DGP_TEST_CRED_VAULT_TOKEN", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("构造 Vault 客户端失败: %v", err)
	}
	svc := NewCredentialService(nil, repository.NewCredentialRepository(), nil, nil,
		secret.Resolver{AllowLiteral: true, Vault: client})
	if svc.resolver.AllowLiteral {
		t.Fatal("凭证服务必须强制关闭 AllowLiteral（凭证引用永远不允许明文）")
	}
	if svc.resolver.Vault != client {
		t.Fatal("凭证服务应共享 main 构造的 Vault 客户端")
	}
}
