package middleware

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"
)

// PrometheusMiddleware Prometheus 指标收集中间件
func PrometheusMiddleware(m *metrics.Metrics) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		// 增加正在处理的请求数
		m.HTTPRequestsInFlight.Inc()
		defer m.HTTPRequestsInFlight.Dec()

		// 继续处理请求
		c.Next()

		// 计算耗时
		duration := time.Since(start).Seconds()
		// 状态码本就是 int，直接 strconv 格式化：早先走 utils.ToString 那层 cast 转发，
		// 只会把“反射式猜测转换”的成本与吞掉的转换错误带进每条请求的热点路径
		status := strconv.Itoa(c.Writer.Status())

		// 记录请求计数（带状态码标签）
		m.IncHTTPRequests(status)

		// 记录请求耗时
		m.ObserveHTTPDuration(c.Request.Method, c.FullPath(), status, duration)
	}
}
