package user

import (
	"context"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/app/appevent"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// CreateUserCommand 创建用户命令
type CreateUserCommand struct {
	Email    string
	Password string
}

// UpdateProfileCommand 更新资料命令
type UpdateProfileCommand struct {
	UserID string
	Email  string
}

// UserDTO 用户数据传输对象
type UserDTO struct {
	ID            string     `json:"id"`
	Email         string     `json:"email"`
	EmailVerified bool       `json:"email_verified"`
	Locked        bool       `json:"locked"`
	LastLoginAt   *time.Time `json:"last_login_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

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

// CreateUser 创建用户
func (s *Service) CreateUser(ctx context.Context, cmd CreateUserCommand) (*UserDTO, error) {
	// 1. 创建领域实体（邮箱在此规范化）
	u, err := user.NewUser(cmd.Email, cmd.Password)
	if err != nil {
		return nil, err
	}

	// 2. 以规范化后的邮箱查重
	if s.userRepo.ExistsByEmail(ctx, u.Email) {
		return nil, userErr.ErrEmailAlreadyExists
	}

	// 3. 持久化
	if err := s.userRepo.Save(ctx, u); err != nil {
		return nil, err
	}

	// 4. 发布领域事件（旁路投递，失败不阻断主流程）
	appevent.TryPublish(ctx, s.eventBus, user.NewUserRegisteredEvent(u.ID, u.Email))

	// 5. 返回 DTO
	return toUserDTO(u), nil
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

	// 2. 换绑邮箱前先查占用，避免直接撞上唯一索引后返回 500
	if cmd.Email != u.Email && s.userRepo.ExistsByEmail(ctx, cmd.Email) {
		return nil, userErr.ErrEmailAlreadyExists
	}

	// 3. 更新资料
	if err := u.UpdateEmail(cmd.Email); err != nil {
		return nil, err
	}

	// 4. 持久化
	if err := s.userRepo.Save(ctx, u); err != nil {
		return nil, err
	}

	// 5. 发布领域事件（旁路投递，失败不阻断主流程）
	appevent.TryPublish(ctx, s.eventBus, user.NewUserProfileUpdatedEvent(u.ID, u.Email))

	return toUserDTO(u), nil
}

// toUserDTO 实体转DTO
func toUserDTO(u *user.User) *UserDTO {
	return &UserDTO{
		ID:            u.ID,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
		Locked:        u.Locked,
		LastLoginAt:   u.LastLoginAt,
		CreatedAt:     u.CreatedAt,
		UpdatedAt:     u.UpdatedAt,
	}
}
