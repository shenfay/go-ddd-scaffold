package user

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// 管理侧应用服务的测试聚焦三条不变量：执行者身份不可缺、最后一个管理员不可降、
// 角色判定必须回查而非猜。事件载荷只验证到"发没发、带没带 actor"，
// 落到审计表的具体形状由 listener 与集成测试负责。

// fakeRepo 用户仓储的内存实现
type fakeRepo struct {
	users map[string]*user.User

	roleUpdates     int
	updates         int
	emailUpdates    int
	lastEmail       string
	guardedCalls    int
	// forcedCurrent 模拟"锁内真实当前值与调用方快照不一致"的竞态：
	// 非空时 SetUserRoleGuarded 用它代替 target.Role 作临界区内读到的当前值
	forcedCurrent   user.Role
	lastList        user.UserQuery
	adminCount      int64
	countErr        error
	findByIDErr     error
	listErr         error
	createErr       error
	updateErr       error
	lastCountedRole user.Role
	countByCalls    int
}

func newFakeRepo(users ...*user.User) *fakeRepo {
	r := &fakeRepo{users: make(map[string]*user.User, len(users))}
	for _, u := range users {
		r.users[u.ID] = u
	}
	return r
}

func (r *fakeRepo) Create(_ context.Context, u *user.User) error {
	if r.createErr != nil {
		return r.createErr
	}
	r.users[u.ID] = u
	return nil
}

// UpdateRole 只改角色，与真实仓储的单列更新保持同一口径：
// 假实现若顺手整行回写，就测不出"提权请求把并发登录进度抹掉"这类回归。
func (r *fakeRepo) UpdateRole(_ context.Context, userID string, role user.Role) error {
	r.roleUpdates++
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.Role = role
	return nil
}

func (r *fakeRepo) FindByID(_ context.Context, id string) (*user.User, error) {
	if r.findByIDErr != nil {
		return nil, r.findByIDErr
	}
	stored, ok := r.users[id]
	if !ok {
		return nil, userErr.ErrNotFound
	}
	// 返回副本：真实仓储每次读取都从 PO 重建一个新聚合，
	// 替身若直接递出 map 里的那个指针，按列写就会顺手改到调用方手里的实体，
	// "变更前角色"这类断言就测不到真实时序
	copied := *stored

	return &copied, nil
}

func (r *fakeRepo) FindByEmail(_ context.Context, email string) (*user.User, error) {
	for _, u := range r.users {
		if u.Email == email {
			return u, nil
		}
	}
	return nil, userErr.ErrNotFound
}

func (r *fakeRepo) ExistsByEmail(_ context.Context, email string) (bool, error) {
	for _, u := range r.users {
		if u.Email == email {
			return true, nil
		}
	}
	return false, nil
}

func (r *fakeRepo) Update(_ context.Context, u *user.User) error {
	r.updates++
	if r.updateErr != nil {
		return r.updateErr
	}
	r.users[u.ID] = u
	return nil
}

func (r *fakeRepo) List(_ context.Context, q user.UserQuery) ([]*user.User, int64, error) {
	r.lastList = q
	if r.listErr != nil {
		return nil, 0, r.listErr
	}

	var matched []*user.User
	for _, u := range r.users {
		if q.Role != "" && u.Role != q.Role {
			continue
		}
		matched = append(matched, u)
	}

	return matched, int64(len(matched)), nil
}

func (r *fakeRepo) CountByRole(_ context.Context, role user.Role) (int64, error) {
	r.countByCalls++
	r.lastCountedRole = role
	if r.countErr != nil {
		return 0, r.countErr
	}
	if role == user.RoleAdmin {
		return r.adminCount, nil
	}

	var n int64
	for _, u := range r.users {
		if u.Role == role {
			n++
		}
	}
	return n, nil
}

