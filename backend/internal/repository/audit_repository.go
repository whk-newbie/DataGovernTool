package repository

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditRepository 访问审计日志（11 §4：audit_logs 请求级 + object_change_logs 对象变更）。
type AuditRepository struct{}

// NewAuditRepository 构造仓储。
func NewAuditRepository() *AuditRepository { return &AuditRepository{} }

// AuditEntry 是待写入的请求级审计记录（audit_logs）。
type AuditEntry struct {
	TenantID         *int64
	UserID           *int64
	Username         string
	Action           string
	ResourceType     string
	ResourceID       *int64
	ResourceName     string
	ActionResult     string
	RequestMethod    string
	RequestPath      string
	RequestIP        string
	RequestUserAgent string
	RequestPayload   []byte
	ResponseStatus   int
	ErrorMessage     string
	ExecutionTimeMS  int
	TraceID          string
}

// InsertAuditLog 写入一条请求级审计记录。
//
// 审计为追加写：应用角色只有 INSERT（11 §4.6），无 UPDATE/DELETE。
func (r *AuditRepository) InsertAuditLog(ctx context.Context, tx pgx.Tx, entry AuditEntry) error {
	const query = `
		INSERT INTO audit_logs (
			tenant_id, user_id, username, action, resource_type, resource_id, resource_name,
			action_result, request_method, request_path, request_ip, request_user_agent,
			request_payload, response_status, error_message, execution_time_ms, trace_id
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13, $14, $15, $16, $17
		)`
	_, err := tx.Exec(ctx, query,
		entry.TenantID, entry.UserID, entry.Username, entry.Action, nullableString(entry.ResourceType),
		entry.ResourceID, nullableString(entry.ResourceName), nullableString(entry.ActionResult),
		nullableString(entry.RequestMethod), nullableString(entry.RequestPath), nullableString(entry.RequestIP),
		nullableString(entry.RequestUserAgent), payloadOrNil(entry.RequestPayload), entry.ResponseStatus,
		nullableString(entry.ErrorMessage), entry.ExecutionTimeMS, nullableString(entry.TraceID),
	)
	if err != nil {
		return fmt.Errorf("写入审计日志失败: %w", err)
	}
	return nil
}

// AuditQuery 是审计检索条件（11 §4.5 /api/v1/audit/search）。
type AuditQuery struct {
	Action       string
	Username     string
	ResourceType string
	ActionResult string
	TraceID      string
	TimeFrom     *time.Time
	TimeTo       *time.Time
	Page         int
	PageSize     int
}

