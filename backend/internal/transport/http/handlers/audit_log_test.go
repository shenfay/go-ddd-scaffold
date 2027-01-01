package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// HTTP 层测试只覆盖处理器自身的职责：参数解析、身份来源、错误映射与响应形状。
// 鉴权本身由 JWTAuthMiddleware 负责，这里用一个注入 user_id 的桩中间件替代。

// stubAuditRepo 记录最后一次查询条件的审计仓储桩
type stubAuditRepo struct {
	logs      []*audit.AuditLog
	total     int64
	lastQuery audit.Query
}

func (r *stubAuditRepo) Save(context.Context, *audit.AuditLog) error { return nil }

func (r *stubAuditRepo) List(_ context.Context, q audit.Query) ([]*audit.AuditLog, int64, error) {
	r.lastQuery = q
	return r.logs, r.total, nil
}

// stubActivityRepo 活动仓储桩
type stubActivityRepo struct {
	logs      []*activity.ActivityLog
	total     int64
	lastQuery activity.Query
	calls     int
}

func (r *stubActivityRepo) Save(context.Context, *activity.ActivityLog) error { return nil }

func (r *stubActivityRepo) List(_ context.Context, q activity.Query) ([]*activity.ActivityLog, int64, error) {
	r.lastQuery = q
	r.calls++
	return r.logs, r.total, nil
}

func (r *stubActivityRepo) DeleteBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

// serveAuditRequest 以指定身份发起一次查询，返回响应录制器
func serveAuditRequest(t *testing.T, h *AuditLogHandler, target, userID string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	// ErrorHandling 必须在链上：response.Error 只写 c.Error，状态码与响应体由它渲染
	engine.Use(middleware.ErrorHandling())

	group := engine.Group("/api/v1/auth")
	group.Use(func(c *gin.Context) {
		if userID != "" {
			c.Set(middleware.CtxKeyUserID, userID)
		}
		c.Next()
	})
	group.GET("/security-events", h.ListSecurityEvents)
	group.GET("/activity-logs", h.ListActivityLogs)

	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	return rec
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorEnvelope {
	t.Helper()

	var env errorEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), "响应体：%s", rec.Body.String())
	return env
}

// errorEnvelope 与 middleware.ErrorResponse 对应的测试视角结构
type errorEnvelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// securityEnvelope 成功响应结构
type securityEnvelope struct {
	Code string `json:"code"`
	Data struct {
		Items  []auditlog.AuditLogResponse `json:"items"`
		Total  int64                       `json:"total"`
		Limit  int                         `json:"limit"`
		Offset int                         `json:"offset"`
	} `json:"data"`
}

// TestSecurityEventsRejectsOversizedLimit 超上限必须报 400，而不是静默返回前 100 条。
//
// 静默截断会让调用方把"少返回"当成"总量就这么多"，据此算出的总页数不可信。
func TestSecurityEventsRejectsOversizedLimit(t *testing.T) {
	repo := &stubAuditRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events?limit=1000", "u1")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	env := decodeError(t, rec)
	assert.Equal(t, "SYSTEM.INVALID_REQUEST", env.Code)
	assert.Contains(t, env.Message, "must not exceed 100")
}

// TestSecurityEventsRejectsMalformedParams 非数字与非法时间一律 400。
//
// 原实现用 utils.ToInt，limit=abc 会被静默当作 0 从而返回默认分页，
// 客户端拼错参数名时看起来"一切正常"，问题只能靠人工对数才能发现。
func TestSecurityEventsRejectsMalformedParams(t *testing.T) {
	h := NewAuditLogHandler(auditlog.NewQueryService(&stubAuditRepo{}, &stubActivityRepo{}))

	cases := []struct {
		name   string
		target string
		expect string
	}{
		{"limit 非数字", "/api/v1/auth/security-events?limit=abc", "limit"},
		{"offset 非数字", "/api/v1/auth/security-events?offset=1.5", "offset"},
		{"from 非时间", "/api/v1/auth/security-events?from=yesterday", "from"},
		{"只给日期不合声明", "/api/v1/auth/security-events?from=2027-01-01", "from"},
		{"to 非时间", "/api/v1/auth/security-events?to=abc123", "to"},
		{"时间区间反向", "/api/v1/auth/security-events?from=2027-01-02T00:00:00Z&to=2027-01-01T00:00:00Z", "from must not be later than to"},
		{"状态非法", "/api/v1/auth/security-events?status=MAYBE", "status must be SUCCESS or FAILED"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveAuditRequest(t, h, tc.target, "u1")

			require.Equal(t, http.StatusBadRequest, rec.Code, "响应体：%s", rec.Body.String())
			assert.Contains(t, decodeError(t, rec).Message, tc.expect)
		})
	}
}

