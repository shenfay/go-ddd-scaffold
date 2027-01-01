package user

import "errors"

// 领域层哨兵错误：只描述"违反了哪条领域规则"，不携带 HTTP 语义，
// 由接入层（handler / 应用服务）翻译为对应的响应码与错误码。
// 取值判定与 shared 的分页哨兵保持同一风格，避免同一个领域里两种错误写法并存。
var (
	// ErrInvalidRole 角色取值不在枚举内，是这条规则的**身份标识**而非返回值。
	//
	// 对外一律通过 InvalidRoleError() 构造：它同时带着 VALIDATION.ROLE_INVALID
	// 的 HTTP 语义与对本哨兵的 Unwrap 链，因此调用方用 errors.Is 判定、
	// 客户端拿到同一种错误码，不必再在"领域哨兵"与"校验错误"之间二选一。
	ErrInvalidRole = errors.New("role value is not supported")
	// ErrLastAdmin 目标是系统里最后一个管理员，拒绝降级
	//
	// 这条守卫的存在是因为"再无管理员"是不可逆状态：模板项目没有自助提权入口，
	// 一旦跌进去，恢复只能靠裸 SQL 改库，而这在生产环境里往往意味着工单与停服。
	ErrLastAdmin = errors.New("cannot demote the last administrator")
)
