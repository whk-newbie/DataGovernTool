package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveEnv 验证 env: 引用读取环境变量。
func TestResolveEnv(t *testing.T) {
	t.Setenv("DGP_TEST_SECRET", "s3cr3t-value")
	value, err := Resolver{}.Resolve("env:DGP_TEST_SECRET")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if value != "s3cr3t-value" {
		t.Fatalf("取值错误: %q", value)
	}
}

// TestResolveFile 验证 file:// 引用读取挂载文件并裁剪换行。
func TestResolveFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jwt_secret")
	if err := os.WriteFile(path, []byte("from-file-secret\n"), 0o600); err != nil {
		t.Fatalf("写入测试密钥失败: %v", err)
	}
	value, err := Resolver{}.Resolve("file://" + path)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if value != "from-file-secret" {
		t.Fatalf("未裁剪换行或取值错误: %q", value)
	}
}

// TestResolveRejectsInvalid 验证非法/不可用引用返回错误。
func TestResolveRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"空引用":         "",
		"缺少变量名":       "env:",
		"未设置的环境变量":    "env:DGP_NOT_EXIST_VAR",
		"缺少文件路径":      "file://",
		"文件不存在":       "file:///not/exist/secret",
		"vault 未配置":   "vault://secret/jwt#key",
		"未加前缀的明文(生产)": "plain-text-secret",
	}
	for name, ref := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := (Resolver{}).Resolve(ref); err == nil {
				t.Fatalf("引用 %q 期望报错，实际通过", ref)
			}
		})
	}
}

// TestResolveLiteralWhenAllowed 验证 debug 模式允许字面量。
func TestResolveLiteralWhenAllowed(t *testing.T) {
	value, err := Resolver{AllowLiteral: true}.Resolve("plain-text-secret")
	if err != nil {
		t.Fatalf("允许字面量时不应报错: %v", err)
	}
	if value != "plain-text-secret" {
		t.Fatalf("取值错误: %q", value)
	}
}

// TestResolveErrorMessage 验证错误信息包含引用上下文但不等同于密钥本身。
func TestResolveErrorMessage(t *testing.T) {
	_, err := Resolver{}.Resolve("env:DGP_NOT_EXIST_VAR")
	if err == nil || !strings.Contains(err.Error(), "DGP_NOT_EXIST_VAR") {
		t.Fatalf("错误信息应包含变量名，实际: %v", err)
	}
}

// TestCheckNeverReturnsValue 验证可用性检查只返回布尔与原因，绝不回显密钥值。
func TestCheckNeverReturnsValue(t *testing.T) {
	const secretValue = "TOP-SECRET-VALUE-9f3a"
	t.Setenv("DGP_CHECK_SECRET", secretValue)

	ok, reason := (Resolver{}).Check("env:DGP_CHECK_SECRET")
	if !ok || reason != "" {
		t.Fatalf("已设置的 env 引用应可解析，实际 ok=%v reason=%q", ok, reason)
	}
	if strings.Contains(reason, secretValue) {
		t.Fatalf("检查结果不得包含密钥值，实际 reason=%q", reason)
	}

	t.Setenv("DGP_EMPTY_SECRET", "")
	ok, reason = (Resolver{}).Check("env:DGP_EMPTY_SECRET")
	if ok {
		t.Fatal("空环境变量不应视为可解析")
	}
	if !strings.Contains(reason, "DGP_EMPTY_SECRET") {
		t.Fatalf("失败原因应指出引用名，实际 %q", reason)
	}
	if strings.Contains(reason, secretValue) {
		t.Fatalf("失败原因不得包含密钥值，实际 %q", reason)
	}
}

// TestCheckFileAndVault 验证 file:// 可用性与 vault:// 未配置时的诚实失败。
func TestCheckFileAndVault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("file-secret-value\n"), 0o600); err != nil {
		t.Fatalf("写入测试密钥失败: %v", err)
	}
	if ok, reason := (Resolver{}).Check("file://" + path); !ok || reason != "" {
		t.Fatalf("已存在的 file:// 引用应可解析，实际 ok=%v reason=%q", ok, reason)
	}
	if ok, reason := (Resolver{}).Check("file:///not/exist/secret"); ok || reason == "" {
		t.Fatalf("不存在的 file:// 引用应不可解析，实际 ok=%v reason=%q", ok, reason)
	}
	ok, reason := (Resolver{}).Check("vault://secret/target#password")
	if ok {
		t.Fatal("Vault 未配置时 vault:// 不应报告可解析")
	}
	if !strings.Contains(reason, "Vault 未配置") || !strings.Contains(reason, "DGP_VAULT_ADDRESS") {
		t.Fatalf("vault:// 未配置时失败原因应给出可操作提示，实际 %q", reason)
	}
}
