package user

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRoleValid 角色只认两个枚举值。
func TestRoleValid(t *testing.T) {
	assert.True(t, RoleUser.Valid())
	assert.True(t, RoleAdmin.Valid())
	assert.False(t, Role("").Valid(), "空角色不是合法取值，不能悄悄当成普通用户")
	assert.False(t, Role("ADMIN").Valid(), "取值域大小写敏感，混写会让 CHECK 约束与判定分叉")
	assert.False(t, Role("superuser").Valid())
}

// TestRoleIsAdminDefaultsToDeny 判定必须默认拒绝。
//
// 空角色出现在未执行迁移的旧行、反序列化缺字段等场景；若把它当成管理员，
// 一次字段丢失就等于批量提权。
func TestRoleIsAdminDefaultsToDeny(t *testing.T) {
	assert.True(t, RoleAdmin.IsAdmin())
	assert.False(t, RoleUser.IsAdmin())
	assert.False(t, Role("").IsAdmin())
	assert.False(t, Role("administrator").IsAdmin())
}

// TestParseRole 解析容忍大小写与空白，拒绝未知取值。
func TestParseRole(t *testing.T) {
	for _, raw := range []string{"admin", "ADMIN", "  Admin  "} {
		role, err := ParseRole(raw)
		require.NoError(t, err, "输入 %q", raw)
		assert.Equal(t, RoleAdmin, role)
	}

	for _, raw := range []string{"user", "User", " user "} {
		role, err := ParseRole(raw)
		require.NoError(t, err, "输入 %q", raw)
		assert.Equal(t, RoleUser, role)
	}

	// 空串必须报错而不是回落默认值：那会让 role= 这类残缺参数变成静默的"普通用户"
	for _, raw := range []string{"", "   ", "admib", "user admin"} {
		_, err := ParseRole(raw)
		assert.Error(t, err, "输入 %q 应被拒绝", raw)
	}
}

// TestNewUserDefaultsToLeastPrivilege 新建用户只能拿到最小权限角色。
func TestNewUserDefaultsToLeastPrivilege(t *testing.T) {
	u, err := NewUser("a@b.com", "Password123!")
	require.NoError(t, err)
	assert.Equal(t, RoleUser, u.Role)
	assert.False(t, u.Role.IsAdmin())
	assert.Equal(t, RoleUser, DefaultRole())
}

// TestGrantRole 变更返回 changed，同值变更不刷新 UpdatedAt。
func TestGrantRole(t *testing.T) {
	u, err := NewUser("a@b.com", "Password123!")
	require.NoError(t, err)

	changed, err := u.GrantRole(RoleAdmin)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, RoleAdmin, u.Role)

	// 幂等重试不该产出一条新的角色变更审计
	before := u.UpdatedAt
	changed, err = u.GrantRole(RoleAdmin)
	require.NoError(t, err)
	assert.False(t, changed, "同值变更应报告未改变")
	assert.Equal(t, before, u.UpdatedAt, "无实质变更时不应推进更新时间")

	_, err = u.GrantRole(Role(""))
	assert.Error(t, err, "非法角色必须拒绝")
	assert.Equal(t, RoleAdmin, u.Role, "失败的变更不应留下半成品状态")
}

// TestUserRoleChangedEvent 事件载荷必须带齐"谁把谁改成了什么"。
func TestUserRoleChangedEvent(t *testing.T) {
	evt := NewUserRoleChangedEvent("u2", "ops@example.com", "u1", RoleUser, RoleAdmin)

	assert.Equal(t, "user.role_changed", evt.EventName())
	assert.Equal(t, "u1", evt.ActorID, "缺了操作者就无法回溯提权来源")
	assert.Equal(t, "u2", evt.UserID)
	assert.Equal(t, "user", evt.From)
	assert.Equal(t, "admin", evt.To)
	assert.False(t, evt.OccurredAt().IsZero())
}
