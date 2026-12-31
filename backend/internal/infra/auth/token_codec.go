// Package auth 承载令牌与设备会话的基础设施实现。
//
// 应用层（internal/app/authentication）只依赖 authentication.TokenService 端口，
// JWT 库、Redis 键结构与会话裁剪策略全部收敛在此，
// 保证替换签名算法或存储介质时业务代码零改动。
package auth

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/shenfay/go-ddd-scaffold/internal/app/authentication"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	authErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/auth"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// Config 令牌编解码参数，由装配层从 configs 注入
type Config struct {
	// JWTSecret 对称签名密钥；不得为空，也不得与历史泄露的密钥复用
	JWTSecret string
	// Issuer 签发者，校验时强制比对以拒绝其他系统签发的同签名令牌
	Issuer string
	// AccessTTL 访问令牌有效期
	AccessTTL time.Duration
	// RefreshTTL 刷新令牌（即会话）有效期
	RefreshTTL time.Duration
	// MaxDevices 单用户并发会话上限，<=0 表示不限制
	MaxDevices int
	// AutoRevokeOldest 达到上限时是否淘汰最旧会话；false 表示仅告警不挤占
	AutoRevokeOldest bool
	// EnforceSessionAlive 校验访问令牌时是否额外确认会话仍存活。
	//
	// false（模板默认）：访问令牌纯靠签名校验，Redis 不在鉴权链路上，
	// 撤销设备的生效延迟等于该会话已签发访问令牌的剩余寿命（见 AccessTTL）。
	// true：每个受保护请求多一次 Redis 读，撤销即刻生效，代价是 Redis
	// 成为鉴权硬依赖，它的抖动会直接放大为整站认证失败。
	EnforceSessionAlive bool
}

// Validate 拒绝会导致鉴权形同虚设的配置组合
func (c Config) Validate() error {
	if c.JWTSecret == "" {
		return errors.New("auth: jwt secret must not be empty")
	}
	if len(c.JWTSecret) < minSecretLength {
		return fmt.Errorf("auth: jwt secret must be at least %d bytes, got %d", minSecretLength, len(c.JWTSecret))
	}
	if c.Issuer == "" {
		return errors.New("auth: jwt issuer must not be empty")
	}
	if c.AccessTTL <= 0 {
		return errors.New("auth: access token ttl must be positive")
	}
	if c.RefreshTTL <= c.AccessTTL {
		return errors.New("auth: refresh token ttl must outlive access token ttl")
	}
	return nil
}

// minSecretLength 对称密钥最小长度，过短的口令字典可穷举 HMAC
const minSecretLength = 32

// claims 是 JWT 的内部载荷结构，刻意不外露：
// 应用层拿到的是 authentication.AccessToken。
type claims struct {
	UserID    string `json:"user_id"`
	Email     string `json:"email"`
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

// tokenCodec 负责访问令牌的签发与校验
type tokenCodec struct {
	secret    []byte
	issuer    string
	accessTTL time.Duration
}

func newTokenCodec(cfg Config) *tokenCodec {
	return &tokenCodec{
		secret:    []byte(cfg.JWTSecret),
		issuer:    cfg.Issuer,
		accessTTL: cfg.AccessTTL,
	}
}

// encode 签发访问令牌，回传令牌与绝对过期时间
func (c *tokenCodec) encode(userID, email, sessionID string) (string, time.Time, error) {
	issuedAt := utils.Now()
	expiresAt := issuedAt.Add(c.accessTTL)

	payload := claims{
		UserID:    userID,
		Email:     email,
		SessionID: sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    c.issuer,
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			NotBefore: jwt.NewNumericDate(issuedAt),
		},
	}

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, payload).SignedString(c.secret)
	if err != nil {
		return "", time.Time{}, appErrors.NewInternalError(fmt.Errorf("sign access token: %w", err))
	}
	return token, expiresAt, nil
}

// decode 校验访问令牌。
//
// 显式限定 HS256 与签发者：不校验算法会接受 alg=none 或把公钥当对称密钥用的令牌，
// 属于经典的算法混淆入口。
func (c *tokenCodec) decode(tokenString string) (*authentication.AccessToken, error) {
	token, err := jwt.ParseWithClaims(
		tokenString,
		&claims{},
		func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
			}
			return c.secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(c.issuer),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, authErr.ErrTokenExpired
		}
		// 签名不符/格式损坏等一律对外为"无效令牌"，内部原因只进日志
		return nil, appErrors.NewAppError(
			appErrors.ErrCodeAuthInvalidToken, "Invalid access token", http.StatusUnauthorized,
		).WithError(err)
	}

	payload, ok := token.Claims.(*claims)
	if !ok || !token.Valid {
		return nil, authErr.ErrInvalidToken
	}

	return &authentication.AccessToken{
		UserID:    payload.UserID,
		Email:     payload.Email,
		SessionID: payload.SessionID,
		ExpiresAt: unixTime(payload.ExpiresAt),
	}, nil
}

// unixTime 把 jwt 的时间声明转成 time.Time，nil 视为零值
func unixTime(t *jwt.NumericDate) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.Time
}
