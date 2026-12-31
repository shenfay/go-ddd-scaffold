package listener

import (
	"context"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/infra/repository"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// ActivityLogListener 活动日志事件监听器
// 订阅用户可感知的操作轨迹，写入活动日志表供"最近活动"查询
type ActivityLogListener struct {
	repo repository.ActivityLogRepository
}

// NewActivityLogListener 创建活动日志监听器实例
func NewActivityLogListener(repo repository.ActivityLogRepository) *ActivityLogListener {
	return &ActivityLogListener{repo: repo}
}

// HandleUserRegistered 处理用户注册事件
func (l *ActivityLogListener) HandleUserRegistered(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserRegistered](evt)
	if err != nil {
		return err
	}

	return l.repo.Create(ctx, &repository.ActivityLog{
		UserID: e.UserID,
		Action: e.EventName(),
		Metadata: map[string]interface{}{
			"email":     e.Email,
			"timestamp": utils.FormatRFC3339(e.Timestamp),
		},
	})
}

// HandleUserLoggedIn 处理用户登录事件
func (l *ActivityLogListener) HandleUserLoggedIn(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedIn](evt)
	if err != nil {
		return err
	}
	uaInfo := utils.ParseUserAgent(e.UserAgent)

	return l.repo.Create(ctx, &repository.ActivityLog{
		UserID: e.UserID,
		Action: e.EventName(),
		Metadata: map[string]interface{}{
			"email":      e.Email,
			"ip":         e.IP,
			"user_agent": e.UserAgent,
			"device":     uaInfo.Device,
			"browser":    uaInfo.Browser,
			"os":         uaInfo.OS,
			"timestamp":  utils.FormatRFC3339(e.Timestamp),
		},
	})
}

// HandleUserLoggedOut 处理用户登出事件
func (l *ActivityLogListener) HandleUserLoggedOut(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedOut](evt)
	if err != nil {
		return err
	}

	return l.repo.Create(ctx, &repository.ActivityLog{
		UserID: e.UserID,
		Action: e.EventName(),
		Metadata: map[string]interface{}{
			"email":     e.Email,
			"timestamp": utils.FormatRFC3339(e.Timestamp),
		},
	})
}

// HandleTokenRefreshed 处理Token刷新事件
//
// 元数据只记录会话维度（IP/设备），不记录令牌明文。
func (l *ActivityLogListener) HandleTokenRefreshed(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.TokenRefreshed](evt)
	if err != nil {
		return err
	}
	return l.repo.Create(ctx, &repository.ActivityLog{
		UserID: e.UserID,
		Action: e.EventName(),
		Metadata: map[string]interface{}{
			"ip":        e.IP,
			"device":    e.Device,
			"timestamp": utils.FormatRFC3339(e.Timestamp),
		},
	})
}
