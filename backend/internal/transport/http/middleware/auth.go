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
		// 仅区分"过期"与"无效"两类，其余细节留在服务端日志。
		// 不得直接返回 pkg/errors/auth 的包级单例：AppError 可被 WithError/WithMetadata
		// 就地改写，共享实例会造成跨请求串味（项目已确立"错误对象逐请求新建"约束）。
		// 该包不在改动范围，故在此以相同 code/文案构造新实例，文案从单例读取避免漂移。
		if stderrors.Is(err, authErr.ErrTokenExpired) {
			return nil, appErrors.NewAppError(
				appErrors.ErrCodeAuthTokenExpired, authErr.ErrTokenExpired.Message, http.StatusUnauthorized)
		}
		return nil, appErrors.NewAppError(
			appErrors.ErrCodeAuthInvalidToken, authErr.ErrInvalidToken.Message, http.StatusUnauthorized)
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

// Unauthorized 构造"未登录"错误，handler 与中间件的 401 拒绝路径共用这一个入口。
//
// 必须逐请求新建，不复用包级单例：AppError 可被 WithError/WithMetadata 就地改写，
// 共享实例会把一个请求的 cause 串进后续请求的响应与日志。
// 收敛在一处的另一个理由：文案与错误码一旦分叉，客户端按 code 分支的登录态
// 处理就会在同一条链路上时灵时不灵。
func Unauthorized() *appErrors.AppError {
	return appErrors.NewAppError(
		appErrors.ErrCodeSystemUnauthorized,
		"Authentication required",
		http.StatusUnauthorized,
	)
}

// RequireIdentity 读取当前登录身份；缺失时写入 401 并中止请求，返回 ok=false。
//
// 路由一旦漏挂鉴权中间件，不能默默"以空用户身份"继续往下走；
// 拿不到身份属于拒绝路径，中止后由 ErrorHandling 统一渲染，不让各 handler
// 各自选择是回 401 还是放行。
func RequireIdentity(c *gin.Context) (string, bool) {
	userID := CurrentUserID(c)
	if userID == "" {
		c.Error(Unauthorized())
		c.Abort()
		return "", false
	}
	return userID, true
}
