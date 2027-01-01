package integration_test

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/suite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appuser "github.com/shenfay/go-ddd-scaffold/internal/app/user"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/auth"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	"github.com/shenfay/go-ddd-scaffold/internal/listener"
	transhttp "github.com/shenfay/go-ddd-scaffold/internal/transport/http"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"
)

// AuthIntegrationSuite 认证集成测试套件
type AuthIntegrationSuite struct {
	suite.Suite
	cfg          *config.Config
	db           *gorm.DB
	redis        *redis.Client
	asynqClient  *asynq.Client
	router       *gin.Engine
	authService  *authentication.Service
	tokenService authentication.TokenService
	bus          *events.InProcessBus
	auditRepo    audit.Repository
	activityRepo activity.Repository
	auditHandler *handlers.AuditLogHandler
	userSvc      *appuser.Service
	metrics      *metrics.Metrics
}

// SetupSuite 在测试套件开始前执行一次
func (s *AuthIntegrationSuite) SetupSuite() {
	// 设置 Gin 为测试模式
	gin.SetMode(gin.TestMode)

	// 加载配置。
	//
	// 注意 config 的配置文件路径是相对工作目录解析的，而 go test 的工作目录是本包目录，
	// 因此这里的 LoadWithEnv("test") 读不到 backend/configs/test.yaml，
	// 会因 jwt.secret 为空而报错并走下面的内联兜底。兜底配置才是本套件真正生效的配置。
	// 把"配置文件与工作目录解耦"的统一化（含 APP_/TEST_ 两套环境变量口径）归入批次 9 的测试基建整理。
	cfg, err := config.LoadWithEnv("test")
	if err != nil {
		cfg = &config.Config{
			Database: config.DatabaseConfig{
				Host:            getEnv("TEST_DB_HOST", "localhost"),
				Port:            getEnvInt("TEST_DB_PORT", 5432),
				Name:            getEnv("TEST_DB_NAME", "go_ddd_scaffold_test"),
				User:            getEnv("TEST_DB_USER", "postgres"),
				Password:        getEnv("TEST_DB_PASSWORD", "postgres"),
				SSLMode:         "disable",
				MaxOpenConns:    10,
				MaxIdleConns:    5,
				ConnMaxLifetime: 5 * time.Minute,
			},
			Redis: config.RedisConfig{
				Addr:     getEnv("TEST_REDIS_ADDR", "localhost:6379"),
				Password: "",
				DB:       15, // 使用 DB 15 用于测试，避免污染生产数据
			},
			JWT: config.JWTConfig{
				Secret:        "test-secret-key-not-for-production",
				AccessExpire:  30 * time.Minute,
				RefreshExpire: 7 * 24 * time.Hour,
				Issuer:        "go-ddd-scaffold-test",
			},
		}
	}

	// 初始化数据库
	s.initDatabase(cfg.Database)

	// 初始化 Redis
	s.initRedis(cfg.Redis)

	// 初始化 Asynq Client
	s.initAsynqClient(cfg.Redis)

	// 初始化服务
	s.cfg = cfg
	s.initServices(cfg)

	// 初始化路由
	s.initRouter()
}

// SetupTest 在每个测试开始前执行
func (s *AuthIntegrationSuite) SetupTest() {
	// 清理测试数据
	s.cleanupTestData()
}

// TearDownSuite 在测试套件结束后执行
func (s *AuthIntegrationSuite) TearDownSuite() {
	// 关闭数据库连接
	sqlDB, _ := s.db.DB()
	sqlDB.Close()

	// 关闭 Redis 连接
	s.redis.Close()

	// 关闭 Asynq Client
	if s.asynqClient != nil {
		s.asynqClient.Close()
	}
}

// initDatabase 初始化数据库
func (s *AuthIntegrationSuite) initDatabase(cfg config.DatabaseConfig) {
	dsn := cfg.DSN()
	db, err := gorm.Open(postgres.Open(dsn), repository.NewGORMConfig(logger.Default.LogMode(logger.Silent)))
	s.Require().NoError(err, "Failed to connect to database")

	// 自动迁移表结构：审计与活动日志表一并建好，让日志查询用例不依赖迁移脚本执行顺序
	err = db.AutoMigrate(&repository.UserPO{}, &repository.AuditLogPO{}, &repository.ActivityLogPO{})
	s.Require().NoError(err, "Failed to migrate database")

	s.db = db
}

// initRedis 初始化 Redis
func (s *AuthIntegrationSuite) initRedis(cfg config.RedisConfig) {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
		PoolSize: 10,
	})

	// 测试连接
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := client.Ping(ctx).Err()
	s.Require().NoError(err, "Failed to connect to Redis")

	s.redis = client
}

// initAsynqClient 初始化 Asynq Client
func (s *AuthIntegrationSuite) initAsynqClient(cfg config.RedisConfig) {
	client := asynq.NewClient(asynq.RedisClientOpt{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})

	s.asynqClient = client
}

