package secret

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 这些常量用于验证「错误/检查结果不泄露解析值或 token」。
const (
	testVaultToken  = "hvs.SUPER-SECRET-TOKEN-7c1e"
	testVaultSecret = "VAULT-SECRET-VALUE-9f3a"
)

// writeCertPEM 把 httptest TLS 服务器的证书写成 PEM 文件（供 CA 配置测试）。
func writeCertPEM(t *testing.T, cert *x509.Certificate) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vault-ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatalf("写入 CA 证书失败: %v", err)
	}
	return path
}

// newFakeVaultResolver 构造指向假 Vault 的 Resolver（token 走 env 引用）。
func newFakeVaultResolver(t *testing.T, server *httptest.Server, cfg VaultConfig) Resolver {
	t.Helper()
	t.Setenv("DGP_TEST_VAULT_TOKEN", testVaultToken)
	cfg.Address = server.URL
	if cfg.TokenRef == "" {
		cfg.TokenRef = "env:DGP_TEST_VAULT_TOKEN"
	}
	client, err := NewVaultClient(cfg)
	if err != nil {
		t.Fatalf("构造 Vault 客户端失败: %v", err)
	}
	return Resolver{Vault: client}
}

// kvV2Body 构造 KV v2 响应。
func kvV2Body(fields map[string]any) []byte {
	body, _ := json.Marshal(map[string]any{
		"data": map[string]any{"data": fields, "metadata": map[string]any{"version": 1}},
	})
	return body
}

// TestVaultResolveSuccessAndPath 验证 vault:// 成功解析、KV v2 路径口径、token 与 namespace 请求头。
func TestVaultResolveSuccessAndPath(t *testing.T) {
	var gotPath, gotMethod, gotToken, gotNamespace string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		gotToken = r.Header.Get("X-Vault-Token")
		gotNamespace = r.Header.Get("X-Vault-Namespace")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(kvV2Body(map[string]any{
			"password": testVaultSecret,
			"other":    "another-value",
		}))
	}))
	defer server.Close()

	resolver := newFakeVaultResolver(t, server, VaultConfig{
		Namespace: "ns-team-a", Timeout: 2 * time.Second,
	})
	value, err := resolver.Resolve("vault://secret/team/app/prod#password")
	if err != nil {
		t.Fatalf("vault:// 解析失败: %v", err)
	}
	if value != testVaultSecret {
		t.Fatalf("解析值不符: %q", value)
	}
	if gotMethod != http.MethodGet || gotPath != "/v1/secret/data/team/app/prod" {
		t.Fatalf("KV v2 路径口径不符: method=%s path=%s", gotMethod, gotPath)
	}
	if gotToken != testVaultToken {
		t.Fatalf("X-Vault-Token 未按 token_ref 注入")
	}
	if gotNamespace != "ns-team-a" {
		t.Fatalf("X-Vault-Namespace 不符: %q", gotNamespace)
	}

	// Check 只返回布尔/原因，不返回密钥值；成功时可解析且 reason 为空。
	ok, reason := resolver.Check("vault://secret/team/app/prod#password")
	if !ok || reason != "" {
		t.Fatalf("可解析的 vault:// 检查结果不符: ok=%v reason=%q", ok, reason)
	}
}

// TestVaultResolveWithoutNamespace 验证未配置 namespace 时不发送命名空间头。
func TestVaultResolveWithoutNamespace(t *testing.T) {
	var hasNamespaceHeader bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasNamespaceHeader = r.Header["X-Vault-Namespace"]
		_, _ = w.Write(kvV2Body(map[string]any{"password": testVaultSecret}))
	}))
	defer server.Close()

	resolver := newFakeVaultResolver(t, server, VaultConfig{})
	if _, err := resolver.Resolve("vault://secret/target#password"); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if hasNamespaceHeader {
		t.Fatal("未配置 namespace 时不应发送 X-Vault-Namespace")
	}
}

// TestVaultResolveTokenFromFile 验证 Vault token 也可以走 file:// secret 引用。
func TestVaultResolveTokenFromFile(t *testing.T) {
	var gotToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Vault-Token")
		_, _ = w.Write(kvV2Body(map[string]any{"password": testVaultSecret}))
	}))
	defer server.Close()

	tokenPath := filepath.Join(t.TempDir(), "vault_token")
	if err := os.WriteFile(tokenPath, []byte(testVaultToken+"\n"), 0o600); err != nil {
		t.Fatalf("写入 token 文件失败: %v", err)
	}
	client, err := NewVaultClient(VaultConfig{
		Address: server.URL, TokenRef: "file://" + tokenPath, Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("构造 Vault 客户端失败: %v", err)
	}
	resolver := Resolver{Vault: client}
	if _, err := resolver.Resolve("vault://secret/target#password"); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if gotToken != testVaultToken {
		t.Fatalf("文件 token 未去掉末尾换行或未注入: %q", gotToken)
	}
}

