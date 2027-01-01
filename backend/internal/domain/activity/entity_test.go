package activity

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// TestNew 构造即定稿：ID、动作、时间、可写 metadata 一次到位。
func TestNew(t *testing.T) {
	l := New("u1", "  USER.LOGIN  ")

	require.NotEmpty(t, l.ID)
	assert.Equal(t, "u1", l.UserID)
	assert.Equal(t, "USER.LOGIN", l.Action)
	assert.WithinDuration(t, utils.Now(), l.CreatedAt, time.Minute)
	require.NotNil(t, l.Metadata)
	assert.NotPanics(t, func() { l.WithMetadata("ip", "203.0.113.9") })
}

// TestWithMetadataGuards 空 key 忽略、nil map 惰性初始化，与审计侧同一套约束。
func TestWithMetadataGuards(t *testing.T) {
	l := New("u1", "USER.LOGIN")
	l.WithMetadata("", "v")
	assert.Empty(t, l.Metadata)

	l.Metadata = nil
	require.NotPanics(t, func() { l.WithMetadata("device", "mobile") })
	assert.Equal(t, "mobile", l.Metadata["device"])
}

// TestOccurredAtZeroKeepsConstructionTime 零值不应把活动时间的轴心抹到公元元年。
func TestOccurredAtZeroKeepsConstructionTime(t *testing.T) {
	occurred := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	assert.True(t, New("u1", "USER.LOGIN").OccurredAt(occurred).CreatedAt.Equal(occurred))
	assert.WithinDuration(t, utils.Now(), New("u1", "USER.LOGIN").OccurredAt(time.Time{}).CreatedAt, time.Minute)
}

// TestQueryNormalize 分页与区间规则与审计侧一致，只是没有状态维度。
func TestQueryNormalize(t *testing.T) {
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	got, err := Query{UserID: " u1 ", Actions: []string{"USER.LOGIN", " "}, Page: shared.Page{Offset: -3}}.Normalize()
	require.NoError(t, err)
	assert.Equal(t, Query{
		UserID:  "u1",
		Actions: []string{"USER.LOGIN"},
		Page:    shared.Page{Limit: shared.DefaultPageSize},
	}, got)

	_, err = Query{Page: shared.Page{Limit: shared.MaxPageSize + 1}}.Normalize()
	assert.ErrorIs(t, err, shared.ErrPageLimitExceeded)

	_, err = Query{TimeRange: shared.TimeRange{From: base, To: base.Add(-time.Hour)}}.Normalize()
	assert.ErrorIs(t, err, shared.ErrTimeRangeInverted)
}
