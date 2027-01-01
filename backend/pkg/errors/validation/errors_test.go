package validation

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// FromGinError 的测试锁定两条安全不变量：
//  1. 响应 message 不携带 Go 内部信息（结构体名、字段布局、库错误原文）；
//  2. 请求体超限映射 413，而不是被降级成 400 的"格式错误"。

// loginRequest 与被测泄漏样本同构的请求体，用于生成真实的 json 类型错误
type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// decodeTypeError 复现 gin ShouldBindJSON 在字段类型不匹配时的错误形态
func decodeTypeError(t *testing.T) error {
	t.Helper()

	var req loginRequest
	err := json.NewDecoder(strings.NewReader(`{"email": 42}`)).Decode(&req)
	require.Error(t, err)
	return err
}

// TestFromGinErrorJSONTypeErrorDoesNotLeakInternals 类型错误对外只给固定文案。
//
// 原实现把 err.Error() 原样进响应体，"json: cannot unmarshal number into
// Go struct field LoginRequest.email" 等于把结构体名与字段布局白送给探测者。
func TestFromGinErrorJSONTypeErrorDoesNotLeakInternals(t *testing.T) {
	appErr := FromGinError(decodeTypeError(t))

	require.NotNil(t, appErr)
	assert.Equal(t, http.StatusBadRequest, appErr.HTTPStatus)
	assert.Equal(t, "VALIDATION.INVALID_REQUEST", appErr.Code)
	assert.Equal(t, "Request body is not valid JSON", appErr.Message)

	// 响应 message 里不得出现内部实现字样
	for _, leak := range []string{"LoginRequest", "json:", "http:"} {
		assert.NotContains(t, appErr.Message, leak)
	}

	// 真实原因保留在 Err 链上供日志使用（不进响应体：AppError 序列化时 json:"-"）
	require.NotNil(t, appErr.Err, "真实原因必须经 WithError 挂上副本链")
	assert.Contains(t, appErr.Err.Error(), "cannot unmarshal")

	// 序列化后 Err 字段不出现在响应 JSON 里
	payload, err := json.Marshal(appErr)
	require.NoError(t, err)
	assert.NotContains(t, string(payload), "cannot unmarshal")
}

// TestFromGinErrorMaxBytesMapsTo413 超限请求体是"太大"而不是"格式错"。
//
// MaxBytesReader 抛出的 *http.MaxBytesError 若落进通用分支，客户端会拿到
// 400 并以为改改字段就能重试，实际怎么改都会被拒。
func TestFromGinErrorMaxBytesMapsTo413(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "/", strings.NewReader(`{"email":"a@b.c","password":"whatever"}`))
	require.NoError(t, err)

	req.Body = http.MaxBytesReader(nil, req.Body, 8)
	var decoded loginRequest
	readErr := json.NewDecoder(req.Body).Decode(&decoded)
	require.Error(t, readErr)

	appErr := FromGinError(readErr)
	require.NotNil(t, appErr)
	assert.Equal(t, http.StatusRequestEntityTooLarge, appErr.HTTPStatus)
	assert.Equal(t, errors.ErrCodeSystemPayloadTooLarge, appErr.Code)
	assert.Equal(t, "Request body is too large", appErr.Message)
	// 真实原因依旧留在链上供日志定位
	assert.NotNil(t, appErr.Err)
}

// TestFromGinErrorEmptyBody 空请求体读到 EOF，提示补正文而不是"JSON 非法"。
func TestFromGinErrorEmptyBody(t *testing.T) {
	var decoded loginRequest
	err := json.NewDecoder(strings.NewReader("")).Decode(&decoded)
	require.Error(t, err)

	appErr := FromGinError(err)
	require.NotNil(t, appErr)
	assert.Equal(t, http.StatusBadRequest, appErr.HTTPStatus)
	assert.Equal(t, "Request body is required", appErr.Message)
}

// TestFromGinErrorSyntaxKeepsFixedMessage 语法错误同样只回固定文案。
func TestFromGinErrorSyntaxKeepsFixedMessage(t *testing.T) {
	var decoded loginRequest
	err := json.NewDecoder(strings.NewReader(`{"email":`)).Decode(&decoded)
	require.Error(t, err)

	appErr := FromGinError(err)
	require.NotNil(t, appErr)
	assert.Equal(t, "Request body is not valid JSON", appErr.Message)
}

// TestFromGinErrorValidationErrorsKeepFieldMessages 结构性校验失败可以回显字段名：
// 这是写给客户端的契约信息，不属于内部泄露。
func TestFromGinErrorValidationErrorsKeepFieldMessages(t *testing.T) {
	v := validator.New()
	var payload struct {
		Email string `validate:"required"`
	}
	err := v.Struct(&payload)
	require.Error(t, err)

	appErr := FromGinError(err)
	require.NotNil(t, appErr)
	assert.Equal(t, http.StatusBadRequest, appErr.HTTPStatus)
	assert.Contains(t, appErr.Message, "Email is required")
}

// TestFromGinErrorNil nil 输入不构造错误对象，调用方的空判不被掩盖。
func TestFromGinErrorNil(t *testing.T) {
	assert.Nil(t, FromGinError(nil))
}

// TestFromGinErrorReturnsFreshInstances 返回的必须是逐请求新建的副本。
//
// 若哪天有人把固定文案改回包级单例，WithError 会就地污染共享对象，
// 这条用同一路径连调两次、比对身份的方式把它钉住。
func TestFromGinErrorReturnsFreshInstances(t *testing.T) {
	first := FromGinError(decodeTypeError(t))
	second := FromGinError(decodeTypeError(t))

	require.NotSame(t, first, second)
}
