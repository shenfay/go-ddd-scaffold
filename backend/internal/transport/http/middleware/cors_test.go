package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serveCORS 按 Middlewares 的真实顺序（ErrorHandling 在 CORS 之前）发一次请求
func serveCORS(t *testing.T, config CORSConfig, method, path, origin string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	// TraceID 在链上才能验证拒绝信封带链路 ID（与 Middlewares 的真实顺序一致）
	engine.Use(TraceID(), ErrorHandling())
	engine.Use(CORSMiddleware(config))
	engine.Handle(method, "/*path", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(method, path, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func allowlistConfig() CORSConfig {
	return CORSConfig{
		AllowedOrigins:   []string{"https://app.example.com"},
		AllowedMethods:   []string{http.MethodGet, http.MethodPost},
		AllowedHeaders:   []string{"Authorization"},
		AllowCredentials: true,
		MaxAge:           600,
	}
}

// TestCORSPreflightAllowedOrigin 白名单命中的预检：204 + 具体来源回显，
// 凭据开启时必须带 Allow-Credentials。
func TestCORSPreflightAllowedOrigin(t *testing.T) {
	rec := serveCORS(t, allowlistConfig(), http.MethodOptions, "/api/v1/auth/login", "https://app.example.com")

	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, "https://app.example.com", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "true", rec.Header().Get("Access-Control-Allow-Credentials"))
	assert.NotEmpty(t, rec.Header().Get("Access-Control-Allow-Methods"))
}

// TestCORSPreflightDisallowedOriginHasEnvelope 未命中白名单的预检回 403，
// 且拒绝体必须走统一错误信封（code/message），不再是无正文的裸状态码。
func TestCORSPreflightDisallowedOriginHasEnvelope(t *testing.T) {
	rec := serveCORS(t, allowlistConfig(), http.MethodOptions, "/api/v1/auth/login", "https://evil.example.net")

	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"), "被拒的预检不得回显来源")

	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	assert.Equal(t, "SYSTEM.FORBIDDEN", env.Code)
	assert.Equal(t, "Origin is not allowed", env.Message)
	assert.NotEmpty(t, env.TraceID)
}

// TestCORSAlwaysVaryOrigin 只要请求带 Origin 就恒发 Vary: Origin，
// 否则 CDN 可能把 A 域的放行响应缓存后发给 B 域。
func TestCORSAlwaysVaryOrigin(t *testing.T) {
	cases := []struct {
		name   string
		method string
		origin string
	}{
		{"预检命中", http.MethodOptions, "https://app.example.com"},
		{"预检未命中", http.MethodOptions, "https://evil.example.net"},
		{"普通请求未命中", http.MethodPost, "https://evil.example.net"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveCORS(t, allowlistConfig(), tc.method, "/api/v1/x", tc.origin)
			assert.Contains(t, rec.Header().Values("Vary"), "Origin")
		})
	}
}

// TestCORSWildcardWithCredentialsNeverEchoesStar "*" + 凭据是浏览器明确禁止的组合：
// 该配置下未命中具体白名单的预检必须被拒，任何路径都不得出现通配回显。
func TestCORSWildcardWithCredentialsNeverEchoesStar(t *testing.T) {
	config := allowlistConfig()
	config.AllowedOrigins = []string{"*"}

	preflight := serveCORS(t, config, http.MethodOptions, "/api/v1/x", "https://anywhere.example")
	assert.Equal(t, http.StatusForbidden, preflight.Code)
	assert.NotEqual(t, "*", preflight.Header().Get("Access-Control-Allow-Origin"))

	simple := serveCORS(t, config, http.MethodGet, "/api/v1/x", "https://anywhere.example")
	assert.NotEqual(t, "*", simple.Header().Get("Access-Control-Allow-Origin"))
}

// TestCORSNoOriginHeaderPassesThrough 不带 Origin 的请求（同源、curl、探活）
// 不受 CORS 判定影响，不能被误伤。
func TestCORSNoOriginHeaderPassesThrough(t *testing.T) {
	rec := serveCORS(t, allowlistConfig(), http.MethodGet, "/api/v1/x", "")

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
}
