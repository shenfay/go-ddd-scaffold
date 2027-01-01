package http

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/handlers"
)

// 路由器测试只覆盖装配守卫：路由是否可达由集成测试与 curl 验收负责。

// stubRoles 满足 middleware.RoleProvider 的最小实现
type stubRoles struct{}

func (stubRoles) IsAdmin(context.Context, string) (bool, error) { return true, nil }

func newTestRouter(deps RouterDeps) *Router {
	gin.SetMode(gin.TestMode)
	return NewRouter(gin.New(), deps)
}

// TestSetupPanicsWithoutAdminDeps 管理端依赖缺失必须在启动期炸掉。
//
// 拖到运行期的话，每个 /admin 请求都会拿到 500（或 handler 里 nil 解引用被
// recover 吞成 500），排障方向会从"装配漏传依赖"整个跑偏到"RBAC 判定出错"。
func TestSetupPanicsWithoutAdminDeps(t *testing.T) {
	cases := []struct {
		name string
		deps RouterDeps
		want string
	}{
		{
			name: "缺角色来源",
			deps: RouterDeps{UserHandler: handlers.NewAdminUserHandler(nil)},
			want: "admin routes require RouterDeps.Roles; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name: "缺用户 handler",
			deps: RouterDeps{Roles: stubRoles{}},
			want: "admin routes require RouterDeps.UserHandler; wire them in NewRouter (see cmd/api/main.go)",
		},
		{
			name: "两者都缺",
			deps: RouterDeps{},
			want: "admin routes require RouterDeps.UserHandler and RouterDeps.Roles; wire them in NewRouter (see cmd/api/main.go)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 文案必须点名缺哪个依赖：只说“装配不完整”的话，下游还得从堆栈倒推位置
			assert.PanicsWithValue(t, tc.want, func() { newTestRouter(tc.deps).Setup() })
		})
	}
}

// TestSetupAcceptsCompleteAdminDeps 依赖齐备时不得误伤启动流程。
//
// 守卫写宽一点就会把正常的下游装配判成缺陷，那种"安全但起不来"的回归
// 比漏判更难排查——它看起来像是框架在故意刁难。
// 这里故意不接 Denials：越权审计是可选项，下游不关心安全事件也必须能启动。
func TestSetupAcceptsCompleteAdminDeps(t *testing.T) {
	deps := RouterDeps{
		UserHandler:  handlers.NewAdminUserHandler(nil),
		AuditHandler: handlers.NewAuditLogHandler(nil),
		Roles:        stubRoles{},
	}

	assert.NotPanics(t, func() { newTestRouter(deps).Setup() })
}
