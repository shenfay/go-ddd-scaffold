// Package config 提供应用配置的统一加载与校验能力。
//
// 配置来源优先级（后者覆盖前者）：
//  1. 代码内置默认值（setDefaults）
//  2. 配置文件 configs/{APP_ENV}.yaml
//  3. .env 文件（存在时加载，不覆盖已有环境变量）
//  4. 环境变量（统一 APP_ 前缀，层级用下划线分隔）
//
// 下游项目接入时只需关注本文件与 configs/.env.example，无需改动业务代码。
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/joho/godotenv"
	"github.com/robfig/cron/v3"
	"github.com/spf13/viper"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// EnvPrefix 环境变量统一前缀，避免与宿主环境其他变量冲突
const EnvPrefix = "APP"

// DefaultEnv 未指定 APP_ENV 时使用的配置环境
const DefaultEnv = "development"

// 已知的不安全占位密钥，命中即拒绝启动
var placeholderSecrets = []string{
	"your-jwt-secret-key",
	"change-me",
	"dev-secret-key",
	"please-change",
	"replace-in-prod",
}

// MinSecretLength JWT 密钥最小长度（字节）
const MinSecretLength = 32

// Config 应用程序配置
type Config struct {
	// Env 当前加载的配置环境名（development/test/production）
	Env       string          `mapstructure:"-"`
	Server    ServerConfig    `mapstructure:"server"`
	Database  DatabaseConfig  `mapstructure:"database"`
	Redis     RedisConfig     `mapstructure:"redis"`
	JWT       JWTConfig       `mapstructure:"jwt"`
	Asynq     AsynqConfig     `mapstructure:"asynq"`
	Logger    LoggerConfig    `mapstructure:"logger"`
	CORS      CORSConfig      `mapstructure:"cors"`
	RateLimit RateLimitConfig `mapstructure:"rate_limit"`
	Auth      AuthConfig      `mapstructure:"auth"`
	Email     EmailConfig     `mapstructure:"email"`
	Retention RetentionConfig `mapstructure:"retention"`
}

// ServerConfig HTTP 服务器配置
type ServerConfig struct {
	Port            int           `mapstructure:"port"`
	Mode            string        `mapstructure:"mode"` // debug, release, test
	ReadTimeout     time.Duration `mapstructure:"read_timeout"`
	WriteTimeout    time.Duration `mapstructure:"write_timeout"`
	IdleTimeout     time.Duration `mapstructure:"idle_timeout"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`
	// TrustedProxies 可信反向代理的 CIDR 或 IP；留空表示不信任任何 X-Forwarded-For，
	// 避免客户端伪造该头绕过按 IP 的限流与审计
	TrustedProxies []string `mapstructure:"trusted_proxies"`
	// MaxBodySize 单个请求体上限（字节），用于防御大包耗尽内存
	MaxBodySize int64 `mapstructure:"max_body_size"`
	// MetricsPort Prometheus 抓取的内部端口。指标体暴露队列深度、连接池水位等
	// 运维信息，与业务 API 同端口发布等于让任何能访问业务端口的人拉走全量指标；
	// 编排层不发布该端口即完成网络隔离（compose 用 expose 不用 ports）
	MetricsPort int `mapstructure:"metrics_port"`
}

// DatabaseConfig 数据库连接配置
type DatabaseConfig struct {
	Host            string        `mapstructure:"host"`
	Port            int           `mapstructure:"port"`
	Name            string        `mapstructure:"name"`
	User            string        `mapstructure:"user"`
	Password        string        `mapstructure:"password"`
	SSLMode         string        `mapstructure:"ssl_mode"`
	MaxOpenConns    int           `mapstructure:"max_open_conns"`
	MaxIdleConns    int           `mapstructure:"max_idle_conns"`
	ConnMaxLifetime time.Duration `mapstructure:"conn_max_lifetime"`
}

// DSN 返回数据库连接字符串
func (c *DatabaseConfig) DSN() string {
	return fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		c.Host, c.Port, c.User, c.Password, c.Name, c.SSLMode,
	)
}

// RedisConfig Redis 连接配置
type RedisConfig struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	DB       int    `mapstructure:"db"`
	PoolSize int    `mapstructure:"pool_size"`
}

