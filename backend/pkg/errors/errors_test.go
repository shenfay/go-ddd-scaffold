package errors

import (
	stderrors "errors"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 这个包的定义被全仓共享，而 pkg/errors/{auth,user,security} 里的包级 var
// 都是进程级单例。装饰方法一旦就地改写，串扰范围就是"整个进程"而非"当前请求"。

// newTestError 一个典型的对外错误：带码、带文案、带状态码
func newTestError() *AppError {
	return NewAppError(ErrCodeSystemInternal, "Internal server error", http.StatusInternalServerError)
}

// TestWithErrorDoesNotMutateReceiver 装饰必须返回副本，原单例保持干净。
func TestWithErrorDoesNotMutateReceiver(t *testing.T) {
	base := newTestError()
	cause := stderrors.New("dial tcp 127.0.0.1:32115 refused")

	decorated := base.WithError(cause)
	require.NotSame(t, base, decorated, "必须是一个新对象，否则并发请求共享同一份字段")
	assert.ErrorIs(t, decorated, cause, "Unwrap 链要成立，上层才能按哨兵分流")
	assert.Equal(t, cause, decorated.Unwrap())

	assert.Nil(t, base.Err, "原对象不得被写进本次装饰的 cause")
	assert.Equal(t, "Internal server error", base.Error(), "原对象的对外文案不能因为别人装饰过就变成内部错误详情")
}

// TestWithMetadataDoesNotMutateReceiver 同上，覆盖 Metadata 字段。
func TestWithMetadataDoesNotMutateReceiver(t *testing.T) {
	base := newTestError()

	decorated := base.WithMetadata(map[string]any{"retry_after": "15m"})
	require.NotSame(t, base, decorated)
	assert.NotNil(t, decorated.Metadata)
	assert.Nil(t, base.Metadata, "一个请求的 details 不得出现在另一个请求的响应体里")
}

// TestDecoratedCopyKeepsOtherFields 副本必须继承未装饰的字段。
//
// 只拷改动的字段而丢掉 Code/HTTPStatus，会让接入层把一次 409 报成 200 空壳。
func TestDecoratedCopyKeepsOtherFields(t *testing.T) {
	base := &AppError{
		Code:       ErrCodeSystemConflict,
		Message:    "Cannot demote the last admin",
		HTTPStatus: http.StatusConflict,
		Metadata:   "seed",
	}

	cp := base.WithError(stderrors.New("boom"))
	assert.Equal(t, base.Code, cp.Code)
	assert.Equal(t, base.Message, cp.Message)
	assert.Equal(t, base.HTTPStatus, cp.HTTPStatus)
	assert.Equal(t, base.Metadata, cp.Metadata, "未指定 Metadata 时应保留原值，而不是被零值抹掉")
}

// TestChainedDecorationIsolatesBothBranches 同一单例分头装饰，两条链互不影响。
func TestChainedDecorationIsolatesBothBranches(t *testing.T) {
	singleton := newTestError()

	first := singleton.WithError(stderrors.New("first"))
	second := singleton.WithError(stderrors.New("second")).WithMetadata("extra")

	assert.NotSame(t, first, second)
	assert.NotSame(t, first, singleton)
	assert.Contains(t, first.Error(), "first")
	assert.Contains(t, second.Error(), "second")
	assert.Equal(t, "extra", second.Metadata)
	assert.Equal(t, "first", first.Unwrap().Error(), "两条链各自的 cause 不得互相覆盖")
	assert.Nil(t, singleton.Err)
	assert.Nil(t, singleton.Metadata)
}

// TestConcurrentDecorationOnSingleton 并发装饰同一单例不得互相踩字段。
//
// 这条在 -race 下才有意义：就地改写时，多个 goroutine 同时写同一内存会报数据竞态。
func TestConcurrentDecorationOnSingleton(t *testing.T) {
	singleton := newTestError()
	cause := stderrors.New("shared cause")

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			decorated := singleton.WithError(cause).WithMetadata("meta")
			assert.ErrorIs(t, decorated, cause)
		}()
	}
	wg.Wait()

	assert.Nil(t, singleton.Err, "并发装饰后单例仍须是干净的")
	assert.Nil(t, singleton.Metadata)
}

func TestErrorStringFallsBackToMessage(t *testing.T) {
	bare := newTestError()
	assert.Equal(t, "Internal server error", bare.Error())

	// Err 存在时 Error() 走 "CODE: cause" 形态，因此 Message 仍需独立可读
	assert.Equal(t, "Internal server error", bare.Message)
}

func TestNewInternalErrorWrapsCause(t *testing.T) {
	cause := stderrors.New("pq: duplicate key value")

	appErr := NewInternalError(cause)
	assert.Equal(t, ErrCodeSystemInternal, appErr.Code)
	assert.Equal(t, http.StatusInternalServerError, appErr.HTTPStatus)
	assert.ErrorIs(t, appErr, cause)
	// 对外文案固定，真实原因只进日志：把驱动错误直出会泄露表名与约束名
	assert.Equal(t, "Internal server error", appErr.Message)
}

// TestAsAppErrorMatchesDecoratedCopy errors.As 要能从副本上取回结构体，
// 接入层的 HTTP 状态码与错误码分流依赖这一点。
func TestAsAppErrorMatchesDecoratedCopy(t *testing.T) {
	decorated := error(newTestError().WithError(stderrors.New("boom")))

	var target *AppError
	require.True(t, stderrors.As(decorated, &target))
	assert.Equal(t, ErrCodeSystemInternal, target.Code)
}
