package user

import (
	"net/mail"
	"strings"
	"unicode"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/unicode/norm"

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
//
// 只接受"裸 addr-spec"（不含显示名/注释/引号）是为了让归一可反复执行：
// mail.ParseAddress 会把 "Foo Bar <foo@bar.com>" 解析成 addr-spec foo@bar.com，
// 于是同一身份“过一次”与“不过”会得到两个不同的值，账号归属随调用路径漂移；
// 带引号的本地部分（"a b"@x.com）虽然字面相等，但归一结果再校验仍会失败。
// 邮箱在本系统里是登录凭据而非展示文本，拒绝这些形态没有可用性功能损失。
//
// 未加"仅 ASCII"限制（硬限制会砍掉合法的国际化邮箱），反仿冒改在
// Unicode 层收口：先做 NFKC 归一（全角/兼容字符并到同一码位，保证归一幂等），
// 再拒绝拉丁与西里尔/希腊混排的地址（homoglyph 攻击的主载体），见 mixedConfusableScript。
func ValidateEmail(email string) (string, error) {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return "", validationErr.NewValidationError("EMAIL_REQUIRED", "Email is required")
	}
	if len(trimmed) > MaxEmailLength {
		return "", validationErr.NewValidationError("EMAIL_TOO_LONG", "Email is too long")
	}

	// NFKC 归一必须在解析之前：全角 "ｆｏｏ＿ｅｘａｍｐｌｅ．ｃｏｍ" 与它的
	// ASCII 写法在邮件系统里是同一身份，不归一就会占两个账号；
	// 归一本身幂等，不会破坏"归一结果再校验仍成立"的性质
	normalized := norm.NFKC.String(trimmed)
	if len(normalized) > MaxEmailLength {
		return "", validationErr.NewValidationError("EMAIL_TOO_LONG", "Email is too long")
	}

	addr, err := mail.ParseAddress(normalized)
	if err != nil {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
	}
	if !strings.Contains(addr.Address, "@") {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
	}
	// 显示名会被 ParseAddress 丢弃，拿它当邮箱写入等于凭空造出一个身份
	if addr.Name != "" || !strings.EqualFold(normalized, addr.Address) {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email must be a plain address without display name or comments")
	}
	// 引号包住的本地部分与 EqualFold 的字面相等不矛盾，但归一结果不可反复成立，
	// 因此一并拒掉；尖括号/括号/反斜杆是注释与地址字面量等 RFC 2822 复合形态的入口，
	// 它们都不是本系统需要的登录凭据写法
	if strings.ContainsAny(trimmed, "\"<>()[\\]") {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email must be a plain address without quotes, comments or angle brackets")
	}

	lower := strings.ToLower(addr.Address)
	// 同形异义防线：大小写归一后、落库前拦一手混排脚本，
	// 西里尔 "а" 冒充拉丁 "a" 的仿冒地址到不了 unique 索引那一步
	if mixedConfusableScript(lower) {
		return "", validationErr.NewValidationError("EMAIL_INVALID", "Email must not mix Latin with Cyrillic or Greek characters")
	}

	return lower, nil
}

// mixedConfusableScript 报告地址是否把拉丁字母与西里尔/希腊字母混排。
//
// 同形异义仿冒的主载体是"用西里尔/希腊字符冒充拉丁字符"（如
// "раypal.com" 里的 р/а 与拉丁 a/p 肉眼难辨），而合法的国际化邮箱
// 通常整体使用单一文字系统。因此只拦"拉丁 × (西里尔|希腊)"这一对高碰撞组合；
// 其他文字与拉丁混排（如"张伟doc@x.com"）碰撞面小、误伤成本高，不予拒绝。
// 在 NFKC 归一与小写化之后调用，判定对大小写/全半角变体稳定。
func mixedConfusableScript(s string) bool {
	var hasLatin, hasCyrillic, hasGreek bool
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Latin, r):
			hasLatin = true
		case unicode.Is(unicode.Cyrillic, r):
			hasCyrillic = true
		case unicode.Is(unicode.Greek, r):
			hasGreek = true
		}
		if hasLatin && (hasCyrillic || hasGreek) {
			return true
		}
	}

	return false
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
