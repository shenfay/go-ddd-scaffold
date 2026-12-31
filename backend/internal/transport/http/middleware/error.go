package middleware

import (
	stderrors "errors"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shenfay/go-ddd-scaffold/pkg/errors"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// BaseResponse 响应基础结构
type BaseResponse struct {
	TraceID   string `json:"trace_id"`  // 链路追踪 ID（用于日志关联和分布式追踪）
	Timestamp string `json:"timestamp"` // 响应时间（RFC3339 格式）
}

// SuccessResponse 成功响应结构
type SuccessResponse struct {
	BaseResponse             // 嵌套，JSON 自动扁平化
	Code         string      `json:"code"`
	Message      string      `json:"message"`
	Data         interface{} `json:"data,omitempty"`
}

// ErrorResponse 错误响应结构
type ErrorResponse struct {
	BaseResponse             // 嵌套
	Code         string      `json:"code"`
	Message      string      `json:"message"`
	Details      interface{} `json:"details,omitempty"`
}

// ErrorHandling 统一错误处理中间件
// 自动处理通过 c.Error() 设置的错误，并注入 trace_id 和 timestamp
func ErrorHandling() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		// 处理 c.Error() 设置的错误
		if len(c.Errors) > 0 {
			handleAppError(c, c.Errors.Last().Err)
			c.Abort()
		}
	}
}

// Recovery 捕获下游 panic，降级为统一的 500 响应。
//
// 必须注册在 ErrorHandling 之后：只记录堆栈并写入 c.Errors，
// 响应体仍由 ErrorHandling 渲染，避免 panic 退化为 Gin 默认纯文本而丢掉 trace_id。
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				logger.Errorw("panic recovered",
					"panic", r,
					"trace_id", GetTraceID(c),
					"method", c.Request.Method,
					"path", c.Request.URL.Path,
					"stack", string(debug.Stack()),
				)
				// 堆栈只进日志，不向客户端回显
				c.Error(errors.NewAppError(
					errors.ErrCodeSystemInternal,
					"Internal server error",
					http.StatusInternalServerError,
				))
				c.Abort()
			}
		}()

		c.Next()
	}
}

// handleAppError 处理应用错误（自动注入 trace_id 和 timestamp）
func handleAppError(c *gin.Context, err error) {
	// 响应已开始流出（如流式写入中途报错），无法再改写状态码
	if c.Writer.Written() {
		return
	}

	baseResponse := BaseResponse{
		TraceID:   GetTraceID(c),
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}

	// 支持被包装的 AppError（fmt.Errorf("...: %w", appErr)）
	var appErr *errors.AppError
	if stderrors.As(err, &appErr) {
		c.JSON(appErr.HTTPStatus, ErrorResponse{
			BaseResponse: baseResponse,
			Code:         appErr.Code,
			Message:      appErr.Message,
			Details:      appErr.Metadata,
		})
		return
	}

	// 未知错误不能泄露内部细节，统一返回 500
	logger.Errorw("unhandled error",
		"trace_id", baseResponse.TraceID,
		"error", err.Error(),
	)
	c.JSON(http.StatusInternalServerError, ErrorResponse{
		BaseResponse: baseResponse,
		Code:         errors.ErrCodeSystemInternal,
		Message:      "Internal server error",
	})
}
