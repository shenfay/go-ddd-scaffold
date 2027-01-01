package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hibiken/asynq"

	"github.com/shenfay/go-ddd-scaffold/internal/app/retention"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/bootstrap"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/messaging"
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
		// 注册同时进审计与活动：管理员建号需要“谁开了这个账号”的可问责记录（audit），
		// 而自助注册是常规业务轨迹（activity）。两个监听器对同一条事件各自取所需，
		// 只挂一个就会让管理端建号在审计时线里完全隐身
		{constants.EventUserRegistered, func() events.DomainEvent { return &user.UserRegistered{} },
			fanOut(auditLogListener.HandleUserRegistered, activityLogListener.HandleUserRegistered)},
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
	// 退出码统一在全部 defer 跑完后再生效：os.Exit 不会执行 defer，而运行期
	// 致命错误又必须反映到进程退出码上（supervisor 靠它判断重启）。
	// 本 defer 在其余 defer 之前注册，按 LIFO 最后执行，于是 sqlDB.Close /
	// redisClient.Close / logger.Close 都已落定才真正退出。
	// 因此只有 logger.Init 之前的失败保留 log.Fatalf（那时无收尾可做）；
	// 之后的一律走 exitCode+return，否则 Fatalf 直接 os.Exit 会跳过
	// logger.Close，文件日志模式下尾条排障信息恰恰可能丢在缓冲区里。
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

	// 2. 初始化日志系统（与 api 取同一份配置映射，两边日志格式一致）
	if err := logger.Init(cfg.Logger.ToLoggerConfig()); err != nil {
		log.Fatalf("Failed to initialize logger: %v", err)
	}
	defer logger.Close()

	logger.Info("Starting Asynq Worker...")

	// 3. 装配基础设施（Redis 探活、数据库连接与仓储构造与 api 共用同一入口，
	// 连接池参数、释放顺序不再两进程各写一遍）。
	// worker 没有指标出口，池监控传 nil 关闭
	infra, err := bootstrap.Open(context.Background(), cfg, nil)
	if err != nil {
		logger.Error("Failed to initialize infrastructure: ", err)
		exitCode = 1
		return
	}
	defer func() {
		if err := infra.Close(); err != nil {
			logger.Warn("Failed to close infrastructure: ", err)
		}
	}()

	logger.Info("Redis and database connections established")

	// 4. 领域事件监听器（直接写 DB）
	auditLogListener := listener.NewAuditLogListener(infra.Repos.AuditLog)
	activityLogListener := listener.NewActivityLogListener(infra.Repos.Activity)

	// 6. 注册 Asynq 任务处理器
	mux := asynq.NewServeMux()
	for _, binding := range buildEventBindings(auditLogListener, activityLogListener) {
		mux.HandleFunc(string(binding.name), createEventHandler(binding))
	}

	// 6.1 保留期清理：仅在显式配置了保留天数时接线（retention.activity_days>0）。
	// 调度与消费都在本进程：Scheduler 按 cron 投递，handler 跑分批删除；
	// 多 worker 实例同时触发时靠 asynq.Unique 在投递端去重，
	// 任务本身按时间水位切片，重复执行不额外删数据
	retentionParams := retention.Params{
		ActivityDays: cfg.Retention.ActivityDays,
		BatchSize:    cfg.Retention.BatchSize,
	}
	if retentionParams.Enabled() {
		retentionSvc := retention.NewService(infra.Repos.Activity, retentionParams)
		mux.HandleFunc(string(constants.AsynqTaskRetentionCleanup), func(ctx context.Context, _ *asynq.Task) error {
			_, err := retentionSvc.Cleanup(ctx, time.Now())
			return err
		})
	}

	// 7. 创建 Asynq 服务器（队列权重由配置下发）
	// 注册的是带部署前缀的物理队列名，与 API 侧入队同一套换算，
	// 两边不一致时任务不会报错、只会在 Redis 里静默积压，所以把物理名打出来
	physicalQueues := messaging.PhysicalQueues(cfg.Asynq.Namespace, cfg.Asynq.Queues)
	srv := asynq.NewServer(
		infra.AsynqRedisOpt(),
		asynq.Config{
			Concurrency:    cfg.Asynq.Concurrency,
			Queues:         physicalQueues,
			StrictPriority: true,
			// 内部日志接进统一 logger，并与 logger.level 共用噪声门：
			// 否则 handler panic / 任务归档这些关键信号会落在 stderr 的自有格式里，
			// 配了文件输出时排障要跨两个输出源对时间线
			Logger:   asynqLogger{},
			LogLevel: asynqLogLevel(cfg.Logger.Level),
		},
	)

	logger.Info("Asynq server created with concurrency=", cfg.Asynq.Concurrency,
		" queues=", strings.Join(messaging.PhysicalQueueNames(cfg.Asynq.Namespace, cfg.Asynq.Queues), ","))

	// 7.1 周期调度器：只挂保留期清理一个入口，未启用时整个不创建
	if retentionParams.Enabled() {
		scheduler := asynq.NewScheduler(infra.AsynqRedisOpt(), nil)
		_, err := scheduler.Register(cfg.Retention.Cron,
			asynq.NewTask(string(constants.AsynqTaskRetentionCleanup), nil),
			// 物理队列名：与业务事件同一套 namespace 换算，裸写逻辑名
			// 会投进本部署不消费、永不报错只静默积压的键（见 queue.go）
			asynq.Queue(messaging.PhysicalQueue(cfg.Asynq.Namespace, constants.QueueDefault)),
			asynq.Timeout(30*time.Minute),
			asynq.Unique(10*time.Minute),
		)
		if err != nil {
			logger.Error("Failed to register retention schedule: ", err)
			// 调度入口还在本分支内，return 后只走已注册的 defer（infra/logger）
			exitCode = 1
			return
		}
		if err := scheduler.Start(); err != nil {
			logger.Error("Failed to start retention scheduler: ", err)
			exitCode = 1
			return
		}
		defer scheduler.Shutdown()
		logger.Info("Retention scheduler started: cron=", cfg.Retention.Cron,
			" activity_days=", cfg.Retention.ActivityDays)
	}

	// 8. 启动 Worker
	// 运行期致命错误经 runErr 回 main 统一收尾：在 goroutine 里 log.Fatalf 等于
	// 直接 os.Exit，会跳过全部 defer（sqlDB.Close / redisClient.Close / logger.Close），
	// 日志缓冲区里未落盘的条目与待释放的连接池一并丢失
	runErr := make(chan error, 1)
	go func() {
		logger.Info("Starting Asynq Worker processor...")
		if err := srv.Run(mux); err != nil {
			logger.Error("Failed to run Asynq server: ", err)
			runErr <- err
		}
	}()

	// 9. 等待中断信号，或等 Asynq 自己跑失败
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-quit:
		logger.Info("Received signal: ", sig.String())
	case err := <-runErr:
		// 不在 goroutine 里直接退出：先把下面的优雅关闭走完再置退出码
		logger.Error("Asynq server stopped unexpectedly: ", err)
		exitCode = 1
	}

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
