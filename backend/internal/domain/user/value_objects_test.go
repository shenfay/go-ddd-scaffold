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
		// 以下四种都是 mail.ParseAddress 能“解析成功”但不是裸 addr-spec 的形态：
		// 它们会让同一个人过一次归一与不过归一得到两个不同的值，账号归属随调用路径漂移
		{"带显示名", "Foo Bar <foo@bar.com>"},
		{"尖括号包地址", "<foo@bar.com>"},
		{"引号本地部分", "\"foo bar\"@example.com"},
		{"尾部注释", "foo@bar.com (ICL comment)"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateEmail(tc.input)
			assert.Error(t, err)
		})
	}
}

// TestValidateEmailIsIdempotent 归一必须可反复执行：ValidateEmail(n) == n。
//
// 不幂等时，“注册写入”与“登录查库”两条路径会各自归一出不一致的值，
// 唯一索引拦不住同一个 mailbox 开两个账号，而审计主体与封禁全会对不上。
func TestValidateEmailIsIdempotent(t *testing.T) {
	inputs := []string{
		"alice@example.com",
		"  Alice@Example.COM ",
		"ROOT@EXAMPLE.COM",
		"a+b@sub.example.co.uk",
		"_first@192.0.2.1",
	}

	for _, in := range inputs {
		once, err := ValidateEmail(in)
		require.NoError(t, err, "基线输入应合法: %q", in)

		twice, err := ValidateEmail(once)
		require.NoError(t, err, "归一结果必须能再过一次校验: %q", once)
		assert.Equal(t, once, twice, "归一 %q 不幂等", in)
	}
}

// TestValidateEmailRejectsOpaqueForms 被拒的复合形态不得“退化成可用地址”。
//
// 如果带显示名的输入被默默裁剪成 addr-spec，调用方拿不到任何失败信号，
// 一个粘贴成 "张三 <z@example.com>" 的注册就会凭空造出一个与输入不同的账号。
func TestValidateEmailRejectsOpaqueForms(t *testing.T) {
	for _, in := range []string{
		"Foo Bar <foo@bar.com>",
		"<foo@bar.com>",
		"\"foo bar\"@example.com",
		"foo@bar.com (comment)",
		"foo (comment)@bar.com",
	} {
		got, err := ValidateEmail(in)
		assert.Error(t, err, "复合形态 %q 应被拒绝", in)
		assert.Empty(t, got, "拒绝时必须交回空值，不能静默递一个“裁好的”地址")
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

// TestValidateEmailNFKC 全角/兼容字符经 NFKC 归一后必须与 ASCII 写法收敛为
// 同一身份：不归一时两者会在 unique 索引里占两个账号（同一 mailbox 双身份，
// 封禁、审计主体全部对不上）。
func TestValidateEmailNFKC(t *testing.T) {
	full, err := ValidateEmail("ｆｏｏ＠ｅｘａｍｐｌｅ．ｃｏｍ")
	require.NoError(t, err)
	assert.Equal(t, "foo@example.com", full)

	// 归一结果再过一次校验必须原样保持
	again, err := ValidateEmail(full)
	require.NoError(t, err)
	assert.Equal(t, full, again, "NFKC 归一 %q 不幂等", full)
}

// TestValidateEmailRejectsConfusables 同形异义仿冒：拉丁与西里尔/希腊混排的
// 地址肉眼几乎无法分辨，必须拦在落库之前；整体单一非拉丁文字系统则放行，
// 保证合法的国际化邮箱不被误伤。
func TestValidateEmailRejectsConfusables(t *testing.T) {
	rejected := []string{
		"mike@раypal.com",    // 西里尔 р/а + 拉丁 ypal
		"mike@pаypal.com",    // 单个西里尔 а 混进拉丁域名
		"shop@micrοsoft.com", // 希腊 ο 冒充拉丁 o
		"mіke@example.com",   // 西里尔 і 混在拉丁本地部分
	}
	for _, in := range rejected {
		got, err := ValidateEmail(in)
		assert.Error(t, err, "混排仿冒地址应被拒绝: %q -> %q", in, got)
		assert.Empty(t, got, "拒绝时不得返回半成品地址: %q", in)
	}

	// 纯单一文字系统的地址必须放行
	for _, in := range []string{
		"ипатий@пример.рф",
		"δοκιμη@ελληνικα.με",
	} {
		_, err := ValidateEmail(in)
		assert.NoError(t, err, "单一文字系统的合法地址不应被误伤: %q", in)
	}
}
