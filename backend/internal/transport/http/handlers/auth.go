package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/response"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	validationErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/validation"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// AuthHandler 认证 HTTP 处理器
//
// 只依赖应用服务：会话的增删查经 authentication.Service 转发，
// 不让 transport 层直接持有 infra 端口，避免业务规则（审计事件、
// 归属校验）被绕过。
type AuthHandler struct {
	service *authentication.Service
}

// NewAuthHandler 创建认证处理器实例
func NewAuthHandler(service *authentication.Service) *AuthHandler {
	return &AuthHandler{service: service}
}

// RegisterRequest 用户注册请求
type RegisterRequest struct {
	Email    string `json:"email" binding:"required,email,max=255"`   // 用户邮箱
	Password string `json:"password" binding:"required,min=8,max=72"` // 用户密码（8-72字符）
}

// LoginRequest 用户登录请求
type LoginRequest struct {
	Email    string `json:"email" binding:"required,email"` // 用户邮箱
	Password string `json:"password" binding:"required"`    // 用户密码
}

// RefreshTokenRequest 刷新 Token 请求
type RefreshTokenRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"` // 刷新令牌
}

// Register 处理用户注册
//
// 创建新用户账户并返回认证令牌。
// 邮箱必须在系统中唯一。
//
// @Summary Register a new user account
// @Tags Authentication
// @Accept json
// @Produce json
// @Param request body RegisterRequest true "用户注册数据"
// @Success 201 {object} middleware.SuccessResponse{data=authentication.AuthResponse} "注册成功"
// @Failure 400 {object} middleware.ErrorResponse "请求参数错误"
// @Failure 409 {object} middleware.ErrorResponse "邮箱已存在"
// @Failure 500 {object} middleware.ErrorResponse "服务器内部错误"
// @Router /auth/register [post]
func (h *AuthHandler) Register(c *gin.Context) {
	var req RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, validationErr.FromGinError(err))
		return
	}

	cmd := authentication.RegisterCommand{
		Email:      req.Email,
		Password:   req.Password,
		IP:         c.ClientIP(),
		UserAgent:  c.Request.UserAgent(),
		DeviceType: detectDeviceType(c.Request.UserAgent()),
	}

	resp, err := h.service.Register(c.Request.Context(), cmd)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Created(c, authentication.ToAuthResponse(resp))
}

// Login 处理用户登录
//
// 验证用户凭据并返回访问/刷新令牌。
// 跟踪登录失败次数，失败过多时锁定账户。
//
// @Summary 用户登录并返回令牌
// @Tags Authentication
// @Accept json
// @Produce json
// @Param request body LoginRequest true "Login credentials"
// @Success 200 {object} middleware.SuccessResponse{data=authentication.AuthResponse} "登录成功"
// @Failure 400 {object} middleware.ErrorResponse "请求参数错误"
// @Failure 401 {object} middleware.ErrorResponse "账号或密码错误"
// @Failure 423 {object} middleware.ErrorResponse "账户已锁定"
// @Failure 500 {object} middleware.ErrorResponse "服务器内部错误"
// @Router /auth/login [post]
func (h *AuthHandler) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, validationErr.FromGinError(err))
		return
	}

	cmd := authentication.LoginCommand{
		Email:      req.Email,
		Password:   req.Password,
		IP:         c.ClientIP(),
		UserAgent:  c.Request.UserAgent(),
		DeviceType: detectDeviceType(c.Request.UserAgent()),
	}

	resp, err := h.service.Login(c.Request.Context(), cmd)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, authentication.ToAuthResponse(resp))
}

