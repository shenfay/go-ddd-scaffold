package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	appuser "github.com/shenfay/go-ddd-scaffold/internal/app/user"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	domainuser "github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/middleware"
	"github.com/shenfay/go-ddd-scaffold/internal/transport/http/response"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	validationErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/validation"
)

// AdminUserHandler 用户管理端 HTTP 处理器。
//
// 替代早先那套从未被 router 装配的 UserHandler：它自带 RegisterRoutes，把
// 无鉴权的 POST /users 与不校验属主的 PUT /users/:id 一并挂出去。死代码里的
// 越权端点并不是"没有风险"——下游一旦照抄接线就直接可用，因此这里重写为
// "只有管理员侧能力，且必须由 /admin 组 + RequireAdmin 承载"。
// 本人资料读写属于自持能力，随批次 7 的邮箱验证链路一起开放。
type AdminUserHandler struct {
	users *appuser.Service
}

// NewAdminUserHandler 创建管理员侧用户处理器
func NewAdminUserHandler(users *appuser.Service) *AdminUserHandler {
	return &AdminUserHandler{users: users}
}

// ListUsers 分页检索用户
//
// @Summary List users (admin)
// @Description 分页返回用户摘要，可按角色过滤；需管理员角色
// @Tags Admin
// @Produce json
// @Security BearerAuth
// @Param role query string false "按角色过滤，留空表示不限；取值大小写无关" Enums(user, admin)
// @Param limit query int false "每页条数，默认 20，最大 100"
// @Param offset query int false "偏移量，默认 0；须非负且不超过 10000，越界返回 400"
// @Success 200 {object} middleware.SuccessResponse{data=appuser.AdminUserPage} "查询成功"
// @Failure 400 {object} middleware.ErrorResponse "查询参数非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 403 {object} middleware.ErrorResponse "非管理员"
// @Router /admin/users [get]
func (h *AdminUserHandler) ListUsers(c *gin.Context) {
	limit, err := parseIntParam(c, "limit")
	if err != nil {
		response.Error(c, err)
		return
	}

	offset, err := parseIntParam(c, "offset")
	if err != nil {
		response.Error(c, err)
		return
	}

	// 空值表示"不过滤"，不能丢给 ParseRole：那里刻意不做空串回落，
	// 否则 role= 与 role=admib 会被混成同一种"按默认角色过滤"
	var role domainuser.Role
	if raw := strings.TrimSpace(c.Query("role")); raw != "" {
		role, err = domainuser.ParseRole(raw)
		if err != nil {
			response.Error(c, err)
			return
		}
	}

	page, err := h.users.ListUsers(c.Request.Context(), domainuser.UserQuery{
		Role: role,
		Page: shared.Page{Limit: limit, Offset: offset},
	})
	if err != nil {
		response.Error(c, toAdminAppError(err))
		return
	}

	response.Success(c, page)
}

// CreateUser 管理员建号
//
// @Summary Create a user (admin)
// @Description 以邮箱和密码创建新用户，角色恒为 user；提权请另调 PATCH /admin/users/:id/role
// @Tags Admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body appuser.CreateUserCommand true "账号凭据"
// @Success 201 {object} middleware.SuccessResponse{data=appuser.AdminUserSummary} "创建成功（角色恒为 user）"
// @Failure 400 {object} middleware.ErrorResponse "参数校验失败"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 403 {object} middleware.ErrorResponse "非管理员"
// @Failure 409 {object} middleware.ErrorResponse "邮箱已存在"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /admin/users [post]
func (h *AdminUserHandler) CreateUser(c *gin.Context) {
	var req appuser.CreateUserCommand
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, validationErr.FromGinError(err))
		return
	}

	// 执行者身份取自鉴权中间件而不是请求体（与 SetUserRole 同一口径）：
	// CreateUserCommand.ActorID 带 json:"-"，客户端自报的 actor 根本不会被绑定进来，
	// 漏掉这一行就是拿 ErrMissingActor 换一次 500
	req.ActorID = middleware.CurrentUserID(c)

	// 请求体刻意不接受 role：那会开出第二条提权通道，而它绕过了
	// "最后一个管理员"守卫与 user.role_changed 审计事件——角色变更必须只有一个入口。
	// 密码规则同样只由领域层声明（binding 里再写一遍 min=8 早晚与 ValidatePassword 漂移）。
	dto, err := h.users.CreateUser(c.Request.Context(), req)
	if err != nil {
		response.Error(c, err)
		return
	}

	response.Created(c, dto)
}

// SetUserRole 变更目标用户的角色
//
// @Summary Change a user's role (admin)
// @Description 把目标用户的角色设置为 user 或 admin；拒绝把最后一个管理员降级。需管理员角色
// @Tags Admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "目标用户 ID"
// @Param request body appuser.SetUserRoleRequest true "目标角色"
// @Success 200 {object} middleware.SuccessResponse{data=appuser.AdminUserSummary} "变更成功（目标已是该角色时同样返回 200）"
// @Failure 400 {object} middleware.ErrorResponse "角色取值非法"
// @Failure 401 {object} middleware.ErrorResponse "未认证"
// @Failure 403 {object} middleware.ErrorResponse "非管理员"
// @Failure 404 {object} middleware.ErrorResponse "目标用户不存在"
// @Failure 409 {object} middleware.ErrorResponse "目标是最后一个管理员"
// @Failure 500 {object} middleware.ErrorResponse "身份装配缺失（服务端缺陷）"
// @Router /admin/users/{id}/role [patch]
func (h *AdminUserHandler) SetUserRole(c *gin.Context) {
	var req appuser.SetUserRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, validationErr.FromGinError(err))
		return
	}

	role, err := domainuser.ParseRole(req.Role)
	if err != nil {
		response.Error(c, err)
		return
	}

	// 执行者身份取自鉴权中间件而不是请求体：允许客户端自报 actor
	// 等于让任何通过校验的请求都能伪造审计记录里的"谁提的权"
	summary, err := h.users.SetUserRole(
		c.Request.Context(),
		middleware.CurrentUserID(c),
		c.Param("id"),
		role,
	)
	if err != nil {
		response.Error(c, toAdminAppError(err))
		return
	}

	response.Success(c, summary)
}

// toAdminAppError 把角色相关的领域错误翻译为 HTTP 语义，模式与 toQueryAppError 一致。
//
// 这两个哨兵是裸 errors.New，不经翻译会一路落到 500：客户端传错 role 被告知
// "服务器内部错误"，排障方向会从"改请求"整个跑到"查服务"。
// 角色非法不在此列：domainuser.InvalidRoleError() 本身就是带 400 的 AppError，
// 再在这里翻一道只会多出第二个错误码，把同一个问题说成两样。
// 其余错误（ErrNotFound、数据库故障）原样透传给统一错误中间件处理。
func toAdminAppError(err error) error {
	// 分页越界这类条件错误与审计查询同一语义，走同一个翻译入口
	if translated, ok := toConditionAppError(err); ok {
		return translated
	}

	// 装配缺失身份这类服务端缺陷与审计查询同一语义，走同一个翻译入口
	if translated, ok := toAssemblyAppError(err); ok {
		return translated
	}

	if errors.Is(err, domainuser.ErrLastAdmin) {
		// 409 而非 400：请求本身合法，是"当前数据状态下不允许"。
		// 客户端先提权他人再重试即可恢复，属于资源状态冲突而不是语法错误。
		return appErrors.NewAppError(
			appErrors.ErrCodeSystemConflict,
			"Cannot demote the last administrator",
			http.StatusConflict,
		)
	}

	return err
}
