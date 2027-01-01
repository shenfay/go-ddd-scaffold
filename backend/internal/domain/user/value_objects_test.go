package user

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValidateEmail 邮箱规范化规则：去首尾空格、整体小写。
//
// 整体小写是对 RFC 5321 的有意偏离：规范只把域名定为大小写无关，本地部分
// 严格来说可以区分。但主流邮件服务商都把完整地址当作不区分大小写，严格区分
// 会让 "Alice@x.com" 与 "alice@x.com" 落到两条记录上——同一个 mailbox 占两个
// 账号，提权、试用额度、封禁与审计主体全部对不上。详见 ValidateEmail 注释。
func TestValidateEmail(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"原样通过", "alice@example.com", "alice@example.com"},
		{"去空格 + 域名小写", "  bob@Example.COM  ", "bob@example.com"},
		{"本地部分也小写", "Alice@Example.com", "alice@example.com"},
		{"全大写", "ROOT@EXAMPLE.COM", "root@example.com"},
		{"子域名", "a@b.c.d.example.co.uk", "a@b.c.d.example.co.uk"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateEmail(tc.input)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestValidateEmailCollapsesCaseVariants 大小写变体必须归一到同一个值。
//
// 这条单独锁定“唯一索引能真正拦住重复注册”：上一用例只断言单个输入的返回值，
// 拼不出两个不同输入落到同一结果这个安全属性；一旦有人把 ToLower 改回
// 只小写域名，账号混淆面就会重新打开而无人报错。
func TestValidateEmailCollapsesCaseVariants(t *testing.T) {
	variants := []string{"Alice@Example.com", "alice@example.com", "ALICE@EXAMPLE.COM", " alice@Example.COM "}

	for _, v := range variants {
		got, err := ValidateEmail(v)
		require.NoError(t, err)
		assert.Equal(t, "alice@example.com", got, "大小写变体 %q 未归一", v)
	}
}

func TestValidateEmailRejects(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"空值", ""},
		{"仅空格", "   "},
		{"缺少 @", "alice.example.com"},
		{"缺少域名", "alice@"},
		{"多个 @", "alice@bar@example.com"},
		{"超长", strings.Repeat("a", 250) + "@example.com"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateEmail(tc.input)
			assert.Error(t, err)
		})
	}
}

// TestValidatePasswordBoundaries 长度边界按 bcrypt 的物理限制收口：
// 超过 72 字节的口令会被静默截断，只在前 72 字节内不同就都能登录，
// 因此必须在入口拒绝，而不是“哈希成功即可”。
func TestValidatePasswordBoundaries(t *testing.T) {
	assert.Error(t, ValidatePassword(strings.Repeat("a", MinPasswordLength-1)))
	assert.NoError(t, ValidatePassword(strings.Repeat("a", MinPasswordLength)))
	assert.NoError(t, ValidatePassword(strings.Repeat("a", MaxPasswordLength)))
	assert.Error(t, ValidatePassword(strings.Repeat("a", MaxPasswordLength+1)))
}

func TestHashPasswordRejectsInvalidInput(t *testing.T) {
	hashed, err := HashPassword("short")
	assert.Error(t, err)
	assert.Empty(t, hashed)

	hashed, err = HashPassword("Password123!")
	require.NoError(t, err)
	assert.NotEmpty(t, hashed)
	assert.NotEqual(t, "Password123!", hashed)
}

// TestNewUserNormalizesEmail 实体创建即完成规范化，接入层校验只是第一道闸
func TestNewUserNormalizesEmail(t *testing.T) {
	u, err := NewUser("  Alice@Example.COM ", "Password123!")
	require.NoError(t, err)

	assert.Equal(t, "alice@example.com", u.Email)
	assert.False(t, u.EmailVerified)
	assert.False(t, u.IsLocked())
	assert.NotEqual(t, "Password123!", u.Password)
}

// TestUpdateEmailRequiresReverification 换邮箱后原验证结果不再成立
func TestUpdateEmailRequiresReverification(t *testing.T) {
	u, err := NewUser("carol@example.com", "Password123!")
	require.NoError(t, err)
	u.VerifyEmail()
	require.True(t, u.EmailVerified)

	require.NoError(t, u.UpdateEmail("dave@example.com"))
	assert.Equal(t, "dave@example.com", u.Email)
	assert.False(t, u.EmailVerified)

	original := u.Email
	assert.Error(t, u.UpdateEmail("not-an-email"))
	assert.Equal(t, original, u.Email, "校验失败不得留下半截更新")
}
