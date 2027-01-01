package authentication

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// 应用层单测用内存替身跑通编排：真实令牌与 Redis 语义已由 infra/auth 覆盖，
// 这一层要验证的是“业务规则有没有按顺序执行”，而不是存储细节。

// fakeUserRepo user.UserRepository 的内存实现
type fakeUserRepo struct {
	users     map[string]*user.User
	updateErr error

	// 整行回写与按列写的调用次数：认证热路径一旦出现整行 Save，
	// 这些计数就会非零，下面的“不再调 Update”断言据此报失败
	updateCalls          int
	recordFailureCalls   int
	recordSuccessCalls   int
	lastFailureAttempts  int
	lastFailureJustLock  bool
	lastSuccessLoginTime time.Time
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{users: make(map[string]*user.User)}
}

func (r *fakeUserRepo) Create(_ context.Context, u *user.User) error {
	r.users[u.ID] = u
	return nil
}

// UpdateRole 认证流程本身不提权，这里只为满足仓储契约；
// 保留真实语义（找不到就 ErrNotFound）以免将来有测试误用假成功。
func (r *fakeUserRepo) UpdateRole(_ context.Context, userID string, role user.Role) error {
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.Role = role
	return nil
}

func (r *fakeUserRepo) FindByID(_ context.Context, id string) (*user.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, userErr.ErrNotFound
	}
	return u, nil
}

func (r *fakeUserRepo) FindByEmail(_ context.Context, email string) (*user.User, error) {
	for _, u := range r.users {
		if u.Email == email {
			return u, nil
		}
	}
	return nil, userErr.ErrNotFound
}

func (r *fakeUserRepo) ExistsByEmail(_ context.Context, email string) (bool, error) {
	for _, u := range r.users {
		if u.Email == email {
			return true, nil
		}
	}
	return false, nil
}

// List 本包不验证管理员检索，返回空页即可（真实实现由 app/user 的测试覆盖）
func (r *fakeUserRepo) List(_ context.Context, _ user.UserQuery) ([]*user.User, int64, error) {
	return nil, 0, nil
}

// CountByRole 按内存里的角色分布计数，供"最后一个管理员"类断言复用
func (r *fakeUserRepo) CountByRole(_ context.Context, role user.Role) (int64, error) {
	var count int64
	for _, u := range r.users {
		if u.Role == role {
			count++
		}
	}
	return count, nil
}

func (r *fakeUserRepo) Update(_ context.Context, u *user.User) error {
	r.updateCalls++
	if r.updateErr != nil {
		return r.updateErr
	}
	r.users[u.ID] = u
	return nil
}

// RecordLoginFailure 在内存里复现 SQL 侧的三条语义（与实体 IncrementFailedAttempts 一致），
// 让上层测试既能拿到返回值断言，又能验到落库后的存储状态
func (r *fakeUserRepo) RecordLoginFailure(
	_ context.Context, userID string, maxAttempts int, lockoutDuration time.Duration,
) (int, bool, error) {
	r.recordFailureCalls++
	if r.updateErr != nil {
		return 0, false, r.updateErr
	}
	u, ok := r.users[userID]
	if !ok {
		return 0, false, userErr.ErrNotFound
	}

	wasLocked := u.LockedUntil != nil && time.Now().Before(*u.LockedUntil)
	u.IncrementFailedAttempts(maxAttempts, lockoutDuration)

	justLocked := !wasLocked && u.LockedUntil != nil
	r.lastFailureAttempts = u.FailedAttempts
	r.lastFailureJustLock = justLocked

	return u.FailedAttempts, justLocked, nil
}

// RecordLoginSuccess 只动认证那几列，与真实现同形：
// 这样“登录把 role 改回去了”这类回归在替身上也会暴露（Update 路径不会）
func (r *fakeUserRepo) RecordLoginSuccess(_ context.Context, userID string, lastLoginAt time.Time) error {
	r.recordSuccessCalls++
	r.lastSuccessLoginTime = lastLoginAt
	if r.updateErr != nil {
		return r.updateErr
	}
	u, ok := r.users[userID]
	if !ok {
		return userErr.ErrNotFound
	}
	u.FailedAttempts = 0
	u.LockedUntil = nil
	u.LastLoginAt = ptr(lastLoginAt)
	return nil
}

