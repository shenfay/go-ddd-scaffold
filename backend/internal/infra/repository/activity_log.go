package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// ActivityLogPO 活动日志持久化对象（轻量级：只有用户、动作与元数据）
//
// 表结构以 migrations/006_create_activity_logs_table.up.sql 为准；
// 索引在迁移中创建，此处的 index tag 只作声明用途。
type ActivityLogPO struct {
	ID        string            `gorm:"primaryKey;type:varchar(50)" json:"id"`
	UserID    string            `gorm:"type:varchar(50);not null;index:idx_activity_logs_user_id" json:"user_id"`
	Action    string            `gorm:"type:varchar(50);not null;index:idx_activity_logs_action" json:"action"`
	Metadata  activity.Metadata `gorm:"type:jsonb;default:'{}'::jsonb;serializer:json" json:"metadata"`
	CreatedAt time.Time         `gorm:"not null;index:idx_activity_logs_created_at_desc" json:"created_at"`
}

// TableName 指定表名为 activity_logs
func (ActivityLogPO) TableName() string {
	return "activity_logs"
}

// ToDomain 从持久化对象重建领域实体
func (po *ActivityLogPO) ToDomain() *activity.ActivityLog {
	metadata := po.Metadata
	if metadata == nil {
		metadata = activity.Metadata{}
	}

	return &activity.ActivityLog{
		ID:        po.ID,
		UserID:    po.UserID,
		Action:    po.Action,
		Metadata:  metadata,
		CreatedAt: po.CreatedAt,
	}
}

// ToActivityLogPO 从领域模型转换
func ToActivityLogPO(log *activity.ActivityLog) *ActivityLogPO {
	metadata := log.Metadata
	if metadata == nil {
		metadata = activity.Metadata{}
	}

	return &ActivityLogPO{
		ID:        log.ID,
		UserID:    log.UserID,
		Action:    log.Action,
		Metadata:  metadata,
		CreatedAt: log.CreatedAt,
	}
}

// activityLogRepository 活动日志仓储的 GORM 实现
type activityLogRepository struct {
	db *gorm.DB
}

// NewActivityLogRepository 创建活动日志仓储；端口定义在领域层
func NewActivityLogRepository(db *gorm.DB) activity.Repository {
	return &activityLogRepository{db: db}
}

// Save 追加一条活动记录。
//
// 方法名与审计侧统一为 Save：原实现一个叫 Create、一个叫 Save，
// 同为 append-only 记录表却在端口上两套动词，会让调用方先去猜命名而非理解语义。
func (r *activityLogRepository) Save(ctx context.Context, log *activity.ActivityLog) error {
	if log.ID == "" {
		log.ID = utils.GenerateID()
	}

	return r.db.WithContext(ctx).Create(ToActivityLogPO(log)).Error
}

// activityLogRow 查询行：总数与当页数据来自同一条语句
type activityLogRow struct {
	ActivityLogPO
	Total int64 `gorm:"column:total"`
}

// List 按条件分页查询活动记录并返回总条数。
//
// 原实现里的 FindRecent(userID, limit) 已删除：它与 List(Limit=n) 完全同义，
// 保留两个入口只会让"最近活动"的排序规则有被改散的风险。
func (r *activityLogRepository) List(ctx context.Context, q activity.Query) ([]*activity.ActivityLog, int64, error) {
	normalized, err := q.Normalize()
	if err != nil {
		return nil, 0, err
	}

	table := ActivityLogPO{}.TableName()
	build := r.db.WithContext(ctx).Table(table)
	if normalized.UserID != "" {
		build = build.Where("user_id = ?", normalized.UserID)
	}
	if len(normalized.Actions) > 0 {
		build = build.Where("action IN ?", normalized.Actions)
	}
	if !normalized.TimeRange.From.IsZero() {
		build = build.Where("created_at >= ?", normalized.TimeRange.From)
	}
	if !normalized.TimeRange.To.IsZero() {
		build = build.Where("created_at < ?", normalized.TimeRange.To)
	}

	var rows []activityLogRow
	if err := build.
		Select(table + ".*, COUNT(*) OVER () AS total").
		Order("created_at DESC").
		Limit(normalized.Page.Limit).
		Offset(normalized.Page.Offset).
		Scan(&rows).Error; err != nil {
		return nil, 0, err
	}

	logs := make([]*activity.ActivityLog, 0, len(rows))
	for i := range rows {
		logs = append(logs, rows[i].ToDomain())
	}

	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	}

	return logs, total, nil
}

// DeleteBefore 分批删除早于 before 的活动记录，单次上限 limit 行。
//
// PG 不支持 DELETE ... LIMIT，故用“主键 IN 子查询”把取行与删行合成单语句：
// 子查询按 created_at 升序取一批，锁范围天然限于这一批；返回 RowsAffected
// 供调用方判断是否还有下一轮（< limit 即清理完毕）。
// limit <= 0 视为调用错误直接报错，不静默删全表。
func (r *activityLogRepository) DeleteBefore(ctx context.Context, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, errors.New("activity: DeleteBefore requires a positive limit")
	}

	table := ActivityLogPO{}.TableName()
	batch := r.db.WithContext(ctx).Table(table).
		Select("id").
		Where("created_at < ?", before).
		Order("created_at").
		Limit(limit)

	res := r.db.WithContext(ctx).Table(table).
		Where("id IN (?)", batch).
		Delete(nil)
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}
