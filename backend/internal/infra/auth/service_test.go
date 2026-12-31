package auth

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
)

// statusCodeOf 取出 AppError 对外的 HTTP 状态码，用于断言“越权等于不存在”
func statusCodeOf(t *testing.T, err error) int {
	t.Helper()

	var appErr *appErrors.AppError
	require.ErrorAs(t, err, &appErr)

	return appErr.HTTPStatus
}

// newTestService 起一个内存 Redis 并装配真实客户端，
// 让键结构、pipeline 与 TTL 行为都走真实代码路径。
func newTestService(t *testing.T, mutate func(*Config)) (*Service, *miniredis.Miniredis) {
	t.Helper()

	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)

	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("close redis client: %v", err)
		}
	})

	cfg := validConfig()
	if mutate != nil {
		mutate(&cfg)
	}

	svc, err := NewService(client, cfg)
	require.NoError(t, err)

	return svc, mr
}

func issue(t *testing.T, svc *Service, userID, device string) *authentication.TokenPair {
	t.Helper()

	pair, err := svc.IssueSession(context.Background(), userID, userID+"@example.com", authentication.DeviceSession{
		IP:         "203.0.113.7",
		UserAgent:  "Mozilla/5.0 " + device,
		DeviceType: device,
	})
	require.NoError(t, err)

	return pair
}

func TestNewServiceRejectsInvalidConfig(t *testing.T) {
	_, err := NewService(redis.NewClient(&redis.Options{}), Config{JWTSecret: "too-short"})
	require.Error(t, err)
}

func TestIssueSessionRejectsEmptyUserID(t *testing.T) {
	svc, _ := newTestService(t, nil)

	_, err := svc.IssueSession(context.Background(), "", "a@b.com", authentication.DeviceSession{})
	require.Error(t, err)
}

// TestIssueSessionSeparatesCredentialFromSessionID 是本次改造的核心安全约束：
// 设备列表要回传会话 ID，若它同时就是刷新令牌，被窃的访问令牌即可拿走长期凭证。
func TestIssueSessionSeparatesCredentialFromSessionID(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	require.NotEmpty(t, pair.RefreshToken)
	assert.Positive(t, pair.ExpiresIn)

	access, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.NoError(t, err)
	assert.NotEmpty(t, access.SessionID)
	assert.NotEqual(t, pair.RefreshToken, access.SessionID)

	session, err := svc.ResolveSession(ctx, pair.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, access.SessionID, session.SessionID)
	assert.Equal(t, "user-1", session.UserID)
	assert.Equal(t, "chrome", session.DeviceType)
	assert.WithinDuration(t, time.Now(), session.CreatedAt, time.Minute)
}

func TestResolveSessionUnknownToken(t *testing.T) {
	svc, _ := newTestService(t, nil)

	_, err := svc.ResolveSession(context.Background(), "ffffffffffffffffffffffffffffffff")
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)

	_, err = svc.ResolveSession(context.Background(), "")
	assert.ErrorIs(t, err, authErr.ErrInvalidToken)
}

// TestRevokeSessionMakesRefreshFail 撤销后旧刷新令牌必须立刻换不到会话
func TestRevokeSessionMakesRefreshFail(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	require.NoError(t, svc.RevokeSession(ctx, pair.RefreshToken))

	_, err := svc.ResolveSession(ctx, pair.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)

	// 重复消耗同一凭证必须报错，不能幂等吞掉：否则并发重放能各自换出一个新会话
	assert.ErrorIs(t, svc.RevokeSession(ctx, pair.RefreshToken), authErr.ErrTokenExpired)
}

// TestRevokeSessionOnlyOneWinner 同一个刷新令牌被消费两次时，只有第一次能拿到消费权
func TestRevokeSessionOnlyOneWinner(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	require.NoError(t, svc.RevokeSession(ctx, pair.RefreshToken))

	before, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)

	// 重放：既不能撤销到别人的会话，也不能让会话数继续下降
	assert.ErrorIs(t, svc.RevokeSession(ctx, pair.RefreshToken), authErr.ErrTokenExpired)
	after, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Equal(t, len(before), len(after))
}

