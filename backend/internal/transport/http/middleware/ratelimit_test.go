package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newBurstLimiter 构造一个容量为 burst、几乎不再补充的最小桶，
// 让"超限"在测试里可判定而无需等待真实时钟
func newBurstLimiter(burst int) *RateLimiter {
	return NewRateLimiter(RateLimitSettings{
		RequestsPerMinute: 1, // 每秒补充 1/60 个令牌，测试窗口内可忽略
		Burst:             burst,
		IdleExpiry:        time.Minute,
		CleanupInterval:   time.Minute,
	})
}

func serveRateLimited(t *testing.T, h gin.HandlerFunc, path string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(ErrorHandling())
	engine.Use(h)
	// 任何路径都回 200，限流判定完全由中间件自身决定
	engine.GET("/*path", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "203.0.113.7:12345"
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// TestRateLimitRejectsOverBurst 超出突发容量后必须 429，且带 Retry-After
// 与统一错误信封（code/trace_id 由 ErrorHandling 注入）。
func TestRateLimitRejectsOverBurst(t *testing.T) {
	rl := newBurstLimiter(2)
	defer rl.Stop()

	handler := RateLimit(rl)
	assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, "/api/v1/x").Code)
	assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, "/api/v1/x").Code)

	rec := serveRateLimited(t, handler, "/api/v1/x")
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.NotEmpty(t, rec.Header().Get("Retry-After"))

	var env struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, "SYSTEM.TOO_MANY_REQUESTS", env.Code)
}

// TestRateLimitSkipPathsDoNotConsumeTokens 豁免路径既不消耗令牌也不被拒。
//
// 探活与指标抓取若不豁免，Prometheus 5s 抓取会把同 IP 的令牌桶抽干，
// 编排器随后拿到 429，把健康实例判成不健康触发重启。
func TestRateLimitSkipPathsDoNotConsumeTokens(t *testing.T) {
	rl := newBurstLimiter(2)
	defer rl.Stop()

	handler := RateLimit(rl, "/health", "/health/live", "/health/ready", "/metrics")

	// 高频打满豁免路径：一次都不应被拒，也不应动到令牌
	for i := 0; i < 50; i++ {
		for _, path := range []string{"/health", "/health/live", "/health/ready", "/metrics"} {
			assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, path).Code, "第 %d 次探测 %s", i, path)
		}
	}

	// 豁免流量没有透支业务桶：burst=2 之后第三个业务请求才被拒
	assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, "/api/v1/x").Code)
	assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, "/api/v1/x").Code)
	assert.Equal(t, http.StatusTooManyRequests, serveRateLimited(t, handler, "/api/v1/x").Code)
}

// TestRateLimitNilLimiterPassesThrough 关闭限流时保持直通，不制造隐性拒绝。
func TestRateLimitNilLimiterPassesThrough(t *testing.T) {
	handler := RateLimit(nil, "/metrics")
	for i := 0; i < 10; i++ {
		assert.Equal(t, http.StatusOK, serveRateLimited(t, handler, "/api/v1/x").Code)
	}
}

// TestRetryAfterSeconds 重试间隔至少 1 秒，非正值兜底同样成立。
func TestRetryAfterSeconds(t *testing.T) {
	assert.Equal(t, 1, retryAfterSeconds(0))
	assert.Equal(t, 1, retryAfterSeconds(-5))
	assert.Equal(t, 1, retryAfterSeconds(2))   // 每秒 2 个 → 不足 1s，取下限
	assert.Equal(t, 2, retryAfterSeconds(0.5)) // 每 2 秒 1 个 → 2s
}
