package user

import (
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 账户锁定策略的领域默认值：聚合自身必须在没有外部配置时也能守住安全底线，
// 因此这里导出为单一来源，应用层兜底与配置层 setDefaults 都引用它，
// 避免“配置写 5 次、实体兜底 15 分钟、应用层另一套”这类三处各说各话。
const (
	// DefaultMaxFailedAttempts 触发临时锁定的默认连续失败次数
	DefaultMaxFailedAttempts = 5
	// DefaultLockoutDuration 默认锁定时长；取 15 分钟是为了压过常见的口令枚举脚本
	// 的重试节奏，同时不至于把误操作的用户永久挡在门外
	DefaultLockoutDuration = 15 * time.Minute
)

// User 用户聚合根
// 封装用户身份、凭据和生命周期状态
type User struct {
	ID             string     `json:"id"`                      // 用户唯一标识
	Email          string     `json:"email"`                   // 用户邮箱
	Password       string     `json:"-"`                       // 密码哈希（不序列化）
	EmailVerified  bool       `json:"email_verified"`          // 邮箱验证状态
	Locked         bool       `json:"locked"`                  // 管理员强制锁定（不会自动解除）
	LockedUntil    *time.Time `json:"locked_until,omitempty"`  // 失败次数过多导致的临时锁定截止时间
	FailedAttempts int        `json:"failed_attempts"`         // 连续登录失败次数
	LastLoginAt    *time.Time `json:"last_login_at,omitempty"` // 最后登录时间
	Role           Role       `json:"role"`                    // 授权角色，新建用户恒为 RoleUser
	CreatedAt      time.Time  `json:"created_at"`              // 创建时间
	UpdatedAt      time.Time  `json:"updated_at"`              // 更新时间
}

// NewUser 创建新用户
// 邮箱格式无效或密码不符合要求时返回错误
func NewUser(email, password string) (*User, error) {
	normalizedEmail, err := ValidateEmail(email)
	if err != nil {
		return nil, err
	}

	hashedPassword, err := HashPassword(password)
	if err != nil {
		return nil, err
	}

	now := utils.Now()
	return &User{
		ID:             utils.GenerateID(),
		Email:          normalizedEmail,
		Password:       hashedPassword,
		EmailVerified:  false,
		Locked:         false,
		FailedAttempts: 0,
		Role:           RoleUser,
		CreatedAt:      now,
		UpdatedAt:      now,
	}, nil
}

// DefaultRole 未携带 role 列的历史行应取的角色。
//
// 仓储从数据库重建聚合时需要一个回退值，导出到领域层是为了让
// "默认最小权限" 这条规则只有一个定义处，不会在 infra 与测试里各写一份字面量。
func DefaultRole() Role { return RoleUser }

// VerifyPassword 验证密码是否匹配。
//
// 空哈希直接返回 false：bcrypt.CompareHashAndPassword 对空 hash 会报
// hash 格式错误，因此结果本来也是 false，但这里显式拦一道，
// 免得将来换了校验实现后"无口令的行"被当成匹配成功（绕过认证）。
func (u *User) VerifyPassword(password string) bool {
	if u.Password == "" {
		return false
	}

	err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(password))
	return err == nil
}

// IsLocked 检查账户当前是否被锁定。
//
// 临时锁定以 locked_until 表达，到期后自动可登录；
// Locked 仅用于管理员强制锁定，必须显式解锁。
func (u *User) IsLocked() bool {
	if u.Locked {
		return true
	}
	return u.LockedUntil != nil && utils.Now().Before(*u.LockedUntil)
}

// LockExpiresAt 返回当前临时锁定的截止时间，未处于临时锁定时返回 nil
func (u *User) LockExpiresAt() *time.Time {
	if u.LockedUntil != nil && utils.Now().Before(*u.LockedUntil) {
		return u.LockedUntil
	}
	return nil
}