// TestVaultResolveFailuresNeverLeak 覆盖缺字段、非字符串、空值、403、404、500、非法响应与超时，
// 断言错误与 Check 原因只给出安全上下文，绝不含密钥值或 token。
func TestVaultResolveFailuresNeverLeak(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		field   string
		want    string
	}{
		{
			name: "缺字段",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(kvV2Body(map[string]any{"password": testVaultSecret}))
			},
			field: "missing",
			want:  "不存在字段",
		},
		{
			name: "非字符串(对象)",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(kvV2Body(map[string]any{"nested": map[string]any{"password": testVaultSecret}}))
			},
			field: "nested",
			want:  "不是字符串",
		},
		{
			name: "非字符串(数字)",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(kvV2Body(map[string]any{"num": 12345}))
			},
			field: "num",
			want:  "不是字符串",
		},
		{
			name: "空字符串",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(kvV2Body(map[string]any{"password": ""}))
			},
			field: "password",
			want:  "为空",
		},
		{
			name: "403 且响应体回显 token 也不得泄露",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"errors":["permission denied for token ` + testVaultToken + `"]}`))
			},
			field: "password",
			want:  "403",
		},
		{
			name: "404",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errors":[]}`))
			},
			field: "password",
			want:  "404",
		},
		{
			name: "500",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(testVaultSecret))
			},
			field: "password",
			want:  "异常状态码 500",
		},
		{
			name: "非法 JSON",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("<html>not json " + testVaultSecret + "</html>"))
			},
			field: "password",
			want:  "不是合法 JSON",
		},
		{
			name: "KV v1 结构（缺少 data.data）",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"data":{"password":"` + testVaultSecret + `"}}`))
			},
			field: "password",
			want:  "KV v2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			resolver := newFakeVaultResolver(t, server, VaultConfig{Timeout: 2 * time.Second})
			ref := "vault://secret/target#" + tc.field

			_, err := resolver.Resolve(ref)
			if err == nil {
				t.Fatalf("期望解析失败，实际成功")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.want, err)
			}
			assertNoVaultLeak(t, err.Error())

			ok, reason := resolver.Check(ref)
			if ok || reason == "" {
				t.Fatalf("失败用例 Check 应返回不可解析且有原因: ok=%v reason=%q", ok, reason)
			}
			assertNoVaultLeak(t, reason)
		})
	}
}

// assertNoVaultLeak 断言文本不含密钥值、token 或请求头名称中的 token 值。
func assertNoVaultLeak(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, testVaultSecret) {
		t.Fatalf("错误/检查原因泄露了密钥值: %s", text)
	}
	if strings.Contains(text, testVaultToken) {
		t.Fatalf("错误/检查原因泄露了 Vault token: %s", text)
	}
}

// TestVaultResolveTimeout 验证请求超时（client timeout 与 context deadline）给出明确错误。
func TestVaultResolveTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	resolver := newFakeVaultResolver(t, server, VaultConfig{Timeout: 40 * time.Millisecond})
	start := time.Now()
	_, err := resolver.Resolve("vault://secret/target#password")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("应返回超时错误，实际: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("超时未生效，耗时 %s", elapsed)
	}
	assertNoVaultLeak(t, err.Error())

	// ctx 自带更短的 deadline 时也应按超时处理。
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = resolver.ResolveContext(ctx, "vault://secret/target#password")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("ctx deadline 应返回超时错误，实际: %v", err)
	}
	assertNoVaultLeak(t, err.Error())
}

// TestVaultNotConfigured 验证未配置 Vault 时 vault:// 给出可操作错误且不泄露值/token。
func TestVaultNotConfigured(t *testing.T) {
	resolver := Resolver{}
	_, err := resolver.Resolve("vault://secret/target#password")
	if err == nil {
		t.Fatal("未配置 Vault 时 vault:// 应报错")
	}
	for _, want := range []string{"Vault 未配置", "vault.address", "DGP_VAULT_ADDRESS", "env:", "file://"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("未配置错误应包含可操作提示 %q，实际: %v", want, err)
		}
	}
	ok, reason := resolver.Check("vault://secret/target#password")
	if ok || !strings.Contains(reason, "Vault 未配置") {
		t.Fatalf("Check 应说明未配置: ok=%v reason=%q", ok, reason)
	}
	assertNoVaultLeak(t, err.Error())
	assertNoVaultLeak(t, reason)
}

// TestVaultTokenMissing 验证 token 引用不可用时给出明确错误且不泄露值。
func TestVaultTokenMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(kvV2Body(map[string]any{"password": testVaultSecret}))
	}))
	defer server.Close()

	t.Setenv("DGP_TEST_VAULT_TOKEN", "")
	client, err := NewVaultClient(VaultConfig{Address: server.URL, TokenRef: "env:DGP_TEST_VAULT_TOKEN", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("构造 Vault 客户端失败: %v", err)
	}
	resolver := Resolver{Vault: client}
	_, err = resolver.Resolve("vault://secret/target#password")
	if err == nil || !strings.Contains(err.Error(), "未设置或为空") || !strings.Contains(err.Error(), "DGP_TEST_VAULT_TOKEN") {
		t.Fatalf("token 缺失错误不符: %v", err)
	}
	assertNoVaultLeak(t, err.Error())
}

// TestVaultTLSConfiguredCAAndInsecure 验证自定义 CA 校验与 insecure_skip_verify 开关。
func TestVaultTLSConfiguredCAAndInsecure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(kvV2Body(map[string]any{"password": testVaultSecret}))
	}))
	defer server.Close()
	t.Setenv("DGP_TEST_VAULT_TOKEN", testVaultToken)
	caPath := writeCertPEM(t, server.Certificate())

	// 默认校验：自签证书不被信任 → 连接失败（不泄露 token）。
	untrusted, err := NewVaultClient(VaultConfig{
		Address: server.URL, TokenRef: "env:DGP_TEST_VAULT_TOKEN", Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("构造客户端失败: %v", err)
	}
	if _, err := (Resolver{Vault: untrusted}).Resolve("vault://secret/target#password"); err == nil {
		t.Fatal("未配置 CA 时自签证书应校验失败")
	} else {
		assertNoVaultLeak(t, err.Error())
	}

	// 配置 CA：校验通过。
	trusted, err := NewVaultClient(VaultConfig{
		Address: server.URL, TokenRef: "env:DGP_TEST_VAULT_TOKEN", Timeout: 2 * time.Second, CACertPath: caPath,
	})
	if err != nil {
		t.Fatalf("配置 CA 构造客户端失败: %v", err)
	}
	if value, err := (Resolver{Vault: trusted}).Resolve("vault://secret/target#password"); err != nil || value != testVaultSecret {
		t.Fatalf("配置 CA 后应解析成功: value=%q err=%v", value, err)
	}

	// 显式跳过校验（仅 debug 模式由 config 校验放行；secret 包本身允许构造）。
	insecure, err := NewVaultClient(VaultConfig{
		Address: server.URL, TokenRef: "env:DGP_TEST_VAULT_TOKEN", Timeout: 2 * time.Second, InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatalf("insecure 构造客户端失败: %v", err)
	}
	if _, err := (Resolver{Vault: insecure}).Resolve("vault://secret/target#password"); err != nil {
		t.Fatalf("insecure_skip_verify 应允许自签证书: %v", err)
	}
}

// TestParseVaultRef 验证引用语法解析（成功与失败），失败信息不回显原始输入。
func TestParseVaultRef(t *testing.T) {
	valid := map[string]VaultRef{
		"vault://secret/target#password":        {Mount: "secret", Path: "target", Field: "password"},
		"  vault://kv/team/app/prod#api_key  ":  {Mount: "kv", Path: "team/app/prod", Field: "api_key"},
		"vault://secret/a.b_c-d#pass.word":      {Mount: "secret", Path: "a.b_c-d", Field: "pass.word"},
		"vault://secret/target#p@ss":            {Mount: "secret", Path: "target", Field: "p@ss"},
		"vault://secret/target#field-with-dash": {Mount: "secret", Path: "target", Field: "field-with-dash"},
	}
	for raw, want := range valid {
		got, err := ParseVaultRef(raw)
		if err != nil {
			t.Fatalf("引用 %q 应合法，实际报错: %v", raw, err)
		}
		if got != want {
			t.Fatalf("引用 %q 解析结果不符: got=%+v want=%+v", raw, got, want)
		}
	}

	invalid := []string{
		"", "env:FOO", "vault://", "vault://mysecret/target", "vault://mysecret#password",
		"vault:///target#password", "vault://mysecret/#password", "vault://mysecret//target#password",
		"vault://mysecret/../target#password", "vault://mysecret/./target#password",
		"vault://mysecret/target#", "vault://mysecret/target#a#b", "vault://mysecret/target#a/b",
		"vault://mysecret/target#a?b", "vault://mysecret/target#a&b", "vault://se cret/target#password",
		"vault://mysecret/target#pass word", "vault://mysecret/target#pass\nword",
		"vault://se@cret/target#password", "vault://mysecret/tar get#password",
		"vault://mysecret/target#password/extra",
	}
	for _, raw := range invalid {
		if _, err := ParseVaultRef(raw); err == nil {
			t.Fatalf("引用 %q 应被拒绝", raw)
		} else if raw != "" && raw != PrefixVault && strings.Contains(err.Error(), raw) {
			t.Fatalf("格式错误不得回显原始输入 %q，实际: %v", raw, err)
		}
	}
}

// TestValidateVaultConfig 验证 Vault 客户端配置校验（地址/token 引用/超时/CA/TLS 组合）。
func TestValidateVaultConfig(t *testing.T) {
	goodAddr := "https://vault.internal:8200"
	cases := []struct {
		name    string
		cfg     VaultConfig
		wantErr string
	}{
		{"地址为空", VaultConfig{TokenRef: "env:V"}, "vault.address 不能为空"},
		{"非 http(s) 地址", VaultConfig{Address: "ftp://vault.internal", TokenRef: "env:V"}, "http(s)"},
		{"地址无主机", VaultConfig{Address: "https://", TokenRef: "env:V"}, "http(s)"},
		{"地址含用户信息", VaultConfig{Address: "https://user:pass@vault.internal:8200", TokenRef: "env:V"}, "用户信息"},
		{"地址含查询参数", VaultConfig{Address: "https://vault.internal:8200?x=1", TokenRef: "env:V"}, "查询参数"},
		{"token_ref 为空", VaultConfig{Address: goodAddr}, "vault.token_ref 不能为空"},
		{"token_ref 为明文", VaultConfig{Address: goodAddr, TokenRef: testVaultToken}, "必须是 env:变量名 或 file:///绝对路径"},
		{"token_ref 为 vault://", VaultConfig{Address: goodAddr, TokenRef: "vault://secret/token#value"}, "必须是 env:变量名 或 file:///绝对路径"},
		{"token_ref env 名非法", VaultConfig{Address: goodAddr, TokenRef: "env:1BAD"}, "变量名非法"},
		{"token_ref file 相对路径", VaultConfig{Address: goodAddr, TokenRef: "file://relative/token"}, "绝对路径"},
		{"timeout 为负", VaultConfig{Address: goodAddr, TokenRef: "env:V", Timeout: -time.Second}, "不能为负数"},
		{"namespace 含空白", VaultConfig{Address: goodAddr, TokenRef: "env:V", Namespace: "ns team"}, "namespace"},
		{"CA 与 insecure 同时设置", VaultConfig{Address: goodAddr, TokenRef: "env:V", CACertPath: "/etc/vault/ca.pem", InsecureSkipVerify: true}, "不能同时设置"},
		{"CA 文件不存在", VaultConfig{Address: goodAddr, TokenRef: "env:V", CACertPath: "/not/exist/vault-ca.pem"}, "读取 Vault CA 证书失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewVaultClient(tc.cfg)
			if err == nil {
				t.Fatalf("期望配置校验失败，实际通过")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.wantErr, err)
			}
			if strings.Contains(err.Error(), testVaultToken) {
				t.Fatalf("配置错误不得包含 token: %v", err)
			}
		})
	}

	// 合法配置：默认超时 5s；地址末尾 / 被归一化；允许带路径前缀。
	client, err := NewVaultClient(VaultConfig{Address: "https://vault.internal:8200/base/", TokenRef: "env:DGP_VAULT_TOKEN"})
	if err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}
	if client.timeout != defaultVaultTimeout {
		t.Fatalf("默认超时应为 %s，实际 %s", defaultVaultTimeout, client.timeout)
	}
	if client.address != "https://vault.internal:8200/base" {
		t.Fatalf("地址归一化不符: %q", client.address)
	}
}
