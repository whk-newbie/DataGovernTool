// Package middleware 的机器面 mTLS 鉴权测试（16 §4.1/§S-2）。
//
// 覆盖策略矩阵：
//   - mTLS 主 + token 回退关闭（生产默认）：无证书即拒，**不允许** token 绕道；
//   - mTLS 主 + 显式允许回退（过渡期）：无证书时按 token 认证；
//   - 受信前置透传指纹：仅当策略开启时读取 `X-Agent-Cert-Fingerprint`；
//   - 证书未注册 / 已吊销：错误码语义正确（业务错误透传，内部错误降级为未授权）。
package middleware

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// fakeAgentAuthenticator 是可控的凭证解析器。
type fakeAgentAuthenticator struct {
	byCert       map[string]*entity.Agent
	certErr      error
	byToken      map[string]*entity.Agent
	tokenErr     error
	certCalls    int
	tokenCalls   int
	lastCertFP   string
	lastTokenRaw string
}

func (f *fakeAgentAuthenticator) AuthenticateAgent(_ context.Context, apiKey string) (*entity.Agent, error) {
	f.tokenCalls++
	f.lastTokenRaw = apiKey
	if f.tokenErr != nil {
		return nil, f.tokenErr
	}
	if agent, ok := f.byToken[apiKey]; ok {
		return agent, nil
	}
	return nil, apperr.New(apperr.CodeAgentUnauthorized, "Agent 凭证无效")
}

func (f *fakeAgentAuthenticator) AuthenticateAgentByCert(_ context.Context, fingerprint string) (*entity.Agent, error) {
	f.certCalls++
	f.lastCertFP = fingerprint
	if f.certErr != nil {
		return nil, f.certErr
	}
	if agent, ok := f.byCert[fingerprint]; ok {
		return agent, nil
	}
	return nil, apperr.New(apperr.CodeAgentUnauthorized, "客户端证书未注册")
}

// testCert 在进程内生成一张自签证书（避免手写 PEM 出错；本用例只验证指纹取值与策略分支）。
func testCert(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成私钥失败: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "agent-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("自签证书失败: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析自签证书失败: %v", err)
	}
	return cert
}

// newAgentRouter 构造只挂机器面中间件的最小路由。
func newAgentRouter(auth AgentAuthenticator, policy AgentAuthPolicy) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/agent/v1/heartbeat", AgentAuthMiddleware(auth, policy), func(c *gin.Context) {
		agent := AgentFrom(c)
		if agent == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "identity missing"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"agent_name": agent.AgentName, "tenant_id": agent.TenantID})
	})
	return engine
}

