package activity

import (
	"context"
	"time"
)

// Repository 活动日志仓储端口。
//
// Save 与 List 之外不提供更新接口：活动记录是对"已发生操作"的事实陈述，
// 改写它没有业务含义。删除只有保留期清理这一个入口（DeleteBefore），
// 且只按时间切：按用户/动作定向删历史等于事后选择性地让审计叙述断档。
type Repository interface {
	// Save 追加一条活动记录
	Save(ctx context.Context, log *ActivityLog) error

	// List 按条件分页查询，并返回满足条件的总条数
	List(ctx context.Context, q Query) ([]*ActivityLog, int64, error)

	// DeleteBefore 删除 created_at 早于 before 的记录，单次最多 limit 行，
	// 返回实际删除行数。分批语义由端口保证：调用方循环直到返回值 < limit，
	// 大表一次性 DELETE 会长时间持锁并膨胀 WAL
	DeleteBefore(ctx context.Context, before time.Time, limit int) (int64, error)
}
