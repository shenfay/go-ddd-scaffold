package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// 交互式接口文档页依赖内联脚本，仅在调试模式注册，需要放宽 CSP
var docPaths = []string{"/swagger", "/doc.json"}

// SecurityHeaders 注入通用安全响应头。
//
// 说明：
//   - 严格版 CSP 由部署方按前端资源域自行下发，这里只给出限制内联执行的基线
//   - 站点切换到 HTTPS 后应额外通过反向代理或此处添加 Strict-Transport-Security
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.Writer.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("X-Permitted-Cross-Domain-Policies", "none")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		if !isDocPath(c.Request.URL.Path) {
			header.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		}
		// 隐藏服务端标识
		header.Del("Server")

		c.Next()
	}
}

// isDocPath 是否属于接口文档路径
func isDocPath(path string) bool {
	for _, prefix := range docPaths {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// BodySizeLimit 限制请求体大小，防御超大包打满内存。
//
// 优先用 Content-Length 快速拒绝，再用 MaxBytesReader 兜住分块传输的谎报。
func BodySizeLimit(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil {
			c.Next()
			return
		}

		if c.Request.ContentLength > maxBytes {
			c.Error(payloadTooLarge())
			c.Abort()
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}

// payloadTooLarge 构造“请求体超限”错误。
//
// 必须逐请求新建，不能在中间件外面算一次放进闭包：AppError 是可变的
// （WithError/WithMetadata 会就地改字段），错误处理链路上的任何装饰
// 都会污染后续请求，还会让 trace/metadata 在请求间串台。
func payloadTooLarge() *appErrors.AppError {
	return appErrors.NewAppError(
		appErrors.ErrCodeSystemPayloadTooLarge,
		"Request body too large",
		http.StatusRequestEntityTooLarge,
	)
}
