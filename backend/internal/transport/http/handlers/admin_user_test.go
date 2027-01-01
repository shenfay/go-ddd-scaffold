package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	appuser "github.com/shenfay/go-ddd-scaffold/internal/app/user"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// 管理端 handler 的测试只锁 HTTP 契约：参数解析、状态码与错误码。
// 角色规则本身（最后一个管理员、幂等短路）在 app/user 已覆盖，这里重复断言只会双份维护。

// stubUserRepo 用户仓储桩；记录最后一次查询条件以便断言参数确实下到了领域层
type stubUserRepo struct {
	users       map[string]*user.User
	lastQuery   user.UserQuery
	adminCount  int64
	roleUpdates int
}

func newStubUserRepo(users ...*user.User) *stubUserRepo {
	r := &stubUserRepo{users: make(map[string]*user.User, len(users))}
	for _, u := range users {
		r.users[u.ID] = u
	}
	return r
}

func (r *stubUserRepo) Create(_ context.Context, u *user.User) error {
	r.users[u.ID] = u
	return nil
}

// UpdateRole 只改角色列，口径与真实仓储一致（整行回写的假实现测不出丢写回归）。
func (r *stubUserRepo) UpdateRole(_ context.Context, userID string, role user.Role) error {
	r.roleUpdates++
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.Role = role
	return nil
}

func (r *stubUserRepo) FindByID(_ context.Context, id string) (*user.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, userErr.ErrNotFound
	}
	return u, nil
}

func (r *stubUserRepo) FindByEmail(_ context.Context, email string) (*user.User, error) {
	for _, u := range r.users {
		if u.Email == email {
			return u, nil
		}
	}
	return nil, userErr.ErrNotFound
}

func (r *stubUserRepo) ExistsByEmail(_ context.Context, email string) (bool, error) {
	for _, u := range r.users {
		if u.Email == email {
			return true, nil
		}
	}
	return false, nil
}

func (r *stubUserRepo) Update(_ context.Context, u *user.User) error {
	r.users[u.ID] = u
	return nil
}

func (r *stubUserRepo) List(_ context.Context, q user.UserQuery) ([]*user.User, int64, error) {
	r.lastQuery = q

	var matched []*user.User
	for _, u := range r.users {
		if q.Role != "" && u.Role != q.Role {
			continue
		}
		matched = append(matched, u)
	}
	return matched, int64(len(matched)), nil
}

func (r *stubUserRepo) CountByRole(_ context.Context, role user.Role) (int64, error) {
	if role == user.RoleAdmin {
		return r.adminCount, nil
	}
	return 0, nil
}

// RecordLoginFailure 认证热路径不在本包测试范围内，保留真实语义（找不到即 ErrNotFound），
// 以免将来有测试误用假成功（与 app/user 的 fakeRepo 同一口径）
func (r *stubUserRepo) RecordLoginFailure(
	_ context.Context, userID string, maxAttempts int, lockoutDuration time.Duration,
) (int, bool, error) {
	u, ok := r.users[userID]
	if !ok {
		return 0, false, userErr.ErrNotFound
	}
	wasLocked := u.LockedUntil != nil && time.Now().Before(*u.LockedUntil)
	u.IncrementFailedAttempts(maxAttempts, lockoutDuration)
	return u.FailedAttempts, !wasLocked && u.LockedUntil != nil, nil
}

// RecordLoginSuccess 只动认证列，与真实现同形
func (r *stubUserRepo) RecordLoginSuccess(_ context.Context, userID string, lastLoginAt time.Time) error {
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.FailedAttempts = 0
	u.LockedUntil = nil
	u.LastLoginAt = &lastLoginAt
	return nil
}

// UpdateEmail 只写邮箱列并重置验证状态，与领域规则（换绑后原验证作废）同形
func (r *stubUserRepo) UpdateEmail(_ context.Context, userID, email string) error {
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.Email = email
	u.EmailVerified = false
	return nil
}

