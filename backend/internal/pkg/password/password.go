// Package password 提供口令哈希与校验。
//
// 使用 bcrypt（golang.org/x/crypto/bcrypt）：
//   - 自适应成本因子，哈希自带 salt 与 cost，便于后续提升强度；
//   - 单次比对 ~50-100ms，配合登录失败计数足以抵御离线爆破；
//   - 存储形态固定 `$2a$cost$salt+hash`，可直接落 users.password_hash。
//
// 安全约定（20 §五）：口令明文只存在于请求内存与比对过程中，
// 任何日志、审计、错误信息都不得包含明文或哈希（见 logger 脱敏规则）。
package password

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// DefaultCost 是默认 bcrypt 成本因子（12 为当前推荐值）。
const DefaultCost = 12

// MinPasswordLength 是最短口令长度，用于注册/改密校验。
const MinPasswordLength = 8

// MaxPasswordLength 是 bcrypt 的输入上限（超过 72 字节会被静默截断）。
const MaxPasswordLength = 72

// ErrMismatch 表示口令不匹配。
var ErrMismatch = errors.New("口令不匹配")

// ErrInvalidHash 表示存储的哈希格式非法（非 bcrypt 形态）。
var ErrInvalidHash = errors.New("口令哈希格式非法")

// Hash 生成 bcrypt 哈希；空口令或超长口令直接报错，避免产生弱/截断哈希。
func Hash(plain string) (string, error) {
	if err := validate(plain); err != nil {
		return "", err
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(plain), DefaultCost)
	if err != nil {
		return "", fmt.Errorf("生成口令哈希失败: %w", err)
	}
	return string(hashed), nil
}

// Verify 校验明文口令与哈希是否匹配。
//
// 返回 ErrMismatch 表示口令错误；ErrInvalidHash 表示存量哈希不可用
// （调用方应记录告警并拒绝登录，而不是放行）。
func Verify(hash, plain string) error {
	if hash == "" {
		return ErrInvalidHash
	}
	// 空口令必然不匹配，但仍走一次比对分支以保持耗时稳定。
	if plain == "" {
		return ErrMismatch
	}
	err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bcrypt.ErrMismatchedHashAndPassword):
		return ErrMismatch
	case errors.Is(err, bcrypt.ErrHashTooShort):
		return ErrInvalidHash
	default:
		return ErrInvalidHash
	}
}

// validate 校验口令长度约束。
func validate(plain string) error {
	if len(plain) < MinPasswordLength {
		return fmt.Errorf("口令长度至少 %d 位", MinPasswordLength)
	}
	if len(plain) > MaxPasswordLength {
		return fmt.Errorf("口令长度不能超过 %d 字节", MaxPasswordLength)
	}
	return nil
}
