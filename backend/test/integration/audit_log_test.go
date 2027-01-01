package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// 审计与活动日志的端到端用例。
//
// 覆盖面是整条链路而不只是查询函数：HTTP 请求 → 领域事件 → 监听器 → 仓储 → 查询端点。
// 监听器在 SetupSuite 里按 cmd/worker 的绑定表挂到了进程内总线，
// 因此“事件被记成日志”这一步与生产同源，不是测试里手搓的替身。

// securityPage 安全事件分页数据（统一响应里的 data 部分）
type securityPage struct {
	Items  []auditlog.AuditLogResponse `json:"items"`
	Total  int64                       `json:"total"`
	Limit  int                         `json:"limit"`
	Offset int                         `json:"offset"`
}

// activityPage 活动记录分页数据
type activityPage struct {
	Items  []auditlog.ActivityLogResponse `json:"items"`
	Total  int64                          `json:"total"`
	Limit  int                            `json:"limit"`
	Offset int                            `json:"offset"`
}

type (
	securityEnvelope struct {
		Code string       `json:"code"`
		Data securityPage `json:"data"`
	}

	activityEnvelope struct {
		Code string       `json:"code"`
		Data activityPage `json:"data"`
	}
)

// getSession 以令牌发起 GET，返回响应录制器；token 为空表示不带 Authorization
func (s *AuthIntegrationSuite) getSession(path, token string) *httptest.ResponseRecorder {
	s.T().Helper()

	req, err := http.NewRequest(http.MethodGet, path, nil)
	s.Require().NoError(err)
	applyClientContext(req)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	return w
}

// postJSON 发送 POST 并返回解包后的 data；状态码非 200 直接失败
func (s *AuthIntegrationSuite) postJSON(path string, payload map[string]string, token string) map[string]any {
	s.T().Helper()

	body, err := json.Marshal(payload)
	s.Require().NoError(err)

	req, err := http.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	applyClientContext(req)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	s.Require().Equal(http.StatusOK, w.Code, "POST %s 响应体：%s", path, w.Body.String())

	var envelope map[string]any
	s.Require().NoError(json.Unmarshal(w.Body.Bytes(), &envelope), "响应体：%s", w.Body.String())

	return s.payload(envelope)
}

// postJSONExpectAny 发送 POST 并要求状态码落在预期集合内（错密码可能是 401，也可能因触发阈值而 423）
func (s *AuthIntegrationSuite) postJSONExpectAny(path string, payload map[string]string, expected ...int) {
	s.T().Helper()

	body, err := json.Marshal(payload)
	s.Require().NoError(err)

	req, err := http.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	applyClientContext(req)

	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	s.Contains(expected, w.Code, "POST %s 响应体：%s", path, w.Body.String())
}

// applyClientContext 给请求带上可解析的来源 IP 与 User-Agent。
//
// 审计与活动日志的记录质量取决于这两个字段，缺了它们就只能验证“条数”，
// 验不了“风控能不能拿到线索”。
func applyClientContext(req *http.Request) {
	req.RemoteAddr = "203.0.113.9:54321"
	req.Header.Set("User-Agent", testUserAgent)
}

// loginAs 登录并返回 access token / refresh token / 用户 ID
func (s *AuthIntegrationSuite) loginAs(email, password string) (string, string, string) {
	s.T().Helper()

	data := s.postJSON("/api/v1/auth/login", map[string]string{
		"email":    email,
		"password": password,
	}, "")
	s.Require().Contains(data, "access_token", "登录未返回令牌：%v", data)

	userID, _ := data["user"].(map[string]any)["id"].(string)
	s.Require().NotEmpty(userID, "登录响应缺少用户 ID：%v", data)

	accessToken, _ := data["access_token"].(string)
	refreshToken, _ := data["refresh_token"].(string)

	return accessToken, refreshToken, userID
}

// listSecurity 查询安全事件并返回分页数据
func (s *AuthIntegrationSuite) listSecurity(token, query string) securityPage {
	s.T().Helper()

	w := s.getSession("/api/v1/auth/security-events"+query, token)
	s.Require().Equal(http.StatusOK, w.Code, "响应体：%s", w.Body.String())

	var env securityEnvelope
	s.Require().NoError(json.Unmarshal(w.Body.Bytes(), &env), "响应体：%s", w.Body.String())
	s.Require().Equal("SUCCESS", env.Code)

	return env.Data
}

