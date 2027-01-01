package authentication

import (
	"context"
	"time"
)

// AuthMetrics 认证链路的指标上报端口，由 pkg/metrics 的具体实现满足。
//
// 应用层只声明自己真正调用的几个方法，而不是 import 具体的 *metrics.Metrics：
// 一是守住分层红线（app 不耦合 Prometheus 客户端类型），二是让“锁定/会话丢失
// 是否真的上报”这类埋点行为可以用替身在单测里钉死——直接依赖具体实现时，
// 计数器进了全局 registry，测试断言不到调用本身。
// 方法集以 service.go 的实际调用为准，新增指标先加方法再改调用点。
type AuthMetrics interface {
	// IncUserRegistration 记录一次用户注册
	IncUserRegistration()
	// IncAuthSuccess 记录一次认证成功，authType 为凭证类型（如 password）
	IncAuthSuccess(authType string)
	// IncAuthFailure 记录一次认证失败，reason 为可枚举的失败因由
	IncAuthFailure(authType, reason string)
	// IncAuthSessionLost 记录一次“旧凭证已消费、新令牌签发失败”导致的登出，
	// op 取失败所在链路名（如 refresh）
	IncAuthSessionLost(op string)
}

// noopAuthMetrics 显式关闭指标的空实现。
//
// 传 nil 时由 NewService 回落到它，而不是让调用点各自判空：靠 nil 协议会把
// “未启用指标”这个意图散落成六处 if，漏一处就在某个入口 panic；一个空实现
// 把“关闭”收敛成一处，调用方无条件方法调用即可。
type noopAuthMetrics struct{}

func (noopAuthMetrics) IncUserRegistration()          {}
func (noopAuthMetrics) IncAuthSuccess(string)         {}
func (noopAuthMetrics) IncAuthFailure(string, string) {}
func (noopAuthMetrics) IncAuthSessionLost(string)     {}

// DeviceSession 一次登录所建立的设备会话。
//
// SessionID 是会话的对外标识，可安全出现在设备列表与管理接口里；
// 刷新令牌本身不进入该结构，两者在 infra 层刻意分成不同的值，
// 以免访问令牌被窃时连带泄露长期凭证。令牌明文也绝不写日志与领域事件。
type DeviceSession struct {
	SessionID  string    `json:"session_id"`
	UserID     string    `json:"user_id"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	DeviceType string    `json:"device_type"`
	CreatedAt  time.Time `json:"created_at"`
}

// AccessToken 访问令牌校验后得到的身份声明。
//
// 端口只回传业务需要的字段，不把 JWT 结构（RegisteredClaims、签名算法）泄漏到应用层，
// 这样将来换 PASETO/Opaque Token 时应用代码无需改动。
type AccessToken struct {
	UserID    string
	Email     string
	SessionID string
	ExpiresAt time.Time
}

// TokenPair 访问令牌与刷新令牌对
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration
	// RevokedSessions 本次签发因超出并发会话上限而被强制下线的会话 ID。
	//
	// 它随令牌一起回传应用层，是为了让“挤占”能进入审计与通知链路：
	// 存储层自己只留日志，用户与安全侧就永远看不到“突然掉线”的原因。
	// 只含会话 ID（非凭证），刷新令牌不在此列。
	RevokedSessions []string
}

// TokenService 令牌与设备会话的编排端口，由 infra/auth 实现。
//
// 端口按"应用层需要完成什么业务动作"切分，而不是按"Redis 有哪些命令"切分：
// 应用层负责判定（账户是否锁定、事件如何发布），infra 负责令牌的签发/校验与会话登记。
type TokenService interface {
	// IssueSession 为一次登录签发令牌对并登记设备会话。
	//
	// device.SessionID 为空时由实现生成（新登录）；非空时表示“就地轮换”，
	// 实现必须沿用该 ID 而不是另起一个会话，否则同一个设备的在飞访问令牌
	// 会因 sid 指向已被撤销的旧会话而当场失效。
	// device.CreatedAt 为零值时取当前时间，
	// 令牌轮换时调用方应显式继承旧会话的 CreatedAt，否则“登录时间”会被刷新重置。
	// 超出并发上限时按配置淘汰最旧会话，被淘汰的会话 ID 经 TokenPair.RevokedSessions 回传。
	IssueSession(ctx context.Context, userID, email string, device DeviceSession) (*TokenPair, error)

	// ValidateAccessToken 校验访问令牌并回传身份声明。
	//
	// 调用方不得依赖“撤销立即生效”：默认实现只做无状态签名校验，
	// 已撤销会话的访问令牌在其自然过期前仍可通过。
	// 需要即刻失效时把配置里的会话存活校验开关打开（实现侧换为“签名+会话存在”双校），
	// 届时 Redis 故障应返回 5xx 语义错误，不得伪装成令牌无效。
	ValidateAccessToken(ctx context.Context, token string) (*AccessToken, error)

	// ResolveSession 用刷新令牌取回对应会话；会话不存在或已过期返回认证域错误
	ResolveSession(ctx context.Context, refreshToken string) (*DeviceSession, error)

	// RevokeSession 消耗刷新令牌并撤销对应会话。
	//
	// 刷新令牌按一次性凭证实现：凭证已被消费、已被撤销或已过期均返回令牌失效错误，
	// 不得返回成功，否则同一令牌能被并发请求各自换出一个新会话。
	RevokeSession(ctx context.Context, refreshToken string) error

	// RevokeDevice 按会话 ID 撤销指定设备（设备管理面板的“踢下线”）。
	//
	// userID 非空时实现必须校验会话归属，不归属或不存在均返回 404 语义错误，
	// 既不泄露他人会话是否存在，也不允许越权撤销。
	RevokeDevice(ctx context.Context, userID, sessionID string) error

	// RevokeUserSessions 撤销某用户的全部会话
	RevokeUserSessions(ctx context.Context, userID string) error

	// ListUserSessions 列出某用户当前有效的会话，按建立时间倒序
	ListUserSessions(ctx context.Context, userID string) ([]DeviceSession, error)
}
