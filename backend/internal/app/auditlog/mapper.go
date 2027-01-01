package auditlog

import (
	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// ToAuditLogResponse 领域实体转对外视图；时间统一用 RFC3339，与其余接口的时间字段保持一致
func ToAuditLogResponse(log *audit.AuditLog) AuditLogResponse {
	return AuditLogResponse{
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
		Metadata:  log.Metadata,
		CreatedAt: utils.FormatRFC3339(log.CreatedAt),
	}
}

// ToActivityLogResponse 活动记录转对外视图
func ToActivityLogResponse(log *activity.ActivityLog) ActivityLogResponse {
	return ActivityLogResponse{
		ID:        log.ID,
		Action:    log.Action,
		Metadata:  log.Metadata,
		CreatedAt: utils.FormatRFC3339(log.CreatedAt),
	}
}

// ToAuditLogResponses 批量转换；空输入返回长度 0 的非 nil 切片，
// 使 JSON 里 items 恒为 []，调用方不必为 null 写特判。
func ToAuditLogResponses(logs []*audit.AuditLog) []AuditLogResponse {
	items := make([]AuditLogResponse, 0, len(logs))
	for _, log := range logs {
		items = append(items, ToAuditLogResponse(log))
	}
	return items
}

// ToActivityLogResponses 批量转换，规则同上
func ToActivityLogResponses(logs []*activity.ActivityLog) []ActivityLogResponse {
	items := make([]ActivityLogResponse, 0, len(logs))
	for _, log := range logs {
		items = append(items, ToActivityLogResponse(log))
	}
	return items
}
