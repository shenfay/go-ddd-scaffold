package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/response"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
)

// AuditLogHandler 审计与活动日志的查询处理器。
//
// 只依赖应用服务，与 AuthHandler 同一约定：transport 不直接持有仓储端口，
// 否则"谁能看到哪些记录"这条规则会被绕过。查询主体身份一律取自鉴权中间件写入的
// user_id，不接受客户端指定 userId——审计记录里含登录失败与账号锁定，
// 允许指定他人 ID 等于开放账号安全态势的越权读取。
type AuditLogHandler struct {
	query *auditlog.QueryService
}

// 四条查询链路（自持/管理 × 安全事件/活动轨迹）只在三处不同：
// 查谁、调哪个服务方法、要不要拒绝 status。把这三点提为参数后
// 只剩一份解析与渲染逻辑，新增同类端点不会再抄出第四份。
//
// subject 为空表示"只看调用者自己"，由应用服务强制覆写 UserID；
// 传具体 ID 则是管理端的代查。这个区别留在调用处显式写出，
// 而不是用一个 crossUser bool 藏在共享逻辑里判断参数名。
type (
	securityLister func(context.Context, string, audit.Query) (*auditlog.SecurityEventPage, error)
	activityLister func(context.Context, string, activity.Query) (*auditlog.ActivityPage, error)
)

// statusUnsupportedOnActivity 活动记录没有"成功/失败"维度。
//
// 这里不能静默忽略 status：照 security-events 抄参数过来的客户端
// 会拿到全量轨迹却以为过滤生效了，与本批"越界显式报错"的契约相左。
const statusUnsupportedOnActivity = "is not supported on activity logs, use the security-events endpoint"

// NewAuditLogHandler 创建审计日志处理器
func NewAuditLogHandler(query *auditlog.QueryService) *AuditLogHandler {
	return &AuditLogHandler{query: query}
}

// ListSecurityEvents 查询当前用户的安全事件
//
// @Summary List my security events
// @Description 分页返回当前登录用户的审计记录：登录、登录失败、账号锁定、会话驱逐、资料更新
// @Tags Audit
// @Produce json
// @Security BearerAuth
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0；须非负且不超过 10000，越界返回 400"
// @Param status query string false "按结果状态过滤" Enums(SUCCESS, FAILED)
// @Param action query []string false "按事件类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.SecurityEventPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /auth/security-events [get]
func (h *AuditLogHandler) ListSecurityEvents(c *gin.Context) {
	h.listSecurity(c, "", h.query.ListSecurityEvents)
}

// ListActivityLogs 查询当前用户的操作轨迹
//
// @Summary List my recent activity
// @Description 分页返回当前登录用户的活动记录（注册、登录、登出、令牌刷新），按时间倒序
// @Tags Audit
// @Produce json
// @Security BearerAuth
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0；须非负且不超过 10000，越界返回 400"
// @Param action query []string false "按动作类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.ActivityPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /auth/activity-logs [get]
func (h *AuditLogHandler) ListActivityLogs(c *gin.Context) {
	h.listActivity(c, "", h.query.ListActivity)
}

// ListSecurityEventsForAdmin 管理员跨用户检索安全事件
//
// @Summary List security events across users (admin)
// @Description 分页返回安全事件，可按 user_id 限定对象；不传 user_id 即全库检索。需管理员角色。
// @Tags Audit
// @Produce json
// @Security BearerAuth
// @Param user_id query string false "目标用户 ID，留空表示不限定"
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0；须非负且不超过 10000，越界返回 400"
// @Param status query string false "按结果状态过滤" Enums(SUCCESS, FAILED)
// @Param action query []string false "按事件类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.SecurityEventPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 403 {object} middleware.ErrorResponse "非管理员"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /admin/security-events [get]
func (h *AuditLogHandler) ListSecurityEventsForAdmin(c *gin.Context) {
	h.listSecurity(c, queryParam(c, "user_id"), h.query.ListSecurityEventsForAdmin)
}