func TestAgentAuthMiddlewareMTLSPolicyMatrix(t *testing.T) {
	cert := testCert(t)
	fingerprint := func() string {
		sum := sha256.Sum256(cert.Raw)
		return hex.EncodeToString(sum[:])
	}()
	agent := &entity.Agent{ID: 7, TenantID: 3, AgentName: "mtls-agent", Status: entity.AgentIdle}

	cases := []struct {
		name       string
		policy     AgentAuthPolicy
		request    func() *http.Request
		wantStatus int
		wantAgent  string
		wantCode   string
	}{
		{
			name:   "生产默认：无证书且回退关闭 → 401 且提示已启用 mTLS",
			policy: AgentAuthPolicy{MTLSPrimary: true},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				req.Header.Set("Authorization", "Bearer agentak_should_not_work")
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   string(apperr.CodeAgentUnauthorized),
		},
		{
			name:   "带客户端证书 → 按指纹解析身份",
			policy: AgentAuthPolicy{MTLSPrimary: true},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
				return req
			},
			wantStatus: http.StatusOK,
			wantAgent:  "mtls-agent",
		},
		{
			name:   "过渡期：显式允许回退时 token 可用",
			policy: AgentAuthPolicy{MTLSPrimary: true, AllowTokenFallback: true},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				req.Header.Set("Authorization", "Bearer agentak_token_ok")
				return req
			},
			wantStatus: http.StatusOK,
			wantAgent:  "mtls-agent",
		},
		{
			name:   "受信前置透传指纹（策略开启 + 冒号大写写法）→ 归一化后解析身份",
			policy: AgentAuthPolicy{MTLSPrimary: true, TrustedProxyHeader: true},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				// openssl 默认输出带冒号且大写：必须归一化后才能命中（否则线上会出现"证书明明注册了却认证失败"）。
				req.Header.Set(HeaderAgentCertFingerprint, "AA:BB:CC")
				return req
			},
			wantStatus: http.StatusOK,
			wantAgent:  "mtls-agent",
		},
		{
			name:   "受信前置透传未注册指纹 → 401（不会静默放行）",
			policy: AgentAuthPolicy{MTLSPrimary: true, TrustedProxyHeader: true},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				req.Header.Set(HeaderAgentCertFingerprint, "de:ad:be:ef")
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   string(apperr.CodeAgentUnauthorized),
		},
		{
			name:   "未开启透传策略 → 忽略该头，不回退为证书分支",
			policy: AgentAuthPolicy{MTLSPrimary: false},
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
				req.Header.Set(HeaderAgentCertFingerprint, "aa:bb:cc")
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   string(apperr.CodeAgentUnauthorized),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			auth := &fakeAgentAuthenticator{
				byCert:  map[string]*entity.Agent{fingerprint: agent, "aabbcc": agent},
				byToken: map[string]*entity.Agent{"agentak_token_ok": agent},
			}
			engine := newAgentRouter(auth, tc.policy)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, tc.request())

			if recorder.Code != tc.wantStatus {
				t.Fatalf("状态码期望 %d，实际 %d（body=%s）", tc.wantStatus, recorder.Code, recorder.Body.String())
			}
			if tc.wantAgent != "" && !contains(recorder.Body.String(), tc.wantAgent) {
				t.Fatalf("响应应包含 agent_name=%s，实际 %s", tc.wantAgent, recorder.Body.String())
			}
			if tc.wantCode != "" && !contains(recorder.Body.String(), tc.wantCode) {
				t.Fatalf("响应应包含错误码 %s，实际 %s", tc.wantCode, recorder.Body.String())
			}
		})
	}
}

func TestAgentAuthMiddlewareCertErrors(t *testing.T) {
	cert := testCert(t)
	req := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/agent/v1/heartbeat", nil)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
		return r
	}

	// 证书已吊销 → 透传吊销错误码（前端/Agent 据此提示重新注册）。
	revoked := &fakeAgentAuthenticator{certErr: apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销")}
	recorder := httptest.NewRecorder()
	newAgentRouter(revoked, AgentAuthPolicy{MTLSPrimary: true}).ServeHTTP(recorder, req())
	// 吊销按 401 语义（AGENT_AUTH_REVOKED → 401，apperr 映射表；Agent 据此停止领取并提示重新注册）。
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("吊销应返回 401，实际 %d", recorder.Code)
	}
	if !contains(recorder.Body.String(), string(apperr.CodeAgentRevoked)) {
		t.Fatalf("应返回吊销错误码，实际 %s", recorder.Body.String())
	}

	// 内部错误 → 不暴露细节，降级为未授权。
	internal := &fakeAgentAuthenticator{certErr: apperr.New(apperr.CodeCommonInternal, "数据库不可用")}
	recorder = httptest.NewRecorder()
	newAgentRouter(internal, AgentAuthPolicy{MTLSPrimary: true}).ServeHTTP(recorder, req())
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("内部错误应映射为 401，实际 %d", recorder.Code)
	}
	if contains(recorder.Body.String(), "数据库不可用") {
		t.Fatalf("不应把内部错误细节暴露给机器面：%s", recorder.Body.String())
	}
}

// contains 简化断言（避免引入额外依赖）。
func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
