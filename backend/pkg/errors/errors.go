package errors

import (
	stderrors "errors"
	"fmt"
	"net/http"
)

// ErrMissingActor 需要操作者身份的调用未提供身份。
//
// 拦的不是客户端输入，而是服务端装配缺陷：这类调用（管理端建号、角色变更、
// 安全事件检索等）都发生在鉴权之后，拿不到 actor 只可能是调用方忘了把已认证
// 身份传下来。定义在本包而不是各应用服务各自 var，是为了让全仓只有一条哨兵：
// 分散定义后 errors.Is 会在"看起来同类"的两个错误上静默返回 false，
// 接入层的 4xx/5xx 分流也就跟着失效。各应用服务请以别名形式复用。
var ErrMissingActor = stderrors.New("operation actor is required")

// AppError 应用层标准错误结构（所有领域共享）
// 示例：
//
//	return &AppError{
//	    Code:       "AUTH.INVALID_CREDENTIALS",
//	    Message:    "Invalid email or password",
//	    HTTPStatus: http.StatusUnauthorized,
//	}
type AppError struct {
	Code       string      `json:"code"`              // 错误码：DOMAIN.ERROR_TYPE
	Message    string      `json:"message"`           // 用户友好消息
	HTTPStatus int         `json:"-"`                 // HTTP 状态码（不返回给客户端）
	Err        error       `json:"-"`                 // 内部错误（不返回给客户端）
	Metadata   interface{} `json:"details,omitempty"` // 额外元数据
}

// Error 实现 Go error 接口
func (e *AppError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s", e.Code, e.Err.Error())
	}
	return e.Message
}

// Unwrap 实现 errors.Unwrap 接口（支持 errors.Is 和 errors.As）
func (e *AppError) Unwrap() error {
	return e.Err
}

// WithError 返回一个带内部错误的新 AppError（链式调用）。
//
// 必须返回副本而不是就地改写：pkg/errors/{auth,user,security} 里的包级 var 都是
// 进程级单例，多个 goroutine 共享同一份字段。下游一旦在请求路径上写它们，
// 轻则把 A 请求的 cause 串到 B 请求的响应里，重则在 race detector 下直接报竞态。
// 调用方因此必须接收返回值：`err.WithError(x)` 单独一句会丢掉这次装饰。
func (e *AppError) WithError(err error) *AppError {
	cp := *e
	cp.Err = err
	return &cp
}

// WithMetadata 返回一个带元数据的新 AppError（链式调用）。
//
// 与 WithError 同理：浅拷贝足够隔离单例自身的标量字段，调用方不得再向
// Metadata 指向的可变对象里写入共享状态。
func (e *AppError) WithMetadata(metadata interface{}) *AppError {
	cp := *e
	cp.Metadata = metadata
	return &cp
}

// NewAppError 创建应用层错误
func NewAppError(code string, message string, httpStatus int) *AppError {
	return &AppError{
		Code:       code,
		Message:    message,
		HTTPStatus: httpStatus,
	}
}

// NewInternalError 构造内部错误：对外固定文案，真实原因只进日志
func NewInternalError(err error) *AppError {
	return NewAppError(
		ErrCodeSystemInternal,
		"Internal server error",
		http.StatusInternalServerError,
	).WithError(err)
}