// ListActivityLogsForAdmin 管理员跨用户检索活动轨迹
//
// @Summary List activity logs across users (admin)
// @Description 分页返回活动记录，可按 user_id 限定对象。需管理员角色。
// @Tags Audit
// @Produce json
// @Security BearerAuth
// @Param user_id query string false "目标用户 ID，留空表示不限定"
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0；须非负且不超过 10000，越界返回 400"
// @Param action query []string false "按动作类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.ActivityPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 403 {object} middleware.ErrorResponse "非管理员"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /admin/activity-logs [get]
func (h *AuditLogHandler) ListActivityLogsForAdmin(c *gin.Context) {
	h.listActivity(c, queryParam(c, "user_id"), h.query.ListActivityForAdmin)
}

// listSecurity 安全事件查询的唯一实现。
//
// 自持端点传空 subject：UserID 保持为空，由应用服务覆写为调用者身份。
// 把"能不能查别人"做成参数而不是复制整个方法，是为了让时间区间、分页、
// 错误翻译这些规则只有一处口径；两处各自演进过一次，差异就只会体现在状态码上。
func (h *AuditLogHandler) listSecurity(c *gin.Context, subject string, list securityLister) {
	base, err := parseLogQuery(c)
	if err != nil {
		response.Error(c, err)
		return
	}

	page, err := list(c.Request.Context(), middleware.CurrentUserID(c), audit.Query{
		UserID:    subject,
		Actions:   base.actions,
		Status:    audit.Status(queryParam(c, "status")),
		TimeRange: base.timeRange,
		Page:      base.page,
	})
	if err != nil {
		response.Error(c, toQueryAppError(err))
		return
	}

	response.Success(c, page)
}

// listActivity 活动轨迹查询的唯一实现；拒绝 status 的提示语两端共用。
func (h *AuditLogHandler) listActivity(c *gin.Context, subject string, list activityLister) {
	base, err := parseLogQuery(c)
	if err != nil {
		response.Error(c, err)
		return
	}

	if queryParam(c, "status") != "" {
		response.Error(c, invalidQueryParam("status", statusUnsupportedOnActivity))
		return
	}

	page, err := list(c.Request.Context(), middleware.CurrentUserID(c), activity.Query{
		UserID:    subject,
		Actions:   base.actions,
		TimeRange: base.timeRange,
		Page:      base.page,
	})
	if err != nil {
		response.Error(c, toQueryAppError(err))
		return
	}

	response.Success(c, page)
}

// queryParam 读取并 trim 一个查询参数；未提供时返回空串，由调用方解释为"不设限"
func queryParam(c *gin.Context, name string) string {
	return strings.TrimSpace(c.Query(name))
}

// logQuery 已从 query string 解析出的公共查询参数
type logQuery struct {
	actions   []string
	timeRange shared.TimeRange
	page      shared.Page
}

// parseLogQuery 解析 limit/offset/action/from/to。
//
// 数值参数用严格解析：原实现走 utils.ToInt，非数字会被静默当作 0，
// 客户端拼错参数名时拿到的是默认分页而不是错误，问题会被一路掩盖到对不上数为止。
// 上限、区间方向等语义校验留给领域层 Normalize，此处只管"能否从字符串还原意图"。
func parseLogQuery(c *gin.Context) (logQuery, error) {
	limit, err := parseIntParam(c, "limit")
	if err != nil {
		return logQuery{}, err
	}

	offset, err := parseIntParam(c, "offset")
	if err != nil {
		return logQuery{}, err
	}

	from, err := parseTimeParam(c, "from")
	if err != nil {
		return logQuery{}, err
	}

	to, err := parseTimeParam(c, "to")
	if err != nil {
		return logQuery{}, err
	}

	return logQuery{
		actions:   c.QueryArray("action"),
		timeRange: shared.TimeRange{From: from, To: to},
		page:      shared.Page{Limit: limit, Offset: offset},
	}, nil
}

// parseIntParam 解析整型参数；未提供时返回 0，由领域层解释为"取默认值"
func parseIntParam(c *gin.Context, name string) (int, error) {
	raw := queryParam(c, name)
	if raw == "" {
		return 0, nil
	}

	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, invalidQueryParam(name, "must be an integer")
	}

	return value, nil
}

