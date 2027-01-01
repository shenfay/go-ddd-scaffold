# DDD 架构设计文档

本文档详细说明项目的领域驱动设计（DDD）架构理念和实现方式。

## 📋 目录

- [架构概述](#架构概述)
- [四层架构](#四层架构)
- [依赖规则](#依赖规则)
- [领域层设计](#领域层设计)
- [应用层设计](#应用层设计)
- [基础设施层设计](#基础设施层设计)
- [传输层设计](#传输层设计)
- [授权设计（最小 RBAC）](#授权设计最小-rbac)
- [事件驱动架构](#事件驱动架构)
- [代码组织](#代码组织)

## 架构概述

本项目采用**DDD 四层架构**，严格遵循依赖倒置原则，确保领域逻辑的独立性和可测试性。

```mermaid
graph TB
    subgraph Transport["传输层 (Transport Layer)"]
        HTTP[HTTP Handler]
        MW[Middleware]
    end
    
    subgraph Application["应用层 (Application Layer)"]
        Service[Application Service]
        DTO[DTO]
        Command[Command/Query]
    end
    
    subgraph Domain["领域层 (Domain Layer)"]
        Entity[Entity/Aggregate]
        VO[Value Object]
        DomainEvent[Domain Event]
        Bus[InProcessBus]
        RepoInterface[Repository Interface]
    end
    
    subgraph Infrastructure["基础设施层 (Infrastructure Layer)"]
        RepoImpl[Repository Implementation]
        DB[(Database)]
        Redis[(Redis)]
        Bridge[DomainToIntegrationBridge]
        TaskPub[TaskPublisher]
    end
    
    HTTP --> Service
    MW --> HTTP
    Service --> RepoInterface
    Service --> Bus
    RepoImpl -.实现.-> RepoInterface
    RepoImpl --> DB
    RepoImpl --> Redis
    Bus --> Bridge
    Bridge --> TaskPub
    TaskPub --> Asynq[(Asynq Redis)]
```

**核心原则**：
1. **领域层零依赖**：不依赖任何外部框架或基础设施
2. **依赖倒置**：高层模块定义接口，低层模块实现
3. **单向依赖**：外层依赖内层，内层不依赖外层

## 四层架构

### 1. 领域层（Domain Layer）

**位置**：`internal/domain/`

**职责**：
- 定义业务实体（Entity）和聚合根（Aggregate Root）
- 定义值对象（Value Object）
- 定义领域事件（Domain Event）
- 定义仓储接口（Repository Interface）
- 封装核心业务规则

**特点**：
- ✅ **零外部依赖**：仅依赖 Go 标准库
- ✅ **纯粹的业务逻辑**：不涉及数据库、HTTP 等技术细节
- ✅ **高度可测试**：无需 Mock 外部依赖

**示例**：
```
internal/domain/
├── user/
│   ├── entity.go           # User 聚合根
│   ├── value_objects.go    # Email, Password 值对象
│   ├── events.go           # UserRegistered, UserLoggedIn 领域事件
│   └── repository.go       # UserRepository 接口定义
├── audit/                  # 审计日志上下文（append-only）
│   ├── entity.go           # AuditLog 聚合根 + Status/Metadata，无 Update/Delete
│   ├── query.go            # Query 条件值对象与 Normalize
│   └── repository.go       # audit.Repository 端口（Save + List）
├── activity/               # 活动日志上下文（append-only，端口同上）
└── shared/
    ├── errors.go           # 通用领域错误
    └── pagination.go       # Page/TimeRange/Actions 归一规则（审计与活动共用）
```

**代码示例**：
```go
// User 聚合根
type User struct {
    ID             string
    Email          string
    Password       string    // 密码哈希
    EmailVerified  bool
    Locked         bool
    FailedAttempts int
    CreatedAt      time.Time
    UpdatedAt      time.Time
}

// NewUser 工厂方法（封装创建逻辑）
func NewUser(email, password string) (*User, error) {
    // 验证邮箱格式
    if !isValidEmail(email) {
        return nil, ErrInvalidEmail
    }
    
    // 验证密码强度
    if !isStrongPassword(password) {
        return nil, ErrWeakPassword
    }
    
    // 密码加密
    hashedPassword, err := bcrypt.GenerateFromPassword(
        []byte(password), bcrypt.DefaultCost)
    
    return &User{
        ID:             generateID(),
        Email:          email,
        Password:       string(hashedPassword),
        EmailVerified:  false,
        CreatedAt:      time.Now(),
        UpdatedAt:      time.Now(),
    }, nil
}

// VerifyPassword 领域行为
func (u *User) VerifyPassword(password string) bool {
    return bcrypt.CompareHashAndPassword(
        []byte(u.Password), []byte(password)) == nil
}
```

### 2. 应用层（Application Layer）

**位置**：`internal/app/`

**职责**：
- 编排领域对象完成用例（Use Case）
- 定义 DTO（Data Transfer Object）
- 定义 Command/Query 对象
- 协调多个聚合根的操作
- 发布领域事件

**特点**：
- ✅ **薄应用层**：仅编排逻辑，不包含业务规则
- ✅ **事务管理**：协调数据库事务
- ✅ **事件发布**：发布领域事件到事件总线

**示例**：
```
internal/app/
└── authentication/
    ├── service.go          # 认证应用服务（用例编排）
    ├── dto.go              # 请求/响应 Command
    ├── mapper.go           # DTO 与领域对象转换
    ├── ports.go            # TokenService 等出站端口（只定义抽象，不含 redis/jwt）
    └── service_test.go     # 以内存替身验证编排规则
```

> 端口定义在应用层、适配器实现在基础设施层，依赖方向严格保持 `transport → app → domain ← infra`：
> `internal/app`、`internal/domain` 均不得 import `redis`/`golang-jwt`（可用
> `go list -deps ./internal/app/... | grep -E 'redis|jwt'` 校验，应为空）。

**代码示例**：
```go
// RegisterCommand 注册命令
type RegisterCommand struct {
    Email    string
    Password string
}

// Register 用例编排
func (s *Service) Register(ctx context.Context, cmd RegisterCommand) (*AuthResponse, error) {
    // 1. 检查邮箱唯一性（应用层规则）
    if s.userRepo.ExistsByEmail(ctx, cmd.Email) {
        return nil, ErrEmailAlreadyExists
    }
    
    // 2. 创建用户（领域层负责业务规则）
    user, err := user.NewUser(cmd.Email, cmd.Password)
    if err != nil {
        return nil, err
    }
    
    // 3. 持久化（基础设施层）
    if err := s.userRepo.Create(ctx, user); err != nil {
        return nil, err
    }
    
    // 4. 登记会话并签发令牌（经应用层端口 IssueSession，具体实现位于 infra/auth）
    tokens, err := s.tokenService.IssueSession(ctx, user.ID, user.Email, DeviceSession{
        IP:         cmd.IP,
        UserAgent:  cmd.UserAgent,
        DeviceType: cmd.DeviceType,
    })
    if err != nil {
        return nil, err
    }

    // 5. 发布领域事件（同步，经过 InProcessBus）
    s.eventBus.Publish(ctx, user.NewUserRegisteredEvent(user.ID, user.Email))
    
    return &AuthResponse{
        User:         toUserDTO(user),
        AccessToken:  tokens.AccessToken,
        RefreshToken: tokens.RefreshToken,
    }, nil
}
```

### 3. 基础设施层（Infrastructure Layer）

**位置**：`internal/infra/`

**职责**：
- 实现领域层定义的接口（如 Repository）
- 数据库访问（GORM）
- Redis 缓存
- 消息队列（Event Bus）
- 外部服务集成

**特点**：
- ✅ **实现细节**：具体的技术实现
- ✅ **可替换**：更换数据库/缓存不影响领域层
- ✅ **依赖注入**：通过构造函数注入依赖

**示例**：
```
internal/infra/
├── repository/
│   ├── user.go           # UserRepository 实现
│   ├── activity_log.go   # activity.Repository 实现（ActivityLogPO + mapper + COUNT(*) OVER()）
│   └── audit_log.go      # audit.Repository 实现（同上，含按 Query 动态拼条件）
├── persistence/
│   ├── db.go             # 数据库连接
│   └── redis.go          # Redis 连接（api 与 worker 共用）
├── auth/                 # authentication.TokenService 端口适配器
│   ├── service.go        # 会话生命周期：签发/解析/撤销
│   ├── token_codec.go    # JWT 编解码与配置校验
│   ├── store.go          # Redis 会话存储（四键布局 + ZSET 索引）
│   ├── service_test.go   # miniredis 覆盖真实键结构与淘汰/过期语义
│   └── token_codec_test.go
└── messaging/
    ├── event_bus.go      # TaskPublisher（简化的 Asynq 发布器）
    ├── bridge.go         # 领域事件 → Asynq 入队
    └── queue.go          # 物理队列名换算（部署前缀的唯一来源）
```

> 仓储端口的唯一来源在领域层（`user.Repository`、`audit.Repository`、`activity.Repository`）；
> `internal/infra/repository` 不再导出同名接口，否则“接口到底该改哪一处”会有两个真相。
> 两个日志实现按 `*PO` + `ToDomain()`/`ToXPO()` 分层，GORM 类型不泄露进端口签名。

**代码示例**：
```go
// UserRepository 实现领域层定义的接口
type UserRepository struct {
    db *gorm.DB
}

// Create 实现 Repository 接口的 Create 方法
func (r *UserRepository) Create(ctx context.Context, u *user.User) error {
    // 领域对象 -> 持久化对象
    po := &UserPO{
        ID:             u.ID,
        Email:          u.Email,
        PasswordHash:   u.Password,
        EmailVerified:  u.EmailVerified,
        CreatedAt:      u.CreatedAt,
        UpdatedAt:      u.UpdatedAt,
    }
    
    return r.db.WithContext(ctx).Create(&po).Error
}

// FindByID 实现 Repository 接口的 FindByID 方法
func (r *UserRepository) FindByID(ctx context.Context, id string) (*user.User, error) {
    var po UserPO
    if err := r.db.WithContext(ctx).First(&po, "id = ?", id).Error; err != nil {
        return nil, err
    }
    
    // 持久化对象 -> 领域对象
    return &user.User{
        ID:             po.ID,
        Email:          po.Email,
        Password:       po.PasswordHash,
        EmailVerified:  po.EmailVerified,
        CreatedAt:      po.CreatedAt,
        UpdatedAt:      po.UpdatedAt,
    }, nil
}
```

### 4. 传输层（Transport Layer）

**位置**：`internal/transport/`

**职责**：
- HTTP Handler（Gin）
- Middleware（认证、日志、限流等）
- 请求验证
- 响应格式化
- Worker 任务处理

**特点**：
- ✅ **薄控制器**：仅处理 HTTP 细节，不包含业务逻辑
- ✅ **统一响应**：标准化响应格式（trace_id + timestamp）
- ✅ **错误处理**：统一错误处理中间件

**示例**：
```
internal/transport/
├── http/
│   ├── handlers/
│   │   ├── auth.go         # 认证 Handler
│   │   ├── audit_log.go    # 安全事件 / 活动轨迹查询（自持 + 管理员）
│   │   └── user.go         # AdminUserHandler，仅管理员侧能力
│   ├── middleware/
│   │   ├── auth.go         # JWT 认证中间件（只回答“你是谁”）
│   │   ├── ownership.go    # RequireOwnResource / RequireAdmin + RoleProvider / AccessDeniedRecorder 端口
│   │   ├── cors.go         # 显式白名单，不用 * 通配
│   │   ├── ratelimit.go    # 令牌桶限流
│   │   ├── security.go     # 安全响应头 / Body 大小限制
│   │   ├── prometheus.go   # 指标采集
│   │   ├── trace_id.go     # Trace ID 中间件
│   │   ├── swagger.go      # 文档挂载
│   │   └── error.go        # 错误处理中间件
│   ├── middleware.go       # 全局中间件装配
│   ├── router.go           # 路由集中注册（含 /admin 组与 requireAdminDeps 装配守卫）
│   └── response/
│       └── response.go     # 统一响应格式
└── worker/                 # 异步任务（Worker 进程）
    └── server.go           # Asynq 服务器封装与事件路由绑定
```

**代码示例**：
```go
// Register 处理用户注册（薄控制器）
func (h *AuthHandler) Register(c *gin.Context) {
    // 1. 解析请求
    var req RegisterRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        response.Error(c, validationErr.FromGinError(err))
        return
    }
    
    // 2. 转换为 Command
    cmd := authentication.RegisterCommand{
        Email:    req.Email,
        Password: req.Password,
    }
    
    // 3. 调用应用服务
    resp, err := h.service.Register(c.Request.Context(), cmd)
    if err != nil {
        response.Error(c, err)
        return
    }
    
    // 4. 返回响应
    response.Created(c, authentication.ToAuthResponse(resp))
}
```

## 依赖规则

### 依赖方向

```mermaid
graph LR
    Transport --> Application
    Application --> Domain
    Infrastructure -.实现.-> Domain
    
    style Domain fill:#90EE90
    style Application fill:#87CEEB
    style Infrastructure fill:#FFB6C1
    style Transport fill:#FFA07A
```

**规则**：
1. ✅ 传输层 → 应用层
2. ✅ 应用层 → 领域层
3. ✅ 基础设施层 → 领域层（实现接口）
4. ❌ 领域层不依赖任何外层

**端口定义在消费方**：`RoleProvider` 声明在 `transport/http/middleware/ownership.go`，
由 `app/user.Service` 实现。中间件因此不必 import `domain/user`，应用层也不必
为了一个授权判定去依赖 HTTP 类型。同理，`TokenService` 端口在 `app/authentication`，
实现在 `infra/auth`——`internal/app/**` 不得 import `redis`/`jwt` 是这条规则的机械化守卫，
由批次 5 的验收脚本以 `go list -deps` 校验。

### 依赖注入

```go
// cmd/api/main.go
func main() {
    // 1. 初始化基础设施
    db := persistence.NewDatabase(config)
    redis := persistence.NewRedis(config)
    asynqClient := asynq.NewClient(...)
    
    // 2. 初始化仓储（注入基础设施）
    userRepo := repository.NewUserRepository(db)
    
    // 3. 创建进程内事件总线 + 桥接器
    inProcessBus := events.NewInProcessBus()
    bridge := messaging.NewBridge(asynqClient, config.Asynq.Namespace)
    bridge.SubscribeTo(inProcessBus)
    
    // 4. 初始化应用服务（注入 Bus 接口）
    authService := authentication.NewService(userRepo, tokenService, inProcessBus)
    
    // 5. 初始化 Handler（注入应用服务）
    authHandler := handlers.NewAuthHandler(authService)
    userHandler := handlers.NewAdminUserHandler(userService)

    // 5.1 越权尝试记录器：403 不能只进 warn 日志，否则安全事件得靠 grep 还原
    denialRecorder := auditlog.NewDenialRecorder(auditRepo)

    // 6. 注册路由：角色来源与处理器一起注入。/admin 是无条件注册的，
    //    缺 Roles 时 gin 要到请求命中才报“nil pointer”，所以 Router.Setup()
    //    先做一轮装配守卫，缺依赖就在启动期 panic 并点名缺哪一项。
    router := transhttp.NewRouter(engine, transhttp.RouterDeps{
        AuthHandler: authHandler,
        UserHandler: userHandler,
        Roles:       userService,     // 同一实例兼任 RoleProvider
        Denials:     denialRecorder, // 可为 nil：只是不记越权审计，不影响放行判定
    })
}
```

## 领域层设计

### 聚合根（Aggregate Root）

**定义**：聚合根是聚合的入口，负责维护聚合内的一致性。

```go
// User 聚合根
type User struct {
    ID             string
    Email          string
    Password       string
    EmailVerified  bool
    Locked         bool
    FailedAttempts int
    CreatedAt      time.Time
    UpdatedAt      time.Time
}

// 聚合根行为（封装业务规则）
func (u *User) RecordFailedLogin() {
    u.FailedAttempts++
    if u.FailedAttempts >= 5 {
        u.Locked = true
    }
    u.UpdatedAt = time.Now()
}

func (u *User) ResetFailedAttempts() {
    u.FailedAttempts = 0
    u.UpdatedAt = time.Now()
}
```

### 值对象（Value Object）

**定义**：值对象通过属性值标识，无唯一标识。

```go
// Email 值对象
type Email struct {
    value string
}

func NewEmail(email string) (*Email, error) {
    if !isValidEmail(email) {
        return nil, ErrInvalidEmail
    }
    return &Email{value: strings.ToLower(email)}, nil
}

func (e *Email) String() string {
    return e.value
}
```

### 领域事件（Domain Event）

**定义**：领域事件表示领域中发生的重要事情。

```go
// UserRegistered 领域事件
type UserRegistered struct {
    UserID    string    `json:"user_id"`
    Email     string    `json:"email"`
    Timestamp time.Time `json:"timestamp"`
}

// EventName 返回事件名称
func (e *UserRegistered) EventName() string { return "user.registered" }

// OccurredAt 返回事件发生时间
func (e *UserRegistered) OccurredAt() time.Time { return e.Timestamp }
```

## 应用层设计

### 用例编排

应用层负责编排多个领域对象完成复杂的业务流程：

```go
func (s *Service) ChangePassword(ctx context.Context, cmd ChangePasswordCommand) error {
    // 1. 加载聚合根
    user, err := s.userRepo.FindByID(ctx, cmd.UserID)
    if err != nil {
        return err
    }
    
    // 2. 验证旧密码（领域行为）
    if !user.VerifyPassword(cmd.OldPassword) {
        return ErrInvalidPassword
    }
    
    // 3. 更新密码（领域行为）
    if err := user.UpdatePassword(cmd.NewPassword); err != nil {
        return err
    }
    
    // 4. 持久化
    if err := s.userRepo.Update(ctx, user); err != nil {
        return err
    }
    
    // 5. 发布领域事件
    s.eventBus.Publish(user.NewPasswordChangedEvent(user.ID))
    
    return nil
}
```

## 基础设施层设计

### 仓储实现

基础设施层实现领域层定义的接口：

```go
// 领域层定义接口
type UserRepository interface {
    FindByID(ctx context.Context, id string) (*User, error)
    Create(ctx context.Context, user *User) error
    Update(ctx context.Context, user *User) error
    Delete(ctx context.Context, id string) error
}

// 基础设施层实现
type UserRepository struct {
    db *gorm.DB
}

func (r *UserRepository) FindByID(ctx context.Context, id string) (*User, error) {
    // 实现细节...
}
```

### 对象映射

领域对象与持久化对象的转换：

```go
// 领域对象 -> 持久化对象（infra/repository/user.go）
func ToPO(u *user.User) *UserPO {
    po := &UserPO{
        ID:             u.ID,
        Email:          u.Email,
        Password:       u.Password,
        EmailVerified:  u.EmailVerified,
        Locked:         u.Locked,
        LockedUntil:    u.LockedUntil,
        FailedAttempts: u.FailedAttempts,
        Role:           u.Role.String(), // 领域侧为空时回落 DefaultRole()，列有 NOT NULL 约束
        CreatedAt:      TimeNull{Time: u.CreatedAt, Valid: true},
        UpdatedAt:      TimeNull{Time: u.UpdatedAt, Valid: true},
    }
    // ...
    return po
}

// 持久化对象 -> 领域对象
func (po *UserPO) ToDomain() *user.User {
    if po == nil {
        return nil // 仓储在部分失败时确实会返回 nil 元素，不能在此 panic
    }

    u := &user.User{
        ID:             po.ID,
        Email:          po.Email,
        Password:       po.Password,
        EmailVerified:  po.EmailVerified,
        Locked:         po.Locked,
        LockedUntil:    po.LockedUntil,
        FailedAttempts: po.FailedAttempts,
        Role:           user.Role(po.Role), // 漏一行，降权与提权就都不会从库里读回来
        CreatedAt:      createdAt,
        UpdatedAt:      updatedAt,
    }
    if u.Role == "" {
        u.Role = user.DefaultRole() // 迁移未执行到的历史行回落到最小权限角色
    }

    return u
}
```

**映射字段只能手写不能“靠反射”**：两侧结构故意不同名（可空时间 ↔ `TimeNull`、
角色 ↔ `string`），ORM 的自动映射会把差异静默变成零值。新增实体字段时必须
同时改 `ToPO` 与 `ToDomain`，集成测试里那条“提权后重读仍是 admin”就是兼做这个回归哨兵。

## 授权设计（最小 RBAC）

两级角色（`user` / `admin`）带来的分层问题不是“要不要多一张表”，而是
“授权判定到底放在哪一层、什么时刻算”。模板选定下面这套口径：

| 关注点 | 落点 | 理由 |
|--------|------|------|
| 角色取值域 | `domain/user.Role` 值对象 | 把“是不是管理员”收敛到一处，扩角色时只改枚举 |
| 单次变更合法性 | `User.GrantRole` | 属于单聚合不变量 |
| “最后一个管理员” | `app/user.Service.SetUserRole` | 需要全表计数，单聚合看不见 |
| 请求能不能进来 | `middleware.RequireAdmin` / `RequireOwnResource` | HTTP 语义（401/403）属于传输层 |
| 权限数据的来源 | `RoleProvider` 端口，由 `app/user.Service` 实现 | 接口定义在消费方，中间件不必 import 领域类型 |
| 越权尝试留痕 | `AccessDeniedRecorder` 端口 → `app/auditlog.DenialRecorder` | 端口同样定在消费方，transport 不必知道仓储存在 |

### 403 为什么要进审计表

越权尝试是账号接管的信号，只进 warn 日志的话它就跟百万行正常请求混在一起，
事后取证得靠 grep。因此两个守卫在拒绝的同时调一次 `RecordAccessDenied`，
写入 `security.admin_denied` / `security.ownership_denied` 两类动作，
可直接被 `GET /admin/security-events` 检索。

记录器有三条硬约束，少一条它自己就会变成新的故障源：

- **永不返回错误**——403 是客户端的问题，不能因为审计写失败就变成 500
- **按 (操作者, 范围, 路由) 在 60s 窗口内去重**——否则一个自动重试的前端能刷满审计表
- **路由取 `c.FullPath()` 模板而不是实际 URL**——`/users/01H...` 会把去重键撑成无上限

`Denials` 允许为 nil（脚手架的下游可以不要这条链路），但调用侧必须显式判空：
Go 里对 nil 接口调方法直接 panic，实现体的 `d == nil` 接收者保护只能兜住
“传了类型但未初始化”那一种情况。

### 为什么访问令牌里不放 role

角色写进 JWT 就被冻结成签发时刻的快照：被降权的管理员在令牌有效期内仍是管理员，
“撤销权限”变成一件做不到的事，除非额外引入撤销黑名单。因此 `RequireAdmin` 每次
**实时回查 `users.role` 列**，代价是多一次主键查询，换来的是“改完即生效”的授权语义。

### 失败路径的状态码口径

四类信号必须分开，混用会把排障方向整个带偏：

- **401**——未携带有效令牌（客户端该去重新登录）
- **403**——已认证但非管理员或非资源主人（`SYSTEM.FORBIDDEN`，同时写一条越权审计，见上节）
- **500**——角色查询失败，或守卫被脱离 `NewRouter` 单独使用时撞上 `Roles == nil`（`Authorization is not configured`）
- **启动期 panic**——挂了 `/admin` 路由却没装配 `Roles` 或 `UserHandler`（`admin routes require ...`）

后两条并存不是冗余：中间件里的 `roles == nil` 分支是最后一道防线（守卫只在走 `Router.Setup()` 时生效），
而启动期 panic 把同一类缺陷从“每个管理端请求一次 500”提前到服务根本起不来。装配缺失是部署缺陷，
不靠流量被发现才有意义。它们都不降级放行、也不伪装成登录态问题：静默放行等于开放越权面，
静默拒绝等于让下游以为 RBAC 生效了，只有显式报错能把它逼回装配处。

### 首个管理员的建立

模板**刻意不提供** `bootstrap_admin_email` 这类配置：那等于“谁先抢到那个邮箱注册谁就是管理员”，
本身就是一条提权路径。首个管理员只能由运维在受控通道里写库建立：

```sql
UPDATE users SET role = 'admin' WHERE email = 'ops@example.com';
```

之后的提权/降权都走 `PATCH /api/v1/admin/users/:id/role`，因而始终经过
“最后一个管理员”守卫并留下 `user.role_changed` 审计。

### 角色变更只有一个入口

`POST /admin/users` 的请求体**不接受** `role` 字段。一旦接受，就开出第二条提权通道，
而它绕过“最后一个管理员”守卫与 `user.role_changed` 审计事件——角色变更必须只有一个入口。
同理，执行者身份取自鉴权中间件而不是请求体：允许客户端自报 `actor` 等于能伪造审计记录。

## 事件驱动架构

### 双层事件总线模型

```mermaid
sequenceDiagram
    participant App as Application Service
    participant Bus as InProcessBus
    participant Audit as Audit Listener
    participant Activity as Activity Listener
    participant Bridge as Integration Bridge
    participant Asynq as Asynq Worker
    
    App->>Bus: Publish(UserRegistered)
    
    Bus->>Audit: Handle(UserRegistered)
    Audit->>Audit: 同步写入审计日志
    
    Bus->>Activity: Handle(UserRegistered)
    Activity->>Activity: 同步写入活动日志
    
    Bus->>Bridge: Subscribe(UserRegistered)
    Bridge->>Bridge: JSON 序列化 + 入队
    Bridge->>Asynq: Enqueue(UserRegistered)
```

**代码示例**：
```go
// 应用服务发布事件（注入 events.Bus 接口）
type Service struct {
    userRepo user.UserRepository
    eventBus events.Bus  // 进程内事件总线
}

func (s *Service) Register(ctx context.Context, cmd RegisterCommand) (*AuthResponse, error) {
    // ... 创建用户
    
    // 发布领域事件（经过 InProcessBus，同步调用所有 Listener）
    s.eventBus.Publish(ctx, user.NewUserRegisteredEvent(user.ID, user.Email))
    
    return response, nil
}

// 监听器处理事件（直接写 Repository）
type AuditLogListener struct {
    repo auditlog.Repository
}

func (l *AuditLogListener) HandleUserRegistered(ctx context.Context, evt events.DomainEvent) error {
    e := evt.(*user.UserRegistered)
    log := auditlog.NewAuditLog(
        e.EventName(),
        e.UserID,
        map[string]interface{}{
            "email": e.Email,
        },
    )
    return l.repo.Create(ctx, log)
}

// API 端组装（cmd/api/main.go）
inProcessBus := events.NewInProcessBus()
bridge := messaging.NewBridge(asynqClient, cfg.Asynq.Namespace)
bridge.SubscribeTo(inProcessBus)
authService := authentication.NewService(userRepo, tokenService, inProcessBus, m)
```

### 队列名为什么要带部署前缀

asynq 的 Redis 键形如 `asynq:{<队列名>}:pending`，而它（v0.26）没有键前缀选项，
所以队列名是唯一能把两套部署隔开的位。物理队列名由 `messaging.PhysicalQueue`
统一换算（`<asynq.namespace>:<逻辑名>`），生产端与消费端共用：

- API 侧 `bridge` 入队时用物理名；
- worker 侧 `PhysicalQueues` 把配置里的权重表换成物理名后注册，并把完整名单
  打进启动日志（`queues=...`）；
- 两边不一致不会报错，只会让任务在 Redis 里静默积压，因此宁可把名字写进日志
  也不要让人去猜。

共用一个 Redis 的多套部署（分支、环境、上一轮没退干净的进程）如果前缀相同，
就会互相消费对方的任务，表现为“事件入队成功、审计却落进了另一个库”。

配错队列名的情形在启动阶段就被 `config.Validate` 拦住：`asynq.namespace` 非空且
不含花括号/空白，`asynq.queues` 非空、每项名字合法且权重大于 0，并覆盖
`constants.AllQueues`。这一层守卫不是形式——asynq 对空表、坏名、零权重都是静默
丢弃后回落到不带前缀的裸 `default` 队列，等于主动放弃隔离。

## 代码组织

### 目录结构

```
internal/
├── domain/                    # 领域层
│   ├── user/                  # 用户聚合
│   │   ├── entity.go          # User 聚合根（含 GrantRole）
│   │   ├── role.go            # Role 值对象：Valid/IsAdmin/ParseRole，空角色默认拒绝
│   │   ├── errors.go          # ErrInvalidRole / ErrLastAdmin 哨兵（不含 HTTP 语义）
│   │   ├── value_objects.go   # 值对象
│   │   ├── events.go          # 领域事件（实现 DomainEvent 接口）
│   │   └── repository.go      # 仓储接口 + UserQuery.Normalize
│   ├── audit/                 # 审计日志上下文（append-only）
│   │   ├── entity.go          # AuditLog 聚合根：只有构造器与富化方法
│   │   ├── query.go           # Query + Normalize（分页/区间/过滤上限集中校验）
│   │   └── repository.go      # audit.Repository 端口
│   ├── activity/              # 活动日志上下文（结构同上，无 Status 列）
│   └── shared/                # 共享领域
│       ├── errors.go          # 通用领域错误
│       ├── pagination.go      # Page/TimeRange/NormalizeActions 归一规则
│       └── events/            # 事件基础设施
│           ├── domain_event.go # DomainEvent 接口 + Bus 接口
│           └── inprocess_bus.go # InProcessBus 实现
│
├── app/                       # 应用层
│   ├── authentication/        # 认证用例
│   │   ├── service.go         # 应用服务
│   │   ├── dto.go             # DTO
│   │   └── mapper.go          # 映射器
│   ├── auditlog/              # 日志查询用例（只读，安全事件的写路径在 listener 与 denial）
│   │   ├── service.go         # QueryService：强制调用者身份 + 条件归一
│   │   ├── denial.go          # DenialRecorder：403 落审计，去重 + 永不抛错
│   │   ├── dto.go             # 分页与对外视图
│   │   └── mapper.go          # 领域实体 → 响应
│   └── user/                  # 用户用例
│       ├── service.go         # 自持读写（GetUserByID / UpdateProfile）与建号
│       ├── admin.go           # ListUsers / SetUserRole / IsAdmin（兼任 RoleProvider）
│       └── dto.go             # UserDTO / AdminUserSummary / AdminUserPage
│
├── infra/                     # 基础设施层
│   ├── auth/                  # TokenService 实现：JWT 编解码 + 令牌/会话存储
│   ├── repository/            # 仓储实现（含日志表的 PO/mapper）
│   │   └── gorm.go            # NewGORMConfig：TranslateError 等公共配置唯一来源
│   ├── persistence/           # 数据库与 Redis 连接
│   └── messaging/             # 消息队列
│       ├── event_bus.go       # TaskPublisher（简化的 Asynq 发布器）
│       ├── bridge.go          # DomainToIntegrationBridge 桥接器
│       └── queue.go           # PhysicalQueue(s)：带部署前缀的物理队列名
│
├── listener/                  # 领域事件监听器
│   ├── activity_log_listener.go  # 活动日志监听器（同步写 DB）
│   └── audit_log_listener.go     # 审计日志监听器（同步写 DB）
│
└── transport/                 # 传输层
    ├── http/
    │   ├── handlers/          # HTTP Handler（audit_log.go 查询、user.go 管理端）
    │   ├── middleware/        # 中间件（ownership.go 承载 RBAC 判定与 RoleProvider）
    │   └── response/          # 响应工具
    └── worker/                # 异步任务（Worker 进程）
        └── server.go          # Asynq 服务器封装
```

## 📚 延伸阅读

- [领域模型文档](DOMAIN_MODEL.md) - 详细了解聚合根、值对象设计
- [模板项目改造记录](模板项目改造记录.md) - 分层落地的批次演进与决策依据
- [代码注释规范](../development/CODE_COMMENT_GUIDELINES.md) - 各层注释规范
