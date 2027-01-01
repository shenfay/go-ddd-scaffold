package activity

import (
	"strings"
	"time"

	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 活动日志是用户可感知的操作轨迹（注册、登录、登出、令牌刷新），
// 面向"最近活动"展示，保留期短（建议 30-90 天），可按合规要求清理；
// 这与审计日志的长期保留、不可篡改是两条契约，因此各自成组而非共用一张表一套模型。

// Metadata 活动特有的结构化上下文（如操作对象、来源 IP），
// 取值一律要求非敏感：这条轨迹会直接展示给终端用户。
type Metadata map[string]any

// ActivityLog 活动日志聚合根
type ActivityLog struct {
	ID        string
	UserID    string
	Action    string
	Metadata  Metadata
	CreatedAt time.Time
}

// New 构造一条活动记录。
//
// ID 与时间戳在构造时定稿，使写入路径不必关心主键生成，
// 也让"活动发生时间"与"落库时间"在异步消费场景下仍能区分（前者取此处时间）。
func New(userID, action string) *ActivityLog {
	return &ActivityLog{
		ID:        utils.GenerateID(),
		UserID:    userID,
		Action:    strings.TrimSpace(action),
		Metadata:  make(Metadata, 4),
		CreatedAt: utils.Now(),
	}
}

// OccurredAt 用事件自带的发生时间覆盖 CreatedAt；零值时保持构造时刻。
//
// 与审计侧同理：活动轨迹经异步任务写入，重试会拉后入库时间，
// 而用户看到的"最近活动"必须按操作发生时间排序。
func (l *ActivityLog) OccurredAt(t time.Time) *ActivityLog {
	if t.IsZero() {
		return l
	}
	l.CreatedAt = t

	return l
}

// WithMetadata 追加一项上下文；空 key 被忽略，nil map 惰性初始化
func (l *ActivityLog) WithMetadata(key string, value any) *ActivityLog {
	if strings.TrimSpace(key) == "" {
		return l
	}
	if l.Metadata == nil {
		l.Metadata = make(Metadata, 4)
	}
	l.Metadata[key] = value

	return l
}
