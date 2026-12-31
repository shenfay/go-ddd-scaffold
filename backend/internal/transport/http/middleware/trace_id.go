package middleware

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

const (
	// TraceIDKey Gin 上下文中 trace_id 的键
	TraceIDKey = "trace_id"
	// TraceIDHeader 承载 trace_id 的请求/响应头
	TraceIDHeader = "X-Trace-ID"
	// maxTraceIDLen 客户端可透传的 trace_id 上限
	maxTraceIDLen = 64
)

// TraceID 链路追踪 ID 生成与传递中间件
// 为每个请求生成或透传 trace_id，并同时写入标准 context 与响应头
func TraceID() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 优先使用客户端传入的 trace_id（用于跨服务链路追踪），但必须可安全入日志与响应头
		traceID := sanitizeTraceID(c.GetHeader(TraceIDHeader))
		if traceID == "" {
			traceID = utils.GenerateID()
		}

		c.Set(TraceIDKey, traceID)
		c.Header(TraceIDHeader, traceID)

		// 注入到 Request Context，供 Service/Repository 层日志关联
		c.Request = c.Request.WithContext(logger.ContextWithTraceID(c.Request.Context(), traceID))

		c.Next()
	}
}

// GetTraceID 从 Gin Context 获取 trace_id
func GetTraceID(c *gin.Context) string {
	if id, exists := c.Get(TraceIDKey); exists {
		if traceID, ok := id.(string); ok {
			return traceID
		}
	}
	return ""
}

// sanitizeTraceID 只接受由字母、数字、下划线和连字符组成的 trace_id。
//
// 直接回显任意输入会让调用方拿到日志伪造（换行拼行）与响应头注入的入口，
// 不合规时宁可自己生成一个。
func sanitizeTraceID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > maxTraceIDLen {
		return ""
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		isAllowed := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_'
		if !isAllowed {
			return ""
		}
	}
	return id
}

// RequestLogger 结构化访问日志中间件。
//
// 取代 Gin 默认的文本日志，避免同一请求被记录两遍；
// 健康检查等噪声路径通过 skipPaths 排除，非 2xx 自动升为 warn/error 便于告警。
func RequestLogger(skipPaths ...string) gin.HandlerFunc {
	skip := make(map[string]struct{}, len(skipPaths))
	for _, path := range skipPaths {
		skip[path] = struct{}{}
	}

	return func(c *gin.Context) {
		start := time.Now()

		c.Next()

		path := c.Request.URL.Path
		if _, ignored := skip[path]; ignored {
			return
		}

		fields := []interface{}{
			"method", c.Request.Method,
			"path", path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
			"ip", c.ClientIP(),
			"bytes", c.Writer.Size(),
		}
		if len(c.Errors) > 0 {
			fields = append(fields, "error", c.Errors.Last().Err.Error())
		}

		log := logger.WithTrace(c.Request.Context())
		switch {
		case c.Writer.Status() >= http.StatusInternalServerError:
			log.Errorw("request failed", fields...)
		case c.Writer.Status() >= http.StatusBadRequest:
			log.Warnw("request rejected", fields...)
		default:
			log.Infow("request completed", fields...)
		}
	}
}