// TestRevokeSessionAfterDeviceRevoke 设备面板踢下线后，飞中的刷新请求不得继续消耗凭证
func TestRevokeSessionAfterDeviceRevoke(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	session, err := svc.ResolveSession(ctx, pair.RefreshToken)
	require.NoError(t, err)

	require.NoError(t, svc.RevokeDevice(ctx, "user-1", session.SessionID))
	assert.ErrorIs(t, svc.RevokeSession(ctx, pair.RefreshToken), authErr.ErrTokenExpired)
}

// TestRevokeSessionConcurrentClaim 并发用同一凭证撤销时，只能有一个请求拿到消费权。
//
// 这是“一次性凭证”的真正保证：串行测试只能证明先后，证明不了互斥。
func TestRevokeSessionConcurrentClaim(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()
	pair := issue(t, svc, "user-1", "chrome")

	const racers = 8
	var claimed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})

	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := svc.RevokeSession(ctx, pair.RefreshToken); err == nil {
				claimed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int32(1), claimed.Load(), "GETDEL 必须只让一个请求成功消费")
}

// TestRevokeDeviceOwnership 他人会话既不能被撤销，也不应泄露存在性
func TestRevokeDeviceOwnership(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	alice := issue(t, svc, "alice", "chrome")
	bob := issue(t, svc, "bob", "safari")

	aliceSession, err := svc.ResolveSession(ctx, alice.RefreshToken)
	require.NoError(t, err)
	bobSession, err := svc.ResolveSession(ctx, bob.RefreshToken)
	require.NoError(t, err)

	err = svc.RevokeDevice(ctx, "alice", bobSession.SessionID)
	require.Error(t, err)
	assert.Equal(t, 404, statusCodeOf(t, err))

	// 失败的越权撤销不能动到目标会话
	_, err = svc.ResolveSession(ctx, bob.RefreshToken)
	require.NoError(t, err)

	require.NoError(t, svc.RevokeDevice(ctx, "alice", aliceSession.SessionID))
	_, err = svc.ResolveSession(ctx, alice.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)
}

// TestListUserSessionsOrdering 设备列表按建立时间倒序，且带真实会话 ID
func TestListUserSessionsOrdering(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	base := time.Now().Add(-time.Hour)
	for i, device := range []string{"phone", "laptop", "tablet"} {
		_, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
			SessionID:  "sess-" + string(rune('a'+i)),
			DeviceType: device,
			CreatedAt:  base.Add(time.Duration(i) * time.Hour),
		})
		require.NoError(t, err)
	}

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	require.Len(t, sessions, 3)

	// 倒序：最后建立的 tablet 在最前
	assert.Equal(t, "sess-c", sessions[0].SessionID)
	assert.Equal(t, "tablet", sessions[0].DeviceType)
	assert.Equal(t, "sess-a", sessions[2].SessionID)

	for _, s := range sessions {
		assert.Equal(t, "user-1", s.UserID)
	}

	_, err = svc.ListUserSessions(ctx, "")
	require.Error(t, err)
}

// TestEnforceLimitEvictsOldest 开启 auto_revoke_oldest 时，超限的最旧会话被淘汰
func TestEnforceLimitEvictsOldest(t *testing.T) {
	svc, mr := newTestService(t, func(c *Config) {
		c.MaxDevices = 2
		c.AutoRevokeOldest = true
	})
	ctx := context.Background()
	base := time.Now().Add(-3 * time.Hour)

	issueAt := func(device string, createdAt time.Time) *authentication.TokenPair {
		pair, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
			DeviceType: device,
			CreatedAt:  createdAt,
		})
		require.NoError(t, err)

		return pair
	}

	oldest := issueAt("old-phone", base)
	middle := issueAt("laptop", base.Add(time.Hour))

	oldestSession, err := svc.ResolveSession(ctx, oldest.RefreshToken)
	require.NoError(t, err)

	// 第三次登录超限，应淘汰 oldest
	newest := issueAt("tablet", base.Add(2*time.Hour))

	// 被挤占的会话必须随令牌回传，否则应用层无法把它送进审计链路
	assert.Equal(t, []string{oldestSession.SessionID}, newest.RevokedSessions)
	assert.Empty(t, middle.RevokedSessions, "未超限时不应报告淘汰")

	// 淘汰要连凭证与反向映射一并清掉，不能只从索引摘走（否则“踢了但还能续期”）
	assert.False(t, mr.Exists(deviceKey(oldestSession.SessionID)))
	assert.False(t, mr.Exists(sessionTokenKey(oldestSession.SessionID)))
	assert.False(t, mr.Exists(refreshKey(oldest.RefreshToken)))

	_, err = svc.ResolveSession(ctx, oldest.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, "tablet", sessions[0].DeviceType)
	assert.Equal(t, "laptop", sessions[1].DeviceType)

	for _, pair := range []*authentication.TokenPair{middle, newest} {
		_, err := svc.ResolveSession(ctx, pair.RefreshToken)
		require.NoError(t, err, "较新的会话不应被误删")
	}
}

