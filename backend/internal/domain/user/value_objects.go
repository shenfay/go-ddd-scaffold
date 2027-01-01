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

// ValidateEmail 校验邮箱格式，返回规范化（去空白、整体小写）后的邮箱。
//
// 校验放在领域层是为了保证无论从 HTTP handler、CLI 还是测试用例进入，
// 规则都不可绕过（接入层的 binding 校验只是第一道闸）。
//
// 大小写处理是对 RFC 5321 的一次有意偏离：该规范只把域名部分定为大小写无关，
// 本地部分严格来说可以区分大小写。但现实是主流邮件服务商（Google / Microsoft /
// Yahoo 等）都把完整地址当作不区分大小写处理，严格区分只会造成两类损害：
//   - 可用性：用 New@x.com 注册后改输 new@x.com 就登不进去，而对用户来说那是同一个邮箱；
//   - 安全：同一 mailbox 能在本系统占两个账号，提权、试用额度、封禁与审计主体全部对不上。
//
// 存量大写本地部分的账号由迁移 009 归一；真出现大小写变体共存的脏数据，
// 那行会被迁移跳过并保留原值，需人工合并（否则撞上 unique 索引会让迁移整体失败）。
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
	if !strings.Contains(addr.Address, "@") {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
	}

	return strings.ToLower(addr.Address), nil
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
