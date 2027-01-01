package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// 角色中间件的测试只覆盖判定分支本身：JWT 是否有效由 JWTAuthMiddleware 负责，
// 这里用注入 user_id 的桩中间件替代，把注意力留给"谁被放行、谁被拦下、以什么码拦下"。

// stubRoles RoleProvider 桩，同时记录查询次数
type stubRoles struct {
	admin bool
	err   error
	calls int
}

func (s *stubRoles) IsAdmin(context.Context, string) (bool, error) {
	s.calls++
	return s.admin, s.err
}

// newOwnershipEngine 组一条最小链路：错误渲染 + 身份注入 + 被测中间件。
// 少了 ErrorHandling，被拒请求只会留下 c.Error 而没有状态码，断言就失去意义。
func newOwnershipEngine(userID string, guard gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.Use(ErrorHandling())

	group := engine.Group("/api/v1")
	group.Use(func(c *gin.Context) {
		if userID != "" {
			c.Set(CtxKeyUserID, userID)
		}
		c.Next()
	})
	group.GET("/users/:id", guard, func(c *gin.Context) {
		c.String(http.StatusOK, "handled")
	})

	return engine
}

func serve(engine *gin.Engine, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()

	var body struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "响应体：%s", rec.Body.String())

	return body.Code
}

func TestRequireAdminAdmitsAdmin(t *testing.T) {
	roles := &stubRoles{admin: true}
	rec := serve(newOwnershipEngine("admin-1", RequireAdmin(roles, nil)), "/api/v1/users/admin-1")

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "handled", rec.Body.String())
	assert.Equal(t, 1, roles.calls, "管理员判定要实时回查")
}

func TestRequireAdminRejectsNonAdmin(t *testing.T) {
	roles := &stubRoles{admin: false}
	rec := serve(newOwnershipEngine("user-1", RequireAdmin(roles, nil)), "/api/v1/users/user-1")

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotEqual(t, "handled", rec.Body.String(), "被拒请求不得触达业务处理")
	assert.Equal(t, appErrors.ErrCodeSystemForbidden, errorCode(t, rec))
}

// TestRequireAdminWithoutIdentitySkipsRoleLookup 未认证先行返回 401。
//
// 顺序不能颠倒：拿空 user_id 去查角色，既问不出结果，又把一次登录态问题
// 伪装成授权故障，客户端会据此做错误的重试。
func TestRequireAdminWithoutIdentitySkipsRoleLookup(t *testing.T) {
	roles := &stubRoles{admin: true}
	rec := serve(newOwnershipEngine("", RequireAdmin(roles, nil)), "/api/v1/users/whatever")

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Zero(t, roles.calls, "没有身份就不该发起角色查询")
}

// TestRequireAdminWithoutRoleProviderFailsLoudly 挂了管理员路由却没装配角色来源。
//
// 这是装配缺陷，只能显式报错：静默放行等于开放越权面，静默拒绝等于让下游
// 以为 RBAC 已经生效，两种都比一次 500 危险得多。
func TestRequireAdminWithoutRoleProviderFailsLoudly(t *testing.T) {
	rec := serve(newOwnershipEngine("admin-1", RequireAdmin(nil, nil)), "/api/v1/users/admin-1")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, appErrors.ErrCodeSystemInternal, errorCode(t, rec))
}

// TestRequireAdminRoleLookupFailureIsNotUnauthorized 角色查询失败必须留在 5xx。
//
// 压成 401 会让客户端清掉本地令牌，把一次存储抖动酿成全站掉线。
func TestRequireAdminRoleLookupFailureIsNotUnauthorized(t *testing.T) {
	roles := &stubRoles{err: errors.New("connection reset")}
	rec := serve(newOwnershipEngine("admin-1", RequireAdmin(roles, nil)), "/api/v1/users/admin-1")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestRequireOwnResourceSelfPassesWithoutRoleLookup(t *testing.T) {
	roles := &stubRoles{admin: false}
	rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", roles, nil)), "/api/v1/users/user-1")

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Zero(t, roles.calls, "自持访问不该为判定角色多付一次数据库查询")
}

func TestRequireOwnResourceAdminMayReadOthers(t *testing.T) {
	roles := &stubRoles{admin: true}
	rec := serve(newOwnershipEngine("admin-1", RequireOwnResource("id", roles, nil)), "/api/v1/users/victim-9")

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 1, roles.calls)
}