// TestEnforceLimitDisabled 关闭自动淘汰时只告警，不挤占既有会话
func TestEnforceLimitDisabled(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) {
		c.MaxDevices = 1
		c.AutoRevokeOldest = false
	})
	ctx := context.Background()

	first := issue(t, svc, "user-1", "phone")
	second := issue(t, svc, "user-1", "laptop")

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Len(t, sessions, 2)
	assert.Empty(t, second.RevokedSessions, "不挤占时不得报告淘汰")

	_, err = svc.ResolveSession(ctx, first.RefreshToken)
	require.NoError(t, err)
}

// TestEnforceLimitUnlimited max_devices<=0 表示不限制
func TestEnforceLimitUnlimited(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.MaxDevices = 0 })
	ctx := context.Background()

	for range 4 {
		issue(t, svc, "user-1", "chrome")
	}

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Len(t, sessions, 4)
}

// TestRevokeUserSessions 全端下线后所有刷新令牌失效，索引键被回收
func TestRevokeUserSessions(t *testing.T) {
	svc, mr := newTestService(t, nil)
	ctx := context.Background()

	first := issue(t, svc, "user-1", "phone")
	second := issue(t, svc, "user-1", "laptop")
	other := issue(t, svc, "user-2", "tablet")

	require.NoError(t, svc.RevokeUserSessions(ctx, "user-1"))

	for _, pair := range []*authentication.TokenPair{first, second} {
		_, err := svc.ResolveSession(ctx, pair.RefreshToken)
		assert.ErrorIs(t, err, authErr.ErrTokenExpired)
	}

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Empty(t, sessions)
	assert.False(t, mr.Exists(userIndexKey("user-1")), "空索引应被删除，避免留下幽灵键")

	// 其他用户的会话不受影响
	_, err = svc.ResolveSession(ctx, other.RefreshToken)
	require.NoError(t, err)
}

// TestRevokeUserSessionsRacesWithLogin 全端下线与并发登录交错时不得留下幽灵会话。
//
// dropAll 取索引快照到清理之间存在窗口：若按整键 DEL 索引收尾，窗口里登记的新会话
// 会被一并抹掉索引成员，而它的明细键与刷新令牌仍然存在——于是它“能继续刷新，
// 却不出现在设备列表里，也不受会话上限治理”。
// 该竞态窗口无法单线程复现，因此断言的是不变式（可刷新集合 == 列表集合）而非具体顺序。
func TestRevokeUserSessionsRacesWithLogin(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	var all []*authentication.TokenPair

	for round := 0; round < 40; round++ {
		var (
			wg       sync.WaitGroup
			start    = make(chan struct{})
			mu       sync.Mutex
			issued   []*authentication.TokenPair
			issueErr error
			revoke   error
		)

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			pair, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
				DeviceType: "phone",
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				issueErr = err
				return
			}
			issued = append(issued, pair)
		}()
		go func() {
			defer wg.Done()
			<-start
			revoke = svc.RevokeUserSessions(ctx, "user-1")
		}()
		close(start)
		wg.Wait()

		require.NoError(t, issueErr)
		require.NoError(t, revoke)
		all = append(all, issued...)

		sessions, err := svc.ListUserSessions(ctx, "user-1")
		require.NoError(t, err)

		listed := make(map[string]bool, len(sessions))
		for _, session := range sessions {
			listed[session.SessionID] = true
		}

		resolvable := make(map[string]bool, len(all))
		for _, pair := range all {
			session, err := svc.ResolveSession(ctx, pair.RefreshToken)
			if err == nil {
				resolvable[session.SessionID] = true
				continue
			}
			assert.ErrorIs(t, err, authErr.ErrTokenExpired, "未通过校验的会话只能是因为已被撤销")
		}

		assert.Equal(t, resolvable, listed,
			"可刷新的会话集合必须与设备列表完全一致，否则就是漏治的幽灵会话")
	}
}

