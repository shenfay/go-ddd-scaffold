package appevent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// 投递封装只有一条业务不变量：事件是"已发生事实"的记录，
// 它的生命周期不能跟着请求一起结束——主写已落库，客户端断连不能反过来把审计带走。

type stubEvent struct{}

func (stubEvent) EventName() string     { return "user.test" }
func (stubEvent) OccurredAt() time.Time { return time.Unix(0, 0) }

// delivery 投递发生那一刻的上下文快照。
//
// 必须当场取：Publish 返回时已执行 defer cancel()，事后再读那个 ctx
// 只能读到我们自己制造的那一次取消。
type delivery struct {
	ctxErr    error
	canceled  bool
	traceID   string
	hasDeadln bool
	remaining time.Time
}

// recordingBus 记下最后一次投递的快照，用于断言取消信号是否泄漏进来
type recordingBus struct {
	snapshot delivery
	gotEvent events.DomainEvent
	calls    int
	err      error
}

func (b *recordingBus) Publish(ctx context.Context, evt events.DomainEvent) error {
	b.calls++
	b.snapshot = delivery{
		ctxErr:    ctx.Err(),
		canceled:  isDone(ctx),
		traceID:   logger.TraceIDFromContext(ctx),
		hasDeadln: hasDeadline(ctx),
		remaining: deadlineOf(ctx),
	}
	b.gotEvent = evt

	return b.err
}

func (b *recordingBus) Subscribe(string, events.Handler) {}

func isDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func hasDeadline(ctx context.Context) bool {
	_, ok := ctx.Deadline()

	return ok
}

func deadlineOf(ctx context.Context) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Time{}
	}

	return d
}

func TestPublishNilBusOrEventIsNoop(t *testing.T) {
	bus := &recordingBus{}

	assert.NoError(t, Publish(context.Background(), nil, stubEvent{}))
	// 接口值为 nil 的事件直接短路，不必触达总线
	assert.NoError(t, Publish(context.Background(), bus, nil))
	assert.Zero(t, bus.calls, "缺总线或缺事件都不该发起一次注定失败的投递")
}

func TestPublishSucceeds(t *testing.T) {
	bus := &recordingBus{}
	ctx := logger.ContextWithTraceID(context.Background(), "trace-123")

	require.NoError(t, Publish(ctx, bus, stubEvent{}))
	assert.Equal(t, 1, bus.calls)
	assert.Equal(t, stubEvent{}, bus.gotEvent)
}

// TestPublishSurvivesCanceledRequest 请求 ctx 已取消时仍必须完成投递。
//
// 这是本包存在的核心理由：客户端在响应写回前断开，ctx 立刻 canceled，
// 若把该 ctx 原样递给 Asynq 入队，这次安全审计就永久丢失（主写已成功，不会重试），
// 而日志里连一条 warn 都留不下——攻击者只要控制断连时机即可挑选"不被记录"的请求。
func TestPublishSurvivesCanceledRequest(t *testing.T) {
	bus := &recordingBus{}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = logger.ContextWithTraceID(ctx, "trace-456")
	cancel()

	require.NoError(t, Publish(ctx, bus, stubEvent{}), "已取消的请求 ctx 不得阻断投递")
	require.Equal(t, 1, bus.calls)
	// 快照说明：事件交到总线的那一刻，这个 ctx 仍未被取消
	assert.NoError(t, bus.snapshot.ctxErr, "投递用的 ctx 不应继承请求的取消信号")
	assert.False(t, bus.snapshot.canceled, "投递用的 ctx 不应已处于 Done 状态")
	// 但取值要留着，否则 warn 日志失去 trace_id，无法与请求串起来
	assert.Equal(t, "trace-456", bus.snapshot.traceID,
		"WithoutCancel 只抹取消信号，不该把 trace_id 一起丢掉")
}

// TestPublishHasOwnDeadline 脱离取消后必须自带超时上界，
// 否则 Redis 卡住会把请求 goroutine 一起挂死。
func TestPublishHasOwnDeadline(t *testing.T) {
	bus := &recordingBus{}

	require.NoError(t, Publish(context.Background(), bus, stubEvent{}))
	assert.True(t, bus.snapshot.hasDeadln, "投递 ctx 必须带超时，不能无限期挂住请求 goroutine")
	assert.InDelta(t,
		publishTimeout.Seconds(),
		time.Until(bus.snapshot.remaining).Seconds(),
		1.0,
		"超时上界应接近 publishTimeout")
}

func TestPublishReturnsError(t *testing.T) {
	boom := errors.New("asynq: redis down")
	bus := &recordingBus{err: boom}

	err := Publish(context.Background(), bus, stubEvent{})
	assert.ErrorIs(t, err, boom, "投递错误要原样交回调用方，不能在这里被吞掉")
}

func TestTryPublishSwallowsError(t *testing.T) {
	boom := errors.New("handler failed")
	bus := &recordingBus{err: boom}

	// 不 panic、不返回：旁路失败只留痕，主流程照常返回给用户
	TryPublish(context.Background(), bus, stubEvent{})
	assert.Equal(t, 1, bus.calls, "即便会失败也要真的尝试投递")
}