// UpdateEmail 本包不验证换绑流程，保留领域规则（验证位清零）以免将来误用
func (r *fakeUserRepo) UpdateEmail(_ context.Context, userID, email string) error {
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

// SetUserRoleGuarded 认证流程不变角色；与 UpdateRole 同语义，另外拦住非法角色，
// 并像真实现一样在临界区内回传前值
func (r *fakeUserRepo) SetUserRoleGuarded(_ context.Context, userID string, role user.Role) (user.Role, error) {
	if !role.Valid() {
		return "", user.InvalidRoleError()
	}
	u, ok := r.users[userID]
	if !ok {
		return "", userErr.ErrNotFound
	}
	if u.Role == role {
		return u.Role, nil
	}
	if u.Role.IsAdmin() && !role.IsAdmin() {
		var others int64
		for _, other := range r.users {
			if other.ID != userID && other.Role.IsAdmin() {
				others++
			}
		}
		if others == 0 {
			return "", user.ErrLastAdmin
		}
	}
	previous := u.Role
	u.Role = role
	return previous, nil
}

func ptr[T any](v T) *T { return &v }

// fakeBus 记录已发布事件，便于断言审计链路是否被触发
type fakeBus struct{ published []events.DomainEvent }

func (b *fakeBus) Publish(_ context.Context, evt events.DomainEvent) error {
	b.published = append(b.published, evt)
	return nil
}

func (b *fakeBus) Subscribe(string, events.Handler) {}

func (b *fakeBus) names() []string {
	out := make([]string, 0, len(b.published))
	for _, evt := range b.published {
		out = append(out, evt.EventName())
	}
	return out
}

// loginFailedEvents 取出总线上已发布的登录失败事件。
//
// 只看事件名无法回答“这到底是哪一类失败”，而本批要修的正是 reason 的分流，
// 因此断言必须落在载荷字段上。
func loginFailedEvents(bus *fakeBus) []*user.LoginFailed {
	var out []*user.LoginFailed
	for _, evt := range bus.published {
		if failed, ok := evt.(*user.LoginFailed); ok {
			out = append(out, failed)
		}
	}
	return out
}

// fakeTokenService TokenService 端口的内存实现
type fakeTokenService struct {
	sessions map[string]*DeviceSession // sessionID → 会话
	tokenOf  map[string]string         // refreshToken → sessionID
	nextID   int
	// maxSessions > 0 时模拟“超限淘汰最旧”，与 infra 默认策略一致，
	// 用于验证应用层是否把淘汰动作转成了审计事件
	maxSessions int
	// clock 递增时钟：同一时刻创建的会话排不出先后，测试需要稳定顺序
	clock time.Time
	// issueErr 非空时模拟会话存储不可用（Redis 拿不到/写不进），
	// 用于验证注册"半成功"路径的对外语义
	issueErr error
}

func newFakeTokenService() *fakeTokenService {
	return &fakeTokenService{
		sessions: make(map[string]*DeviceSession),
		tokenOf:  make(map[string]string),
		clock:    time.Now(),
	}
}

func (f *fakeTokenService) IssueSession(
	_ context.Context, userID, _ string, device DeviceSession,
) (*TokenPair, error) {
	if f.issueErr != nil {
		return nil, f.issueErr
	}

	f.nextID++
	if device.SessionID == "" {
		device.SessionID = "sess-" + strconv.Itoa(f.nextID)
	}
	if device.CreatedAt.IsZero() {
		f.clock = f.clock.Add(time.Minute)
		device.CreatedAt = f.clock
	}
	device.UserID = userID

	// 刷新令牌逐次不同：真实实现是随机字节，替身若只按 SessionID 派生，
	// 就地轮换（沿用同一 SessionID）就会让新旧令牌相同，“一次性使用”的断言随之失真
	refresh := "rt-" + device.SessionID + "-" + strconv.Itoa(f.nextID)
	f.sessions[device.SessionID] = &device
	f.tokenOf[refresh] = device.SessionID

	var revoked []string
	if f.maxSessions > 0 {
		revoked = f.evictOldest(userID)
	}

	return &TokenPair{
		AccessToken:     "at-" + device.SessionID,
		RefreshToken:    refresh,
		ExpiresIn:       15 * time.Minute,
		RevokedSessions: revoked,
	}, nil
}

// evictOldest 只保留最新的 maxSessions 个会话，返回被淘汰的会话 ID
func (f *fakeTokenService) evictOldest(userID string) []string {
	active := make([]*DeviceSession, 0, len(f.sessions))
	for _, session := range f.sessions {
		if session.UserID == userID {
			active = append(active, session)
		}
	}
	sort.Slice(active, func(i, j int) bool {
		return active[i].CreatedAt.Before(active[j].CreatedAt)
	})

	overflow := len(active) - f.maxSessions
	if overflow <= 0 {
		return nil
	}

	revoked := make([]string, 0, overflow)
	for _, session := range active[:overflow] {
		f.revoke(session.SessionID)
		revoked = append(revoked, session.SessionID)
	}
	return revoked
}

// ValidateAccessToken 替身按“会话存活校验”模式实现（查不到会话即无效）；
// 应用层当前不调用它，保留是为了让端口契约在替身上也站得住。
func (f *fakeTokenService) ValidateAccessToken(_ context.Context, token string) (*AccessToken, error) {
	sessionID, ok := strings.CutPrefix(token, "at-")
	if !ok {
		return nil, authErr.ErrInvalidToken
	}
	session, ok := f.sessions[sessionID]
	if !ok {
		return nil, authErr.ErrInvalidToken
	}
	return &AccessToken{UserID: session.UserID, SessionID: sessionID}, nil
}

func (f *fakeTokenService) ResolveSession(_ context.Context, refreshToken string) (*DeviceSession, error) {
	sessionID, ok := f.tokenOf[refreshToken]
	if !ok {
		return nil, authErr.ErrTokenExpired
	}
	session, ok := f.sessions[sessionID]
	if !ok {
		return nil, authErr.ErrTokenExpired
	}
	return session, nil
}

func (f *fakeTokenService) RevokeSession(_ context.Context, refreshToken string) error {
	sessionID, ok := f.tokenOf[refreshToken]
	if !ok {
		// 与 infra 一致：刷新令牌一次性使用，重复消耗必须报错
		return authErr.ErrTokenExpired
	}
	f.revoke(sessionID)
	return nil
}

func (f *fakeTokenService) RevokeDevice(_ context.Context, userID, sessionID string) error {
	session, ok := f.sessions[sessionID]
	if !ok || (userID != "" && session.UserID != userID) {
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemNotFound, "Device session not found", 404)
	}
	f.revoke(sessionID)
	return nil
}

