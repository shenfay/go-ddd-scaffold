// Package appevent 收敛应用层发布领域事件的方式。
//
// 领域事件承载的是审计日志、活动日志、邮件任务等旁路投递：
// 业务主写此时已经落库，事件投递失败不应该让用户的请求失败，
// 但也绝不能像裸调用那样把错误丢弃——那会让审计链路静默断裂。
// 因此统一走本包：投递失败降级为带 trace_id 的 warn 日志，可被监控与排障捕获。
package appevent

import (
	"context"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// publishTimeout 投递的独立超时上限。
//
// 事件是“已发生事实”的记录：业务主写已经落库，客户端断连不能反过来把
// 审计投递一并取消。但也不能无限期挂下去（Asynq 入队走 Redis，卡住会占用请求 goroutine），
// 因此给一个与请求无关的固定上界。
const publishTimeout = 5 * time.Second

// Publish 发布领域事件并回传投递错误。
//
// bus 为 nil（如单元测试中最小装配）时直接返回，调用方无需判空。
// 投递失败会先降级为带 trace_id 的 warn 日志，再把错误交回调用方决定。
//
// 投递用的上下文刻意与请求脱钩：context.WithoutCancel 保留 trace_id 等取值
// （日志仍能串起来），但抹掉取消/超时信号——客户端一断就 ctx canceled，
// 而事件入队此刻必然失败，于是这次安全审计永久丢失（主写已成功，不会重试）。
// 外层再套一个固定超时，避开“不可取消后永远阻塞”。
func Publish(ctx context.Context, bus events.Bus, evt events.DomainEvent) error {
	if bus == nil || evt == nil {
		return nil
	}

	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()

	if err := bus.Publish(pubCtx, evt); err != nil {
		logger.WithTrace(ctx).Warnw("publish domain event failed",
			"event", evt.EventName(),
			"error", err.Error(),
		)
		return err
	}

	return nil
}

// TryPublish 以“尽力投递”语义发布：主写已落库，审计旁路失败只留痕，不拖垮请求。
//
// 需要强保证（如必须回滚主事务）的调用方应直接用 Publish。
func TryPublish(ctx context.Context, bus events.Bus, evt events.DomainEvent) {
	_ = Publish(ctx, bus, evt)
}
