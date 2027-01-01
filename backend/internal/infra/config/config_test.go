package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// validSecret 满足 MinSecretLength 且不含占位特征的测试密钥
const validSecret = "unit-test-key-0123456789abcdef0123456789abcdef"

// clearEnv 在用例期间清掉这些环境变量，结束后原样恢复。
//
// 配置加载同时读文件与环境变量，而环境变量是从进程继承来的：一个带着
// APP_DATABASE_NAME 的开发 shell（或 CI 注入的部署变量）就能让“默认值”断言红掉，
// 而红的原因与被测代码毫无关系。测默认值的用例必须自己保证环境干净。
func clearEnv(t *testing.T, keys ...string) {
	t.Helper()

	for _, key := range keys {
		prev, existed := os.LookupEnv(key)
		require.NoError(t, os.Unsetenv(key))
		if existed {
			value := prev
			t.Cleanup(func() { _ = os.Setenv(key, value) })
		}
	}
}

// chdirToBackend 切换到 backend 目录，使相对路径 configs/*.yaml 可解析
func chdirToBackend(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../../..")
	require.NoError(t, err)
	t.Chdir(root)
}

func TestLoadWithEnvDevelopment(t *testing.T) {
	chdirToBackend(t)
	// 断言的是 yaml 里的值，开发 shell 里残留的前缀会把这条断言带偏
	clearEnv(t, "APP_ASYNQ_NAMESPACE")
	t.Setenv("APP_JWT_SECRET", validSecret)

	cfg, err := LoadWithEnv("development")
	require.NoError(t, err)

	assert.Equal(t, "development", cfg.Env)
	assert.Equal(t, 8080, cfg.Server.Port)
	assert.Equal(t, "debug", cfg.Server.Mode)
	assert.Equal(t, validSecret, cfg.JWT.Secret)
	assert.Equal(t, 15*time.Minute, cfg.JWT.AccessExpire)
	assert.Equal(t, 5, cfg.Auth.MaxFailedAttempts)
	// 默认让并发会话上限真正生效，而不是只记一条告警
	assert.True(t, cfg.Auth.AutoRevokeOldest)
	// 默认不在每个请求上查会话，鉴权不依赖 Redis 可用性
	assert.False(t, cfg.Auth.EnforceSessionAlive)
	assert.Equal(t, "log", cfg.Email.Provider)
	assert.True(t, cfg.RateLimit.Enabled)
	// 之前完全未被读取的 cors 段，现在应正确解析
	assert.Equal(t, []string{"http://localhost:3000", "http://localhost:8080"}, cfg.CORS.AllowedOrigins)
	assert.Equal(t, 60, cfg.RateLimit.General.Rate)
	assert.Equal(t, map[string]int{"critical": 6, "default": 3, "low": 1}, cfg.Asynq.Queues)
	// 队列前缀必须解析出来：丢了它，同 Redis 上的两套部署会互抢任务
	assert.Equal(t, "go_ddd_scaffold", cfg.Asynq.Namespace)
}

func TestLoadWithEnvOverrides(t *testing.T) {
	chdirToBackend(t)
	t.Setenv("APP_JWT_SECRET", validSecret)
	t.Setenv("APP_SERVER_PORT", "9999")
	t.Setenv("APP_SERVER_MODE", "test")
	t.Setenv("APP_DATABASE_HOST", "db.internal")
	t.Setenv("APP_DATABASE_PORT", "6432")
	t.Setenv("APP_CORS_ALLOWED_ORIGINS", "https://a.example.com,https://b.example.com")
	t.Setenv("APP_RATE_LIMIT_ENABLED", "false")
	t.Setenv("APP_AUTH_MAX_DEVICES_PER_USER", "8")
	t.Setenv("APP_AUTH_ENFORCE_SESSION_ALIVE", "true")
	t.Setenv("APP_ASYNQ_NAMESPACE", "crm_staging")

	cfg, err := LoadWithEnv("development")
	require.NoError(t, err)

	assert.Equal(t, 9999, cfg.Server.Port)
	assert.Equal(t, "test", cfg.Server.Mode)
	assert.Equal(t, "db.internal", cfg.Database.Host)
	assert.Equal(t, 6432, cfg.Database.Port)
	assert.Equal(t, []string{"https://a.example.com", "https://b.example.com"}, cfg.CORS.AllowedOrigins)
	assert.False(t, cfg.RateLimit.Enabled)
	assert.Equal(t, 8, cfg.Auth.MaxDevicesPerUser)
	assert.True(t, cfg.Auth.EnforceSessionAlive)
	assert.Equal(t, "crm_staging", cfg.Asynq.Namespace)
}