// listActivity 查询活动记录并返回分页数据
func (s *AuthIntegrationSuite) listActivity(token, query string) activityPage {
	s.T().Helper()

	w := s.getSession("/api/v1/auth/activity-logs"+query, token)
	s.Require().Equal(http.StatusOK, w.Code, "响应体：%s", w.Body.String())

	var env activityEnvelope
	s.Require().NoError(json.Unmarshal(w.Body.Bytes(), &env), "响应体：%s", w.Body.String())
	s.Require().Equal("SUCCESS", env.Code)

	return env.Data
}

// seedAudit 直接写入若干审计记录，用于构造可预期的分页与过滤数据集
func (s *AuthIntegrationSuite) seedAudit(userID, email string, status audit.Status, action string, occurredAt time.Time) {
	s.T().Helper()

	log := audit.NewFailed(userID, email, action)
	if status == audit.StatusSuccess {
		log = audit.NewSuccess(userID, email, action)
	}
	log.OccurredAt(occurredAt).FromRequest("203.0.113.9", testUserAgent)

	s.Require().NoError(s.auditRepo.Save(context.Background(), log))
}

// testUserAgent 一条能解析出设备/浏览器/操作系统的常见 UA
const testUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// TestSecurityEventsReflectAuthFlow 认证流程真的会在安全事件里留痕。
//
// 这一条同时是缺陷“列表永远为空”的回归测试：曾经 handler 以空 user_id 查询，
// 接口恒返回 200 + 空数组，谁也看不出链路断了。
func (s *AuthIntegrationSuite) TestSecurityEventsReflectAuthFlow() {
	email := "audit_flow@example.com"
	s.createUser(email, "Password123!")

	accessToken, _, userID := s.loginAs(email, "Password123!")

	// 3 次错误密码；阈值以下的失败都应各自留下一条 FAILED 记录
	for i := 0; i < 3; i++ {
		s.postJSONExpectAny("/api/v1/auth/login", map[string]string{
			"email":    email,
			"password": "WrongPassword",
		}, http.StatusUnauthorized, http.StatusLocked)
	}

	// 资料更新目前没有对外端点（批次 7 才补邮箱验证/改密），
	// 走 app/user 的同一条事件发布路径，验证监听器与查询端点对得上
	s.Require().NoError(s.bus.Publish(context.Background(), user.NewUserProfileUpdatedEvent(userID, email)))

	events := s.listSecurity(accessToken, "")

	// 登录成功：一条 SUCCESS，且请求维度落在独立列而非 metadata
	logins := filterItems(events.Items, "user.logged_in")
	s.Require().Len(logins, 1, "登录事件未入审计：%v", events.Items)
	s.Equal("SUCCESS", logins[0].Status)
	s.Equal(userID, logins[0].UserID)
	s.Equal(email, logins[0].Email)
	s.NotEmpty(logins[0].ID)
	s.NotEmpty(logins[0].CreatedAt)

	// 失败次数与配置阈值无关，只与 login_failed 事件数一致
	failures := filterItems(events.Items, "user.login_failed")
	s.Len(failures, 3)
	for _, item := range failures {
		s.Equal("FAILED", item.Status)
		s.NotEmpty(item.IP, "登录失败必须留来源，否则风控拿不到线索")
	}

	updated := filterItems(events.Items, "user.profile_updated")
	s.Require().Len(updated, 1, "资料更新未入审计：%v", events.Items)
	s.Equal("SUCCESS", updated[0].Status)

	// 倒序：最新一条应在最前
	s.assertTrueDescending(events.Items, "安全事件未按时间倒序")
	s.Positive(events.Total)
	s.Equal(20, events.Limit, "未传 limit 时取默认页大小")
}

// assertTrueDescending 逐对比较 created_at（先解析再比，避免不同时区的字面量误导）
func (s *AuthIntegrationSuite) assertTrueDescending(items []auditlog.AuditLogResponse, message string) {
	s.T().Helper()
	s.Require().NotEmpty(items, "%s：结果为空", message)

	var previous time.Time
	for i, item := range items {
		current, err := time.Parse(time.RFC3339, item.CreatedAt)
		s.Require().NoError(err, "created_at 不是 RFC3339：%q", item.CreatedAt)

		if i > 0 {
			s.False(current.After(previous), "%s：%s 晚于 %s", message, current.Format(time.RFC3339), previous.Format(time.RFC3339))
		}
		previous = current
	}
}

