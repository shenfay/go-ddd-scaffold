package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// UserPO 用户持久化对象
type UserPO struct {
	ID            string `gorm:"primaryKey;type:varchar(50)" json:"id"`
	Email         string `gorm:"uniqueIndex;type:varchar(255);not null" json:"email"`
	Password      string `gorm:"type:varchar(255);not null" json:"-"`
	EmailVerified bool   `gorm:"default:false" json:"email_verified"`
	Locked        bool   `gorm:"default:false" json:"locked"`
	// LockedUntil 临时锁定到期时间；为空表示未处于自动锁定中
	LockedUntil    *time.Time `gorm:"type:timestamptz" json:"locked_until"`
	FailedAttempts int        `gorm:"default:0" json:"failed_attempts"`
	// Role 授权角色；真实取值域由迁移 008 的 CHECK 约束限定，tag 只声明列
	Role        string    `gorm:"type:varchar(20);not null;default:user" json:"role"`
	LastLoginAt *TimeNull `json:"last_login_at"`
	CreatedAt   TimeNull  `json:"created_at"`
	UpdatedAt   TimeNull  `json:"updated_at"`
}

// TableName 指定表名为 users
func (UserPO) TableName() string {
	return "users"
}

// TimeNull 可空的时间类型
type TimeNull struct {
	Time  time.Time
	Valid bool
}

// Value 实现 driver.Valuer 接口
func (t TimeNull) Value() (driver.Value, error) {
	if !t.Valid {
		return nil, nil
	}
	return t.Time, nil
}

// Scan 实现 sql.Scanner 接口
func (t *TimeNull) Scan(value interface{}) error {
	if value == nil {
		t.Time = time.Time{}
		t.Valid = false
		return nil
	}

	switch v := value.(type) {
	case time.Time:
		t.Time = v
		t.Valid = true
		return nil
	default:
		return fmt.Errorf("failed to scan TimeNull: %v", value)
	}
}

// MarshalJSON 实现 JSON 序列化
func (t TimeNull) MarshalJSON() ([]byte, error) {
	if t.Valid {
		return json.Marshal(utils.FormatRFC3339(t.Time))
	}
	return json.Marshal(nil)
}

// UnmarshalJSON 实现 JSON 反序列化
func (t *TimeNull) UnmarshalJSON(data []byte) error {
	var s interface{}
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}

	if s == nil {
		t.Valid = false
		return nil
	}

	str, ok := s.(string)
	if !ok {
		return fmt.Errorf("invalid time value")
	}

	parsed, err := utils.ParseRFC3339(str)
	if err != nil {
		return err
	}

	t.Time = parsed
	t.Valid = true
	return nil
}

// ToDomain 转换为领域模型
func (po *UserPO) ToDomain() *user.User {
	if po == nil {
		return nil
	}

	createdAt := time.Time{}
	updatedAt := time.Time{}

	if po.CreatedAt.Valid {
		createdAt = po.CreatedAt.Time
	}
	if po.UpdatedAt.Valid {
		updatedAt = po.UpdatedAt.Time
	}

	u := &user.User{
		ID:             po.ID,
		Email:          po.Email,
		Password:       po.Password,
		EmailVerified:  po.EmailVerified,
		Locked:         po.Locked,
		LockedUntil:    po.LockedUntil,
		FailedAttempts: po.FailedAttempts,
		// 空列（迁移未执行到的历史行）回落到最小权限角色，而不是当成管理员
		Role:      user.Role(po.Role),
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}
	if u.Role == "" {
		u.Role = user.DefaultRole()
	}

	if lastLogin := po.LastLoginAt; lastLogin != nil && lastLogin.Valid {
		u.LastLoginAt = &lastLogin.Time
	}

	return u
}

// ToPO 从领域模型转换
func ToPO(u *user.User) *UserPO {
	po := &UserPO{
		ID:             u.ID,
		Email:          u.Email,
		Password:       u.Password,
		EmailVerified:  u.EmailVerified,
		Locked:         u.Locked,
		LockedUntil:    u.LockedUntil,
		FailedAttempts: u.FailedAttempts,
		Role:           u.Role.String(),
		CreatedAt:      TimeNull{Time: u.CreatedAt, Valid: true},
		UpdatedAt:      TimeNull{Time: u.UpdatedAt, Valid: true},
	}

	// 领域侧角色为空时写默认值而不是留空：列有 NOT NULL 约束，
	// 空字符串会直接让写入报错，而这条路径通常来自测试里手搓的 User 字面量。
	if po.Role == "" {
		po.Role = user.DefaultRole().String()
	}

	if u.LastLoginAt != nil {
		po.LastLoginAt = &TimeNull{Time: *u.LastLoginAt, Valid: true}
	}

	return po
}

