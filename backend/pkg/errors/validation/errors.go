package validation

import (
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// 校验域预定义错误
var (
	// ErrFieldRequired 字段必填
	ErrFieldRequired = &errors.AppError{
		Code:       "VALIDATION.FIELD_REQUIRED",
		Message:    "Field is required",
		HTTPStatus: http.StatusBadRequest,
	}

	// ErrFieldInvalid 字段格式无效
	ErrFieldInvalid = &errors.AppError{
		Code:       "VALIDATION.FIELD_INVALID",
		Message:    "Field format is invalid",
		HTTPStatus: http.StatusBadRequest,
	}

	// ErrFieldTooShort 字段长度太短
	ErrFieldTooShort = &errors.AppError{
		Code:       "VALIDATION.FIELD_TOO_SHORT",
		Message:    "Field length is too short",
		HTTPStatus: http.StatusBadRequest,
	}

	// ErrFieldTooLong 字段长度太长
	ErrFieldTooLong = &errors.AppError{
		Code:       "VALIDATION.FIELD_TOO_LONG",
		Message:    "Field length is too long",
		HTTPStatus: http.StatusBadRequest,
	}
)

// NewValidationError 创建校验域错误（工厂方法）
func NewValidationError(code string, message string) *errors.AppError {
	return &errors.AppError{
		Code:       "VALIDATION." + code,
		Message:    message,
		HTTPStatus: http.StatusBadRequest,
	}
}

// FromGinError 从 Gin 绑定错误创建验证错误。
//
// 非结构性错误不得回显 err.Error()：JSON 类型错误的原文带着 Go 结构体名与
// 字段布局（"json: cannot unmarshal number into Go struct field LoginRequest.email"），
// 等于把内部模型白送给探测者。固定文案进响应体，真实原因附在 AppError.Err
// 副本链上（json:"-" 不出体），由日志承载。
func FromGinError(err error) *errors.AppError {
	if err == nil {
		return nil
	}

	// 检查是否是验证错误
	if ve, ok := err.(validator.ValidationErrors); ok {
		messages := make([]string, 0, len(ve))
		for _, fe := range ve {
			messages = append(messages, formatFieldError(fe))
		}
		return &errors.AppError{
			Code:       "VALIDATION.INVALID_REQUEST",
			Message:    strings.Join(messages, "; "),
			HTTPStatus: http.StatusBadRequest,
		}
	}

	// 请求体超过 MaxBytesReader 上限：这是"太大"而不是"格式错"，
	// 降级成 400 会让客户端以为重试同一份载荷改改字段就能过
	var maxBytesErr *http.MaxBytesError
	if stderrors.As(err, &maxBytesErr) {
		return errors.NewAppError(
			errors.ErrCodeSystemPayloadTooLarge,
			"Request body is too large",
			http.StatusRequestEntityTooLarge,
		).WithError(err)
	}

	// 空请求体：JSON 解码器读到 EOF，是"没带正文"而不是"正文非法"
	if stderrors.Is(err, io.EOF) {
		return NewValidationError("INVALID_REQUEST", "Request body is required")
	}

	// 其余语法/类型错误：固定文案对外，真实原因只进日志
	return NewValidationError("INVALID_REQUEST", "Request body is not valid JSON").WithError(err)
}

// formatFieldError 格式化字段错误
func formatFieldError(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return fmt.Sprintf("%s is required", fe.Field())
	case "email":
		return fmt.Sprintf("%s must be a valid email address", fe.Field())
	case "min":
		return fmt.Sprintf("%s must be at least %s characters", fe.Field(), fe.Param())
	case "max":
		return fmt.Sprintf("%s must be at most %s characters", fe.Field(), fe.Param())
	default:
		return fmt.Sprintf("%s is invalid", fe.Field())
	}
}