// TestActivityLogsTrackUserJourney 活动轨迹覆盖注册、登录、刷新、登出
func (s *AuthIntegrationSuite) TestActivityLogsTrackUserJourney() {
	email := "audit_activity@example.com"
	s.createUser(email, "Password123!")

	accessToken, refreshToken, _ := s.loginAs(email, "Password123!")

	data := s.postJSON("/api/v1/auth/refresh", map[string]string{"refresh_token": refreshToken}, "")
	newAccess, _ := data["access_token"].(string)
	s.NotEmpty(newAccess)

	// 登出走的是新会话的令牌；test.yaml 与默认配置都关闭了 enforce_session_alive，
	// 查询放在登出之后正是为了拿到 logged_out 这条记录
	s.postJSON("/api/v1/auth/logout", map[string]string{}, accessToken)

	records := s.listActivity(accessToken, "")
	for _, action := range []string{"user.registered", "user.logged_in", "user.token_refreshed", "user.logged_out"} {
		s.NotEmpty(filterActivity(records.Items, action), "活动日志缺少 %s：%v", action, records.Items)
	}

	// 活动表只有 4 列，请求维度必须落在 metadata 里
	logins := filterActivity(records.Items, "user.logged_in")
	s.Equal("203.0.113.9", logins[0].Metadata["ip"], "活动记录未带来源 IP")
}

// TestLogQueriesNeverLeakAcrossUsers 换一个账号看不到别人的记录。
//
// 审计里有登录失败与账号锁定，越权读取等于把他人账号的安全态势开放出来。
func (s *AuthIntegrationSuite) TestLogQueriesNeverLeakAcrossUsers() {
	victim := "audit_victim@example.com"
	s.createUser(victim, "Password123!")
	victimAccess, _, victimID := s.loginAs(victim, "Password123!")
	s.postJSONExpectAny("/api/v1/auth/login", map[string]string{
		"email":    victim,
		"password": "WrongPassword",
	}, http.StatusUnauthorized, http.StatusLocked)

	// 先看证：受害者自己查得到这些记录，否则“看不到”可能只是链路根本没写入
	victimEvents := s.listSecurity(victimAccess, "")
	s.Require().NotEmpty(filterItems(victimEvents.Items, "user.login_failed"),
		"受害者的登录失败未入审计：%v", victimEvents.Items)

	site := "audit_attacker@example.com"
	s.createUser(site, "Password123!")
	attackerAccess, _, attackerID := s.loginAs(site, "Password123!")
	s.Require().NotEqual(victimID, attackerID)

	// 查询串里的 user_id/userId 必须被调用者身份覆盖
	env := s.listSecurity(attackerAccess, "?user_id="+victimID+"&userId="+victimID)
	s.NotEmpty(env.Items, "攻击者自己的记录应当可见")
	for _, item := range env.Items {
		s.Equal(attackerID, item.UserID, "越权返回了他人记录：%v", item)
		s.NotEqual(victimID, item.UserID)
	}

	// 活动表不输出 user_id，但 metadata 里会带邮箱，同样不能出现他人线索
	activity := s.listActivity(attackerAccess, "?user_id="+victimID)
	s.NotEmpty(activity.Items, "攻击者自己的活动轨迹应当可见")
	for _, item := range activity.Items {
		s.NotContains(fmt.Sprint(item.Metadata), victim, "活动记录泄露了他人邮箱：%v", item)
		if email, ok := item.Metadata["email"].(string); ok {
			s.Equal(site, email)
		}
	}
}