// SetUserRoleGuarded 复现真实现的临界区：守卫、写入与前值回传同属一次调用。
//
// 降级守卫用 adminCount 而不是扫内存集合：既有用例正是拿它驱动
// "最后一个管理员"场景（roleUpdates 断言与它同表）。被拒时不计数不落库，
// 与调用方"被拒的降级不得落库"的断言一致。
func (r *stubUserRepo) SetUserRoleGuarded(_ context.Context, userID string, role user.Role) (user.Role, error) {
	u, ok := r.users[userID]
	if !ok {
		return "", userErr.ErrNotFound
	}
	if u.Role == role {
		return u.Role, nil
	}
	if u.Role.IsAdmin() && !role.IsAdmin() && r.adminCount <= 1 {
		return "", user.ErrLastAdmin
	}
	previous := u.Role
	r.roleUpdates++
	u.Role = role
	return previous, nil
}

// adminUser 构造一个带指定角色的用户实体，绕过口令哈希
func adminUser(id, email string, role user.Role) *user.User {
	return &user.User{ID: id, Email: email, Role: role, Password: "hash"}
}

// serveAdmin 以指定身份与方法发起一次管理端请求
func serveAdmin(t *testing.T, h *AdminUserHandler, method, target, body, userID string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandling())

	group := engine.Group("/api/v1/admin")
	group.Use(func(c *gin.Context) {
		if userID != "" {
			c.Set(middleware.CtxKeyUserID, userID)
		}
		c.Next()
	})
	group.GET("/users", h.ListUsers)
	group.POST("/users", h.CreateUser)
	group.PATCH("/users/:id/role", h.SetUserRole)

	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	return rec
}

func TestAdminListUsersRejectsUnknownRole(t *testing.T) {
	repo := newStubUserRepo(adminUser("u-1", "u@example.com", user.RoleUser))
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodGet, "/api/v1/admin/users?role=admib", "", "admin-1")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	// 取领域校验错误的专用码而不是 SYSTEM.INVALID_REQUEST：
	// ROLE_INVALID 能直接告诉调用方错在哪个字段，省一轮排障
	env := decodeError(t, rec)
	assert.Equal(t, "VALIDATION.ROLE_INVALID", env.Code)
}

// TestAdminListUsersNormalizesRoleCase 大小写与空白在领域层归一后才是可用条件。
//
// 若在这里就原样透传，"role=ADMIN" 会被仓储当作一个不存在的角色，返回空列表——
// 客户端看到的是"没有管理员"，而不是它拼错了参数。
func TestAdminListUsersNormalizesRoleCase(t *testing.T) {
	repo := newStubUserRepo(adminUser("admin-1", "a@example.com", user.RoleAdmin))
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodGet, "/api/v1/admin/users?role=%20Admin%20", "", "admin-1")
	require.Equal(t, http.StatusOK, rec.Code)

	assert.Equal(t, user.RoleAdmin, repo.lastQuery.Role)
}

