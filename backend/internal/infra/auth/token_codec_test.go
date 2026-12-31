package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
)

func validConfig() Config {
	return Config{
		JWTSecret:        "unit-test-secret-key-with-enough-length-32b",
		Issuer:           "go-ddd-scaffold-test",
		AccessTTL:        15 * time.Minute,
		RefreshTTL:       7 * 24 * time.Hour,
		MaxDevices:       5,
		AutoRevokeOldest: true,
	}
}

// TestConfigValidate 覆盖会让鉴权形同虚设的配置组合
func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{"完整配置通过", func(*Config) {}, ""},
		{"空密钥", func(c *Config) { c.JWTSecret = "" }, "jwt secret must not be empty"},
		{"过短密钥", func(c *Config) { c.JWTSecret = "short" }, "at least 32 bytes"},
		{"空签发者", func(c *Config) { c.Issuer = "" }, "jwt issuer must not be empty"},
		{"非正访问有效期", func(c *Config) { c.AccessTTL = 0 }, "access token ttl must be positive"},
		{"刷新不长于访问", func(c *Config) { c.RefreshTTL = c.AccessTTL }, "refresh token ttl must outlive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.mutate(&cfg)

			err := cfg.Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestTokenCodecRoundTrip(t *testing.T) {
	cfg := validConfig()
	codec := newTokenCodec(cfg)

	token, expiresAt, err := codec.encode("user-1", "a@b.com", "sess-1")
	require.NoError(t, err)
	require.NotEmpty(t, token)
	assert.WithinDuration(t, time.Now().Add(cfg.AccessTTL), expiresAt, time.Minute)

	claims, err := codec.decode(token)
	require.NoError(t, err)
	assert.Equal(t, "user-1", claims.UserID)
	assert.Equal(t, "a@b.com", claims.Email)
	assert.Equal(t, "sess-1", claims.SessionID)
	assert.False(t, claims.ExpiresAt.IsZero())
}

// TestTokenCodecRejectsWeakTokens 覆盖算法混淆、他钥签发、过期与篡改四类入口
func TestTokenCodecRejectsWeakTokens(t *testing.T) {
	cfg := validConfig()
	codec := newTokenCodec(cfg)
	now := time.Now()

	signWith := func(t *testing.T, method jwt.SigningMethod, secret any, exp time.Time) string {
		t.Helper()
		payload := claims{
			UserID:    "user-1",
			Email:     "a@b.com",
			SessionID: "sess-1",
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer:    cfg.Issuer,
				ExpiresAt: jwt.NewNumericDate(exp),
			},
		}
		token, err := jwt.NewWithClaims(method, payload).SignedString(secret)
		require.NoError(t, err)
		return token
	}

	t.Run("alg=none", func(t *testing.T) {
		token := signWith(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, now.Add(time.Hour))
		_, err := codec.decode(token)
		require.Error(t, err)
		assert.NotErrorIs(t, err, authErr.ErrTokenExpired)
	})

	t.Run("其他密钥签发", func(t *testing.T) {
		token := signWith(t, jwt.SigningMethodHS256, []byte("another-secret-key-with-32-chars-len!!"), now.Add(time.Hour))
		_, err := codec.decode(token)
		require.Error(t, err)
	})

	t.Run("过期令牌", func(t *testing.T) {
		token := signWith(t, jwt.SigningMethodHS256, []byte(cfg.JWTSecret), now.Add(-time.Minute))
		_, err := codec.decode(token)
		assert.ErrorIs(t, err, authErr.ErrTokenExpired)
	})

	t.Run("签发者不符", func(t *testing.T) {
		payload := claims{
			UserID:           "user-1",
			RegisteredClaims: jwt.RegisteredClaims{Issuer: "someone-else", ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour))},
		}
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, payload).SignedString([]byte(cfg.JWTSecret))
		require.NoError(t, err)

		_, err = codec.decode(token)
		require.Error(t, err)
	})

	t.Run("格式损坏", func(t *testing.T) {
		_, err := codec.decode("not-a-jwt")
		require.Error(t, err)
	})
}

// TestNewRefreshToken 刷新令牌必须足够长且不可预测
func TestNewRefreshToken(t *testing.T) {
	seen := make(map[string]struct{}, 128)
	for range 128 {
		token, err := newRefreshToken()
		require.NoError(t, err)
		assert.Len(t, token, refreshTokenBytes*2)

		if _, dup := seen[token]; dup {
			t.Fatalf("duplicate refresh token generated: %s", token)
		}
		seen[token] = struct{}{}
	}
}
