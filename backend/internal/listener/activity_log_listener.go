package listener

import (
	"context"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// ActivityLogListener 活动日志事件监听器
//
// 订阅用户可感知的操作轨迹，写入活动日志表供"最近活动"查询。
// activity_logs 只有 user_id/action/metadata/created_at 四列，请求维度只能落在
// metadata 里；发生时间则统一用 OccurredAt 表达，不再重复塞一个 timestamp 键。
type ActivityLogListener struct {
	repo activity.Repository
}

// NewActivityLogListener 创建活动日志监听器实例
func NewActivityLogListener(repo activity.Repository) *ActivityLogListener {
	return &ActivityLogListener{repo: repo}
}

// HandleUserRegistered 处理用户注册事件
func (l *ActivityLogListener) HandleUserRegistered(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserRegistered](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, activity.New(e.UserID, e.EventName()).
		OccurredAt(e.Timestamp).
		WithMetadata("email", e.Email))
}

// HandleUserLoggedIn 处理用户登录事件
func (l *ActivityLogListener) HandleUserLoggedIn(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedIn](evt)
	if err != nil {
		return err
	}
	uaInfo := utils.ParseUserAgent(e.UserAgent)

	return l.repo.Save(ctx, activity.New(e.UserID, e.EventName()).
		OccurredAt(e.Timestamp).
		WithMetadata("email", e.Email).
		WithMetadata("ip", e.IP).
		WithMetadata("user_agent", e.UserAgent).
		WithMetadata("device", uaInfo.Device).
		WithMetadata("browser", uaInfo.Browser).
		WithMetadata("os", uaInfo.OS))
}

// HandleUserLoggedOut 处理用户登出事件
func (l *ActivityLogListener) HandleUserLoggedOut(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedOut](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, activity.New(e.UserID, e.EventName()).
		OccurredAt(e.Timestamp).
		WithMetadata("email", e.Email))
}

// HandleTokenRefreshed 处理Token刷新事件
//
// 元数据只记录会话维度（IP/设备），不记录令牌明文。
func (l *ActivityLogListener) HandleTokenRefreshed(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.TokenRefreshed](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, activity.New(e.UserID, e.EventName()).
		OccurredAt(e.Timestamp).
		WithMetadata("ip", e.IP).
		WithMetadata("device", e.Device))
}
