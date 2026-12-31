package listener

import (
	"fmt"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
)

// asEvent 把总线/队列里的事件安全转换为目标类型。
//
// 监听器拿到的是 events.DomainEvent 接口值，裸断言一旦遇到路由错绑就会 panic，
// 让整个 worker 任务崩掉且没有可读原因；这里统一返回带类型信息的 error，
// 由 Asynq 记录重试与归档，问题可以在监控里定位。
func asEvent[T events.DomainEvent](evt events.DomainEvent) (T, error) {
	e, ok := evt.(T)
	if !ok {
		var zero T
		return zero, fmt.Errorf("unexpected event type %T, want %T", evt, zero)
	}
	return e, nil
}