// RecordLoginFailure 认证热路径不在本包测试范围内，保留真实语义（找不到即 ErrNotFound）
// 以免将来有测试误用假成功
func (r *fakeRepo) RecordLoginFailure(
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
func (r *fakeRepo) RecordLoginSuccess(_ context.Context, userID string, lastLoginAt time.Time) error {
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.FailedAttempts = 0
	u.LockedUntil = nil
	u.LastLoginAt = &lastLoginAt
	return nil
}

// UpdateEmail 只写邮箱列，并记下调用次数供"单字段变更绝不整行回写"断言
func (r *fakeRepo) UpdateEmail(_ context.Context, userID, email string) error {
	r.emailUpdates++
	r.lastEmail = email
	if r.updateErr != nil {
		return r.updateErr
	}
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.Email = email
	u.EmailVerified = false
	return nil
}

// SetUserRoleGuarded 在内存里复现真实现的临界区：守卫计数、角色写入与前值回传同属一次调用。
//
// 它故意不用 adminCount 字段（那是给 CountByRole 用的独立开关）：本包要测的正是
// "守卫不再依赖两次独立调用"，替身若也分叉，回归就测不出来了。
func (r *fakeRepo) SetUserRoleGuarded(_ context.Context, userID string, role user.Role) (user.Role, error) {
	if !role.Valid() {
		return "", user.InvalidRoleError()
	}
	r.guardedCalls++

	target, ok := r.users[userID]
	if !ok {
		return "", userErr.ErrNotFound
	}
	current := target.Role
	if r.forcedCurrent != "" {
		current = r.forcedCurrent
	}
	if current == role {
		return current, nil
	}
	if current.IsAdmin() && !role.IsAdmin() {
		var others int64
		for id, other := range r.users {
			if id != userID && other.Role.IsAdmin() {
				others++
			}
		}
		if others == 0 {
			return "", user.ErrLastAdmin
		}
	}

	previous := current
	target.Role = role
	r.roleUpdates++
	return previous, nil
}

// fakeBus 事件总线桩
type fakeBus struct{ published []events.DomainEvent }

func (b *fakeBus) Publish(_ context.Context, evt events.DomainEvent) error {
	b.published = append(b.published, evt)
	return nil
}

func (b *fakeBus) Subscribe(string, events.Handler) {}

func (b *fakeBus) roleChanged() []*user.UserRoleChanged {
	var out []*user.UserRoleChanged
	for _, evt := range b.published {
		if changed, ok := evt.(*user.UserRoleChanged); ok {
			out = append(out, changed)
		}
	}
	return out
}

// newUser 构造一个带指定角色的用户；绕过 NewUser 的口令哈希以保持测试轻量
func newUser(id, email string, role user.Role) *user.User {
	return &user.User{ID: id, Email: email, Role: role, Password: "hash"}
}

func newTestService(repo *fakeRepo) (*Service, *fakeBus) {
	bus := &fakeBus{}
	return NewService(repo, bus), bus
}

func TestSetUserRoleRequiresActor(t *testing.T) {
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	svc, bus := newTestService(repo)

	_, err := svc.SetUserRole(context.Background(), "", "admin-1", user.RoleUser)
	assert.ErrorIs(t, err, ErrMissingActor)
	assert.Zero(t, repo.roleUpdates, "缺执行者时不得写库")
	assert.Empty(t, bus.roleChanged())
}

func TestSetUserRoleGrantsAndPublishesEvent(t *testing.T) {
	ctx := context.Background()
	target := newUser("u-1", "u@example.com", user.RoleUser)
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin), target)
	svc, bus := newTestService(repo)

	summary, err := svc.SetUserRole(ctx, "admin-1", "u-1", user.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, user.RoleAdmin.String(), summary.Role)
	assert.Equal(t, 1, repo.roleUpdates)

	changes := bus.roleChanged()
	require.Len(t, changes, 1)
	assert.Equal(t, "u-1", changes[0].UserID)
	assert.Equal(t, "admin-1", changes[0].ActorID, "审计必须能回答是谁提的权")
	assert.Equal(t, user.RoleUser.String(), changes[0].From)
	assert.Equal(t, user.RoleAdmin.String(), changes[0].To)
}