// TestSecurityEventPaginationAndFilters limit/offset/total 与过滤条件按声明生效
func (s *AuthIntegrationSuite) TestSecurityEventPaginationAndFilters() {
	email := "audit_paging@example.com"
	s.createUser(email, "Password123!")
	accessToken, _, userID := s.loginAs(email, "Password123!")

	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		s.seedAudit(userID, email, audit.StatusSuccess, "TEST.PAGING", base.Add(time.Duration(i)*time.Hour))
	}
	s.seedAudit(userID, email, audit.StatusFailed, "TEST.PAGING", base.Add(5*time.Hour))
	// 早于查询区间的历史记录
	s.seedAudit(userID, email, audit.StatusSuccess, "TEST.PAGING", base.AddDate(-1, 0, 0))

	all := s.listSecurity(accessToken, "?action=TEST.PAGING")
	s.EqualValues(6, all.Total, "total 应为满足条件的全集条数，不受 limit 影响")
	s.Len(all.Items, 6)

	first := s.listSecurity(accessToken, "?action=TEST.PAGING&limit=2")
	s.EqualValues(6, first.Total)
	s.Len(first.Items, 2)
	s.Equal(2, first.Limit)
	s.Equal(0, first.Offset)

	secondPage := s.listSecurity(accessToken, "?action=TEST.PAGING&limit=2&offset=2")
	s.EqualValues(6, secondPage.Total)
	s.Len(secondPage.Items, 2)
	s.NotEqual(first.Items[0].ID, secondPage.Items[0].ID, "翻页出现了重复记录")

	onlyFailed := s.listSecurity(accessToken, "?action=TEST.PAGING&status=FAILED")
	s.EqualValues(1, onlyFailed.Total)
	s.Equal("FAILED", onlyFailed.Items[0].Status)

	// 闭开区间 [from, to)：边界时刻只归属一个区间
	ranged := s.listSecurity(accessToken, fmt.Sprintf("?action=TEST.PAGING&from=%s&to=%s",
		base.Format(time.RFC3339), base.Add(2*time.Hour).Format(time.RFC3339)))
	s.EqualValues(2, ranged.Total, "[from,to) 应含 base 与 base+1h，不含 base+2h")

	// 多值过滤取并集
	multi := s.listSecurity(accessToken, "?action=TEST.PAGING&action=user.logged_in")
	s.EqualValues(7, multi.Total)
}

// TestLogEndpointsRejectInvalidParams 非法参数报 400，而不是被静默吞掉
func (s *AuthIntegrationSuite) TestLogEndpointsRejectInvalidParams() {
	email := "audit_params@example.com"
	s.createUser(email, "Password123!")
	accessToken, _, _ := s.loginAs(email, "Password123!")

	cases := []struct {
		name   string
		path   string
		expect string
	}{
		{"limit 超上限", "/api/v1/auth/security-events?limit=1000", "limit must not exceed 100"},
		{"limit 非数字", "/api/v1/auth/security-events?limit=abc", "must be an integer"},
		{"from 非 RFC3339", "/api/v1/auth/security-events?from=yesterday", "must be an RFC3339 timestamp"},
		{"时间区间反向", "/api/v1/auth/security-events?from=2026-06-02T00:00:00Z&to=2026-06-01T00:00:00Z", "from must not be later than to"},
		{"状态非法", "/api/v1/auth/security-events?status=MAYBE", "status must be SUCCESS or FAILED"},
		{"活动端点拒绝 status 过滤", "/api/v1/auth/activity-logs?status=FAILED", "not supported on activity logs"},
		{"活动端点同样校验", "/api/v1/auth/activity-logs?limit=0&action=", ""},
		// 负偏移与越界同口径：领域层不静默 clamp，客户端参数错误必须显式拿到 400
		{"负偏移报错", "/api/v1/auth/activity-logs?offset=-1", "offset must not be negative"},
	}

	for _, tc := range cases {
		w := s.getSession(tc.path, accessToken)

		// limit=0 属于“可归一化”的缺失输入，负偏移与其余非法值必须显式报错
		if tc.expect == "" {
			s.Equal(http.StatusOK, w.Code, "%s 响应体：%s", tc.name, w.Body.String())
			continue
		}

		s.Equal(http.StatusBadRequest, w.Code, "%s 响应体：%s", tc.name, w.Body.String())
		s.Contains(w.Body.String(), "SYSTEM.INVALID_REQUEST", tc.name)
		s.Contains(w.Body.String(), tc.expect, tc.name)
	}
}

// TestLogEndpointsRequireAuthentication 未认证拿不到任何安全事件
func (s *AuthIntegrationSuite) TestLogEndpointsRequireAuthentication() {
	for _, path := range []string{"/api/v1/auth/security-events", "/api/v1/auth/activity-logs"} {
		w := s.getSession(path, "")
		s.Equal(http.StatusUnauthorized, w.Code, "%s 未鉴权却返回了 %d：%s", path, w.Code, w.Body.String())

		w = s.getSession(path, "not-a-token")
		s.Equal(http.StatusUnauthorized, w.Code, "%s 容忍了伪造令牌", path)
	}
}

