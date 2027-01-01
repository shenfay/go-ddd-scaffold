package authentication

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainuser "github.com/shenfay/go-ddd-scaffold/internal/domain/user"
)

// TestToUserResponseTimeFormat 锁定对外时间契约：秒级 RFC3339 字符串。
//
// 这条断言存在的意义是防止有人把字段改回 time.Time——那会让 JSON 变成
// RFC3339Nano，与 /users/me、/admin/users 的格式分裂成两套解析逻辑。
func TestToUserResponseTimeFormat(t *testing.T) {
	created := time.Date(2027, 1, 2, 15, 4, 5, 123456789, time.UTC)
	lastLogin := created.Add(-time.Hour)

	u := &domainuser.User{
		ID:          "u_1",
		Email:       "a@b.com",
		LastLoginAt: &lastLogin,
		CreatedAt:   created,
	}

	resp := ToUserResponse(u)
	require.NotNil(t, resp)

	// 秒级精度：不含纳秒尾零
	assert.Equal(t, "2027-01-02T15:04:05Z", resp.CreatedAt)
	assert.Equal(t, "2027-01-02T14:04:05Z", resp.LastLoginAt)
}

// TestToUserResponseNilLastLogin 从未登录时字段应为空串（配合 omitempty 从 JSON 消失），
// 而不是 "0001-01-01T00:00:00Z" 这类零值时间
func TestToUserResponseNilLastLogin(t *testing.T) {
	u := &domainuser.User{
		ID:        "u_1",
		Email:     "a@b.com",
		CreatedAt: time.Now(),
	}

	resp := ToUserResponse(u)
	require.NotNil(t, resp)
	assert.Empty(t, resp.LastLoginAt)
}

// TestToUserResponseNilInput 防御 nil 实体不 panic
func TestToUserResponseNilInput(t *testing.T) {
	assert.Nil(t, ToUserResponse(nil))
	assert.Nil(t, ToAuthResponse(nil))
}
