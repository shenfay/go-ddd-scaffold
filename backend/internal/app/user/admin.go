package user

import (
	"context"
	"errors"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/app/appevent"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	pkgerrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// ErrMissingActor 管理操作缺少执行者身份。
//
// 与审计查询侧同理：这条断言拦的不是客户端（路由已在鉴权之后），而是"忘记传身份"的调用方。
// 角色变更若允许匿名执行者，审计表里就会出现"有人被提权但查不到是谁提的"的断链记录。
//
// 实体定义在 pkg/errors，本包只保留导出别名：既有调用方的 errors.Is(user.ErrMissingActor)
// 与对外导入名不变，但全仓只剩一条哨兵，不会再出现"名字相同、errors.Is 为 false"的分裂。
var ErrMissingActor = pkgerrors.ErrMissingActor

// AdminUserSummary / AdminUserPage 定义在 dto.go，与其他视图对象同处一地。

// ListUsers 分页检索用户，供管理员侧使用。
//
// 与自持查询不同，这里不强制 UserID 条件：跨用户检索正是管理员能力的全部内容，
// 越权防线由路由上的 RequireAdmin 中间件负责，因此本方法只在被 admin 路由调用时才安全。
func (s *Service) ListUsers(ctx context.Context, q user.UserQuery) (*AdminUserPage, error) {
	normalized, err := q.Normalize()
	if err != nil {
		return nil, err
	}

	users, total, err := s.userRepo.List(ctx, normalized)
	if err != nil {
		return nil, err
	}

	return &AdminUserPage{
		Items:  ToAdminUserSummaries(users),
		Total:  total,
		Limit:  normalized.Page.Limit,
		Offset: normalized.Page.Offset,
	}, nil
}

// SetUserRole 变更目标用户的角色，并把变更写入审计链路。
//
// actorID 必须是已通过管理员校验的当前登录者；本方法不重复判定权限（判定只在一处发生），
// 但坚持要求执行者身份，否则审计记录会失去取证价值。
// 幂等重试（目标已是该角色）不落库也不发事件，判定依据是仓储锁内回传的真实前值，
// 让重试保持无痕。
func (s *Service) SetUserRole(ctx context.Context, actorID, targetUserID string, role user.Role) (*AdminUserSummary, error) {
	if strings.TrimSpace(actorID) == "" {
		return nil, ErrMissingActor
	}

	// 非法角色先行拒绝：否则它会落进"降级"分支，拿一个乱值换来
	// "不能降级最后一个管理员"的提示，把客户端的参数错误说成服务端的状态冲突
	if !role.Valid() {
		return nil, user.InvalidRoleError()
	}

	target, err := s.userRepo.FindByID(ctx, strings.TrimSpace(targetUserID))
	if err != nil {
		// 仓储以 ErrNotFound 表达"查不到"，它经统一错误链路直接落到 404，
		// 不必在这里再判一次 nil
		return nil, err
	}

	// 降级守卫、角色写入与幂等判定都在同一个临界区内完成。此前"已是目标角色"
	// 的短路靠 app 层的聚合快照判定，但快照在竞态下会过期：要么把已被别处
	// 改过的目标误短路成漏写，要么让审计事件带着失真的 From 自环。
	// 仓储在锁内回传真实前值，守卫失败时返回领域哨兵 user.ErrLastAdmin，由接入层映射为 409。
	previous, err := s.userRepo.SetUserRoleGuarded(ctx, target.ID, role)
	if err != nil {
		return nil, err
	}

	// 写入成功后才推进内存聚合：反过来的话，被守卫拒绝的那一次会把实体
	// 留在新角色上，仓储一旦复用同一实例（缓存或批量重建）就能绕过守卫落库。
	if _, err := target.GrantRole(role); err != nil {
		return nil, err
	}

	// 幂等重试（DB 本就是目标角色）没有产生任何变化，不发事件；
	// 事件的 From 用事务内真实前值而非快照，竞态下审计记录依然可信
	if previous != role {
		appevent.TryPublish(ctx, s.eventBus, user.NewUserRoleChangedEvent(target.ID, target.Email, actorID, previous, role))
	}

	return ToAdminUserSummary(target), nil
}

// IsAdmin 报告指定用户当前是否具备管理员权限。
//
// 必须回查数据库而不是信任访问令牌里的声明：角色是授权决策，一旦塞进 JWT
// 就被冻结成签发时刻的快照，被降权的管理员在令牌有效期内仍是管理员，
// 而撤销只能再引一套令牌黑名单，复杂度远超这次查询的成本。
// 用户不存在（令牌有效但账号已删）按无权限处理并留一条 warn，不把数据不一致伪装成 401。
func (s *Service) IsAdmin(ctx context.Context, userID string) (bool, error) {
	trimmed := strings.TrimSpace(userID)
	if trimmed == "" {
		return false, nil
	}

	target, err := s.userRepo.FindByID(ctx, trimmed)
	if errors.Is(err, userErr.ErrNotFound) {
		// 令牌有效但账号已删：按无权限处理并记下来源，不把数据不一致伪装成 401，
		// 也不让它升到 500——那会把一次正常的越权尝试误报成服务故障
		logger.WithTrace(ctx).Warnw("admin check against a missing account", "user_id", trimmed)
		return false, nil
	}
	if err != nil {
		return false, err
	}

	return target.Role.IsAdmin(), nil
}
