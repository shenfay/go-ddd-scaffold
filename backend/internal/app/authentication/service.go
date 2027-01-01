package authentication

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/app/appevent"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/metrics"
)

// 安全策略兜底默认值：直接复用领域导出的单一来源，
// 不在应用层再写一份数字，否则两处会随演进漂移到不同的值
const (
	defaultMaxFailedAttempts = user.DefaultMaxFailedAttempts
	defaultLockoutDuration   = user.DefaultLockoutDuration
)

// LockoutPolicy 账户锁定策略，由装配层从 configs 注入，避免应用层硬编码安全阈值
type LockoutPolicy struct {
	// MaxFailedAttempts 触发锁定的连续失败次数
	MaxFailedAttempts int
	// LockoutDuration 锁定时长，到期后自动允许再次登录
	LockoutDuration time.Duration
}

// WithDefaults 补齐零值策略，保证直接构造 Service 时仍有安全默认值
func (p LockoutPolicy) WithDefaults() LockoutPolicy {
	if p.MaxFailedAttempts <= 0 {
		p.MaxFailedAttempts = defaultMaxFailedAttempts
	}
	if p.LockoutDuration <= 0 {
		p.LockoutDuration = defaultLockoutDuration
	}
	return p
}

// Service 认证应用服务：编排用户域与令牌域，不直接触碰 JWT 与 Redis 细节
type Service struct {
	userRepo     user.UserRepository
	tokenService TokenService
	eventBus     events.Bus
	metrics      *metrics.Metrics
	lockout      LockoutPolicy
}

// NewService 创建认证服务实例
func NewService(
	userRepo user.UserRepository,
	tokenService TokenService,
	eventBus events.Bus,
	m *metrics.Metrics,
	lockout LockoutPolicy,
) *Service {
	return &Service{
		userRepo:     userRepo,
		tokenService: tokenService,
		eventBus:     eventBus,
		metrics:      m,
		lockout:      lockout.WithDefaults(),
	}
}

// Register 创建用户账户并返回认证令牌
//
// 注册流程：
// 1. 验证邮箱唯一性
// 2. 创建用户实体（邮箱规范化、密码已加密）
// 3. 生成访问令牌和刷新令牌
// 4. 发布 UserRegistered 领域事件
//
// 参数：
//   - ctx: 请求上下文
//   - cmd: 注册命令（包含邮箱和密码）
//
// 返回：
//   - *ServiceAuthResponse: 用户数据和认证令牌
//   - error: 注册失败时返回错误（邮箱已存在、验证错误等）
func (s *Service) Register(ctx context.Context, cmd RegisterCommand) (*ServiceAuthResponse, error) {
	// 1. 先规范化邮箱，再查重；否则 “Foo@X.com” 能绕过大小写不同的唯一索引
	normalizedEmail, err := user.ValidateEmail(cmd.Email)
	if err != nil {
		return nil, err
	}

	// 2. 检查邮箱是否已存在
	// 查重的读取失败不能当成"未被占用"：那样只会把本应 409 的请求推去撞唯一索引变成 500
	exists, err := s.userRepo.ExistsByEmail(ctx, normalizedEmail)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, userErr.ErrEmailAlreadyExists
	}

	// 3. 创建用户实体
	u, err := user.NewUser(normalizedEmail, cmd.Password)
	if err != nil {
		return nil, err
	}

	if err := s.userRepo.Create(ctx, u); err != nil {
		return nil, err
	}

	// 记录用户注册指标
	if s.metrics != nil {
		s.metrics.IncUserRegistration()
	}

	// 4. 签发令牌并登记会话；注册留下的会话也要能被列出与撤销，
	//    否则该设备在“登录设备”里不可见，用户无法自助下线
	tokens, err := s.tokenService.IssueSession(ctx, u.ID, u.Email, DeviceSession{
		IP:         cmd.IP,
		UserAgent:  cmd.UserAgent,
		DeviceType: cmd.DeviceType,
	})
	if err != nil {
		return nil, err
	}

	// 5. 发布领域事件（同步投递给桥接器，失败仅降级为日志）
	appevent.TryPublish(ctx, s.eventBus, user.NewUserRegisteredEvent(u.ID, u.Email))

	s.notifyEvictedSessions(ctx, u, DeviceSession{
		IP:         cmd.IP,
		UserAgent:  cmd.UserAgent,
		DeviceType: cmd.DeviceType,
	}, tokens)

	return &ServiceAuthResponse{
		User:         u,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    tokens.ExpiresIn,
	}, nil
}

