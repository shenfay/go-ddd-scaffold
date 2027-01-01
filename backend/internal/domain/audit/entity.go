package audit

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 审计日志是安全事件的不可变记录：一次登录、一次锁定、一次会话驱逐各成一条。
//
// 与用户聚合不同，这里没有"状态变更"可言——记录一旦写错，正确的做法是追加一条
// 更正记录，而不是修改历史。因此本聚合刻意不提供 Update/Delete 方法，仓储端口也只有
// Save 与 List；若将来出现"必须改写审计"的需求，说明它不该进审计表。

// Status 审计事件的结果状态，取值与 audit_logs.status 列一致
type Status string

const (
	// StatusSuccess 操作成功完成
	StatusSuccess Status = "SUCCESS"
	// StatusFailed 操作被拒绝或失败；账号接管线索集中在此状态
	StatusFailed Status = "FAILED"
)

// Valid 判断状态取值是否落在允许的枚举内
func (s Status) Valid() bool {
	return s == StatusSuccess || s == StatusFailed
}

// String 便于直接拼入日志与 SQL 参数
func (s Status) String() string {
	return string(s)
}

// Metadata 事件特有的结构化上下文。
//
// 只放该事件独有的信息（失败原因、被驱逐的会话 ID、失败次数等）；
// IP、User-Agent、设备/浏览器/操作系统由 AuditLog 的独立列承载，
// 不再重复塞进 metadata，避免同一事实存在两处且可能互相矛盾。
type Metadata map[string]any

// SafeSet 写入一项上下文：拒绝空白 key，值原样保存（不做二次序列化）。
//
// 返回是否真正写入，便于调用方察觉被丢弃的键。用指针接收者是为了让从数据库
// 重建的记录（metadata 列可能为 NULL）也能惰性初始化后继续富化。
//
// 这条约束只在 SafeSet 一处把守，WithMetadata 与任何直接操作 Metadata 的写入点
// 都走同一个入口，才不会出现"某个 listener 忘了过滤空 key"这类分散的口径差异。
func (m *Metadata) SafeSet(key string, value any) bool {
	if strings.TrimSpace(key) == "" {
		return false
	}
	if *m == nil {
		*m = make(Metadata, 4)
	}
	(*m)[key] = value

	return true
}

// AuditLog 审计日志聚合根
type AuditLog struct {
	ID        string
	UserID    string
	Email     string
	Action    string
	Status    Status
	IP        string
	UserAgent string
	Device    string
	Browser   string
	OS        string
	Metadata  Metadata
	CreatedAt time.Time
}

// NewSuccess 构造一条成功状态的审计记录
func NewSuccess(userID, email, action string) *AuditLog {
	return newLog(userID, email, action, StatusSuccess)
}

// NewFailed 构造一条失败状态的审计记录
func NewFailed(userID, email, action string) *AuditLog {
	return newLog(userID, email, action, StatusFailed)
}

// newLog 是审计记录唯一的业务创建入口：ID 与时间戳在此定稿，
// 之后不再变化，因此调用方无法产出一条"没有 ID 或没有发生时间"的记录。
func newLog(userID, email, action string, status Status) *AuditLog {
	return &AuditLog{
		ID:        utils.GenerateID(),
		UserID:    userID,
		Email:     email,
		Action:    strings.TrimSpace(action),
		Status:    status,
		Metadata:  make(Metadata, 4),
		CreatedAt: utils.Now(),
	}
}

// MaxUserAgentLength user_agent 列的字节上限，与迁移 005 的 audit_logs.user_agent
// varchar(500) 对齐（PG 的 varchar(n) 按字符计，但 UTF-8 下字节数不高于字符数时
// 取前 n 个字节必然不超 n 个字符，因此按字节截断是保守且足够的）。
//
// 必须在领域侧截断而不是依赖写入报错：UA 完全由客户端控制，一发超长 UA 会让
// INSERT 报 22001（value too long），worker 的 fanOut 遇错短路，于是这一次请求的
// 审计记录与活动记录同时丢失——攻击者只要故意发长 UA 就能挑选“不被记录”的请求。
const MaxUserAgentLength = 500

// FromRequest 记录请求来源，并顺带解析出设备/浏览器/操作系统。
//
// User-Agent 解析放在领域侧而非各写入点，是为了让每条带请求上下文的审计记录
// 拥有完全一致的解析结果，省下逐处重复的 ParseUserAgent 调用。
// 没有 UA 时相关列保持为空：宁缺毋滥，写进一套解析失败的 Unknown
// 会让下游把"没采集到"误读成"采到了但认不出来"。
//
// 落库的 UA 按 MaxUserAgentLength 截断，但解析仍用截断前的原始串：
// 识别特征常堆在 UA 尾部（如 "like Gecko"、机型号），先截再解析会把
// 能认出来的设备误判成 Unknown，而审计真正需要的是“认得准”而非“存得全”。
func (l *AuditLog) FromRequest(ip, userAgent string) *AuditLog {
	l.IP = strings.TrimSpace(ip)
	l.UserAgent = truncateBytes(userAgent, MaxUserAgentLength)

	if userAgent == "" {
		return l
	}

	ua := utils.ParseUserAgent(userAgent)
	l.Device = ua.Device
	l.Browser = ua.Browser
	l.OS = ua.OS

	return l
}

// truncateBytes 按字节上限截断，并回退到完整的 rune 边界。
//
// 直接 s[:max] 可能切在多字节字符中间，留下一个非法 UTF-8 尾字节；
// PG 的 text/varchar 写入对非法字节序列直接报错（22021），等于把
// “超长”这个可控输入换成另一个写入失败，因此必须退回字符边界。
func truncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}

	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut]
}

// WithMetadata 追加一项上下文，链式返回自身；空 key 的处理规则集中在 Metadata.SafeSet。
func (l *AuditLog) WithMetadata(key string, value any) *AuditLog {
	l.Metadata.SafeSet(key, value)

	return l
}

// OccurredAt 用调用方掌握的业务发生时间覆盖 CreatedAt。
//
// 审计记录由异步任务落库，任务重试会让"入库时间"晚于"事件发生时间"；
// 领域事件自带 Timestamp，写入方显式传入后，安全轨迹的时间轴才可信。
// 传入零值时保持构造时刻，不给调用方制造"抹掉时间"的机会。
func (l *AuditLog) OccurredAt(t time.Time) *AuditLog {
	if t.IsZero() {
		return l
	}
	l.CreatedAt = t

	return l
}

// HasFailed 报告该记录是否为失败事件，供统计与告警逻辑复用
func (l *AuditLog) HasFailed() bool {
	return l.Status == StatusFailed
}
