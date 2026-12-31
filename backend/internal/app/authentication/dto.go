package authentication

import (
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// RegisterCommand 注册命令
type RegisterCommand struct {
	Email      string
	Password   string
	IP         string
	UserAgent  string
	DeviceType string // 设备类型：desktop, mobile, tablet
}

// LoginCommand 登录命令
type LoginCommand struct {
	Email      string
	Password   string
	IP         string
	UserAgent  string
	DeviceType string // 设备类型：desktop, mobile, tablet
}

// RefreshTokenCommand 刷新 Token 命令
type RefreshTokenCommand struct {
	RefreshToken string
}

// LogoutCommand 退出登录命令
type LogoutCommand struct {
	UserID string
	// SessionID 当前访问令牌所属会话，由认证中间件写入请求上下文
	SessionID string
}

// ServiceAuthResponse 服务层认证响应（内部使用）
type ServiceAuthResponse struct {
	User         *user.User
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration
}