// Login 处理用户登录
//
// 安全要点：
//   - 邮箱不存在与密码错误对外返回同一错误，避免账号枚举
//   - 连续失败达到阈值后临时锁定，锁定期满自动恢复
//   - 失败与锁定均发布领域事件，进入审计/风控链路
func (s *Service) Login(ctx context.Context, cmd LoginCommand) (*ServiceAuthResponse, error) {
	// 0. 与注册同样规范化，保证大小写/空格差异不会让正常账号登不进去
	email, err := user.ValidateEmail(cmd.Email)
	if err != nil {
		// 登录入口不向客户端区分“格式错”与“账号不存在”
		if s.metrics != nil {
			s.metrics.IncAuthFailure("password", user.LoginFailedReasonInvalidEmail)
		}
		return nil, authErr.ErrInvalidCredentials
	}

	// 1. 查找用户；区分“不存在”与“查询失败”，后者不能伪装成凭证错误
	u, err := s.userRepo.FindByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, userErr.ErrNotFound) {
			logger.WithTrace(ctx).Errorw("login: query user failed", "error", err.Error())
			return nil, appErrors.NewAppError(
				appErrors.ErrCodeSystemInternal, "Internal server error", http.StatusInternalServerError)
		}
		if s.metrics != nil {
			s.metrics.IncAuthFailure("password", user.LoginFailedReasonUnknownEmail)
		}
		// 邮箱不存在也要留审计痕迹。对外仍返回统一的凭证错误（不泄露账号存在性），
		// 但对不存在账号的定向爆破是攻击面探测的第一手证据：只进 metric 的话，
		// 运维只能看到一串计数，事后无法回溯是哪个 IP 在枚举哪些邮箱。
		// UserID 刻意留空：这条记录描述的是一次未命中的尝试，不该伪造一个用户身份。
		appevent.TryPublish(ctx, s.eventBus,
			user.NewLoginFailedEvent("", email, cmd.IP, user.LoginFailedReasonUnknownEmail))

		return nil, authErr.ErrInvalidCredentials
	}

	// 2. 检查账户是否被锁定（管理员强制锁定或临时锁定未到期）
	if u.IsLocked() {
		if s.metrics != nil {
			s.metrics.IncAuthFailure("password", user.LoginFailedReasonAccountLocked)
		}
		appevent.TryPublish(ctx, s.eventBus,
			user.NewLoginFailedEvent(u.ID, u.Email, cmd.IP, user.LoginFailedReasonAccountLocked))
		return nil, authErr.ErrAccountLocked
	}

	// 3. 验证密码
	if !u.VerifyPassword(cmd.Password) {
		u.IncrementFailedAttempts(s.lockout.MaxFailedAttempts, s.lockout.LockoutDuration)
		// 进入本分支前已确认账户未被锁定，因此 IsLocked() 为真即本次触发锁定
		justLocked := u.IsLocked()

		// 失败计数必须落库，否则锁定与风控形同虚设；
		// 但落库失败不应改变对外的凭证错误语义，仅记错日志
		if err := s.userRepo.Update(ctx, u); err != nil {
			logger.WithTrace(ctx).Errorw("login: persist failed attempt failed",
				"user_id", u.ID,
				"error", err.Error(),
			)
		}

		// 记录认证失败指标
		if s.metrics != nil {
			if justLocked {
				s.metrics.IncAuthFailure("password", user.LoginFailedReasonAccountLocked)
			} else {
				s.metrics.IncAuthFailure("password", user.LoginFailedReasonInvalidCredentials)
			}
		}

		appevent.TryPublish(ctx, s.eventBus,
			user.NewLoginFailedEvent(u.ID, u.Email, cmd.IP, user.LoginFailedReasonInvalidCredentials))

		if justLocked {
			var lockedUntil time.Time
			if at := u.LockExpiresAt(); at != nil {
				lockedUntil = *at
			}
			appevent.TryPublish(ctx, s.eventBus,
				user.NewAccountLockedEvent(u.ID, u.Email, cmd.IP, u.FailedAttempts, lockedUntil))
		}

		if u.IsLocked() {
			return nil, authErr.ErrAccountLocked
		}

		return nil, authErr.ErrInvalidCredentials
	}

	// 4. 重置失败次数，更新最后登录时间
	u.ResetFailedAttempts()
	u.UpdateLastLogin()
	if err := s.userRepo.Update(ctx, u); err != nil {
		return nil, err
	}

	// 5. 签发令牌并登记设备会话：一次端口调用完成，
	//    不再存在“令牌已发但会话未登记”的中间态
	tokens, err := s.tokenService.IssueSession(ctx, u.ID, u.Email, DeviceSession{
		IP:         cmd.IP,
		UserAgent:  cmd.UserAgent,
		DeviceType: cmd.DeviceType,
	})
	if err != nil {
		return nil, err
	}

	// 记录认证成功指标
	if s.metrics != nil {
		s.metrics.IncAuthSuccess("password")
	}

	// 6. 发布领域事件（同步投递给桥接器，失败仅降级为日志）
	appevent.TryPublish(ctx, s.eventBus,
		user.NewUserLoggedInEvent(u.ID, u.Email, cmd.IP, cmd.UserAgent, cmd.DeviceType))

	s.notifyEvictedSessions(ctx, u, DeviceSession{
		IP:         cmd.IP,
		UserAgent:  cmd.UserAgent,
		DeviceType: cmd.DeviceType,
	}, tokens)

	return &ServiceAuthResponse{
		User:         u,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    tokens.ExpiresIn,
	}, nil
}

