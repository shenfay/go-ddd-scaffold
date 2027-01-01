package audit

import (
	"testing"
	"time"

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
