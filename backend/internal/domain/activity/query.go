package activity

import (
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
)

// Query 活动日志查询条件。
//
// 与 audit.Query 保持同形但各自独立：两个上下文的分页语义一致，
// 却让 activity 反向依赖 audit 会凭空造出上下文耦合，因此共享的部分已沉到 domain/shared。
type Query struct {
	UserID    string
	Actions   []string
	TimeRange shared.TimeRange
	Page      shared.Page
}

// Normalize 归一化查询条件，规则与审计侧完全一致（集中定义见 domain/shared）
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

	return Query{
		UserID:    strings.TrimSpace(q.UserID),
		Actions:   actions,
		TimeRange: timeRange,
		Page:      page,
	}, nil
}
