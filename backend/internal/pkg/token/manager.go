package token

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// MinSecretLength 是 HS256 签名密钥的最短长度（256bit）。
const MinSecretLength = 32

// Config 是令牌管理器配置（来自 config.Auth.JWT）。
type Config struct {
	Issuer     string
	Secret     []byte
	AccessTTL  time.Duration
	RefreshTTL time.Duration
}

// Manager 签发与校验用户会话令牌。
type Manager struct {
	issuer     string
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	now        func() time.Time
}

// AccessInput 是签发 access token 所需的输入。
type AccessInput struct {
	// SessionID 与 refresh token 共享（sid），用于登出时整会话吊销。
	SessionID       string
	UserID          int64
	Username        string
	TenantID        int64
	MembershipID    int64
	IsPlatformAdmin bool
	Permissions     []string
	OrgUnitScopes   []int64
}

// NewManager 构造 Manager 并校验配置。
func NewManager(cfg Config) (*Manager, error) {
	if cfg.Issuer == "" {
		return nil, fmt.Errorf("auth.jwt.issuer 不能为空")
	}
	if len(cfg.Secret) < MinSecretLength {
		return nil, fmt.Errorf("JWT 密钥长度不足 %d 字节", MinSecretLength)
	}
	if cfg.AccessTTL <= 0 {
		return nil, fmt.Errorf("auth.jwt.access_ttl 必须大于 0")
	}
	if cfg.RefreshTTL <= 0 {
		return nil, fmt.Errorf("auth.jwt.refresh_ttl 必须大于 0")
	}
	if cfg.RefreshTTL <= cfg.AccessTTL {
		return nil, fmt.Errorf("auth.jwt.refresh_ttl 必须大于 access_ttl")
	}
	return &Manager{
		issuer:     cfg.Issuer,
		secret:     cfg.Secret,
		accessTTL:  cfg.AccessTTL,
		refreshTTL: cfg.RefreshTTL,
		now:        time.Now,
	}, nil
}

// NewSessionID 生成新的会话标识（sid）。
func NewSessionID() string { return uuid.NewString() }
