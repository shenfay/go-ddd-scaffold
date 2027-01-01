package errors

// ==========================================
// 错误码定义（按领域分组）
// 格式：{DOMAIN}.{CATEGORY}.{ERROR}
// ==========================================

// 系统级错误码 (SYSTEM.*)
const (
	ErrCodeSystemInternal        = "SYSTEM.INTERNAL_ERROR"
	ErrCodeSystemInvalidRequest  = "SYSTEM.INVALID_REQUEST"
	ErrCodeSystemUnauthorized    = "SYSTEM.UNAUTHORIZED"
	ErrCodeSystemForbidden       = "SYSTEM.FORBIDDEN"
	ErrCodeSystemNotFound        = "SYSTEM.NOT_FOUND"
	ErrCodeSystemConflict        = "SYSTEM.CONFLICT"
	ErrCodeSystemTooManyRequests = "SYSTEM.TOO_MANY_REQUESTS"
	ErrCodeSystemPayloadTooLarge = "SYSTEM.PAYLOAD_TOO_LARGE"
)

// 认证域错误码 (AUTH.*)
const (
	ErrCodeAuthInvalidCredentials = "AUTH.INVALID_CREDENTIALS"
	ErrCodeAuthInvalidToken       = "AUTH.INVALID_TOKEN"
	ErrCodeAuthTokenExpired       = "AUTH.TOKEN_EXPIRED"
	ErrCodeAuthTokenRevoked       = "AUTH.TOKEN_REVOKED"
	ErrCodeAuthAccountLocked      = "AUTH.ACCOUNT_LOCKED"
	// ErrCodeAuthSessionUnavailable 账号已可用，但会话签发失败（服务侧依赖不可用）。
	//
	// 与 INVALID_CREDENTIALS 的区别是归责方向：前者是用户输错了，后者是服务端没能把
	// 一次合法登录走完。混在一起会让客户端以为凭证有问题而反复重试登录表单。
	ErrCodeAuthSessionUnavailable = "AUTH.SESSION_UNAVAILABLE"
)

// 用户域错误码 (USER.*)
const (
	ErrCodeUserNotFound           = "USER.NOT_FOUND"
	ErrCodeUserEmailAlreadyExists = "USER.EMAIL_ALREADY_EXISTS"
	ErrCodeUserEmailNotVerified   = "USER.EMAIL_NOT_VERIFIED"
)

// 安全域错误码 (SECURITY.*)
const (
	ErrCodeSecurityTooManyAttempts = "SECURITY.TOO_MANY_ATTEMPTS"
)