func (f *fakeTokenService) RevokeUserSessions(_ context.Context, userID string) error {
	for sessionID, session := range f.sessions {
		if session.UserID == userID {
			f.revoke(sessionID)
		}
	}
	return nil
}

func (f *fakeTokenService) ListUserSessions(_ context.Context, userID string) ([]DeviceSession, error) {
	var out []DeviceSession
	for _, session := range f.sessions {
		if session.UserID == userID {
			out = append(out, *session)
		}
	}
	return out, nil
}

func (f *fakeTokenService) revoke(sessionID string) {
	delete(f.sessions, sessionID)
	for token, id := range f.tokenOf {
		if id == sessionID {
			delete(f.tokenOf, token)
		}
	}
}

func (f *fakeTokenService) activeCount(userID string) int {
	var n int
	for _, session := range f.sessions {
		if session.UserID == userID {
			n++
		}
	}
	return n
}

// newTestService 组装一套只含内存替身的认证服务
func newTestService(t *testing.T, lockout LockoutPolicy) (*Service, *fakeUserRepo, *fakeTokenService, *fakeBus) {
	t.Helper()

	repo := newFakeUserRepo()
	tokens := newFakeTokenService()
	bus := &fakeBus{}

	return NewService(repo, tokens, bus, nil, lockout), repo, tokens, bus
}

// fakeAuthMetrics AuthMetrics 端口的记录型替身。
//
// 端口化的全部意义就在这类替身上：具体 *metrics.Metrics 会把计数写进全局
// registry，单元测试断言不到“某个分支是否真的上报”；换成接口后，埋点调用
// 本身就是可断言的对象，把“锁定/会话丢失必须进 metric”钉死。
type fakeAuthMetrics struct {
	successes      []string
	failures       [][2]string // {authType, reason}
	sessionLostOps []string
	registrations  int
}

func (m *fakeAuthMetrics) IncUserRegistration() { m.registrations++ }
func (m *fakeAuthMetrics) IncAuthSuccess(authType string) {
	m.successes = append(m.successes, authType)
}
func (m *fakeAuthMetrics) IncAuthFailure(authType, reason string) {
	m.failures = append(m.failures, [2]string{authType, reason})
}
func (m *fakeAuthMetrics) IncAuthSessionLost(op string) {
	m.sessionLostOps = append(m.sessionLostOps, op)
}

// failureReasons 取出已上报的失败因由序列，便于按 reason 断言分流
func (m *fakeAuthMetrics) failureReasons() []string {
	out := make([]string, 0, len(m.failures))
	for _, f := range m.failures {
		out = append(out, f[1])
	}
	return out
}

func mustRegistered(t *testing.T, svc *Service, email, password string) *user.User {
	t.Helper()

	resp, err := svc.Register(context.Background(), RegisterCommand{
		Email:      email,
		Password:   password,
		IP:         "203.0.113.1",
		UserAgent:  "Mozilla/5.0",
		DeviceType: "desktop",
	})
	require.NoError(t, err)
	require.NotNil(t, resp.User)

	return resp.User
}

func TestLockoutPolicyWithDefaults(t *testing.T) {
	got := LockoutPolicy{}.WithDefaults()
	assert.Equal(t, defaultMaxFailedAttempts, got.MaxFailedAttempts)
	assert.Equal(t, defaultLockoutDuration, got.LockoutDuration)

	kept := LockoutPolicy{MaxFailedAttempts: 2, LockoutDuration: time.Minute}.WithDefaults()
	assert.Equal(t, 2, kept.MaxFailedAttempts)
	assert.Equal(t, time.Minute, kept.LockoutDuration)
}

// TestRegisterIssuesDeviceSession 注册必须登记会话：否则该设备在设备列表里不可见、也无法撤销
func TestRegisterIssuesDeviceSession(t *testing.T) {
	svc, repo, tokens, bus := newTestService(t, LockoutPolicy{})

	resp, err := svc.Register(context.Background(), RegisterCommand{
		Email:      "Alice@Example.COM",
		Password:   "Password123!",
		IP:         "203.0.113.9",
		UserAgent:  "Mozilla/5.0 iPhone",
		DeviceType: "mobile",
	})
	require.NoError(t, err)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)

	// 邮箱整体小写归一（对 RFC 5321 的有意偏离，见 ValidateEmail）；
	// 不做这层归一，同一个 mailbox 能注册两个账号，审计主体与封禁全对不上
	assert.Equal(t, "alice@example.com", resp.User.Email)
	stored, err := repo.FindByID(context.Background(), resp.User.ID)
	require.NoError(t, err)
	assert.Equal(t, "alice@example.com", stored.Email)

	assert.Equal(t, 1, tokens.activeCount(resp.User.ID))
	assert.Contains(t, bus.names(), (&user.UserRegistered{}).EventName())
}

