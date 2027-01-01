// Package bootstrap 收敛 api / worker 两个进程共享的基础设施装配。
//
// 抽取前两个 main 各自手写 Redis 连接、gorm 打开、连接池释放与仓储构造，
// 且已经漂移：api 设置了连接池三参数（max_open_conns 等），worker 漏设，
// 同一份配置在两个进程里生效程度不同。装配收敛到这一处后，
// 连接参数、释放顺序、asynq 连接口径只有一份定义，新进程接入时不再靠抄。
//
// 依赖方向：bootstrap 属于 infra 层，只见 config / persistence / repository
// 与 pkg 基建；不认识 app / transport，cmd 仍是唯一的组装点。
package bootstrap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/redis/go-redis/v9"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/persistence"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"
)

// Infra 是进程共享的基础设施资源集合。
//
// 零值无意义，必须经 Open 构造；使用完毕必须 Close（幂等由调用方的
// defer 顺序保证，本类型不自我防护——两个资源客户端各自只建一次）。
type Infra struct {
	Cfg *config.Config
	DB  *gorm.DB
	// SQLDB 是 DB 背后的连接池句柄：gorm 的 Close 不等于池释放，
	// 进程退出前必须显式 sqlDB.Close，否则连接带着未完成的写一起消失
	SQLDB *sql.DB
	Redis *redis.Client

	// Repos 集中构造三个仓储。api 与 worker 都要按同一份 *gorm.DB 拿仓储，
	// 放在这里消掉"每个进程各写三遍 New*Repository"的重复
	Repos Repositories
}

// Repositories 领域仓储端口的具体装配结果。
type Repositories struct {
	User     user.UserRepository
	AuditLog audit.Repository
	Activity activity.Repository
}

// Open 建立数据库与 Redis 连接，并完成连接池设置。
//
// ctx 用于停掉连接池监控 goroutine：没有停止通道时它是 `for range ticker.C`，
// 永不退出且始终持有 *sql.DB，连接池被关掉后它仍在 Stats()（database/sql 对已关库
// 返回零值统计且不报错），监控面板上会留下"健康但恒零"的假信号。
// m 为 nil 时不启动监控（worker 目前没有指标出口，传 nil 即可）。
func Open(ctx context.Context, cfg *config.Config, m *metrics.Metrics) (*Infra, error) {
	// Redis 探活先行：两个进程的启动都要 Redis 可用才有意义（fail-fast），
	// 任务队列虽由 asynq 自持连接，这条客户端负责业务缓存与探活
	redisClient, err := persistence.NewRedis(persistence.RedisConfig{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
		PoolSize: cfg.Redis.PoolSize,
	})
	if err != nil {
		return nil, fmt.Errorf("connect redis: %w", err)
	}

	db, err := gorm.Open(postgres.Open(cfg.Database.DSN()), repository.NewGORMConfig(nil))
	if err != nil {
		// 失败路径上已建立的 Redis 必须释放，否则调用方拿到 error 就直接退出，
		// 连接与背后的 goroutine 泄漏到进程末尾
		_ = redisClient.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		_ = redisClient.Close()
		return nil, fmt.Errorf("acquire database handle: %w", err)
	}

	// 连接池参数：两个进程此前只有一边设置，这里统一生效
	sqlDB.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	sqlDB.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(cfg.Database.ConnMaxLifetime)

	if m != nil {
		startPoolMonitor(ctx, sqlDB, m)
	}

	return &Infra{
		Cfg:   cfg,
		DB:    db,
		SQLDB: sqlDB,
		Redis: redisClient,
		Repos: Repositories{
			User:     repository.NewUserRepository(db),
			AuditLog: repository.NewAuditLogRepository(db),
			Activity: repository.NewActivityLogRepository(db),
		},
	}, nil
}

// Close 释放连接池与 Redis 客户端，聚合两侧错误。
//
// 调用时机必须在业务收尾（HTTP drain / asynq Shutdown）之后，
// 所以各 main 把它注册为最先执行的 defer 之外的倒数通道，而不是 Open 的配对 defer。
func (i *Infra) Close() error {
	var errs []error
	if err := i.SQLDB.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close database pool: %w", err))
	}
	if err := i.Redis.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close redis client: %w", err))
	}
	return errors.Join(errs...)
}

// AsynqRedisOpt 换算 asynq 客户端/服务端/巡检器的连接参数。
//
// 队列与业务缓存默认同一 Redis 实例（docker-compose 即如此），因此只单独下发
// asynq.addr，密码与库号沿用 redis 段；要把队列拆到独立实例，得先给 asynq 段
// 补 password/db，否则会拿错凭据。此前这段换算在 api（client、inspector）与
// worker（server）里各写一遍，口径只能靠注释维持，收敛为单一函数。
func (i *Infra) AsynqRedisOpt() asynq.RedisClientOpt {
	return asynq.RedisClientOpt{
		Addr:     i.Cfg.Asynq.Addr,
		Password: i.Cfg.Redis.Password,
		DB:       i.Cfg.Redis.DB,
	}
}

// startPoolMonitor 每 10s 上报一次连接池水位，ctx 结束时退出。
func startPoolMonitor(ctx context.Context, sqlDB *sql.DB, m *metrics.Metrics) {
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
	// 走统一 logger 而非 stdlib log：调用时 pkg/logger 已初始化，
	// 混用会让这行脱离结构化输出与文件落盘，排障时跨两个输出源对时间线
	logger.Info("Database connection pool monitor started")
}