// userRepository GORM 实现
type userRepository struct {
	db *gorm.DB
}

// NewUserRepository 创建用户仓储实例
func NewUserRepository(db *gorm.DB) user.UserRepository {
	return &userRepository{db: db}
}

// Create 新增用户。
//
// 邮箱冲突在这里翻译成人能读懂的哨兵：应用层的查重是预检而非保证，
// 两个并发注册会双双通过预检，最后由 users.email 的 UNIQUE 约束判定成败。
// 不翻译的话它一路落到 500，客户端以为服务坏了，其实只是邮箱已被占用。
// 依赖 gorm.Config.TranslateError，否则驱动错误不会被转成 gorm.ErrDuplicatedKey。
func (r *userRepository) Create(ctx context.Context, u *user.User) error {
	po := ToPO(u)
	if err := r.db.WithContext(ctx).Create(po).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return userErr.ErrEmailAlreadyExists
		}
		return err
	}
	return nil
}

func (r *userRepository) FindByID(ctx context.Context, id string) (*user.User, error) {
	var po UserPO
	err := r.db.WithContext(ctx).First(&po, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, userErr.ErrNotFound
		}
		return nil, err
	}
	return po.ToDomain(), nil
}

func (r *userRepository) FindByEmail(ctx context.Context, email string) (*user.User, error) {
	var po UserPO
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&po).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, userErr.ErrNotFound
		}
		return nil, err
	}
	return po.ToDomain(), nil
}

func (r *userRepository) ExistsByEmail(ctx context.Context, email string) (bool, error) {
	var count int64
	if err := r.db.WithContext(ctx).Model(&UserPO{}).Where("email = ?", email).Count(&count).Error; err != nil {
		return false, err
	}

	return count > 0, nil
}

// Update 整行覆盖（Save）。
//
// 仅限管理端"持有完整聚合、一次改多字段"的全量更新；认证热路径禁用：
// Save 会把 PO 里所有列一起写回，而调用方手里的 u 是一次读取的快照，
// 快照之后由并发请求推进的 failed_attempts / locked_until / role 会被抹回
// 读取时的值（丢失更新）。登录链路请改用 RecordLoginFailure / RecordLoginSuccess。
func (r *userRepository) Update(ctx context.Context, u *user.User) error {
	po := ToPO(u)
	return r.db.WithContext(ctx).Save(po).Error
}

// UpdateRole 只更新 role 与 updated_at 两列。
//
// 不用 Updates(struct) 以外的全行回写：那会把调用方读取快照之后
// 由并发登录推进的 failed_attempts / locked_until 一并覆盖，
// 等于用一次提权请求帮被锁定的账号解了锁。RowsAffected 也不参与判定：
// 同值更新在 PG 下影响行数为 0，而这不是错误。
func (r *userRepository) UpdateRole(ctx context.Context, userID string, role user.Role) error {
	return r.db.WithContext(ctx).Model(&UserPO{}).
		Where("id = ?", strings.TrimSpace(userID)).
		Updates(map[string]any{
			"role":       role.String(),
			"updated_at": utils.Now(),
		}).Error
}

// userRow 复用单条 SQL 同时取回数据页与全集总数（窗口函数在 LIMIT 前求值）
type userRow struct {
	UserPO
	Total int64
}

// List 按角色分页返回用户；总数不受 limit 影响
func (r *userRepository) List(ctx context.Context, q user.UserQuery) ([]*user.User, int64, error) {
	normalized, err := q.Normalize()
	if err != nil {
		return nil, 0, err
	}

	scope := r.db.WithContext(ctx).Model(&UserPO{})
	if normalized.Role != "" {
		scope = scope.Where("role = ?", normalized.Role.String())
	}

	table := UserPO{}.TableName()
	var rows []userRow
	if err := scope.
		Select(table + ".*, COUNT(*) OVER () AS total").
		Order("created_at DESC").
		Limit(normalized.Page.Limit).
		Offset(normalized.Page.Offset).
		Scan(&rows).Error; err != nil {
		return nil, 0, err
	}

	if len(rows) == 0 {
		return nil, 0, nil
	}

	users := make([]*user.User, 0, len(rows))
	for i := range rows {
		users = append(users, rows[i].UserPO.ToDomain())
	}

	return users, rows[0].Total, nil
}