// TestSetUserRoleIsIdempotent 重复设为同一角色不写库也不发事件。
//
// 幂等重试若在审计表里留下多条"角色变更"，取证时就分不清哪一次是真的提权。
// 判定已下沉到仓储临界区内（快照会过期），所以守卫调用一次是必要成本，
// 真实现里锁内短路既不空写也不发事件，语义与旧的快照短路等价但更可靠。
func TestSetUserRoleIsIdempotent(t *testing.T) {
	ctx := context.Background()
	admin := newUser("admin-1", "a@example.com", user.RoleAdmin)
	repo := newFakeRepo(admin, newUser("u-1", "u@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	summary, err := svc.SetUserRole(ctx, "u-1", "admin-1", user.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, user.RoleAdmin.String(), summary.Role)
	assert.Zero(t, repo.roleUpdates, "无实质变更不应落库")
	assert.Equal(t, 1, repo.guardedCalls, "幂等判定在临界区内，守卫调用是必要成本")
	assert.Empty(t, bus.roleChanged())
}

// TestSetUserRoleBlocksLastAdminDemotion 最后一个管理员不可降级。
//
// 模板项目没有自助提权入口：跌进"再无管理员"只能裸 SQL 恢复，
// 那次操作往往意味着工单与停服，宁可在写库前拒绝。
func TestSetUserRoleBlocksLastAdminDemotion(t *testing.T) {
	ctx := context.Background()
	only := newUser("admin-1", "a@example.com", user.RoleAdmin)
	repo := newFakeRepo(only, newUser("u-1", "u@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	_, err := svc.SetUserRole(ctx, "admin-1", "admin-1", user.RoleUser)
	assert.ErrorIs(t, err, user.ErrLastAdmin)
	assert.Zero(t, repo.roleUpdates, "被拒的降级不得留下任何写入")
	// 守卫必须只走一次调用：应用层再预计数就是 TOCTOU 的来源
	assert.Zero(t, repo.countByCalls, "守卫不得在临界区外独立调 CountByRole")
	assert.Equal(t, 1, repo.guardedCalls)
	assert.Equal(t, user.RoleAdmin, only.Role, "内存实体也不能被改脏")
	assert.Empty(t, bus.roleChanged())
}

// TestSetUserRoleGuardIgnoresStaleCount 守卫结果以临界区内的真实分布为准。
//
// adminCount 只能骗 CountByRole：两个仅存管理员并发互降时，各自拿到的预计数
// 都会说"还有别人"，而临界区内的统计不会。钉住这一点才能防止守卫退回两步写。
func TestSetUserRoleGuardIgnoresStaleCount(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	repo.adminCount = 5 // 模拟预检通过后另一个管理员已被降级
	svc, _ := newTestService(repo)

	_, err := svc.SetUserRole(ctx, "admin-1", "admin-1", user.RoleUser)
	assert.ErrorIs(t, err, user.ErrLastAdmin)
	assert.Zero(t, repo.roleUpdates)
}

// TestSetUserRoleEventFromUsesGuardedPrevious 审计事件的 From 以仓储锁内回传的
// 真实前值为准，而不是调用方手里可能过期的快照。
//
// 场景：快照显示目标已是 admin，但另一个事务已把它降回 user。
// 旧实现的快照短路会把这次请求误判成幂等重试：DB 实际停在 user 却被
// 告知成功（漏写），且不发任何事件。判定下沉到临界区后，这次写入真实
// 发生，事件 From 也必须是他人的降级值 user 而非快照里的 admin。
func TestSetUserRoleEventFromUsesGuardedPrevious(t *testing.T) {
	ctx := context.Background()
	// 调用方读到的快照：admin
	target := newUser("u-1", "u@example.com", user.RoleAdmin)
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin), target)
	// 锁内真实当前值：user（模拟并发降级）
	repo.forcedCurrent = user.RoleUser
	svc, bus := newTestService(repo)

	summary, err := svc.SetUserRole(ctx, "admin-1", "u-1", user.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, user.RoleAdmin.String(), summary.Role)
	assert.Equal(t, 1, repo.roleUpdates, "DB 真实发生了变化，不得被过期快照短路成漏写")

	changes := bus.roleChanged()
	require.Len(t, changes, 1, "真实变更必须留下审计")
	assert.Equal(t, user.RoleUser.String(), changes[0].From, "From 取锁内真实前值，自环记录对取证毫无价值")
	assert.Equal(t, user.RoleAdmin.String(), changes[0].To)
}

func TestSetUserRoleAllowsDemotionWhenAnotherAdminRemains(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo(
		newUser("admin-1", "a@example.com", user.RoleAdmin),
		newUser("admin-2", "b@example.com", user.RoleAdmin),
	)
	svc, bus := newTestService(repo)

	summary, err := svc.SetUserRole(ctx, "admin-1", "admin-2", user.RoleUser)
	require.NoError(t, err)
	assert.Equal(t, user.RoleUser.String(), summary.Role)
	assert.Len(t, bus.roleChanged(), 1)
}

func TestSetUserRoleRejectsUnknownTarget(t *testing.T) {
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	svc, _ := newTestService(repo)

	_, err := svc.SetUserRole(context.Background(), "admin-1", "ghost", user.RoleAdmin)
	assert.ErrorIs(t, err, userErr.ErrNotFound, "目标不存在要原样透出 ErrNotFound 以便落到 404")
	assert.Zero(t, repo.roleUpdates)
}

func TestSetUserRoleRejectsInvalidRole(t *testing.T) {
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	svc, bus := newTestService(repo)

	_, err := svc.SetUserRole(context.Background(), "admin-1", "admin-1", user.Role("superuser"))
	// 必须是"角色非法"而不是"不能降级最后一个管理员"：乱值落进降级分支
	// 会把参数错误报成资源冲突，客户端会朝完全错误的方向重试
	assert.ErrorIs(t, err, user.ErrInvalidRole)
	assert.Zero(t, repo.countByCalls, "非法取值不该消耗一次统计查询")
	assert.Zero(t, repo.guardedCalls, "非法取值不得进入守卫临界区")
	assert.Zero(t, repo.roleUpdates)
	assert.Empty(t, bus.roleChanged())
}

func TestListUsersNormalizesPage(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo(newUser("u-1", "u@example.com", user.RoleUser))
	svc, _ := newTestService(repo)

	_, err := svc.ListUsers(ctx, user.UserQuery{Page: shared.Page{Limit: 10_000}})
	assert.ErrorIs(t, err, shared.ErrPageLimitExceeded, "超上限要显式报错而非静默截断")

	page, err := svc.ListUsers(ctx, user.UserQuery{})
	require.NoError(t, err)
	assert.Equal(t, 1, len(page.Items))
	assert.Equal(t, int64(1), page.Total)
	assert.Equal(t, 20, page.Limit, "缺省分页取领域默认值")
}

func TestListUsersPropagatesRepoError(t *testing.T) {
	boom := errors.New("connection refused")
	repo := newFakeRepo()
	repo.listErr = boom
	svc, _ := newTestService(repo)

	_, err := svc.ListUsers(context.Background(), user.UserQuery{})
	assert.ErrorIs(t, err, boom, "存储故障不能被包装成空列表")
}

// TestIsAdminMissingAccountIsNotAdmin 令牌有效但账号已删时按无权限处理。
//
// 报 401 会把数据不一致说成登录态问题，报 500 会把一次正常越权尝试说成服务故障，
// 两者都会把排障方向带偏。
func TestIsAdminMissingAccountIsNotAdmin(t *testing.T) {
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	svc, _ := newTestService(repo)

	isAdmin, err := svc.IsAdmin(context.Background(), "deleted-user")
	require.NoError(t, err)
	assert.False(t, isAdmin)
}

func TestIsAdminEmptyIDSkipsQuery(t *testing.T) {
	repo := newFakeRepo(newUser("admin-1", "a@example.com", user.RoleAdmin))
	svc, _ := newTestService(repo)

	isAdmin, err := svc.IsAdmin(context.Background(), "   ")
	require.NoError(t, err)
	assert.False(t, isAdmin)
	assert.Zero(t, repo.countByCalls)
}

func TestIsAdminReflectsRole(t *testing.T) {
	repo := newFakeRepo(
		newUser("admin-1", "a@example.com", user.RoleAdmin),
		newUser("u-1", "u@example.com", user.RoleUser),
	)
	svc, _ := newTestService(repo)

	isAdmin, err := svc.IsAdmin(context.Background(), "admin-1")
	require.NoError(t, err)
	assert.True(t, isAdmin)

	isAdmin, err = svc.IsAdmin(context.Background(), "u-1")
	require.NoError(t, err)
	assert.False(t, isAdmin)
}

func TestIsAdminPropagatesLookupError(t *testing.T) {
	boom := errors.New("dial timeout")
	repo := newFakeRepo()
	repo.findByIDErr = boom
	svc, _ := newTestService(repo)

	isAdmin, err := svc.IsAdmin(context.Background(), "u-1")
	assert.Error(t, err)
	assert.False(t, isAdmin, "查询失败必须默认拒绝，不能猜一个答案放行")
	assert.True(t, errors.Is(err, boom))
}
