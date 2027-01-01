package messaging

import (
	"context"
	"encoding/json"

	"github.com/hibiken/asynq"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// enqueuer 桥接器需要的最小入队能力。
//
// 具体依赖从 *asynq.Client 收窄为一个方法接口：asynq.Client 天然满足它，
// 装配处（NewBridge 形参、cmd/api）无需改动；而单测可以塞入替身，
// 断言队列映射、MaxRetry 分支与物理队列名换算，不必启真 Redis。
type enqueuer interface {
	EnqueueContext(ctx context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// DomainToIntegrationBridge 领域事件到集成事件的桥接器
// 订阅 InProcessBus 中的领域事件，转换为 Asynq 集成任务入队
type DomainToIntegrationBridge struct {
	client    enqueuer
	queueMap  map[constants.EventName]constants.QueueName
	namespace string
}

// NewBridge 创建桥接器。namespace 取 asynq.namespace，用于把逻辑队列名换成
// 带部署前缀的物理队列名；传空则回落默认前缀（见 queue.go）。
func NewBridge(client *asynq.Client, namespace string) *DomainToIntegrationBridge {
	return &DomainToIntegrationBridge{
		client:    client,
		namespace: namespace,
		queueMap: map[constants.EventName]constants.QueueName{
			constants.EventUserRegistered:     constants.QueueDefault,
			constants.EventUserLoggedIn:       constants.QueueDefault,
			constants.EventUserLoginFailed:    constants.QueueCritical,
			constants.EventUserAccountLocked:  constants.QueueCritical,
			constants.EventUserLoggedOut:      constants.QueueDefault,
			constants.EventUserTokenRefreshed: constants.QueueDefault,
			// 会话被挤占属于安全信号，与登录失败/锁定同级走高优先队列（5 次重试）
			constants.EventUserDeviceSessionsEvicted: constants.QueueCritical,
			constants.EventUserProfileUpdated:        constants.QueueDefault,
			// 提权/降权漏一条就是审计断链，与登录失败同优先级走 critical（5 次重试）
			constants.EventUserRoleChanged: constants.QueueCritical,
		},
	}
}

// SubscribeTo 订阅 InProcessBus 中的所有领域事件
func (b *DomainToIntegrationBridge) SubscribeTo(bus events.Bus) {
	for eventName := range b.queueMap {
		name := eventName // capture for closure
		bus.Subscribe(string(name), func(ctx context.Context, evt events.DomainEvent) error {
			return b.enqueue(ctx, name, evt)
		})
	}
}

// enqueue 将领域事件入队到 Asynq
func (b *DomainToIntegrationBridge) enqueue(ctx context.Context, eventName constants.EventName, evt events.DomainEvent) error {
	payload, err := json.Marshal(evt)
	if err != nil {
		return err
	}

	queue := b.queueMap[eventName]
	maxRetry := 3
	if queue == constants.QueueCritical {
		maxRetry = 5
	}

	_, err = b.client.EnqueueContext(ctx,
		asynq.NewTask(string(eventName), payload),
		// 物理队列名：worker 侧按同一规则注册，两边必须一致
		asynq.Queue(PhysicalQueue(b.namespace, queue)),
		asynq.MaxRetry(maxRetry),
	)
	return err
}