// CountByRole 统计指定角色的用户数
func (r *userRepository) CountByRole(ctx context.Context, role user.Role) (int64, error) {
	if !role.Valid() {
		return 0, user.InvalidRoleError()
	}

	var count int64
	if err := r.db.WithContext(ctx).Model(&UserPO{}).Where("role = ?", role.String()).Count(&count).Error; err != nil {
		return 0, err
	}

	return count, nil
}

// lastAdminGuardKey advisory lock 的业务键。取名与事件/迁移标识同风格，
// 全仓唯一即可：它只是把"最后一个管理员"这条判定串行化的把手。
const lastAdminGuardKey = "guard:last_admin"

// RecordLoginFailure 用两条 UPDATE 在同一个事务里完成失败计数与临时锁定。
//
// 三条判定全部下沉到 SQL，是为了与聚合侧 User.IncrementFailedAttempts 保持同一语义
// （见该方法注释），同时避开"先读后写"的丢失更新：
//   - 计数用 failed_attempts + 1 的列表达式递增，两个并发爆破请求各自 +1，
//     不会都读到 4 再都写回 5（那样阈值永远到不了，锁定形同虚设）；
//   - 临时锁定已过期（locked_until <= now）视为新一轮：计数从 1 起算、旧 locked_until 清空，
//     否则期满后再错一次就会立刻再锁满一个周期，用户永远解不开；
//   - 临时锁定仍在有效期（locked_until > now）时不延长，避免持续尝试把锁定期无限推后。
//
// 单条 UPDATE 的多个 SET 表达式都基于同一行的旧值求值，因此上面两条 CASE 判定的
// 是"本次请求之前"的锁定状态，不会互相干扰。第二条 UPDATE 只在"当前不处于锁定期
// 且计数已达阈值"时上锁，其 RowsAffected 就是"本次失败是否刚好触发锁定"的权威答案。
//
// updated_at 用 utils.Now() 而不是 now()，与其余写方法同一时间源（测试可注入时钟）。
func (r *userRepository) RecordLoginFailure(
	ctx context.Context,
	userID string,
	maxAttempts int,
	lockoutDuration time.Duration,
) (int, bool, error) {
	// 兜底口径与实体一致：配置笔误不能让首次失败就锁死账号，也不能取消锁定
	if maxAttempts <= 0 {
		maxAttempts = user.DefaultMaxFailedAttempts
	}
	if lockoutDuration <= 0 {
		lockoutDuration = user.DefaultLockoutDuration
	}

	now := utils.Now()
	lockUntil := now.Add(lockoutDuration)

	var (
		failedAttempts int
		justLockedOut  bool
	)

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&UserPO{}).
			Where("id = ?", strings.TrimSpace(userID)).
			Updates(map[string]any{
				"failed_attempts": gorm.Expr(
					"CASE WHEN locked_until IS NOT NULL AND locked_until <= ? THEN 1 ELSE failed_attempts + 1 END", now),
				"locked_until": gorm.Expr(
					"CASE WHEN locked_until IS NOT NULL AND locked_until > ? THEN locked_until ELSE NULL END", now),
				"updated_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		// 影响 0 行只可能是用户不存在（同值更新在本语句里不会出现）：
		// 认证流程拿到这个信号后按"账号不可用"处理，不能当成一次成功的失败计数
		if res.RowsAffected == 0 {
			return userErr.ErrNotFound
		}

		lockRes := tx.Model(&UserPO{}).
			Where("id = ? AND locked_until IS NULL AND failed_attempts >= ?", strings.TrimSpace(userID), maxAttempts).
			// 用 UpdateColumn 而不是 Update：上一步刚写过 updated_at，锁定不该再刷一次时间戳
			UpdateColumn("locked_until", lockUntil)
		if lockRes.Error != nil {
			return lockRes.Error
		}
		justLockedOut = lockRes.RowsAffected > 0

		var po UserPO
		if err := tx.Select("failed_attempts", "locked_until").
			First(&po, "id = ?", strings.TrimSpace(userID)).Error; err != nil {
			return err
		}
		failedAttempts = po.FailedAttempts

		return nil
	})
	if err != nil {
		return 0, false, err
	}

	return failedAttempts, justLockedOut, nil
}