// JWTConfig JWT 令牌配置
type JWTConfig struct {
	Secret        string        `mapstructure:"secret"`
	AccessExpire  time.Duration `mapstructure:"access_expire"`
	RefreshExpire time.Duration `mapstructure:"refresh_expire"`
	Issuer        string        `mapstructure:"issuer"`
}

// AsynqConfig Asynq 异步任务配置
// 队列权重（critical/default/low）仅在配置文件中维护，不通过环境变量下发
type AsynqConfig struct {
	Addr string `mapstructure:"addr"`
	// Namespace 队列名的部署前缀，物理队列名为 <namespace>:<逻辑名>。
	// 同一 Redis 上的多套部署（分支、环境、临时实例）靠它互不抢任务，
	// 生产端与消费端必须取同一值，否则表现是任务永远不被消费。
	Namespace   string         `mapstructure:"namespace"`
	Concurrency int            `mapstructure:"concurrency"`
	Queues      map[string]int `mapstructure:"queues"`
}

// LoggerConfig 日志配置
type LoggerConfig struct {
	Level      string `mapstructure:"level"`
	Format     string `mapstructure:"format"` // json, console
	OutputPath string `mapstructure:"output_path"`
}

// ToLoggerConfig 转成 pkg/logger 的初始化参数，三个字段必须全部下发。
//
// 转换放在 config 侧而不是 logger 侧，是为了让 pkg/logger 不反向依赖 internal；
// api 与 worker 共用它，避免出现两处各自拼一半的初始化参数。
func (c LoggerConfig) ToLoggerConfig() logger.Config {
	return logger.Config{
		Level:      c.Level,
		Format:     c.Format,
		OutputPath: c.OutputPath,
	}
}

// CORSConfig 跨域配置
type CORSConfig struct {
	AllowedOrigins   []string `mapstructure:"allowed_origins"`
	AllowedMethods   []string `mapstructure:"allowed_methods"`
	AllowedHeaders   []string `mapstructure:"allowed_headers"`
	AllowCredentials bool     `mapstructure:"allow_credentials"`
	MaxAge           int      `mapstructure:"max_age"`
}

// RateLimitConfig 速率限制配置
type RateLimitConfig struct {
	Enabled  bool                `mapstructure:"enabled"`
	General  RateLimitBucket     `mapstructure:"general"`
	Login    RateLimitBucket     `mapstructure:"login"`
	Register RateLimitBucket     `mapstructure:"register"`
	Cleanup  RateLimitCleanupCfg `mapstructure:"cleanup"`
}

// RateLimitBucket 单一路径的限制档位
type RateLimitBucket struct {
	Rate  int `mapstructure:"rate"`  // 每分钟允许请求数
	Burst int `mapstructure:"burst"` // 突发容量
}

// RateLimitCleanupCfg 限流器后台清理策略
type RateLimitCleanupCfg struct {
	Interval   time.Duration `mapstructure:"interval"`
	IdleExpiry time.Duration `mapstructure:"idle_expiry"`
}

// AuthConfig 认证策略配置
type AuthConfig struct {
	MaxDevicesPerUser       int           `mapstructure:"max_devices_per_user"`
	AutoRevokeOldest        bool          `mapstructure:"auto_revoke_oldest"`
	EnforceSessionAlive     bool          `mapstructure:"enforce_session_alive"`
	EmailVerificationExpire time.Duration `mapstructure:"email_verification_expire"`
	PasswordResetExpire     time.Duration `mapstructure:"password_reset_expire"`
	MaxFailedAttempts       int           `mapstructure:"max_failed_attempts"`
	LockoutDuration         time.Duration `mapstructure:"lockout_duration"`
}

// EmailConfig 邮件发送配置
type EmailConfig struct {
	Provider                 string     `mapstructure:"provider"` // log | smtp
	From                     string     `mapstructure:"from"`
	FromName                 string     `mapstructure:"from_name"`
	VerificationURLTemplate  string     `mapstructure:"verification_url_template"`
	PasswordResetURLTemplate string     `mapstructure:"password_reset_url_template"`
	Smtp                     SMTPConfig `mapstructure:"smtp"`
}