func TestAdminListUsersOmitsEmptyRoleFilter(t *testing.T) {
	repo := newStubUserRepo(
		adminUser("admin-1", "a@example.com", user.RoleAdmin),
		adminUser("u-1", "u@example.com", user.RoleUser),
	)
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodGet, "/api/v1/admin/users", "", "admin-1")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, user.Role(""), repo.lastQuery.Role, "不传 role 就是不过滤")

	var env struct {
		Data struct {
			Total int64 `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, int64(2), env.Data.Total)
}

func TestAdminListUsersRejectsOversizedLimit(t *testing.T) {
	repo := newStubUserRepo()
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodGet, "/api/v1/admin/users?limit=100000", "", "admin-1")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestAdminSetUserRoleConflictsOnLastAdmin(t *testing.T) {
	repo := newStubUserRepo(adminUser("admin-1", "a@example.com", user.RoleAdmin))
	repo.adminCount = 1
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPatch, "/api/v1/admin/users/admin-1/role",
		`{"role":"user"}`, "admin-1")

	assert.Equal(t, http.StatusConflict, rec.Code)
	env := decodeError(t, rec)
	assert.Equal(t, "SYSTEM.CONFLICT", env.Code)
	assert.Zero(t, repo.roleUpdates, "被拒的降级不得落库")
}

// TestAdminSetUserRoleMissingIdentityIsServerError 路由排在鉴权之后，拿不到身份属于装配缺陷。
//
// 报 400 会把客户端引向"我的请求体哪里写错了"，而真正要查的是路由装配。
func TestAdminSetUserRoleMissingIdentityIsServerError(t *testing.T) {
	repo := newStubUserRepo(adminUser("admin-1", "a@example.com", user.RoleAdmin))
	repo.adminCount = 2
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPatch, "/api/v1/admin/users/admin-1/role",
		`{"role":"user"}`, "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Zero(t, repo.roleUpdates)
}

func TestAdminSetUserRoleUnknownTargetIs404(t *testing.T) {
	repo := newStubUserRepo(adminUser("admin-1", "a@example.com", user.RoleAdmin))
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPatch, "/api/v1/admin/users/ghost/role",
		`{"role":"admin"}`, "admin-1")

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestAdminSetUserRoleRequiresRoleField(t *testing.T) {
	repo := newStubUserRepo(adminUser("admin-1", "a@example.com", user.RoleAdmin))
	repo.adminCount = 2
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPatch, "/api/v1/admin/users/admin-1/role", `{}`, "admin-1")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Zero(t, repo.roleUpdates)
}

func TestAdminSetUserRoleSucceedsAndReturnsNewRole(t *testing.T) {
	repo := newStubUserRepo(
		adminUser("admin-1", "a@example.com", user.RoleAdmin),
		adminUser("u-1", "u@example.com", user.RoleUser),
	)
	repo.adminCount = 1
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPatch, "/api/v1/admin/users/u-1/role",
		`{"role":"ADMIN"}`, "admin-1")
	require.Equal(t, http.StatusOK, rec.Code)

	var env struct {
		Data struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, "u-1", env.Data.ID)
	assert.Equal(t, "admin", env.Data.Role)
	assert.Equal(t, 1, repo.roleUpdates)
}

func TestAdminCreateUserRejectsMissingPassword(t *testing.T) {
	repo := newStubUserRepo()
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPost, "/api/v1/admin/users",
		`{"email":"new@example.com"}`, "admin-1")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Zero(t, len(repo.users))
}

func TestAdminCreateUserSucceedsAsPlainUser(t *testing.T) {
	repo := newStubUserRepo()
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPost, "/api/v1/admin/users",
		`{"email":"New@Example.com","password":"Password123!"}`, "admin-1")
	require.Equal(t, http.StatusCreated, rec.Code)

	// 邮箱整体小写归一：用另一种大小写写法必须能查到同一个账号。
	// 这道归一是登录可用性的底线——否则同一个 mailbox 能占两个账号。
	created, err := repo.FindByEmail(context.Background(), "new@example.com")
	require.NoError(t, err)
	assert.Equal(t, user.RoleUser, created.Role, "管理员建号恒为普通用户，提权只能走角色接口")
}

// TestAdminCreateUserIgnoresInjectedRole 请求体里的 role 必须无效。
//
// 一旦建号接口接受 role，就开出第二条提权通道：它绕过“最后一个管理员”
// 守卫，也不产生 user.role_changed 审计事件，事后根本查不出谁把谁提了权。
// gin 默认不拒未知字段，所以这条只能靠断言“落库角色仍是 user”钉住。
func TestAdminCreateUserIgnoresInjectedRole(t *testing.T) {
	repo := newStubUserRepo()
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPost, "/api/v1/admin/users",
		`{"email":"escalate@example.com","password":"Password123!","role":"admin"}`, "admin-1")
	require.Equal(t, http.StatusCreated, rec.Code)

	created, err := repo.FindByEmail(context.Background(), "escalate@example.com")
	require.NoError(t, err)
	assert.Equal(t, user.RoleUser, created.Role, "角色注入不得生效")
}

// TestAdminCreateUserWithoutIdentityReturns500 上下文取不到已认证身份时，
// 应用层返回 ErrMissingActor，handler 必须翻成 500 而非 400：路由排在鉴权
// 之后，能空到这里只可能是装配漏了 req.ActorID 的注入（与 SetUserRole 同口径）。
func TestAdminCreateUserWithoutIdentityReturns500(t *testing.T) {
	repo := newStubUserRepo()
	h := NewAdminUserHandler(appuser.NewService(repo, nil))

	rec := serveAdmin(t, h, http.MethodPost, "/api/v1/admin/users",
		`{"email":"orphan@example.com","password":"Password123!"}`, "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Zero(t, len(repo.users), "身份缺失时不应落库任何账号")
}
