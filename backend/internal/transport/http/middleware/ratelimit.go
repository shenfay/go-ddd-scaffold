package middleware

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"

	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// RateLimitSettings 单个限流桶的参数
type RateLimitSettings struct {
	// RequestsPerMinute 稳态每分钟允许的请求数
	RequestsPerMinute int
	// Burst 突发容量，<=0 时取 RequestsPerMinute
	Burst int
	// IdleExpiry 访问者静默多久后被回收
	IdleExpiry time.Duration
	// CleanupInterval 后台回收协程的轮询间隔
	CleanupInterval time.Duration
}

// visitor 单个客户端的令牌桶
type visitor struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// RateLimiter 按客户端 IP 维度的进程内令牌桶。
//
// 注意：进程内实现只在本实例生效，多副本部署时限流阈值需按实例数分摊，
// 或替换为 Redis 计数器（Keep/Reject 语义已封装在 allow 一处，替换成本有限）。
type RateLimiter struct {
	mu         sync.RWMutex
	visitors   map[string]*visitor
	rate       rate.Limit
	burst      int
	idleExpiry time.Duration

	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewRateLimiter 创建速率限制器，并启动唯一的后台回收协程。
//
// 回收协程只随实例创建一次，不再按请求数量抖动；
// 使用方应在进程退出时调用 Stop() 释放。
func NewRateLimiter(s RateLimitSettings) *RateLimiter {
	if s.RequestsPerMinute <= 0 {
		s.RequestsPerMinute = 60
	}
	if s.Burst <= 0 {
		s.Burst = s.RequestsPerMinute
	}
	if s.IdleExpiry <= 0 {
		s.IdleExpiry = 3 * time.Minute
	}
	if s.CleanupInterval <= 0 {
		s.CleanupInterval = time.Minute
	}

	rl := &RateLimiter{
		visitors: make(map[string]*visitor),
		// 每分钟请求数换算为每秒补充速率
		rate:       rate.Limit(float64(s.RequestsPerMinute) / 60),
		burst:      s.Burst,
		idleExpiry: s.IdleExpiry,
		stopCh:     make(chan struct{}),
	}

	go rl.cleanupLoop(s.CleanupInterval)

	return rl
}

// Stop 终止后台回收协程，幂等
func (rl *RateLimiter) Stop() {
	rl.stopOnce.Do(func() { close(rl.stopCh) })
}

// allow 检查是否允许请求
func (rl *RateLimiter) allow(key string) bool {
	now := time.Now()

	rl.mu.RLock()
	v, exists := rl.visitors[key]
	rl.mu.RUnlock()

	if !exists {
		rl.mu.Lock()
		// 双检，避免并发下重复创建覆盖已有令牌桶
		if v, exists = rl.visitors[key]; !exists {
			v = &visitor{limiter: rate.NewLimiter(rl.rate, rl.burst), lastSeen: now}
			rl.visitors[key] = v
		}
		rl.mu.Unlock()
	} else {
		rl.mu.Lock()
		v.lastSeen = now
		rl.mu.Unlock()
	}

	return v.limiter.Allow()
}

// cleanupLoop 周期性回收静默访问者，避免长期运行后 map 无界增长
func (rl *RateLimiter) cleanupLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-rl.stopCh:
			return
		case now := <-ticker.C:
			rl.cleanup(now)
		}
	}
}

// cleanup 清理长时间未访问的用户
func (rl *RateLimiter) cleanup(now time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	for key, v := range rl.visitors {
		if now.Sub(v.lastSeen) > rl.idleExpiry {
			delete(rl.visitors, key)
		}
	}
}

// RateLimit 速率限制中间件；rl 为 nil 时直通，便于用配置关闭限流。
//
// skipPaths 命中的请求直接放行且不消耗令牌：探活与指标抓取属于基础设施
// 流量，与业务请求共用同一桶会被 429 掉——Prometheus 5s 抓取加编排器探活
// 远超分钟配额，被拒后容器会被判定不健康触发重启，故障方向还会查错到业务侧。
//
// 只写入 c.Error 并 Abort，响应体由 ErrorHandling 中间件统一渲染，
// 保证 429 也带 trace_id 与标准 code。
func RateLimit(rl *RateLimiter, skipPaths ...string) gin.HandlerFunc {
	if rl == nil {
		return func(c *gin.Context) { c.Next() }
	}

	skip := make(map[string]struct{}, len(skipPaths))
	for _, path := range skipPaths {
		skip[path] = struct{}{}
	}

	// 约等于一个令牌补充周期
	retryAfter := retryAfterSeconds(rl.rate)

	return func(c *gin.Context) {
		if _, ignored := skip[c.Request.URL.Path]; ignored {
			c.Next()
			return
		}

		if rl.allow(c.ClientIP()) {
			c.Next()
			return
		}

		c.Header("Retry-After", strconv.Itoa(retryAfter))
		c.Error(appErrors.NewAppError(
			appErrors.ErrCodeSystemTooManyRequests,
			"Too many requests, please try again later",
			http.StatusTooManyRequests,
		))
		c.Abort()
	}
}

// retryAfterSeconds 根据补充速率推算建议重试间隔（至少 1 秒）
func retryAfterSeconds(limiter rate.Limit) int {
	if limiter <= 0 {
		return 1
	}
	seconds := int(1 / float64(limiter))
	if seconds < 1 {
		return 1
	}
	return seconds
}