// SMTPConfig SMTP 服务配置
type SMTPConfig struct {
	Host     string        `mapstructure:"host"`
	Port     int           `mapstructure:"port"`
	Username string        `mapstructure:"username"`
	Password string        `mapstructure:"password"`
	UseTLS   bool          `mapstructure:"use_tls"`
	Timeout  time.Duration `mapstructure:"timeout"`
}

// RetentionConfig 活动日志保留期清理（worker 周期任务）。
//
// 只覆盖 activity_logs：审计端口的契约就是“不可删”（见 domain/audit.Repository），
// 保留期入口开在配置里等于自己拆自己的审计链。默认全部关闭（activity_days=0），
// 删存量数据属于显式决定，不预设为“模板自带就应该丢历史”。
type RetentionConfig struct {
	// ActivityDays 超过该天数的事务记录由周期任务删除；0 表示不清理
	ActivityDays int `mapstructure:"activity_days"`
	// BatchSize 单批删除行数上限：大表一次性 DELETE 会长时间持锁并膨胀 WAL，
	// 分批循环把锁拆成短脉冲
	BatchSize int `mapstructure:"batch_size"`
	// Cron 周期任务的 asynq Scheduler 表达式（标准 5 字段），默认每天凌晨 3 点
	Cron string `mapstructure:"cron"`
}

// envBindings 需要支持环境变量覆盖的全部配置键。
// 显式列举而非依赖 AutomaticEnv，是因为 viper.Unmarshal 不会读取未绑定的环境变量。
var envBindings = []string{
	"server.port", "server.mode", "server.read_timeout", "server.write_timeout",
	"server.idle_timeout", "server.shutdown_timeout",
	"server.trusted_proxies", "server.max_body_size", "server.metrics_port",
	"retention.activity_days", "retention.batch_size", "retention.cron",
	"database.host", "database.port", "database.name", "database.user",
	"database.password", "database.ssl_mode", "database.max_open_conns",
	"database.max_idle_conns", "database.conn_max_lifetime",
	"redis.addr", "redis.password", "redis.db", "redis.pool_size",
	"jwt.secret", "jwt.access_expire", "jwt.refresh_expire", "jwt.issuer",
	"asynq.addr", "asynq.namespace", "asynq.concurrency",
	"logger.level", "logger.format", "logger.output_path",
	"cors.allowed_origins", "cors.allowed_methods", "cors.allowed_headers",
	"cors.allow_credentials", "cors.max_age",
	"rate_limit.enabled",
	"rate_limit.general.rate", "rate_limit.general.burst",
	"rate_limit.login.rate", "rate_limit.login.burst",
	"rate_limit.register.rate", "rate_limit.register.burst",
	"rate_limit.cleanup.interval", "rate_limit.cleanup.idle_expiry",
	"auth.max_devices_per_user", "auth.auto_revoke_oldest",
	"auth.enforce_session_alive",
	"auth.email_verification_expire", "auth.password_reset_expire",
	"auth.max_failed_attempts", "auth.lockout_duration",
	"email.provider", "email.from", "email.from_name",
	"email.verification_url_template", "email.password_reset_url_template",
	"email.smtp.host", "email.smtp.port", "email.smtp.username",
	"email.smtp.password", "email.smtp.use_tls", "email.smtp.timeout",
}

// Load 按 APP_ENV 加载配置，未设置时回退到 DefaultEnv。
func Load() (*Config, error) {
	return LoadWithEnv(os.Getenv("APP_ENV"))
}

