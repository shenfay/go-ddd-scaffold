package user

import (
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 本包只放应用层视图对象与实体到视图的映射。
//
// 早前这里另有一套 UserRegistered/UserProfileUpdated 事件结构体，与
// internal/domain/user/events.go 的同名领域事件重复且无人引用；两条构造路径
// 并存会让新增字段只补一边，静默产出字段不全的事件，因此予以删除。

// SetUserRoleRequest 角色变更请求体。
//
// Role 保持 string 而不是领域 Role 类型：请求体里可能是 "ADMIN"、可能是乱值，
// 先把它当外部文本接住、再由 ParseRole 归一与校验，避开反序列化阶段直接失败
// 导致的"取值非法"与"格式错误"混为一种排障噪声。
type SetUserRoleRequest struct {
	Role string `json:"role" binding:"required"`
}

// UserDTO 用户数据传输对象（自持视角，不含运营字段 role）。
//
// 时间统一成 RFC3339 字符串，与 AdminUserSummary 及审计/活动日志的响应同口径：
// 同一个应用服务包里一半接口返 time.Time、一半返字符串，
// 下游就得写两套解析并在时区差异里排查。
type UserDTO struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Locked        bool   `json:"locked"`
	LastLoginAt   string `json:"last_login_at,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// AdminUserSummary 管理员视角的用户摘要。
//
// 与自持视图分开：管理列表需要 role/locked 这类运营字段，
// 而自持视图不该因为多了一个字段就顺带把内部状态暴露给普通用户。
type AdminUserSummary struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	Role          string `json:"role"`
	EmailVerified bool   `json:"email_verified"`
	Locked        bool   `json:"locked"`
	CreatedAt     string `json:"created_at"`
}

// AdminUserPage 用户列表分页视图；total 为满足条件的全集条数，不受 limit 影响
type AdminUserPage struct {
	Items  []AdminUserSummary `json:"items"`
	Total  int64              `json:"total"`
	Limit  int                `json:"limit"`
	Offset int                `json:"offset"`
}

// formatOptionalRFC3339 把可空时间转成 RFC3339；nil 转为空串（配合 omitempty 直接消失）
func formatOptionalRFC3339(t *time.Time) string {
	if t == nil {
		return ""
	}

	return utils.FormatRFC3339(*t)
}

// toUserDTO 实体转自持视图
//
// Locked 取 IsLocked() 而不是直读 locked 列：临时锁定（连续失败达阈）只写
// locked_until，不碰 locked 列。拿后者做展示会让一个已经登不进去的账号
// 在本人眼里显示"未锁定"，而同一字段在管理员视图里却是 true。
func toUserDTO(u *user.User) *UserDTO {
	return &UserDTO{
		ID:            u.ID,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
		Locked:        u.IsLocked(),
		LastLoginAt:   formatOptionalRFC3339(u.LastLoginAt),
		CreatedAt:     utils.FormatRFC3339(u.CreatedAt),
		UpdatedAt:     utils.FormatRFC3339(u.UpdatedAt),
	}
}

// ToAdminUserSummary 实体转管理员视图。
//
// 时间统一格式化为 RFC3339 字符串，与审计/活动日志的响应保持一致：
// 下游管理台只该有一套时间解析逻辑。
func ToAdminUserSummary(u *user.User) *AdminUserSummary {
	if u == nil {
		return nil
	}

	return &AdminUserSummary{
		ID:            u.ID,
		Email:         u.Email,
		Role:          u.Role.String(),
		EmailVerified: u.EmailVerified,
		Locked:        u.IsLocked(),
		CreatedAt:     utils.FormatRFC3339(u.CreatedAt),
	}
}

// ToAdminUserSummaries 批量转换；nil 元素被跳过而不是 panic，
// 因为仓储在部分写入失败时确实可能返回带空洞的切片
func ToAdminUserSummaries(users []*user.User) []AdminUserSummary {
	items := make([]AdminUserSummary, 0, len(users))
	for _, u := range users {
		if summary := ToAdminUserSummary(u); summary != nil {
			items = append(items, *summary)
		}
	}

	return items
}
