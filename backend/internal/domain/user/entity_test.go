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

// TestIncrementFailedAttemptsAfterExpiredLockRestarts 临时锁定期满后再输错，必须重新起算。
//
// 不自愈的话 FailedAttempts 会永远停在阈值上，期满后再错一次就又被锁完整周期，
// "期满自动放行"形同虚设；而这条语义在仓储 RecordLoginFailure 的 SQL CASE 里另有一份，
// 两处必须同步。
func TestIncrementFailedAttemptsAfterExpiredLockRestarts(t *testing.T) {
	u := &User{UpdatedAt: utils.Now()}
	for i := 0; i < DefaultMaxFailedAttempts; i++ {
		u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	}
	require.True(t, u.IsLocked())
	require.Equal(t, DefaultMaxFailedAttempts, u.FailedAttempts)

	// 锁定期已过：上一轮作废
	u.LockedUntil = ptr(utils.Now().Add(-time.Minute))
	assert.False(t, u.IsLocked())

	u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	assert.Equal(t, 1, u.FailedAttempts, "期满后应视为新一轮首次失败，而不是停在阈值")
	assert.False(t, u.IsLocked(), "新一轮首次失败不得直接上锁")

	// 新的锁定时长从本次失败重新计时，而非沿用上一轮的到期时间
	for i := 1; i < DefaultMaxFailedAttempts; i++ {
		u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	}
	require.True(t, u.IsLocked())
	assert.WithinDuration(t, utils.Now().Add(time.Hour), *u.LockedUntil, time.Minute)
}

// TestIncrementFailedAttemptsDoesNotExtendActiveLock 有效锁定期内持续爆破不得把锁定推后。
//
// 否则一个持有有效会话指纹的攻击者能把账号锁成事实上的永久拒绝服务。
func TestIncrementFailedAttemptsDoesNotExtendActiveLock(t *testing.T) {
	u := &User{UpdatedAt: utils.Now()}
	for i := 0; i < DefaultMaxFailedAttempts; i++ {
		u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	}
	require.True(t, u.IsLocked())
	firstExpiry := *u.LockedUntil

	u.IncrementFailedAttempts(DefaultMaxFailedAttempts, time.Hour)
	assert.Equal(t, firstExpiry, *u.LockedUntil, "锁定期内只累计数，不延长到期时间")
}

// TestVerifyPassword 空哈希与空口令都必须返回 false。
//
// 存储缺陷（哈希列为空）若被当成"匹配成功"，就是一个免口令后门；
// 而 bcrypt 对空哈希只会报错，靠它兜底不如在领域层把结论写死。
func TestVerifyPassword(t *testing.T) {
	hashed, err := HashPassword("Password123!")
	require.NoError(t, err)

	assert.True(t, (&User{Password: hashed}).VerifyPassword("Password123!"))
	assert.False(t, (&User{Password: hashed}).VerifyPassword("WrongPassword!"))
	assert.False(t, (&User{Password: hashed}).VerifyPassword(""), "空口令不得对上任何哈希")
	assert.False(t, (&User{Password: ""}).VerifyPassword(""), "哈希列为空时一律鉴伪")
	assert.False(t, (&User{Password: ""}).VerifyPassword("Password123!"))
	assert.False(t, (&User{Password: "not-a-bcrypt-hash"}).VerifyPassword("Password123!"))
}

func ptr[T any](v T) *T { return &v }
