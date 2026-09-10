// Package token 负责用户会话 JWT 的签发与校验。
//
// 设计依据：04 §四（TokenPair / TokenClaims）、19 §4.1（claims 载入权限与数据范围）、
// 16 §4.3（用户面与机器面凭证隔离：本包只用于 /api/v1 用户面）。
//
// 令牌形态：
//   - Access Token：短时效（默认 15m），载入 tenant_id、权限点、org 数据范围，供鉴权与 RLS 使用；
//   - Refresh Token：长时效（默认 7d），仅载 jti 与 user_id，服务端在 Redis 记录 jti 白名单，
//     登出/改密时删除实现吊销（无状态 JWT 无法单独撤销）。
package token

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// 令牌类型（claims.typ），防止 refresh token 被当作 access token 使用。
const (
	TypeAccess  = "access"
	TypeRefresh = "refresh"
)

// 常见校验错误。
var (
	ErrEmptyToken   = errors.New("令牌为空")
	ErrInvalidToken = errors.New("令牌无效或已过期")
	ErrWrongType    = errors.New("令牌类型不匹配")
	ErrMissingClaim = errors.New("令牌缺少必要声明")
)

// Claims 是用户会话令牌的声明集合（04 §四）。
type Claims struct {
	UserID int64 `json:"uid"`
	// SessionID 是 access/refresh 共享的会话标识（sid）：
	// 登出只需删除该会话键即可同时废止两个令牌（refresh 白名单以 sid 为键）。
	SessionID       string   `json:"sid"`
	Username        string   `json:"usr"`
	TenantID        int64    `json:"tid"`
	MembershipID    int64    `json:"mid"`
	IsPlatformAdmin bool     `json:"padm"`
	Permissions     []string `json:"perms"`
	OrgUnitScopes   []int64  `json:"orgs"`
	Type            string   `json:"typ"`

	jwt.RegisteredClaims
}

// Issue 签发一个 access token（携带权限与数据范围）。
func (m *Manager) IssueAccess(input AccessInput) (string, error) {
	now := m.now()
	claims := Claims{
		UserID:          input.UserID,
		SessionID:       input.SessionID,
		Username:        input.Username,
		TenantID:        input.TenantID,
		MembershipID:    input.MembershipID,
		IsPlatformAdmin: input.IsPlatformAdmin,
		Permissions:     input.Permissions,
		OrgUnitScopes:   input.OrgUnitScopes,
		Type:            TypeAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    m.issuer,
			Subject:   fmt.Sprintf("%d", input.UserID),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(m.accessTTL)),
		},
	}
	return m.sign(claims)
}

// IssueRefresh 签发 refresh token（仅承载会话标识与轮换序号，不携带权限）。
//
// sessionID 为空时自动生成（登录场景）；刷新场景传入原会话 id，实现“同会话轮换”。
func (m *Manager) IssueRefresh(sessionID string, userID, tenantID, membershipID int64) (tokenID string, signed string, expiresAt time.Time, err error) {
	now := m.now()
	tokenID = uuid.NewString()
	if sessionID == "" {
		sessionID = uuid.NewString()
	}
	expiresAt = now.Add(m.refreshTTL)
	claims := Claims{
		UserID:       userID,
		SessionID:    sessionID,
		TenantID:     tenantID,
		MembershipID: membershipID,
		Type:         TypeRefresh,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    m.issuer,
			Subject:   fmt.Sprintf("%d", userID),
			ID:        tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
	}
	signed, err = m.sign(claims)
	return tokenID, signed, expiresAt, err
}

// Parse 解析并校验令牌签名与时效，返回声明。
func (m *Manager) Parse(raw string) (*Claims, error) {
	if raw == "" {
		return nil, ErrEmptyToken
	}
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("非预期的签名算法: %v", t.Header["alg"])
		}
		return m.secret, nil
	},
		jwt.WithIssuer(m.issuer),
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	)
	if err != nil || !parsed.Valid {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claims.Type == "" || claims.UserID == 0 {
		return nil, ErrMissingClaim
	}
	return claims, nil
}

// ParseAccess 解析并要求令牌类型为 access。
func (m *Manager) ParseAccess(raw string) (*Claims, error) {
	claims, err := m.Parse(raw)
	if err != nil {
		return nil, err
	}
	if claims.Type != TypeAccess {
		return nil, ErrWrongType
	}
	return claims, nil
}

// ParseRefresh 解析并要求令牌类型为 refresh。
func (m *Manager) ParseRefresh(raw string) (*Claims, error) {
	claims, err := m.Parse(raw)
	if err != nil {
		return nil, err
	}
	if claims.Type != TypeRefresh {
		return nil, ErrWrongType
	}
	return claims, nil
}

// AccessTTL 返回 access token 有效期。
func (m *Manager) AccessTTL() time.Duration { return m.accessTTL }

// RefreshTTL 返回 refresh token 有效期。
func (m *Manager) RefreshTTL() time.Duration { return m.refreshTTL }

// sign 使用 HS256 签名。
func (m *Manager) sign(claims Claims) (string, error) {
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(m.secret)
	if err != nil {
		return "", fmt.Errorf("签发令牌失败: %w", err)
	}
	return signed, nil
}