// RecordLoginSuccess 只重置认证有权改写的四列。
//
// 不用整行 Save：登录成功时聚合是登录前读的，一次 Save 会把这期间管理员
// 刚改的 role / locked 一起回滚（权限复活）。locked_until 写 NULL 只解除
// "失败次数自动锁定"，管理员的强制锁定由 locked 列表达，不会被这次写入解开。
func (r *userRepository) RecordLoginSuccess(ctx context.Context, userID string, lastLoginAt time.Time) error {
	return r.db.WithContext(ctx).Model(&UserPO{}).
		Where("id = ?", strings.TrimSpace(userID)).
		Updates(map[string]any{
			"failed_attempts": 0,
			"locked_until":    nil,
			"last_login_at":   lastLoginAt,
			"updated_at":      utils.Now(),
		}).Error
}

// UpdateEmail 按列写回邮箱换绑。
//
// email_verified 一并置假是领域规则（User.UpdateEmail：换绑后原验证结果作废），
// 仓储必须与聚合同写这两列，否则只走仓储的路径会留下"新邮箱却已验证"的脏状态。
func (r *userRepository) UpdateEmail(ctx context.Context, userID, email string) error {
	return r.db.WithContext(ctx).Model(&UserPO{}).
		Where("id = ?", strings.TrimSpace(userID)).
		Updates(map[string]any{
			"email":          email,
			"email_verified": false,
			"updated_at":     utils.Now(),
		}).Error
}

// SetUserRoleGuarded 在单事务内完成"最后一个管理员"守卫与角色写入，
// 并回传事务内读到的真实前值 previous（previous == role 即幂等短路，未写入）。
//
// 临界区用 pg_advisory_xact_lock(hashtext('guard:last_admin')) 串行化，理由是
// 另一种直觉做法（SELECT admin 行 FOR UPDATE）锁错了对象：需要互斥的是
// "当前 role=admin 的行集合"这个整体判断，而两个被并发降级的管理员是不同行，
// 各锁各自那一行互不阻塞，计数依然双双通过；若改成锁定全部 admin 行，
// 又会把与该守卫无关的用户写入一起挡住。advisory xact lock 只串这条路径，
// 且随事务提交/回滚自动释放，不需要进程内维护解锁。
//
// 与 CountByRole + UpdateRole 两步写的区别正是它存在的全部理由：数完再改之间存在
// 并发窗口，两个仅存管理员被同时降级会让系统跌入"再无管理员"的不可逆状态。
//
// 回传前值把"是否真的改了"的判定也收进锁内：上层的幂等短路与审计 From 若
// 依赖调用方手里的聚合快照，竞态下会自环失真（接口注释有完整动机）。
func (r *userRepository) SetUserRoleGuarded(ctx context.Context, userID string, role user.Role) (user.Role, error) {
	if !role.Valid() {
		return "", user.InvalidRoleError()
	}

	id := strings.TrimSpace(userID)

	// previous 在闭包内赋值、闭包外返回：gorm.Transaction 会把闭包的哨兵错误
	// 原样透传，失败路径上它保持零值，调用方应以 err 优先。
	var previous user.Role

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", lastAdminGuardKey).Error; err != nil {
			return err
		}

		var target UserPO
		if err := tx.Select("id", "role").First(&target, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return userErr.ErrNotFound
			}
			return err
		}

		current := user.Role(target.Role)
		if current == "" {
			current = user.DefaultRole()
		}
		previous = current
		// 目标角色与当前一致：无需守卫，也不该产生一次空写；
		// 这个判定用的是锁内读到的值，不会像上层快照那样过期。
		if current == role {
			return nil
		}

		// 只有"从 admin 降到非 admin"才消耗管理员名额，提权方向不设限
		if current == user.RoleAdmin && role != user.RoleAdmin {
			var remaining int64
			if err := tx.Model(&UserPO{}).
				Where("role = ? AND id <> ?", user.RoleAdmin.String(), id).
				Count(&remaining).Error; err != nil {
				return err
			}
			if remaining == 0 {
				// 返回领域哨兵，由接入层翻译为 409（与既有 handlers 映射一致）
				return user.ErrLastAdmin
			}
		}

		return tx.Model(&UserPO{}).
			Where("id = ?", id).
			Updates(map[string]any{
				"role":       role.String(),
				"updated_at": utils.Now(),
			}).Error
	})
	if err != nil {
		return "", err
	}
	return previous, nil
}