// AuditRecord 是审计记录的读取视图。
type AuditRecord struct {
	ID              int64     `json:"id"`
	TenantID        *int64    `json:"tenant_id,omitempty"`
	UserID          *int64    `json:"user_id,omitempty"`
	Username        string    `json:"username"`
	Action          string    `json:"action"`
	ResourceType    string    `json:"resource_type,omitempty"`
	ResourceID      *int64    `json:"resource_id,omitempty"`
	ResourceName    string    `json:"resource_name,omitempty"`
	ActionResult    string    `json:"action_result,omitempty"`
	RequestMethod   string    `json:"request_method,omitempty"`
	RequestPath     string    `json:"request_path,omitempty"`
	RequestIP       string    `json:"request_ip,omitempty"`
	ResponseStatus  int       `json:"response_status,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	ExecutionTimeMS int       `json:"execution_time_ms,omitempty"`
	TraceID         string    `json:"trace_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// SearchAuditLogs 按条件分页检索审计记录（时间倒序）。
//
// 租户隔离由 RLS 保证：调用方必须以租户范围开启事务（平台管理员可用平台范围）。
func (r *AuditRepository) SearchAuditLogs(ctx context.Context, tx pgx.Tx, query AuditQuery) ([]AuditRecord, int64, error) {
	where, args := buildAuditFilters(query)

	var total int64
	countSQL := "SELECT COUNT(*) FROM audit_logs " + where
	if err := tx.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计审计记录失败: %w", err)
	}

	listSQL := `
		SELECT id, tenant_id, user_id, COALESCE(username, ''), action, COALESCE(resource_type, ''),
		       resource_id, COALESCE(resource_name, ''), COALESCE(action_result, ''),
		       COALESCE(request_method, ''), COALESCE(request_path, ''), COALESCE(request_ip, ''),
		       COALESCE(response_status, 0), COALESCE(error_message, ''), COALESCE(execution_time_ms, 0),
		       COALESCE(trace_id, ''), created_at
		FROM audit_logs ` + where + `
		ORDER BY created_at DESC, id DESC
		LIMIT $` + fmt.Sprintf("%d", len(args)+1) + ` OFFSET $` + fmt.Sprintf("%d", len(args)+2)
	args = append(args, query.PageSize, (query.Page-1)*query.PageSize)

	rows, err := tx.Query(ctx, listSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询审计记录失败: %w", err)
	}
	defer rows.Close()

	records := make([]AuditRecord, 0, query.PageSize)
	for rows.Next() {
		var rec AuditRecord
		if err := rows.Scan(
			&rec.ID, &rec.TenantID, &rec.UserID, &rec.Username, &rec.Action, &rec.ResourceType,
			&rec.ResourceID, &rec.ResourceName, &rec.ActionResult, &rec.RequestMethod, &rec.RequestPath,
			&rec.RequestIP, &rec.ResponseStatus, &rec.ErrorMessage, &rec.ExecutionTimeMS, &rec.TraceID,
			&rec.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("扫描审计记录失败: %w", err)
		}
		records = append(records, rec)
	}
	return records, total, rows.Err()
}

// ObjectChangeQuery 是对象变更日志检索条件（11 §4.5）。
type ObjectChangeQuery struct {
	ObjType  string
	ObjCode  string
	Action   string
	Username string
	TimeFrom *time.Time
	TimeTo   *time.Time
	Page     int
	PageSize int
}

