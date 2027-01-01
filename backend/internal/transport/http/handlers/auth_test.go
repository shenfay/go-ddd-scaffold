package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// fakeDeviceTokenService 只满足设备管理端点所需行为的令牌端口替身：
// RevokeDevice/ListUserSessions 按脚本返回，其余方法不会被这两个 handler 触达。
// 真实实现中"他人会话返回 404"的归属判定属于 infra，测试里直接以预置错误模拟。
type fakeDeviceTokenService struct {
	sessions []authentication.DeviceSession
	// revokeErr 非空时 RevokeDevice 原样返回该错误（模拟不存在/越权）
	revokeErr error
	// 记录最后一次撤销调用的入参，用于断言 handler 确实透传了上下文身份
	lastRevokeUser    string
	lastRevokeSession string
}

func (f *fakeDeviceTokenService) IssueSession(
	_ context.Context, _, _ string, _ authentication.DeviceSession,
) (*authentication.TokenPair, error) {
	return nil, nil
}

func (f *fakeDeviceTokenService) ValidateAccessToken(
	_ context.Context, _ string,
) (*authentication.AccessToken, error) {
	return nil, nil
}

func (f *fakeDeviceTokenService) ResolveSession(
	_ context.Context, _ string,
) (*authentication.DeviceSession, error) {
	return nil, nil
}

func (f *fakeDeviceTokenService) RevokeSession(_ context.Context, _ string) error {
	return nil
}

func (f *fakeDeviceTokenService) RevokeDevice(_ context.Context, userID, sessionID string) error {
	f.lastRevokeUser = userID
	f.lastRevokeSession = sessionID
	return f.revokeErr
}

func (f *fakeDeviceTokenService) RevokeUserSessions(_ context.Context, _ string) error {
	return nil
}

func (f *fakeDeviceTokenService) ListUserSessions(
	_ context.Context, _ string,
) ([]authentication.DeviceSession, error) {
	return f.sessions, nil
}

// newDeviceHandler 用替身端口装配一条与生产同构的最小链路：
// ErrorHandling 中间件负责把 c.Errors 渲染成统一信封，缺了它状态码断言无意义。
func newDeviceHandler(tokens authentication.TokenService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandling())

	h := NewAuthHandler(authentication.NewService(nil, tokens, nil, nil, authentication.LockoutPolicy{}))
	engine.GET("/auth/devices", h.GetUserDevices)
	engine.DELETE("/auth/devices/:id", h.RevokeDevice)
	return engine
}

// serveDevice 向设备端点发一次请求；身份注入由 withIdentity 中间件负责
func serveDevice(
	t *testing.T, engine *gin.Engine, method, path string,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// withIdentity 在闭包内为请求注入身份，替代 JWT 中间件（其自身已有测试覆盖）
func withIdentity(userID, sessionID string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if userID != "" {
			c.Set(middleware.CtxKeyUserID, userID)
		}
		if sessionID != "" {
			c.Set(middleware.CtxKeySessionID, sessionID)
		}
		c.Next()
	}
}

func deviceSessions() []authentication.DeviceSession {
	now := time.Now().UTC()
	return []authentication.DeviceSession{
		{SessionID: "sess-1", DeviceType: "desktop", IP: "10.0.0.1", UserAgent: "Chrome", CreatedAt: now},
		{SessionID: "sess-2", DeviceType: "mobile", IP: "10.0.0.2", UserAgent: "Safari", CreatedAt: now.Add(-time.Hour)},
	}
}

// TestRevokeDeviceOtherSessionReturns404 撤销他人（或不存在的）会话必须回 404，
// 且不得通过任何差异（文案/状态）泄露"该会话 ID 确实存在"——归属校验的
// 反枚举语义是设备管理端点的安全底线。
func TestRevokeDeviceOtherSessionReturns404(t *testing.T) {
	tokens := &fakeDeviceTokenService{
		revokeErr: appErrors.NewAppError(
			appErrors.ErrCodeSystemNotFound,
			"Device not found",
			http.StatusNotFound,
		),
	}
	engine := gin.New()
	engine.Use(middleware.ErrorHandling(), withIdentity("user-victim", "sess-9"))
	h := NewAuthHandler(authentication.NewService(nil, tokens, nil, nil, authentication.LockoutPolicy{}))
	engine.DELETE("/auth/devices/:id", h.RevokeDevice)

	rec := serveDevice(t, engine, http.MethodDelete, "/auth/devices/sess-other")

	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), appErrors.ErrCodeSystemNotFound)
	// 404 载荷不得出现归属相关的字眼
	assert.NotContains(t, rec.Body.String(), "victim")
	assert.Equal(t, "sess-other", tokens.lastRevokeSession)
}

