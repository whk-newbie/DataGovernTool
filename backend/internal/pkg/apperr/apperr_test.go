package apperr

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// TestHTTPStatusMapping 校验错误码到 HTTP 状态的映射（24 §四）。
func TestHTTPStatusMapping(t *testing.T) {
	cases := []struct {
		code Code
		want int
	}{
		{CodeCommonInvalidArgument, http.StatusBadRequest},
		{CodeAuthUnauthorized, http.StatusUnauthorized},
		{CodeAgentRevoked, http.StatusUnauthorized},
		{CodePermissionDenied, http.StatusForbidden},
		{CodeRunNotOwned, http.StatusForbidden},
		{CodeCommonNotFound, http.StatusNotFound},
		{CodeTaskAlreadyFinal, http.StatusConflict},
		{CodeTaskLeaseExpired, http.StatusUnprocessableEntity},
		{CodeQCVersionSandboxFailed, http.StatusUnprocessableEntity},
		{CodeCommonTimeout, http.StatusGatewayTimeout},
		{CodeCommonUnavailable, http.StatusServiceUnavailable},
		{CodeMQPublishFailed, http.StatusBadGateway},
		{Code("UNKNOWN_CODE"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		if got := HTTPStatus(tc.code); got != tc.want {
			t.Errorf("HTTPStatus(%s) = %d, want %d", tc.code, got, tc.want)
		}
	}
}

// TestWrapAndUnwrap 校验错误包装可被 errors.Is/As 追溯。
func TestWrapAndUnwrap(t *testing.T) {
	root := fmt.Errorf("connection refused")
	err := Wrap(CodeCommonUnavailable, "数据库不可用", root)

	if !errors.Is(err, root) {
		t.Fatal("errors.Is 应能追溯到根因")
	}

	var appErr *Error
	if !errors.As(err, &appErr) {
		t.Fatal("errors.As 应能提取 *Error")
	}
	if appErr.Code != CodeCommonUnavailable {
		t.Errorf("code = %s, want %s", appErr.Code, CodeCommonUnavailable)
	}
	if !Is(err, CodeCommonUnavailable) {
		t.Error("Is 应匹配错误码")
	}
	if Is(err, CodeCommonNotFound) {
		t.Error("Is 不应匹配其它错误码")
	}
}

// TestCodeOfNonAppError 校验非业务错误统一归为内部错误。
func TestCodeOfNonAppError(t *testing.T) {
	if got := CodeOf(errors.New("boom")); got != CodeCommonInternal {
		t.Errorf("CodeOf(普通错误) = %s, want %s", got, CodeCommonInternal)
	}
	if got := MessageOf(errors.New("boom")); got != "内部错误" {
		t.Errorf("MessageOf 应隐藏内部细节，得到 %q", got)
	}
}

// TestWithDetailsImmutability 校验附加细节不会修改原实例。
func TestWithDetailsImmutability(t *testing.T) {
	base := New(CodeCommonInvalidArgument, "参数错误")
	withDetails := base.WithDetails(map[string]string{"field": "page"})

	if base.Details != nil {
		t.Error("原实例不应被修改")
	}
	if withDetails.Details == nil {
		t.Error("新实例应携带细节")
	}
	if withDetails.Code != base.Code || withDetails.Message != base.Message {
		t.Error("新实例应保持错误码与消息一致")
	}
}

// TestHTTPStatusPkgCodes 覆盖规则包错误码的 HTTP 映射：
// 解析/校验失败是客户端内容问题（422），不是服务端故障（500）。
func TestHTTPStatusPkgCodes(t *testing.T) {
	cases := map[Code]int{
		CodePkgParseFailed:    http.StatusUnprocessableEntity,
		CodePkgPreviewExpired: http.StatusUnprocessableEntity,
		CodePkgOverLimit:      http.StatusUnprocessableEntity,
		CodePkgBatchConflict:  http.StatusConflict,
	}
	for code, want := range cases {
		if got := HTTPStatus(code); got != want {
			t.Errorf("HTTPStatus(%s) = %d，期望 %d", code, got, want)
		}
	}
}
