package integration_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// TestAuthIntegration 运行集成测试套件
//
// 套件要真实 PostgreSQL/Redis，因此尊重 -short：文档里 make test-short 写明“跳过集成
// 测试”，但没有这一道门时，SetupSuite 会在没有服务的机器上把整个套件跑成连库失败。
func TestAuthIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("集成测试需要真实 PostgreSQL/Redis，已按 -short 跳过；完整运行请用 make test")
	}

	suite.Run(t, new(AuthIntegrationSuite))
}

// TestRegisterFlow 测试用户注册流程
func (s *AuthIntegrationSuite) TestRegisterFlow() {
	// 准备注册数据
	registerData := map[string]string{
		"email":    "test@example.com",
		"password": "Password123!",
	}
	body, _ := json.Marshal(registerData)

	// 发送注册请求
	req, _ := http.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// 验证响应
	s.Equal(http.StatusCreated, w.Code)

	var response map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &response)

	// 统一响应包裹为 {code,message,data}，令牌与用户都在 data 里
	data := s.payload(response)
	s.Contains(data, "user")
	s.Contains(data, "access_token")
	s.Contains(data, "refresh_token")
	s.Contains(data, "expires_in")

	// 验证用户数据
	user := data["user"].(map[string]interface{})
	s.Equal("test@example.com", user["email"])
	s.False(user["email_verified"].(bool))
}

// TestLoginFlow 测试用户登录流程
func (s *AuthIntegrationSuite) TestLoginFlow() {
	// 先注册用户
	s.createUser("login_test@example.com", "Password123!")

	// 准备登录数据
	loginData := map[string]string{
		"email":    "login_test@example.com",
		"password": "Password123!",
	}
	body, _ := json.Marshal(loginData)

	// 发送登录请求
	req, _ := http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// 验证响应
	s.Equal(http.StatusOK, w.Code)

	var response map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &response)

	data := s.payload(response)
	s.Contains(data, "user")
	s.Contains(data, "access_token")
	s.Contains(data, "refresh_token")
}

// TestLoginWithWrongPassword 测试登录失败场景
func (s *AuthIntegrationSuite) TestLoginWithWrongPassword() {
	// 先注册用户
	s.createUser("wrong_password@example.com", "Password123!")

	// 准备错误的密码
	loginData := map[string]string{
		"email":    "wrong_password@example.com",
		"password": "WrongPassword",
	}
	body, _ := json.Marshal(loginData)

	// 发送登录请求
	req, _ := http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// 验证响应（应该是 401）
	s.Equal(http.StatusUnauthorized, w.Code)

	var response map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &response)
	s.Equal("AUTH.INVALID_CREDENTIALS", response["code"])
}

// TestRefreshToken 测试刷新 Token
func (s *AuthIntegrationSuite) TestRefreshToken() {
	// 先注册用户并获取 refresh token
	s.createUser("refresh_test@example.com", "Password123!")

	// 登录获取 refresh token
	loginData := map[string]string{
		"email":    "refresh_test@example.com",
		"password": "Password123!",
	}
	body, _ := json.Marshal(loginData)

	req, _ := http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	var loginResponse map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &loginResponse)
	refreshToken := s.payload(loginResponse)["refresh_token"].(string)

	// 使用 refresh token 刷新
	refreshData := map[string]string{
		"refresh_token": refreshToken,
	}
	body, _ = json.Marshal(refreshData)

	req, _ = http.NewRequest("POST", "/api/v1/auth/refresh", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// 验证响应
	s.Equal(http.StatusOK, w.Code)

	var refreshResponse map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &refreshResponse)

	newData := s.payload(refreshResponse)
	s.Contains(newData, "access_token")
	s.Contains(newData, "refresh_token")
	// 轮换的是刷新令牌（一次性使用）；不比访问令牌：同一秒内对新旧刷新令牌
	// 签发的访问令牌 claims 完全一致，字面量相等并不违反契约
	s.NotEqual(refreshToken, newData["refresh_token"])
}

// TestAccountLockAfterFailedAttempts 测试账户锁定机制
func (s *AuthIntegrationSuite) TestAccountLockAfterFailedAttempts() {
	email := "lock_test@example.com"
	password := "Password123!"

	// 先注册用户
	s.createUser(email, password)

	// 阈值跟着配置走，不在测试里叉乘一份数字：默认值属于领域，配置可以改
	threshold := s.effectiveLockoutThreshold()

	// 达到阈值前的每次失败都只返回凭证错误
	for i := 0; i < threshold-1; i++ {
		loginData := map[string]string{
			"email":    email,
			"password": "WrongPassword",
		}
		body, _ := json.Marshal(loginData)

		req, _ := http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)

		s.Equal(http.StatusUnauthorized, w.Code)
	}

	// 第 threshold 次尝试应该返回账户锁定
	loginData := map[string]string{
		"email":    email,
		"password": "WrongPassword",
	}
	body, _ := json.Marshal(loginData)

	req, _ := http.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// 验证账户被锁定
	s.Equal(http.StatusLocked, w.Code)

	var response map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &response)
	s.Equal("AUTH.ACCOUNT_LOCKED", response["code"])
}

// effectiveLockoutThreshold 算出本次运行实际生效的锁定阈值。
//
// 装配层传 0 时应用服务会回退到领域默认值，测试拿同样的规则，
// 避免把“5 次”写进用例后，调低配置就把一个正常行为当成失败。
func (s *AuthIntegrationSuite) effectiveLockoutThreshold() int {
	if s.cfg != nil && s.cfg.Auth.MaxFailedAttempts > 0 {
		return s.cfg.Auth.MaxFailedAttempts
	}

	return user.DefaultMaxFailedAttempts
}

// payload 取出统一响应包裹里的业务数据。
//
// 所有成功响应都由 response.Success/Created 包成 {trace_id,timestamp,code,message,data}，
// 断言直接摸顶层字段只会拿到 nil，看上去像“接口没返字段”而不是“测试读错了层”。
func (s *AuthIntegrationSuite) payload(response map[string]interface{}) map[string]interface{} {
	s.Require().Contains(response, "data", "响应缺少 data 字段：%v", response)

	data, ok := response["data"].(map[string]interface{})
	s.Require().True(ok, "data 不是对象：%v", response["data"])

	return data
}

// createUser 辅助函数：创建测试用户
func (s *AuthIntegrationSuite) createUser(email, password string) {
	registerData := map[string]string{
		"email":    email,
		"password": password,
	}
	body, _ := json.Marshal(registerData)

	req, _ := http.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	s.Equal(http.StatusCreated, w.Code)
}