func TestRequireOwnResourceRejectsStranger(t *testing.T) {
	roles := &stubRoles{admin: false}
	rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", roles, nil)), "/api/v1/users/victim-9")

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotEqual(t, "handled", rec.Body.String())
}

// TestRequireOwnResourceWithoutRoleProviderIsStrictSelfOnly 未接入 RBAC 时退回最紧口径。
//
// 漏配角色来源不该变成"人人可读他人资源"，也不该 500——自持访问是主流程，
// 把它连带打挂比少一个管理员代查能力严重得多。
func TestRequireOwnResourceWithoutRoleProviderIsStrictSelfOnly(t *testing.T) {
	rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", nil, nil)), "/api/v1/users/user-1")
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = serve(newOwnershipEngine("user-1", RequireOwnResource("id", nil, nil)), "/api/v1/users/other-2")
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestRequireOwnResourceRoleLookupFailureRejects 判定出错时一律拒绝（默认拒绝），
// 但报 500 而不是 403，避免把服务故障伪装成权限不足。
func TestRequireOwnResourceRoleLookupFailureRejects(t *testing.T) {
	roles := &stubRoles{err: errors.New("dial timeout")}
	rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", roles, nil)), "/api/v1/users/other-2")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestRequireOwnResourceWithoutIdentity(t *testing.T) {
	roles := &stubRoles{admin: true}
	rec := serve(newOwnershipEngine("", RequireOwnResource("id", roles, nil)), "/api/v1/users/anyone")

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Zero(t, roles.calls)
}

// stubDenials AccessDeniedRecorder 桩，留下完整上下文以便断言记的是哪一类越权
type stubDenials struct {
	denials []auditlog.AccessDenial
}

func (s *stubDenials) RecordAccessDenied(_ context.Context, denial auditlog.AccessDenial) {
	s.denials = append(s.denials, denial)
}

// TestRequireAdminDenialIsRecorded 被拒的管理端访问必须同时留下审计，而不只是 warn。
//
// route 断言的是路由模板而不是实际 URL：一旦记成真实路径，资源标识与查询串
// 会随请求量写进审计表，既泄露探测意图又让去重键基数失控。
func TestRequireAdminDenialIsRecorded(t *testing.T) {
	denials := &stubDenials{}
	roles := &stubRoles{admin: false}
	rec := serve(newOwnershipEngine("user-1", RequireAdmin(roles, denials)), "/api/v1/users/user-1?debug=1")

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Len(t, denials.denials, 1)
	assert.Equal(t, auditlog.AccessDenial{
		ActorID: "user-1",
		Scope:   auditlog.DenialScopeAdmin,
		Method:  http.MethodGet,
		Route:   "/api/v1/users/:id",
		IP:      "192.0.2.1",
	}, denials.denials[0], "没有来源 IP 的越权记录无法用于封禁与取证")
}

// TestRequireOwnResourceDenialIsRecordedAsOwnership 水平越权单独一个 scope，
// 否则取证时分不清"试探管理端"与"换别人的 ID"，两者处置方式完全不同。
func TestRequireOwnResourceDenialIsRecordedAsOwnership(t *testing.T) {
	denials := &stubDenials{}
	roles := &stubRoles{admin: false}
	rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", roles, denials)), "/api/v1/users/victim-9")

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Len(t, denials.denials, 1)
	assert.Equal(t, auditlog.DenialScopeOwnership, denials.denials[0].Scope)
	assert.Equal(t, "user-1", denials.denials[0].ActorID, "执行者身份得是被拒请求的发起者")
}

// TestGuardWithoutRecorderDoesNotPanic denials 传 nil 是接口值为 nil，
// 在 nil 接口上调方法会直接 panic；实现自己的 nil 接收者保护兜不住这一层。
// 这两行把“允许不接审计”这个契约真正钉住。
func TestGuardWithoutRecorderDoesNotPanic(t *testing.T) {
	adminRec := serve(newOwnershipEngine("user-1", RequireAdmin(&stubRoles{}, nil)), "/api/v1/users/user-1")
	assert.Equal(t, http.StatusForbidden, adminRec.Code)

	ownRec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", &stubRoles{}, nil)), "/api/v1/users/other-2")
	assert.Equal(t, http.StatusForbidden, ownRec.Code)
}

// TestAdmittedRequestsRecordNothing 放行的请求不得产生拒绝记录，
// 否则审计表会被正常流量灌满，真正的越权尝试反而淹在噪声里。
func TestAdmittedRequestsRecordNothing(t *testing.T) {
	denials := &stubDenials{}
	rec := serve(newOwnershipEngine("admin-1", RequireAdmin(&stubRoles{admin: true}, denials)), "/api/v1/users/admin-1")
	require.Equal(t, http.StatusOK, rec.Code)

	rec = serve(newOwnershipEngine("user-1", RequireOwnResource("id", &stubRoles{}, denials)), "/api/v1/users/user-1")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, denials.denials)
}

