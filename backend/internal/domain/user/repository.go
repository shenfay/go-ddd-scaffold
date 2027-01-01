package user

import (
	"context"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
)

// UserQuery 管理员侧的用户检索条件。
//
// 与 audit.Query 同一套分页口径（约束集中在 domain/shared），
// 这样前端分页组件在不同资源上拿到的 limit/total 语义不会不一致。
type UserQuery struct {
	// Role 为空表示不按角色过滤；取值非法时由 Normalize 报错而非静默忽略
	Role Role
	Page shared.Page
}

// Normalize 校验并补齐查询条件，规则与审计侧一致（越界报错而非静默截断）
func (q UserQuery) Normalize() (UserQuery, error) {
	page, err := q.Page.Normalize()
	if err != nil {
		return UserQuery{}, err
	}

	if q.Role != "" && !q.Role.Valid() {
		return UserQuery{}, InvalidRoleError()
	}

	return UserQuery{Role: q.Role, Page: page}, nil
}

// UserRepository 用户仓储接口
//
// 写入方法只保留职责不重叠的三个：Create 新增、Update 整行更新（调用方持有
// 完整聚合时使用）、UpdateRole 单列更新。早先还有个 Save 试图一口吃掉
// "先查再决定建还是改"，结果是每次写入多一个 SELECT，且调用方无从表达自己
// 到底是在建号还是在改档，因此随三个调用点一起收敛到显式方法。
type UserRepository interface {
	// Create 创建用户。邮箱已被占用时应返回 pkg/errors/user.ErrEmailAlreadyExists，
	// 而不是把唯一索引冲突原样抛出去（那会落到 500）
	Create(ctx context.Context, user *User) error

	// FindByID 根据 ID 查找用户
	FindByID(ctx context.Context, id string) (*User, error)

	// FindByEmail 根据邮箱查找用户
	FindByEmail(ctx context.Context, email string) (*User, error)

	// ExistsByEmail 检查邮箱是否存在。
	//
	// 错误必须随结果一起返回：吞掉错误会让查重把它当成"邮箱未被占用"，
	// 于是本应返回 409 的重复注册变成撞唯一索引的 500。
	ExistsByEmail(ctx context.Context, email string) (bool, error)

	// Update 整行更新用户（资料变更等一次改多字段的场景）
	Update(ctx context.Context, user *User) error

	// UpdateRole 只更新角色与更新时间两列。
	//
	// 单列写而不是整行回写，是为了避开一类隐蔽的权限回升：并发登录正在把
	// failed_attempts / locked_until 推进时，一次基于旧快照的整行 UPDATE 会把
	// 它们一并抹回读取时的值——被临时锁定的账号因此重新可登录。
	// 角色变更只需要改自己那一列，就没有资格顺手动别的列。
	UpdateRole(ctx context.Context, userID string, role Role) error

	// List 按条件分页返回用户，并给出满足条件的总数（不受 limit 影响）
	List(ctx context.Context, q UserQuery) ([]*User, int64, error)

	// CountByRole 统计指定角色的用户数。
	//
	// 它存在的唯一理由是把"系统里再无管理员"这条死路拦住：
	// 降级最后一个 admin 后，除了裸 SQL 没有任何入口能再授予角色。
	CountByRole(ctx context.Context, role Role) (int64, error)
}