// LoadWithEnv 加载指定环境的配置；env 为空时使用 DefaultEnv。
//
// 开头一次 viper.Reset() 不是防手滑，而是让函数可重入：viper 是全局单例，
// 不清理就会把上一次 Load 的配置残留进来（先读 development.yaml 再读不存在的
// 环境时会拿到前一份的值），测试与“同进程多次加载”都会得到骗人的结果。
func LoadWithEnv(env string) (*Config, error) {
	if env == "" {
		env = DefaultEnv
	}
	viper.Reset()

	// .env 存在则加载，不存在视为部署环境已注入变量
	if err := godotenv.Load("configs/.env", ".env"); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to load env file: %w", err)
	}

	// 忽略大小写并剥离前缀，使 APP_JWT_SECRET 映射到 jwt.secret
	viper.SetEnvPrefix(EnvPrefix)
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	viper.AutomaticEnv()

	setDefaults()

	viper.SetConfigFile(fmt.Sprintf("configs/%s.yaml", env))
	if err := viper.ReadInConfig(); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to read config file %s: %w", env, err)
		}
		// 配置文件缺失时仅用默认值与环境变量，便于容器化部署精简镜像
	}

	for _, key := range envBindings {
		if err := viper.BindEnv(key); err != nil {
			return nil, fmt.Errorf("failed to bind env for %s: %w", key, err)
		}
	}

	var cfg Config
	// WeaklyTypedInput 允许环境变量以字符串形式提供 int/bool/duration；
	// StringToSliceHookFunc 支持 cors.allowed_origins=http://a,http://b
	if err := viper.Unmarshal(&cfg, unmarshalOptions()); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := cfg.Validate(env); err != nil {
		return nil, err
	}
	cfg.Env = env

	return &cfg, nil
}

// unmarshalOptions 反序列化选项：允许字符串弱类型转换与逗号分隔切片
func unmarshalOptions() func(dc *mapstructure.DecoderConfig) {
	return func(dc *mapstructure.DecoderConfig) {
		dc.DecodeHook = mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		)
		// 环境变量只能以字符串抵达，需要弱类型转换出 int/bool
		dc.WeaklyTypedInput = true
	}
}

