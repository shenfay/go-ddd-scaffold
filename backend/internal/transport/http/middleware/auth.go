package middleware

import (
	stderrors "errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
)

// 认证信息在 Gin 上下文中的键。
//
// 集中定义并配套读取函数，避免 handler 与中间件各写一份字符串导致漂移。
const (
	// CtxKeyUserID 当前登录用户 ID
	CtxKeyUserID = "user_id"
	// CtxKeyUserEmail 当前登录用户邮箱
	CtxKeyUserEmail = "user_email"
	// CtxKeySessionID 当前访问令牌所属会话 ID
	// 用于判断“这台设备是不是我正在用的”，不对外返回令牌明文
	CtxKeySessionID = "session_id"
)

// JWTAuthConfig JWT 认证中间件配置
type JWTAuthConfig struct {
	TokenService authentication.TokenService
}

// JWTAuthMiddleware JWT 认证中间件
//
// 认证失败一律经统一错误处理链路返回，不把库内部错误文案透给客户端
// （旧实现直接回显 err.Error()，会泄露令牌解析细节）。
func JWTAuthMiddleware(config JWTAuthConfig) gin.HandlerFunc {
	tokenService := config.TokenService

	return func(c *gin.Context) {
		claims, err := parseBearerToken(c, tokenService)
		if err != nil {
			c.Error(err)
			c.Abort()
			return
		}

		// 将用户信息注入到上下文
		c.Set(CtxKeyUserID, claims.UserID)
		c.Set(CtxKeyUserEmail, claims.Email)
		c.Set(CtxKeySessionID, claims.SessionID)
		c.Next()
	}
}

// parseBearerToken 解析并校验 Authorization: Bearer <token>
func parseBearerToken(c *gin.Context, tokenService authentication.TokenService) (*authentication.AccessToken, error) {
	if tokenService == nil {
		return nil, appErrors.NewAppError(
			appErrors.ErrCodeSystemInternal, "Internal server error", http.StatusInternalServerError)
	}

	authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
	if authHeader == "" {
		return nil, appErrors.NewAppError(
			appErrors.ErrCodeSystemUnauthorized, "Missing authorization header", http.StatusUnauthorized)
	}

	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return nil, appErrors.NewAppError(
			appErrors.ErrCodeSystemUnauthorized, "Invalid authorization format", http.StatusUnauthorized)
	}

	claims, err := tokenService.ValidateAccessToken(c.Request.Context(), strings.TrimSpace(parts[1]))
	if err != nil {
		// 存储层故障不能降级成 401：一次 Redis 抖动会把已登录用户集体踢回登录页，
		// 客户端还会据此丢弃本地令牌，把瞬时可用性问题酿成事故
		var appErr *appErrors.AppError
		if stderrors.As(err, &appErr) && appErr.HTTPStatus >= http.StatusInternalServerError {
			return nil, err
		}
		// 仅区分"过期"与"无效"两类，其余细节留在服务端日志
		if stderrors.Is(err, authErr.ErrTokenExpired) {
			return nil, authErr.ErrTokenExpired
		}
		return nil, authErr.ErrInvalidToken
	}

	return claims, nil
}

// CurrentUserID 读取当前登录用户 ID，未认证时返回空字符串
func CurrentUserID(c *gin.Context) string {
	return c.GetString(CtxKeyUserID)
}

// CurrentUserEmail 读取当前登录用户邮箱，未认证时返回空字符串
func CurrentUserEmail(c *gin.Context) string {
	return c.GetString(CtxKeyUserEmail)
}

// CurrentSessionID 读取当前会话 ID，未认证或旧令牌无该声明时返回空字符串
func CurrentSessionID(c *gin.Context) string {
	return c.GetString(CtxKeySessionID)
}
