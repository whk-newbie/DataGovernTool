package password

import (
	"errors"
	"strings"
	"testing"
)

// TestHashAndVerify 验证哈希可被正确校验，且不同明文不通过。
func TestHashAndVerify(t *testing.T) {
	const plain = "Admin@12345"

	hashed, err := Hash(plain)
	if err != nil {
		t.Fatalf("Hash 失败: %v", err)
	}
	if !strings.HasPrefix(hashed, "$2") {
		t.Fatalf("哈希不是 bcrypt 形态: %s", hashed)
	}
	if hashed == plain {
		t.Fatal("哈希不得等于明文")
	}
	if err := Verify(hashed, plain); err != nil {
		t.Fatalf("Verify 失败: %v", err)
	}
	if err := Verify(hashed, "Admin@123456"); !errors.Is(err, ErrMismatch) {
		t.Fatalf("错误口令应返回 ErrMismatch，实际 %v", err)
	}
}

// TestHashSalting 验证相同明文两次哈希结果不同（salt 随机）。
func TestHashSalting(t *testing.T) {
	first, err := Hash("Admin@12345")
	if err != nil {
		t.Fatalf("Hash 失败: %v", err)
	}
	second, err := Hash("Admin@12345")
	if err != nil {
		t.Fatalf("Hash 失败: %v", err)
	}
	if first == second {
		t.Fatal("两次哈希结果相同，salt 未随机化")
	}
}

// TestHashRejectsWeakInput 验证过短/超长口令被拒绝。
func TestHashRejectsWeakInput(t *testing.T) {
	if _, err := Hash("short"); err == nil {
		t.Fatal("过短口令应报错")
	}
	if _, err := Hash(strings.Repeat("a", MaxPasswordLength+1)); err == nil {
		t.Fatal("超长口令应报错")
	}
}

// TestVerifyRejectsInvalidHash 验证非法存量哈希返回 ErrInvalidHash。
func TestVerifyRejectsInvalidHash(t *testing.T) {
	cases := map[string]string{
		"空哈希":      "",
		"非 bcrypt": "plain-text-password",
	}
	for name, hash := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Verify(hash, "Admin@12345"); !errors.Is(err, ErrInvalidHash) {
				t.Fatalf("期望 ErrInvalidHash，实际 %v", err)
			}
		})
	}
}
