package listener

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// asEvent 是全部监听器解绑事件的第一道闸：裸断言一旦遇到路由错绑就会 panic，
// 让整条 Asynq 任务崩掉且没有可读原因。这里把它"返回带类型信息的错误、绝不 panic"
// 的契约钉死——监听器内部全靠 err != nil 提前返回，这条性质不成立会静默退化成崩溃。

func TestAsEventAcceptsMatchingType(t *testing.T) {
	var evt events.DomainEvent = user.NewUserLoggedInEvent("u-1", "a@example.com", "1.2.3.4", "UA", "desktop")

	got, err := asEvent[*user.UserLoggedIn](evt)
	require.NoError(t, err)
	assert.Equal(t, "u-1", got.UserID, "命中目标类型时应回传该事件")
}

func TestAsEventWrongTypeReturnsReadableError(t *testing.T) {
	// 投进 UserLoggedIn 的槽位，却按 UserLoggedOut 解绑（模拟绑定表错配）
	var evt events.DomainEvent = user.NewUserLoggedInEvent("u-1", "a@example.com", "1.2.3.4", "UA", "desktop")

	assert.NotPanics(t, func() {
		got, err := asEvent[*user.UserLoggedOut](evt)

		require.Error(t, err, "类型错绑必须返回错误，交由 Asynq 记录重试与归档")
		assert.Zero(t, got, "错绑时回传目标类型的零值，不得是半初始化的实例")
		// 可读原因要同时带上"实到类型"与"期望类型"，否则监控里只有一条无信息量失败
		assert.Contains(t, err.Error(), "unexpected event type")
		assert.Contains(t, err.Error(), "user.UserLoggedIn", "错误应点明实际收到的类型")
		assert.Contains(t, err.Error(), "user.UserLoggedOut", "错误应点明期望的类型")
	})
}

func TestAsEventNilEventDoesNotPanic(t *testing.T) {
	// 总线/队列里出现 nil 接口值时，断言不成立应走错误分支而不是解引用 panic
	var evt events.DomainEvent

	assert.NotPanics(t, func() {
		_, err := asEvent[*user.UserLoggedIn](evt)
		require.Error(t, err)
	})
}
