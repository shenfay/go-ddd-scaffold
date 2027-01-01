package auth

import (
	"net/http"

	"github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// 认证域预定义错误
var (
	// ErrInvalidCredentials 凭证无效（邮箱或密码错误）
	ErrInvalidCredentials = &errors.AppError{
		Code:       errors.ErrCodeAuthInvalidCredentials,
		Message:    "Invalid email or password",
		HTTPStatus: http.StatusUnauthorized,
	}

	// ErrInvalidToken 无效 Token
	ErrInvalidToken = &errors.AppError{
		Code:       errors.ErrCodeAuthInvalidToken,
		Message:    "Invalid token",
		HTTPStatus: http.StatusUnauthorized,
	}

	// ErrTokenExpired Token 已过期
	ErrTokenExpired = &errors.AppError{
		Code:       errors.ErrCodeAuthTokenExpired,
		Message:    "Token has expired",
		HTTPStatus: http.StatusUnauthorized,
	}

	// ErrTokenRevoked Token 已被撤销
	ErrTokenRevoked = &errors.AppError{
		Code:       errors.ErrCodeAuthTokenRevoked,
		Message:    "Token has been revoked",
		HTTPStatus: http.StatusUnauthorized,
	}

	// ErrAccountLocked 账户已锁定
	ErrAccountLocked = &errors.AppError{
		Code:       errors.ErrCodeAuthAccountLocked,
		Message:    "Account locked due to too many failed login attempts",
		HTTPStatus: http.StatusLocked,
	}

	// ErrSessionUnavailable 账号本身已可用，但会话/令牌签发没成功。
	//
	// 503 而非 500：失败原因在会话存储这类外部依赖上，重试有可能成功，而账号状态是好的；
	// 文案必须告诉用户"别再重复注册了，直接登录"，否则他会重试注册并撞上 409，
	// 误以为账号没建成。真实原因由 NewSessionUnavailableError 附在 Err 里，只进日志不进响应。
	ErrSessionUnavailable = &errors.AppError{
		Code:       errors.ErrCodeAuthSessionUnavailable,
		Message:    "Account created, but sign-in failed. Please log in again.",
		HTTPStatus: http.StatusServiceUnavailable,
	}
)

// NewSessionUnavailableError 在单例的副本上附上内部原因。
//
// 必须走 WithError 而不是直接返回单例：AppError.WithError 现在返回浅拷贝，
// 否则一个请求的 cause 会被写进进程级共享对象，串到后续请求的日志与装饰链上。
func NewSessionUnavailableError(err error) *errors.AppError {
	return ErrSessionUnavailable.WithError(err)
}

// NewAuthError 创建认证域错误（工厂方法）
func NewAuthError(code string, message string) *errors.AppError {
	return &errors.AppError{
		Code:       "AUTH." + code,
		Message:    message,
		HTTPStatus: http.StatusUnauthorized,
	}
}
