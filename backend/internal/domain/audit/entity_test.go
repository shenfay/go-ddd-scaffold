package audit

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// TestStatusValid 状态只认两个枚举值。
func TestStatusValid(t *testing.T) {
	assert.True(t, StatusSuccess.Valid())
	assert.True(t, StatusFailed.Valid())
	assert.False(t, Status("").Valid(), "空状态由查询侧当作\"不过滤\"处理，不属于合法取值")
	assert.False(t, Status("MAYBE").Valid())
}

// TestConstructors 构造器是创建入口：ID、时间戳、Metadata 一次到位，
// 调用方拿到的记录不可能缺主键或缺发生时间。
func TestConstructors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		log        *AuditLog
		wantStatus Status
	}{
		{"NewSuccess", NewSuccess("u1", "a@b.com", "USER.LOGIN"), StatusSuccess},
		{"NewFailed", NewFailed("u1", "a@b.com", "USER.LOGIN"), StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NotEmpty(t, tc.log.ID)
			assert.Equal(t, tc.wantStatus, tc.log.Status)
			assert.WithinDuration(t, utils.Now(), tc.log.CreatedAt, time.Minute)
			require.NotNil(t, tc.log.Metadata)
			// 元数据必须可直接写入：若构造出 nil map，富化时会 panic
			assert.NotPanics(t, func() { tc.log.WithMetadata("reason", "bad_password") })
		})
	}
}

// TestActionIsTrimmed 动作名两侧空白会造出两条语义相同、字面不同的记录，
// 使按 action 建索引的查询漏掉其中一条。
func TestActionIsTrimmed(t *testing.T) {
	assert.Equal(t, "USER.LOGIN", NewSuccess("u1", "", "  USER.LOGIN  ").Action)
}

// TestFromRequest 请求上下文一次写齐列，UA 解析由领域侧统一完成。
func TestFromRequest(t *testing.T) {
	iphoneUA := "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148"
	l := NewSuccess("u1", "a@b.com", "USER.LOGIN").FromRequest(" 203.0.113.9 ", iphoneUA)

	assert.Equal(t, "203.0.113.9", l.IP, "IP 两侧空白会让同一来源被统计成两个值")
	assert.Equal(t, iphoneUA, l.UserAgent)
	assert.Equal(t, "mobile", l.Device)
	assert.NotEmpty(t, l.Browser)
	assert.NotEmpty(t, l.OS)
	assert.NotContains(t, l.Metadata, "ip", "请求维度由独立列承载，不再重复写进 metadata")

	// 登录失败等事件拿不到 UA：此时列应留空，而不是被填成 Unknown
	bare := NewFailed("u1", "a@b.com", "USER.LOGIN.FAILED").FromRequest("198.51.100.7", "")
	assert.Equal(t, "198.51.100.7", bare.IP)
	assert.Empty(t, bare.Device)
	assert.Empty(t, bare.Browser)
	assert.Empty(t, bare.OS)
}

// TestFromRequestTruncatesLongUserAgent 超长 UA 必须截断到列宽内，而不是让 INSERT 报错。
//
// UA 完全由客户端控制：audit_logs.user_agent 是 varchar(500)，超长值会让写入报
// 22001，worker 的 fanOut 遇错短路，于是这一次请求的审计与活动记录同时消失——
// 攻击者只要故意发长 UA 就能挑选“不被记录”的请求。
func TestFromRequestTruncatesLongUserAgent(t *testing.T) {
	long := strings.Repeat("a", MaxUserAgentLength+800)

	l := NewFailed("u1", "a@b.com", "AUTH.LOGIN.FAILED").FromRequest("203.0.113.9", long)
	assert.Len(t, l.UserAgent, MaxUserAgentLength, "落库长度必须不超过列宽")
	assert.True(t, utf8.ValidString(l.UserAgent), "截断结果必须是合法 UTF-8")
}

// TestFromRequestTruncatesOnRuneBoundary 截断必须退回完整字符边界。
//
// 直接 s[:500] 可能切在三字节汉字中间，留下一个非法 UTF-8 尾字节；
// PG 对非法字节序列报 22021，等于把“超长”换成另一个写入失败。
func TestFromRequestTruncatesOnRuneBoundary(t *testing.T) {
	// 前缀凑到 499 字节，再叠一个三字节字符：唯一合法边界是 499 或 502
	prefix := strings.Repeat("x", MaxUserAgentLength-1)
	long := prefix + "中文测试" + strings.Repeat("y", 100)

	l := NewFailed("u1", "a@b.com", "AUTH.LOGIN.FAILED").FromRequest("203.0.113.9", long)
	assert.Equal(t, prefix, l.UserAgent, "不得留下半个字符")
	assert.True(t, utf8.ValidString(l.UserAgent))
	assert.LessOrEqual(t, len(l.UserAgent), MaxUserAgentLength)
}