// TestSessionsExpireWithTTL 明细键过期后，刷新与列表都不应再看到会话
func TestSessionsExpireWithTTL(t *testing.T) {
	svc, mr := newTestService(t, func(c *Config) { c.RefreshTTL = time.Hour })
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "phone")

	mr.FastForward(time.Hour + time.Minute)

	_, err := svc.ResolveSession(ctx, pair.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired)

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Empty(t, sessions)
}

// TestSessionAbsoluteLifetimeRejectsBackdatedCreation 会话按 CreatedAt 绝对失效。
//
// FastForward 只推 Redis 的 TTL，不会推 utils.Now()，因此验不了这层逻辑判定；
// 而“持续刷新就能永生”恰恰要靠 CreatedAt 判定拦住，所以用回填的创建时间直接构造。
func TestSessionAbsoluteLifetimeRejectsBackdatedCreation(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.RefreshTTL = time.Hour })
	ctx := context.Background()

	stale, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
		DeviceType: "ancient-phone",
		CreatedAt:  time.Now().Add(-2 * time.Hour),
	})
	require.NoError(t, err)

	_, err = svc.ResolveSession(ctx, stale.RefreshToken)
	assert.ErrorIs(t, err, authErr.ErrTokenExpired, "超过绝对期限后不能再解析")

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	assert.Empty(t, sessions, "已超绝对期限的会话不得出现在设备列表里")
}

// TestListReapKeepsFreshIndex 回收幽灵成员时只按身份 ZREM，不得整键删除索引。
//
// “全部成员都已失效”是读取时的快照，期间完全可能有新会话登记；
// 删键会让新会话变成“能刷新、但设备列表与上限治理都看不到”的幽灵会话。
func TestListReapKeepsFreshIndex(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.RefreshTTL = time.Hour })
	ctx := context.Background()

	// 一条逻辑上已失效、但物理键仍在的旧会话，用于触发惰性回收
	_, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
		DeviceType: "ancient",
		CreatedAt:  time.Now().Add(-3 * time.Hour),
	})
	require.NoError(t, err)

	fresh := issue(t, svc, "user-1", "laptop")

	sessions, err := svc.ListUserSessions(ctx, "user-1")
	require.NoError(t, err)
	require.Len(t, sessions, 1, "旧成员被回收后，新会话必须仍在索引里")
	assert.Equal(t, "laptop", sessions[0].DeviceType)

	_, err = svc.ResolveSession(ctx, fresh.RefreshToken)
	require.NoError(t, err)
}

// TestIssueSessionIsolatedPerUser 用户归属以入参为准，调用方塞的 UserID 不能生效
func TestIssueSessionIsolatedPerUser(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair, err := svc.IssueSession(ctx, "alice", "alice@example.com", authentication.DeviceSession{
		UserID:     "bob",
		DeviceType: "chrome",
	})
	require.NoError(t, err)

	session, err := svc.ResolveSession(ctx, pair.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, "alice", session.UserID)

	bobSessions, err := svc.ListUserSessions(ctx, "bob")
	require.NoError(t, err)
	assert.Empty(t, bobSessions)
}

