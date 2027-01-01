package shared

import (
	"errors"
	"strings"
	"time"
)

// 分页与过滤的集中约束。
//
// 放在 shared 而非各上下文内部，是因为审计日志与活动日志的分页语义完全一致：
// 上限、默认页大小、时间区间开闭规则只要有一处定义，下游分页组件才不会算出互相矛盾的总页数。
const (
	// DefaultPageSize 未显式指定 limit 时的页大小
	DefaultPageSize = 20
	// MaxPageSize 单次查询允许的最大条数；超限直接报错而非静默截断，
	// 因为截断会让调用方把"少返回"误判为"总量就这么多"
	MaxPageSize = 100
	// MaxFilters 一次查询允许的动作过滤值上限，防止 IN 列表被用作放大攻击
	MaxFilters = 20
)

// 查询条件相关的哨兵错误：由应用层翻译为 4xx，领域层本身不感知 HTTP
var (
	// ErrPageLimitExceeded 请求条数超过上限
	ErrPageLimitExceeded = errors.New("page limit exceeds maximum")
	// ErrTimeRangeInverted 时间区间的起点晚于终点
	ErrTimeRangeInverted = errors.New("time range start is after end")
	// ErrTooManyFilters 过滤值数量超过上限
	ErrTooManyFilters = errors.New("too many filter values")
)

// Page 分页参数
type Page struct {
	Limit  int
	Offset int
}

// Normalize 补齐分页零值并校验上限：
// Limit<=0 取默认页大小，Offset<0 归零，Limit>MaxPageSize 视为非法请求。
func (p Page) Normalize() (Page, error) {
	out := Page{Limit: p.Limit, Offset: p.Offset}

	if out.Limit <= 0 {
		out.Limit = DefaultPageSize
	}
	if out.Limit > MaxPageSize {
		return Page{}, ErrPageLimitExceeded
	}
	if out.Offset < 0 {
		out.Offset = 0
	}

	return out, nil
}

// TimeRange 时间区间，语义为闭开 [From, To)：
// 边界时间点只归属一个区间，相邻分页或按天聚合才不会重复计数。
type TimeRange struct {
	From time.Time
	To   time.Time
}

// Normalize 校验时间区间；零值时间表示该侧不设界
func (t TimeRange) Normalize() (TimeRange, error) {
	if !t.From.IsZero() && !t.To.IsZero() && t.From.After(t.To) {
		return TimeRange{}, ErrTimeRangeInverted
	}
	return TimeRange{From: t.From, To: t.To}, nil
}

// NormalizeActions 清理动作过滤列表：丢弃空白项、保持入参顺序，
// 并在数量超过上限时报错（顺序稳定可让生成的 SQL 具备可预测性）。
//
// 一项不剩时返回 nil 而非空切片：零值条件经 Normalize 后仍等于零值，
// 调用方比较、回显与构造 SQL 分支（len==0 即不加条件）都更直接。
func NormalizeActions(actions []string) ([]string, error) {
	if len(actions) > MaxFilters {
		return nil, ErrTooManyFilters
	}

	out := make([]string, 0, len(actions))
	for _, a := range actions {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			out = append(out, trimmed)
		}
	}

	if len(out) == 0 {
		return nil, nil
	}

	return out, nil
}
