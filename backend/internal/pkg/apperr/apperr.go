// Package apperr 定义统一的业务错误与错误码。
//
// 错误码域表见《24-backend-engineering-ops.md》§四；HTTP 映射见本包 HTTPS
// 方法与 《14-command-api-contracts.md》§4.9（统一响应包络）。
package apperr

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Code 是业务错误码（域前缀 + 语义，如 AUTH_UNAUTHORIZED）。
type Code string

// 通用错误码。
const (
	CodeCommonInvalidArgument Code = "COMMON_INVALID_ARGUMENT"
	CodeCommonNotFound        Code = "COMMON_NOT_FOUND"
	CodeCommonConflict        Code = "COMMON_CONFLICT"
	CodeCommonInternal        Code = "COMMON_INTERNAL"
	CodeCommonTimeout         Code = "COMMON_TIMEOUT"
	CodeCommonUnavailable     Code = "COMMON_UNAVAILABLE"
)

// 认证与权限错误码（用户面 AUTH_* / 机器面 AGENT_AUTH_*，16 §三）。
const (
	CodeAuthUnauthorized   Code = "AUTH_UNAUTHORIZED"
	CodeAuthTokenExpired   Code = "AUTH_TOKEN_EXPIRED"
	CodeAuthRefreshInvalid Code = "AUTH_REFRESH_INVALID"
	CodePermissionDenied   Code = "PERMISSION_DENIED"
	CodeAgentUnauthorized  Code = "AGENT_AUTH_UNAUTHORIZED"
	CodeAgentRevoked       Code = "AGENT_AUTH_REVOKED"
)

// 租户与数据范围错误码。
const (
	CodeTenantNotFound Code = "TENANT_NOT_FOUND"
	CodeOrgScopeDenied Code = "ORG_SCOPE_DENIED"
)

// 任务与运行错误码（14 §4.4/§4.5、18 §四）。
const (
	CodeTaskLeaseInvalid     Code = "TASK_LEASE_INVALID"
	CodeTaskLeaseExpired     Code = "TASK_LEASE_EXPIRED"
	CodeTaskAttemptExhausted Code = "TASK_ATTEMPT_EXHAUSTED"
	CodeTaskAlreadyFinal     Code = "TASK_ALREADY_FINAL"
	CodeRunNotFound          Code = "RUN_NOT_FOUND"
	CodeRunNotOwned          Code = "RUN_NOT_OWNED"
	CodeRunAlreadyTerminated Code = "RUN_ALREADY_TERMINATED"
)

// 资产与契约错误码（06 §十~§十九）。
const (
	CodeContractNotFound      Code = "CONTRACT_NOT_FOUND"
	CodeContractNotPublished  Code = "CONTRACT_NOT_PUBLISHED"
	CodeContractDeprecated    Code = "CONTRACT_DEPRECATED"
	CodeContractMajorConflict Code = "CONTRACT_MAJOR_CONFLICT"
)

// 质控错误码（05、21）。
const (
	CodeQCVersionVerifyPending     Code = "QC_VERSION_VERIFY_PENDING"
	CodeQCVersionSandboxFailed     Code = "QC_VERSION_SANDBOX_FAILED"
	CodeQCVersionClosureIncomplete Code = "QC_VERSION_CLOSURE_NOT_PUBLISHED"
	// CodeQCRuleApprovalRequired 表示已开启 approval.qc_rule_change.required，
	// 规则必须经"提交变更申请 → 审批通过"后由审批流程自动发布（21 §二/§三）。
	CodeQCRuleApprovalRequired Code = "QC_RULE_APPROVAL_REQUIRED"
	CodeQCRunFailed            Code = "QC_RUN_FAILED"
)

// 规则包导入导出错误码（12 §十五）。
const (
	CodePkgParseFailed    Code = "PKG_PARSE_FAILED"
	CodePkgPreviewExpired Code = "PKG_PREVIEW_EXPIRED"
	CodePkgOverLimit      Code = "PKG_OVER_LIMIT"
	CodePkgBatchConflict  Code = "PKG_BATCH_CONFLICT"
)

// 基础设施错误码（24 §七 降级矩阵）。
const (
	CodeRedisUnavailable Code = "REDIS_UNAVAILABLE"
	CodeMQPublishFailed  Code = "MQ_PUBLISH_FAILED"
	CodeMongoUnavailable Code = "MONGO_UNAVAILABLE"
	CodeS3Unavailable    Code = "S3_UNAVAILABLE"
)

