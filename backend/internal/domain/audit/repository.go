package audit

import "context"

// Repository 审计日志仓储端口。
//
// 只有写入与列表查询：审计记录不可变、不可删，因此端口上没有 Update/Delete，
// 也就无法通过仓储把一条既有记录改写成另一种结论。
type Repository interface {
	// Save 追加一条审计记录
	Save(ctx context.Context, log *AuditLog) error

	// List 按条件分页查询，并返回满足条件的总条数
	// 返回的 total 与当次查询在同一语句内计算，避免两次快照之间被写入新记录
	List(ctx context.Context, q Query) ([]*AuditLog, int64, error)
}
