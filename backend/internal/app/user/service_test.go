package user

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared/events"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/user"
	userErr "github.com/shenfay/go-ddd-scaffold/pkg/errors/user"
)

// 这三个方法目前没有 HTTP 端点接（自持资料接口属后续批次），但它们是模板交付给
// 下游的参考装配：一旦口径漂移，下游照抄的就是错的。因此按行为逐条钉住，
// 尤其是邮箱归一与"幂等重试不落库不发事件"这两条容易在重构中被抹掉的规则。

// collected 取出某类领域事件，避免每加一种事件就多写一个访问器
func collected[T events.DomainEvent](b *fakeBus) []T {
	var out []T
	for _, evt := range b.published {
		if e, ok := evt.(T); ok {
			out = append(out, e)
		}
	}

	return out
}

func TestCreateUserNormalizesEmailAndPublishes(t *testing.T) {
	repo := newFakeRepo()
	svc, bus := newTestService(repo)

	summary, err := svc.CreateUser(context.Background(), CreateUserCommand{
		Email: "  New@Example.COM ", Password: "Password123!",
	})
	require.NoError(t, err)

	assert.Equal(t, "new@example.com", summary.Email, "大小写与空白必须在入口就归一")
	assert.Equal(t, user.RoleUser.String(), summary.Role)
	assert.False(t, summary.Locked)

	registers := collected[*user.UserRegistered](bus)
	require.Len(t, registers, 1)
	assert.Equal(t, "new@example.com", registers[0].Email, "事件带的是归一后的邮箱，否则审计与真实账号对不上")
}

func TestCreateUserRejectsExistingEmail(t *testing.T) {
	// 库里的邮箱已是小写（写入时归一 + 迁移 009 洗存量）；否则这道预检
	// 命中不了大小写变体，只能等唯一约束——Postgres 的 UNIQUE 同样是精确匹配
	repo := newFakeRepo(newUser("u-1", "alice@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	_, err := svc.CreateUser(context.Background(), CreateUserCommand{
		Email: "alice@example.com", Password: "Password123!",
	})
	assert.ErrorIs(t, err, userErr.ErrEmailAlreadyExists)
	assert.Empty(t, collected[*user.UserRegistered](bus), "被拒的建号不得留下注册事件")
}

func TestCreateUserPropagatesRepoError(t *testing.T) {
	repo := newFakeRepo()
	repo.createErr = userErr.ErrEmailAlreadyExists
	svc, _ := newTestService(repo)

	// 并发双双通过预检时，唯一约束的冲突由仓储翻译后原样透出（落到 409 而非 500）
	_, err := svc.CreateUser(context.Background(), CreateUserCommand{
		Email: "new@example.com", Password: "Password123!",
	})
	assert.ErrorIs(t, err, userErr.ErrEmailAlreadyExists)
}

func TestCreateUserRejectsWeakPassword(t *testing.T) {
	repo := newFakeRepo()
	svc, _ := newTestService(repo)

	_, err := svc.CreateUser(context.Background(), CreateUserCommand{Email: "a@b.com", Password: "short"})
	require.Error(t, err)
	assert.Zero(t, len(repo.users), "校验失败不得留下半条记录")
}

func TestGetUserByIDNotFound(t *testing.T) {
	svc, _ := newTestService(newFakeRepo())

	_, err := svc.GetUserByID(context.Background(), "ghost")
	assert.ErrorIs(t, err, userErr.ErrNotFound, "仓储哨兵要原样透出以便落到 404")
}

// TestUpdateProfileIsNoOpWhenEmailUnchanged 幂等重试不得产生写入与事件。
//
// 客户端重试一次 PATCH 就多出一次"资料更新"审计，时间线会被假轨迹灌满，
// 真正那次换绑反而淹在里面。
func TestUpdateProfileIsNoOpWhenEmailUnchanged(t *testing.T) {
	repo := newFakeRepo(newUser("u-1", "alice@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	dto, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "u-1", Email: "alice@example.com",
	})
	require.NoError(t, err)
	assert.Equal(t, "alice@example.com", dto.Email)
	assert.Zero(t, repo.updates, "无实质变更不应写库")
	assert.Empty(t, collected[*user.UserProfileUpdated](bus))
}

// TestUpdateProfileNoOpSurvivesCaseDifference 大小写不同但归一后相同，同样算无变更。
//
// 这条是邮箱整体小写归一的直接收益：没有归一，用户改回"另一种写法"就会被记成一次换绑，
// 还会顺手清掉邮箱已验证状态。
func TestUpdateProfileNoOpSurvivesCaseDifference(t *testing.T) {
	repo := newFakeRepo(newUser("u-1", "alice@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	dto, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "u-1", Email: "Alice@Example.com",
	})
	require.NoError(t, err)
	assert.Equal(t, "alice@example.com", dto.Email)
	assert.Zero(t, repo.updates)
	assert.Empty(t, collected[*user.UserProfileUpdated](bus))
}

func TestUpdateProfilePersistsAndPublishes(t *testing.T) {
	repo := newFakeRepo(newUser("u-1", "old@example.com", user.RoleUser))
	svc, bus := newTestService(repo)

	dto, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "u-1", Email: "  New@Example.COM ",
	})
	require.NoError(t, err)
	assert.Equal(t, "new@example.com", dto.Email)
	assert.Equal(t, 1, repo.updates)
	assert.False(t, dto.EmailVerified, "换邮箱后原验证结果不再成立")

	updates := collected[*user.UserProfileUpdated](bus)
	require.Len(t, updates, 1)
	assert.Equal(t, "new@example.com", updates[0].Email)
}

func TestUpdateProfileRejectsTakenEmail(t *testing.T) {
	repo := newFakeRepo(
		newUser("u-1", "me@example.com", user.RoleUser),
		newUser("u-2", "taken@example.com", user.RoleUser),
	)
	svc, bus := newTestService(repo)

	_, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "u-1", Email: "TAKEN@example.com",
	})
	assert.ErrorIs(t, err, userErr.ErrEmailAlreadyExists)
	assert.Zero(t, repo.updates, "被拒的换绑不得改动账号")
	assert.Empty(t, collected[*user.UserProfileUpdated](bus))
}

func TestUpdateProfileUnknownUser(t *testing.T) {
	svc, _ := newTestService(newFakeRepo())

	_, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "ghost", Email: "who@example.com",
	})
	assert.ErrorIs(t, err, userErr.ErrNotFound)
}

func TestUpdateProfilePropagatesRepoError(t *testing.T) {
	repo := newFakeRepo(newUser("u-1", "old@example.com", user.RoleUser))
	repo.updateErr = userErr.ErrNotFound
	svc, bus := newTestService(repo)

	_, err := svc.UpdateProfile(context.Background(), UpdateProfileCommand{
		UserID: "u-1", Email: "new@example.com",
	})
	require.Error(t, err)
	assert.Empty(t, collected[*user.UserProfileUpdated](bus), "写入失败时不能宣布资料已更新")
}
