package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
)

// 路由器测试只覆盖装配守卫与探活接线：路由是否可达由集成测试与 curl 验收负责。

// stubRoles 满足 middleware.RoleProvider 的最小实现
type stubRoles struct{}

func (stubRoles) IsAdmin(context.Context, string) (bool, error) { return true, nil }

// stubTokens 满足 authentication.TokenService 的最小实现；
// 守卫只判"传没传"，不会在注册期调用到这里
type stubTokens struct{}

func (stubTokens) IssueSession(context.Context, string, string, authentication.DeviceSession) (*authentication.TokenPair, error) {
	return nil, nil
}

func (stubTokens) ValidateAccessToken(context.Context, string) (*authentication.AccessToken, error) {
	return nil, nil
}

func (stubTokens) ResolveSession(context.Context, string) (*authentication.DeviceSession, error) {
	return nil, nil
}

func (stubTokens) RevokeSession(context.Context, string) error { return nil }

func (stubTokens) RevokeDevice(context.Context, string, string) error { return nil }

func (stubTokens) RevokeUserSessions(context.Context, string) error { return nil }

func (stubTokens) ListUserSessions(context.Context, string) ([]authentication.DeviceSession, error) {
	return nil, nil
}

// completeDeps 一套满足 requiredDeps 守卫的依赖；Denials 故意不接：
// 越权审计是可选项，下游不关心安全事件也必须能启动
func completeDeps() RouterDeps {
	return RouterDeps{
		AuthHandler:  handlers.NewAuthHandler(nil),
		AuditHandler: handlers.NewAuditLogHandler(nil),
		UserHandler:  handlers.NewAdminUserHandler(nil),
		TokenService: stubTokens{},
		Roles:        stubRoles{},
	}
}

func newTestRouter(deps RouterDeps) *Router {
	gin.SetMode(gin.TestMode)
	return NewRouter(gin.New(), deps)
}

// TestSetupPanicsWithoutRequiredDeps 各路由组依赖缺失必须在启动期炸掉。
//
// 拖到运行期的话，每个对应请求都会拿到 500（或 handler 里 nil 解引用被
// recover 吞成 500），排障方向会从"装配漏传依赖"整个跑偏到"能力本身坏了"。
func TestSetupPanicsWithoutRequiredDeps(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*RouterDeps)
		want   string
	}{
		{
			name:   "缺角色来源",
			mutate: func(d *RouterDeps) { d.Roles = nil },
			want:   "api routes require RouterDeps.Roles; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name:   "缺用户 handler",
			mutate: func(d *RouterDeps) { d.UserHandler = nil },
			want:   "api routes require RouterDeps.UserHandler; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name:   "缺认证 handler",
			mutate: func(d *RouterDeps) { d.AuthHandler = nil },
			want:   "api routes require RouterDeps.AuthHandler; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name:   "缺审计 handler",
			mutate: func(d *RouterDeps) { d.AuditHandler = nil },
			want:   "api routes require RouterDeps.AuditHandler; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name:   "缺令牌服务",
			mutate: func(d *RouterDeps) { d.TokenService = nil },
			want:   "api routes require RouterDeps.TokenService; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name:   "全缺",
			mutate: func(d *RouterDeps) { *d = RouterDeps{} },
			want: "api routes require RouterDeps.AuthHandler and RouterDeps.AuditHandler and " +
				"RouterDeps.UserHandler and RouterDeps.TokenService and RouterDeps.Roles; " +
				"wire them in NewRouter (see cmd/api/main.go)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := completeDeps()
			tc.mutate(&deps)
			// 文案必须点名缺哪个依赖：只说"装配不完整"的话，下游还得从堆栈倒推位置
			assert.PanicsWithValue(t, tc.want, func() { newTestRouter(deps).Setup() })
		})
	}
}

// TestSetupAcceptsCompleteDeps 依赖齐备时不得误伤启动流程。
//
// 守卫写宽一点就会把正常的下游装配判成缺陷，那种"安全但起不来"的回归
// 比漏判更难排查——它看起来像是框架在故意刁难。
func TestSetupAcceptsCompleteDeps(t *testing.T) {
	assert.NotPanics(t, func() { newTestRouter(completeDeps()).Setup() })
}

// TestSetupRegistersHealthProbes /health/live 与 /health/ready 必须真实存在：
// health-check.sh 与编排器探的就是这两个路径，404 会把健康实例判死。
//
// 未注入 HealthDeps 时 ready 退化为仅存活检查，同样必须是 200（而不是 503
// 假装依赖全绿，也不是 404）。
func TestSetupRegistersHealthProbes(t *testing.T) {
	r := newTestRouter(completeDeps())
	r.Setup()

	for _, path := range []string{"/health", "/health/live", "/health/ready"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.engine.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, path)
	}
}

// TestHealthReadyNilDegradesToAlive readiness 在依赖未装配时仍回 200，
// 且响应形状与 pkg/health 约定一致（status=ready）。
func TestHealthReadyNilDegradesToAlive(t *testing.T) {
	r := newTestRouter(completeDeps())
	r.Setup()

	req := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
	rec := httptest.NewRecorder()
	r.engine.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "ready", body["status"])
	assert.NotEmpty(t, body["timestamp"])
}

// TestHealthLiveShape liveness 不触外部依赖，形状固定为 alive + 时间戳。
func TestHealthLiveShape(t *testing.T) {
	r := newTestRouter(completeDeps())
	r.Setup()

	req := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	rec := httptest.NewRecorder()
	r.engine.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "alive", body["status"])
}

// TestSetupHealthDepsNilPointerSafe 传了空壳 HealthDeps 也不得在注册期炸。
func TestSetupHealthDepsNilPointerSafe(t *testing.T) {
	deps := completeDeps()
	deps.Health = &HealthDeps{QueueName: "prod:default"}

	assert.NotPanics(t, func() { newTestRouter(deps).Setup() })
}