// Logout 处理用户退出
// @Summary User logout
// @Description 只撤销当前设备的会话与刷新令牌；已签发的访问令牌在 jwt.access_expire 内仍可用，
// @Description 需要即刻失效请开启 auth.enforce_session_alive。
//
// @Tags Authentication
// @Accept json
// @Produce json
// @Security BearerAuth
// @Success 200 {object} middleware.SuccessResponse "退出成功"
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Router /auth/logout [post]
func (h *AuthHandler) Logout(c *gin.Context) {
	userID := middleware.CurrentUserID(c)
	if userID == "" {
		// 路由一旦漏挂认证中间件，不能默默“登出”一个空用户
		response.Error(c, errUnauthorized())
		return
	}

	cmd := authentication.LogoutCommand{
		UserID:    userID,
		SessionID: middleware.CurrentSessionID(c),
	}

	if err := h.service.Logout(c.Request.Context(), cmd); err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Logged out successfully"})
}

// RefreshToken 刷新 Access Token
// @Summary Refresh access token
// @Tags Authentication
// @Accept json
// @Produce json
// @Param request body RefreshTokenRequest true "Refresh token"
// @Success 200 {object} authentication.AuthResponse
// @Failure 400 {object} middleware.ErrorResponse
// @Failure 401 {object} middleware.ErrorResponse "Invalid or expired token"
// @Router /auth/refresh [post]
func (h *AuthHandler) RefreshToken(c *gin.Context) {
	var req RefreshTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, validationErr.FromGinError(err))
		return
	}

	cmd := authentication.RefreshTokenCommand{
		RefreshToken: req.RefreshToken,
	}

	resp, err := h.service.RefreshToken(c.Request.Context(), cmd)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, authentication.ToAuthResponse(resp))
}

// GetUserByID 根据 ID 获取用户信息
//
// 路径参数与当前登录者的比对由 RequireOwnResource 中间件完成，
// handler 只负责取数，避免越权校验散落到各个端点。
//
// @Summary Get user by ID
// @Tags Users
// @Produce json
// @Security BearerAuth
// @Param id path string true "User ID"
// @Success 200 {object} authentication.UserResponse
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Failure 403 {object} middleware.ErrorResponse "Forbidden"
// @Failure 404 {object} middleware.ErrorResponse "User not found"
// @Router /users/{id} [get]
func (h *AuthHandler) GetUserByID(c *gin.Context) {
	userID := c.Param("id")
	if userID == "" {
		response.Error(c, appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			"User ID is required",
			http.StatusBadRequest,
		))
		return
	}

	u, err := h.service.GetUserByID(c.Request.Context(), userID)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, authentication.ToUserResponse(u))
}

// GetCurrentUser 获取当前登录用户信息
//
// 身份由 JWTAuthMiddleware 解析并写入上下文，此处直接读取，
// 不再重复解析 Authorization 头（重复解析会让校验逻辑出现两套实现）。
//
// @Summary Get current user information
// @Tags Authentication
// @Produce json
// @Security BearerAuth
// @Success 200 {object} authentication.UserResponse
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Router /auth/me [get]
func (h *AuthHandler) GetCurrentUser(c *gin.Context) {
	userID := middleware.CurrentUserID(c)
	if userID == "" {
		response.Error(c, errUnauthorized())
		return
	}

	u, err := h.service.GetUserByID(c.Request.Context(), userID)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, authentication.ToUserResponse(u))
}

// errUnauthorized 统一的“未登录”错误，多个设备管理端点复用
func errUnauthorized() error {
	return appErrors.NewAppError(
		appErrors.ErrCodeSystemUnauthorized,
		"Authentication required",
		http.StatusUnauthorized,
	)
}

// maskIP 脱敏 IP 地址
func maskIP(ip string) string {
	if ip == "" {
		return ""
	}
	parts := strings.Split(ip, ".")
	if len(parts) == 4 {
		return parts[0] + "." + parts[1] + ".***"
	}
	return ip[:len(ip)/2] + "***"
}

// DeviceResponse 设备响应
type DeviceResponse struct {
	// SessionID 会话标识，用于踢下线；与刷新令牌不同值，不会泄露凭证
	SessionID  string `json:"session_id"`
	DeviceType string `json:"device_type"`
	IP         string `json:"ip"`
	UserAgent  string `json:"user_agent"`
	CreatedAt  string `json:"created_at"`
	IsCurrent  bool   `json:"is_current"`
}

