package authentication

import (
	"context"
	"encoding/json"
	"errors"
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
	if r.updateErr != nil {
		return r.updateErr
	}
	r.users[u.ID] = u
	return nil
}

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
