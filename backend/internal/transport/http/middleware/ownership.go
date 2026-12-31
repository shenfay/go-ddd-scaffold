package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// RequireOwnResource 属主校验：路径参数指向的用户必须就是当前登录者。
//
// 做成中间件而非写进 handler，是为了让后续所有"按用户 ID 访问"的端点
// 默认继承同一道越权防线；引入角色后可在此处叠加管理员例外。
func RequireOwnResource(param string) gin.HandlerFunc {
	return func(c *gin.Context) {
		current := CurrentUserID(c)
		if current == "" {
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemUnauthorized,
				"Authentication required",
				http.StatusUnauthorized,
			))
			c.Abort()
			return
		}

		if strings.TrimSpace(c.Param(param)) != current {
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemForbidden,
				"Access to this resource is not allowed",
				http.StatusForbidden,
			))
			c.Abort()
			return
		}

		c.Next()
	}
}