// parseTimeParam 解析 RFC3339 时间参数；未提供时返回零值（表示该侧不设界）。
//
// 这里用 time.Parse 而不是 utils.ParseRFC3339：后者底层 carbon 会识别
// "yesterday"、"next week" 这类自然语言，而接口声明的是 RFC3339。
// 对外契约必须与文档一致——静默接受松散写法等于让同一查询在不同客户端手里语义不定。
func parseTimeParam(c *gin.Context, name string) (time.Time, error) {
	raw := queryParam(c, name)
	if raw == "" {
		return time.Time{}, nil
	}

	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, invalidQueryParam(name, "must be an RFC3339 timestamp")
	}

	return t, nil
}

// invalidQueryParam 生成参数级 4xx；错误对象逐请求新建，不复用包级哨兵实例，
// 因为 AppError 可被 WithError/WithMetadata 就地改写，共享实例会造成跨请求串味。
func invalidQueryParam(name, reason string) error {
	return appErrors.NewAppError(
		appErrors.ErrCodeSystemInvalidRequest,
		fmt.Sprintf("Query parameter %q %s", name, reason),
		http.StatusBadRequest,
	)
}

// toQueryAppError 把领域层的条件错误翻译为 400；其余错误（如数据库故障）原样透传，
// 交由统一错误中间件降级为 500，避免把基础设施细节写进响应体。
func toQueryAppError(err error) error {
	if translated, ok := toConditionAppError(err); ok {
		return translated
	}

	if translated, ok := toAssemblyAppError(err); ok {
		return translated
	}

	if errors.Is(err, audit.ErrInvalidStatus) {
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest, "status must be SUCCESS or FAILED", http.StatusBadRequest)
	}

	return err
}

// toAssemblyAppError 翻译"需要执行者身份却拿不到"的装配缺陷，多个 handler 共用。
//
// 这类错误（pkg/errors.ErrMissingActor）拦的不是客户端输入：路由全部排在
// 鉴权之后，能走到这里只可能是装配漏传了已认证身份。报 400 会把客户端引向
// "我的请求哪里写错了"的死胡同，真正的排障方向在启动参数与路由接线里；
// 统一定成 500，与 user.go 里 SetUserRole 已确立的口径合流，两处不再各翻一份。
func toAssemblyAppError(err error) (error, bool) {
	if !errors.Is(err, appErrors.ErrMissingActor) {
		return nil, false
	}

	return appErrors.NewAppError(
		appErrors.ErrCodeSystemInternal,
		"Internal server error",
		http.StatusInternalServerError,
	), true
}

// toConditionAppError 翻译 domain/shared 的查询条件哨兵（分页越界、时间区间方向、过滤项超限）。
//
// 这几条错误在审计查询和用户列表里语义完全相同，各自再写一遍 switch
// 迟早会只补一处——另一处的客户端就会拿到 500 而不是 400。
// 未命中时返回 ok=false，由调用方继续处理自己的专属错误。
func toConditionAppError(err error) (error, bool) {
	switch {
	case errors.Is(err, shared.ErrPageLimitExceeded):
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			fmt.Sprintf("limit must not exceed %d", shared.MaxPageSize),
			http.StatusBadRequest,
		), true
	case errors.Is(err, shared.ErrPageOffsetExceeded):
		// 深分页上限与条数上限同为一类请求条件错误，落到同一个 400 口径：
		// 缺这个 case 时新哨兵会一路透传到统一中间件变成 500，把"页码太深"报成服务端故障
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			fmt.Sprintf("offset must not exceed %d", shared.MaxOffset),
			http.StatusBadRequest,
		), true
	case errors.Is(err, shared.ErrPageOffsetNegative):
		// 负偏移与越界同为非法参数，领域层不再静默 clamp，这里保持同口径 400
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			"offset must not be negative",
			http.StatusBadRequest,
		), true
	case errors.Is(err, shared.ErrTimeRangeInverted):
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest, "from must not be later than to", http.StatusBadRequest,
		), true
	case errors.Is(err, shared.ErrTooManyFilters):
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemInvalidRequest,
			fmt.Sprintf("at most %d action filters are allowed", shared.MaxFilters),
			http.StatusBadRequest,
		), true
	default:
		return nil, false
	}
}