// initServices 初始化服务
func (s *AuthIntegrationSuite) initServices(cfg *config.Config) {
	userRepo := repository.NewUserRepository(s.db)
	tokenService, err := auth.NewService(s.redis, auth.Config{
		JWTSecret:           cfg.JWT.Secret,
		Issuer:              cfg.JWT.Issuer,
		AccessTTL:           cfg.JWT.AccessExpire,
		RefreshTTL:          cfg.JWT.RefreshExpire,
		MaxDevices:          cfg.Auth.MaxDevicesPerUser,
		AutoRevokeOldest:    cfg.Auth.AutoRevokeOldest,
		EnforceSessionAlive: cfg.Auth.EnforceSessionAlive,
	})
	s.Require().NoError(err, "Failed to initialize token service")
	s.tokenService = tokenService

	// 审计/活动日志仓储与查询服务：装配方式与 cmd/api 保持一致
	auditRepo := repository.NewAuditLogRepository(s.db)
	activityRepo := repository.NewActivityLogRepository(s.db)
	s.auditRepo = auditRepo
	s.activityRepo = activityRepo
	s.auditHandler = handlers.NewAuditLogHandler(auditlog.NewQueryService(auditRepo, activityRepo))

	// 事件总线：生产链路是 bus → bridge → Asynq → worker 里的 listener。
	// 测试不起 worker，改为把同一批 listener 直接挂到进程内总线，
	// 于是“HTTP 请求 → 领域事件 → 日志落库 → 查询端点”整条链路仍然是真的。
	s.bus = events.NewInProcessBus()
	subscribeLogListeners(s.bus, auditRepo, activityRepo)

	// 用户应用服务同时充当 RequireAdmin 的角色来源，与 cmd/api 的装配一致
	s.userSvc = appuser.NewService(userRepo, s.bus)

	registry := prometheus.NewRegistry() // 创建独立的 Prometheus 注册表
	s.metrics = metrics.NewMetrics(registry)
	s.authService = authentication.NewService(
		userRepo,
		tokenService,
		s.bus,
		s.metrics,
		authentication.LockoutPolicy{
			MaxFailedAttempts: cfg.Auth.MaxFailedAttempts,
			LockoutDuration:   cfg.Auth.LockoutDuration,
		},
	)
}

// subscribeLogListeners 按 cmd/worker 的事件绑定表挂载监听器。
//
// 绑定关系与生产保持一份，否则测试里“事件被处理了”并不代表 worker 也会处理。
func subscribeLogListeners(bus *events.InProcessBus, auditRepo audit.Repository, activityRepo activity.Repository) {
	auditListener := listener.NewAuditLogListener(auditRepo)
	activityListener := listener.NewActivityLogListener(activityRepo)

	bus.Subscribe(string(constants.EventUserRegistered), activityListener.HandleUserRegistered)
	bus.Subscribe(string(constants.EventUserLoggedIn), fanOut(
		auditListener.HandleUserLoggedIn,
		activityListener.HandleUserLoggedIn,
	))
	bus.Subscribe(string(constants.EventUserLoginFailed), auditListener.HandleLoginFailed)
	bus.Subscribe(string(constants.EventUserAccountLocked), auditListener.HandleAccountLocked)
	bus.Subscribe(string(constants.EventUserLoggedOut), activityListener.HandleUserLoggedOut)
	bus.Subscribe(string(constants.EventUserTokenRefreshed), activityListener.HandleTokenRefreshed)
	bus.Subscribe(string(constants.EventUserDeviceSessionsEvicted), auditListener.HandleDeviceSessionsEvicted)
	bus.Subscribe(string(constants.EventUserProfileUpdated), auditListener.HandleUserProfileUpdated)
	bus.Subscribe(string(constants.EventUserRoleChanged), auditListener.HandleUserRoleChanged)
}

// fanOut 把同一事件依次交给多个监听器；任一失败即返回错误，与 worker 侧语义一致
func fanOut(handlers ...events.Handler) events.Handler {
	return func(ctx context.Context, evt events.DomainEvent) error {
		for _, handle := range handlers {
			if err := handle(ctx, evt); err != nil {
				return err
			}
		}

		return nil
	}
}

// initRouter 初始化路由
//
// 全局中间件与生产入口保持一致：handler 统一把错误交给 c.Errors，
// 由 ErrorHandling 渲染，测试若少装这一环就拿不到错误响应体。
func (s *AuthIntegrationSuite) initRouter() {
	gin.SetMode(gin.TestMode)
	router := gin.New()

	transhttp.Middlewares(router, s.metrics, transhttp.MiddlewareConfig{
		CORS: middleware.CORSConfig{
			AllowedOrigins: []string{"http://localhost:3000"},
			AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
			AllowedHeaders: []string{"Authorization", "Content-Type"},
			MaxAge:         300,
		},
		// 测试不做限流，避免用例间相互消耗令牌桶
		RateLimit:      nil,
		TrustedProxies: nil,
		MaxBodySize:    1 << 20,
	})

	// 创建 Handler
	authHandler := handlers.NewAuthHandler(s.authService)

	// 使用 Router 集中注册路由
	apiRouter := transhttp.NewRouter(router, transhttp.RouterDeps{
		AuthHandler:  authHandler,
		AuditHandler: s.auditHandler,
		UserHandler:  handlers.NewAdminUserHandler(s.userSvc),
		TokenService: s.tokenService,
		RateLimits:   nil,
		Roles:        s.userSvc,
	})
	apiRouter.Setup()

	s.router = router
}

// cleanupTestData 清理测试数据
func (s *AuthIntegrationSuite) cleanupTestData() {
	// 删除所有用户数据
	s.db.Exec("DELETE FROM users")
	// 日志表同样按用例会话清理，否则上一用例留下的记录会让分页断言假性失败
	s.db.Exec("DELETE FROM audit_logs")
	s.db.Exec("DELETE FROM activity_logs")

	// 清理 Redis 测试数据
	s.redis.FlushDB(context.Background())
}

// getEnv 获取环境变量，如果不存在则返回默认值
func getEnv(key, defaultValue string) string {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	return value
}

// getEnvInt 获取整型环境变量。端口可覆盖是必需的：本机 5432 已被别的实例占用时，
// 写死的默认值会让集成测试没有任何办法指向真正的测试库。
func getEnvInt(key string, defaultValue int) int {
	raw := os.Getenv(key)
	if raw == "" {
		return defaultValue
	}

	value, err := strconv.Atoi(raw)
	if err != nil {
		return defaultValue
	}

	return value
}
