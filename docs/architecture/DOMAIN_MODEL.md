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
        Role[Role 值对象]
        
        User --> Email
        User --> Password
        User --> Role
        
        UserRegistered[UserRegistered 事件]
        UserLoggedIn[UserLoggedIn 事件]
        UserRoleChanged[UserRoleChanged 事件]
        
        User -.发布.-> UserRegistered
        User -.发布.-> UserLoggedIn
        User -.发布.-> UserRoleChanged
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
- 承载授权角色（`user` / `admin`）并保证角色变更可回溯
- 跟踪登录尝试

**代码位置**：`internal/domain/user/entity.go`

#### 属性

| 属性 | 类型 | 说明 | 不变量 |
|------|------|------|--------|
| `ID` | string | 用户唯一标识（ULID） | 不可变 |
| `Email` | string | 用户邮箱 | 唯一，格式有效 |
| `Password` | string | 密码哈希（bcrypt） | 强度符合要求 |
| `EmailVerified` | bool | 邮箱验证状态 | - |
| `Role` | Role | 授权角色，默认 `user` | 取值必须落在枚举内 |
| `Locked` | bool | 管理员强制锁定开关 | 连续失败不写这一列，写 `LockedUntil` |
| `FailedAttempts` | int | 连续失败次数 | 登录成功后归零 |
| `LastLoginAt` | *time.Time | 最后登录时间 | 可为空 |
| `CreatedAt` | time.Time | 创建时间 | 不可变 |
| `UpdatedAt` | time.Time | 更新时间 | 自动更新 |

#### 工厂方法

```go
// NewUser 创建新用户
//
// 不变量检查：
// 1. 邮箱格式必须有效（域名小写、本地部分按 RFC 保留大小写）
// 2. 密码强度必须符合要求，规则集中在 ValidatePassword 一处
// 3. 密码自动加密（bcrypt）
// 4. 新账号恒为最小权限角色，提权必须走 GrantRole + 审计链路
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
// IncrementFailedAttempts 增加失败尝试次数；达阈时写入临时锁定截止时间
func (u *User) IncrementFailedAttempts(maxAttempts int, lockoutDuration time.Duration) {
    if maxAttempts <= 0 {
        maxAttempts = DefaultMaxFailedAttempts
    }

    u.FailedAttempts++
    u.UpdatedAt = utils.Now()

    if u.FailedAttempts >= maxAttempts {
        if lockoutDuration <= 0 {
            lockoutDuration = DefaultLockoutDuration
        }
        until := u.UpdatedAt.Add(lockoutDuration)
        u.LockedUntil = &until
    }
}
```

