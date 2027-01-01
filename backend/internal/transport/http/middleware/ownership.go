package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/shenfay/go-ddd-scaffold/internal/app/auditlog"
	appErrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// RoleProvider 报告用户当前是否具备管理员权限。
//
// 定义在消费方（transport），实现由应用层提供，这样中间件不必 import 领域类型。
// 必须实时判定而不是读访问令牌里的声明：角色一旦进 JWT 就被冻结成签发时刻的快照，
// 被降权的管理员在令牌有效期内仍是管理员，等于把"撤销权限"变成一件做不到的事。
type RoleProvider interface {
	IsAdmin(ctx context.Context, userID string) (bool, error)
}

// AccessDeniedRecorder 把被拒的越权访问归档，同样定义在消费方。
//
// 实现必须 nil 安全且不得抛错：中间件不能因为审计写失败就把 403 变成 500。
type AccessDeniedRecorder interface {
	RecordAccessDenied(ctx context.Context, denial auditlog.AccessDenial)
}

// RequireAdmin 管理员准入。
//
// 拒绝路径分三类，各自状态码不同，混在一起会让排障方向完全跑偏：
//   - 未认证 → 401
//   - 已认证但非管理员 → 403，并留一条 warn + 一条审计记录
//   - 角色查询失败 / RBAC 未装配 → 500，绝不降级放行，也不伪装成登录态问题
//
// denials 传 nil 时退回仅记日志（用于不需要审计链路的下游与单测）。
func RequireAdmin(roles RoleProvider, denials AccessDeniedRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		current := CurrentUserID(c)
		if current == "" {
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemUnauthorized,
				"Authentication required",
				http.StatusUnauthorized,
			))
			c.Abort()
			return
		}

		if roles == nil {
			// 挂了管理员路由却没装配角色来源，属于装配缺陷：静默放行等于开放越权面，
			// 静默拒绝等于让下游以为 RBAC 生效了，只有显式报错才能把它逼回装配处。
			logger.WithTrace(c.Request.Context()).Errorw("admin route without a role provider",
				"path", c.FullPath(),
				"user_id", current,
			)
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemInternal,
				"Authorization is not configured",
				http.StatusInternalServerError,
			))
			c.Abort()
			return
		}

		isAdmin, err := roles.IsAdmin(c.Request.Context(), current)
		if err != nil {
			// 存储抖动不能压成 401：那会把一次服务端故障说成"你没登录"，
			// 客户端据此清掉本地令牌，把瞬时可用性问题酿成全站掉线事故
			logger.WithTrace(c.Request.Context()).Errorw("admin role lookup failed",
				"path", c.FullPath(),
				"user_id", current,
				"error", err.Error(),
			)
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemInternal,
				"Internal server error",
				http.StatusInternalServerError,
			))
			c.Abort()
			return
		}

		if !isAdmin {
			logger.WithTrace(c.Request.Context()).Warnw("admin access denied",
				"path", c.FullPath(),
				"method", c.Request.Method,
				"user_id", current,
			)
			// 光有 warn 不够：本项目的安全事件出口是 /admin/security-events，
			// 只进日志就等于要求运维去 grep 才能发现有人在试探管理端。
			// 这里必须先判空：接口值为 nil 时调用方法直接 panic，
			// 实现内部的 nil 接收者保护（*DenialRecorder）只能兜住传了类型但未初始化的情况。
			if denials != nil {
				denials.RecordAccessDenied(c.Request.Context(), auditlog.AccessDenial{
					ActorID: current,
					Scope:   auditlog.DenialScopeAdmin,
					Method:  c.Request.Method,
					Route:   c.FullPath(),
					IP:      c.ClientIP(),
				})
			}
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemForbidden,
				"Admin role is required for this resource",
				http.StatusForbidden,
			))
			c.Abort()
			return
		}

		c.Next()
	}
}

// RequireOwnResource 属主校验：路径参数指向的用户必须是当前登录者，或其管理员。
//
// 做成中间件而非写进 handler，是为了让所有"按用户 ID 访问"的端点默认继承同一道
// 越权防线；管理员例外只在角色来源已装配时生效——roles 为 nil 时退回严格 self-only，
// 让尚未接入 RBAC 的下游也保有默认最紧的权限口径，而不是因漏配而放开。
//
// 属主不匹配是水平越权（IDOR）最直接的信号，同样进审计；denials 为 nil 时只拒不记。
func RequireOwnResource(param string, roles RoleProvider, denials AccessDeniedRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		current := CurrentUserID(c)
		if current == "" {
			c.Error(appErrors.NewAppError(
				appErrors.ErrCodeSystemUnauthorized,
				"Authentication required",
				http.StatusUnauthorized,
			))
			c.Abort()
			return
		}

		if strings.TrimSpace(c.Param(param)) == current {
			c.Next()
			return
		}

		// 非本人：只有管理员可继续访问。判定失败一律拒绝（默认拒绝），
		// 但把服务故障与"确实没权限"区分成 500 与 403，便于排障定位方向。
		if roles != nil {
			isAdmin, err := roles.IsAdmin(c.Request.Context(), current)
			if err != nil {
				logger.WithTrace(c.Request.Context()).Errorw("role lookup failed during ownership check",
					"path", c.FullPath(),
					"user_id", current,
					"error", err.Error(),
				)
				c.Error(appErrors.NewAppError(
					appErrors.ErrCodeSystemInternal,
					"Internal server error",
					http.StatusInternalServerError,
				))
				c.Abort()
				return
			}
			if isAdmin {
				c.Next()
				return
			}
		}

		if denials != nil {
			denials.RecordAccessDenied(c.Request.Context(), auditlog.AccessDenial{
				ActorID: current,
				Scope:   auditlog.DenialScopeOwnership,
				Method:  c.Request.Method,
				Route:   c.FullPath(),
				IP:      c.ClientIP(),
			})
		}

		c.Error(appErrors.NewAppError(
			appErrors.ErrCodeSystemForbidden,
			"Access to this resource is not allowed",
			http.StatusForbidden,
		))
		c.Abort()
	}
}
