package user

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// TestIncrementFailedAttemptsGuardsInvalidThreshold 阈值非法时必须回退到领域默认值。
//
// 若直接比较 "FailedAttempts >= 0"，一次配置笔误就会让账户在首次失败时被锁定，
// 把口令输错一次的正常用户挡在门外（拒绝服务）。
func TestIncrementFailedAttemptsGuardsInvalidThreshold(t *testing.T) {
	for _, maxAttempts := range []int{0, -1} {
		u := &User{UpdatedAt: utils.Now()}

		for i := 0; i < DefaultMaxFailedAttempts-1; i++ {
			u.IncrementFailedAttempts(maxAttempts, time.Minute)
			assert.False(t, u.IsLocked(), "第 %d 次失败不应锁定", i+1)
		}

		u.IncrementFailedAttempts(maxAttempts, time.Minute)
		assert.True(t, u.IsLocked(), "达到默认阈值 %d 后才应锁定", DefaultMaxFailedAttempts)
	}
}

// TestIncrementFailedAttemptsLockDuration 未给锁定时长时按默认时长临时锁定
func TestIncrementFailedAttemptsLockDuration(t *testing.T) {
	u := &User{UpdatedAt: utils.Now()}
	for i := 0; i < DefaultMaxFailedAttempts; i++ {
		u.IncrementFailedAttempts(DefaultMaxFailedAttempts, 0)
	}

	require.True(t, u.IsLocked())
	expiresAt := u.LockExpiresAt()
	require.NotNil(t, expiresAt)
	assert.WithinDuration(t, utils.Now().Add(DefaultLockoutDuration), *expiresAt, time.Minute)

	// 期满自动放行：临时锁定不是管理员开关，不能永久挡住正常用户
	u.LockedUntil = ptr(utils.Now().Add(-time.Second))
	assert.False(t, u.IsLocked())
	assert.Nil(t, u.LockExpiresAt())
}

// TestResetFailedAttemptsClearsLock 登录成功与改密码都必须清掉失败计数与临时锁定
func TestResetFailedAttemptsClearsLock(t *testing.T) {
	u := &User{UpdatedAt: utils.Now()}
	for i := 0; i < DefaultMaxFailedAttempts; i++ {
		u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	}
	require.True(t, u.IsLocked())

	u.ResetFailedAttempts()
	assert.Zero(t, u.FailedAttempts)
	assert.Nil(t, u.LockedUntil)
	assert.False(t, u.IsLocked())

	require.NoError(t, u.ChangePassword("Password123!"))
	assert.Zero(t, u.FailedAttempts)
	assert.False(t, u.IsLocked())
}

// TestUnlockClearsForcedLock 管理员强制锁定只能靠 Unlock 解除，不会随时间自动放行
func TestUnlockClearsForcedLock(t *testing.T) {
	u := &User{Locked: true, FailedAttempts: 3, UpdatedAt: utils.Now()}
	assert.True(t, u.IsLocked())

	u.Unlock()
	assert.False(t, u.Locked)
	assert.False(t, u.IsLocked())
	assert.Zero(t, u.FailedAttempts)
}

func ptr[T any](v T) *T { return &v }