**业务规则**：
- 连续失败次数 +1，阈值由配置传入（0 或负值回落领域默认值，而不是“永不锁定”）
- 达阈只写 `LockedUntil`，**不动 `Locked`**：后者是管理员强制锁定开关，
  临时锁定到期应能自动失效，而强制锁定必须等人解除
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
// IsLocked 检查账户是否被锁定（强制锁定 或 临时锁定未到期）
func (u *User) IsLocked() bool {
    if u.Locked {
        return true
    }
    return u.LockedUntil != nil && utils.Now().Before(*u.LockedUntil)
}
```

**使用场景**：
- 登录前检查
- 阻止已锁定账户登录

临时锁定靠“读时比时间”生效，不需要定时任务回写数据库；`LockedUntil` 一旦过期，
下一次读取自然就不再算作锁定。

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

##### 7. 变更角色

```go
// GrantRole 变更授权角色，返回 changed 表示是否真的发生了变化
func (u *User) GrantRole(role Role) (changed bool, err error) {
    if !role.Valid() {
        return false, validationErr.NewValidationError("ROLE_INVALID", ...)
    }
    if u.Role == role {
        return false, nil // 同值变更：不落库、不发事件
    }

    u.Role = role
    u.UpdatedAt = utils.Now()

    return true, nil
}
```

**业务规则**：
- 非法角色直接拒绝，不留“未知角色按普通用户处理”的降级路径
- 幂等判定不在调用方手里：应用层的聚合是一次读取的快照，竞态下会过期，
  真实现里锁内短路既不空写也不发事件（接口回传真实前值供审计 From 使用）
- “不能降掉最后一个 admin”需要全表计数且必须与写入同临界区，
  因此该守卫下沉到仓储 `SetUserRoleGuarded` 的单事务内（advisory lock 串行化），
  实体只负责单次变更的合法性，应用层不再“先 CountByRole 再 UpdateRole”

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

重复行的第二个来源是 **fanOut 的部分失败**：一条事件同时挂审计+活动两个 handler 时，
任一失败会让整个任务重试，已成功的那个 handler 会把同一事件再写一遍。这是接受
at-least-once 语义的必然代价，不是缺陷；归并写法对两个来源同样成立：

```sql
-- 统计"被锁定的账号数"而非"锁定事件行数"
SELECT count(DISTINCT (user_id, created_at))
FROM audit_logs
WHERE action = 'user.account_locked';
```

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

只开放两类范围，越权判定分别落在不同层（批次 6 RBAC 已落地）：

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/v1/auth/security-events` | 当前用户的登录、登录失败、账号锁定、会话驱逐、资料更新、角色变更 |
| GET | `/api/v1/auth/activity-logs` | 当前用户的注册、登录、登出、令牌刷新 |
| GET | `/api/v1/admin/security-events` | 管理员跨用户检索安全事件，可带 `user_id` |
| GET | `/api/v1/admin/activity-logs` | 管理员跨用户检索活动轨迹，可带 `user_id` |

越权判断只发生在 `internal/app/auditlog` 一处：自持查询用调用者身份**覆写** `q.UserID`，
管理员查询（`ListSecurityEventsForAdmin` / `ListActivityLogsForAdmin`）**不覆写**，
两者身份为空时都显式返回 `ErrMissingActor`。“忘记传用户”曾经表现为恒空列表配 200，
监控与日志里完全不显形，因此宁可报错也不返回一个看起来正常的空结果。

## 值对象设计

### 1. Email 值对象

**代码位置**：`internal/domain/user/value_objects.go`

```go
// ValidateEmail 验证并规范化邮箱（两侧去空白）
func ValidateEmail(email string) (string, error) {
    trimmed := strings.TrimSpace(email)
    if trimmed == "" {
        return "", validationErr.NewValidationError("EMAIL_REQUIRED", "Email is required")
    }
    if len(trimmed) > MaxEmailLength {
        return "", validationErr.NewValidationError("EMAIL_TOO_LONG", "Email is too long")
    }

    addr, err := mail.ParseAddress(trimmed)
    if err != nil {
        return "", validationErr.NewValidationError("EMAIL_INVALID", "Email format is invalid")
    }

    // 本地部分保留大小写，域名部分按 RFC 5321 视为大小写无关
    at := strings.LastIndex(addr.Address, "@")
    return addr.Address[:at] + "@" + strings.ToLower(addr.Address[at+1:]), nil
}
```

**为什么不做成 `Email` 包装类型**：实体上的 `Email` 仍是 `string`。一个只带
`String()/Equals()` 的包装层没有行为收益，却会迫使仓储与 DTO 在每一处多一次拆装；
真正需要收敛的是“校验 + 归一化”这条规则，它已经是唯一的包级函数，
注册与登录都走它，因此不存在两条路径各自归一、结果不一致的风险。

**约束特征**：
- ✅ 自我验证（格式、长度、非空一次完成）
- ✅ 无副作用（不修正到“看起来能过”的另一个值）
- ✅ 错误码细分（`EMAIL_REQUIRED` / `EMAIL_TOO_LONG` / `EMAIL_INVALID`）

**使用示例**：
```go
e1, _ := ValidateEmail("Info@Example.COM")
e2, _ := ValidateEmail("  info@example.com ")
// e1 == e2 == "info@example.com"：去首尾空白 + 整体小写

n1, _ := ValidateEmail("New@Example.com")
n2, _ := ValidateEmail("new@example.com")
// n1 == n2 == "new@example.com"：大小写变体归一到同一个账号
```