// IncrementFailedAttempts 增加失败尝试次数；
// 达到 maxAttempts 时锁定账户 lockoutDuration，锁定期满后自动失效。
//
// 非法阈值（maxAttempts<=0）回退到领域默认值：否则 "FailedAttempts >= 0" 恒成立，
// 一次笔误就会让账户在首次失败时即被锁定（拒绝服务）。
//
// 两条与仓储侧必须同语义的规则（另一处是 UserRepository.RecordLoginFailure 的 SQL CASE，
// 改动必须同步，否则内存判定与落库判定会各说各话）：
//   - 上一轮临时锁定已到期：视为新一轮，先清零计数并解除锁定再计入本次失败。
//     不自愈的后果是 FailedAttempts 永远停在阈值上，期满后再输错一次就又被锁完整周期，
//     "期满自动放行"形同虚设；
//   - 仍处于有效锁定期：只累计数、不延长 locked_until，避免持续爆破把锁定推成事实上的永久拒绝服务。
func (u *User) IncrementFailedAttempts(maxAttempts int, lockoutDuration time.Duration) {
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxFailedAttempts
	}

	now := utils.Now()
	if u.LockedUntil != nil && !now.Before(*u.LockedUntil) {
		// 锁定已到期（含刚好到点）：上一轮作废，从本次重新起算
		u.LockedUntil = nil
		u.FailedAttempts = 0
	}

	u.FailedAttempts++
	u.UpdatedAt = now

	// LockedUntil 为空即当前不在有效锁定期（过期的那一种已在上面被清空），
	// 只有这种情况才有权上锁；已达阈值但仍在锁定期内时保持原到期时间不变
	if u.FailedAttempts >= maxAttempts && u.LockedUntil == nil {
		if lockoutDuration <= 0 {
			lockoutDuration = DefaultLockoutDuration
		}
		until := u.UpdatedAt.Add(lockoutDuration)
		u.LockedUntil = &until
	}
}

// ResetFailedAttempts 登录成功后重置失败计数与临时锁定
func (u *User) ResetFailedAttempts() {
	u.FailedAttempts = 0
	u.LockedUntil = nil
	u.UpdatedAt = utils.Now()
}

// Unlock 解除锁定（含管理员强制锁定），供后台运维或解锁流程调用
func (u *User) Unlock() {
	u.Locked = false
	u.LockedUntil = nil
	u.FailedAttempts = 0
	u.UpdatedAt = utils.Now()
}

// UpdateLastLogin 更新最后登录时间
func (u *User) UpdateLastLogin() {
	now := utils.Now()
	u.LastLoginAt = &now
	u.UpdatedAt = now
}

// VerifyEmail 验证邮箱
func (u *User) VerifyEmail() {
	u.EmailVerified = true
	u.UpdatedAt = utils.Now()
}

// ChangePassword 修改密码
func (u *User) ChangePassword(newPassword string) error {
	hashedPassword, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	u.Password = hashedPassword
	// 改密码视为一次凭证刷新，顺带解除失败计数与临时锁定
	u.ResetFailedAttempts()
	return nil
}

// UpdateEmail 更新邮箱；非法邮箱返回错误
func (u *User) UpdateEmail(newEmail string) error {
	normalized, err := ValidateEmail(newEmail)
	if err != nil {
		return err
	}

	u.Email = normalized
	// 换邮箱后原验证结果不再成立，需要重新走验证流程
	u.EmailVerified = false
	u.UpdatedAt = utils.Now()
	return nil
}

// GrantRole 变更授权角色。
//
// 返回 changed 而不是只返回 error，是为了让应用层能区分"真的改了"与"改成同一个值"：
// 同值变更若也发事件，审计表会被幂等重试灌满假的角色变更，
// 而"谁在什么时候把谁提成了管理员"这条轨迹只在真变更时才有取证价值。
// 非法角色直接拒绝，不留"未知角色按普通用户处理"的降级路径。
func (u *User) GrantRole(role Role) (changed bool, err error) {
	if !role.Valid() {
		return false, InvalidRoleError()
	}

	if u.Role == role {
		return false, nil
	}

	u.Role = role
	u.UpdatedAt = utils.Now()

	return true, nil
}
