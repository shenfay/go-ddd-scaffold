package listener

import (
	"context"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 审计事件状态，与 audit_logs.status 列取值一致
const (
	statusSuccess = "SUCCESS"
	statusFailed  = "FAILED"
)

// AuditLogListener 审计日志事件监听器
// 订阅安全相关领域事件，将结果写入审计日志表
type AuditLogListener struct {
	repo repository.AuditLogRepository
}

// NewAuditLogListener 创建审计日志监听器实例
func NewAuditLogListener(repo repository.AuditLogRepository) *AuditLogListener {
	return &AuditLogListener{repo: repo}
}

// HandleUserLoggedIn 处理用户登录成功事件
func (l *AuditLogListener) HandleUserLoggedIn(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedIn](evt)
	if err != nil {
		return err
	}
	uaInfo := utils.ParseUserAgent(e.UserAgent)

	return l.repo.Save(ctx, &repository.AuditLog{
		UserID:    e.UserID,
		Email:     e.Email,
		Action:    e.EventName(),
		Status:    statusSuccess,
		IP:        e.IP,
		UserAgent: e.UserAgent,
		Device:    uaInfo.Device,
		Browser:   uaInfo.Browser,
		OS:        uaInfo.OS,
		Metadata: map[string]interface{}{
			"ip":         e.IP,
			"user_agent": e.UserAgent,
			"device":     uaInfo.Device,
			"browser":    uaInfo.Browser,
			"os":         uaInfo.OS,
		},
	})
}

// HandleLoginFailed 处理用户登录失败事件
func (l *AuditLogListener) HandleLoginFailed(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.LoginFailed](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, &repository.AuditLog{
		UserID: e.UserID,
		Email:  e.Email,
		Action: e.EventName(),
		Status: statusFailed,
		IP:     e.IP,
		Metadata: map[string]interface{}{
			"user_id": e.UserID,
			"email":   e.Email,
			"ip":      e.IP,
			"reason":  e.Reason,
		},
	})
}

// HandleAccountLocked 处理账户锁定事件
func (l *AuditLogListener) HandleAccountLocked(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.AccountLocked](evt)
	if err != nil {
		return err
	}
	return l.repo.Save(ctx, &repository.AuditLog{
		UserID: e.UserID,
		Email:  e.Email,
		Action: e.EventName(),
		Status: statusFailed,
		IP:     e.IP,
		Metadata: map[string]interface{}{
			"user_id":         e.UserID,
			"email":           e.Email,
			"ip":              e.IP,
			"failed_attempts": e.FailedAttempts,
			"locked_until":    utils.FormatRFC3339(e.LockedUntil),
		},
	})
}

// HandleDeviceSessionsEvicted 处理会话超限被驱逐事件
//
// “哪次登录把哪些设备挤下线”是典型的账号接管线索，因此与登录失败/锁定一样进审计。
// 对被驱逐的会话而言这是一次强制终止，状态记为 FAILED，便于下游按异常安全事件检索；
// 元数据只放会话 ID（非凭证），绝不写入任何令牌明文。
func (l *AuditLogListener) HandleDeviceSessionsEvicted(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.DeviceSessionsEvicted](evt)
	if err != nil {
		return err
	}
	uaInfo := utils.ParseUserAgent(e.UserAgent)

	return l.repo.Save(ctx, &repository.AuditLog{
		UserID:    e.UserID,
		Email:     e.Email,
		Action:    e.EventName(),
		Status:    statusFailed,
		IP:        e.IP,
		UserAgent: e.UserAgent,
		Device:    uaInfo.Device,
		Browser:   uaInfo.Browser,
		OS:        uaInfo.OS,
		Metadata: map[string]interface{}{
			"revoked_session_ids": e.RevokedSessionIDs,
			"revoked_count":       len(e.RevokedSessionIDs),
			"ip":                  e.IP,
			"device":              uaInfo.Device,
		},
	})
}

// HandleUserProfileUpdated 处理用户资料更新事件
//
// 邮箱变更会直接影响后续登录与找回凭据，属于安全事件，因此计入审计日志。
func (l *AuditLogListener) HandleUserProfileUpdated(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserProfileUpdated](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, &repository.AuditLog{
		UserID: e.UserID,
		Email:  e.Email,
		Action: e.EventName(),
		Status: statusSuccess,
		Metadata: map[string]interface{}{
			"user_id": e.UserID,
			"email":   e.Email,
		},
	})
}