// TestRequireOwnResourceEncodingCannotBypassSelfCheck 用 URL 编码、尾斜杠、大小写变体
// 拼他人 ID 都不能绕过 self 比较而读到他人资源。
//
// 这条回归钉的是“归一不会反转成放行”：中间件与 handler 读的是同一个 c.Param，
// gin 已在路由前把 %XX 解码进 URL.Path，所以 c.Param("id") 拿到的是解码后的分段。
// 无论末尾/前导空格被 TrimSpace 后是否碰巧等于某个 ID，判定的唯一放行条件是
// “解码后的路径参数 == 当前登录者”，攻击者拿不到别人的真 ID 就过不了；
// 而尾斜杠会让路由根本匹配不上（非 200）。因此实现只在 TrimSpace 之上做精确比较、
// 不额外小写归一是刻意的：一旦 lowercase，USER-1 与 user-1 会混为同一主体，
// 反而是真正的身份混淆。这里把四种构造一律断成“不得进入业务处理”。
func TestRequireOwnResourceEncodingCannotBypassSelfCheck(t *testing.T) {
	// 当前登录者为 user-1；以下 URL 均指向另一个账号 victim（或 victim 的变体）
	cases := []struct {
		name string
		path string
	}{
		{"明文他人 ID", "/api/v1/users/victim"},
		{"URL 编码尾空格", "/api/v1/users/victim%20"},
		{"URL 编码前导空格", "/api/v1/users/%20victim"},
		{"NBSP 前缀", "/api/v1/users/%C2%A0victim"},
		{"尾斜杠", "/api/v1/users/victim/"},
		// 自身 ID 的大小写变体：比较区分大小写，USER-1 != user-1，不能被当作 self 放行
		{"自身 ID 大写变体", "/api/v1/users/USER-1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			denials := &stubDenials{}
			// 非管理员：自持以外的访问一律拦下
			rec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", &stubRoles{admin: false}, denials)), tc.path)

			assert.NotEqual(t, http.StatusOK, rec.Code, "编码/变体不得被当作 self 放行")
			assert.NotEqual(t, "handled", rec.Body.String(), "被拒请求不得触达业务处理")
		})
	}

	// 对照组：真实自身 ID 仍应正常放行，证明上面的拒绝不是把主流程一并打挂
	okRec := serve(newOwnershipEngine("user-1", RequireOwnResource("id", &stubRoles{admin: false}, &stubDenials{})), "/api/v1/users/user-1")
	assert.Equal(t, http.StatusOK, okRec.Code)
}
