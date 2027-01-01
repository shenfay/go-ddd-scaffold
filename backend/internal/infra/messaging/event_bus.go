package messaging

import (
	"context"
	"encoding/json"

	"github.com/hibiken/asynq"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// TaskPublisher 任务发布器
// 将任务入队到 Asynq 队列，供 Worker 消费
type TaskPublisher struct {
	client    *asynq.Client
	namespace string
}

// NewTaskPublisher 创建任务发布器，namespace 与桥接器取同一个 asynq.namespace
func NewTaskPublisher(client *asynq.Client, namespace string) *TaskPublisher {
	return &TaskPublisher{client: client, namespace: namespace}
}

// Publish 发布任务到 Asynq 队列（默认队列）
func (p *TaskPublisher) Publish(ctx context.Context, taskType string, payload interface{}) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	_, err = p.client.EnqueueContext(ctx,
		asynq.NewTask(taskType, data),
		// 必须显式指定队列：不写时 asynq 会把任务投进裸 "default"，
		// 绕过部署前缀，等于在共用 Redis 上把任务交给别人的 worker
		asynq.Queue(PhysicalQueue(p.namespace, constants.QueueDefault)),
		asynq.MaxRetry(3),
	)
	return err
}
