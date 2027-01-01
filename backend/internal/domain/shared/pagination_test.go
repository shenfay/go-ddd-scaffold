package shared

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPageNormalizeDefaultsAndCeiling 未给或给负数时取默认页大小，超上限时报错而非静默截断。
//
// 静默把 limit=1000 改成 100 会让调用方把"少返回"当成"总量就这么多"，
// 分页组件据此算出的总页数因此不可信；宁可让请求显式失败。
func TestPageNormalizeDefaultsAndCeiling(t *testing.T) {
	cases := []struct {
		name    string
		in      Page
		want    Page
		wantErr error
	}{
		{"零值取默认", Page{}, Page{Limit: DefaultPageSize}, nil},
		{"负页大小取默认", Page{Limit: -5}, Page{Limit: DefaultPageSize}, nil},
		{"上限内原样保留", Page{Limit: MaxPageSize, Offset: 40}, Page{Limit: MaxPageSize, Offset: 40}, nil},
		{"超限报错", Page{Limit: MaxPageSize + 1}, Page{}, ErrPageLimitExceeded},
		// 负偏移不再静默归零：它与越界同属非法输入，clamp 会把参数错误
		// 伪装成合法的首页查询，与整个分页契约"拒绝而非兜底"的口径矛盾
		{"负偏移报错", Page{Limit: 10, Offset: -100}, Page{}, ErrPageOffsetNegative},
		{"负偏移不留隐式通过", Page{Limit: -5, Offset: -1}, Page{}, ErrPageOffsetNegative},
		// 深分页上界：恰好等于上限合法（无“多一页就拒绝”的差一错位），
		// 越过一格即拒绝，拦住 page=1000000 这类成本随表放大的构造
		{"偏移恰好到上界", Page{Limit: 20, Offset: MaxOffset}, Page{Limit: 20, Offset: MaxOffset}, nil},
		{"偏移越界报错", Page{Limit: 20, Offset: MaxOffset + 1}, Page{}, ErrPageOffsetExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.in.Normalize()

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestTimeRangeNormalize 闭开区间只校验方向；零值表示该侧不设界。
//
// from==to 是合法的空区间而不是错误：调用方按"某一时刻"筛选时这是常见写法。
func TestTimeRangeNormalize(t *testing.T) {
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		in      TimeRange
		wantErr error
	}{
		{"两端均不设界", TimeRange{}, nil},
		{"只有起点", TimeRange{From: base}, nil},
		{"只有终点", TimeRange{To: base}, nil},
		{"起点早于终点", TimeRange{From: base, To: base.Add(time.Hour)}, nil},
		{"起点等于终点", TimeRange{From: base, To: base}, nil},
		{"起点晚于终点", TimeRange{From: base.Add(time.Hour), To: base}, ErrTimeRangeInverted},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.in.Normalize()
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// TestNormalizeActions 过滤列表去空白、保序，并在数量超限时拒绝。
func TestNormalizeActions(t *testing.T) {
	got, err := NormalizeActions([]string{"USER.LOGIN", "", "   ", "USER.LOGOUT"})
	require.NoError(t, err)
	assert.Equal(t, []string{"USER.LOGIN", "USER.LOGOUT"}, got, "空白项应被丢弃且顺序保持稳定")

	empty, err := NormalizeActions(nil)
	require.NoError(t, err)
	assert.Nil(t, empty, "无过滤项时返回 nil，使零值条件归一后仍为零值")

	blanks, err := NormalizeActions([]string{"", "  "})
	require.NoError(t, err)
	assert.Nil(t, blanks, "只剩空白项时同样视为无条件")

	oversized := make([]string, MaxFilters+1)
	for i := range oversized {
		oversized[i] = strings.Repeat("A", 4)
	}
	_, err = NormalizeActions(oversized)
	assert.ErrorIs(t, err, ErrTooManyFilters)
}
