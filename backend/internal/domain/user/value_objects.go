package user

import (
	"net/mail"
	"strings"

	"golang.org/x/crypto/bcrypt"

	validationErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/validation"
)

// 密码策略常量
const (
	// MinPasswordLength 密码最小长度
	MinPasswordLength = 8
	// MaxPasswordLength bcrypt 仅对前 72 字节做哈希，超出部分会被静默截断，
	// 因此必须在入口处拒绝，避免 "超长密码的后半段无效" 这类隐蔽缺陷
	MaxPasswordLength = 72
	// MaxEmailLength 邮箱最大长度，与 users.email VARCHAR(255) 对齐
	MaxEmailLength = 255
)

// ValidateEmail 校验邮箱格式，返回规范化（去空格、域名小写）后的邮箱。
//
// 校验放在领域层是为了保证无论从 HTTP handler、CLI 还是测试用例进入，
// 规则都不可绕过（接入层的 binding 校验只是第一道闸）。
func ValidateEmail(email string) (string, error) {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return "", validationErr.NewValidationError("EMAIL_REQUIRED", "Email is required")
	}
	if len(trimmed) > MaxEmailLength {
		return "", validationErr.NewValidationError("EMAIL_TOO_LONG", "Email is too long")
	}

	addr, err := mail.ParseAddress(trimmed)
	if err != nil {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
	}

	// 本地部分保留大小写，域名部分按 RFC 5321 视为大小写无关
	at := strings.LastIndex(addr.Address, "@")
	if at < 0 {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
	}

	return addr.Address[:at] + "@" + strings.ToLower(addr.Address[at+1:]), nil
}

// ValidatePassword 校验密码长度策略。
//
// 仅校验长度而不强制字符类别：复杂度规则由部署方按自身安全基线在接入层扩展，
// 领域层守住 bcrypt 的物理边界即可。
func ValidatePassword(password string) error {
	if len(password) < MinPasswordLength {
		return validationErr.NewValidationError("PASSWORD_TOO_SHORT", "Password must be at least 8 characters")
	}
	if len(password) > MaxPasswordLength {
		return validationErr.NewValidationError("PASSWORD_TOO_LONG", "Password must be at most 72 characters")
	}
	return nil
}

// HashPassword 哈希密码
func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}

	bytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}