// TestRevokeDeviceOwnSessionReturns200 撤销自己的会话走成功信封，
// data 为具名 MessageResponse（不再是裸 map）。
func TestRevokeDeviceOwnSessionReturns200(t *testing.T) {
	tokens := &fakeDeviceTokenService{}
	engine := gin.New()
	engine.Use(middleware.ErrorHandling(), withIdentity("user-1", "sess-1"))
	h := NewAuthHandler(authentication.NewService(nil, tokens, nil, nil, authentication.LockoutPolicy{}))
	engine.DELETE("/auth/devices/:id", h.RevokeDevice)

	rec := serveDevice(t, engine, http.MethodDelete, "/auth/devices/sess-2")

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "user-1", tokens.lastRevokeUser)
	assert.Equal(t, "sess-2", tokens.lastRevokeSession)

	var env struct {
		Code string `json:"code"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	assert.Equal(t, "Device revoked successfully", env.Data.Message)
}

// TestRevokeDeviceWithoutIdentityReturns401 上下文缺少 user_id（鉴权链路未生效
// 或被绕过）时必须 401，而不是拿空身份去令牌服务查一把他人会话。
func TestRevokeDeviceWithoutIdentityReturns401(t *testing.T) {
	tokens := &fakeDeviceTokenService{}
	engine := newDeviceHandler(tokens)

	rec := serveDevice(t, engine, http.MethodDelete, "/auth/devices/sess-1")

	require.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "", tokens.lastRevokeSession, "缺身份时不得触达令牌服务")

	var env struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	assert.Equal(t, appErrors.ErrCodeSystemUnauthorized, env.Code)
}

// TestGetUserDevicesWithoutIdentityReturns401 设备列表同样拒绝无身份请求。
func TestGetUserDevicesWithoutIdentityReturns401(t *testing.T) {
	rec := serveDevice(t, newDeviceHandler(&fakeDeviceTokenService{}), http.MethodGet, "/auth/devices")

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// TestGetUserDevicesMarksCurrentSession IsCurrent 只标记与当前访问令牌
// sid 一致的会话；sid 缺失时全部为 false（不猜"第一台就是本机"）。
func TestGetUserDevicesMarksCurrentSession(t *testing.T) {
	tokens := &fakeDeviceTokenService{sessions: deviceSessions()}
	engine := gin.New()
	engine.Use(middleware.ErrorHandling(), withIdentity("user-1", "sess-2"))
	h := NewAuthHandler(authentication.NewService(nil, tokens, nil, nil, authentication.LockoutPolicy{}))
	engine.GET("/auth/devices", h.GetUserDevices)

	rec := serveDevice(t, engine, http.MethodGet, "/auth/devices")

	require.Equal(t, http.StatusOK, rec.Code)
	var env struct {
		Data struct {
			Devices []struct {
				SessionID string `json:"session_id"`
				IsCurrent bool   `json:"is_current"`
			} `json:"devices"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	require.Len(t, env.Data.Devices, 2)
	assert.False(t, env.Data.Devices[0].IsCurrent, "sess-1 不是当前会话")
	assert.True(t, env.Data.Devices[1].IsCurrent, "sess-2 应标记为当前会话")
}

// TestGetUserDevicesWithoutSessionIDNoCurrentMark 中间件未写入 sid
// （旧令牌无 sid 声明）时不得误标任何设备为当前。
func TestGetUserDevicesWithoutSessionIDNoCurrentMark(t *testing.T) {
	tokens := &fakeDeviceTokenService{sessions: deviceSessions()}
	engine := gin.New()
	engine.Use(middleware.ErrorHandling(), withIdentity("user-1", ""))
	h := NewAuthHandler(authentication.NewService(nil, tokens, nil, nil, authentication.LockoutPolicy{}))
	engine.GET("/auth/devices", h.GetUserDevices)

	rec := serveDevice(t, engine, http.MethodGet, "/auth/devices")

	require.Equal(t, http.StatusOK, rec.Code)
	var env struct {
		Data struct {
			Devices []struct {
				IsCurrent bool `json:"is_current"`
			} `json:"devices"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	for _, d := range env.Data.Devices {
		assert.False(t, d.IsCurrent)
	}
}
