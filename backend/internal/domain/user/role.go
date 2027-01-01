package user

import (
	"strings"

	validationErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/validation"
)

// Role 用户在授权体系中的角色。
//
// 本模板刻意只做两级最小 RBAC（普通用户 / 管理员），不引入 role-permission 关联表：
// 权限表一旦落地就连带需要权限缓存、变更失效与管理界面，那是业务系统的决定，
// 不该由脚手架替下游预设。这里的价值在于把"是不是管理员"这个判定收敛到值对象，
// 将来扩到多角色时只改枚举与判定方法，端点与中间件不必重写。
type Role string

const (
	// RoleUser 默认角色，只能访问自持资源
	RoleUser Role = "user"
	// RoleAdmin 管理员，可跨用户检索安全事件与执行角色变更
	RoleAdmin Role = "admin"
)

// Valid 判断角色取值是否落在枚举内
func (r Role) Valid() bool {
	return r == RoleUser || r == RoleAdmin
}

// String 便于直接用作 SQL 参数与日志字段
func (r Role) String() string {
	return string(r)
}

// IsAdmin 是否具备管理员权限。
//
// 空角色（未执行迁移的旧行、反序列化缺字段）在这里安全地落回 false：
// 授权判定必须默认拒绝，否则一次字段丢失就把普通请求升格成了管理员请求。
func (r Role) IsAdmin() bool {
	return r == RoleAdmin
}

// InvalidRoleError 构造"角色取值非法"的错误，是全仓唯一的构造点。
//
// 它把两套原本各走各路的口径合并成一件事：对外是 VALIDATION.ROLE_INVALID（400，
// 并告诉调用方错在哪个字段），对内仍能用 errors.Is(err, ErrInvalidRole) 判定。
// 之前命令侧返裸哨兵、输入侧返校验错误，同一个问题在 HTTP 上对应两种错误码，
// 客户端必须写两个分支，而只补其中一处的改动迟早会让两条路径重新分叉。
func InvalidRoleError() error {
	return validationErr.NewValidationError("ROLE_INVALID", "Role must be one of: user, admin").
		WithError(ErrInvalidRole)
}

// ParseRole 解析角色字符串（两侧去空白、大小写无关）；非法取值返回校验错误。
//
// 不做"空串默认 user"的隐式转换：那会让拼错的 role=admib 静默变成一个普通用户，
// 调用方以为授予了权限却什么也没发生，这类静默失败比显式报错难查得多。
func ParseRole(raw string) (Role, error) {
	role := Role(strings.ToLower(strings.TrimSpace(raw)))
	if !role.Valid() {
		return "", InvalidRoleError()
	}

	return role, nil
}
