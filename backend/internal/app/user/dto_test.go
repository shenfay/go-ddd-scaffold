package user

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 视图映射的测试只盯一件事：对外口径与领域判定不能分叉。
//
// 这类代码没有分支、一眼看着不会错，恰恰是最容易长期带着错误口径上线的——
// 而它一旦错了，客户端拿到的就是一个"显示正常但登不进去"的账号。

// TestToUserDTOReportsTemporaryLock 临时锁定必须在自持视图里也显示为已锁定。
//
// 连续失败达阈只写 locked_until，不碰 locked 列。映射时直读 locked 的话，
// 管理员视图说"已锁定"、本人视图说"未锁定"，同一个字段两套口径。
func TestToUserDTOReportsTemporaryLock(t *testing.T) {
	until := utils.Now().Add(10 * time.Minute)
	u := newUser("u-1", "u@example.com", user.RoleUser)
	u.LockedUntil = &until

	assert.False(t, u.Locked, "前置条件：临时锁定不该置 locked 列")
	assert.True(t, u.IsLocked())
	assert.True(t, toUserDTO(u).Locked, "自持视图要报的是当下能不能登录")
	assert.True(t, ToAdminUserSummary(u).Locked)
}

// TestToUserDTOExpiredLockIsNotLocked 锁定期满后自动失效，视图不得继续显示锁定。
//
// 否则用户会一直以为自己被锁着，而实际早已能登录——排查方向被一个过期时间戳带偏。
func TestToUserDTOExpiredLockIsNotLocked(t *testing.T) {
	expired := utils.Now().Add(-time.Minute)
	u := newUser("u-1", "u@example.com", user.RoleUser)
	u.LockedUntil = &expired

	require.NotNil(t, u.LockedUntil)
	assert.False(t, u.IsLocked())
	assert.False(t, toUserDTO(u).Locked)
	assert.False(t, ToAdminUserSummary(u).Locked)
}

// TestToUserDTOPermanentLock 手动封禁走 locked 列（领域层只有 Unlock，没有 Lock），
// 同样要透出到两个视图。
func TestToUserDTOPermanentLock(t *testing.T) {
	u := newUser("u-1", "u@example.com", user.RoleUser)
	u.Locked = true

	assert.True(t, u.Locked)
	assert.True(t, toUserDTO(u).Locked)
	assert.True(t, ToAdminUserSummary(u).Locked)
}

// TestUserDTOTimeFieldsAreRFC3339 时间字段统一成 RFC3339 字符串。
//
// 同一个服务包里一半接口返 time.Time、一半返字符串，下游就得写两套解析，
// 还得在时区差异里排查；这里把口径钉成"字符串且可被 RFC3339 解析回来"。
func TestUserDTOTimeFieldsAreRFC3339(t *testing.T) {
	lastLogin := utils.Now().Add(-time.Hour)
	u := newUser("u-1", "u@example.com", user.RoleUser)
	u.LastLoginAt = &lastLogin

	dto := toUserDTO(u)

	assert.Equal(t, utils.FormatRFC3339(lastLogin), dto.LastLoginAt)
	assert.Equal(t, utils.FormatRFC3339(u.CreatedAt), dto.CreatedAt)
	assert.Equal(t, utils.FormatRFC3339(u.UpdatedAt), dto.UpdatedAt)

	// 真的是 RFC3339：能原样解析回来，而不是供人误读的本地化字符串
	parsed, err := time.Parse(time.RFC3339, dto.CreatedAt)
	require.NoError(t, err, "created_at 应为 RFC3339 字符串，实际：%q", dto.CreatedAt)
	assert.True(t, parsed.Equal(u.CreatedAt.UTC()), "往返后时刻必须一致")
}

// TestToUserDTOWithoutLastLogin 从未登录过时 last_login_at 直接缺席，
// 而不是回一个零值时间——下游无法区分"没登录过"与"时间戳丢了"。
func TestToUserDTOWithoutLastLogin(t *testing.T) {
	u := newUser("u-1", "u@example.com", user.RoleUser)
	u.LastLoginAt = nil

	assert.Empty(t, toUserDTO(u).LastLoginAt)
}

// TestToAdminUserSummariesSkipsNil 仓储在部分写入失败时确实可能返回带空洞的切片。
func TestToAdminUserSummariesSkipsNil(t *testing.T) {
	items := ToAdminUserSummaries([]*user.User{
		newUser("u-1", "u1@example.com", user.RoleUser),
		nil,
		newUser("u-2", "u2@example.com", user.RoleAdmin),
	})

	assert.Len(t, items, 2)
	assert.Equal(t, "u-1", items[0].ID)
	assert.Equal(t, "u-2", items[1].ID)

	assert.Nil(t, ToAdminUserSummary(nil))
}