func TestRegisterRejectsDuplicateEmail(t *testing.T) {
	svc, _, _, _ := newTestService(t, LockoutPolicy{})

	mustRegistered(t, svc, "dup@example.com", "Password123!")

	_, err := svc.Register(context.Background(), RegisterCommand{
		Email:    "dup@example.com",
		Password: "Password456!",
	})
	assert.ErrorIs(t, err, userErr.ErrEmailAlreadyExists)
}

func TestRegisterInvalidEmail(t *testing.T) {
	svc, _, tokens, _ := newTestService(t, LockoutPolicy{})

	_, err := svc.Register(context.Background(), RegisterCommand{Email: "not-an-email", Password: "Password123!"})
	require.Error(t, err)
	assert.Zero(t, tokens.nextID, "校验失败不应签发令牌")
}

func TestLoginIssuesSessionWithDeviceInfo(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, bus := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "login@example.com", "Password123!")
	tokens.nextID = 0

	resp, err := svc.Login(ctx, LoginCommand{
		Email:      "login@EXAMPLE.com",
		Password:   "Password123!",
		IP:         "198.51.100.3",
		UserAgent:  "Mozilla/5.0 Macintosh",
		DeviceType: "desktop",
	})
	require.NoError(t, err)

	session, err := tokens.ResolveSession(ctx, resp.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, created.ID, session.UserID)
	assert.Equal(t, "198.51.100.3", session.IP)
	assert.Equal(t, "desktop", session.DeviceType)

	assert.NotNil(t, resp.User.LastLoginAt, "登录成功要更新最后登录时间")
	assert.Zero(t, resp.User.FailedAttempts)
	assert.Contains(t, bus.names(), (&user.UserLoggedIn{}).EventName())
}

// TestLoginUnknownEmailAndWrongPasswordShareError 两类失败对外同一错误，避免账号枚举
//
// 对外一致不等于对内一致：审计侧靠 reason 区分两种失败，
// 否则“有人拿不存在的邮箱在爆破”与“有人忘密码”在取证时长得一模一样。
func TestLoginUnknownEmailAndWrongPasswordShareError(t *testing.T) {
	ctx := context.Background()
	svc, _, _, bus := newTestService(t, LockoutPolicy{MaxFailedAttempts: 5, LockoutDuration: 15 * time.Minute})

	mustRegistered(t, svc, "exists@example.com", "Password123!")

	// 未知邮箱同样要进审计链路：audit_logs.user_id 虽然是 NOT NULL 但没有外键
	// （审计记录必须独立于用户存在），空串在这里表达“一次未命中的尝试”，
	// 回溯线索由 email 与 ip 提供
	_, err := svc.Login(ctx, LoginCommand{
		Email:    "nobody@example.com",
		Password: "Password123!",
		IP:       "203.0.113.9",
	})
	assert.ErrorIs(t, err, authErr.ErrInvalidCredentials)

	attempts := loginFailedEvents(bus)
	require.Len(t, attempts, 1, "未知邮箱的登录失败也要发事件")
	assert.Empty(t, attempts[0].UserID, "账号不存在时不能伪造 user_id")
	assert.Equal(t, "nobody@example.com", attempts[0].Email)
	assert.Equal(t, user.LoginFailedReasonUnknownEmail, attempts[0].Reason)

	// 存在的账号密码错：reason 必须与未知邮箱区分，且带上真实用户身份
	_, err = svc.Login(ctx, LoginCommand{Email: "exists@example.com", Password: "WrongPassword1!"})
	assert.ErrorIs(t, err, authErr.ErrInvalidCredentials)

	attempts = loginFailedEvents(bus)
	require.Len(t, attempts, 2)
	assert.Equal(t, user.LoginFailedReasonInvalidCredentials, attempts[1].Reason)
	assert.NotEmpty(t, attempts[1].UserID, "命中的账号要留下可关联的用户身份")

	// 邮箱格式非法不进审计链路：那只是请求形式错误，记进去会把爆破信号稀释在噪声里
	_, err = svc.Login(ctx, LoginCommand{Email: "  ", Password: "Password123!"})
	assert.ErrorIs(t, err, authErr.ErrInvalidCredentials)

	assert.Len(t, loginFailedEvents(bus), 2, "格式非法不应产生审计事件")
}

