package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// newBodyLimitEngine 组一个最小链路：错误渲染 + 请求体上限。
// 只有 ErrorHandling 在场，被拒请求才会带上真实的 413 与错误码。
func newBodyLimitEngine(maxBytes int64, bodyErr *error) *gin.Engine {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.Use(ErrorHandling())
	engine.POST("/x", BodySizeLimit(maxBytes), func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		if err != nil && bodyErr != nil {
			*bodyErr = err
		}
		c.String(http.StatusOK, "handled")
	})

	return engine
}

// postBody 以已知长度发起请求；传入普通 io.Reader 时 Content-Length 为 -1（等价于分块传输）
func postBody(body io.Reader) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/x", body)
}

func TestBodySizeLimitRejectsOversizedBody(t *testing.T) {
	engine := newBodyLimitEngine(16, nil)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, postBody(strings.NewReader(strings.Repeat("a", 64))))

	assert.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
	assert.Contains(t, recorder.Body.String(), appErrors.ErrCodeSystemPayloadTooLarge)
}

func TestBodySizeLimitAllowsWithinBudget(t *testing.T) {
	engine := newBodyLimitEngine(64, nil)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, postBody(strings.NewReader(strings.Repeat("a", 64))))

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "handled", recorder.Body.String())
}

// TestBodySizeLimitCatchesLieAboutLength 谎报或分块传输时 Content-Length 不可信，
// 必须由 MaxBytesReader 在读取阶段兜住，否则超大包仍会进内存。
func TestBodySizeLimitCatchesLieAboutLength(t *testing.T) {
	var readErr error
	engine := newBodyLimitEngine(16, &readErr)

	// 包一层无长度信息的 Reader，让 httptest 无法推算 Content-Length
	req := postBody(struct{ io.Reader }{strings.NewReader(strings.Repeat("a", 64))})
	require.Equal(t, int64(-1), req.ContentLength, "该用例依赖未知长度")

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)

	assert.Error(t, readErr, "超限且长度未知时，读取必须失败")
}

// TestPayloadTooLargeIsFreshPerRequest 错误对象必须逐请求新建。
//
// AppError 是可变的（WithError/WithMetadata 就地改字段），一旦被多个请求共享，
// 任一环节的装饰都会串到后续请求上，表现为“上一个请求的 trace/细节出现在这一条响应里”。
func TestPayloadTooLargeIsFreshPerRequest(t *testing.T) {
	first := payloadTooLarge()
	second := payloadTooLarge()

	assert.NotSame(t, first, second)
	assert.Equal(t, first.Code, second.Code)
	assert.Equal(t, first.HTTPStatus, second.HTTPStatus)

	first.WithMetadata("stale").WithError(io.ErrClosedPipe)
	assert.Nil(t, second.Metadata, "后续请求不得继承前一个请求的元数据")
	assert.NoError(t, second.Unwrap())
}