// TestSecurityEventsIdentityOverridesQueryParams 客户端传的用户标识不能决定查询范围。
//
// 路径与查询串里都没有 userId 参数，这里额外塞一个，验证它被忽略：
// 审计记录含登录失败与账号锁定，能指定他人 ID 就等于开放越权读取。
func TestSecurityEventsIdentityOverridesQueryParams(t *testing.T) {
	repo := &stubAuditRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events?user_id=victim&userId=victim", "me")
	require.Equal(t, http.StatusOK, rec.Code)

	assert.Equal(t, "me", repo.lastQuery.UserID)
	assert.NotContains(t, repo.lastQuery.UserID, "victim")
}

// TestSecurityEventsEchoesFilters 过滤条件按原意落到查询上
func TestSecurityEventsEchoesFilters(t *testing.T) {
	repo := &stubAuditRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	from := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	target := "/api/v1/auth/security-events?status=FAILED&limit=5&offset=10&from=2027-01-01T00:00:00Z&action=USER.LOGIN&action=USER.LOGOUT"
	rec := serveAuditRequest(t, h, target, "me")
	require.Equal(t, http.StatusOK, rec.Code)

	assert.Equal(t, audit.StatusFailed, repo.lastQuery.Status)
	assert.Equal(t, []string{"USER.LOGIN", "USER.LOGOUT"}, repo.lastQuery.Actions)
	assert.Equal(t, 5, repo.lastQuery.Page.Limit)
	assert.Equal(t, 10, repo.lastQuery.Page.Offset)
	assert.True(t, repo.lastQuery.TimeRange.From.Equal(from))
	assert.True(t, repo.lastQuery.TimeRange.To.IsZero(), "未传 to 表示不设上界")
}

