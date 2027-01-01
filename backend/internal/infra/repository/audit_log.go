package repository

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// AuditLogPO 审计日志持久化对象。
//
// 表结构以 migrations/005_create_audit_logs_table.up.sql 为准：项目不使用 AutoMigrate，
// 这里的 tag 只用于声明列名与类型，索引名与迁移保持一致，避免读者误以为改 tag 就能建索引。
type AuditLogPO struct {
	ID        string         `gorm:"primaryKey;type:varchar(50)" json:"id"`
	UserID    string         `gorm:"type:varchar(50);not null;index:idx_audit_logs_user_id" json:"user_id"`
	Email     string         `gorm:"type:varchar(255)" json:"email"`
	Action    string         `gorm:"type:varchar(50);not null;index:idx_audit_logs_action" json:"action"`
	Status    string         `gorm:"type:varchar(20);not null;index:idx_audit_logs_status" json:"status"`
	IP        string         `gorm:"column:ip;type:varchar(45)" json:"ip"`
	UserAgent string         `gorm:"column:user_agent;type:varchar(500)" json:"user_agent"`
	Device    string         `gorm:"type:varchar(100)" json:"device"`
	Browser   string         `gorm:"type:varchar(50)" json:"browser"`
	OS        string         `gorm:"column:os;type:varchar(50)" json:"os"`
	Metadata  audit.Metadata `gorm:"type:jsonb;default:'{}'::jsonb;serializer:json" json:"metadata"`
	CreatedAt time.Time      `gorm:"not null;index:idx_audit_logs_created_at_desc" json:"created_at"`
}

// TableName 指定表名为 audit_logs
func (AuditLogPO) TableName() string {
	return "audit_logs"
}

// ToDomain 从持久化对象重建领域实体。
//
// 重建不走 NewSuccess/NewFailed：那两条路径会重新生成 ID 与时间戳，
// 而这里的职责正是原样还原一条已经发生过的记录。
func (po *AuditLogPO) ToDomain() *audit.AuditLog {
	metadata := po.Metadata
	if metadata == nil {
		metadata = audit.Metadata{}
	}

	return &audit.AuditLog{
		ID:        po.ID,
		UserID:    po.UserID,
		Email:     po.Email,
		Action:    po.Action,
		Status:    audit.Status(po.Status),
		IP:        po.IP,
		UserAgent: po.UserAgent,
		Device:    po.Device,
		Browser:   po.Browser,
		OS:        po.OS,
		Metadata:  metadata,
		CreatedAt: po.CreatedAt,
	}
}

// ToAuditLogPO 从领域模型转换；nil 元数据写成空对象，
// 避免 jsonb 列落进 null 后下游需要两套判空逻辑。
func ToAuditLogPO(log *audit.AuditLog) *AuditLogPO {
	metadata := log.Metadata
	if metadata == nil {
		metadata = audit.Metadata{}
	}

	return &AuditLogPO{
		ID:        log.ID,
		UserID:    log.UserID,
		Email:     log.Email,
		Action:    log.Action,
		Status:    log.Status.String(),
		IP:        log.IP,
		UserAgent: log.UserAgent,
		Device:    log.Device,
		Browser:   log.Browser,
		OS:        log.OS,
		Metadata:  metadata,
		CreatedAt: log.CreatedAt,
	}
}

// auditLogRepository 审计日志仓储的 GORM 实现
type auditLogRepository struct {
	db *gorm.DB
}

// NewAuditLogRepository 创建审计日志仓储；端口定义在领域层，此处只提供实现
func NewAuditLogRepository(db *gorm.DB) audit.Repository {
	return &auditLogRepository{db: db}
}

// Save 追加一条审计记录
func (r *auditLogRepository) Save(ctx context.Context, log *audit.AuditLog) error {
	if log.ID == "" {
		log.ID = utils.GenerateID()
	}

	return r.db.WithContext(ctx).Create(ToAuditLogPO(log)).Error
}

// auditLogRow 查询行：在持久化对象之上挂一个窗口函数列，
// 让总数与当页数据来自同一条语句，避免两次往返之间被写入新记录而前后不一致。
type auditLogRow struct {
	AuditLogPO
	Total int64 `gorm:"column:total"`
}

// List 按条件分页查询审计记录并返回总条数。
//
// 入参在这里再过一次 Normalize，不是重复劳动：仓储直接决定 LIMIT 子句，
// 一旦调用方漏了归一化，Limit=0 会静默返回空集，与"确实没有记录"无法区分。
func (r *auditLogRepository) List(ctx context.Context, q audit.Query) ([]*audit.AuditLog, int64, error) {
	normalized, err := q.Normalize()
	if err != nil {
		return nil, 0, err
	}

	table := AuditLogPO{}.TableName()
	build := r.db.WithContext(ctx).Table(table)
	if normalized.UserID != "" {
		// 自持查询的主路径，命中 idx_audit_logs_user_created(user_id, created_at DESC)
		build = build.Where("user_id = ?", normalized.UserID)
	}
	if len(normalized.Actions) > 0 {
		build = build.Where("action IN ?", normalized.Actions)
	}
	if normalized.Status != "" {
		build = build.Where("status = ?", normalized.Status.String())
	}
	if !normalized.TimeRange.From.IsZero() {
		build = build.Where("created_at >= ?", normalized.TimeRange.From)
	}
	if !normalized.TimeRange.To.IsZero() {
		// 闭开区间 [From, To)：边界时刻只归属一个区间，翻页与按天聚合都不会重复计数
		build = build.Where("created_at < ?", normalized.TimeRange.To)
	}

	var rows []auditLogRow
	if err := build.
		Select(table + ".*, COUNT(*) OVER () AS total").
		Order("created_at DESC").
		Limit(normalized.Page.Limit).
		Offset(normalized.Page.Offset).
		Scan(&rows).Error; err != nil {
		return nil, 0, err
	}

	logs := make([]*audit.AuditLog, 0, len(rows))
	for i := range rows {
		logs = append(logs, rows[i].ToDomain())
	}

	// 空结果集里读不到窗口函数列，总数取 0；非空时各行 total 相同，取首行即可
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	}

	return logs, total, nil
}
