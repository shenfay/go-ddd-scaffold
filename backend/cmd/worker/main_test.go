package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/listener"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// worker 侧的任务绑定表是事件名链路的第三处硬编码：桥接器按名字入队，worker 按名字
// 反序列化。两处名字不一致时 Asynq 会直接报"未注册的任务类型"，但"漏登记某个事件"
// 是静默的——那条事件入队后没人消费，审计缺一行而系统一切正常。
// 这里把绑定表与 pkg/constants 的取值域整体比一遍（监听器只组装绑定表、不触发写库，
// 因此传 nil 仓储即可）。

func testBindings() []eventBinding {
	auditListener := listener.NewAuditLogListener(nil)
	activityListener := listener.NewActivityLogListener(nil)

	return buildEventBindings(auditListener, activityListener)
}

// TestEventBindingsCoverAllConstants 每个已声明的事件常量都必须有对应绑定。
func TestEventBindingsCoverAllConstants(t *testing.T) {
	bindings := testBindings()

	bound := make(map[string]struct{}, len(bindings))
	for _, b := range bindings {
		bound[string(b.name)] = struct{}{}
	}

	declared := []constants.EventName{
		constants.EventUserRegistered,
		constants.EventUserLoggedIn,
		constants.EventUserLoginFailed,
		constants.EventUserAccountLocked,
		constants.EventUserLoggedOut,
		constants.EventUserTokenRefreshed,
		constants.EventUserDeviceSessionsEvicted,
		constants.EventUserProfileUpdated,
		constants.EventUserRoleChanged,
	}

	for _, name := range declared {
		assert.Contains(t, bound, string(name), "事件 %q 在 worker 侧无人消费，会静默丢失", name)
	}
	assert.Len(t, bindings, len(declared), "绑定表存在未声明为常量的事件名")
}

// TestEventBindingNameMatchesPayloadType 绑定名必须与反序列化类型自报的事件名一致。
//
// 把 UserLoggedIn 绑到 user.login_failed 上能编译、能跑，只是审计记录全线错位；
// 单靠名字或单靠类型都查不出这种错配，必须两边同时比。
func TestEventBindingNameMatchesPayloadType(t *testing.T) {
	// 类型全集：与 domain/user 的事件声明保持同步
	typesByName := map[string]events.DomainEvent{
		string(constants.EventUserRegistered):            &user.UserRegistered{},
		string(constants.EventUserLoggedIn):              &user.UserLoggedIn{},
		string(constants.EventUserLoginFailed):           &user.LoginFailed{},
		string(constants.EventUserAccountLocked):         &user.AccountLocked{},
		string(constants.EventUserLoggedOut):             &user.UserLoggedOut{},
		string(constants.EventUserTokenRefreshed):        &user.TokenRefreshed{},
		string(constants.EventUserDeviceSessionsEvicted): &user.DeviceSessionsEvicted{},
		string(constants.EventUserProfileUpdated):        &user.UserProfileUpdated{},
		string(constants.EventUserRoleChanged):           &user.UserRoleChanged{},
	}

	for _, b := range testBindings() {
		require.NotNil(t, b.newEvent, "事件 %q 缺少反序列化类型", b.name)
		evt := b.newEvent()
		assert.Equal(t, string(b.name), evt.EventName(), "绑定名与载荷类型自报名不一致")

		want, ok := typesByName[string(b.name)]
		require.True(t, ok, "绑定表引用了未知事件名 %q", b.name)
		assert.IsType(t, want, evt, "事件 %q 绑到了错误的载荷类型", b.name)
	}
}

// TestFanOutSecondHandlerFailureReturnsError 两个 handler 中第二个失败时整体返回错误。
//
// fanOut 的契约是“任一失败即回错”，交给 Asynq 按队列策略重试：
// 若只回传第一个 handler 的结果而吞掉第二个的失败，审计写一半成功会被当成全成功，
// 那条丢失的记录永远不会重试。
func TestFanOutSecondHandlerFailureReturnsError(t *testing.T) {
	boom := errors.New("second failed")
	var firstCalls int
	first := events.Handler(func(context.Context, events.DomainEvent) error {
		firstCalls++
		return nil
	})
	second := events.Handler(func(context.Context, events.DomainEvent) error { return boom })

	err := fanOut(first, second)(context.Background(), &user.UserRegistered{})

	assert.ErrorIs(t, err, boom, "第二个 handler 的失败必须成为整体错误")
	assert.Equal(t, 1, firstCalls, "失败前第一个 handler 已执行")
}

// TestFanOutShortCircuitsOnFirstFailure 第一个 handler 失败即短路，不再跑后续。
//
// 短路是有意取舍：前序监听失败时继续跑后面的只会把同一事件写进更多地方，
// 与其产生“一半落库一半没有”的脏状态，不如整体失败交给重试。
func TestFanOutShortCircuitsOnFirstFailure(t *testing.T) {
	boom := errors.New("first failed")
	var secondCalls int
	first := events.Handler(func(context.Context, events.DomainEvent) error { return boom })
	second := events.Handler(func(context.Context, events.DomainEvent) error {
		secondCalls++
		return nil
	})

	err := fanOut(first, second)(context.Background(), &user.UserRegistered{})

	require.ErrorIs(t, err, boom)
	assert.Zero(t, secondCalls, "首个失败后不得继续分发")
}

// TestFanOutRunsAllHandlersOnSuccess 全成功路径每个 handler 都被调用一次且整体无错。
func TestFanOutRunsAllHandlersOnSuccess(t *testing.T) {
	var a, b int
	handlerA := events.Handler(func(context.Context, events.DomainEvent) error { a++; return nil })
	handlerB := events.Handler(func(context.Context, events.DomainEvent) error { b++; return nil })

	err := fanOut(handlerA, handlerB)(context.Background(), &user.UserRegistered{})

	require.NoError(t, err)
	assert.Equal(t, 1, a)
	assert.Equal(t, 1, b, "多 handler 全执行的正常路径")
}