// TestSecurityEventsEmptyResultShape 空结果集仍返回 total 与空数组，而不是 null
func TestSecurityEventsEmptyResultShape(t *testing.T) {
	h := NewAuditLogHandler(auditlog.NewQueryService(&stubAuditRepo{}, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events", "u1")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"items":[]`)

	var env securityEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, int64(0), env.Data.Total)
	assert.Empty(t, env.Data.Items)
}

// TestSecurityEventsResponseBodyShape 成功响应把分页元信息与记录一起返回
func TestSecurityEventsResponseBodyShape(t *testing.T) {
	record := audit.NewSuccess("u1", "a@b.com", "USER.LOGIN").
		FromRequest("203.0.113.9", "Mozilla/5.0 (Macintosh; Intel Mac OS X) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36").
		OccurredAt(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
	repo := &stubAuditRepo{logs: []*audit.AuditLog{record}, total: 42}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events?limit=2", "u1")
	require.Equal(t, http.StatusOK, rec.Code)

	var env securityEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.Equal(t, int64(42), env.Data.Total)
	assert.Equal(t, 2, env.Data.Limit)
	require.Len(t, env.Data.Items, 1)

	item := env.Data.Items[0]
	assert.Equal(t, record.ID, item.ID)
	assert.Equal(t, "SUCCESS", item.Status)
	assert.Equal(t, "desktop", item.Device)
}

// TestSecurityEventsNeverExposeTokens 审计响应里不得出现令牌明文。
//
// 会话驱逐事件的元数据只放 session ID（可回显、非凭证）；
// 这条断言把该约束钉在 HTTP 边界上，防止将来有人把令牌塞进事件载荷。
func TestSecurityEventsNeverExposeTokens(t *testing.T) {
	record := audit.NewFailed("u1", "a@b.com", "USER.DEVICE_SESSIONS.EVICTED").
		WithMetadata("revoked_session_ids", []string{"sid-1", "sid-2"})
	repo := &stubAuditRepo{logs: []*audit.AuditLog{record}, total: 1}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events", "u1")
	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.Contains(t, body, "sid-1", "会话 ID 属于可回显信息")
	assert.NotContains(t, body, `refresh_token`)
	assert.NotContains(t, body, `access_token`)
	assert.NotContains(t, body, "eyJ")
}

// TestListActivityLogsServesCallerOnly 活动轨迹同样只按上下文身份查询
func TestListActivityLogsServesCallerOnly(t *testing.T) {
	repo := &stubActivityRepo{
		logs: []*activity.ActivityLog{
			activity.New("me", "USER.LOGIN").WithMetadata("ip", "203.0.113.9"),
		},
		total: 1,
	}
	h := NewAuditLogHandler(auditlog.NewQueryService(&stubAuditRepo{}, repo))

	rec := serveAuditRequest(t, h, "/api/v1/auth/activity-logs?user_id=victim", "me")
	require.Equal(t, http.StatusOK, rec.Code)

	assert.Equal(t, "me", repo.lastQuery.UserID)
	assert.Contains(t, rec.Body.String(), "USER.LOGIN")
}

// TestActivityLogsRejectStatusFilter activity-logs 上没有 status 维度，传入即 400。
//
// 静默忽略会让前端以为过滤已生效，与本批"越界显式报错而非悄悄降级"的契约相左。
func TestActivityLogsRejectStatusFilter(t *testing.T) {
	repo := &stubActivityRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(&stubAuditRepo{}, repo))

	rec := serveAuditRequest(t, h, "/api/v1/auth/activity-logs?status=FAILED", "me")

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	env := decodeError(t, rec)
	assert.Equal(t, "SYSTEM.INVALID_REQUEST", env.Code)
	assert.Contains(t, env.Message, "not supported on activity logs")
	assert.Zero(t, repo.calls, "非法参数不应打到仓储")
}

// TestSecurityEventsMissingIdentityReturns500 上下文取不到身份属于装配缺陷：
// 路由排在鉴权之后，能空到这里只可能是接线漏了——报 400 会把排障方向
// 引向"客户端参数哪里写错了"的死胡同，与 SetUserRole 已确立的 500 口径合流。
func TestSecurityEventsMissingIdentityReturns500(t *testing.T) {
	repo := &stubAuditRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(repo, &stubActivityRepo{}))

	rec := serveAuditRequest(t, h, "/api/v1/auth/security-events", "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	env := decodeError(t, rec)
	assert.Equal(t, "SYSTEM.INTERNAL_ERROR", env.Code)
}

// TestActivityLogsMissingIdentityReturns500 活动轨迹与 security-events
// 共用 toAssemblyAppError，两端不能各自翻译出不同的状态码。
func TestActivityLogsMissingIdentityReturns500(t *testing.T) {
	repo := &stubActivityRepo{}
	h := NewAuditLogHandler(auditlog.NewQueryService(&stubAuditRepo{}, repo))

	rec := serveAuditRequest(t, h, "/api/v1/auth/activity-logs", "")

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	env := decodeError(t, rec)
	assert.Equal(t, "SYSTEM.INTERNAL_ERROR", env.Code)
	assert.Zero(t, repo.calls, "身份缺失不应打到仓储")
}

// TestToConditionAppError 钉住"每个查询条件哨兵都有 400 出口"。
//
// 漏一个 case 不会编译失败，只会在生产上把客户端的参数错误报成 500——
// 这张表就是那层保护网：新增哨兵时必须同步登记，测试先于用户发现缺口。
func TestToConditionAppError(t *testing.T) {
	cases := []struct {
		name    string
		in      error
		wantMsg string
	}{
		{"limit 越界", shared.ErrPageLimitExceeded, "limit must not exceed 100"},
		{"offset 越界", shared.ErrPageOffsetExceeded, "offset must not exceed 10000"},
		{"offset 为负", shared.ErrPageOffsetNegative, "offset must not be negative"},
		{"时间区间反向", shared.ErrTimeRangeInverted, "from must not be later than to"},
		{"过滤项超限", shared.ErrTooManyFilters, "at most 20 action filters are allowed"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := toConditionAppError(tc.in)
			require.True(t, ok, "哨兵未登记会被透传成 500")

			appErr, isApp := got.(*appErrors.AppError)
			require.True(t, isApp)
			assert.Equal(t, http.StatusBadRequest, appErr.HTTPStatus)
			assert.Equal(t, tc.wantMsg, appErr.Message)
		})
	}

	_, ok := toConditionAppError(errors.New("unrelated"))
	assert.False(t, ok, "无关错误必须交回调用方处理自己的专属映射")
}