func TestLoadWithEnvDefaultsWhenFileMissing(t *testing.T) {
	chdirToBackend(t)
	// 下面每一条断言都在测“内置默认”，所以先把可能覆写它们的变量清掉
	clearEnv(t,
		"APP_SERVER_PORT",
		"APP_DATABASE_NAME",
		"APP_JWT_ACCESS_EXPIRE",
		"APP_AUTH_ENFORCE_SESSION_ALIVE",
		"APP_AUTH_MAX_FAILED_ATTEMPTS",
		"APP_AUTH_LOCKOUT_DURATION",
		"APP_ASYNQ_NAMESPACE",
	)
	t.Setenv("APP_JWT_SECRET", validSecret)

	cfg, err := LoadWithEnv("nonexistent-env")
	require.NoError(t, err)
	assert.Equal(t, 8080, cfg.Server.Port)
	assert.Equal(t, "go_ddd_scaffold", cfg.Database.Name)
	// 配置文件缺失时走 viper 默认：访问令牌 15 分钟（即撤销的最大生效延迟窗口）
	assert.Equal(t, 15*time.Minute, cfg.JWT.AccessExpire)
	assert.False(t, cfg.Auth.EnforceSessionAlive)
	// 锁定阈值与领域默认值同源：否则“配置写一套、实体兜底一套”会静默分叉
	assert.Equal(t, user.DefaultMaxFailedAttempts, cfg.Auth.MaxFailedAttempts)
	assert.Equal(t, user.DefaultLockoutDuration, cfg.Auth.LockoutDuration)
	// 队列前缀的内置默认与常量同源，下游只改 yaml 不改代码也能换隔离域
	assert.Equal(t, constants.AsynqNamespace, cfg.Asynq.Namespace)
}

// TestLoadIsRepeatable viper 是全局单例，LoadWithEnv 必须自己清场。
//
// 不清就会把上一次加载的配置文件内容残留给下一次：读一个不存在的环境时，
// 本应只拿到内置默认值，实际却拿到了前一份配置，误导排查也误导测试。
func TestLoadIsRepeatable(t *testing.T) {
	chdirToBackend(t)
	clearEnv(t, "APP_LOGGER_LEVEL")
	t.Setenv("APP_JWT_SECRET", validSecret)

	_, err := LoadWithEnv("development")
	require.NoError(t, err)

	second, err := LoadWithEnv("nonexistent-env")
	require.NoError(t, err)
	// development.yaml 写的是 debug，默认值才是 info
	assert.Equal(t, "info", second.Logger.Level, "第二次加载不得继承上一份配置")
}