// DevicesResponse 设备列表响应
type DevicesResponse struct {
	Devices []DeviceResponse `json:"devices"`
}

// GetUserDevices 获取当前用户的所有登录设备
// @Summary List active devices
// @Tags Authentication
// @Produce json
// @Security BearerAuth
// @Success 200 {object} DevicesResponse
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Router /auth/devices [get]
func (h *AuthHandler) GetUserDevices(c *gin.Context) {
	userID := middleware.CurrentUserID(c)
	if userID == "" {
		response.Error(c, errUnauthorized())
		return
	}

	sessions, err := h.service.ListDevices(c.Request.Context(), userID)
	if err != nil {
		response.Error(c, err)
		return
	}

	// 当前会话由访问令牌的 sid 声明定位，让用户能分辨“这台”与其他设备
	current := middleware.CurrentSessionID(c)
	deviceResponses := make([]DeviceResponse, 0, len(sessions))
	for _, session := range sessions {
		deviceResponses = append(deviceResponses, DeviceResponse{
			SessionID:  session.SessionID,
			DeviceType: session.DeviceType,
			IP:         maskIP(session.IP),
			UserAgent:  session.UserAgent,
			CreatedAt:  utils.FormatRFC3339(session.CreatedAt),
			IsCurrent:  current != "" && session.SessionID == current,
		})
	}

	response.Success(c, DevicesResponse{Devices: deviceResponses})
}

// RevokeDevice 踢出指定设备
// @Summary Revoke a specific device
// @Description 撤销目标会话与其刷新令牌，访问令牌的残留窗口同 /auth/logout。
//
// @Tags Authentication
// @Produce json
// @Security BearerAuth
// @Param id path string true "Session ID returned by GET /auth/devices"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} middleware.ErrorResponse
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Failure 404 {object} middleware.ErrorResponse "Device not found"
// @Router /auth/devices/{id} [delete]
func (h *AuthHandler) RevokeDevice(c *gin.Context) {
	userID := middleware.CurrentUserID(c)
	sessionID := c.Param("id")

	if userID == "" {
		response.Error(c, errUnauthorized())
		return
	}

	if sessionID == "" {
		response.Error(c, appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			"Device session ID is required",
			http.StatusBadRequest,
		))
		return
	}

	// 归属校验下沉到令牌服务：他人会话统一按 404 处理，不泄露“该 ID 属于谁”
	if err := h.service.RevokeDevice(c.Request.Context(), userID, sessionID); err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Device revoked successfully"})
}

// LogoutAllDevices 退出所有设备
// @Summary Logout from all devices
// @Description 全端下线：删掉该用户全部会话与刷新令牌，账号疑似被盗时的自助止血入口。
//
// @Tags Authentication
// @Produce json
// @Security BearerAuth
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} middleware.ErrorResponse "Unauthorized"
// @Router /auth/logout-all [post]
func (h *AuthHandler) LogoutAllDevices(c *gin.Context) {
	userID := middleware.CurrentUserID(c)
	if userID == "" {
		response.Error(c, errUnauthorized())
		return
	}

	if err := h.service.LogoutAll(c.Request.Context(), userID); err != nil {
		response.Error(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Logged out from all devices successfully"})
}

// deviceMobileMarkers / deviceTabletMarkers 设备识别关键字
var (
	deviceMobileMarkers = []string{"Mobile", "Android", "iPhone", "iPad"}
	deviceTabletMarkers = []string{"iPad", "Tablet"}
)

// detectDeviceType 根据 User-Agent 检测设备类型
func detectDeviceType(userAgent string) string {
	if userAgent == "" {
		return "unknown"
	}

	if containsAny(userAgent, deviceMobileMarkers) {
		if containsAny(userAgent, deviceTabletMarkers) {
			return "tablet"
		}
		return "mobile"
	}

	return "desktop"
}

// containsAny 检查字符串是否包含任意一个子串
func containsAny(s string, substrs []string) bool {
	for _, substr := range substrs {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}
