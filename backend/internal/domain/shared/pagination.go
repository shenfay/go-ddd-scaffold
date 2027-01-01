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
	// MaxOffset 允许的最大偏移量。按"每页 100 × 100 页"的直觉上限取 10000：
	// 超限基本只能是深分页遍历或恶意构造。成本来源是分页查询里的
	// COUNT(*) OVER () —— 它会对整个结果集聚合，OFFSET 越大、被反复扫描的行越多，
	// page=1000000 这类请求的代价随表增长而线性放大，必须在入口拦下。
	MaxOffset = 10000
	// MaxFilters 一次查询允许的动作过滤值上限，防止 IN 列表被用作放大攻击
	MaxFilters = 20
)

// 查询条件相关的哨兵错误：由应用层翻译为 4xx，领域层本身不感知 HTTP
var (
	// ErrPageLimitExceeded 请求条数超过上限
	ErrPageLimitExceeded = errors.New("page limit exceeds maximum")
	// ErrPageOffsetExceeded 请求偏移超过深分页上限
	ErrPageOffsetExceeded = errors.New("page offset exceeds maximum")
	// ErrPageOffsetNegative 请求偏移为负数
	ErrPageOffsetNegative = errors.New("page offset is negative")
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

// Normalize 补齐分页零值并校验合法性：
// Limit<=0 取默认页大小；Limit>MaxPageSize、Offset 为负或超过 MaxOffset
// 都视为非法请求。负 Offset 不静默归零：它与越界同属客户端构造的非法输入，
// clamp 会把参数错误伪装成一次合法的首页查询，与越界报错的口径自相矛盾；
// 真正的"未提供"落在零值上，本就命中 Offset=0 的合法路径。
func (p Page) Normalize() (Page, error) {
	out := Page{Limit: p.Limit, Offset: p.Offset}

	if out.Limit <= 0 {
		out.Limit = DefaultPageSize
	}
	if out.Limit > MaxPageSize {
		return Page{}, ErrPageLimitExceeded
	}
	if out.Offset < 0 {
		return Page{}, ErrPageOffsetNegative
	}
	if out.Offset > MaxOffset {
		return Page{}, ErrPageOffsetExceeded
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