// ObjectChangeRecord 是对象变更日志读取视图（含 before/after 快照与 diff）。
type ObjectChangeRecord struct {
	ID             int64            `json:"id"`
	TenantID       *int64           `json:"tenant_id,omitempty"`
	UserID         *int64           `json:"user_id,omitempty"`
	Username       string           `json:"username"`
	ObjType        string           `json:"obj_type"`
	ObjCode        string           `json:"obj_code"`
	ObjVersionID   *int64           `json:"obj_version_id,omitempty"`
	ObjVersion     string           `json:"obj_version,omitempty"`
	ObjName        string           `json:"obj_name,omitempty"`
	Action         string           `json:"action"`
	ActionResult   string           `json:"action_result"`
	ErrorMessage   string           `json:"error_message,omitempty"`
	BeforeSnapshot map[string]any   `json:"before_snapshot,omitempty"`
	AfterSnapshot  map[string]any   `json:"after_snapshot,omitempty"`
	Diff           []map[string]any `json:"diff,omitempty"`
	ChangeReason   string           `json:"change_reason,omitempty"`
	Source         string           `json:"source,omitempty"`
	// ImportBatchID 记录该变更来源于哪次规则包导入（12 §11.1：导入批次可反查变更）。
	ImportBatchID *int64    `json:"import_batch_id,omitempty"`
	TraceID       string    `json:"trace_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// SearchObjectChanges 按对象检索变更历史（时间倒序）。
func (r *AuditRepository) SearchObjectChanges(ctx context.Context, tx pgx.Tx, query ObjectChangeQuery) ([]ObjectChangeRecord, int64, error) {
	where, args := buildObjectChangeFilters(query)

	var total int64
	if err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM object_change_logs "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计变更日志失败: %w", err)
	}

	listSQL := `
		SELECT id, tenant_id, user_id, username, obj_type, obj_code, obj_version_id,
		       COALESCE(obj_version, ''), COALESCE(obj_name, ''), action, action_result,
		       COALESCE(error_message, ''), before_snapshot, after_snapshot, diff,
		       COALESCE(change_reason, ''), source, import_batch_id,
		       COALESCE(trace_id, ''), created_at
		FROM object_change_logs ` + where + `
		ORDER BY created_at DESC, id DESC
		LIMIT $` + fmt.Sprintf("%d", len(args)+1) + ` OFFSET $` + fmt.Sprintf("%d", len(args)+2)
	args = append(args, query.PageSize, (query.Page-1)*query.PageSize)

	rows, err := tx.Query(ctx, listSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询变更日志失败: %w", err)
	}
	defer rows.Close()

	records := make([]ObjectChangeRecord, 0, query.PageSize)
	for rows.Next() {
		var rec ObjectChangeRecord
		if err := rows.Scan(
			&rec.ID, &rec.TenantID, &rec.UserID, &rec.Username, &rec.ObjType, &rec.ObjCode,
			&rec.ObjVersionID, &rec.ObjVersion, &rec.ObjName, &rec.Action, &rec.ActionResult,
			&rec.ErrorMessage, &rec.BeforeSnapshot, &rec.AfterSnapshot, &rec.Diff,
			&rec.ChangeReason, &rec.Source, &rec.ImportBatchID, &rec.TraceID, &rec.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("扫描变更日志失败: %w", err)
		}
		records = append(records, rec)
	}
	return records, total, rows.Err()
}

// escapeLike 转义 LIKE 通配符（用户输入里的 % 与 _ 按字面匹配）。
func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

// buildAuditFilters 组装 WHERE 子句与参数（参数从 $1 开始）。
func buildAuditFilters(query AuditQuery) (string, []any) {
	conditions := make([]string, 0, 6)
	args := make([]any, 0, 6)

	add := func(template string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(template, len(args)))
	}
	if query.Action != "" {
		// 20 §4.2 的"谁查过敏感数据"要求按 `data.read.*` 前缀过滤（动作族），
		// 故约定：动作值以 `*` 结尾时按前缀匹配（LIKE 元字符转义，避免通配注入）。
		switch prefix, isPrefix := strings.CutSuffix(query.Action, "*"); {
		case isPrefix && prefix == "":
			// 单独一个 `*` 表示"全部动作"（等价于不过滤）。
		case isPrefix:
			add(`action LIKE $%d ESCAPE '\'`, escapeLike(prefix)+"%")
		default:
			add("action = $%d", query.Action)
		}
	}
	if query.Username != "" {
		add("username = $%d", query.Username)
	}
	if query.ResourceType != "" {
		add("resource_type = $%d", query.ResourceType)
	}
	if query.ActionResult != "" {
		add("action_result = $%d", query.ActionResult)
	}
	if query.TraceID != "" {
		add("trace_id = $%d", query.TraceID)
	}
	if query.TimeFrom != nil {
		add("created_at >= $%d", *query.TimeFrom)
	}
	if query.TimeTo != nil {
		add("created_at < $%d", *query.TimeTo)
	}

	if len(conditions) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

// buildObjectChangeFilters 组装 object_change_logs 的 WHERE 子句与参数。
func buildObjectChangeFilters(query ObjectChangeQuery) (string, []any) {
	conditions := make([]string, 0, 5)
	args := make([]any, 0, 5)

	add := func(template string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(template, len(args)))
	}
	if query.ObjType != "" {
		add("obj_type = $%d", query.ObjType)
	}
	if query.ObjCode != "" {
		add("obj_code = $%d", query.ObjCode)
	}
	if query.Action != "" {
		add("action = $%d", query.Action)
	}
	if query.Username != "" {
		add("username = $%d", query.Username)
	}
	if query.TimeFrom != nil {
		add("created_at >= $%d", *query.TimeFrom)
	}
	if query.TimeTo != nil {
		add("created_at < $%d", *query.TimeTo)
	}

	if len(conditions) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

// nullableString 把空串转为 NULL，避免审计表出现大量空字符串噪声。
func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// payloadOrNil 处理请求体快照：空内容写 NULL。
func payloadOrNil(payload []byte) any {
	if len(payload) == 0 {
		return nil
	}
	return payload
}
