package user

import (
	"context"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/internal/app/appevent"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// CreateUserCommand 创建用户命令。
//
// 标签只声明"必填"这一类形式约束，长度与格式仍由领域层判定：
// 同一条规则在 binding 里再写一遍，迟早会和 ValidatePassword 各说各话。
type CreateUserCommand struct {
	Email    string `json:"email" binding:"required"`
	Password string `json:"password" binding:"required"`
	// ActorID 执行这次建号的操作者（管理员）身份。
	//
	// 不进 JSON：它由接入层从已认证上下文注入，而不是客户端自报——否则任何人都能
	// 在请求体里伪造一个"执行者"，把建号责任推到别人身上。为空表示调用方
	// 未完成装配，属服务端缺陷，CreateUser 会直接返回 ErrMissingActor 而不是静默留痕缺失。
	ActorID string `json:"-"`
}

// UpdateProfileCommand 更新资料命令
type UpdateProfileCommand struct {
	UserID string
	Email  string
}

// 视图对象（UserDTO 等）与实体到视图的映射统一放在 dto.go。

// Service 用户应用服务
type Service struct {
	userRepo user.UserRepository
	eventBus events.Bus
}

// NewService 创建用户应用服务
func NewService(userRepo user.UserRepository, eventBus events.Bus) *Service {
	return &Service{
		userRepo: userRepo,
		eventBus: eventBus,
	}
}

// CreateUser 管理员建号。
//
// 返回 AdminUserSummary 而不是 UserDTO：这本来就是管理端能力，角色与锁定状态
// 正是管理员要核对的两项，用"自持视角"的视图反而把刚建账号的角色藏了起来；
// 三个 /admin/users 端点共用一套响应形状，客户端不必按端点切换解析逻辑。
//
// 必须带 ActorID：审计要能回答"这个账号是谁开出来的"。自助注册的执行者就是本人，
// 而管理端建号的受益人与执行者是两个人，丢掉 actor 就等于抹掉唯一的问责线索，
// 也和 SetUserRole 强制要求 actor 的口径自相矛盾。
func (s *Service) CreateUser(ctx context.Context, cmd CreateUserCommand) (*AdminUserSummary, error) {
	// 1. 执行者身份缺失即拒绝：建号落库后再发现审计写不下去，已经补不回来了
	if strings.TrimSpace(cmd.ActorID) == "" {
		return nil, ErrMissingActor
	}

	// 2. 创建领域实体（邮箱在此规范化）
	u, err := user.NewUser(cmd.Email, cmd.Password)
	if err != nil {
		return nil, err
	}

	// 3. 以规范化后的邮箱查重
	//
	// 这道预检只是快速失败路径（省下一次 bcrypt），真正的唯一性由
	// users.email 的 UNIQUE 约束兜住：两个并发请求会双双通过预检，
	// 因此仓储的 Create 必须把冲突翻译成 ErrEmailAlreadyExists 而不是抛原始驱动错误。
	exists, err := s.userRepo.ExistsByEmail(ctx, u.Email)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, userErr.ErrEmailAlreadyExists
	}

	// 4. 持久化
	if err := s.userRepo.Create(ctx, u); err != nil {
		return nil, err
	}

	// 5. 发布领域事件（旁路投递，失败不阻断主流程）
	appevent.TryPublish(ctx, s.eventBus, user.NewUserRegisteredEvent(u.ID, u.Email, cmd.ActorID))

	// 6. 返回视图对象
	return ToAdminUserSummary(u), nil
}

// GetUserByID 根据ID获取用户
func (s *Service) GetUserByID(ctx context.Context, userID string) (*UserDTO, error) {
	u, err := s.userRepo.FindByID(ctx, userID)
	if err != nil {
		return nil, err
	}

	return toUserDTO(u), nil
}

// UpdateProfile 更新用户资料
func (s *Service) UpdateProfile(ctx context.Context, cmd UpdateProfileCommand) (*UserDTO, error) {
	// 1. 加载聚合根
	u, err := s.userRepo.FindByID(ctx, cmd.UserID)
	if err != nil {
		return nil, err
	}

	// 2. 先规范化再比对与查重：拿原始入参去查会漏掉两侧空白，
	// 让本应 409 的换绑退化成撞唯一索引的 500
	normalized, err := user.ValidateEmail(cmd.Email)
	if err != nil {
		return nil, err
	}

	// 3. 邮箱未变即无实质变更：不写库也不发事件，
	// 否则审计时间线会被幂等重试灌满"资料更新"假轨迹
	if normalized == u.Email {
		return toUserDTO(u), nil
	}

	// 4. 新邮箱先查占用
	exists, err := s.userRepo.ExistsByEmail(ctx, normalized)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, userErr.ErrEmailAlreadyExists
	}

	// 5. 更新资料
	if err := u.UpdateEmail(normalized); err != nil {
		return nil, err
	}

	// 6. 按列持久化：本用例只改 email 与 email_verified，就只写这两列（+ updated_at）。
	// 整行 Save 会把 u 读取之后由并发登录推进的 failed_attempts / locked_until 抹回快照，
	// 一次换绑邮箱就能顺手给被临时锁定的账号解了锁。
	if err := s.userRepo.UpdateEmail(ctx, u.ID, normalized); err != nil {
		return nil, err
	}

	// 7. 发布领域事件（旁路投递，失败不阻断主流程）
	appevent.TryPublish(ctx, s.eventBus, user.NewUserProfileUpdatedEvent(u.ID, u.Email))

	return toUserDTO(u), nil
}
