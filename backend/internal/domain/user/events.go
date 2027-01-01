package user

import (
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 事件构造器是领域事件的唯一创建入口：应用层一律调用 New*Event，
// 不要就地拼结构体字面量。两条路径并存时，新增字段极易只补一边，
// 静默产出字段不全的事件（载荷会落进 audit_logs/activity_logs）。
// 时间戳统一取 utils.Now() 而非 time.Now()，与实体保持一致以支持时钟注入。

// 编译期断言：所有领域事件实现 events.DomainEvent 接口
var (
	_ events.DomainEvent = (*UserRegistered)(nil)
	_ events.DomainEvent = (*UserLoggedIn)(nil)
	_ events.DomainEvent = (*LoginFailed)(nil)
	_ events.DomainEvent = (*AccountLocked)(nil)
	_ events.DomainEvent = (*UserLoggedOut)(nil)
	_ events.DomainEvent = (*TokenRefreshed)(nil)
	_ events.DomainEvent = (*DeviceSessionsEvicted)(nil)
	_ events.DomainEvent = (*UserProfileUpdated)(nil)
	_ events.DomainEvent = (*UserRoleChanged)(nil)
)

// 登录失败原因：只写入审计链路，不返回给客户端（避免账号存在性枚举）
const (
	// LoginFailedReasonInvalidCredentials 邮箱存在但密码错误
	LoginFailedReasonInvalidCredentials = "invalid_credentials"
	// LoginFailedReasonAccountLocked 锁定期间尝试登录
	LoginFailedReasonAccountLocked = "account_locked"
	// LoginFailedReasonInvalidEmail 邮箱格式非法（连规范化都过不了）。
	//
	// 它与 unknown_email 同为攻击面信号，但不进审计：那行的 email 字段本身
	// 就是未经校验的任意文本，拿它建记录等于把注入入口写进日志链路。
	// 定成常量是为了让登录失败的四种原因只有一个取值域，
	// 而不是三处引用常量、一处写字面量，下游监控分组迟早对不上。
	LoginFailedReasonInvalidEmail = "invalid_email"
	// LoginFailedReasonUnknownEmail 邮箱不存在。
	//
	// 对外响应仍与密码错误同文案同状态码（不泄露账号存在性），但审计侧必须区分：
	// 对不存在账号的定向爆破是攻击面探测的第一手证据，不记下来就只能事后猜。
	LoginFailedReasonUnknownEmail = "unknown_email"
)

// UserRegistered 用户注册领域事件
type UserRegistered struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	Timestamp time.Time `json:"timestamp"`
}

// NewUserRegisteredEvent 创建用户注册事件
func NewUserRegisteredEvent(userID, email string) *UserRegistered {
	return &UserRegistered{
		UserID:    userID,
		Email:     email,
		Timestamp: utils.Now(),
	}
}

// EventName 返回事件名
func (e *UserRegistered) EventName() string { return "user.registered" }

// OccurredAt 返回事件发生时间
func (e *UserRegistered) OccurredAt() time.Time { return e.Timestamp }

// GetPayload 获取事件数据（保留兼容旧接口）
func (e *UserRegistered) GetPayload() interface{} { return e }

// GetType 获取事件类型（保留兼容 Worker 反序列化）
func (e *UserRegistered) GetType() string { return "user.registered" }

// UserLoggedIn 用户登录领域事件
type UserLoggedIn struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
	Device    string    `json:"device"`
	Timestamp time.Time `json:"timestamp"`
}

// NewUserLoggedInEvent 创建用户登录事件
func NewUserLoggedInEvent(userID, email, ip, userAgent, device string) *UserLoggedIn {
	return &UserLoggedIn{
		UserID:    userID,
		Email:     email,
		IP:        ip,
		UserAgent: userAgent,
		Device:    device,
		Timestamp: utils.Now(),
	}
}

