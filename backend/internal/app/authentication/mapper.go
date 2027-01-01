package authentication

import (
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// UserResponse 用户响应 DTO
//
// 时间字段一律用秒级 RFC3339 字符串而不是 time.Time：后者经 JSON 序列化是
// RFC3339Nano 带纳秒尾零，与 /users/me、/admin/users、审计列表的格式不属同一种
// 形状，客户端得为两组接口写两套解析。与 app/user 共用 utils.FormatRFC3339Optional，
// 全仓对外时间契约单一来源。
type UserResponse struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	LastLoginAt   string `json:"last_login_at,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// AuthResponse 认证响应 DTO
type AuthResponse struct {
	User         *UserResponse `json:"user"`
	AccessToken  string        `json:"access_token"`
	RefreshToken string        `json:"refresh_token"`
	ExpiresIn    int64         `json:"expires_in"`
}

// ToUserResponse 将领域实体转换为用户响应 DTO
func ToUserResponse(u *user.User) *UserResponse {
	if u == nil {
		return nil
	}

	return &UserResponse{
		ID:            u.ID,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
		LastLoginAt:   utils.FormatRFC3339Optional(u.LastLoginAt),
		CreatedAt:     utils.FormatRFC3339(u.CreatedAt),
	}
}

// ToAuthResponse 将服务层响应转换为认证响应 DTO
func ToAuthResponse(resp *ServiceAuthResponse) *AuthResponse {
	if resp == nil {
		return nil
	}

	return &AuthResponse{
		User:         ToUserResponse(resp.User),
		AccessToken:  resp.AccessToken,
		RefreshToken: resp.RefreshToken,
		ExpiresIn:    int64(resp.ExpiresIn / time.Second),
	}
}
