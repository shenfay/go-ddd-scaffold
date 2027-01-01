package auditlog

import (
	"context"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	pkgerrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// ErrMissingActor 查询缺少主体身份。
//
// 这条断言存在的意义不是拦客户端——路由已在 JWT 中间件之后——而是拦住"忘记传身份"的调用方。
// 原实现把空 user_id 直接送进 SQL，于是接口恒返回空列表且状态码为 200，
// 缺陷在监控与日志里完全不显形。显式报错让同类遗漏在第一次调用就暴露。
//
// 实体定义在 pkg/errors（与建号/角色变更共用同一条哨兵），本包只保留导出别名：
// 两侧各自 var 会让 errors.Is 在"看起来同类"的两个错误上静默返回 false，
// 接入层的分流也就跟着失效。
var ErrMissingActor = pkgerrors.ErrMissingActor

// QueryService 审计与活动日志的查询编排。
//
// 职责边界：把"调用者身份"钉进查询条件、把查询条件收敛为合法形态、把领域实体转成对外视图。
// 自持查询的越权判断只发生在覆写 UserID 这一处，不在 handler 里再判一次，
// 避免两处规则随时间漂移出缝隙。
//
// 管理员的跨用户检索（*ForAdmin）不覆写 UserID，但同样要求调用者身份：
// 它的安全性由路由上的 RequireAdmin 保证，userID 在此只用于拦住"忘了传主体"的装配错误。
//
// 响应契约：返回的记录不含任何令牌明文。审计记录里与会话相关的字段只有 session ID
// （可回显、非凭证），这是 DeviceSessionsEvicted 事件写入侧的约束，测试有回归断言。
type QueryService struct {
	auditRepo    audit.Repository
	activityRepo activity.Repository
}

// NewQueryService 创建查询服务；两个仓储端口按当前用例都是必需依赖
func NewQueryService(auditRepo audit.Repository, activityRepo activity.Repository) *QueryService {
	return &QueryService{auditRepo: auditRepo, activityRepo: activityRepo}
}

// ListSecurityEvents 分页查询指定用户的安全事件。
//
// q.UserID 会被 userID 覆盖，调用方无法借查询条件越界读取他人记录。
func (s *QueryService) ListSecurityEvents(ctx context.Context, userID string, q audit.Query) (*SecurityEventPage, error) {
	if err := checkActor(ctx, "security-events", userID); err != nil {
		return nil, err
	}

	normalized, err := q.Normalize()
	if err != nil {
		return nil, err
	}
	normalized.UserID = strings.TrimSpace(userID)

	logs, total, err := s.auditRepo.List(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &SecurityEventPage{
		Items:  ToAuditLogResponses(logs),
		Total:  total,
		Limit:  normalized.Page.Limit,
		Offset: normalized.Page.Offset,
	}, nil
}

// ListActivity 分页查询指定用户的操作轨迹；UserID 同样由调用方身份强制覆盖
func (s *QueryService) ListActivity(ctx context.Context, userID string, q activity.Query) (*ActivityPage, error) {
	if err := checkActor(ctx, "activity-logs", userID); err != nil {
		return nil, err
	}

	normalized, err := q.Normalize()
	if err != nil {
		return nil, err
	}
	normalized.UserID = strings.TrimSpace(userID)

	logs, total, err := s.activityRepo.List(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &ActivityPage{
		Items:  ToActivityLogResponses(logs),
		Total:  total,
		Limit:  normalized.Page.Limit,
		Offset: normalized.Page.Offset,
	}, nil
}

// checkActor 校验主体身份；身份为空说明装配链路出了问题（鉴权中间件未写入 user_id），
// 因此除了返回错误还带 trace_id 记一条 warn，便于把配置缺陷定位在日志里而不是留给用户猜。
func checkActor(ctx context.Context, scope, userID string) error {
	if strings.TrimSpace(userID) != "" {
		return nil
	}

	logger.WithTrace(ctx).Warnw("log query rejected: missing actor", "scope", scope)

	return ErrMissingActor
}

// ListSecurityEventsForAdmin 管理员侧的安全事件检索：q.UserID 由调用方决定，
// 留空即全库检索；本方法不判定调用方是否真是管理员（那道防线在路由中间件）。
func (s *QueryService) ListSecurityEventsForAdmin(ctx context.Context, actorID string, q audit.Query) (*SecurityEventPage, error) {
	if err := checkActor(ctx, "admin/security-events", actorID); err != nil {
		return nil, err
	}

	normalized, err := q.Normalize()
	if err != nil {
		return nil, err
	}
	normalized.UserID = strings.TrimSpace(normalized.UserID)

	logs, total, err := s.auditRepo.List(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &SecurityEventPage{
		Items:  ToAuditLogResponses(logs),
		Total:  total,
		Limit:  normalized.Page.Limit,
		Offset: normalized.Page.Offset,
	}, nil
}

// ListActivityForAdmin 管理员侧的活动轨迹检索，语义同 ListSecurityEventsForAdmin
func (s *QueryService) ListActivityForAdmin(ctx context.Context, actorID string, q activity.Query) (*ActivityPage, error) {
	if err := checkActor(ctx, "admin/activity-logs", actorID); err != nil {
		return nil, err
	}

	normalized, err := q.Normalize()
	if err != nil {
		return nil, err
	}
	normalized.UserID = strings.TrimSpace(normalized.UserID)

	logs, total, err := s.activityRepo.List(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &ActivityPage{
		Items:  ToActivityLogResponses(logs),
		Total:  total,
		Limit:  normalized.Page.Limit,
		Offset: normalized.Page.Offset,
	}, nil
}
