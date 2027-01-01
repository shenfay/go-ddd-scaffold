package listener

import (
	"context"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// AuditLogListener 审计日志事件监听器
//
// 订阅安全相关领域事件，落成审计记录。写入统一走 audit 聚合的构造器：
// IP/UA/设备等请求维度由 FromRequest 一次写齐（含 UA 解析），
// metadata 只放该事件独有的线索，不再重复存放列里已有的事实。
type AuditLogListener struct {
	repo audit.Repository
}

// NewAuditLogListener 创建审计日志监听器实例
func NewAuditLogListener(repo audit.Repository) *AuditLogListener {
	return &AuditLogListener{repo: repo}
}

// HandleUserRegistered 处理用户注册事件
//
// 与 HandleUserRoleChanged 同一口径：执行者只进 metadata.actor_id，user_id 始终是被建号的人。
// 自助注册 ActorID 为空（本人操作、无第三方执行者），此时不写 actor_id 键，
// 避免下游把"没有执行者"误读成"执行者是空字符串"这种可疑数据。
// 注册是一个完成的事实，状态为 SUCCESS；失败分支（邮箱已存在）在设计上不产生事件。
// 该事件不携带请求维度（IP/UA），因此不调 FromRequest：宁缺毋滥。
func (l *AuditLogListener) HandleUserRegistered(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserRegistered](evt)
	if err != nil {
		return err
	}

	log := audit.NewSuccess(e.UserID, e.Email, e.EventName()).OccurredAt(e.Timestamp)
	if e.ActorID != "" {
		log.WithMetadata("actor_id", e.ActorID)
	}

	return l.repo.Save(ctx, log)
}

// HandleUserLoggedIn 处理用户登录成功事件
func (l *AuditLogListener) HandleUserLoggedIn(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserLoggedIn](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewSuccess(e.UserID, e.Email, e.EventName()).
		FromRequest(e.IP, e.UserAgent).
		OccurredAt(e.Timestamp))
}

// HandleLoginFailed 处理用户登录失败事件
//
// reason 只进审计链路，不出现在任何对外响应里，避免账号存在性被枚举。
func (l *AuditLogListener) HandleLoginFailed(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.LoginFailed](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewFailed(e.UserID, e.Email, e.EventName()).
		FromRequest(e.IP, "").
		OccurredAt(e.Timestamp).
		WithMetadata("reason", e.Reason))
}

// HandleAccountLocked 处理账户锁定事件
func (l *AuditLogListener) HandleAccountLocked(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.AccountLocked](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewFailed(e.UserID, e.Email, e.EventName()).
		FromRequest(e.IP, "").
		OccurredAt(e.Timestamp).
		WithMetadata("failed_attempts", e.FailedAttempts).
		WithMetadata("locked_until", utils.FormatRFC3339(e.LockedUntil)))
}

// HandleDeviceSessionsEvicted 处理会话超限被驱逐事件
//
// "哪次登录把哪些设备挤下线"是典型的账号接管线索，因此与登录失败/锁定一样进审计。
// 对被驱逐的会话而言这是一次强制终止，状态记为 FAILED，便于下游按异常安全事件检索；
// 元数据只放会话 ID（非凭证），绝不写入任何令牌明文。
func (l *AuditLogListener) HandleDeviceSessionsEvicted(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.DeviceSessionsEvicted](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewFailed(e.UserID, e.Email, e.EventName()).
		FromRequest(e.IP, e.UserAgent).
		OccurredAt(e.Timestamp).
		WithMetadata("revoked_session_ids", e.RevokedSessionIDs).
		WithMetadata("revoked_count", len(e.RevokedSessionIDs)))
}

// HandleUserProfileUpdated 处理用户资料更新事件
//
// 邮箱变更会直接影响后续登录与找回凭据，属于安全事件，因此计入审计日志。
// 该事件除"谁在何时改了资料"外没有额外线索，故 metadata 保持为空。
func (l *AuditLogListener) HandleUserProfileUpdated(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserProfileUpdated](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewSuccess(e.UserID, e.Email, e.EventName()).
		OccurredAt(e.Timestamp))
}

// HandleUserRoleChanged 处理授权角色变更事件
//
// 记录主体是被变更的用户（因此本人可在自持安全事件里看到自己被提权），
// 而执行者只能从 metadata.actor_id 回溯：audit_logs 只有一个 user_id 列，
// 把执行者塞进该行会把"谁的权限变了"这条主线搞错。
// 状态固定为 SUCCESS：应用层只在实体已改完并落库后才发事件，
// 失败的尝试根本不会进入这条链路。
func (l *AuditLogListener) HandleUserRoleChanged(ctx context.Context, evt events.DomainEvent) error {
	e, err := asEvent[*user.UserRoleChanged](evt)
	if err != nil {
		return err
	}

	return l.repo.Save(ctx, audit.NewSuccess(e.UserID, e.Email, e.EventName()).
		OccurredAt(e.Timestamp).
		WithMetadata("actor_id", e.ActorID).
		WithMetadata("from", e.From).
		WithMetadata("to", e.To))
}
