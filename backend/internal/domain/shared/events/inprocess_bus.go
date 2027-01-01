package events

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
)

// InProcessBus 进程内事件总线
// 基于 sync.RWMutex 实现线程安全的同步事件发布/订阅
type InProcessBus struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
}

// NewInProcessBus 创建进程内事件总线
func NewInProcessBus() *InProcessBus {
	return &InProcessBus{
		handlers: make(map[string][]Handler),
	}
}

// Publish 发布领域事件：逐个调用订阅了该事件名的 Handler，按注册顺序执行。
//
// 两条纪律都是为了让"一个订阅者出问题"不波及其他订阅者：
//   - 首错不中断：审计、活动、通知是彼此独立的旁路消费者，审计写失败没有资格
//     让活动记录也跟着不落，否则一个消费者的故障会放大成整条可观测性缺失；
//     所有错误用 errors.Join 聚合返回，调用方仍能感知到"有东西没做成功"。
//   - panic 被隔离：Handler 里一次 nil 解引用若直接冒泡，会打穿发起业务请求的调用栈，
//     把一个已经成功的写操作变成 500（甚至让 net/http 恢复成连接重置）。
//     这里 recover 成 error，把崩溃降级为可观测的失败。
//
// Handler 切片先在读锁内拷贝一份再到锁外执行：Handler 是同步执行的，
// 若持锁调用，一个耗时（或阻塞）的订阅者会把 Subscribe 一起卡住。
func (b *InProcessBus) Publish(ctx context.Context, event DomainEvent) error {
	if event == nil {
		return errors.New("events: cannot publish a nil event")
	}

	b.mu.RLock()
	registered := b.handlers[event.EventName()]
	handlers := make([]Handler, len(registered))
	copy(handlers, registered)
	b.mu.RUnlock()

	if len(handlers) == 0 {
		return nil
	}

	var errs []error
	for _, handler := range handlers {
		if err := safeDispatch(ctx, handler, event); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// safeDispatch 执行单个 Handler，并把 panic 转为 error。
//
// 完整堆栈直接进 error：调用方（appevent 的投递封装）负责把它写进
// 带 trace_id 的日志，而事件链路上没有第二个现场保存点；若只留一行摘要，
// panic 的真实位置就永久丢失了。
func safeDispatch(ctx context.Context, handler Handler, event DomainEvent) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("events: handler for %q panicked: %v\n%s",
				event.EventName(), r, debug.Stack())
		}
	}()

	return handler(ctx, event)
}

// Subscribe 订阅指定类型的领域事件
// 支持运行时动态注册，线程安全
//
// 重复订阅不做去重：Handler 是函数类型，Go 里函数值除与 nil 比较外不可比较，
// 用 reflect 取代码指针又会把"同一方法、不同接收者"误判成重复（那是两个合法订阅）。
// 装配层因此必须只在启动时注册一次——cmd/api 与 cmd/worker 正是这么做的。
// 这里只拦住 nil：nil Handler 会在 Publish 时被调用并当场 panic，而 Subscribe 的
// 契约无返回值（接口方法签名已固定），只能选择静默丢弃而不是留一个必爆的条目。
func (b *InProcessBus) Subscribe(eventName string, handler Handler) {
	if handler == nil {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[eventName] = append(b.handlers[eventName], handler)
}