// Logout 退出当前设备：只撤销本次请求所属的会话。
//
// 多设备登录下，“在一台设备上下线”不应把其他设备一并踢掉；
// 需要全端下线请显式调用 LogoutAll。
func (s *Service) Logout(ctx context.Context, cmd LogoutCommand) error {
	// 会话标识缺失说明令牌不带 sid 声明，此时宁可显式失败，
	// 也不要退化成“撤销全部会话”这种远超调用者预期的动作
	if cmd.SessionID == "" {
		return authErr.ErrInvalidToken
	}

	if err := s.tokenService.RevokeDevice(ctx, cmd.UserID, cmd.SessionID); err != nil {
		return err
	}

	s.publishLoggedOut(ctx, cmd.UserID)

	return nil
}

// LogoutAll 撤销用户的全部会话（全端下线）
func (s *Service) LogoutAll(ctx context.Context, userID string) error {
	if err := s.tokenService.RevokeUserSessions(ctx, userID); err != nil {
		return err
	}

	s.publishLoggedOut(ctx, userID)

	return nil
}

// ListDevices 列出用户当前活跃的会话
func (s *Service) ListDevices(ctx context.Context, userID string) ([]DeviceSession, error) {
	return s.tokenService.ListUserSessions(ctx, userID)
}

// RevokeDevice 按会话 ID 撤销指定设备，归属校验由令牌服务完成
func (s *Service) RevokeDevice(ctx context.Context, userID, sessionID string) error {
	return s.tokenService.RevokeDevice(ctx, userID, sessionID)
}

