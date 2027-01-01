package user

import (
	"context"
	"time"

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
// 写入方法按"改哪几列"分档，而不是只留一个整行 Save：Create 新增、
// Update 整行更新（仅管理端全量覆盖）、UpdateRole/SetUserRoleGuarded 单列、
// RecordLoginFailure/RecordLoginSuccess/UpdateEmail 按业务动作写自己那几列。
// 早先还有个 Save 试图一口吃掉"先查再决定建还是改"，结果是每次写入多一个 SELECT，
// 且调用方无从表达自己到底是在建号还是在改档，因此随三个调用点一起收敛到显式方法。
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

	// Update 整行更新用户（管理端全量覆盖等一次改多字段且持有完整聚合的场景）。
	//
	// 认证热路径禁用：登录链路手里的 u 是一次读取的快照，整行回写会把
	// 快照之后由并发请求推进的 failed_attempts / locked_until / role 抹回读取时的值
	// （丢失更新）——表现为"爆破永远锁不住账号"与"管理员刚降的权又复活"。
	// 单字段变更一律走下面的按列方法，不要用本方法顺手带过去。
	Update(ctx context.Context, user *User) error

	// RecordLoginFailure 以单条原子更新记录一次登录失败，返回递增后的失败次数
	// 与"本次失败是否刚好触发锁定"。
	//
	// 为什么必须由数据库做这件事：锁定阈值是跨请求的计数，先读后写会在并发爆破下
	// 丢计数（两个请求都读到 3、都写回 4，阈值永远到不了），而锁定失效等于
	// 口令枚举没有成本。计数递增、"过期锁定重新起算"、"有效锁定期不延长"三条判定
	// 全在一条 UPDATE 里完成，才与聚合侧的 IncrementFailedAttempts 同语义。
	// maxAttempts / lockoutDuration 传非正值时回落到领域默认值（与实体同一兜底口径）。
	RecordLoginFailure(
		ctx context.Context,
		userID string,
		maxAttempts int,
		lockoutDuration time.Duration,
	) (failedAttempts int, justLockedOut bool, err error)

	// RecordLoginSuccess 只写认证要重置的那几列：failed_attempts 归零、locked_until 清空、
	// last_login_at 与 updated_at。其余列（role / locked / password）由各自的用例负责，
	// 认证路径没有资格顺手改写它们，否则一次登录就能把管理员刚做的变更回滚。
	RecordLoginSuccess(ctx context.Context, userID string, lastLoginAt time.Time) error

	// UpdateEmail 按列写回邮箱绑定变更。
	//
	// 连同 email_verified 一起置假是领域规则（换绑后原验证结果作废，见 User.UpdateEmail）：
	// 只写 email 会让账号带着旧邮箱的"已验证"状态继续存在。
	UpdateEmail(ctx context.Context, userID, email string) error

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
	//
	// 注意：本方法是独立的一次读取，与后续写入之间必然存在时间窗，因此
	// 不能单靠它做降级守卫（两个仅存管理员被并发降级时会双双通过计数预检）。
	// 守卫请用 SetUserRoleGuarded；本方法保留给统计与展示类调用方。
	CountByRole(ctx context.Context, role Role) (int64, error)

	// SetUserRoleGuarded 在单个事务内完成"最后一个管理员"守卫与角色写入，
	// 并回传事务内读到的真实前值 previous。
	//
	// 与 CountByRole + UpdateRole 两步写的区别正是它存在的全部理由：
	// 数完再改之间有一次并发窗口，两个仅存管理员被同时降级时双双通过预检，
	// 系统跌入"再无管理员"的不可逆状态（模板项目无自助提权入口，只能裸 SQL 恢复）。
	// 实现侧需在临界区内加锁串行化，并在拒绝时返回领域哨兵 ErrLastAdmin，
	// 由接入层翻译成 409。
	//
	// 回传 previous 是为了把"是否真的改了"的判定也收进临界区：调用方手里的
	// 聚合是一次读取的快照，靠快照做幂等短路或审计 From 都会在竞态下失真
	// （自环事件、漏写）；previous == role 即本次为幂等重试、未产生任何写入。
	SetUserRoleGuarded(ctx context.Context, userID string, role Role) (previous Role, err error)
}