func TestValidate(t *testing.T) {
	t.Run("缺失密钥时拒绝启动", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", "")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "jwt.secret")
		assert.Contains(t, err.Error(), "make gen-secret")
	})

	t.Run("过短密钥被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", "short")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "至少")
	})

	t.Run("占位密钥被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", "your-jwt-secret-key-change-in-production-123456")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "占位值")
	})

	t.Run("通配来源叠加凭据被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_CORS_ALLOWED_ORIGINS", "*")
		t.Setenv("APP_CORS_ALLOW_CREDENTIALS", "true")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "allow_credentials")
	})

	t.Run("未知运行模式被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_SERVER_MODE", "prod")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server.mode")
	})

	t.Run("release 模式禁止关闭 TLS 与通配来源", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_SERVER_MODE", "release")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ssl_mode")
	})

	t.Run("邮件 provider 非法被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_EMAIL_PROVIDER", "sendgrid")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "email.provider")
	})

	// 等值配置在 infra/auth.Config.Validate 里是非法的，配置层必须同口径拦住，
	// 否则要拖到装配阶段才以 log.Fatalf 形式崩溃
	t.Run("刷新令牌不长于访问令牌被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_JWT_ACCESS_EXPIRE", "1h")
		t.Setenv("APP_JWT_REFRESH_EXPIRE", "1h")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "jwt.refresh_expire")
	})

	t.Run("并发会话上限越界被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_AUTH_MAX_DEVICES_PER_USER", "0")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "auth.max_devices_per_user")
	})

	// 空前缀等于放弃队列隔离，比报错更难查：任务会在 Redis 里静默积压。
	// 只能直接喂 Validate：viper 默认忽略空值环境变量（AllowEmptyEnv=false），
	// 走 Load 路径根本覆写不掉 yaml 里的值。
	t.Run("空队列前缀被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)

		cfg.Asynq.Namespace = ""
		err = cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.namespace")
	})

	t.Run("队列前缀含花括号被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_ASYNQ_NAMESPACE", "bad{ns")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.namespace")
	})

	t.Run("非法日志格式被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		t.Setenv("APP_LOGGER_FORMAT", "text")
		_, err := LoadWithEnv("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "logger.format")
	})

	// 队列表只能通过 yaml 改（未入 envBindings），因此下面几个用例
	// 统一采取“先 Load 成功再直接破坏字段”的写法
	t.Run("空队列表被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)

		// asynq 收到空 Queues 不报错，而是回落到不带前缀的裸 default
		cfg.Asynq.Queues = nil
		err = cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.queues")
	})

	t.Run("队列名含花括号被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)

		cfg.Asynq.Queues = map[string]int{"critical": 6, "bad{queue": 3, "low": 1}
		err = cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.queues")
	})

	t.Run("零权重队列被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)

		// 权重 <=0 会被 asynq 静默丢弃，该队列的任务永远不被消费
		cfg.Asynq.Queues = map[string]int{"critical": 6, "default": 0, "low": 1}
		err = cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.queues.default")
	})

	t.Run("漏配逻辑队列被拒绝", func(t *testing.T) {
		chdirToBackend(t)
		t.Setenv("APP_JWT_SECRET", validSecret)
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)

		// 重新赋值而不是 delete 原 map：避免改到 viper 默认值缓存里的那一份
		cfg.Asynq.Queues = map[string]int{"critical": 6, "default": 3}
		err = cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "asynq.queues 缺少队列")
	})
}

// TestValidateRateLimitBuckets 三个端点桶的 rate/burst 都必须大于 0。
//
// register 一度漏校：cmd/api 会把它装配成注册专用的限流器，0/负值不报错而是
// 静默回落到默认 60/min，配置写错拿不到任何信号；更坏的是 burst=0 在部分
// 装配路径下等于“关掉注册限流”，而注册恰恰是撞库与批量建号的主入口。
// 沿用上面的写法：先 Load 成功再直接破坏字段，避开 yaml/env 优先级干扰。
func TestValidateRateLimitBuckets(t *testing.T) {
	chdirToBackend(t)
	clearEnv(t, "APP_RATE_LIMIT_ENABLED")
	t.Setenv("APP_JWT_SECRET", validSecret)

	cases := []struct {
		name   string
		key    string
		mutate func(*RateLimitConfig)
	}{
		{"general rate 为零", "rate_limit.general", func(c *RateLimitConfig) { c.General.Rate = 0 }},
		{"general burst 为零", "rate_limit.general", func(c *RateLimitConfig) { c.General.Burst = 0 }},
		{"login rate 为负", "rate_limit.login", func(c *RateLimitConfig) { c.Login.Rate = -1 }},
		{"login burst 为零", "rate_limit.login", func(c *RateLimitConfig) { c.Login.Burst = 0 }},
		// 本批修复新增的三条：register 此前无论填什么都不报错
		{"register rate 为零", "rate_limit.register", func(c *RateLimitConfig) { c.Register.Rate = 0 }},
		{"register rate 为负", "rate_limit.register", func(c *RateLimitConfig) { c.Register.Rate = -60 }},
		{"register burst 为零", "rate_limit.register", func(c *RateLimitConfig) { c.Register.Burst = 0 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadWithEnv("development")
			require.NoError(t, err)
			// 不依赖 yaml 里开关当前是开是关：限流开启时才有这条校验
			cfg.RateLimit.Enabled = true
			tc.mutate(&cfg.RateLimit)

			err = cfg.Validate("development")
			require.Error(t, err, "非法档位必须拒绝启动，而不是静默回落默认值")
			assert.Contains(t, err.Error(), tc.key)
		})
	}
}