> **对 RFC 5321 的有意偏离**：该规范只把域名定为大小写无关，本地部分严格来说可区分。
> 但主流邮件服务商（Google / Microsoft / Yahoo）均把完整地址当作不区分大小写处理，
> 严格区分只会造成两类损害：可用性（同一邮箱的两种写法登不进去）与安全
> （同一 mailbox 能在本系统占两个账号，提权、试用额度、封禁与审计主体全部对不上）。
>
> 代价是邮箱不再能区分大小写账号——这与现实世界一致，且存量大写本地部分已由
> 迁移 `009` 归一；真出现大小写变体共存的脏数据，那一行会被迁移跳过并保留原值，
> 需人工合并（否则撞上 UNIQUE 会让迁移整体失败）。下游若确有区分需求，
> 改动点集中在 `ValidateEmail` 一处，同时需反向执行 `009` 并重审唯一索引口径。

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

### 3. Role 值对象

**代码位置**：`internal/domain/user/role.go`

```go
type Role string

const (
    RoleUser  Role = "user"  // 默认角色，只能访问自持资源
    RoleAdmin Role = "admin" // 可跨用户检索安全事件、执行角色变更
)

func (r Role) Valid() bool   { return r == RoleUser || r == RoleAdmin }
func (r Role) String() string { return string(r) }
func (r Role) IsAdmin() bool  { return r == RoleAdmin }

// ParseRole 两侧去空白、大小写无关；非法取值返回校验错误
func ParseRole(raw string) (Role, error)
```

**为什么只做两级而不做 role-permission 关联表**：权限表一旦落地就连带需要权限缓存、
变更失效与管理界面，那是业务系统的决定，不该由脚手架替下游预设。这里的价值在于把
“是不是管理员”这个判定收敛到值对象，将来扩到多角色时只改枚举与判定方法，
端点与中间件不必重写。

**两个容易写错的点**：

- `IsAdmin()` 对空角色返回 `false`（默认拒绝）。未执行迁移的旧行、反序列化缺字段
  都会得到空角色，若空值被归一成 `admin`，一次字段丢失就把普通请求升格成了管理员请求。
- `ParseRole()` 刻意不做“空串默认 user”的隐式转换。那会让拼错的 `role=admib`
  静默变成一个普通用户，调用方以为授予了权限却什么也没发生——这类静默失败比显式报错难查。
  需要“不过滤”语义的调用方（如 `GET /admin/users?role=`）必须自己先判空，而不是依赖解析回落。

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

#### 9. UserRoleChanged（授权角色变更）

```go
type UserRoleChanged struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    ActorID   string    `json:"actor_id"`  // 执行变更的管理员
    From      string    `json:"from"`
    To        string    `json:"to"`
    Timestamp time.Time `json:"timestamp"`
}

// 角色以字符串落载荷，避免下游反序列化时依赖领域类型
func NewUserRoleChangedEvent(userID, email, actorID string, from, to Role) *UserRoleChanged
```

**触发时机**：
- 管理员通过 `PATCH /api/v1/admin/users/:id/role` 真的改变了目标角色（同值变更不发）

**设计要点**：
- `ActorID` 与 `From`/`To` 缺一不可：只有目标用户 ID 的记录无法回答“是谁提的权”，
  而管理员提权是横向移动链路上最值得回溯的一步
- `From` 必须在 `GrantRole` **之前**捕获。变更后重读 `target.Role` 会得到 `From == To`
  的自环记录，恰好把审计唯一关心的“从哪来”丢掉
