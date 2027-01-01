package constants

// 系统常量
const (
	// 项目名称
	ProjectName = "Go DDD Scaffold"

	// API 版本
	APIVersion = "v1"
	APIPrefix  = "/api/" + APIVersion

	// 默认分页参数
	DefaultPageSize   = 20
	MaxPageSize       = 100
	DefaultPageNumber = 1

	// 时间格式
	TimeLayoutRFC3339 = "2006-01-02T15:04:05Z07:00"
	TimeLayoutDate    = "2006-01-02"
	TimeLayoutTime    = "15:04:05"
)

// Redis Key 前缀
const (
	RedisKeyPrefix            = "go_ddd_scaffold:"
	RedisKeyRefreshToken      = RedisKeyPrefix + "refresh_token:"
	RedisKeyUserSession       = RedisKeyPrefix + "user_session:"
	RedisKeyLoginAttempts     = RedisKeyPrefix + "login_attempts:"
	RedisKeyEmailVerification = RedisKeyPrefix + "email_verification:"
	RedisKeyPasswordReset     = RedisKeyPrefix + "password_reset:"
)

// AsynqNamespace Asynq 队列名的部署前缀默认值，可由 asynq.namespace 覆盖。
//
// asynq 的 Redis 键形如 asynq:{<队列名>}:pending（internal/base.QueueKeyPrefix），
// v0.26 尚未提供 RedisClientOpt.Namespace，队列名因此是唯一能改的隔离位。缺了它，
// 同一 Redis 上另一套部署的 worker 会按自己的库配置消费掉本部署的任务，表现是
// “事件入队成功却从没落进本库的审计表”，而生产端与消费端日志都一切正常。
//
// 值与 RedisKeyPrefix 同源（去掉尾冒号），改名只改一处即可——这条约束由单测守着。
const AsynqNamespace = "go_ddd_scaffold"

// EventName 领域事件名称类型
type EventName string

// QueueName 消息队列名称类型
type QueueName string

// AsynqTaskType Asynq 任务类型
type AsynqTaskType string

// 领域事件名称常量
const (
	EventUserRegistered     EventName = "user.registered"
	EventUserLoggedIn       EventName = "user.logged_in"
	EventUserLoginFailed    EventName = "user.login_failed"
	EventUserAccountLocked  EventName = "user.account_locked"
	EventUserLoggedOut      EventName = "user.logged_out"
	EventUserTokenRefreshed EventName = "user.token_refreshed"
	// EventUserDeviceSessionsEvicted 并发会话超限、旧设备被强制下线
	EventUserDeviceSessionsEvicted EventName = "user.device_sessions_evicted"
	EventUserProfileUpdated        EventName = "user.profile_updated"
	// EventUserRoleChanged 授权角色变更，横向移动链路上的关键一步
	EventUserRoleChanged EventName = "user.role_changed"
)

// Asynq 任务类型
const (
	AsynqTaskSendVerificationEmail  = "auth:send_verification_email"
	AsynqTaskSendPasswordResetEmail = "auth:send_password_reset_email"
	AsynqTaskSendWelcomeEmail       = "auth:send_welcome_email"
	AsynqTaskLogUserRegistration    = "auth:log_user_registration"
	AsynqTaskLogLoginAttempt        = "auth:log_login_attempt"
	AsynqTaskCleanupExpiredTokens   = "auth:cleanup_expired_tokens"
	// AsynqTaskRetentionCleanup 活动日志保留期清理（由 worker 内嵌的
	// asynq Scheduler 按 retention.cron 周期投递，无载荷）
	AsynqTaskRetentionCleanup = "system:retention_cleanup"
)

// 队列名称
const (
	QueueCritical QueueName = "critical"
	QueueDefault  QueueName = "default"
	QueueLow      QueueName = "low"
)

// AllQueues 本模板声明使用的全部门队名。
//
// asynq.Server 只轮询 Config.Queues 里列出的队列，配置漏掉一个不会报错，
// 投进该队列的任务只是永远不被消费。配置校验以本表为准检查覆盖度，
// 新增队列名时同步加进来即可。
var AllQueues = []QueueName{QueueCritical, QueueDefault, QueueLow}