func (e *UserLoggedIn) EventName() string       { return "user.logged_in" }
func (e *UserLoggedIn) OccurredAt() time.Time   { return e.Timestamp }
func (e *UserLoggedIn) GetPayload() interface{} { return e }
func (e *UserLoggedIn) GetType() string         { return "user.logged_in" }

// LoginFailed 登录失败事件
type LoginFailed struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	IP        string    `json:"ip"`
	Reason    string    `json:"reason"`
	Timestamp time.Time `json:"timestamp"`
}

// NewLoginFailedEvent 创建登录失败事件
func NewLoginFailedEvent(userID, email, ip, reason string) *LoginFailed {
	return &LoginFailed{
		UserID:    userID,
		Email:     email,
		IP:        ip,
		Reason:    reason,
		Timestamp: utils.Now(),
	}
}

func (e *LoginFailed) EventName() string       { return "user.login_failed" }
func (e *LoginFailed) OccurredAt() time.Time   { return e.Timestamp }
func (e *LoginFailed) GetPayload() interface{} { return e }
func (e *LoginFailed) GetType() string         { return "user.login_failed" }

// AccountLocked 账户锁定事件
type AccountLocked struct {
	UserID         string    `json:"user_id"`
	Email          string    `json:"email"`
	IP             string    `json:"ip"`
	FailedAttempts int       `json:"failed_attempts"`
	LockedUntil    time.Time `json:"locked_until"`
	Timestamp      time.Time `json:"timestamp"`
}

// NewAccountLockedEvent 创建账户锁定事件
func NewAccountLockedEvent(userID, email, ip string, failedAttempts int, lockedUntil time.Time) *AccountLocked {
	return &AccountLocked{
		UserID:         userID,
		Email:          email,
		IP:             ip,
		FailedAttempts: failedAttempts,
		LockedUntil:    lockedUntil,
		Timestamp:      utils.Now(),
	}
}

func (e *AccountLocked) EventName() string       { return "user.account_locked" }
func (e *AccountLocked) OccurredAt() time.Time   { return e.Timestamp }
func (e *AccountLocked) GetPayload() interface{} { return e }
func (e *AccountLocked) GetType() string         { return "user.account_locked" }

// UserLoggedOut 用户登出领域事件
type UserLoggedOut struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	Timestamp time.Time `json:"timestamp"`
}

// NewUserLoggedOutEvent 创建用户登出事件
func NewUserLoggedOutEvent(userID, email string) *UserLoggedOut {
	return &UserLoggedOut{
		UserID:    userID,
		Email:     email,
		Timestamp: utils.Now(),
	}
}

func (e *UserLoggedOut) EventName() string       { return "user.logged_out" }
func (e *UserLoggedOut) OccurredAt() time.Time   { return e.Timestamp }
func (e *UserLoggedOut) GetPayload() interface{} { return e }
func (e *UserLoggedOut) GetType() string         { return "user.logged_out" }

// TokenRefreshed Token刷新事件
//
// 事件会被桥接到集成队列并落库（audit_logs / activity_logs），
// 因此绝不能携带令牌明文：一旦入库即等同于凭据泄露。
// 这里只保留可用于安全审计的非敏感维度。
type TokenRefreshed struct {
	UserID    string    `json:"user_id"`
	IP        string    `json:"ip"`
	Device    string    `json:"device"`
	Timestamp time.Time `json:"timestamp"`
}

// NewTokenRefreshedEvent 创建Token刷新事件
func NewTokenRefreshedEvent(userID, ip, device string) *TokenRefreshed {
	return &TokenRefreshed{
		UserID:    userID,
		IP:        ip,
		Device:    device,
		Timestamp: utils.Now(),
	}
}

func (e *TokenRefreshed) EventName() string       { return "user.token_refreshed" }
func (e *TokenRefreshed) OccurredAt() time.Time   { return e.Timestamp }
func (e *TokenRefreshed) GetPayload() interface{} { return e }
func (e *TokenRefreshed) GetType() string         { return "user.token_refreshed" }