// TestFromRequestParsesBeforeTruncation 解析用截断前的原始串。
//
// 识别特征常堆在 UA 尾部（机型号、like Gecko），先截再解析会把能认出来的设备
// 误判成 Unknown；而审计真正需要的是“认得准”而非“存得全”。
func TestFromRequestParsesBeforeTruncation(t *testing.T) {
	iphoneUA := "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148"
	padded := iphoneUA + strings.Repeat("0", MaxUserAgentLength)

	l := NewSuccess("u1", "a@b.com", "AUTH.LOGIN").FromRequest("203.0.113.9", padded)
	assert.Equal(t, "mobile", l.Device, "尾部填充不得抹掉设备识别")
	assert.NotEmpty(t, l.Browser)
	assert.NotEmpty(t, l.OS)
	assert.Len(t, l.UserAgent, MaxUserAgentLength)
}

// TestFromRequestEmptyUserAgent 空 UA 直接短路：相关列留空。
func TestFromRequestEmptyUserAgent(t *testing.T) {
	l := NewFailed("u1", "a@b.com", "AUTH.LOGIN.FAILED").FromRequest("198.51.100.7", "")
	assert.Empty(t, l.UserAgent)
	assert.Empty(t, l.Device)
	assert.Empty(t, l.Browser)
	assert.Empty(t, l.OS)
}

// TestWithMetadataGuards 空 key 被忽略；nil map 惰性初始化。
func TestWithMetadataGuards(t *testing.T) {
	l := NewSuccess("u1", "a@b.com", "USER.LOGIN")
	l.WithMetadata("  ", "value")
	assert.Empty(t, l.Metadata, "空 key 不应产出一条无名的元数据项")

	l.Metadata = nil
	require.NotPanics(t, func() { l.WithMetadata("reason", "account_locked") })
	assert.Equal(t, "account_locked", l.Metadata["reason"])
}

// TestMetadataSafeSet 写入约束的直接测试：SafeSet 是这套约束唯一的把守处，
// 返回值与"不二次序列化"两点若只经 WithMetadata 间接覆盖，将来被绕过时无人报错。
func TestMetadataSafeSet(t *testing.T) {
	var m Metadata
	assert.False(t, m.SafeSet("", "v"), "空白 key 应报告未写入")
	assert.Nil(t, m, "被拒绝的 key 不应顺手分配 map")

	assert.True(t, m.SafeSet("failed_attempts", 5))
	require.NotNil(t, m)
	assert.Equal(t, 5, m["failed_attempts"], "值应原样保存，而非序列化成字符串后落库")

	ids := []string{"sid-1", "sid-2"}
	assert.True(t, m.SafeSet("revoked_session_ids", ids))
	assert.Equal(t, ids, m["revoked_session_ids"])

	assert.True(t, m.SafeSet("failed_attempts", 6), "同名键允许覆盖为更新后的计数")
	assert.Equal(t, 6, m["failed_attempts"])
}

// TestOccurredAt 异步写入必须显式带上事件发生时间，否则重试会让安全轨迹的时间轴漂移。
func TestOccurredAt(t *testing.T) {
	occurred := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	l := NewSuccess("u1", "a@b.com", "USER.LOGIN").OccurredAt(occurred)
	assert.True(t, l.CreatedAt.Equal(occurred))

	// 零值不覆盖：调用方传错参数时宁可保留构造时刻，也不写出 0001-01-01 的审计记录
	fresh := NewSuccess("u1", "a@b.com", "USER.LOGIN").OccurredAt(time.Time{})
	assert.WithinDuration(t, utils.Now(), fresh.CreatedAt, time.Minute)
}

// TestHasFailed 状态判定收敛到一处，供统计与告警复用
func TestHasFailed(t *testing.T) {
	assert.True(t, NewFailed("u1", "", "USER.LOGIN").HasFailed())
	assert.False(t, NewSuccess("u1", "", "USER.LOGIN").HasFailed())
}
