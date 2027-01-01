package health

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// HealthStatus 健康状态
type HealthStatus string

const (
	StatusOK      HealthStatus = "ok"
	StatusError   HealthStatus = "error"
	StatusWarning HealthStatus = "warning"
)

// HealthResponse 健康检查响应
type HealthResponse struct {
	Status      HealthStatus    `json:"status"`
	Timestamp   string          `json:"timestamp"` // RFC3339 格式
	Version     string          `json:"version,omitempty"`
	Environment string          `json:"environment,omitempty"`
	Checks      ComponentChecks `json:"checks"`
}

// ComponentChecks 组件检查
type ComponentChecks struct {
	Database *DatabaseHealth `json:"database,omitempty"`
	Redis    *RedisHealth    `json:"redis,omitempty"`
	Asynq    *AsynqHealth    `json:"asynq,omitempty"`
}

// DatabaseHealth 数据库健康
type DatabaseHealth struct {
	Status       HealthStatus `json:"status"`
	ResponseTime string       `json:"response_time_ms,omitempty"`
	Error        string       `json:"error,omitempty"`
}

// RedisHealth Redis 健康
type RedisHealth struct {
	Status       HealthStatus `json:"status"`
	ResponseTime string       `json:"response_time_ms,omitempty"`
	PingResult   string       `json:"ping_result,omitempty"`
	Error        string       `json:"error,omitempty"`
}

// AsynqHealth Asynq 消息队列健康
type AsynqHealth struct {
	Status    HealthStatus `json:"status"`
	QueueSize int64        `json:"queue_size,omitempty"`
	Error     string       `json:"error,omitempty"`
}

// Handler 健康检查 Handler
type Handler struct {
	version     string
	environment string
	db          *gorm.DB
	redis       *redis.Client
	asynq       *asynq.Inspector
	// queueName 队列检查使用的物理队列名。本包不得反向依赖 internal，
	// 不做部署前缀换算；由装配方经 messaging.PhysicalQueue 计算后传入。
	queueName string
}

// NewHandler 创建健康检查 Handler
func NewHandler(db *gorm.DB, redisClient *redis.Client, version, env string) *Handler {
	return &Handler{
		version:     version,
		environment: env,
		db:          db,
		redis:       redisClient,
		asynq:       nil, // 默认不检查 Asynq
	}
}

// NewHandlerWithAsynq 创建包含 Asynq 检查的健康检查 Handler
func NewHandlerWithAsynq(db *gorm.DB, redisClient *redis.Client, asynqInspector *asynq.Inspector, version, env string) *Handler {
	return &Handler{
		version:     version,
		environment: env,
		db:          db,
		redis:       redisClient,
		asynq:       asynqInspector,
	}
}

// WithQueueName 指定队列检查的物理队列名，链式调用。
//
// 这里刻意不内置"default"兜底：两套部署共用同一个 Redis 实例时，
// 裸逻辑名探的是另一套部署（或根本不存在）的键，积压告警会永远静默。
// 未指定时队列检查直接报错，把"装配漏传"显式抖出来而不是假绿。
func (h *Handler) WithQueueName(name string) *Handler {
	h.queueName = strings.TrimSpace(name)
	return h
}

// RegisterRoutes 注册路由
func (h *Handler) RegisterRoutes(router gin.IRouter) {
	router.GET("/health", h.HandleHealth)
	router.GET("/health/live", h.HandleLive)   // Liveness probe
	router.GET("/health/ready", h.HandleReady) // Readiness probe
}

// HandleHealth 完整健康检查
func (h *Handler) HandleHealth(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	response := &HealthResponse{
		Status:      StatusOK,
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		Version:     h.version,
		Environment: h.environment,
		Checks:      ComponentChecks{},
	}

	// 检查数据库（未装配时跳过，不参与总体判定）
	if h.db != nil {
		response.Checks.Database = h.checkDatabase(ctx)
		if response.Checks.Database.Status == StatusError {
			response.Status = StatusError
		}
	}

	// 检查 Redis
	if h.redis != nil {
		response.Checks.Redis = h.checkRedis(ctx)
		if response.Checks.Redis.Status == StatusError {
			response.Status = StatusError
		}
	}

	// 检查 Asynq（如果配置了）
	if h.asynq != nil {
		response.Checks.Asynq = h.checkAsynq(ctx)
		if response.Checks.Asynq.Status == StatusError {
			response.Status = StatusError
		}
	}

	// 依赖故障时状态码必须与结论一致：Body 里写着 error 却回 200，
	// 探活方（curl -f / k8s httpGet）只看状态码，故障会被 200 完全掩盖。
	status := http.StatusOK
	if response.Status == StatusError {
		status = http.StatusServiceUnavailable
	}
	c.JSON(status, response)
}

// HandleLive Liveness 探针（只检查服务是否存活）
func (h *Handler) HandleLive(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":    "alive",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"version":   h.version,
	})
}

