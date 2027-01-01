package events

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 总线是全部旁路可观测性的入口，它的失败模式必须是"降级"而不是"扩散"：
// 一个订阅者出错或崩溃，都不该让同一次发布里的其他订阅者一起丢记录。

var _ Bus = (*InProcessBus)(nil)

// testEvent 最小事件实现，避免为了测总线而依赖具体领域类型
type testEvent struct {
	name string
}

func (e *testEvent) EventName() string     { return e.name }
func (e *testEvent) OccurredAt() time.Time { return time.Unix(0, 0) }

func TestPublishRunsAllHandlersDespiteErrors(t *testing.T) {
	bus := NewInProcessBus()
	var mu sync.Mutex
	var ran []string

	bus.Subscribe("test.event", func(_ context.Context, _ DomainEvent) error {
		mu.Lock()
		ran = append(ran, "first")
		mu.Unlock()

		return errors.New("audit write failed")
	})
	bus.Subscribe("test.event", func(_ context.Context, _ DomainEvent) error {
		mu.Lock()
		ran = append(ran, "second")
		mu.Unlock()

		return nil
	})
	// 崩溃的订阅者排在中间：它后面的订阅者同样必须被执行
	bus.Subscribe("test.event", func(context.Context, DomainEvent) error { panic("nil deref") })
	bus.Subscribe("test.event", func(_ context.Context, _ DomainEvent) error {
		mu.Lock()
		ran = append(ran, "third")
		mu.Unlock()

		return errors.New("activity write failed")
	})

	err := bus.Publish(context.Background(), &testEvent{name: "test.event"})
	require.Error(t, err, "任一订阅者失败都必须让调用方感知到")
	assert.Equal(t, []string{"first", "second", "third"}, ran,
		"首错与 panic 都不得中断其余订阅者：审计失败没资格连带吞掉活动记录")

	// 聚合而非替换：两条原始错误都得留在错误文本里，否则排障时只能看见“最后一条”
	assert.False(t, errors.Is(err, context.Canceled), "不应混入无关错误")
	assert.Contains(t, err.Error(), "audit write failed")
	assert.Contains(t, err.Error(), "activity write failed")
}

func TestPublishIsolatesPanic(t *testing.T) {
	bus := NewInProcessBus()
	bus.Subscribe("boom", func(context.Context, DomainEvent) error {
		panic("handler exploded")
	})

	err := bus.Publish(context.Background(), &testEvent{name: "boom"})
	require.Error(t, err, "panic 必须被降级为 error，而不是冒泡打穿调用栈")
	assert.Contains(t, err.Error(), "panicked")
	assert.Contains(t, err.Error(), "boom", "错误信息要指明是哪个事件的处理炸了")
	assert.Contains(t, err.Error(), "goroutine", "堆栈要留在错误里，否则事后无从定位")
}

func TestPublishWithoutSubscribers(t *testing.T) {
	bus := NewInProcessBus()

	// 无订阅者不是错误：业务成功才是主流程，旁路没人听属于正常配置
	assert.NoError(t, bus.Publish(context.Background(), &testEvent{name: "nobody.listens"}))
}

func TestPublishNilEvent(t *testing.T) {
	bus := NewInProcessBus()
	var called bool

	bus.Subscribe("test.event", func(context.Context, DomainEvent) error { called = true; return nil })

	err := bus.Publish(context.Background(), nil)
	require.Error(t, err, "nil 事件是装配缺陷，必须报错而不是静默丢弃")
	assert.False(t, called, "nil 事件不得触达任何订阅者")
}

func TestSubscribeIgnoresNilHandler(t *testing.T) {
	bus := NewInProcessBus()
	bus.Subscribe("test.event", nil)

	// 静默丢弃 nil 后，Publish 必须既不 panic 也不报错
	assert.NoError(t, bus.Publish(context.Background(), &testEvent{name: "test.event"}))
}

func TestSubscribeKeepsDistinctHandlers(t *testing.T) {
	bus := NewInProcessBus()
	var calls int

	handler := func(context.Context, DomainEvent) error { calls++; return nil }
	// 同一事件、同一函数值重复注册：不去重（函数不可比较），但必须都在
	bus.Subscribe("test.event", handler)
	bus.Subscribe("test.event", handler)

	require.NoError(t, bus.Publish(context.Background(), &testEvent{name: "test.event"}))
	assert.Equal(t, 2, calls, "去重会把两个合法订阅误杀，装配层应只在启动时注册一次")
}

func TestPublishIsolationUnderConcurrentSubscribe(t *testing.T) {
	bus := NewInProcessBus()
	var mu sync.Mutex
	seen := 0
	bus.Subscribe("test.event", func(context.Context, DomainEvent) error {
		mu.Lock()
		seen++
		mu.Unlock()

		return nil
	})

	done := make(chan struct{})
	go func() {
		// 发布过程中并发注册：读锁内已拷贝切片，新订阅者不参与这一次投递
		for i := 0; i < 50; i++ {
			bus.Subscribe("other.event", func(context.Context, DomainEvent) error { return nil })
		}
		close(done)
	}()

	for i := 0; i < 50; i++ {
		require.NoError(t, bus.Publish(context.Background(), &testEvent{name: "test.event"}))
	}
	<-done

	assert.Equal(t, 50, seen)
}

func TestPublishAggregatesOnlyRealFailures(t *testing.T) {
	bus := NewInProcessBus()
	first := errors.New("db down")
	bus.Subscribe("test.event", func(context.Context, DomainEvent) error { return first })
	bus.Subscribe("test.event", func(context.Context, DomainEvent) error { return nil })

	err := bus.Publish(context.Background(), &testEvent{name: "test.event"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, first), "原始错误必须留在 errors.Is 链上，供上层按哨兵分流")
}
