package http

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/pkg/health"
)

// RateLimits 分用途限流器集合。
//
// 由装配层依据 configs 的 rate_limit 段构造；字段为 nil 表示该桶关闭。
type RateLimits struct {
	Login    *middleware.RateLimiter
	Register *middleware.RateLimiter
}

// bucket 包装限流器；传入 nil 时 RateLimit 会返回直通中间件，便于按配置关闭
func (r *RateLimits) bucket(limiter *middleware.RateLimiter) gin.HandlerFunc {
	return middleware.RateLimit(limiter)
}

// LoginGuard 登录/刷新类高危端点的限流中间件
func (r *RateLimits) LoginGuard() gin.HandlerFunc {
	if r == nil {
		return middleware.RateLimit(nil)
	}
	return r.bucket(r.Login)
}

// RegisterGuard 注册端点的限流中间件
func (r *RateLimits) RegisterGuard() gin.HandlerFunc {
	if r == nil {
		return middleware.RateLimit(nil)
	}
	return r.bucket(r.Register)
}

// HealthDeps 探活端点的可选依赖，全部允许为 nil。
//
// 之所以做成可选：NewRouter 的既有调用方不应被强制改装配；nil 时
// /health/ready 退化为仅存活检查（进程能响应即 ready），而非假的组件全绿。
// 装配方（cmd/api）把已有的 db/redis 句柄传进来即为完整判定。
type HealthDeps struct {
	// DB 就绪检查的数据库句柄；nil 时跳过该项
	DB *gorm.DB
	// Redis 就绪检查的缓存句柄；nil 时跳过该项
	Redis *redis.Client
	// Inspector 队列巡检器；nil 时跳过队列检查
	Inspector *asynq.Inspector
	// QueueName 队列检查使用的物理队列名，必须由装配方经
	// messaging.PhysicalQueue(namespace, "default") 计算后传入：
	// pkg/health 不得反向依赖 internal，自己不拼前缀；裸写逻辑名
	// 探的是一套部署根本没在用的键，积压告警永远静默。
	QueueName string
}

// RouterDeps 路由装配依赖
type RouterDeps struct {
	AuthHandler  *handlers.AuthHandler
	AuditHandler *handlers.AuditLogHandler
	UserHandler  *handlers.AdminUserHandler
	TokenService authentication.TokenService
	RateLimits   *RateLimits
	// Health 探活端点的依赖；nil 时 /health/ready 退化为仅存活检查
	Health *HealthDeps
	// Roles 提供"当前登录者是不是管理员"的实时判定，由 app/user.Service 实现。
	// 留空时 admin 路由会直接 500（见 RequireAdmin），而不是退化成无鉴权接口。
	Roles middleware.RoleProvider
	// Denials 把越权尝试写进审计，由 app/auditlog.DenialRecorder 实现。
	// 允许为 nil：下游不关心安全事件时只记 warn，不影响状态码。
	Denials middleware.AccessDeniedRecorder
}

// Router 路由配置
type Router struct {
	engine       *gin.Engine
	authHandler  *handlers.AuthHandler
	auditHandler *handlers.AuditLogHandler
	userHandler  *handlers.AdminUserHandler
	tokenService authentication.TokenService
	rateLimits   *RateLimits
	roles        middleware.RoleProvider
	denials      middleware.AccessDeniedRecorder
	healthDeps   *HealthDeps
}

// NewRouter 创建路由器
func NewRouter(engine *gin.Engine, deps RouterDeps) *Router {
	return &Router{
		engine:       engine,
		authHandler:  deps.AuthHandler,
		auditHandler: deps.AuditHandler,
		userHandler:  deps.UserHandler,
		tokenService: deps.TokenService,
		rateLimits:   deps.RateLimits,
		roles:        deps.Roles,
		denials:      deps.Denials,
		healthDeps:   deps.Health,
	}
}

// Setup 配置所有路由
//
// 全局中间件（含 TraceID、错误处理）由 Middlewares 统一注册，此处只声明路由。
func (r *Router) Setup() {
	r.requiredDeps()

	// 健康检查：保留旧的轻量存活入口，编排器与既有脚本都在探它；
	// 完整的 liveness/readiness 探针见下方 setupHealthProbes
	r.engine.GET("/health", func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "healthy"})
	})
	r.setupHealthProbes()

	// Prometheus 指标端点
	r.engine.GET("/metrics", gin.WrapH(promhttp.Handler()))

	// API v1 路由组
	v1 := r.engine.Group("/api/v1")
	{
		r.setupAuthRoutes(v1)
		r.setupUserRoutes(v1)
		r.setupAuditRoutes(v1)
		r.setupAdminRoutes(v1)
	}

	// 注册 Swagger UI 路由（仅调试模式生效）
	middleware.RegisterSwagger(r.engine, middleware.DefaultSwaggerConfig())
}

// requiredDeps 在装配阶段把各路由组的依赖缺失抖出来。
//
// 所有业务路由组都是无条件注册的，而方法值绑定 nil 接收者不会在注册时报错——
// 装配缺陷会拖成每个请求一次 500（或 handler 内 nil 解引用 panic 被 recover 吞掉），
// 表面看像对应能力坏了，实际是启动时就没把依赖传齐。早先只守 Admin 一组，
// AuthHandler/AuditHandler/TokenService 缺失同样是静默降级，守卫面就此扩齐。
// 启动期 panic 才是对的信号：服务宁可不起，也不要带着一堆坏路由上线。
func (r *Router) requiredDeps() {
	var missing []string
	if r.authHandler == nil {
		missing = append(missing, "RouterDeps.AuthHandler")
	}
	if r.auditHandler == nil {
		missing = append(missing, "RouterDeps.AuditHandler")
	}
	if r.userHandler == nil {
		missing = append(missing, "RouterDeps.UserHandler")
	}
	if r.tokenService == nil {
		missing = append(missing, "RouterDeps.TokenService")
	}
	if r.roles == nil {
		missing = append(missing, "RouterDeps.Roles")
	}
	if len(missing) == 0 {
		return
	}

	panic("api routes require " + strings.Join(missing, " and ") +
		"; wire them in NewRouter (see cmd/api/main.go)")
}

