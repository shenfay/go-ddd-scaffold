package handlers

import (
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
// @Param offset query int false "偏移量，默认 0"
// @Param status query string false "按结果状态过滤" Enums(SUCCESS, FAILED)
// @Param action query []string false "按事件类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.SecurityEventPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Router /auth/security-events [get]
func (h *AuditLogHandler) ListSecurityEvents(c *gin.Context) {
	base, err := parseLogQuery(c)
	if err != nil {
		response.Error(c, err)
		return
	}

	q := audit.Query{
		Actions:   base.actions,
		Status:    audit.Status(strings.TrimSpace(c.Query("status"))),
		TimeRange: base.timeRange,
		Page:      base.page,
	}

	page, err := h.query.ListSecurityEvents(c.Request.Context(), middleware.CurrentUserID(c), q)
	if err != nil {
		response.Error(c, toQueryAppError(err))
		return
	}

	response.Success(c, page)
}

// ListActivityLogs 查询当前用户的操作轨迹
//
// @Summary List my recent activity
// @Description 分页返回当前登录用户的活动记录（注册、登录、登出、令牌刷新），按时间倒序
// @Tags Audit
// @Produce json
// @Security BearerAuth
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0"
// @Param action query []string false "按动作类型过滤，可重复传递" collectionFormat(multi)
// @Param from query string false "起始时间（RFC3339，含该时刻）"
// @Param to query string false "截止时间（RFC3339，不含该时刻）"
// @Success 200 {object} middleware.SuccessResponse{data=auditlog.ActivityPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Router /auth/activity-logs [get]
func (h *AuditLogHandler) ListActivityLogs(c *gin.Context) {
	base, err := parseLogQuery(c)
	if err != nil {
		response.Error(c, err)
		return
	}

	// 活动记录没有"成功/失败"维度。这里不能静默忽略 status：照 security-events 抄
	// 参数过来的客户端会拿到全量轨迹却以为过滤生效了，与本批"越界显式报错"的契约相左。
	if strings.TrimSpace(c.Query("status")) != "" {
		response.Error(c, invalidQueryParam("status", "is not supported on activity logs, use /auth/security-events"))
		return
	}

	page, err := h.query.ListActivity(c.Request.Context(), middleware.CurrentUserID(c), activity.Query{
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
	raw := strings.TrimSpace(c.Query(name))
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
	raw := strings.TrimSpace(c.Query(name))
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
	var message string

	switch {
	case errors.Is(err, auditlog.ErrMissingActor):
		message = "Authenticated identity is required to query logs"
	case errors.Is(err, shared.ErrPageLimitExceeded):
		message = fmt.Sprintf("limit must not exceed %d", shared.MaxPageSize)
	case errors.Is(err, shared.ErrTimeRangeInverted):
		message = "from must not be later than to"
	case errors.Is(err, shared.ErrTooManyFilters):
		message = fmt.Sprintf("at most %d action filters are allowed", shared.MaxFilters)
	case errors.Is(err, audit.ErrInvalidStatus):
		message = "status must be SUCCESS or FAILED"
	default:
		return err
	}

	return appErrors.NewAppError(appErrors.ErrCodeSystemInvalidRequest, message, http.StatusBadRequest)
}
