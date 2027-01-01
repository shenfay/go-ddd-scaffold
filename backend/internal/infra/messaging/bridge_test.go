package messaging

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// bridge 的入队语义（哪个事件进哪个队列、重试几次、物理名如何换算）一旦与
// worker 侧的消费/权重注册漂移，后果不是报错，是任务在 Redis 里静默积压到过期。
// 因此把 EnqueueContext 的依赖收窄成 enqueuer 接口后，用替身把这些映射钉死，
// 全程不启真 Redis。

// recordingEnqueuer 记录最后一次入队收到的任务名与关键入队选项
type recordingEnqueuer struct {
	taskType string
	queue    string
	maxRetry int
	err      error
	calls    int
}

func (e *recordingEnqueuer) EnqueueContext(_ context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	e.calls++
	e.taskType = task.Type()
	e.queue = ""
	e.maxRetry = 0
	for _, opt := range opts {
		switch opt.Type() {
		case asynq.QueueOpt:
			e.queue = opt.Value().(string)
		case asynq.MaxRetryOpt:
			e.maxRetry = opt.Value().(int)
		}
	}
	if e.err != nil {
		return nil, e.err
	}
	return &asynq.TaskInfo{}, nil
}

// newTestBridge 用真 asynq.Client 构造出完整的 queueMap（NewClient 不会真正建连），
// 再把入队依赖替换成替身：既复用与生产同一份事件→队列映射，又能观测到最终选项。
func newTestBridge(t *testing.T, namespace string, fake *recordingEnqueuer) *DomainToIntegrationBridge {
	t.Helper()

	realClient := asynq.NewClient(asynq.RedisClientOpt{Addr: "localhost:0"})
	t.Cleanup(func() { _ = realClient.Close() })

	b := NewBridge(realClient, namespace)
	b.client = fake
	return b
}

// TestBridgeMapsCriticalEventsToPhysicalQueueWithHigherRetry 安全类事件进 critical，
// 物理队列名经 namespace 换算，且重试次数高于普通队列。
func TestBridgeMapsCriticalEventsToPhysicalQueueWithHigherRetry(t *testing.T) {
	fake := &recordingEnqueuer{}
	b := newTestBridge(t, "crm", fake)

	evt := user.NewLoginFailedEvent("u-1", "a@example.com", "203.0.113.9", user.LoginFailedReasonInvalidCredentials)
	require.NoError(t, b.enqueue(context.Background(), constants.EventUserLoginFailed, evt))

	assert.Equal(t, string(constants.EventUserLoginFailed), fake.taskType, "任务名即事件名，与 worker 反序列化端同源")
	assert.Equal(t, "crm:critical", fake.queue, "critical 事件进带部署前缀的物理队列")
	assert.Equal(t, 5, fake.maxRetry, "critical 队列重试 5 次（安全信号宁可多试）")
}

// TestBridgeMapsDefaultEventsToLowerRetry 常规业务事件进 default，重试次数回落 3。
func TestBridgeMapsDefaultEventsToLowerRetry(t *testing.T) {
	fake := &recordingEnqueuer{}
	b := newTestBridge(t, "crm", fake)

	evt := user.NewUserRegisteredEvent("u-1", "a@example.com", "")
	require.NoError(t, b.enqueue(context.Background(), constants.EventUserRegistered, evt))

	assert.Equal(t, "crm:default", fake.queue)
	assert.Equal(t, 3, fake.maxRetry, "非 critical 队列重试 3 次")
}

// TestBridgeEmptyNamespaceFallsBackToDefaultPrefix namespace 留空时物理名回落模板前缀，
// 而不是退化到裸队列名（否则与同 Redis 上的其它部署互抢任务）。
func TestBridgeEmptyNamespaceFallsBackToDefaultPrefix(t *testing.T) {
	fake := &recordingEnqueuer{}
	b := newTestBridge(t, "", fake)

	evt := user.NewAccountLockedEvent("u-1", "a@example.com", "203.0.113.9", 5, time.Now().Add(time.Minute))
	require.NoError(t, b.enqueue(context.Background(), constants.EventUserAccountLocked, evt))

	assert.Equal(t, constants.AsynqNamespace+":critical", fake.queue,
		"缺省前缀仍带部署隔离域，account_locked 与 login_failed 同为 critical")
	assert.Equal(t, 5, fake.maxRetry)
}

// TestBridgePropagatesEnqueueError 入队失败原样回传：订阅端（TryPublish 降级日志）
// 依赖这个错误判断投递是否成功，吞掉它会让桥接失败在监控里彻底隐形。
func TestBridgePropagatesEnqueueError(t *testing.T) {
	boom := errors.New("redis down")
	fake := &recordingEnqueuer{err: boom}
	b := newTestBridge(t, "crm", fake)

	evt := user.NewUserLoggedInEvent("u-1", "a@example.com", "198.51.100.3", "Mozilla/5.0", "desktop")
	err := b.enqueue(context.Background(), constants.EventUserLoggedIn, evt)

	assert.ErrorIs(t, err, boom)
	assert.Equal(t, 1, fake.calls)
}