// setupHealthProbes 接线 liveness/readiness 探活端点。
//
// health-check.sh 一直在探 /health/live 与 /health/ready，而这两个路径
// 此前并不存在（404 让脚本恒失败，文档承诺的探针落空）。实现复用
// pkg/health，依赖由 HealthDeps 可选注入：未装配（nil）时 readiness
// 退化为仅存活检查——进程能响应即 ready，不做假的组件全绿；
// 装配方（cmd/api）接入 db/redis 句柄后即为 DB+Redis+队列的完整判定。
func (r *Router) setupHealthProbes() {
	var deps HealthDeps
	if r.healthDeps != nil {
		deps = *r.healthDeps
	}

	h := health.NewHandlerWithAsynq(deps.DB, deps.Redis, deps.Inspector, "", "")
	if deps.QueueName != "" {
		h = h.WithQueueName(deps.QueueName)
	}

	r.engine.GET("/health/live", h.HandleLive)
	r.engine.GET("/health/ready", h.HandleReady)
}

// jwtAuth 构造访问令牌校验中间件。
//
// 三组受保护路由共用同一个构造函数：校验策略（签名、issuer、会话存活强校验）
// 一旦需要在多处分别构造，很容易只改一处而让某条路由悄悄退回弱校验。
func (r *Router) jwtAuth() gin.HandlerFunc {
	return middleware.JWTAuthMiddleware(middleware.JWTAuthConfig{
		TokenService: r.tokenService,
	})
}

// setupAuthRoutes 配置认证相关路由
func (r *Router) setupAuthRoutes(v1 *gin.RouterGroup) {
	auth := v1.Group("/auth")
	authMiddleware := r.jwtAuth()
	{
		// 公开路由：按端点风险等级分桶限流
		auth.POST("/register", r.rateLimits.RegisterGuard(), r.authHandler.Register)
		auth.POST("/login", r.rateLimits.LoginGuard(), r.authHandler.Login)
		// 刷新接口同样可被用于令牌爆破，沿用登录桶
		auth.POST("/refresh", r.rateLimits.LoginGuard(), r.authHandler.RefreshToken)

		// 需要认证的路由
		auth.POST("/logout", authMiddleware, r.authHandler.Logout)
		auth.GET("/me", authMiddleware, r.authHandler.GetCurrentUser)
		auth.GET("/devices", authMiddleware, r.authHandler.GetUserDevices)
		auth.DELETE("/devices/:id", authMiddleware, r.authHandler.RevokeDevice)
		auth.POST("/logout-all", authMiddleware, r.authHandler.LogoutAllDevices)
	}
}

// setupAuditRoutes 配置审计与活动日志查询路由
//
// 只开放自持查询（当前登录者自己的记录），身份由 JWT 中间件提供，路径上不给 userId 参数：
// 审计记录含登录失败与账号锁定，一旦能指定他人 ID，等于把账号安全态势开放越权读取。
// 跨用户检索在批次 6 随 RBAC 一起开放，但并非只靠现有查询能力：它走 QueryService
// 单独的 ListSecurityEventsForAdmin / ListActivityForAdmin（不覆写 UserID 但仍要求
// 执行者身份）与专用的 admin handler，普通端点无法借助它们越界读他人记录。
func (r *Router) setupAuditRoutes(v1 *gin.RouterGroup) {
	auth := v1.Group("/auth")
	authMiddleware := r.jwtAuth()
	{
		auth.GET("/security-events", authMiddleware, r.auditHandler.ListSecurityEvents)
		auth.GET("/activity-logs", authMiddleware, r.auditHandler.ListActivityLogs)
	}
}

// setupAdminRoutes 配置管理端路由
//
// 两道中间件缺一不可：jwtAuth 只回答"你是谁"，RequireAdmin 才回答"你能不能进来"。
// 角色判定放在中间件而不是 handler 参数里，是为了让新增管理端点默认继承这道防线；
// 靠每个 handler 各自记得查角色，漏一个就是一个静默的越权面。
func (r *Router) setupAdminRoutes(v1 *gin.RouterGroup) {
	admin := v1.Group("/admin")
	admin.Use(r.jwtAuth())
	admin.Use(middleware.RequireAdmin(r.roles, r.denials))
	{
		admin.GET("/users", r.userHandler.ListUsers)
		admin.POST("/users", r.userHandler.CreateUser)
		admin.PATCH("/users/:id/role", r.userHandler.SetUserRole)
		admin.GET("/security-events", r.auditHandler.ListSecurityEventsForAdmin)
		admin.GET("/activity-logs", r.auditHandler.ListActivityLogsForAdmin)
	}
}

// setupUserRoutes 配置用户相关路由
func (r *Router) setupUserRoutes(v1 *gin.RouterGroup) {
	users := v1.Group("/users")
	users.Use(r.jwtAuth())
	{
		// 用户详情包含邮箱等个人信息，限定只能读取自己的记录；
		// 接入 RBAC 后管理员可代查（运维排障场景），防线由 roles 提供
		users.GET("/:id", middleware.RequireOwnResource("id", r.roles, r.denials), r.authHandler.GetUserByID)
	}
}
