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
