package audit

import (
	"errors"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
)

// ErrInvalidStatus 查询条件里的状态取值不在枚举内。
//
// 与 shared 的分页/区间错误分开，是因为它属于审计上下文自身的语义。
var ErrInvalidStatus = errors.New("audit status is invalid")

// Query 审计日志查询条件。
//
// UserID 为空表示不限定用户：这是批次 6 RBAC 落地后管理员全局检索的入口，
// 当前所有对外端点都会由应用层强制填入调用者身份，不存在开放跨用户查询的路由。
type Query struct {
	UserID    string
	Actions   []string
	Status    Status
	TimeRange shared.TimeRange
	Page      shared.Page
}

// Normalize 归一化查询条件：分页取默认值与上限、时间区间校验方向、
// 动作列表去空白并限制数量、状态必须落在枚举内。
//
// 校验集中在这一处，是为了让仓储实现只面对"已经合法"的条件，
// 不必在拼 SQL 的分支里重复判断，也不会有某条路径漏判。
func (q Query) Normalize() (Query, error) {
	page, err := q.Page.Normalize()
	if err != nil {
		return Query{}, err
	}

	timeRange, err := q.TimeRange.Normalize()
	if err != nil {
		return Query{}, err
	}

	actions, err := shared.NormalizeActions(q.Actions)
	if err != nil {
		return Query{}, err
	}

	status := Status(strings.TrimSpace(string(q.Status)))
	if status != "" && !status.Valid() {
		return Query{}, ErrInvalidStatus
	}

	return Query{
		UserID:    strings.TrimSpace(q.UserID),
		Actions:   actions,
		Status:    status,
		TimeRange: timeRange,
		Page:      page,
	}, nil
}