// TestValidateAccessTokenStatelessByDefault 固定住默认策略的已知代价：
// 会话已经撤销，但已签发的访问令牌在自然过期前仍能通过校验。
// 写下来是为了让“退出登录后对端还能用几分钟”成为契约，而不是下游以为是缺陷。
func TestValidateAccessTokenStatelessByDefault(t *testing.T) {
	svc, _ := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	access, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.NoError(t, err)

	require.NoError(t, svc.RevokeUserSessions(ctx, "user-1"))

	again, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.NoError(t, err, "默认不做会话存活校验")
	assert.Equal(t, access.SessionID, again.SessionID)

	// 但刷新这条路已经封死，令牌到期后就没法再续
	_, err = svc.ResolveSession(ctx, pair.RefreshToken)
	assert.Error(t, err)
}

// TestValidateAccessTokenEnforcesSessionAlive 开启开关后，撤销即刻反映到鉴权上
func TestValidateAccessTokenEnforcesSessionAlive(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.EnforceSessionAlive = true })
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	access, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, "user-1", access.UserID)

	require.NoError(t, svc.RevokeDevice(ctx, "user-1", access.SessionID))
	_, err = svc.ValidateAccessToken(ctx, pair.AccessToken)
	assert.ErrorIs(t, err, authErr.ErrInvalidToken, "单个设备撤销后该设备的访问令牌应立即失效")

	second := issue(t, svc, "user-1", "safari")
	require.NoError(t, svc.RevokeUserSessions(ctx, "user-1"))
	_, err = svc.ValidateAccessToken(ctx, second.AccessToken)
	assert.ErrorIs(t, err, authErr.ErrInvalidToken, "全端下线后所有访问令牌应立即失效")
}

// TestValidateAccessTokenRotatedSessionStillAlive 令牌轮换沿用同一会话 ID，
// 强校验模式不能把“刚刷新过”的正常请求拦在门外。
func TestValidateAccessTokenRotatedSessionStillAlive(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.EnforceSessionAlive = true })
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	before, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.NoError(t, err)

	session, err := svc.ResolveSession(ctx, pair.RefreshToken)
	require.NoError(t, err)
	// 模拟一次轮换：旧刷新令牌被消费，同会话签出新令牌对
	require.NoError(t, svc.RevokeSession(ctx, pair.RefreshToken))
	rotated, err := svc.IssueSession(ctx, "user-1", "user-1@example.com", authentication.DeviceSession{
		SessionID:  session.SessionID,
		CreatedAt:  session.CreatedAt,
		DeviceType: "chrome",
	})
	require.NoError(t, err)

	after, err := svc.ValidateAccessToken(ctx, rotated.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, before.SessionID, after.SessionID)
	assert.NotEqual(t, pair.RefreshToken, rotated.RefreshToken, "刷新令牌必须轮换")
	// 同一会话、同一秒内签出的访问令牌内容相同，这是无状态 JWT 的既定行为，不作断言
}

// TestValidateAccessTokenRejectsSessionlessToken 历史令牌缺 sid 声明时，
// 强校验模式无法定位会话，只能按无效处理。
func TestValidateAccessTokenRejectsSessionlessToken(t *testing.T) {
	svc, _ := newTestService(t, func(c *Config) { c.EnforceSessionAlive = true })

	legacy, _, err := svc.codec.encode("user-1", "user-1@example.com", "")
	require.NoError(t, err)

	_, err = svc.ValidateAccessToken(context.Background(), legacy)
	assert.ErrorIs(t, err, authErr.ErrInvalidToken)

	// 关闭开关时仍旧放行，兼容升级期间的存量令牌
	off, _ := newTestService(t, func(c *Config) { c.EnforceSessionAlive = false })
	same, _, err := off.codec.encode("user-1", "user-1@example.com", "")
	require.NoError(t, err)
	_, err = off.ValidateAccessToken(context.Background(), same)
	require.NoError(t, err)
}

// TestValidateAccessTokenKeepsStorageFailureAsInternalError Redis 故障期间
// 必须回 5xx，而不是把“服务不可用”说成“你的令牌无效”。
func TestValidateAccessTokenKeepsStorageFailureAsInternalError(t *testing.T) {
	svc, mr := newTestService(t, func(c *Config) { c.EnforceSessionAlive = true })
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	mr.Close()

	_, err := svc.ValidateAccessToken(ctx, pair.AccessToken)
	require.Error(t, err)
	assert.Equal(t, http.StatusInternalServerError, statusCodeOf(t, err))
}
