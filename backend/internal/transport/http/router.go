package http

import (
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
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

// RouterDeps 路由装配依赖
type RouterDeps struct {
	AuthHandler  *handlers.AuthHandler
	TokenService authentication.TokenService
	RateLimits   *RateLimits
}

// Router 路由配置
type Router struct {
	engine       *gin.Engine
	authHandler  *handlers.AuthHandler
	tokenService authentication.TokenService
	rateLimits   *RateLimits
}

// NewRouter 创建路由器
func NewRouter(engine *gin.Engine, deps RouterDeps) *Router {
	return &Router{
		engine:       engine,
		authHandler:  deps.AuthHandler,
		tokenService: deps.TokenService,
		rateLimits:   deps.RateLimits,
	}
}

// Setup 配置所有路由
//
// 全局中间件（含 TraceID、错误处理）由 Middlewares 统一注册，此处只声明路由。
func (r *Router) Setup() {
	// 健康检查
	r.engine.GET("/health", func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "healthy"})
	})

	// Prometheus 指标端点
	r.engine.GET("/metrics", gin.WrapH(promhttp.Handler()))

	// API v1 路由组
	v1 := r.engine.Group("/api/v1")
	{
		r.setupAuthRoutes(v1)
		r.setupUserRoutes(v1)
	}

	// 注册 Swagger UI 路由（仅调试模式生效）
	middleware.RegisterSwagger(r.engine, middleware.DefaultSwaggerConfig())
}

// setupAuthRoutes 配置认证相关路由
func (r *Router) setupAuthRoutes(v1 *gin.RouterGroup) {
	auth := v1.Group("/auth")
	authMiddleware := middleware.JWTAuthMiddleware(middleware.JWTAuthConfig{
		TokenService: r.tokenService,
	})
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

// setupUserRoutes 配置用户相关路由
func (r *Router) setupUserRoutes(v1 *gin.RouterGroup) {
	users := v1.Group("/users")
	users.Use(middleware.JWTAuthMiddleware(middleware.JWTAuthConfig{
		TokenService: r.tokenService,
	}))
	{
		// 用户详情包含邮箱等个人信息，限定只能读取自己的记录
		users.GET("/:id", middleware.RequireOwnResource("id"), r.authHandler.GetUserByID)
	}
}
