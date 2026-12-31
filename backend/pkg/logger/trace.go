package logger

import (
	"context"

	"go.uber.org/zap"
)

// traceIDKey 使用未导出的空结构体作为 key，避免与其他包的 context key 冲突
type traceIDKey struct{}

// ContextWithTraceID 把 trace_id 注入标准 context，供 Service/Repository 层日志关联使用。
//
// key 定义在 pkg/logger 而非 HTTP 中间件包里，是为了让依赖方向保持单向：
// 领域/应用层只需依赖 pkg/logger 即可读取链路标识，不必反向依赖 transport 层。
func ContextWithTraceID(ctx context.Context, traceID string) context.Context {
	if traceID == "" {
		return ctx
	}
	return context.WithValue(ctx, traceIDKey{}, traceID)
}

// TraceIDFromContext 读取 trace_id，不存在时返回空字符串
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(traceIDKey{}).(string); ok {
		return id
	}
	return ""
}

// WithTrace 返回带 trace_id 字段的 logger。
// 未 Init 时回退到 no-op logger，调用方无需额外 nil 判断。
func WithTrace(ctx context.Context) *zap.SugaredLogger {
	if Logger == nil {
		return zap.NewNop().Sugar()
	}
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		return Logger.With("trace_id", traceID)
	}
	return Logger
}