// 合规错误码（20 §4.1）。
const (
	CodeExportSecretDenied Code = "EXPORT_SECRET_DENIED"
	CodeApprovalRejected   Code = "APPROVAL_REJECTED"
)

// Error 是携带错误码、消息与可选细节的业务错误。
type Error struct {
	Code    Code
	Message string
	Details any
	cause   error
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap 支持 errors.Is/errors.As 追溯底层错误。
func (e *Error) Unwrap() error { return e.cause }

// CauseChain 把错误链上的每层原因拼成一行，供服务端日志排查。
//
// 背景：apperr.Wrap 会多层包裹（"写入采集数据失败" → "SQLSTATE 23503"），
// 但响应只回最外层文案，日志若不打印链式原因就完全查不出根因（实测踩过）。
// 输出形如：`写入采集数据失败 <- 违反外键约束 <- ERROR: ... (SQLSTATE 23503)`。
func CauseChain(err error) string {
	if err == nil {
		return ""
	}
	parts := make([]string, 0, 4)
	seen := map[string]struct{}{}
	for current := err; current != nil; current = errors.Unwrap(current) {
		message := strings.TrimSpace(current.Error())
		if message == "" {
			continue
		}
		if _, dup := seen[message]; dup {
			continue
		}
		seen[message] = struct{}{}
		parts = append(parts, message)
	}
	return strings.Join(parts, " <- ")
}

// New 构造业务错误。
func New(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Newf 构造带格式化消息的业务错误。
func Newf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap 包装底层错误并附加错误码。
func Wrap(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// WithDetails 附加结构化细节（返回新实例，避免共享可变状态）。
func (e *Error) WithDetails(details any) *Error {
	if e == nil {
		return nil
	}
	return &Error{Code: e.Code, Message: e.Message, Details: details, cause: e.cause}
}

// CodeOf 提取错误的业务错误码；非业务错误返回 COMMON_INTERNAL。
func CodeOf(err error) Code {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return CodeCommonInternal
}

// MessageOf 提取面向调用方的错误消息。
func MessageOf(err error) string {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.Message
	}
	if err == nil {
		return ""
	}
	return "内部错误"
}

// DetailsOf 提取结构化细节。
func DetailsOf(err error) any {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.Details
	}
	return nil
}

// HTTPStatus 把错误码映射为 HTTP 状态码。
func HTTPStatus(code Code) int {
	switch code {
	case CodeCommonInvalidArgument:
		return http.StatusBadRequest
	case CodeAuthUnauthorized, CodeAuthTokenExpired, CodeAuthRefreshInvalid,
		CodeAgentUnauthorized, CodeAgentRevoked:
		return http.StatusUnauthorized
	case CodePermissionDenied, CodeOrgScopeDenied, CodeRunNotOwned:
		return http.StatusForbidden
	case CodeCommonNotFound, CodeRunNotFound, CodeContractNotFound:
		return http.StatusNotFound
	case CodeCommonConflict, CodeTaskAlreadyFinal, CodeRunAlreadyTerminated,
		CodePkgBatchConflict, CodeContractMajorConflict, CodeQCRuleApprovalRequired:
		return http.StatusConflict
	case CodeTaskLeaseInvalid, CodeTaskLeaseExpired, CodeTaskAttemptExhausted,
		CodeQCVersionVerifyPending, CodeQCVersionSandboxFailed,
		CodeQCVersionClosureIncomplete, CodeContractNotPublished, CodeContractDeprecated,
		CodePkgPreviewExpired, CodePkgOverLimit, CodeExportSecretDenied, CodeApprovalRejected,
		// 规则包解析/静态校验失败：请求体语法与内容问题（客户端错误），不是服务端故障 —— 返回 500 会
		// 误导排障方向（实现期补正，XLSX 落地时实测发现）。
		CodePkgParseFailed:
		return http.StatusUnprocessableEntity
	case CodeCommonTimeout:
		return http.StatusGatewayTimeout
	case CodeCommonUnavailable, CodeRedisUnavailable, CodeMongoUnavailable, CodeS3Unavailable:
		return http.StatusServiceUnavailable
	case CodeMQPublishFailed:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

// Is 判断错误是否匹配指定错误码，便于上层做分支处理。
func Is(err error, code Code) bool {
	return CodeOf(err) == code
}