// TestValidateRateLimitDisabledSkipsBucketCheck 关闭限流时不该拿档位报错。
//
// 否则“我不限流”这个合法部署选择会被一个本不生效的配置项挡住启动。
func TestValidateRateLimitDisabledSkipsBucketCheck(t *testing.T) {
	chdirToBackend(t)
	clearEnv(t, "APP_RATE_LIMIT_ENABLED")
	t.Setenv("APP_JWT_SECRET", validSecret)

	cfg, err := LoadWithEnv("development")
	require.NoError(t, err)
	cfg.RateLimit.Enabled = false
	cfg.RateLimit.Register.Rate = 0
	cfg.RateLimit.Register.Burst = 0

	assert.NoError(t, cfg.Validate("development"))
}

// TestDefaultsMetricsAndRetention 指标端口与保留期的内置默认：
// 默认值即模板的推荐口径（9091 避开宿主 Prometheus，保留期默认关不删存量）。
func TestDefaultsMetricsAndRetention(t *testing.T) {
	chdirToBackend(t)
	clearEnv(t, "APP_SERVER_METRICS_PORT", "APP_RETENTION_ACTIVITY_DAYS", "APP_RETENTION_BATCH_SIZE", "APP_RETENTION_CRON")
	t.Setenv("APP_JWT_SECRET", validSecret)

	cfg, err := LoadWithEnv("nonexistent-env")
	require.NoError(t, err)
	assert.Equal(t, 9091, cfg.Server.MetricsPort)
	assert.Equal(t, 0, cfg.Retention.ActivityDays)
	assert.Equal(t, 1000, cfg.Retention.BatchSize)
	assert.Equal(t, "0 3 * * *", cfg.Retention.Cron)
}

// TestValidateMetricsPortAndRetention 启动期拦截：端口撞车、越界与非法 cron。
func TestValidateMetricsPortAndRetention(t *testing.T) {
	chdirToBackend(t)
	t.Setenv("APP_JWT_SECRET", validSecret)

	base := func() *Config {
		cfg, err := LoadWithEnv("development")
		require.NoError(t, err)
		return cfg
	}

	t.Run("指标端口与业务端口相同被拒绝", func(t *testing.T) {
		cfg := base()
		cfg.Server.MetricsPort = cfg.Server.Port
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "metrics_port")
	})

	t.Run("指标端口越界被拒绝", func(t *testing.T) {
		cfg := base()
		cfg.Server.MetricsPort = 70000
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "metrics_port")
	})

	t.Run("保留天数为负被拒绝", func(t *testing.T) {
		cfg := base()
		cfg.Retention.ActivityDays = -1
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "activity_days")
	})

	t.Run("启用清理但批大小非法被拒绝", func(t *testing.T) {
		cfg := base()
		cfg.Retention.ActivityDays = 90
		cfg.Retention.BatchSize = 0
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "batch_size")
	})

	t.Run("启用清理但 cron 字段数非法被拒绝", func(t *testing.T) {
		cfg := base()
		cfg.Retention.ActivityDays = 90
		cfg.Retention.Cron = "every day"
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "retention.cron")
	})

	t.Run("五字段但取值越界的 cron 被拒绝", func(t *testing.T) {
		// 只数格子拦不住这种表达式：它会漏到 worker 的 Scheduler.Register 才报错，
		// 报错面变成整个进程起不来且不指向配置项
		cfg := base()
		cfg.Retention.ActivityDays = 90
		cfg.Retention.Cron = "99 99 99 99 99"
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "retention.cron")
	})

	t.Run("带引号注入的 cron 被拒绝", func(t *testing.T) {
		// .env 里给含空格的值加引号时，部分注入方式会连引号一起进环境变量
		cfg := base()
		cfg.Retention.ActivityDays = 90
		cfg.Retention.Cron = `"0 3 * * *"`
		err := cfg.Validate("development")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "retention.cron")
	})

	t.Run("未启用清理时非法 cron 不阻断启动", func(t *testing.T) {
		// 能力关闭就不拿一个不生效的配置项拒绝部署（与限流关闭同口径）
		cfg := base()
		cfg.Retention.ActivityDays = 0
		cfg.Retention.Cron = "nonsense"
		assert.NoError(t, cfg.Validate("development"))
	})
}