// TestLoginPersistsFailedAttempts 失败计数必须落库，否则锁定与风控形同虚设
func TestLoginPersistsFailedAttempts(t *testing.T) {
	ctx := context.Background()
	svc, repo, _, bus := newTestService(t, LockoutPolicy{MaxFailedAttempts: 3, LockoutDuration: 15 * time.Minute})

	created := mustRegistered(t, svc, "count@example.com", "Password123!")

	_, err := svc.Login(ctx, LoginCommand{Email: "count@example.com", Password: "WrongPassword1!"})
	require.Error(t, err)

	stored, err := repo.FindByID(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, stored.FailedAttempts)
	assert.Nil(t, stored.LockExpiresAt())
	assert.Contains(t, bus.names(), (&user.LoginFailed{}).EventName())
}

// TestLoginLocksAfterMaxAttempts 达到阈值即临时锁定，并额外发布 AccountLocked
func TestLoginLocksAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	svc, repo, tokens, bus := newTestService(t, LockoutPolicy{MaxFailedAttempts: 2, LockoutDuration: 15 * time.Minute})

	created := mustRegistered(t, svc, "lock@example.com", "Password123!")
	tokens.nextID = 0

	_, err := svc.Login(ctx, LoginCommand{Email: "lock@example.com", Password: "Wrong1!"})
	require.Error(t, err)
	_, err = svc.Login(ctx, LoginCommand{Email: "lock@example.com", Password: "Wrong2!"})
	assert.ErrorIs(t, err, authErr.ErrAccountLocked)

	stored, err := repo.FindByID(ctx, created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.LockExpiresAt())

	// 锁定期内即使密码正确也不能拿到令牌
	_, err = svc.Login(ctx, LoginCommand{Email: "lock@example.com", Password: "Password123!"})
	assert.ErrorIs(t, err, authErr.ErrAccountLocked)
	assert.Zero(t, tokens.nextID, "锁定期间不得签发令牌")

	names := bus.names()
	assert.Contains(t, names, (&user.AccountLocked{}).EventName())
}

// TestRefreshTokenRotatesSession 刷新要换发新令牌、沿用旧会话的创建时间与设备画像
func TestRefreshTokenRotatesSession(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, bus := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "refresh@example.com", "Password123!")
	login, err := svc.Login(ctx, LoginCommand{
		Email: "refresh@example.com", Password: "Password123!",
		IP: "198.51.100.9", UserAgent: "Mozilla/5.0 Android", DeviceType: "mobile",
	})
	require.NoError(t, err)

	original, err := tokens.ResolveSession(ctx, login.RefreshToken)
	require.NoError(t, err)
	before, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)

	refreshed, err := svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	require.NoError(t, err)
	assert.NotEqual(t, login.RefreshToken, refreshed.RefreshToken, "刷新令牌必须一次性使用")

	// 旧令牌再也换不到会话
	_, err = tokens.ResolveSession(ctx, login.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)

	newSession, err := tokens.ResolveSession(ctx, refreshed.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, original.SessionID, newSession.SessionID, "轮换必须就地更新同一会话")
	assert.Equal(t, original.CreatedAt, newSession.CreatedAt, "登录时间不应被刷新重置")
	assert.Equal(t, "198.51.100.9", newSession.IP)
	assert.Equal(t, "mobile", newSession.DeviceType)
	after, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)
	assert.Len(t, after, len(before), "轮换不应叠加会话")

	assert.Contains(t, bus.names(), (&user.TokenRefreshed{}).EventName())
}

// TestRefreshTokenRejectsLockedAccount 锁定账户必须不能通过刷新继续续命
func TestRefreshTokenRejectsLockedAccount(t *testing.T) {
	ctx := context.Background()
	svc, repo, tokens, _ := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "frozen@example.com", "Password123!")
	login, err := svc.Login(ctx, LoginCommand{Email: "frozen@example.com", Password: "Password123!"})
	require.NoError(t, err)

	// 模拟管理员强制锁定
	stored, err := repo.FindByID(ctx, created.ID)
	require.NoError(t, err)
	stored.Locked = true
	require.NoError(t, repo.Update(ctx, stored))

	_, err = svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	assert.ErrorIs(t, err, authErr.ErrAccountLocked)

	// 锁定判定在撤销之前，旧会话仍归用户，解锁后可继续使用
	_, err = tokens.ResolveSession(ctx, login.RefreshToken)
	require.NoError(t, err)
}

func TestRefreshTokenUnknownToken(t *testing.T) {
	svc, _, _, _ := newTestService(t, LockoutPolicy{})

	_, err := svc.RefreshToken(context.Background(), RefreshTokenCommand{RefreshToken: "rt-missing"})
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)
}

// TestRefreshTokenSingleUse 同一刷新令牌只能换一次令牌：重放必须被拒。
//
// 若重放被吐成成功，一次泄露的凭证就能持续派生多个有效会话，
// 设了上限也会被这些派生会话占满。
func TestRefreshTokenSingleUse(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _ := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "reuse@example.com", "Password123!")
	login, err := svc.Login(ctx, LoginCommand{Email: "reuse@example.com", Password: "Password123!"})
	require.NoError(t, err)

	before, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)

	_, err = svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	require.NoError(t, err)

	_, err = svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	assert.ErrorIs(t, err, authErr.ErrTokenExpired, "重放已消费的刷新令牌必须被拒")

	after, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)
	assert.Len(t, after, len(before), "重放不得再登记新会话")
}