- 入 `critical` 队列，审计记录状态为 `SUCCESS`，`metadata` 携带 `actor_id/from/to`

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
    EventUserProfileUpdated        EventName = "user.profile_updated"
    // 授权角色变更：仅真变更时发出，载荷带执行者与变更前后的角色
    EventUserRoleChanged EventName = "user.role_changed"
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
| `user.login_failed` | LoginFailed | 登录失败（密码错、锁定中、邮箱不存在） | AuditLog | critical |
| `user.account_locked` | AccountLocked | 连续失败达阈值触发临时锁定 | AuditLog, Email（待实现） | critical |
| `user.token_refreshed` | TokenRefreshed | Token 轮换 | ActivityLog | default |
| `user.device_sessions_evicted` | DeviceSessionsEvicted | 会话数超限淘汰最旧设备 | AuditLog | critical |
| `user.profile_updated` | UserProfileUpdated | 资料（含邮箱）更新 | AuditLog | default |
| `user.role_changed` | UserRoleChanged | 管理员提权/降权（同值变更不发） | AuditLog | critical |

`user.login_failed` 的三种 `reason` 对外不区分、对内必须区分：邮箱不存在时仍返回与密码错误
相同的文案与状态码（不泄露账号存在性），但审计侧记下 `unknown_email`——对不存在账号的
定向爆破是攻击面探测的第一手证据。载荷里的 `UserID` 在这种场景下**故意留空**：
一次未命中的尝试不该伪造一个用户身份，`audit_logs.user_id` 为 NOT NULL 但允许空串且无外键。

## 仓储接口

**代码位置**：`internal/domain/user/repository.go`

```go
// UserQuery 管理员侧的用户检索条件，分页口径与 audit.Query 共用 domain/shared
type UserQuery struct {
    Role Role         // 为空表示不按角色过滤；取值非法由 Normalize 报错而非静默忽略
    Page shared.Page
}

func (q UserQuery) Normalize() (UserQuery, error)

// UserRepository 用户仓储接口
//
// 写入方法只保留职责不重叠的三个：Create 新增、Update 整行更新、UpdateRole 单列更新。
// 早先还有个 Save 试图一口吃掉"先查再决定建还是改"，结果是每次写入多一个 SELECT，
// 且调用方无从表达自己到底在建号还是在改档，因此随三个调用点一起收敛到显式方法。
type UserRepository interface {
    // Create 新增。邮箱已被占用时应返回 ErrEmailAlreadyExists，
    // 而不是把唯一索引冲突原样抛出去（那会落到 500）
    Create(ctx context.Context, user *User) error
    FindByID(ctx context.Context, id string) (*User, error)
    FindByEmail(ctx context.Context, email string) (*User, error)
    // 错误必须随结果一起返回：吞掉它会把查重当成“邮箱未被占用”，
    // 于是本应返回 409 的重复注册变成撞唯一索引的 500
    ExistsByEmail(ctx context.Context, email string) (bool, error)
    Update(ctx context.Context, user *User) error
    // UpdateRole 只写 role + updated_at 两列。单列写而不是整行回写，是为了避开
    // 一类隐蔽的权限回升：并发登录正在推进 failed_attempts / locked_until 时，
    // 一次基于旧快照的整行 UPDATE 会把它们抹回读取时的值，被锁定的账号因此重登
    UpdateRole(ctx context.Context, userID string, role Role) error
    // List 返回当页数据与满足条件的总数（不受 limit 影响）
    List(ctx context.Context, q UserQuery) ([]*User, int64, error)
    // CountByRole 的唯一职责是把“系统里再无管理员”这条死路拦住
    CountByRole(ctx context.Context, role Role) (int64, error)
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
3. 临时锁定由 `LockedUntil` 承载（阈值可配），`Locked` 只表示管理员强制锁定
4. ID 和创建时间不可变
5. 角色取值必须落在 `user` / `admin` 枚举内，不接受“未知角色当普通用户”降级
6. 角色变更必须产生可回溯的审计（执行者 + 变更前后的值），同值变更不留痕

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
- [模板项目改造记录](模板项目改造记录.md) - 领域规则为何这样定（邮箱大小写、角色单列更新等）
- [数据库设计](../database/SCHEMA_DESIGN.md) - 聚合到表的映射