// Validate 校验配置合法性，把运行期才暴露的问题提前到启动阶段
func (c *Config) Validate(env string) error {
	var problems []string
	fail := func(format string, args ...interface{}) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	// Server
	switch c.Server.Mode {
	case "debug", "release", "test":
	default:
		fail("server.mode 必须是 debug/release/test，当前为 %q", c.Server.Mode)
	}
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		fail("server.port 必须在 1-65535 之间，当前为 %d", c.Server.Port)
	}
	if c.Server.MaxBodySize <= 0 {
		fail("server.max_body_size 必须大于 0（单位：字节）")
	}
	for _, proxy := range c.Server.TrustedProxies {
		if strings.TrimSpace(proxy) == "*" {
			fail("server.trusted_proxies 不能配置为 \"*\"，这会让客户端可伪造 X-Forwarded-For 绕过限流")
		}
	}
	if c.Server.MetricsPort <= 0 || c.Server.MetricsPort > 65535 {
		fail("server.metrics_port 必须在 1-65535 之间，当前为 %d", c.Server.MetricsPort)
	}
	if c.Server.MetricsPort == c.Server.Port {
		// 同端口两个 listener 必有一边 ListenAndServe 失败；提前到启动期报错，
		// 而不是等 goroutine 里静默竞态后从日志里找“address already in use”
		fail("server.metrics_port 不能与 server.port 相同（%d），指标端点必须走独立内部端口", c.Server.MetricsPort)
	}

	// Retention
	if c.Retention.ActivityDays < 0 {
		fail("retention.activity_days 不能为负数，当前为 %d（0 表示不清理）", c.Retention.ActivityDays)
	}
	if c.Retention.ActivityDays > 0 {
		if c.Retention.BatchSize <= 0 {
			fail("retention.batch_size 必须大于 0（启用清理时单批行数上限）")
		}
		// 用与 asynq Scheduler 同源的解析器（robfig/cron ParseStandard）做真实
		// 解析：只数格子（fields==5）拦不住 "99 99 99 99 99" 这类语义非法表达式，
		// 漏网的会拖到 worker 里 Register 才炸，报错面是整个进程起不来、
		// 且不指向配置项；提前到全量校验阶段才能给出可定位的失败信息
		if _, err := cron.ParseStandard(c.Retention.Cron); err != nil {
			fail("retention.cron 不是合法的 5 字段 cron 表达式（%v），当前为 %q", err, c.Retention.Cron)
		}
	}

	// Database
	if c.Database.Host == "" || c.Database.Name == "" || c.Database.User == "" {
		fail("database.host / database.name / database.user 均不能为空")
	}
	if c.Database.MaxOpenConns <= 0 {
		fail("database.max_open_conns 必须大于 0")
	}

	// Redis
	if c.Redis.Addr == "" {
		fail("redis.addr 不能为空")
	}

	// JWT
	if len(c.JWT.Secret) < MinSecretLength {
		fail("jwt.secret 长度至少 %d 字节（当前 %d）；请通过环境变量 APP_JWT_SECRET 注入，"+
			"可用 `make gen-secret` 生成随机密钥", MinSecretLength, len(c.JWT.Secret))
	}
	if isPlaceholder(c.JWT.Secret) {
		fail("jwt.secret 使用了占位值，请替换为随机密钥（`make gen-secret`）")
	}
	if c.JWT.AccessExpire <= 0 || c.JWT.RefreshExpire <= 0 {
		fail("jwt.access_expire / jwt.refresh_expire 必须大于 0")
	}
	// 与 infra/auth.Config.Validate 同口径：相等同样非法（刷新令牌必须比访问令牌活得更久），
	// 否则配置校验通过后会在装配阶段直接 log.Fatalf，报错时机太晚且不可读
	if c.JWT.RefreshExpire <= c.JWT.AccessExpire {
		fail("jwt.refresh_expire 必须大于 jwt.access_expire")
	}
	if c.JWT.Issuer == "" {
		fail("jwt.issuer 不能为空")
	}

	// Asynq
	if c.Asynq.Addr == "" {
		fail("asynq.addr 不能为空")
	}
	if c.Asynq.Namespace == "" {
		fail("asynq.namespace 不能为空（留空会让本部署与同 Redis 上的其它部署共用队列）")
	}
	// 队列名会被嵌进 Redis 键的 hash tag asynq:{<ns>:<queue>}:...，
	// 花括号与空白会直接破坏键名，集群下还会把 key 打散到不同 slot
	if strings.ContainsAny(c.Asynq.Namespace, "{} ") {
		fail("asynq.namespace 不能包含花括号或空白字符，当前为 %q", c.Asynq.Namespace)
	}
	if c.Asynq.Concurrency <= 0 {
		fail("asynq.concurrency 必须大于 0")
	}
	// 队列表本身：asynq 建 server 时会把空白队列名与权重 <=0 的项静默丢弃
	// （server.go 里直接 continue），丢掉后整表为空就回落 defaultQueueConfig，
	// 而那是个不带部署前缀的裸 default 队列——绕开了本要防止的跨部署抢任务
	if len(c.Asynq.Queues) == 0 {
		fail("asynq.queues 不能为空（空表会让 worker 回落到裸 default 队列）")
	}
	// 队列名同样会进 Redis 键的 hash tag，校验规则与 namespace 同源
	for name, weight := range c.Asynq.Queues {
		if strings.TrimSpace(name) == "" {
			fail("asynq.queues 存在空队列名")
		}
		if strings.ContainsAny(name, "{} ") {
			fail("asynq.queues 的队列名 %q 不能包含花括号或空白字符", name)
		}
		if weight <= 0 {
			fail("asynq.queues.%s 的权重必须大于 0，当前为 %d", name, weight)
		}
	}
	// 漏一个逻辑队列不是报错而是静默积压，所以在本进程启动时就拦下
	for _, queue := range constants.AllQueues {
		if _, ok := c.Asynq.Queues[string(queue)]; !ok {
			fail("asynq.queues 缺少队列 %q（worker 只消费本表列出的队列）", queue)
		}
	}

	// Logger
	switch strings.ToLower(c.Logger.Level) {
	case "debug", "info", "warn", "error":
	default:
		fail("logger.level 必须是 debug/info/warn/error，当前为 %q", c.Logger.Level)
	}
	// 不校 format 的话，拼错的值会静默走到 encoder 的报错分支，
	// 而那时已经是日志系统初始化阶段，配置报错的上下文已经丢了
	switch strings.ToLower(strings.TrimSpace(c.Logger.Format)) {
	case "json", "console":
	default:
		fail("logger.format 必须是 json/console，当前为 %q", c.Logger.Format)
	}

	// CORS：通配来源与凭据同时开启会被浏览器拒绝，且属高危配置
	if containsWildcard(c.CORS.AllowedOrigins) && c.CORS.AllowCredentials {
		fail("cors.allowed_origins 含 \"*\" 时不能开启 cors.allow_credentials")
	}
	if len(c.CORS.AllowedOrigins) == 0 {
		fail("cors.allowed_origins 至少需要一项")
	}

	// Rate limit
	if c.RateLimit.Enabled {
		if c.RateLimit.General.Rate <= 0 || c.RateLimit.General.Burst <= 0 {
			fail("rate_limit.general 的 rate/burst 必须大于 0")
		}
		if c.RateLimit.Login.Rate <= 0 || c.RateLimit.Login.Burst <= 0 {
			fail("rate_limit.login 的 rate/burst 必须大于 0")
		}
		// register 同样被 cmd/api 装配成分端点限流器：漏校会让 0/负值静默回落到
		// 默认 60/min（或删除注册限流），配置写错时拿不到任何报错信号
		if c.RateLimit.Register.Rate <= 0 || c.RateLimit.Register.Burst <= 0 {
			fail("rate_limit.register 的 rate/burst 必须大于 0")
		}
	}

	// Auth
	if c.Auth.MaxDevicesPerUser <= 0 || c.Auth.MaxDevicesPerUser > 50 {
		fail("auth.max_devices_per_user 必须在 1-50 之间，当前为 %d", c.Auth.MaxDevicesPerUser)
	}
	if c.Auth.MaxFailedAttempts <= 0 {
		fail("auth.max_failed_attempts 必须大于 0")
	}

	// Email
	switch strings.ToLower(c.Email.Provider) {
	case "log":
	case "smtp":
		if c.Email.Smtp.Host == "" || c.Email.Smtp.Port <= 0 {
			fail("email.provider=smtp 时必须配置 email.smtp.host 与 email.smtp.port")
		}
	default:
		fail("email.provider 必须是 log/smtp，当前为 %q", c.Email.Provider)
	}
	if c.Email.From == "" || !strings.Contains(c.Email.From, "@") {
		fail("email.from 必须是合法发件地址，当前为 %q", c.Email.From)
	}

	// release 环境额外收紧
	if strings.EqualFold(env, "production") || c.Server.Mode == "release" {
		if c.Database.SSLMode == "disable" {
			fail("release 模式下 database.ssl_mode 不应为 disable")
		}
		if containsWildcard(c.CORS.AllowedOrigins) {
			fail("release 模式下 cors.allowed_origins 不能使用 \"*\"")
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("配置校验失败:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// IsRelease 是否为生产运行模式
func (c *Config) IsRelease() bool {
	return c.Server.Mode == "release"
}

// isPlaceholder 判断密钥是否为已知占位值
func isPlaceholder(secret string) bool {
	lower := strings.ToLower(secret)
	for _, p := range placeholderSecrets {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// containsWildcard 判断允许来源中是否含通配符
func containsWildcard(origins []string) bool {
	for _, o := range origins {
		if strings.TrimSpace(o) == "*" {
			return true
		}
	}
	return false
}

// setDefaults 设置默认值，保证缺失配置项时仍可安全启动
func setDefaults() {
	// Server
	viper.SetDefault("server.port", 8080)
	viper.SetDefault("server.mode", "debug")
	viper.SetDefault("server.read_timeout", 30*time.Second)
	viper.SetDefault("server.write_timeout", 30*time.Second)
	viper.SetDefault("server.idle_timeout", 60*time.Second)
	viper.SetDefault("server.shutdown_timeout", 10*time.Second)
	// 默认不信任任何代理头；部署在 Nginx/ALB 之后时必须显式声明
	viper.SetDefault("server.trusted_proxies", []string{})
	viper.SetDefault("server.max_body_size", int64(1<<20))
	// 指标内部端口：9090 通常被宿主 Prometheus/Grafana 占着，默认取 9091 避免撞车
	viper.SetDefault("server.metrics_port", 9091)

	// Retention：默认不清理任何存量数据，启用需显式下发 activity_days
	viper.SetDefault("retention.activity_days", 0)
	viper.SetDefault("retention.batch_size", 1000)
	viper.SetDefault("retention.cron", "0 3 * * *")

	// Database
	viper.SetDefault("database.host", "localhost")
	viper.SetDefault("database.port", 5432)
	viper.SetDefault("database.name", "go_ddd_scaffold")
	viper.SetDefault("database.user", "postgres")
	viper.SetDefault("database.password", "")
	viper.SetDefault("database.ssl_mode", "disable")
	viper.SetDefault("database.max_open_conns", 25)
	viper.SetDefault("database.max_idle_conns", 5)
	viper.SetDefault("database.conn_max_lifetime", 5*time.Minute)

	// Redis
	viper.SetDefault("redis.addr", "localhost:6379")
	viper.SetDefault("redis.password", "")
	viper.SetDefault("redis.db", 0)
	viper.SetDefault("redis.pool_size", 10)

	// JWT：密钥无默认值，必须由环境注入，缺失时在 Validate 阶段报错
	viper.SetDefault("jwt.secret", "")
	// 访问令牌取 15 分钟：它同时是“撤销设备/全端下线后的最大生效延迟”，
	// 无状态校验下这个值就是凭证泄露后的伤害窗口，不宜再长
	viper.SetDefault("jwt.access_expire", 15*time.Minute)
	viper.SetDefault("jwt.refresh_expire", 7*24*time.Hour)
	viper.SetDefault("jwt.issuer", "go-ddd-scaffold")

	// Asynq
	viper.SetDefault("asynq.addr", "localhost:6379")
	viper.SetDefault("asynq.namespace", constants.AsynqNamespace)
	viper.SetDefault("asynq.concurrency", 10)
	viper.SetDefault("asynq.queues", map[string]int{"critical": 6, "default": 3, "low": 1})

	// Logger
	viper.SetDefault("logger.level", "info")
	viper.SetDefault("logger.format", "console")
	viper.SetDefault("logger.output_path", "stdout")

	// CORS：默认不留通配来源
	viper.SetDefault("cors.allowed_origins", []string{"http://localhost:3000"})
	viper.SetDefault("cors.allowed_methods", []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"})
	viper.SetDefault("cors.allowed_headers", []string{"Authorization", "Content-Type", "X-Requested-With", "X-Trace-Id"})
	viper.SetDefault("cors.allow_credentials", false)
	viper.SetDefault("cors.max_age", 3600)

	// Rate limit
	viper.SetDefault("rate_limit.enabled", true)
	viper.SetDefault("rate_limit.general.rate", 60)
	viper.SetDefault("rate_limit.general.burst", 100)
	viper.SetDefault("rate_limit.login.rate", 5)
	viper.SetDefault("rate_limit.login.burst", 10)
	viper.SetDefault("rate_limit.register.rate", 10)
	viper.SetDefault("rate_limit.register.burst", 20)
	viper.SetDefault("rate_limit.cleanup.interval", time.Minute)
	viper.SetDefault("rate_limit.cleanup.idle_expiry", 3*time.Minute)

	// Auth
	viper.SetDefault("auth.max_devices_per_user", 5)
	// 默认让上限真正生效：false 时 max_devices_per_user 形同虚设，
	// 会话数无界增长会让历史泄露的刷新令牌长期可用且永不被淘汰
	viper.SetDefault("auth.auto_revoke_oldest", true)
	// 默认不在每个请求上查会话：开了之后 Redis 就是鉴权硬依赖，
	// 它的抖动会直接放大成整站认证失败，因此交由对撤销时效有要求的下游显式打开
	viper.SetDefault("auth.enforce_session_alive", false)
	viper.SetDefault("auth.email_verification_expire", 24*time.Hour)
	viper.SetDefault("auth.password_reset_expire", time.Hour)
	// 锁定阈值引用领域默认值（infra 依赖 domain 是允许方向）：
	// 配置文件、应用层兜底与实体自保护必须同源，否则改一处就会静默不一致
	viper.SetDefault("auth.max_failed_attempts", user.DefaultMaxFailedAttempts)
	viper.SetDefault("auth.lockout_duration", user.DefaultLockoutDuration)

	// Email：模板默认走 log 实现，下游切换 smtp 即可
	viper.SetDefault("email.provider", "log")
	viper.SetDefault("email.from", "noreply@example.com")
	viper.SetDefault("email.from_name", "Go DDD Scaffold")
	viper.SetDefault("email.smtp.host", "localhost")
	viper.SetDefault("email.smtp.port", 1025)
	viper.SetDefault("email.smtp.use_tls", false)
	viper.SetDefault("email.smtp.timeout", 10*time.Second)
}
