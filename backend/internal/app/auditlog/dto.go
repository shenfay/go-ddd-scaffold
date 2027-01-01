package auditlog

// AuditLogResponse 审计记录对外视图。
//
// 字段取自 audit_logs 的列，而非 metadata：列是这套记录的事实来源，
// metadata 只补充该事件独有的线索（失败原因、被驱逐会话等）。
//
// 契约：响应中不会出现任何令牌明文。写入侧只落会话 ID 与请求维度，
// 这条约束在 listener 与 app 层双向保证，测试另有一道回归断言。
type AuditLogResponse struct {
	ID        string         `json:"id"`
	UserID    string         `json:"user_id"`
	Email     string         `json:"email,omitempty"`
	Action    string         `json:"action"`
	Status    string         `json:"status"`
	IP        string         `json:"ip,omitempty"`
	UserAgent string         `json:"user_agent,omitempty"`
	Device    string         `json:"device,omitempty"`
	Browser   string         `json:"browser,omitempty"`
	OS        string         `json:"os,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt string         `json:"created_at"`
}

// ActivityLogResponse 活动记录对外视图
type ActivityLogResponse struct {
	ID        string         `json:"id"`
	Action    string         `json:"action"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt string         `json:"created_at"`
}

// SecurityEventPage 审计记录分页结果。
//
// total 是满足条件的总条数（不受 limit/offset 影响），供调用方算页数；
// 空结果集里 items 序列化为 []，不返回 null，免得前端为它写特判。
type SecurityEventPage struct {
	Items  []AuditLogResponse `json:"items"`
	Total  int64              `json:"total"`
	Limit  int                `json:"limit"`
	Offset int                `json:"offset"`
}

// ActivityPage 活动记录分页结果
type ActivityPage struct {
	Items  []ActivityLogResponse `json:"items"`
	Total  int64                 `json:"total"`
	Limit  int                   `json:"limit"`
	Offset int                   `json:"offset"`
}

// 领域实体到对外视图的转换见 mapper.go（与 app/authentication 的 dto/mapper 分工一致）