// TestLogoutRevokesOnlyCurrentSession 单设备登出不得把用户其他设备一起踢掉
func TestLogoutRevokesOnlyCurrentSession(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, bus := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "multi@example.com", "Password123!")
	phone, err := svc.Login(ctx, LoginCommand{Email: "multi@example.com", Password: "Password123!", DeviceType: "mobile"})
	require.NoError(t, err)
	laptop, err := svc.Login(ctx, LoginCommand{Email: "multi@example.com", Password: "Password123!", DeviceType: "desktop"})
	require.NoError(t, err)

	phoneSession, err := tokens.ResolveSession(ctx, phone.RefreshToken)
	require.NoError(t, err)
	before := tokens.activeCount(created.ID)

	require.NoError(t, svc.Logout(ctx, LogoutCommand{UserID: created.ID, SessionID: phoneSession.SessionID}))

	assert.Equal(t, before-1, tokens.activeCount(created.ID), "只能带走当前会话")
	_, err = tokens.ResolveSession(ctx, laptop.RefreshToken)
	require.NoError(t, err, "另一台设备应仍然在线")
	assert.Contains(t, bus.names(), (&user.UserLoggedOut{}).EventName())
}

// TestLogoutRequiresSessionID 令牌缺少会话标识时显式失败，绝不退化成全端下线
func TestLogoutRequiresSessionID(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, _ := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "legacy@example.com", "Password123!")

	err := svc.Logout(ctx, LogoutCommand{UserID: created.ID})
	assert.ErrorIs(t, err, authErr.ErrInvalidToken)
	assert.Equal(t, 1, tokens.activeCount(created.ID), "失败路径不得撤销会话")
}

// TestLogoutAll 全端下线清空该用户全部会话，但不影响其他用户
func TestLogoutAll(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, bus := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "all@example.com", "Password123!")
	other := mustRegistered(t, svc, "other@example.com", "Password123!")
	_, err := svc.Login(ctx, LoginCommand{Email: "all@example.com", Password: "Password123!"})
	require.NoError(t, err)

	require.NoError(t, svc.LogoutAll(ctx, created.ID))
	assert.Zero(t, tokens.activeCount(created.ID))
	assert.Equal(t, 1, tokens.activeCount(other.ID))
	assert.Contains(t, bus.names(), (&user.UserLoggedOut{}).EventName())
}

func TestListDevicesAndRevokeDevice(t *testing.T) {
	ctx := context.Background()
	svc, _, tokens, _ := newTestService(t, LockoutPolicy{})

	created := mustRegistered(t, svc, "panel@example.com", "Password123!")

	sessions, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)
	require.Len(t, sessions, 1)

	// 越权撤销他人会话按“不存在”处理
	err = svc.RevokeDevice(ctx, "someone-else", sessions[0].SessionID)
	require.Error(t, err)
	var appErr *appErrors.AppError
	require.True(t, errors.As(err, &appErr))
	assert.Equal(t, 404, appErr.HTTPStatus)
	assert.Equal(t, 1, tokens.activeCount(created.ID))

	require.NoError(t, svc.RevokeDevice(ctx, created.ID, sessions[0].SessionID))
	assert.Zero(t, tokens.activeCount(created.ID))
}

func TestLoginReturnsInternalErrorOnRepoFailure(t *testing.T) {
	ctx := context.Background()
	svc, repo, _, _ := newTestService(t, LockoutPolicy{})

	mustRegistered(t, svc, "dbfail@example.com", "Password123!")
	repo.updateErr = errors.New("connection reset")

	_, err := svc.Login(ctx, LoginCommand{Email: "dbfail@example.com", Password: "Password123!"})
	require.Error(t, err)
	assert.NotErrorIs(t, err, authErr.ErrInvalidCredentials, "基础设施故障不能伪装成凭证错误")
}

// eventsOf 取出总线里指定类型的领域事件
func eventsOf[T events.DomainEvent](bus *fakeBus) []T {
	var out []T
	for _, evt := range bus.published {
		if e, ok := evt.(T); ok {
			out = append(out, e)
		}
	}
	return out
}

