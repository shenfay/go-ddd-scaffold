package auth

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// Service 令牌与设备会话服务：authentication.TokenService 端口的实现。
//
// 它只做三件事——签发/校验令牌、维护刷新令牌映射、维护设备会话索引；
// 不判定"账户是否锁定""要不要发领域事件"，那些属于应用层业务规则。
type Service struct {
	codec    *tokenCodec
	sessions sessionStore
	// enforceSessionAlive 访问令牌是否需额外确认会话存活
	enforceSessionAlive bool
}

// 编译期端口一致性检查：签名漂移在装配之前就会暴露
var _ authentication.TokenService = (*Service)(nil)

// NewService 构造会话服务。
//
// Redis 客户端的生命周期由装配层管理；配置非法直接报错，
// 不允许带着空密钥或"刷新令牌短于访问令牌"这类畸形策略启动。
func NewService(client *redis.Client, cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &Service{
		codec:               newTokenCodec(cfg),
		sessions:            newSessionStore(client, cfg),
		enforceSessionAlive: cfg.EnforceSessionAlive,
	}, nil
}

// IssueSession 签发令牌对并登记设备会话。
func (s *Service) IssueSession(
	ctx context.Context,
	userID, email string,
	device authentication.DeviceSession,
) (*authentication.TokenPair, error) {
	if userID == "" {
		return nil, appErrors.NewInternalError(errEmptyUserID)
	}

	// 会话主键缺省时由服务端生成；刷新令牌轮换会带来旧 SessionID，
	// 此处延用它才是“同一会话换凭证”，另起一个 ID 会让在飞的访问令牌失去归属会话；
	// 同时沿用旧 CreatedAt，登录时间才不会被刷新重置
	if device.SessionID == "" {
		device.SessionID = utils.GenerateID()
	}
	if device.CreatedAt.IsZero() {
		device.CreatedAt = utils.Now()
	}
	// 归属以入参 userID 为准，避免调用方传入的会话体把令牌绑到别的用户
	device.UserID = userID

	refreshToken, err := newRefreshToken()
	if err != nil {
		return nil, appErrors.NewInternalError(err)
	}

	// 会话所需的四把键在一个事务里落库，不存在"令牌已发但会话不可撤销"的半截状态
	if err := s.sessions.save(ctx, device, refreshToken); err != nil {
		return nil, appErrors.NewInternalError(err)
	}

	accessToken, expiresAt, err := s.codec.encode(userID, email, device.SessionID)
	if err != nil {
		return nil, err
	}

	// 超限时按策略淘汰最旧会话；裁剪失败只留痕，不因旁路治理阻断正常登录
	var revoked []string
	if revoked, err = s.sessions.enforceLimit(ctx, userID); err != nil {
		logger.WithTrace(ctx).Warnw("issue session: enforce device limit failed",
			"user_id", userID, "error", err.Error())
		revoked = nil
	} else if len(revoked) > 0 {
		logger.WithTrace(ctx).Infow("issue session: revoked oldest sessions",
			"user_id", userID, "revoked", len(revoked))
	}

	return &authentication.TokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    time.Until(expiresAt),
		// 被挤占的会话回传应用层，由它决定是否进审计/通知链路
		RevokedSessions: revoked,
	}, nil
}

// ValidateAccessToken 校验访问令牌并回传身份声明。
//
// 默认只做无状态签名校验；开启 EnforceSessionAlive 后追加一次会话存活检查，
// 把“会话已不存在”（退出、全端下线、被超限淘汰）的残留令牌当场拦住。
func (s *Service) ValidateAccessToken(ctx context.Context, token string) (*authentication.AccessToken, error) {
	access, err := s.codec.decode(token)
	if err != nil {
		return nil, err
	}
	if !s.enforceSessionAlive {
		return access, nil
	}

	// 没有 sid 声明的存量令牌无法定位会话，宁可拒绝，也不要放行一个永远撤销不掉的会话
	if access.SessionID == "" {
		return nil, authErr.ErrInvalidToken
	}

	session, err := s.sessions.get(ctx, access.SessionID)
	if err != nil {
		// 存储故障不能伪装成“令牌无效”，否则一次 Redis 抖动会把已登录用户集体踢回登录页
		return nil, appErrors.NewInternalError(err)
	}
	if session == nil || session.UserID != access.UserID {
		return nil, authErr.ErrInvalidToken
	}
	return access, nil
}

// ResolveSession 用刷新令牌取回会话。
//
// 会话不存在/已失效统一按"令牌过期"对外，避免用刷新令牌探测他人会话是否曾经存在。
func (s *Service) ResolveSession(ctx context.Context, refreshToken string) (*authentication.DeviceSession, error) {
	if refreshToken == "" {
		return nil, authErr.ErrInvalidToken
	}

	session, err := s.sessions.resolve(ctx, refreshToken)
	if err != nil {
		return nil, appErrors.NewInternalError(err)
	}
	if session == nil {
		return nil, authErr.ErrTokenExpired
	}
	return session, nil
}

// RevokeSession 消耗刷新令牌并撤销对应会话。
//
// 刷新令牌是一次性凭证，“取走凭证”必须原子：并发重放时只有一个请求能成功，
// 其余按已失效返回认证错误。若像以前那样把“找不到”吐成幂等成功，
// 两个并发刷新都能接着签出一个新会话，等于同一凭证被花两次，
// 也会让“已被设备面板撤销”的令牌在飞中的请求里继续续命。
func (s *Service) RevokeSession(ctx context.Context, refreshToken string) error {
	if refreshToken == "" {
		return authErr.ErrInvalidToken
	}

	claimed, err := s.sessions.revokeByToken(ctx, refreshToken)
	if err != nil {
		return appErrors.NewInternalError(err)
	}
	if !claimed {
		return authErr.ErrTokenExpired
	}
	return nil
}

// RevokeDevice 按会话 ID 撤销指定设备，归属校验在存储层完成
func (s *Service) RevokeDevice(ctx context.Context, userID, sessionID string) error {
	found, err := s.sessions.revoke(ctx, userID, sessionID)
	if err != nil {
		return appErrors.NewInternalError(err)
	}
	if !found {
		return errSessionNotFound()
	}
	return nil
}

// RevokeUserSessions 撤销用户全部会话（全端下线）
func (s *Service) RevokeUserSessions(ctx context.Context, userID string) error {
	if userID == "" {
		return appErrors.NewInternalError(errEmptyUserID)
	}
	return s.sessions.dropAll(ctx, userID)
}

// ListUserSessions 列出用户当前有效会话，按建立时间倒序
func (s *Service) ListUserSessions(ctx context.Context, userID string) ([]authentication.DeviceSession, error) {
	if userID == "" {
		return nil, appErrors.NewInternalError(errEmptyUserID)
	}
	return s.sessions.list(ctx, userID)
}

// errEmptyUserID 装配或调用方漏传用户标识，属于编程错误而非用户输入错误
var errEmptyUserID = errors.New("auth: empty user id")

// errSessionNotFound 设备会话不存在或不属于当前用户
func errSessionNotFound() error {
	return appErrors.NewAppError(
		appErrors.ErrCodeSystemNotFound, "Device session not found", http.StatusNotFound)
}
