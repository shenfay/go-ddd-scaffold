package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// 最小 RBAC 的端到端用例。
//
// 这批断言刻意跨过所有桩件：真令牌 → JWT 中间件 → RequireAdmin 实时回查 role 列 →
// 应用服务 → gorm 仓储 → Postgres。角色一旦被写进 JWT 快照，下面的降级用例就会假绿，
// 而生产里被降权的管理员其实还能继续用 admin 接口。

// adminUserSummary 管理端列表里的用户摘要
type adminUserSummary struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	Role          string `json:"role"`
	EmailVerified bool   `json:"email_verified"`
	Locked        bool   `json:"locked"`
	CreatedAt     string `json:"created_at"`
}

// adminUserPage 管理端用户分页数据
type adminUserPage struct {
	Items  []adminUserSummary `json:"items"`
	Total  int64              `json:"total"`
	Limit  int                `json:"limit"`
	Offset int                `json:"offset"`
}

// grantAdmin 直接把账号的 role 列改成 admin，模拟运维通过受控 SQL 建立首个管理员。
//
// 模板项目刻意没有 bootstrap_admin_email 这类配置：那等于"谁先抢到那个邮箱注册谁就是管理员"，
// 是一条提权路径。测试因此也必须走"库外改列"这条真实运维动作，顺带证明 role 列可读可写。
func (s *AuthIntegrationSuite) grantAdmin(userID string) {
	s.T().Helper()

	result := s.db.Exec("UPDATE users SET role = ? WHERE id = ?", user.RoleAdmin.String(), userID)
	s.Require().NoError(result.Error)
	s.Require().EqualValues(1, result.RowsAffected, "提权未命中任何行，role 列或用户 ID 有问题")
}

