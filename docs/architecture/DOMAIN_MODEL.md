# 领域模型文档

本文档详细说明项目的领域模型设计，包括聚合根、实体、值对象和领域事件。

## 📋 目录

- [领域模型概览](#领域模型概览)
- [用户聚合（User Aggregate）](#用户聚合user-aggregate)
- [审计与活动日志聚合（append-only）](#审计与活动日志聚合append-only)
- [值对象设计](#值对象设计)
- [领域事件](#领域事件)
- [仓储接口](#仓储接口)
- [领域服务](#领域服务)
- [设计原则](#设计原则)

## 领域模型概览

```mermaid
graph TB
    subgraph UserContext["用户上下文 (User Bounded Context)"]
        User[User 聚合根]
        Email[Email 值对象]
        Password[Password 值对象]
        
        User --> Email
        User --> Password
        
        UserRegistered[UserRegistered 事件]
        UserLoggedIn[UserLoggedIn 事件]
        PasswordChanged[PasswordChanged 事件]
        
        User -.发布.-> UserRegistered
        User -.发布.-> UserLoggedIn
        User -.发布.-> PasswordChanged
    end
    
    subgraph LogContext["日志上下文 (Log Bounded Context)"]
        AuditLog[AuditLog 聚合根]
        ActivityLog[ActivityLog 聚合根]
    end
    
    UserContext --> LogContext
```

**核心聚合**：
- **User** - 用户聚合根（认证、权限、资料）
- **AuditLog** - 审计日志聚合根（操作审计）
- **ActivityLog** - 活动日志聚合根（用户行为）

## 用户聚合（User Aggregate）

### 聚合根：User

**职责**：
- 管理用户身份和凭据
- 控制账户生命周期（创建、登录、锁定）
- 维护邮箱验证状态
- 跟踪登录尝试

**代码位置**：`internal/domain/user/entity.go`

#### 属性

| 属性 | 类型 | 说明 | 不变量 |
|------|------|------|--------|
| `ID` | string | 用户唯一标识（ULID） | 不可变 |
| `Email` | string | 用户邮箱 | 唯一，格式有效 |
| `Password` | string | 密码哈希（bcrypt） | 强度符合要求 |
| `EmailVerified` | bool | 邮箱验证状态 | - |
| `Locked` | bool | 账户锁定状态 | 失败≥5次自动锁定 |
| `FailedAttempts` | int | 连续失败次数 | 0-5 范围 |
| `LastLoginAt` | *time.Time | 最后登录时间 | 可为空 |
| `CreatedAt` | time.Time | 创建时间 | 不可变 |
| `UpdatedAt` | time.Time | 更新时间 | 自动更新 |

#### 工厂方法

```go
// NewUser 创建新用户
// 
// 不变量检查：
// 1. 邮箱格式必须有效
// 2. 密码强度必须符合要求（8-72字符，包含大小写和数字）
// 3. 密码自动加密（bcrypt）
func NewUser(email, password string) (*User, error) {
    // 验证邮箱
    if !isValidEmail(email) {
        return nil, ErrInvalidEmail
    }
    
    // 验证密码强度
    if len(password) < 8 || len(password) > 72 {
        return nil, ErrWeakPassword
    }
    
    // 加密密码
    hashedPassword, err := bcrypt.GenerateFromPassword(
        []byte(password), bcrypt.DefaultCost)
    if err != nil {
        return nil, err
    }
    
    now := time.Now()
    return &User{
        ID:             generateULID(),
        Email:          strings.ToLower(email),
        Password:       string(hashedPassword),
        EmailVerified:  false,
        Locked:         false,
        FailedAttempts: 0,
        CreatedAt:      now,
        UpdatedAt:      now,
    }, nil
}
```

#### 聚合行为

##### 1. 验证密码

```go
// VerifyPassword 验证密码是否匹配
func (u *User) VerifyPassword(password string) bool {
    err := bcrypt.CompareHashAndPassword(
        []byte(u.Password), []byte(password))
    return err == nil
}
```

**业务规则**：
- 使用 bcrypt 比较哈希
- 返回布尔值，不暴露具体错误

##### 2. 记录登录失败

```go
// RecordFailedLogin 记录登录失败
func (u *User) RecordFailedLogin() {
    u.FailedAttempts++
    
    // 失败 5 次自动锁定
    if u.FailedAttempts >= 5 {
        u.Locked = true
    }
    
    u.UpdatedAt = time.Now()
}
```

**业务规则**：
- 连续失败次数 +1
- 达到 5 次自动锁定账户
- 更新时间戳

##### 3. 重置登录失败

```go
// ResetFailedAttempts 重置登录失败计数
func (u *User) ResetFailedAttempts() {
    u.FailedAttempts = 0
    u.LastLoginAt = ptrTime(time.Now())
    u.UpdatedAt = time.Now()
}
```

**业务规则**：
- 登录成功后调用
- 重置失败计数为 0
- 记录最后登录时间

##### 4. 检查账户锁定

```go
// IsLocked 检查账户是否被锁定
func (u *User) IsLocked() bool {
    return u.Locked
}
```

**使用场景**：
- 登录前检查
- 阻止已锁定账户登录

##### 5. 更新密码

```go
// UpdatePassword 更新用户密码
func (u *User) UpdatePassword(newPassword string) error {
    // 验证新密码强度
    if len(newPassword) < 8 || len(newPassword) > 72 {
        return ErrWeakPassword
    }
    
    // 加密新密码
    hashedPassword, err := bcrypt.GenerateFromPassword(
        []byte(newPassword), bcrypt.DefaultCost)
    if err != nil {
        return err
    }
    
    u.Password = string(hashedPassword)
    u.UpdatedAt = time.Now()
    
    return nil
}
```

**业务规则**：
- 新密码必须符合强度要求
- 密码自动加密
- 更新时间戳

##### 6. 验证邮箱

```go
// VerifyEmail 标记邮箱已验证
func (u *User) VerifyEmail() {
    u.EmailVerified = true
    u.UpdatedAt = time.Now()
}
```

**使用场景**：
- 用户点击邮箱验证链接后调用

## 审计与活动日志聚合（append-only）

两个独立上下文，各自一个聚合根，代码位置：

| 上下文 | 位置 | 事实来源 | 保留策略 |
|--------|------|----------|----------|
| 审计（安全事件） | `internal/domain/audit` | `audit_logs` 表 | 长期保留，可作合规证据 |
| 活动（用户轨迹） | `internal/domain/activity` | `activity_logs` 表 | 30–90 天可清理，可随账号删除 |

**为什么不合成一个 `domain/log`**：两者的不变量不同。审计的核心约束是“不可改写”，
活动日志的核心约束是“可以被清理”。合并之后，“这条记录能不能删”这类规则没有归属处，
最终只能散落到调用方。

### 不变量

1. **只能追加**：聚合不提供 `Update`/`Delete`，仓储端口只有 `Save` 与 `List`。
   记录写错时的正确做法是追加一条更正，而不是改写历史——一旦允许改写，
   它就不能再当作合规证据。
2. **构造即定稿**：`audit.NewSuccess/NewFailed`、`activity.New` 是唯一的业务创建入口，
   ID 与发生时间在构造时确定；不存在“没有 ID 或没有发生时间”的记录。
3. **富化只增不改**：`FromRequest`、`WithMetadata`、`OccurredAt` 返回自身以支持链式调用，
   但不会覆盖已经定稿的 ID。
4. **不含凭证**：写入侧只落会话 ID（`revoked_session_ids`）与请求维度，绝不写入任何令牌明文。
   这条约束是对外契约，`QueryService` 的文档注释与集成测试各有一道防线。

```go
// 一条完整的审计记录：构造 + 请求维度 + 事件特有线索 + 真实发生时间
log := audit.NewFailed(userID, email, "user.login_failed").
    FromRequest(ip, userAgent).            // 顺带解析 device/browser/os
    WithMetadata("reason", "invalid_credentials").
    OccurredAt(evt.Timestamp)              // 异步重试不会把入库时间当成发生时间
```

**为什么请求维度是列而不是 metadata**：`audit_logs` 有 `ip/user_agent/device/browser/os`
独立列，同一事实若再塞进 metadata 就会出现两处真相并且可能互相矛盾。活动表只有四列，
请求维度只能落在 metadata 里，这是两张表结构差异的直接结果，不是疏漏。

**metadata 的写入只经 `Metadata.SafeSet`**：拒绝空白 key、值原样保存不做二次序列化、
`nil` map（从 `NULL` 列重建的记录）惰性初始化。`WithMetadata` 只是它的链式包装，
因此无论监听器走哪条路径富化，约束都在同一处把守；新增写入点也不需要重复一遍判空逻辑。

**为什么需要 `OccurredAt`**：审计写入由 worker 异步完成，任务重试会让“入库时间”晚于
“事件发生时间”，安全轨迹的时间轴随之失真。领域事件自带 `Timestamp`，写入方显式传入即可纠正；
传零值时保持构造时刻，不给调用方制造“抹掉时间”的机会。

**写入语义是 at-least-once**：监听器返回成功后 worker 才 ack 任务，因此“记录已落库但 ack 失败”
（worker 被杀、提交后连接中断）会让同一条事件再投递一次，产生**同 action、同发生时间、不同 ID**
的重复行。审计侧刻意不做覆盖式去重——改写已有记录等价于篡改历史——但下游按条数统计失败登录、
账号锁定时必须按 `(user_id, action, created_at)` 归并，否则一次事件会被数成两次。

### 查询条件值对象

两个上下文各有一个 `Query`，共享 `internal/domain/shared/pagination.go` 的归一化规则
（默认 20、上限 100、时间区间方向校验、过滤项数量上限），但类型独立，避免互相引用：

```go
type Query struct {
    UserID    string        // 自持端点由应用层强制填入，不接受客户端指定
    Actions   []string      // 多值 OR，上限 20
    Status    Status        // 仅审计侧有：SUCCESS / FAILED
    TimeRange shared.TimeRange // 闭开区间 [From, To)，边界时刻只归属一个区间
    Page      shared.Page
}

func (q Query) Normalize() (Query, error) // 校验与默认值集中在此
```

`Normalize` 把“越界”当成错误而不是静默 clamp：`limit=1000` 若被裁剪成 100 返回 200，
调用方会把“少返回”误读成“总量就这么多”，据此算出的总页数不可信。

### 仓储端口

```go
// internal/domain/audit/repository.go
type Repository interface {
    Save(ctx context.Context, log *AuditLog) error
    List(ctx context.Context, q Query) ([]*AuditLog, int64, error) // 返回当页数据与全集总数
}
```

`List` 的总数来自同一条 SQL 的 `COUNT(*) OVER()`：两次往返之间若有新记录写入，
分页元信息与当页数据就会互相对不上。空结果集读不到窗口列，总数取 0。

### 对外端点

只开放自持范围（批次 6 RBAC 落地后才新增跨用户的 `/admin/audit-logs`）：

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/v1/auth/security-events` | 当前用户的登录、登录失败、账号锁定、会话驱逐、资料更新 |
| GET | `/api/v1/auth/activity-logs` | 当前用户的注册、登录、登出、令牌刷新 |

越权判断只发生在 `internal/app/auditlog` 一处：`QueryService` 用调用者身份**覆写**
`q.UserID`，并在身份为空时显式返回 `ErrMissingActor`。“忘记传用户”曾经表现为恒空列表
配 200，监控与日志里完全不显形，因此宁可报错也不返回一个看起来正常的空结果。

## 值对象设计

### 1. Email 值对象

**代码位置**：`internal/domain/user/value_objects.go`

```go
// Email 邮箱值对象
type Email struct {
    value string
}

// NewEmail 创建并验证邮箱值对象
func NewEmail(email string) (*Email, error) {
    // 验证邮箱格式
    if !isValidEmailFormat(email) {
        return nil, ErrInvalidEmailFormat
    }
    
    // 统一转为小写
    return &Email{
        value: strings.ToLower(email),
    }, nil
}

// String 返回邮箱字符串
func (e *Email) String() string {
    return e.value
}

// Equals 比较两个邮箱是否相同
func (e *Email) Equals(other *Email) bool {
    return e.value == other.value
}
```

**值对象特征**：
- ✅ 不可变（创建后不能修改）
- ✅ 通过值相等（而非引用）
- ✅ 自我验证（创建时验证格式）
- ✅ 无副作用

**使用示例**：
```go
email1, _ := NewEmail("User@Example.COM")
email2, _ := NewEmail("user@example.com")

fmt.Println(email1.Equals(email2)) // true（不区分大小写）
```

### 2. Password 值对象

```go
// Password 密码值对象
type Password struct {
    hashedValue string
}

// NewPassword 创建并验证密码强度
func NewPassword(plainPassword string) (*Password, error) {
    // 验证密码强度
    if err := validatePasswordStrength(plainPassword); err != nil {
        return nil, err
    }
    
    // 自动加密
    hashedValue, err := bcrypt.GenerateFromPassword(
        []byte(plainPassword), bcrypt.DefaultCost)
    if err != nil {
        return nil, err
    }
    
    return &Password{
        hashedValue: string(hashedValue),
    }, nil
}

// Matches 检查密码是否匹配
func (p *Password) Matches(plainPassword string) bool {
    err := bcrypt.CompareHashAndPassword(
        []byte(p.hashedValue), []byte(plainPassword))
    return err == nil
}

// Hash 返回密码哈希
func (p *Password) Hash() string {
    return p.hashedValue
}
```

**密码强度规则**：
```go
func validatePasswordStrength(password string) error {
    if len(password) < 8 {
        return ErrPasswordTooShort
    }
    if len(password) > 72 {
        return ErrPasswordTooLong
    }
    if !containsUppercase(password) {
        return ErrPasswordMissingUppercase
    }
    if !containsLowercase(password) {
        return ErrPasswordMissingLowercase
    }
    if !containsDigit(password) {
        return ErrPasswordMissingDigit
    }
    return nil
}
```

## 领域事件

### 事件接口定义

**代码位置**：`internal/domain/shared/events/domain_event.go`

```go
// DomainEvent 领域事件接口
type DomainEvent interface {
    EventName() string      // 事件名称（小写点分格式，如 "user.registered"）
    OccurredAt() time.Time  // 发生时间
}

// Handler 领域事件处理器
type Handler func(ctx context.Context, event DomainEvent) error

// Bus 进程内事件总线接口
type Bus interface {
    Publish(ctx context.Context, event DomainEvent) error   // 同步发布
    Subscribe(eventName string, handler Handler)            // 订阅事件
}
```

领域事件不自带 `AggregateID()` 方法（聚合根 ID 可作为事件字段存在），也不使用基类继承。每个事件结构体自行实现 `EventName()` 和 `OccurredAt()` 方法。

**实现示例**：
```go
var _ events.DomainEvent = (*UserRegistered)(nil)  // 编译期断言

type UserRegistered struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    Timestamp time.Time `json:"timestamp"`
}

func (e *UserRegistered) EventName() string     { return "user.registered" }
func (e *UserRegistered) OccurredAt() time.Time { return e.Timestamp }
```

### 用户相关事件

**代码位置**：`internal/domain/user/events.go`

#### 1. UserRegistered（用户注册）

```go
type UserRegistered struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    Timestamp time.Time `json:"timestamp"`
}

func NewUserRegisteredEvent(userID, email string) *UserRegistered {
    return &UserRegistered{
        UserID:    userID,
        Email:     email,
        Timestamp: time.Now(),
    }
}

func (e *UserRegistered) EventName() string     { return "user.registered" }
func (e *UserRegistered) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 用户成功注册账户

**监听器**：
- `AuditLogListener` - 记录审计日志
- `ActivityLogListener` - 记录活动日志
- `EmailListener` - 发送验证邮件（待实现）

#### 2. UserLoggedIn（用户登录）

```go
type UserLoggedIn struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    IP        string    `json:"ip"`
    UserAgent string    `json:"user_agent"`
    Device    string    `json:"device"`
    Timestamp time.Time `json:"timestamp"`
}

func NewUserLoggedInEvent(userID, email, ip, userAgent, device string) *UserLoggedIn {
    return &UserLoggedIn{
        UserID:    userID,
        Email:     email,
        IP:        ip,
        UserAgent: userAgent,
        Device:    device,
        Timestamp: time.Now(),
    }
}

func (e *UserLoggedIn) EventName() string     { return "user.logged_in" }
func (e *UserLoggedIn) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 用户成功登录

**监听器**：
- `AuditLogListener` - 记录审计日志（状态 SUCCESS）
- `ActivityLogListener` - 记录登录活动
- `SecurityListener` - 检测异常登录（待实现）

#### 3. UserLoggedOut（用户登出）

```go
type UserLoggedOut struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    Timestamp time.Time `json:"timestamp"`
}

func NewUserLoggedOutEvent(userID, email string) *UserLoggedOut {
    return &UserLoggedOut{
        UserID:    userID,
        Email:     email,
        Timestamp: time.Now(),
    }
}

func (e *UserLoggedOut) EventName() string     { return "user.logged_out" }
func (e *UserLoggedOut) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 用户主动登出
- Token 过期自动登出

#### 4. LoginFailed（登录失败）

```go
type LoginFailed struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    IP        string    `json:"ip"`
    Reason    string    `json:"reason"`
    Timestamp time.Time `json:"timestamp"`
}

func NewLoginFailedEvent(userID, email, ip, reason string) *LoginFailed {
    return &LoginFailed{
        UserID:    userID,
        Email:     email,
        IP:        ip,
        Reason:    reason,
        Timestamp: time.Now(),
    }
}

func (e *LoginFailed) EventName() string     { return "user.login_failed" }
func (e *LoginFailed) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 密码错误
- 邮箱不存在
- 账户已锁定

#### 5. AccountLocked（账户锁定）

```go
type AccountLocked struct {
    UserID         string    `json:"user_id"`
    Email          string    `json:"email"`
    FailedAttempts int       `json:"failed_attempts"`
    LockedUntil    time.Time `json:"locked_until"`
    Timestamp      time.Time `json:"timestamp"`
}

func NewAccountLockedEvent(userID, email string, failedAttempts int, lockedUntil time.Time) *AccountLocked {
    return &AccountLocked{
        UserID:         userID,
        Email:          email,
        FailedAttempts: failedAttempts,
        LockedUntil:    lockedUntil,
        Timestamp:      time.Now(),
    }
}

func (e *AccountLocked) EventName() string     { return "user.account_locked" }
func (e *AccountLocked) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 连续 5 次登录失败自动锁定

**监听器**：
- `AuditLogListener` - 记录安全审计
- `EmailListener` - 发送锁定通知（待实现）

#### 6. TokenRefreshed（Token 刷新）

```go
type TokenRefreshed struct {
    UserID    string    `json:"user_id"`
    IP        string    `json:"ip"`
    Device    string    `json:"device"`
    Timestamp time.Time `json:"timestamp"`
}

func NewTokenRefreshedEvent(userID, ip, device string) *TokenRefreshed {
    return &TokenRefreshed{
        UserID:    userID,
        IP:        ip,
        Device:    device,
        Timestamp: time.Now(),
    }
}

func (e *TokenRefreshed) EventName() string     { return "user.token_refreshed" }
func (e *TokenRefreshed) OccurredAt() time.Time { return e.Timestamp }
```

> **安全约定**：领域事件会被桥接到集成队列并落库（`audit_logs` / `activity_logs`），
> 因此载荷**不得携带令牌明文**（旧、新刷新令牌都不行）——一旦入库即等同于凭据泄露。
> 审计只保留可定位问题的非敏感维度：谁、从哪个 IP、哪类设备。

**触发时机**：
- 用户刷新 Access Token

#### 7. DeviceSessionsEvicted（并发会话超限驱逐）

```go
type DeviceSessionsEvicted struct {
    UserID            string    `json:"user_id"`
    Email             string    `json:"email"`
    IP                string    `json:"ip"`
    UserAgent         string    `json:"user_agent"`
    Device            string    `json:"device"`
    RevokedSessionIDs []string  `json:"revoked_session_ids"`
    Timestamp         time.Time `json:"timestamp"`
}

// 无被驱逐会话时返回 nil，调用方无需自行判空
func NewDeviceSessionsEvictedEvent(userID, email, ip, userAgent, device string, revokedSessionIDs []string) *DeviceSessionsEvicted
```

**触发时机**：
- 注册 / 登录 / 刷新导致某用户的在线会话数超过 `auth.max_devices_per_user`，
  且 `auth.auto_revoke_oldest=true`（默认）时，按建立时间淘汰最旧会话

**设计要点**：
- 淘汰动作发生在 `infra/auth` 的会话存储里，但“要不要告知”属于业务判定，
  因此端口只经 `TokenPair.RevokedSessions` 回传会话 ID，发布时机由应用层决定
- `RevokedSessionIDs` 是会话标识而非凭证，可安全入库；被驱逐会话的刷新令牌绝不出现
- 挤占对用户表现为“突然掉线”，是典型的账号接管线索，故走 `critical` 队列并记入审计（状态 `FAILED`）

#### 8. UserProfileUpdated（用户资料更新）

```go
type UserProfileUpdated struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    Timestamp time.Time `json:"timestamp"`
}

func NewUserProfileUpdatedEvent(userID, email string) *UserProfileUpdated {
    return &UserProfileUpdated{
        UserID:    userID,
        Email:     email,
        Timestamp: time.Now(),
    }
}

func (e *UserProfileUpdated) EventName() string     { return "user.profile_updated" }
func (e *UserProfileUpdated) OccurredAt() time.Time { return e.Timestamp }
```

**触发时机**：
- 用户更新资料信息

### 事件常量（类型化）

**代码位置**：`pkg/constants/constants.go`

```go
type EventName string   // 领域事件名称类型
type QueueName string   // 消息队列名称类型

const (
    EventUserRegistered     EventName = "user.registered"
    EventUserLoggedIn       EventName = "user.logged_in"
    EventUserLoginFailed    EventName = "user.login_failed"
    EventUserAccountLocked  EventName = "user.account_locked"
    EventUserLoggedOut      EventName = "user.logged_out"
    EventUserTokenRefreshed EventName = "user.token_refreshed"
    // 会话超限驱逐：旧设备被强制下线
    EventUserDeviceSessionsEvicted EventName = "user.device_sessions_evicted"
    EventUserProfileUpdated EventName = "user.profile_updated"
)
```

所有事件名常量使用 `EventName` 自定义类型，编译期拦截非法值传入。`DomainEvent.EventName()` 接口返回值保持 `string`（领域层不依赖基础设施包），转换在桥接层完成。

### 事件类型清单

监听器列为 Worker 侧实际绑定（见 `cmd/worker/main.go` 的 `buildEventBindings`）；
标注“待实现”的是模板预留能力，下游接入邮件时补齐。

| 事件常量 | 事件结构体 | 触发时机 | 监听器 | 队列 |
|---------|-----------|---------|--------|------|
| `user.registered` | UserRegistered | 用户注册 | ActivityLog | default |
| `user.logged_in` | UserLoggedIn | 用户登录 | AuditLog, ActivityLog | default |
| `user.logged_out` | UserLoggedOut | 单设备登出 / 全端下线 | ActivityLog | default |
| `user.login_failed` | LoginFailed | 登录失败（密码错、锁定中、邮箱非法） | AuditLog | critical |
| `user.account_locked` | AccountLocked | 连续失败达阈值触发临时锁定 | AuditLog, Email（待实现） | critical |
| `user.token_refreshed` | TokenRefreshed | Token 轮换 | ActivityLog | default |
| `user.device_sessions_evicted` | DeviceSessionsEvicted | 会话数超限淘汰最旧设备 | AuditLog | critical |
| `user.profile_updated` | UserProfileUpdated | 资料（含邮箱）更新 | AuditLog | default |

## 仓储接口

**代码位置**：`internal/domain/user/repository.go`

```go
// UserRepository 用户仓储接口
// 
// 定义领域层需要的持久化操作
// 由基础设施层实现
type UserRepository interface {
    // FindByID 根据 ID 查找用户
    FindByID(ctx context.Context, id string) (*User, error)
    
    // FindByEmail 根据邮箱查找用户
    FindByEmail(ctx context.Context, email string) (*User, error)
    
    // Create 创建用户
    Create(ctx context.Context, user *User) error
    
    // Update 更新用户
    Update(ctx context.Context, user *User) error
    
    // Delete 删除用户
    Delete(ctx context.Context, id string) error
    
    // ExistsByEmail 检查邮箱是否已存在
    ExistsByEmail(ctx context.Context, email string) bool
}
```

**设计原则**：
- ✅ 接口定义在领域层
- ✅ 实现在基础设施层
- ✅ 返回领域对象（而非 DTO）
- ✅ 使用 context 控制生命周期

## 领域服务

### 何时使用领域服务

有些业务逻辑不属于单个聚合根，需要多个聚合协作，这时使用领域服务：

```go
// TransferService 转账领域服务
type TransferService struct {
    accountRepo AccountRepository
}

// Transfer 转账（涉及两个账户聚合）
func (s *TransferService) Transfer(ctx context.Context, fromID, toID string, amount Money) error {
    fromAccount, err := s.accountRepo.FindByID(ctx, fromID)
    if err != nil {
        return err
    }
    
    toAccount, err := s.accountRepo.FindByID(ctx, toID)
    if err != nil {
        return err
    }
    
    // 从一个账户扣款
    if err := fromAccount.Withdraw(amount); err != nil {
        return err
    }
    
    // 向另一个账户存款
    toAccount.Deposit(amount)
    
    // 持久化
    if err := s.accountRepo.Update(ctx, fromAccount); err != nil {
        return err
    }
    
    return s.accountRepo.Update(ctx, toAccount)
}
```

**领域服务特征**：
- ❌ 不是实体或值对象的方法
- ✅ 操作涉及多个聚合
- ✅ 无状态（不保存数据）
- ✅ 使用领域对象作为参数和返回值

## 设计原则

### 1. 聚合边界

**规则**：
- ✅ 聚合内强一致性
- ✅ 聚合间最终一致性（通过事件）
- ✅ 聚合根是访问入口
- ❌ 外部不能直接引用聚合内实体

**示例**：
```
User（聚合根）
├── EmailVerified（属性）
├── FailedAttempts（属性）
└── [内部状态]
    ├── 登录失败计数
    └── 锁定状态

外部只能通过 User 聚合根访问和修改
```

### 2. 不变量（Invariants）

**定义**：聚合必须始终保持的业务规则。

**User 聚合的不变量**：
1. 邮箱格式必须有效
2. 密码必须是 bcrypt 哈希
3. 失败次数不能超过 5 次（超过则锁定）
4. ID 和创建时间不可变

**代码实现**：
```go
// 通过工厂方法和聚合行为维护不变量
func NewUser(email, password string) (*User, error) {
    // 检查不变量 1: 邮箱格式
    if !isValidEmail(email) {
        return nil, ErrInvalidEmail
    }
    
    // 检查不变量 2: 密码强度
    if !isStrongPassword(password) {
        return nil, ErrWeakPassword
    }
    
    // 维护不变量：自动加密密码
    hashedPassword := bcrypt(password)
    
    return &User{...}, nil
}
```

### 3. 富领域模型

**反模式（贫血模型）**：
```go
// ❌ 只有数据，没有行为
type User struct {
    ID       string
    Email    string
    Password string
}

// 业务逻辑散落在 Service 层
func (s *Service) ChangePassword(userID, newPassword string) error {
    user := s.repo.FindByID(userID)
    
    // Service 层负责验证（不好）
    if len(newPassword) < 8 {
        return ErrWeakPassword
    }
    
    user.Password = bcrypt(newPassword)
    return s.repo.Update(user)
}
```

**正确做法（富领域模型）**：
```go
// ✅ 聚合根包含业务逻辑
type User struct {
    ID       string
    Email    string
    Password string
}

// 聚合根负责维护自己的状态
func (u *User) UpdatePassword(newPassword string) error {
    // 聚合根自己验证（好）
    if len(newPassword) < 8 {
        return ErrWeakPassword
    }
    
    u.Password = bcrypt(newPassword)
    return nil
}

// Service 层只负责编排
func (s *Service) ChangePassword(userID, newPassword string) error {
    user := s.repo.FindByID(userID)
    
    // 调用聚合根行为
    if err := user.UpdatePassword(newPassword); err != nil {
        return err
    }
    
    return s.repo.Update(user)
}
```

### 4. 值对象优先

**优先使用值对象而非基本类型**：

```go
// ❌ 使用基本类型
type User struct {
    Email    string  // 可能是无效格式
    Password string  // 可能是明文
}

// ✅ 使用值对象
type User struct {
    Email    *Email     // 保证格式有效
    Password *Password  // 保证已加密
}
```

**值对象优势**：
- ✅ 自我验证（创建时检查）
- ✅ 类型安全（编译期检查）
- ✅ 不可变（线程安全）
- ✅ 表达力强（业务语义清晰）

## 📚 延伸阅读

- [DDD 架构设计](DDD_ARCHITECTURE.md) - 架构分层和依赖规则
- [事件风暴文档](EVENT_STORMING.md) - 领域事件设计过程
- [数据库设计](../database/SCHEMA_DESIGN.md) - 聚合到表的映射
