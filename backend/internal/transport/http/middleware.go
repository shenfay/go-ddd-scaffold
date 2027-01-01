package http

import (
	"log"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"
)

// 默认跳过的探活路径（访问日志与全局限流共用同一张表）：
// 探活抓取频率远高于业务请求，进日志是噪声，进令牌桶会把编排器与
// Prometheus 挤成 429，反被判定为服务不健康。
// /metrics 不在其中：指标端点已迁到独立内部端口，业务路由表里已无此路径。
var defaultSkipLogging = []string{"/health", "/health/live", "/health/ready"}

// 默认请求体上限 1MB
const defaultMaxBodySize int64 = 1 << 20

// MiddlewareConfig 全局中间件参数，由装配层从 configs 构建
type MiddlewareConfig struct {
	// CORS 跨域策略
	CORS middleware.CORSConfig
	// RateLimit 通用限流器；nil 表示关闭全局限流
	RateLimit *middleware.RateLimiter
	// TrustedProxies 可信反向代理网段；为空表示不信任任何 X-Forwarded-* 头
	TrustedProxies []string
	// MaxBodySize 请求体上限（字节），<=0 时取默认 1MB
	MaxBodySize int64
	// SkipLogging 访问日志跳过的路径，为空时使用默认值
	SkipLogging []string
}

// Middlewares 按固定顺序注册全局中间件。
//
// 顺序即语义，全部收敛在此处以保证唯一入口：
//  1. TraceID       —— 后续所有日志与错误响应都能带上链路 ID
//  2. ErrorHandling —— 最外层后置渲染，任何下游写入 c.Errors 都能被统一格式化
//  3. Recovery      —— 捕获 panic，只记录堆栈、由 ErrorHandling 出参
//  4. SecurityHeaders
//  5. CORS          —— 预检在此短路，不再消耗后续限流/统计资源
//  6. BodySizeLimit
//  7. RequestLogger —— 覆盖含被拒请求的全量访问轨迹
//  8. Prometheus
//  9. RateLimit     —— 放在统计之后，使被限流的请求也计入指标；
//     豁免路径与访问日志同源（skipLogging），探活/抓取两端不会被一处改动漏掉
func Middlewares(engine *gin.Engine, m *metrics.Metrics, cfg MiddlewareConfig) {
	setTrustedProxies(engine, cfg.TrustedProxies)

	skipLogging := cfg.SkipLogging
	if len(skipLogging) == 0 {
		skipLogging = defaultSkipLogging
	}

	maxBody := cfg.MaxBodySize
	if maxBody <= 0 {
		maxBody = defaultMaxBodySize
	}

	engine.Use(middleware.TraceID())
	engine.Use(middleware.ErrorHandling())
	engine.Use(middleware.Recovery())
	engine.Use(middleware.SecurityHeaders())
	engine.Use(middleware.CORSMiddleware(cfg.CORS))
	engine.Use(middleware.BodySizeLimit(maxBody))
	engine.Use(middleware.RequestLogger(skipLogging...))
	engine.Use(middleware.PrometheusMiddleware(m))
	engine.Use(middleware.RateLimit(cfg.RateLimit, skipLogging...))
}

// setTrustedProxies 显式声明可信代理，否则 c.ClientIP() 会采信伪造的
// X-Forwarded-For，让基于 IP 的限流与审计失效
func setTrustedProxies(engine *gin.Engine, proxies []string) {
	if err := engine.SetTrustedProxies(proxies); err != nil {
		log.Printf("WARN: invalid server.trusted_proxies %v: %v", proxies, err)
	}
}