// requestAdmin 向管理端发一次带令牌的请求，返回响应录制器
func (s *AuthIntegrationSuite) requestAdmin(method, path, body, token string) *httptest.ResponseRecorder {
	s.T().Helper()

	req, err := http.NewRequest(method, path, strings.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	applyClientContext(req)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	return w
}

// listAdminUsers 查询管理端用户列表，返回状态码与解包后的分页（非 200 时分页为零值）
func (s *AuthIntegrationSuite) listAdminUsers(token, query string) (int, adminUserPage) {
	s.T().Helper()

	w := s.requestAdmin(http.MethodGet, "/api/v1/admin/users"+query, "", token)

	var env struct {
		Code string        `json:"code"`
		Data adminUserPage `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)

	return w.Code, env.Data
}

// setUserRole 调角色接口，返回状态码与响应体
func (s *AuthIntegrationSuite) setUserRole(targetID, role, token string) (int, string) {
	s.T().Helper()

	w := s.requestAdmin(http.MethodPatch, "/api/v1/admin/users/"+targetID+"/role",
		fmt.Sprintf(`{"role":%q}`, role), token)

	return w.Code, w.Body.String()
}

// TestAdminRoutesRejectNonAdmin 普通用户拿不到任何管理端能力。
//
// 五个端点逐个试：漏挂一处中间件就是一个静默的越权面，只验一条不足以暴露这类装配缺口。
func (s *AuthIntegrationSuite) TestAdminRoutesRejectNonAdmin() {
	email := "rbac_plain@example.com"
	s.createUser(email, "Password123!")
	plainToken, _, _ := s.loginAs(email, "Password123!")

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"用户列表", http.MethodGet, "/api/v1/admin/users", ""},
		{"按角色过滤", http.MethodGet, "/api/v1/admin/users?role=admin", ""},
		{"建号", http.MethodPost, "/api/v1/admin/users", `{"email":"injected@example.com","password":"Password123!"}`},
		{"改角色", http.MethodPatch, "/api/v1/admin/users/some-user/role", `{"role":"admin"}`},
		{"跨用户安全事件", http.MethodGet, "/api/v1/admin/security-events", ""},
		{"跨用户活动轨迹", http.MethodGet, "/api/v1/admin/activity-logs", ""},
	}

	for _, tc := range cases {
		w := s.requestAdmin(tc.method, tc.path, tc.body, plainToken)
		s.Equal(http.StatusForbidden, w.Code, "%s 被放行了：%s", tc.name, w.Body.String())
		s.Contains(w.Body.String(), "SYSTEM.FORBIDDEN", tc.name)
	}

	// 拒绝必须是真的没执行：被注入的账号不能落在库里
	var count int64
	s.Require().NoError(s.db.Table("users").Where("email = ?", "injected@example.com").Count(&count).Error)
	s.Zero(count, "越权的建号请求竟然写入了数据")
}

// TestAdminRoutesRequireAuthentication 无令牌与伪造令牌一律 401。
//
// 必须是 401 而不是 403：客户端要靠它区分"重新登录"与"权限不足"，
// 混为一谈会把一次令牌过期提示成"你没资格"。
func (s *AuthIntegrationSuite) TestAdminRoutesRequireAuthentication() {
	for _, path := range []string{
		"/api/v1/admin/users",
		"/api/v1/admin/security-events",
		"/api/v1/admin/activity-logs",
	} {
		w := s.requestAdmin(http.MethodGet, path, "", "")
		s.Equal(http.StatusUnauthorized, w.Code, "%s 未鉴权却返回 %d：%s", path, w.Code, w.Body.String())

		w = s.requestAdmin(http.MethodGet, path, "", "not-a-token")
		s.Equal(http.StatusUnauthorized, w.Code, "%s 容忍了伪造令牌", path)
	}
}

// TestAdminPromoteFlow 提权链路端到端可用，并在审计里留下可回溯的执行者。
func (s *AuthIntegrationSuite) TestAdminPromoteFlow() {
	adminEmail := "rbac_admin@example.com"
	targetEmail := "rbac_target@example.com"

	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	adminToken, _, _ := s.loginAs(adminEmail, "Password123!")

	s.createUser(targetEmail, "Password123!")
	targetToken, _, targetID := s.loginAs(targetEmail, "Password123!")

	code, page := s.listAdminUsers(adminToken, "")
	s.Require().Equal(http.StatusOK, code, "管理员取列表失败")
	s.EqualValues(2, page.Total)
	s.Equal(20, page.Limit, "未传 limit 时取领域默认页大小")

	// 按角色过滤确实下到了 SQL
	code, admins := s.listAdminUsers(adminToken, "?role=admin")
	s.Require().Equal(http.StatusOK, code)
	s.Require().Len(admins.Items, 1)
	s.Equal(adminID, admins.Items[0].ID)

	code, body := s.setUserRole(targetID, "ADMIN", adminToken)
	s.Require().Equal(http.StatusOK, code, "提权失败：%s", body)

	// 列表反映新角色，说明 role 列的写入与读出走的是同一条映射
	_, after := s.listAdminUsers(adminToken, "?role=Admin")
	s.EqualValues(2, after.Total, "提权后按 admin 过滤仍只有一人")

	// 被提权者自己能在安全事件里看到这件事，且能回答"是谁提的权"
	records := s.listSecurity(targetToken, "?action=user.role_changed")
	changes := filterItems(records.Items, "user.role_changed")
	s.Require().Len(changes, 1, "角色变更未入审计：%v", records.Items)
	s.Equal("SUCCESS", changes[0].Status)
	s.Equal(targetID, changes[0].UserID, "记录主体应是被变更的用户")
	s.Equal(adminID, fmt.Sprint(changes[0].Metadata["actor_id"]), "审计必须能回溯执行者")
	s.Equal(user.RoleUser.String(), fmt.Sprint(changes[0].Metadata["from"]))
	s.Equal(user.RoleAdmin.String(), fmt.Sprint(changes[0].Metadata["to"]))
	s.NotEmpty(changes[0].CreatedAt)
}

// TestAdminCannotDemoteLastAdmin 唯一管理员降级自己被拒，且是 409 而不是 500。
//
// 这条死局不可逆：模板项目没有自助提权入口，真降下去只能靠裸 SQL 恢复。
func (s *AuthIntegrationSuite) TestAdminCannotDemoteLastAdmin() {
	email := "rbac_only@example.com"
	s.createUser(email, "Password123!")
	_, _, userID := s.loginAs(email, "Password123!")
	s.grantAdmin(userID)
	token, _, _ := s.loginAs(email, "Password123!")

	code, body := s.setUserRole(userID, "user", token)
	s.Equal(http.StatusConflict, code, "最后一个管理员竟然被降了：%s", body)
	s.Contains(body, "SYSTEM.CONFLICT")

	// 数据必须没动
	var role string
	s.Require().NoError(s.db.Table("users").Where("id = ?", userID).Pluck("role", &role).Error)
	s.Equal(user.RoleAdmin.String(), role)

	// 再提权一人后，降级应当放行
	peerEmail := "rbac_peer@example.com"
	s.createUser(peerEmail, "Password123!")
	_, _, peerID := s.loginAs(peerEmail, "Password123!")

	code, body = s.setUserRole(peerID, "admin", token)
	s.Require().Equal(http.StatusOK, code, "提权第二人失败：%s", body)

	code, body = s.setUserRole(userID, "user", token)
	s.Equal(http.StatusOK, code, "仍有其他管理员时不该拦住降级：%s", body)
}

// TestAdminRoleChangeIsIdempotent 重复设为同一角色不落库也不留第二条审计。
//
// 若幂等重试也发事件，"谁在什么时候把谁提成了管理员"会被复制成多条，
// 取证时分不清哪一次才是真的提权。
func (s *AuthIntegrationSuite) TestAdminRoleChangeIsIdempotent() {
	adminEmail := "rbac_ident_admin@example.com"
	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	token, _, _ := s.loginAs(adminEmail, "Password123!")

	code, body := s.setUserRole(adminID, "admin", token)
	s.Require().Equal(http.StatusOK, code, body)

	records := s.listSecurity(token, "?action=user.role_changed")
	s.Empty(records.Items, "同角色变更竟然写了审计：%v", records.Items)
}

// TestAdminRejectsInvalidParams 非法角色与缺字段一律 400。
//
// 报 500 会把客户端引向"服务坏了"，而真正要改的是那个 role 字符串；
// 缺 role 也不能当成"不设角色"默默放过，那会让一次漏传变成隐式的全量重置。
func (s *AuthIntegrationSuite) TestAdminRejectsInvalidParams() {
	adminEmail := "rbac_invalid@example.com"
	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	token, _, _ := s.loginAs(adminEmail, "Password123!")

	code, body := s.setUserRole(adminID, "root", token)
	s.Equal(http.StatusBadRequest, code, body)
	s.Contains(body, "ROLE_INVALID")

	code, _ = s.listAdminUsers(token, "?role=superuser")
	s.Equal(http.StatusBadRequest, code)

	w := s.requestAdmin(http.MethodPatch, "/api/v1/admin/users/"+adminID+"/role", `{}`, token)
	s.Equal(http.StatusBadRequest, w.Code, w.Body.String())

	// 目标不存在是 404，不是 403：越权与不存在要能分开
	code, _ = s.setUserRole("does-not-exist", "admin", token)
	s.Equal(http.StatusNotFound, code)
}

// TestAdminCrossUserLogQueryIsNotOverridden 管理员按 user_id 检索他人记录确实生效。
//
// 批次 5 的注释曾写"查询层已支持 UserID 可选，无需改动"，与事实不符：
// 自持查询会把 UserID 覆写成调用者。本批为此单独加了 *ForAdmin 方法，
// 这条用例就是钉住"管理员侧不覆写、自持侧仍覆写"这一对相反行为。
func (s *AuthIntegrationSuite) TestAdminCrossUserLogQueryIsNotOverridden() {
	adminEmail := "rbac_query_admin@example.com"
	victimEmail := "rbac_victim@example.com"

	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	adminToken, _, _ := s.loginAs(adminEmail, "Password123!")

	s.createUser(victimEmail, "Password123!")
	_, _, victimID := s.loginAs(victimEmail, "Password123!")
	s.postJSONExpectAny("/api/v1/auth/login", map[string]string{
		"email":    victimEmail,
		"password": "WrongPassword",
	}, http.StatusUnauthorized, http.StatusLocked)

	// 先看证链路本身有写入，否则"查不到"和"没记录"分不清
	own := s.listSecurity(adminToken, "")
	s.NotEmpty(own.Items, "审计链路本身没写入，后面的断言就没有意义")

	targeted := s.listSecurityOn("/api/v1/admin/security-events", adminToken, "?user_id="+victimID)
	s.NotEmpty(targeted.Items, "管理员按 user_id 检索不到他人记录")
	for _, item := range targeted.Items {
		s.Equal(victimID, item.UserID, "管理员查询被错误覆写成了调用者身份：%v", item)
	}

	// 不带 user_id 即全库检索，两人的记录都要能看到
	broad := s.listSecurityOn("/api/v1/admin/security-events", adminToken, "")
	s.Contains(userIDsOf(broad.Items), adminID)
	s.Contains(userIDsOf(broad.Items), victimID)

	// 活动轨迹同样开放跨用户
	activity := s.listActivityOn("/api/v1/admin/activity-logs", adminToken, "?user_id="+victimID)
	s.Require().NotEmpty(activity.Items, "管理员活动查询为空")
	for _, item := range activity.Items {
		if email, ok := item.Metadata["email"].(string); ok {
			s.Equal(victimEmail, email, "按 user_id 过滤后返回了他人邮箱：%v", item)
		}
	}
}

// TestUnknownEmailLoginLeavesAuditTrail 对不存在邮箱的爆破有迹可循。
//
// 对外仍是统一的凭证错误，但审计侧必须留下 reason=unknown_email 的记录：
// 攻击面探测的证据若只落在 metric 计数里，事后无从回溯是哪个 IP 在枚举哪些邮箱。
func (s *AuthIntegrationSuite) TestUnknownEmailLoginLeavesAuditTrail() {
	adminEmail := "rbac_blast_admin@example.com"
	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	adminToken, _, _ := s.loginAs(adminEmail, "Password123!")

	for _, guess := range []string{"nobody-1@example.com", "nobody-2@example.com", "Nobody-3@Example.com"} {
		s.postJSONExpectAny("/api/v1/auth/login", map[string]string{
			"email":    guess,
			"password": "Password123!",
		}, http.StatusUnauthorized)
	}

	records := s.listSecurityOn("/api/v1/admin/security-events", adminToken, "?action=user.login_failed")
	var unknown []auditlog.AuditLogResponse
	for _, item := range records.Items {
		if fmt.Sprint(item.Metadata["reason"]) == user.LoginFailedReasonUnknownEmail {
			unknown = append(unknown, item)
		}
	}
	s.Len(unknown, 3, "未知邮箱的爆破未全部入审计：%v", records.Items)

	for _, item := range unknown {
		s.Equal("FAILED", item.Status)
		s.Empty(item.UserID, "账号不存在时不该伪造用户身份")
		s.NotEmpty(item.IP, "爆破记录必须带来源 IP")
	}

	// 这些记录不属于任何已存在的账号，不得混进任何人的自持视图
	own := s.listSecurity(adminToken, "?action=user.login_failed")
	for _, item := range own.Items {
		s.NotEqual(user.LoginFailedReasonUnknownEmail, fmt.Sprint(item.Metadata["reason"]),
			"未命中的爆破尝试串进了管理员自己的自持视图：%v", item)
	}
}

// TestAdminMayReadOtherUserProfile 管理员可代查他人资料，普通用户仍被拦。
//
// RequireOwnResource 升级为 self-or-admin 后必须正反都测：只测"拦得住"而测不出
// "放行得了"，中间件写反成一律拒绝同样能全绿。
func (s *AuthIntegrationSuite) TestAdminMayReadOtherUserProfile() {
	adminEmail := "rbac_profile_admin@example.com"
	otherEmail := "rbac_profile_other@example.com"

	s.createUser(adminEmail, "Password123!")
	_, _, adminID := s.loginAs(adminEmail, "Password123!")
	s.grantAdmin(adminID)
	adminToken, _, _ := s.loginAs(adminEmail, "Password123!")

	s.createUser(otherEmail, "Password123!")
	otherToken, _, otherID := s.loginAs(otherEmail, "Password123!")
	s.Require().NotEqual(adminID, otherID)

	w := s.getSession("/api/v1/users/"+otherID, adminToken)
	s.Equal(http.StatusOK, w.Code, "管理员代查被拦：%s", w.Body.String())

	// 普通用户读他人仍是 403，不能被"管理员例外"顺带放开
	w = s.getSession("/api/v1/users/"+adminID, otherToken)
	s.Equal(http.StatusForbidden, w.Code, "越权读他人资料被放行：%s", w.Body.String())

	// 自持访问照常可用
	w = s.getSession("/api/v1/users/"+otherID, otherToken)
	s.Equal(http.StatusOK, w.Code, "自持访问被角色改造带坏了：%s", w.Body.String())
}

// userIDsOf 收集记录里的 user_id，便于用 Contains 断言
func userIDsOf(items []auditlog.AuditLogResponse) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.UserID)
	}

	return ids
}

// listSecurityOn 在指定端点查询安全事件（自持端点与 admin 端点共用解析）
func (s *AuthIntegrationSuite) listSecurityOn(path, token, query string) securityPage {
	s.T().Helper()

	w := s.getSession(path+query, token)
	s.Require().Equal(http.StatusOK, w.Code, "响应体：%s", w.Body.String())

	var env securityEnvelope
	s.Require().NoError(json.Unmarshal(w.Body.Bytes(), &env), "响应体：%s", w.Body.String())
	s.Require().Equal("SUCCESS", env.Code)

	return env.Data
}

// listActivityOn 在指定端点查询活动轨迹
func (s *AuthIntegrationSuite) listActivityOn(path, token, query string) activityPage {
	s.T().Helper()

	w := s.getSession(path+query, token)
	s.Require().Equal(http.StatusOK, w.Code, "响应体：%s", w.Body.String())

	var env activityEnvelope
	s.Require().NoError(json.Unmarshal(w.Body.Bytes(), &env), "响应体：%s", w.Body.String())
	s.Require().Equal("SUCCESS", env.Code)

	return env.Data
}