// TestLoginPublishesEvictionEvent 会话被挤占必须进审计，否则用户只是“莫名掉线”，
// 安全侧也失去一条典型的账号接管线索
func TestLoginPublishesEvictionEvent(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	tokens := newFakeTokenService()
	tokens.maxSessions = 2
	bus := &fakeBus{}
	svc := NewService(repo, tokens, bus, nil, LockoutPolicy{})

	created := mustRegistered(t, svc, "kick@example.com", "Password123!")

	// 注册已占 1 个会话，这次登录后仍未超限
	_, err := svc.Login(ctx, LoginCommand{
		Email: "kick@example.com", Password: "Password123!", DeviceType: "laptop",
	})
	require.NoError(t, err)
	assert.Empty(t, eventsOf[*user.DeviceSessionsEvicted](bus), "未超限不得发驱逐事件")

	third, err := svc.Login(ctx, LoginCommand{
		Email: "kick@example.com", Password: "Password123!",
		IP: "203.0.113.7", UserAgent: "Mozilla/5.0 Chrome", DeviceType: "desktop",
	})
	require.NoError(t, err)

	evictions := eventsOf[*user.DeviceSessionsEvicted](bus)
	require.Len(t, evictions, 1)
	evt := evictions[0]
	assert.Equal(t, created.ID, evt.UserID)
	assert.Equal(t, "203.0.113.7", evt.IP, "应记下是哪次登录挤占了旧设备")
	require.Len(t, evt.RevokedSessionIDs, 1)

	// 被驱逐的会话确实已不在活跃列表里
	active, err := svc.ListDevices(ctx, created.ID)
	require.NoError(t, err)
	require.Len(t, active, 2)
	for _, session := range active {
		assert.NotEqual(t, evt.RevokedSessionIDs[0], session.SessionID)
	}

	assert.Contains(t, bus.names(), (&user.UserLoggedIn{}).EventName())

	// 事件会被序列化进审计表，令牌明文一旦入库等同凭据泄露
	payload, err := json.Marshal(evt)
	require.NoError(t, err)
	assert.NotContains(t, string(payload), third.RefreshToken)
}

// TestAuthHotPathsUseColumnWrites 登录失败/成功与刷新三条路径必须走按列写，不得整行回写。
//
// 整行 Save 携带的是"本次读取的快照"，会把快照之后并发推进的 failed_attempts /
// locked_until 与管理员刚改的 role 一起抹回去：前者让爆破永远锁不住账号，
// 后者等于一次普通登录就能把刚被降权的人提回来。断言 updateCalls 恒为 0 是唯一
// 能在单测层面拦住这种回归的方式（并发丢失更新本身留给集成测试）。
func TestAuthHotPathsUseColumnWrites(t *testing.T) {
	ctx := context.Background()
	svc, repo, _, bus := newTestService(t, LockoutPolicy{MaxFailedAttempts: 2, LockoutDuration: time.Minute})

	created := mustRegistered(t, svc, "columns@example.com", "Password123!")
	require.Zero(t, repo.updateCalls, "注册路径也不该出现整行更新")

	// 第一次失败：走 RecordLoginFailure，事件里的计数取返回值
	_, err := svc.Login(ctx, LoginCommand{Email: "columns@example.com", Password: "Wrong1!"})
	assert.ErrorIs(t, err, authErr.ErrInvalidCredentials)
	assert.Equal(t, 1, repo.recordFailureCalls)
	assert.Equal(t, 1, repo.lastFailureAttempts)
	assert.Zero(t, repo.updateCalls, "登录失败路径禁止整行 Save")

	// 第二次失败达阈值：justLocked 必须来自仓储返回值而非内存判定
	_, err = svc.Login(ctx, LoginCommand{Email: "columns@example.com", Password: "Wrong2!"})
	assert.ErrorIs(t, err, authErr.ErrAccountLocked)
	assert.True(t, repo.lastFailureJustLock)
	assert.Zero(t, repo.updateCalls)

	locked := eventsOf[*user.AccountLocked](bus)
	require.Len(t, locked, 1, "锁定时必须发 AccountLocked 事件")
	assert.Equal(t, 2, locked[0].FailedAttempts, "事件载荷用返回计数，不用旧快照的字段")
	assert.False(t, locked[0].LockedUntil.IsZero())

	// 模拟锁定期满：清掉锁定与计数后重新登录成功
	stored := repo.users[created.ID]
	stored.LockedUntil = nil
	stored.FailedAttempts = 0

	login, err := svc.Login(ctx, LoginCommand{Email: "columns@example.com", Password: "Password123!"})
	require.NoError(t, err)
	assert.Equal(t, 1, repo.recordSuccessCalls)
	assert.Zero(t, repo.updateCalls, "登录成功路径禁止整行 Save")
	assert.Zero(t, stored.FailedAttempts)
	assert.Nil(t, stored.LockedUntil)
	require.NotNil(t, stored.LastLoginAt)
	assert.WithinDuration(t, repo.lastSuccessLoginTime, *stored.LastLoginAt, time.Second)

	// 刷新同样按列写（它也是一次凭证使用，顺带清旧计数）
	_, err = svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	require.NoError(t, err)
	assert.Equal(t, 2, repo.recordSuccessCalls)
	assert.Zero(t, repo.updateCalls, "刷新路径禁止整行 Save")
}

