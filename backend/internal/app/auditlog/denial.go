package auditlog

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 越权拒绝的审计动作名。
//
// 长度受 audit_logs.action VARCHAR(50) 约束，改名前先量一次。
const (
	ActionAdminDenied     = "security.admin_denied"
	ActionOwnershipDenied = "security.ownership_denied"
)

// DenialScope 区分两类被拒请求，它们指向不同的攻击假设：
//   - admin：垂直越权，普通账号在试探管理端能力
//   - ownership：水平越权（IDOR），账号在换别人的资源标识
//
// 取证时二者处置方式不同（前者查角色分配链路，后者查该端点是否缺属主校验），
// 因此不能合并成同一个 action。
type DenialScope string

const (
	DenialScopeAdmin     DenialScope = "admin"
	DenialScopeOwnership DenialScope = "ownership"
)

// action 把拒绝范围映射成审计动作名；未知范围退回 admin 而不是留空，
// 因为一条 action 为空的审计记录在 /admin/security-events 里基本无法检索。
func (s DenialScope) action() string {
	switch s {
	case DenialScopeOwnership:
		return ActionOwnershipDenied
	default:
		return ActionAdminDenied
	}
}

// AccessDenial 一次被拒访问的上下文。
//
// 用结构体而不是五个同类型 string 参数：调用处一旦把 method 和 route 写反，
// 编译与测试都发现不了，只会安静地产出形状错误的审计记录。
type AccessDenial struct {
	ActorID string
	Scope   DenialScope
	Method  string
	Route   string
	IP      string
}

const (
	// denialWindow 同一执行者在同一范围 + 路由上的拒绝记录最小间隔。
	//
	// 没有这道节流时，一次 /admin 脚本重放就能按请求量往审计表灌行：
	// 审计写入是同步的，攻击者于是拿到一个"用 403 换数据库容量"的放大器，
	// 而取证价值并不随行数增加——同一人同一端点的第 1 次和第 10000 次说明同一件事。
	denialWindow = 60 * time.Second
	// denialKeysHighWater 去重表的水位线，超过即顺手清理过期项，防止长期漂移占内存
	denialKeysHighWater = 512
)

// DenialRecorder 把越权尝试写入审计日志。
//
// 为什么值得单独开一条写路径：越权尝试是账号接管与横向移动最直接的信号，
// 只进 warn 日志就等于要求运维去日志里捞安全事件，而本项目的安全事件出口
// 统一是 /admin/security-events。它与邮箱不存在的登录失败同批补齐，
// 理由也相同——对外不泄露信息的那类拒绝，内部必须留下完整轨迹。
//
// 它刻意不是"领域事件 → listener"链路：被拒的请求没有触达任何聚合，
// 没有状态变化，也就没有可发布的领域事件；强行造事件只会伪装出一次不存在的业务操作。
//
// 实现必须是并发安全的：多个请求协程同时被拒是常态。
type DenialRecorder struct {
	auditRepo audit.Repository
	window    time.Duration

	mu   sync.Mutex
	seen map[string]time.Time
}

// NewDenialRecorder 创建越权拒绝记录器；auditRepo 为空时后续调用退化为无操作。
//
// 去重窗口固定为 denialWindow；单测需要更短窗口时直接改 d.window（同包可见）。
func NewDenialRecorder(auditRepo audit.Repository) *DenialRecorder {
	return &DenialRecorder{
		auditRepo: auditRepo,
		window:    denialWindow,
		seen:      make(map[string]time.Time),
	}
}

// RecordAccessDenied 记录一次被拒的高权限访问。
//
// ActorID / Method / Route / IP 全部来自鉴权与请求本身，不接受客户端可控的字段：
// 能让被攻击者自报"我是谁、我访问了什么"的审计记录不具备取证价值。
// Route 取路由模板而不是实际 URL，既避免把查询串写进日志，也让去重键基数有界。
//
// 该方法永不返回错误：审计写入失败只记 warn，不能让一次记录失败把 403 变成 500，
// 那会让调用方以为自己的越权尝试成功触达了业务逻辑。
//
// 去重键只在写入成功后才登记（见 suppressed / markRecorded 的拆分）：
// 去重是限流手段，但"丢失一条安全事件"比"多记一条"严重——若写入失败仍占住窗口，
// 后续同类越权会在窗口内"既没落审计也被抑制"，恰恰在最需要取证的失败场景下丢信号。
func (d *DenialRecorder) RecordAccessDenied(ctx context.Context, denial AccessDenial) {
	if d == nil || d.auditRepo == nil {
		return
	}

	now := utils.Now()
	key := joinDenialKey(denial.ActorID, denial.Scope, denial.Route)
	if d.suppressed(key, now) {
		return
	}

	record := audit.NewFailed(denial.ActorID, "", denial.Scope.action()).
		FromRequest(denial.IP, "").
		OccurredAt(now).
		WithMetadata("method", denial.Method).
		WithMetadata("route", denial.Route)

	if err := d.auditRepo.Save(ctx, record); err != nil {
		// 写失败不登记去重键：让下一次同类越权仍会尝试落审计，宁可多试也不丢事件
		logger.WithTrace(ctx).Warnw("failed to persist access denial",
			"actor_id", denial.ActorID,
			"scope", denial.Scope,
			"route", denial.Route,
			"error", err.Error(),
		)
		return
	}

	d.markRecorded(key, now)
}

// suppressed 报告这次拒绝是否落在去重窗口内（只读，不登记）。
// 登记推迟到审计写入成功后，见 RecordAccessDenied 的取舍说明。
func (d *DenialRecorder) suppressed(key string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	last, ok := d.seen[key]
	return ok && now.Sub(last) < d.window
}

// markRecorded 在审计写入成功后登记去重键，刷新窗口起点。
// 顺手在水位线之上清理过期键，让去重表的大小聚在活跃越权尝试者量级，而不是历史累计量。
func (d *DenialRecorder) markRecorded(key string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.seen[key] = now

	if len(d.seen) > denialKeysHighWater {
		for k, last := range d.seen {
			if now.Sub(last) >= d.window {
				delete(d.seen, k)
			}
		}
	}
}

// joinDenialKey 用不可能出现在用户 ID 与路由里的分隔符拼键，
// 并带上范围：同一人先后撞管理端与属主校验是两件事，不能互相吞掉记录。
func joinDenialKey(actorID string, scope DenialScope, route string) string {
	return strings.TrimSpace(actorID) + "\x00" + string(scope) + "\x00" + strings.TrimSpace(route)
}