// notifyEvictedSessions 把“因本次会话签发而被强制下线的旧设备”送进审计链路。
//
// 淘汰动作发生在 infra 的会话存储里，但“要不要告知用户”属于业务判定，
// 因此端口只回传被撤销的会话 ID，发布时机与载荷由应用层决定。
// 无淘汰时直接返回；投递失败不影响登录，令牌与主写都已生效。
func (s *Service) notifyEvictedSessions(
	ctx context.Context,
	u *user.User,
	device DeviceSession,
	tokens *TokenPair,
) {
	if tokens == nil || len(tokens.RevokedSessions) == 0 {
		return
	}

	evt := user.NewDeviceSessionsEvictedEvent(
		u.ID, u.Email, device.IP, device.UserAgent, device.DeviceType, tokens.RevokedSessions)
	if evt == nil {
		return
	}

	appevent.TryPublish(ctx, s.eventBus, evt)
}

// publishLoggedOut 记录登出审计事件
//
// 查不到用户时不阻断登出，令牌已失效才是本次操作的核心结果
func (s *Service) publishLoggedOut(ctx context.Context, userID string) {
	u, err := s.userRepo.FindByID(ctx, userID)
	if err != nil {
		if !errors.Is(err, userErr.ErrNotFound) {
			logger.WithTrace(ctx).Warnw("logout: query user failed",
				"user_id", userID,
				"error", err.Error(),
			)
		}
		return
	}

	appevent.TryPublish(ctx, s.eventBus, user.NewUserLoggedOutEvent(u.ID, u.Email))
}

// RefreshToken 轮换令牌对：刷新令牌一次性使用，旧令牌立即失效
func (s *Service) RefreshToken(ctx context.Context, cmd RefreshTokenCommand) (*ServiceAuthResponse, error) {
	// 1. 取回刷新令牌对应的会话；不存在或已过期由端口返回认证域错误
	session, err := s.tokenService.ResolveSession(ctx, cmd.RefreshToken)
	if err != nil {
		return nil, err
	}

	// 2. 查找用户
	u, err := s.userRepo.FindByID(ctx, session.UserID)
	if err != nil {
		return nil, err
	}

	// 3. 锁定中的账户（含管理员强制锁定）不得续期，否则锁定形同虚设
	if u.IsLocked() {
		return nil, authErr.ErrAccountLocked
	}

	// 4. 撤销旧刷新令牌，保证同一令牌不能被复用
	if err := s.tokenService.RevokeSession(ctx, cmd.RefreshToken); err != nil {
		return nil, err
	}

	// 5. 签发新令牌对：沿旧会话的 CreatedAt 与 SessionID。
	//    龄期反映“何时登录”，若被刷新重置，最旧会话永远淘汰不掉；
	//    沿用 SessionID 才是“就地轮换”，否则同一个登录设备每刷新一次就换一个会话，
	//    旧访问令牌里的 sid 会随旧会话一起消失（开启会话存活强校验后，
	//    刷新期间在飞的正常请求会被当成无效令牌直接踢回登录页），
	//    设备列表也会堆出同一设备的重复条目
	tokens, err := s.tokenService.IssueSession(ctx, u.ID, u.Email, DeviceSession{
		SessionID:  session.SessionID,
		IP:         session.IP,
		UserAgent:  session.UserAgent,
		DeviceType: session.DeviceType,
		CreatedAt:  session.CreatedAt,
	})
	if err != nil {
		return nil, err
	}

	// 6. 更新最后登录时间
	u.UpdateLastLogin()
	if err := s.userRepo.Update(ctx, u); err != nil {
		return nil, err
	}

	// 7. 发布领域事件（不含令牌明文）
	appevent.TryPublish(ctx, s.eventBus,
		user.NewTokenRefreshedEvent(u.ID, session.IP, session.DeviceType))

	s.notifyEvictedSessions(ctx, u, DeviceSession{
		IP:         session.IP,
		UserAgent:  session.UserAgent,
		DeviceType: session.DeviceType,
	}, tokens)

	return &ServiceAuthResponse{
		User:         u,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    tokens.ExpiresIn,
	}, nil
}

// GetUserByID 根据 ID 获取用户
func (s *Service) GetUserByID(ctx context.Context, userID string) (*user.User, error) {
	return s.userRepo.FindByID(ctx, userID)
}