// TestRegisterIssueSessionFailureReturnsSessionUnavailable 注册"半成功"必须说清状态。
//
// 用户已落库而会话签发失败时，返回含糊的 500 会让用户重试注册、撞上 409，
// 从此以为账号没建成——而真实情况是账号可用、只差一次登录。
// 503 + 可识别错误码既能让客户端区分归责方向，也不会把一次已发生的写入伪装成失败。
func TestRegisterIssueSessionFailureReturnsSessionUnavailable(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	tokens := newFakeTokenService()
	bus := &fakeBus{}
	svc := NewService(repo, tokens, bus, nil, LockoutPolicy{})

	cause := errors.New("redis: connection refused")
	tokens.issueErr = cause

	_, err := svc.Register(ctx, RegisterCommand{
		Email: "half@example.com", Password: "Password123!", IP: "203.0.113.7",
	})
	require.Error(t, err)

	var appErr *appErrors.AppError
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, appErrors.ErrCodeAuthSessionUnavailable, appErr.Code)
	assert.Equal(t, http.StatusServiceUnavailable, appErr.HTTPStatus)
	assert.Equal(t, "Account created, but sign-in failed. Please log in again.", appErr.Message)
	// 真实原因留在 Err 里进日志，不出现在对外 Message 中
	assert.ErrorIs(t, err, cause)

	// 账号确实已经落库：不做删除补偿，用户下一次直接登录即可
	stored, findErr := repo.FindByEmail(ctx, "half@example.com")
	require.NoError(t, findErr, "签发失败不得回滚已建好的账号")
	assert.NotNil(t, stored)

	// 签发失败时不得发 UserRegistered：此刻用户还登不进去，
	// 提前留一条"注册成功"的审计会让活动时线与实际可用状态对不上
	assert.NotContains(t, bus.names(), (&user.UserRegistered{}).EventName())
}

// TestRegisterPublishesSelfServiceEventWithoutActor 自助注册的 ActorID 必须为空。
//
// 执行者就是本人，留空与"管理员建号带 actor"是同一套口径的两面：
// 若非空，审计会把一次自助注册记成"有人替别人开了账号"，误导账号接管调查。
func TestRegisterPublishesSelfServiceEventWithoutActor(t *testing.T) {
	ctx := context.Background()
	svc, _, _, bus := newTestService(t, LockoutPolicy{})

	resp, err := svc.Register(ctx, RegisterCommand{Email: "self@example.com", Password: "Password123!"})
	require.NoError(t, err)

	registered := eventsOf[*user.UserRegistered](bus)
	require.Len(t, registered, 1)
	assert.Equal(t, resp.User.ID, registered[0].UserID)
	assert.Empty(t, registered[0].ActorID, "自助注册没有第三方执行者")
}

// TestLoginLockReportsAccountLockedFailure 锁定发生时必须以 account_locked 因由上报失败。
//
// 这是端口化要钉死的行为：只看总线事件能证明“发了审计”，但看板侧的爆破锁定计数
// 靠的是 metric。若 justLocked 分支漏调 IncAuthFailure(account_locked)，运维面板上
// “因锁定被拒”会恒为 0，锁定的安全效果在监控里完全隐形。
func TestLoginLockReportsAccountLockedFailure(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	tokens := newFakeTokenService()
	bus := &fakeBus{}
	m := &fakeAuthMetrics{}
	svc := NewService(repo, tokens, bus, m, LockoutPolicy{MaxFailedAttempts: 2, LockoutDuration: 15 * time.Minute})

	mustRegistered(t, svc, "metric-lock@example.com", "Password123!")

	// 第一次密码错：未达阈值，上报 invalid_credentials
	_, err := svc.Login(ctx, LoginCommand{Email: "metric-lock@example.com", Password: "Wrong1!"})
	assert.ErrorIs(t, err, authErr.ErrInvalidCredentials)

	// 第二次达阈值触发锁定：这一次必须以 account_locked 上报
	_, err = svc.Login(ctx, LoginCommand{Email: "metric-lock@example.com", Password: "Wrong2!"})
	require.ErrorIs(t, err, authErr.ErrAccountLocked)

	require.NotEmpty(t, m.failures)
	assert.Equal(t, "password", m.failures[len(m.failures)-1][0], "失败因由要挂在 password 凭证类型上")
	assert.Equal(t, user.LoginFailedReasonAccountLocked, m.failures[len(m.failures)-1][1],
		"锁定这一次必须以 account_locked 上报")
	assert.Contains(t, m.failureReasons(), user.LoginFailedReasonAccountLocked)
}

// TestRefreshIssueFailureReportsSessionLost 刷新“旧令牌已消费、重签发失败”必须上报会话丢失。
//
// 先消费后签发是有意取舍，代价是签发失败会把会话永久抹掉；没有这条 metric，
// 基础设施抖动放大成批量登出时只能靠翻日志发现，看板上看不到登出尖峰。
func TestRefreshIssueFailureReportsSessionLost(t *testing.T) {
	ctx := context.Background()
	repo := newFakeUserRepo()
	tokens := newFakeTokenService()
	bus := &fakeBus{}
	m := &fakeAuthMetrics{}
	svc := NewService(repo, tokens, bus, m, LockoutPolicy{})

	mustRegistered(t, svc, "metric-refresh@example.com", "Password123!")
	login, err := svc.Login(ctx, LoginCommand{Email: "metric-refresh@example.com", Password: "Password123!"})
	require.NoError(t, err)

	// 登录成功后让签发失败：刷新链路先原子消费旧令牌，再签发新令牌时失败
	tokens.issueErr = errors.New("redis: connection refused")

	_, err = svc.RefreshToken(ctx, RefreshTokenCommand{RefreshToken: login.RefreshToken})
	require.Error(t, err)
	assert.Equal(t, []string{"refresh"}, m.sessionLostOps,
		"签发失败确实以 refresh 链路上报了一次会话丢失")
}
