package activity

import "context"

// Repository 活动日志仓储端口。
//
// Save 与 List 之外不提供更新接口：活动记录是对"已发生操作"的事实陈述，
// 改写它没有业务含义。保留期清理会作为异步任务落在批次 7，届时再补 DeleteBefore，
// 现在放一个没有调用方的删除方法只会给端口增加误用面。
type Repository interface {
	// Save 追加一条活动记录
	Save(ctx context.Context, log *ActivityLog) error

	// List 按条件分页查询，并返回满足条件的总条数
	List(ctx context.Context, q Query) ([]*ActivityLog, int64, error)
}
