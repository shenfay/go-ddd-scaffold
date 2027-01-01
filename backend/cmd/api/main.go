package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appuser "github.com/shenfay/go-ddd-scaffold/internal/app/user"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/auth"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/messaging"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/persistence"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	transhttp "github.com/shenfay/go-ddd-scaffold/internal/transport/http"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	pkglogger "github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"

	// 导入生成的 Swagger 文档
	_ "github.com/shenfay/go-ddd-scaffold/api/swagger"
)

// @title           Go DDD Scaffold API
// @version         1.0
// @description     生产级 DDD 脚手架项目的 API 文档，包含用户认证、事件驱动等核心功能。
// @termsOfService  http://swagger.io/terms/

// @contact.name   API Support
// @contact.url    http://www.github.com/shenfay/go-ddd-scaffold
// @contact.email  support@example.com

// @license.name   MIT
// @license.url    https://opensource.org/licenses/MIT

// @host      localhost:8080
// @BasePath  /api/v1

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description 使用 JWT Token，格式：Bearer {token}

func main() {
	// 1. 加载配置（环境由 APP_ENV 决定）
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	// 2. 初始化日志系统（level/format/output 三项均由配置下发）
	if err := pkglogger.Init(cfg.Logger.ToLoggerConfig()); err != nil {
		log.Fatalf("Failed to initialize logger: %v", err)
	}
	defer pkglogger.Close() // 优雅关闭，确保所有日志写入磁盘

	pkglogger.Info("Starting application initialization...")

	// 3. 初始化 Prometheus 指标
	m := metrics.NewMetrics(prometheus.DefaultRegisterer)
	pkglogger.Info("✓ Prometheus metrics initialized")

	// 4. 初始化数据库
	db, err := initDatabase(cfg.Database, m)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	// 5. 初始化 Redis
	redisClient, err := persistence.NewRedis(persistence.RedisConfig{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
		PoolSize: cfg.Redis.PoolSize,
	})
	if err != nil {
		log.Fatalf("Failed to connect to Redis: %v", err)
	}
	pkglogger.Info("✓ Redis connection established")
	defer func() {
		if err := redisClient.Close(); err != nil {
			pkglogger.Warnw("Failed to close Redis client", "error", err.Error())
		}
	}()

	// 6. 初始化 Asynq Client
	// 队列与业务缓存默认同一 Redis 实例（docker-compose 即如此），
	// 因此只单独下发 asynq.addr，密码与库号沿用 redis 段；
	// 要把队列拆到独立实例，得先给 asynq 段补 password/db，否则会拿错凭据
	asynqClient := asynq.NewClient(asynq.RedisClientOpt{
		Addr:     cfg.Asynq.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	defer asynqClient.Close()

	pkglogger.Info("✓ Asynq client initialized")

	// 7. 创建进程内事件总线 + 桥接器
	inProcessBus := events.NewInProcessBus()

	bridge := messaging.NewBridge(asynqClient, cfg.Asynq.Namespace)
	bridge.SubscribeTo(inProcessBus)
	pkglogger.Info("✓ InProcessBus and Bridge initialized")

	// 8. 初始化服务依赖：令牌服务下沉到 infra/auth，应用层只看到端口
	userRepo := repository.NewUserRepository(db)
	tokenService, err := auth.NewService(redisClient, auth.Config{
		JWTSecret:        cfg.JWT.Secret,
		Issuer:           cfg.JWT.Issuer,
		AccessTTL:        cfg.JWT.AccessExpire,
		RefreshTTL:       cfg.JWT.RefreshExpire,
		MaxDevices:       cfg.Auth.MaxDevicesPerUser,
		AutoRevokeOldest: cfg.Auth.AutoRevokeOldest,
		// 撤销时效权衡：默认 false，访问令牌只做无状态校验
		EnforceSessionAlive: cfg.Auth.EnforceSessionAlive,
	})
	if err != nil {
		log.Fatalf("Failed to initialize token service: %v", err)
	}
	authService := authentication.NewService(
		userRepo,
		tokenService,
		inProcessBus,
		m,
		authentication.LockoutPolicy{
			MaxFailedAttempts: cfg.Auth.MaxFailedAttempts,
			LockoutDuration:   cfg.Auth.LockoutDuration,
		},
	)

	// 9. 创建认证 Handler
	authHandler := handlers.NewAuthHandler(authService)

	// 9.1 审计与活动日志查询：写入在 worker 侧的 listener 完成，api 进程只读。
	// 仓储构造与 cmd/worker 有 3–4 行重复，属批次 8 bootstrap 抽取范围；
	// 目前只有一个调用方，提前抽象只会把装配约定猜错。
	auditRepo := repository.NewAuditLogRepository(db)
	auditQuery := auditlog.NewQueryService(
		auditRepo,
		repository.NewActivityLogRepository(db),
	)
	auditHandler := handlers.NewAuditLogHandler(auditQuery)

	// 9.1.1 越权尝试记录器：403 只进 warn 的话，安全事件就得到日志里 grep。
	// 记录失败不阻断请求，因此这里无需处理错误。
	denialRecorder := auditlog.NewDenialRecorder(auditRepo)

	// 9.2 用户应用服务：管理员端接口的业务入口，同时充当 RequireAdmin 的角色来源。
	// 角色判定必须回查数据库而非信任 JWT 声明，所以这里注入的是服务本身而不是令牌快照。
	userService := appuser.NewService(userRepo, inProcessBus)
	userHandler := handlers.NewAdminUserHandler(userService)

	// 10. 设置 Gin 模式
	gin.SetMode(ginMode(cfg.Server.Mode))

	// 11. 创建路由引擎
	engine := gin.New()

	// 12. 构造限流器（全局限流 + 登录/注册独立桶）
	limiters := buildRateLimiters(cfg.RateLimit)
	defer limiters.stopAll()

	// 13. 注册全局中间件（唯一顺序入口）
	transhttp.Middlewares(engine, m, transhttp.MiddlewareConfig{
		CORS:           toMiddlewareCORS(cfg.CORS),
		RateLimit:      limiters.general,
		TrustedProxies: cfg.Server.TrustedProxies,
		MaxBodySize:    cfg.Server.MaxBodySize,
	})

	// 14. 创建并配置路由器
	apiRouter := transhttp.NewRouter(engine, transhttp.RouterDeps{
		AuthHandler:  authHandler,
		AuditHandler: auditHandler,
		UserHandler:  userHandler,
		TokenService: tokenService,
		RateLimits:   limiters.routerLimits(),
		Roles:        userService,
		Denials:      denialRecorder,
	})
	apiRouter.Setup()

	// 15. 创建 HTTP 服务器
	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:      engine,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		IdleTimeout:  cfg.Server.IdleTimeout,
	}

	// 16. 在 goroutine 中启动服务器
	go func() {
		log.Printf("Starting server on port %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	// 17. 等待中断信号
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")

	// 18. 优雅关闭（先停止接收新请求，再释放后台资源）
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}

	log.Println("Server stopped gracefully")
}

// ginMode 将配置的 server.mode 映射为 gin 运行模式
func ginMode(mode string) string {
	switch mode {
	case "release":
		return gin.ReleaseMode
	case "test":
		return gin.TestMode
	default:
		return gin.DebugMode
	}
}

// rateLimiters 各用途限流器；字段为 nil 表示对应限流关闭
type rateLimiters struct {
	general  *middleware.RateLimiter
	login    *middleware.RateLimiter
	register *middleware.RateLimiter
}

// buildRateLimiters 依据 rate_limit 配置构造限流器；enabled=false 时统一返回 nil
func buildRateLimiters(cfg config.RateLimitConfig) *rateLimiters {
	if !cfg.Enabled {
		pkglogger.Warn("Rate limiting is disabled (rate_limit.enabled=false)")
		return &rateLimiters{}
	}

	newBucket := func(bucket config.RateLimitBucket) *middleware.RateLimiter {
		return middleware.NewRateLimiter(middleware.RateLimitSettings{
			RequestsPerMinute: bucket.Rate,
			Burst:             bucket.Burst,
			IdleExpiry:        cfg.Cleanup.IdleExpiry,
			CleanupInterval:   cfg.Cleanup.Interval,
		})
	}

	return &rateLimiters{
		general:  newBucket(cfg.General),
		login:    newBucket(cfg.Login),
		register: newBucket(cfg.Register),
	}
}

// routerLimits 提供给路由层的分端点限流桶
func (r *rateLimiters) routerLimits() *transhttp.RateLimits {
	return &transhttp.RateLimits{
		Login:    r.login,
		Register: r.register,
	}
}

// stopAll 停止各限流器的后台回收协程
func (r *rateLimiters) stopAll() {
	for _, rl := range []*middleware.RateLimiter{r.general, r.login, r.register} {
		if rl != nil {
			rl.Stop()
		}
	}
}

// toMiddlewareCORS 将 infra 配置映射为中间件参数，避免 transport 层反向依赖 config 包
func toMiddlewareCORS(cfg config.CORSConfig) middleware.CORSConfig {
	return middleware.CORSConfig{
		AllowedOrigins:   cfg.AllowedOrigins,
		AllowedMethods:   cfg.AllowedMethods,
		AllowedHeaders:   cfg.AllowedHeaders,
		AllowCredentials: cfg.AllowCredentials,
		MaxAge:           cfg.MaxAge,
	}
}

// initDatabase 初始化数据库连接
func initDatabase(cfg config.DatabaseConfig, m *metrics.Metrics) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(cfg.DSN()), repository.NewGORMConfig(nil))
	if err != nil {
		return nil, err
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}

	// 设置连接池参数
	sqlDB.SetMaxOpenConns(cfg.MaxOpenConns)
	sqlDB.SetMaxIdleConns(cfg.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(cfg.ConnMaxLifetime)

	// 启动连接池监控
	if m != nil {
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for range ticker.C {
				stats := sqlDB.Stats()
				m.UpdateDBConnections(stats.OpenConnections, stats.MaxOpenConnections)
			}
		}()
	}

	log.Println("Database connection established")
	return db, nil
}