// TestLogResponsesCarryNoTokens 两个端点的响应里不得出现令牌明文。
//
// 批次 4 已把写入侧的令牌泄露面关掉；这条断言把它钉在 HTTP 边界上，
// 防止将来有人把 refresh_token 塞进事件载荷当“上下文”。
func (s *AuthIntegrationSuite) TestLogResponsesCarryNoTokens() {
	email := "audit_token@example.com"
	s.createUser(email, "Password123!")
	accessToken, refreshToken, _ := s.loginAs(email, "Password123!")
	s.postJSON("/api/v1/auth/refresh", map[string]string{"refresh_token": refreshToken}, "")

	for _, raw := range []string{
		s.getSession("/api/v1/auth/security-events", accessToken).Body.String(),
		s.getSession("/api/v1/auth/activity-logs", accessToken).Body.String(),
	} {
		s.NotContains(raw, "eyJ", "响应里出现了 JWT 明文")
		s.NotContains(raw, accessToken)
		s.NotContains(raw, refreshToken)
		s.NotContains(raw, `"refresh_token"`)
	}
}

// filterItems 按 action 取子集
func filterItems(items []auditlog.AuditLogResponse, action string) []auditlog.AuditLogResponse {
	matched := make([]auditlog.AuditLogResponse, 0, len(items))
	for _, item := range items {
		if item.Action == action {
			matched = append(matched, item)
		}
	}

	return matched
}

// filterActivity 按 action 取活动记录子集
func filterActivity(items []auditlog.ActivityLogResponse, action string) []auditlog.ActivityLogResponse {
	matched := make([]auditlog.ActivityLogResponse, 0, len(items))
	for _, item := range items {
		if item.Action == action {
			matched = append(matched, item)
		}
	}

	return matched
}

// TestActivityRetentionDeleteBefore 保留期清理的真库行为。
//
// 单元层只能验循环协议，分批 SQL 的正确性（PG 不支持 DELETE...LIMIT，
// 靠主键 IN 子查询切批）必须在真库上钉住：老数据按水位删除、新数据保留、
// limit 小于存量时只删一批、非法 limit 报错不删全表。
func (s *AuthIntegrationSuite) TestActivityRetentionDeleteBefore() {
	ctx := context.Background()
	userID := "retention-user-" + time.Now().Format("150405.000")

	insert := func(ageDays int, action string) {
		log := &activity.ActivityLog{
			UserID:    userID,
			Action:    action,
			Metadata:  activity.Metadata{},
			CreatedAt: time.Now().AddDate(0, 0, -ageDays),
		}
		s.Require().NoError(s.activityRepo.Save(ctx, log))
	}

	// 120 天前的两条过期，10 天前的一条在线
	insert(120, "auth.login")
	insert(120, "auth.logout")
	insert(10, "auth.login")

	// limit=1 只许删一批：水位之上留一条，剩余两条不受影响
	deleted, err := s.activityRepo.DeleteBefore(ctx, time.Now().AddDate(0, 0, -90), 1)
	s.Require().NoError(err)
	s.Assert().Equal(int64(1), deleted, "单批必须尊重 limit 上限")

	// 继续清理直至删净，循环退出条件是"某批不满额"
	total := deleted
	for {
		deleted, err = s.activityRepo.DeleteBefore(ctx, time.Now().AddDate(0, 0, -90), 1000)
		s.Require().NoError(err)
		total += deleted
		if deleted < 1000 {
			break
		}
	}
	s.Assert().Equal(int64(2), total, "90 天水位之前的记录必须全部删除")

	// 保留期内的记录一行都不能少
	logs, n, err := s.activityRepo.List(ctx, activity.Query{UserID: userID})
	s.Require().NoError(err)
	s.Assert().Equal(int64(1), n)
	s.Assert().Equal("auth.login", logs[0].Action)

	// 非法 limit 必须显式报错，而不是当成"不限"清掉全表
	_, err = s.activityRepo.DeleteBefore(ctx, time.Now(), 0)
	s.Assert().Error(err, "limit<=0 不得静默演化为全表删除")
}
