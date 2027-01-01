package user

import (
	"context"
	"errors"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/app/appevent"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// ErrMissingActor 管理操作缺少执行者身份。
//
// 与审计查询侧同理：这条断言拦的不是客户端（路由已在鉴权之后），而是"忘记传身份"的调用方。
// 角色变更若允许匿名执行者，审计表里就会出现"有人被提权但查不到是谁提的"的断链记录。
var ErrMissingActor = errors.New("operation actor is required")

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
// 返回 changed=false 的情况（目标已是该角色）不落库也不发事件，让幂等重试保持无痕。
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

	// 幂等短路：目标已是该角色时不落库也不发事件，
	// 否则审计时间线会被重试灌满第二条"角色变更"，分不清哪一次是真的提权
	if target.Role == role {
		return ToAdminUserSummary(target), nil
	}

	// 降级守卫必须排在实体变更之前：一旦改完再判，被拒的那次会把内存实体
	// 留在新角色上；而仓储若复用同一实例（缓存或批量重建），脏实体就能绕过守卫落库。
	// 模板项目没有自助提权入口，真正跌进"再无管理员"只能靠裸 SQL 恢复，
	// 往往意味着工单与停服，宁可拒绝这一次操作。
	if target.Role.IsAdmin() && !role.IsAdmin() {
		admins, err := s.userRepo.CountByRole(ctx, user.RoleAdmin)
		if err != nil {
			return nil, err
		}
		if admins <= 1 {
			return nil, user.ErrLastAdmin
		}
	}

	// changed 已由上面的幂等短路保证为 true，这里只取错误：
	// 角色写入与 UpdatedAt 仍由聚合自己完成，应用层不直接改实体字段
	previous := target.Role
	if _, err := target.GrantRole(role); err != nil {
		return nil, err
	}

	// 只回写角色列：此刻手里的 target 是一次读取的快照，整行 UPDATE 会把
	// 并发登录刚刚写入的 failed_attempts / locked_until 抹回读取时的值，
	// 相当于一次提权请求顺手帮人解了锁定
	if err := s.userRepo.UpdateRole(ctx, target.ID, role); err != nil {
		return nil, err
	}

	// From 必须取变更前捕获的 previous：GrantRole 已就地改写了 target.Role，
	// 重读一次只会得到 From==To 的自环记录，恰好丢掉了审计唯一关心的"从哪来"
	appevent.TryPublish(ctx, s.eventBus, user.NewUserRoleChangedEvent(target.ID, target.Email, actorID, previous, role))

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