// HandleReady Readiness 探针（检查是否准备好接收流量）
func (h *Handler) HandleReady(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	// 检查数据库连接（句柄未装配时跳过：就绪判定退化为仅存活检查）
	var dbErr error
	if h.db != nil {
		dbErr = h.checkDBConnection(ctx)
	}

	// 检查 Redis 连接
	var redisErr error
	if h.redis != nil {
		_, redisErr = h.checkRedisConnection(ctx)
	}

	// 检查队列（仅当装配了巡检器；未指定队列名时直接报错，不假绿）
	var queueErr error
	if h.asynq != nil {
		if h.queueName == "" {
			queueErr = fmt.Errorf("queue name is not configured: pass the physical name computed by the wiring layer")
		} else if _, err := h.asynq.GetQueueInfo(h.queueName); err != nil {
			queueErr = fmt.Errorf("failed to get queue info: %w", err)
		}
	}

	if dbErr != nil || redisErr != nil || queueErr != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"status":    "not_ready",
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"database": func() string {
				if h.db == nil {
					return "not_configured"
				}
				if dbErr != nil {
					return "unhealthy"
				}
				return "healthy"
			}(),
			"redis": func() string {
				if h.redis == nil {
					return "not_configured"
				}
				if redisErr != nil {
					return "unhealthy"
				}
				return "healthy"
			}(),
			"queue": func() string {
				if h.asynq == nil {
					return "not_configured"
				}
				if queueErr != nil {
					return "unhealthy"
				}
				return "healthy"
			}(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":    "ready",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"version":   h.version,
	})
}

// checkDatabase 检查数据库健康
func (h *Handler) checkDatabase(ctx context.Context) *DatabaseHealth {
	start := time.Now()

	err := h.checkDBConnection(ctx)
	duration := time.Since(start).Milliseconds()

	if err != nil {
		return &DatabaseHealth{
			Status: StatusError,
			Error:  err.Error(),
		}
	}

	health := &DatabaseHealth{
		Status:       StatusOK,
		ResponseTime: formatDuration(duration),
	}

	// 如果响应时间超过阈值，标记为 warning
	if duration > 1000 {
		health.Status = StatusWarning
	}

	return health
}

// checkDBConnection 检查数据库连接
func (h *Handler) checkDBConnection(ctx context.Context) error {
	// 使用 SQL 查询验证连接
	var result int
	if err := h.db.WithContext(ctx).Raw("SELECT 1").Scan(&result).Error; err != nil {
		return err
	}

	// 检查连接池状态
	sqlDB, err := h.db.DB()
	if err != nil {
		return err
	}

	stats := sqlDB.Stats()
	if stats.OpenConnections >= stats.MaxOpenConnections {
		// 连接池已满，返回 warning
		return nil
	}

	return nil
}

// checkRedis 检查 Redis 健康
func (h *Handler) checkRedis(ctx context.Context) *RedisHealth {
	start := time.Now()

	result, err := h.checkRedisConnection(ctx)
	duration := time.Since(start).Milliseconds()

	if err != nil {
		return &RedisHealth{
			Status: StatusError,
			Error:  err.Error(),
		}
	}

	health := &RedisHealth{
		Status:       StatusOK,
		ResponseTime: formatDuration(duration),
		PingResult:   result,
	}

	// 如果响应时间超过阈值，标记为 warning
	if duration > 100 {
		health.Status = StatusWarning
	}

	return health
}

// checkRedisConnection 检查 Redis 连接
func (h *Handler) checkRedisConnection(ctx context.Context) (string, error) {
	// 使用 Ping 命令验证连接
	result, err := h.redis.Ping(ctx).Result()
	if err != nil {
		return "", err
	}

	return result, nil
}

// checkAsynq 检查 Asynq 消息队列健康
func (h *Handler) checkAsynq(ctx context.Context) *AsynqHealth {
	if h.asynq == nil {
		return nil
	}

	// 队列名由装配方传入（物理名含部署前缀），本包不内置逻辑名兜底：
	// 探错一套部署的键不是"检查不严格"，是"检查永远静默通过"
	if h.queueName == "" {
		return &AsynqHealth{
			Status: StatusError,
			Error:  "queue name is not configured: pass the physical name computed by the wiring layer",
		}
	}

	// 获取队列信息
	info, err := h.asynq.GetQueueInfo(h.queueName)
	if err != nil {
		return &AsynqHealth{
			Status: StatusError,
			Error:  fmt.Sprintf("failed to get queue info: %v", err),
		}
	}

	health := &AsynqHealth{
		Status:    StatusOK,
		QueueSize: int64(info.Size), // 待处理任务数
	}

	// 如果队列积压超过阈值，标记为 warning
	if health.QueueSize > 1000 {
		health.Status = StatusWarning
	}

	return health
}

// formatDuration 格式化持续时间
func formatDuration(ms int64) string {
	if ms < 10 {
		return "<10ms"
	} else if ms < 100 {
		return "<100ms"
	} else if ms < 1000 {
		return ">100ms"
	}
	return ">1s"
}
