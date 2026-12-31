package middleware

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// CORSConfig CORS 配置。
//
// 由装配层从 configs/{env}.yaml 的 cors 段构建，禁止在代码里写死来源列表。
type CORSConfig struct {
	AllowedOrigins   []string
	AllowedMethods   []string
	AllowedHeaders   []string
	AllowCredentials bool
	MaxAge           int
}

// AllowAllOrigins 通配来源标记
const AllowAllOrigins = "*"

// normalize 去除来源尾部斜杠并小写，避免配置书写差异导致匹配失败
func normalize(origin string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
}

// allowsAll 是否配置了通配来源
func (c CORSConfig) allowsAll() bool {
	for _, o := range c.AllowedOrigins {
		if normalize(o) == AllowAllOrigins {
			return true
		}
	}
	return false
}

// isAllowedOrigin 精确匹配白名单；通配仅在未开启凭据时生效
func (c CORSConfig) isAllowedOrigin(origin string) bool {
	target := normalize(origin)
	for _, o := range c.AllowedOrigins {
		allowed := normalize(o)
		if allowed == AllowAllOrigins {
			// "*" + 凭据 是浏览器明确禁止的组合，不作为通配命中
			continue
		}
		if allowed == target {
			return true
		}
	}
	return false
}

// CORSMiddleware CORS 中间件
//
// 关键约束：
//   - 不回显任意 Origin，只在白名单命中时写具体来源，或写 "*"
//   - 始终附加 Vary: Origin，避免 CDN 把 A 域的响应缓存给 B 域
//   - 未命中的请求不写 CORS 头交由浏览器拦截，而不是返回 403
//     （同源 POST 也会带 Origin 头，返回 403 会误伤自己）
func CORSMiddleware(config CORSConfig) gin.HandlerFunc {
	allowedMethods := strings.Join(config.AllowedMethods, ", ")
	allowedHeaders := strings.Join(config.AllowedHeaders, ", ")
	allowedMaxAge := strconv.Itoa(config.MaxAge)
	allowAll := config.allowsAll()

	return func(c *gin.Context) {
		origin := strings.TrimSpace(c.GetHeader("Origin"))

		// 设置 CORS 响应头
		if origin != "" {
			c.Writer.Header().Add("Vary", "Origin")

			switch {
			case allowAll && !config.AllowCredentials:
				c.Header("Access-Control-Allow-Origin", AllowAllOrigins)
			case config.isAllowedOrigin(origin):
				c.Header("Access-Control-Allow-Origin", origin)
				if config.AllowCredentials {
					c.Header("Access-Control-Allow-Credentials", "true")
				}
			default:
				// 不允许的来源：不写 CORS 头，浏览器自行拦截
				if c.Request.Method == http.MethodOptions {
					c.AbortWithStatus(http.StatusForbidden)
					return
				}
				c.Next()
				return
			}

			c.Header("Access-Control-Allow-Methods", allowedMethods)
			c.Header("Access-Control-Allow-Headers", allowedHeaders)
			c.Header("Access-Control-Max-Age", allowedMaxAge)
			// 让前端能读到链路 ID，便于报障
			c.Header("Access-Control-Expose-Headers", TraceIDHeader)
		}

		// 处理预检请求
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}

		c.Next()
	}
}
