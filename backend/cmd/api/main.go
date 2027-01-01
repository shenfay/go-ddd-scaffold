package main

import (
	"context"
	"database/sql"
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
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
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
	// 退出码统一在全部 defer 跑完后再生效：os.Exit 不执行 defer，而运行期致命错误
	// （监听端口失败、优雅关闭超时）又必须反映到退出码上，supervisor 靠它判断是否重启。
	// 本 defer 在其余 defer 之前注册，按 LIFO 最后执行，因此 pkglogger.Close /
	// redisClient.Close / asynqClient.Close / sqlDB.Close 都已落定才真正退出。
	// 启动期（资源还没分配）的致命错误仍保留 log.Fatalf，那时无收尾可做。
	exitCode := 0
	defer func() {
		if exitCode != 0 {
			os.Exit(exitCode)
		}
	}()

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
	// monitorCtx 专门用来停掉连接池监控 goroutine：没有停止通道时它是 `for range ticker.C`，
	// 永不退出且始终持有 *sql.DB，关闭时反而把已释放的连接池踩一遍
	monitorCtx, stopPoolMonitor := context.WithCancel(context.Background())
	defer stopPoolMonitor()

	db, sqlDB, err := initDatabase(monitorCtx, cfg.Database, m)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	// 与 worker 对称：gorm 的 Close 不等于连接池释放，必须显式关掉 *sql.DB
	defer func() {
		if err := sqlDB.Close(); err != nil {
			pkglogger.Warnw("Failed to close database connection pool", "error", err.Error())
		}
	}()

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
	// 队列巡检器只读不写，供 /health/ready 判断 default 队列是否积压；
	// 与 asynqClient 同一 Redis 实例口径，凭据沿用 redis 段
	asynqInspector := asynq.NewInspector(asynq.RedisClientOpt{
		Addr:     cfg.Asynq.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	defer asynqInspector.Close()

	apiRouter := transhttp.NewRouter(engine, transhttp.RouterDeps{
		AuthHandler:  authHandler,
		AuditHandler: auditHandler,
		UserHandler:  userHandler,
		TokenService: tokenService,
		RateLimits:   limiters.routerLimits(),
		Roles:        userService,
		Denials:      denialRecorder,
		// 物理队列名必须由装配方换算：pkg/health 不得 import internal，
		// 裸写逻辑名探的是本部署根本没在用的键，积压告警永远静默
		Health: &transhttp.HealthDeps{
			DB:        db,
			Redis:     redisClient,
			Inspector: asynqInspector,
			QueueName: messaging.PhysicalQueue(cfg.Asynq.Namespace, constants.QueueDefault),
		},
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
	// 运行期失败经 srvErr 回 main：在 goroutine 里 log.Fatalf 等于直接 os.Exit(2)，
	// 跳过 main 里全部 defer（日志不落盘、连接池不关），而"端口被占"恰恰是最常见的启动失败
	srvErr := make(chan error, 1)
	go func() {
		log.Printf("Starting server on port %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErr <- err
		}
	}()

	// 17. 等待中断信号，或等 HTTP 服务自己跑失败
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-quit:
		log.Println("Received signal:", sig.String())
	case err := <-srvErr:
		pkglogger.Errorw("HTTP server stopped unexpectedly", "error", err.Error())
		exitCode = 1
	}

	log.Println("Shutting down server...")

	// 18. 优雅关闭（先停止接收新请求，再释放后台资源）
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		// 超时时仍有连接未排空：后面的 defer 会统一释放监听与连接池，
		// 这里只记录并置退出码，不再 Fatalf——那会让收尾全部落空
		pkglogger.Errorw("Server forced to shutdown", "error", err.Error())
		exitCode = 1
	}

	log.Println("Server stopped gracefully")
}

// ginMode 将配置的 server.mode 映射为 gin 运行模式
//
// 未知取值落到 Release 而不是 Debug：Debug 模式下 gin 会打印完整路由表与请求细节，
// 而本服务 Swagger 的开关就是 Debug 模式——一个配置笔误（如写成 "Production"）
// 就会把接口清单整体暴露到公网，这类 fail-open 默认值必须反过来。
func ginMode(mode string) string {
	switch mode {
	case "debug":
		return gin.DebugMode
	case "test":
		return gin.TestMode
	case "release":
		return gin.ReleaseMode
	default:
		pkglogger.Warnw(`unknown server.mode, falling back to release`, "mode", mode)
		return gin.ReleaseMode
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

// initDatabase 初始化数据库连接，并回传 *sql.DB 供退出时释放连接池。
//
// ctx 只用于停掉连接池监控 goroutine：没有停止通道时它是 `for range ticker.C`，
// 永不退出且始终持有 *sql.DB，连接池被关掉后它仍在 Stats()（database/sql 对已关库
// 返回零值统计且不报错），于是监控面板上留下"健康但恒零"的假信号。
func initDatabase(ctx context.Context, cfg config.DatabaseConfig, m *metrics.Metrics) (*gorm.DB, *sql.DB, error) {
	db, err := gorm.Open(postgres.Open(cfg.DSN()), repository.NewGORMConfig(nil))
	if err != nil {
		return nil, nil, err
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, err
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
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					stats := sqlDB.Stats()
					m.UpdateDBConnections(stats.OpenConnections, stats.MaxOpenConnections)
				}
			}
		}()
	}

	log.Println("Database connection established")
	return db, sqlDB, nil
}