// DeviceSessionsEvicted 并发会话超出上限、旧设备被强制下线的领域事件。
//
// 挤占对用户表现为“突然掉线”，属于必须留痕的安全信号：
// 没有它，只有运维日志能看到，用户与安全审计都无从感知。
// 载荷只带会话 ID（非凭证）与新设备的访问维度，
// 被淘汰设备的刷新令牌绝不进入事件，一旦入库即等同于凭据泄露。
type DeviceSessionsEvicted struct {
	UserID            string    `json:"user_id"`
	Email             string    `json:"email"`
	IP                string    `json:"ip"`
	UserAgent         string    `json:"user_agent"`
	Device            string    `json:"device"`
	RevokedSessionIDs []string  `json:"revoked_session_ids"`
	Timestamp         time.Time `json:"timestamp"`
}

// NewDeviceSessionsEvictedEvent 创建会话超限驱逐事件；无被驱逐会话时返回 nil，调用方无需判空
func NewDeviceSessionsEvictedEvent(
	userID, email, ip, userAgent, device string,
	revokedSessionIDs []string,
) *DeviceSessionsEvicted {
	if len(revokedSessionIDs) == 0 {
		return nil
	}
	return &DeviceSessionsEvicted{
		UserID:            userID,
		Email:             email,
		IP:                ip,
		UserAgent:         userAgent,
		Device:            device,
		RevokedSessionIDs: revokedSessionIDs,
		Timestamp:         utils.Now(),
	}
}

func (e *DeviceSessionsEvicted) EventName() string       { return "user.device_sessions_evicted" }
func (e *DeviceSessionsEvicted) OccurredAt() time.Time   { return e.Timestamp }
func (e *DeviceSessionsEvicted) GetPayload() interface{} { return e }
func (e *DeviceSessionsEvicted) GetType() string         { return "user.device_sessions_evicted" }

// UserProfileUpdated 用户资料更新事件
type UserProfileUpdated struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	Timestamp time.Time `json:"timestamp"`
}

// NewUserProfileUpdatedEvent 创建用户资料更新事件
func NewUserProfileUpdatedEvent(userID, email string) *UserProfileUpdated {
	return &UserProfileUpdated{
		UserID:    userID,
		Email:     email,
		Timestamp: utils.Now(),
	}
}

func (e *UserProfileUpdated) EventName() string       { return "user.profile_updated" }
func (e *UserProfileUpdated) OccurredAt() time.Time   { return e.Timestamp }
func (e *UserProfileUpdated) GetPayload() interface{} { return e }
func (e *UserProfileUpdated) GetType() string         { return "user.profile_updated" }

// UserRoleChanged 授权角色变更事件。
//
// ActorID 与 From/To 缺一不可：只有目标用户ID的审计记录无法回答"是谁提的权"，
// 而管理员提权正是横向移动链路上最值得回溯的一步。
type UserRoleChanged struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	ActorID   string    `json:"actor_id"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Timestamp time.Time `json:"timestamp"`
}

// NewUserRoleChangedEvent 创建角色变更事件；角色以字符串落载荷，
// 避免下游反序列化时依赖领域类型而把 domain/user 拖进 worker 的载荷解码链。
func NewUserRoleChangedEvent(userID, email, actorID string, from, to Role) *UserRoleChanged {
	return &UserRoleChanged{
		UserID:    userID,
		Email:     email,
		ActorID:   actorID,
		From:      from.String(),
		To:        to.String(),
		Timestamp: utils.Now(),
	}
}

func (e *UserRoleChanged) EventName() string       { return "user.role_changed" }
func (e *UserRoleChanged) OccurredAt() time.Time   { return e.Timestamp }
func (e *UserRoleChanged) GetPayload() interface{} { return e }
func (e *UserRoleChanged) GetType() string         { return "user.role_changed" }
