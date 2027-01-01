package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/hibiken/asynq"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/messaging"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/persistence"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	"github.com/shenfay/go-ddd-scaffold/internal/listener"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// eventBinding 单个领域事件的处理契约：反序列化类型 + 处理链路
//
// 把"任务名 → 事件结构体 → handler"三者在同一张表里声明，
// 避免出现注册了任务却漏登记类型、或把事件绑到错误 handler 这类静默错配。
type eventBinding struct {
	name     constants.EventName
	newEvent func() events.DomainEvent
	handler  events.Handler
}

// buildEventBindings 组装事件处理表
func buildEventBindings(
	auditLogListener *listener.AuditLogListener,
	activityLogListener *listener.ActivityLogListener,
) []eventBinding {
	return []eventBinding{
		{constants.EventUserRegistered, func() events.DomainEvent { return &user.UserRegistered{} },
			activityLogListener.HandleUserRegistered},
		{constants.EventUserLoggedIn, func() events.DomainEvent { return &user.UserLoggedIn{} },
			fanOut(auditLogListener.HandleUserLoggedIn, activityLogListener.HandleUserLoggedIn)},
		{constants.EventUserLoginFailed, func() events.DomainEvent { return &user.LoginFailed{} },
			auditLogListener.HandleLoginFailed},
		{constants.EventUserAccountLocked, func() events.DomainEvent { return &user.AccountLocked{} },
			auditLogListener.HandleAccountLocked},
		{constants.EventUserLoggedOut, func() events.DomainEvent { return &user.UserLoggedOut{} },
			activityLogListener.HandleUserLoggedOut},
		{constants.EventUserTokenRefreshed, func() events.DomainEvent { return &user.TokenRefreshed{} },
			activityLogListener.HandleTokenRefreshed},
		{constants.EventUserDeviceSessionsEvicted, func() events.DomainEvent { return &user.DeviceSessionsEvicted{} },
			auditLogListener.HandleDeviceSessionsEvicted},
		{constants.EventUserProfileUpdated, func() events.DomainEvent { return &user.UserProfileUpdated{} },
			auditLogListener.HandleUserProfileUpdated},
		{constants.EventUserRoleChanged, func() events.DomainEvent { return &user.UserRoleChanged{} },
			auditLogListener.HandleUserRoleChanged},
	}
}

// fanOut 把同一事件依次分发给多个监听器。
// 任一监听器失败即返回错误，交由 Asynq 按队列策略重试，不静默跳过。
func fanOut(handlers ...events.Handler) events.Handler {
	return func(ctx context.Context, evt events.DomainEvent) error {
		for _, handler := range handlers {
			if err := handler(ctx, evt); err != nil {
				return err
			}
		}
		return nil
	}
}

func main() {
	// 1. 加载配置（环境由 APP_ENV 决定）
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	// 2. 初始化日志系统（与 api 取同一份配置映射，两边日志格式一致）
	if err := logger.Init(cfg.Logger.ToLoggerConfig()); err != nil {
		log.Fatalf("Failed to initialize logger: %v", err)
	}
	defer logger.Close()

	logger.Info("Starting Asynq Worker...")

	// 3. 初始化 Redis 客户端和数据库
	// 该客户端仅用于启动探活：任务队列由 asynq 自己持有连接，
	// 但 Redis 不可用时 worker 跑了也没意义，因此这里 fail-fast
	redisClient, err := persistence.NewRedis(persistence.RedisConfig{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
		PoolSize: cfg.Redis.PoolSize,
	})
	if err != nil {
		logger.Error("Failed to connect to Redis: ", err)
		log.Fatalf("Failed to connect to Redis: %v", err)
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Warn("Failed to close Redis client: ", err)
		}
	}()

	logger.Info("Redis connection established")

	// 初始化数据库
	db, err := gorm.Open(postgres.Open(cfg.Database.DSN()), repository.NewGORMConfig(nil))
	if err != nil {
		logger.Error("Failed to connect to database: ", err)
		log.Fatalf("Failed to connect to database: %v", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		logger.Error("Failed to acquire database handle: ", err)
		log.Fatalf("Failed to acquire database handle: %v", err)
	}
	defer func() {
		if err := sqlDB.Close(); err != nil {
			logger.Warn("Failed to close database connection: ", err)
		}
	}()

	logger.Info("Database connection established")

	// 4. 初始化仓储
	auditLogRepo := repository.NewAuditLogRepository(db)
	activityLogRepo := repository.NewActivityLogRepository(db)

	// 5. 创建领域事件监听器（直接写 DB）
	auditLogListener := listener.NewAuditLogListener(auditLogRepo)
	activityLogListener := listener.NewActivityLogListener(activityLogRepo)

	// 6. 注册 Asynq 任务处理器
	mux := asynq.NewServeMux()
	for _, binding := range buildEventBindings(auditLogListener, activityLogListener) {
		mux.HandleFunc(string(binding.name), createEventHandler(binding))
	}

	// 7. 创建 Asynq 服务器（队列权重由配置下发）
	// 注册的是带部署前缀的物理队列名，与 API 侧入队同一套换算，
	// 两边不一致时任务不会报错、只会在 Redis 里静默积压，所以把物理名打出来
	physicalQueues := messaging.PhysicalQueues(cfg.Asynq.Namespace, cfg.Asynq.Queues)
	srv := asynq.NewServer(
		asynq.RedisClientOpt{
			Addr:     cfg.Asynq.Addr,
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		},
		asynq.Config{
			Concurrency:    cfg.Asynq.Concurrency,
			Queues:         physicalQueues,
			StrictPriority: true,
		},
	)

	logger.Info("Asynq server created with concurrency=", cfg.Asynq.Concurrency,
		" queues=", strings.Join(messaging.PhysicalQueueNames(cfg.Asynq.Namespace, cfg.Asynq.Queues), ","))

	// 8. 启动 Worker
	go func() {
		logger.Info("Starting Asynq Worker processor...")
		if err := srv.Run(mux); err != nil {
			logger.Error("Failed to run Asynq server: ", err)
			log.Fatalf("Failed to run Asynq server: %v", err)
		}
	}()

	// 9. 等待中断信号
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("Shutting down worker...")

	// 10. 优雅关闭（先停消费，再释放连接）
	srv.Shutdown()
	logger.Info("Worker stopped gracefully")
}

// createEventHandler 创建 Asynq 任务处理器
// 按绑定制声明反序列化事件载荷，然后交给监听链处理
func createEventHandler(binding eventBinding) asynq.HandlerFunc {
	return func(ctx context.Context, task *asynq.Task) error {
		evt := binding.newEvent()
		if err := json.Unmarshal(task.Payload(), evt); err != nil {
			logger.Error("Failed to unmarshal event: ", string(binding.name), ", error: ", err)
			// 载荷损坏无法通过重试恢复，直接丢弃并留痕，避免占用重试额度
			return asynq.SkipRetry
		}

		return binding.handler(ctx, evt)
	}
}
