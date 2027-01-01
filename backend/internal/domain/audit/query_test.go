package audit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
)

// TestQueryNormalize 校验集中在 Normalize：仓储实现只面对已合法的条件下，
// 才不会出现"某条分支漏判上限"这种只在特定参数组合下暴露的缺陷。
func TestQueryNormalize(t *testing.T) {
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		in      Query
		want    Query
		wantErr error
	}{
		{
			name: "补齐默认分页",
			in:   Query{UserID: " u1 "},
			want: Query{UserID: "u1", Page: shared.Page{Limit: shared.DefaultPageSize}},
		},
		{
			name:    "条数超上限",
			in:      Query{Page: shared.Page{Limit: shared.MaxPageSize + 1}},
			wantErr: shared.ErrPageLimitExceeded,
		},
		{
			name:    "非法状态",
			in:      Query{Status: Status("MAYBE")},
			wantErr: ErrInvalidStatus,
		},
		{
			name: "合法状态两侧去空白",
			in:   Query{Status: Status(" FAILED ")},
			want: Query{Status: StatusFailed, Page: shared.Page{Limit: shared.DefaultPageSize}},
		},
		{
			name:    "时间区间反向",
			in:      Query{TimeRange: shared.TimeRange{From: base, To: base.Add(-time.Hour)}},
			wantErr: shared.ErrTimeRangeInverted,
		},
		{
			name: "过滤动作去空白",
			in:   Query{Actions: []string{"USER.LOGIN", ""}},
			want: Query{Actions: []string{"USER.LOGIN"}, Page: shared.Page{Limit: shared.DefaultPageSize}},
		},
		{
			name:    "过滤动作过多",
			in:      Query{Actions: make([]string, shared.MaxFilters+1)},
			wantErr: shared.ErrTooManyFilters,
		},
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

// TestQueryNormalizeIsNonMutating Normalize 返回副本而不改写入参：
// 调用方据此仍可拿到原始请求值用于回显与日志，排查时不会被"已被改过的条件"误导。
func TestQueryNormalizeIsNonMutating(t *testing.T) {
	in := Query{UserID: " u1 ", Page: shared.Page{Limit: -1, Offset: 5}}
	_, err := in.Normalize()
	require.NoError(t, err)

	assert.Equal(t, " u1 ", in.UserID)
	assert.Equal(t, -1, in.Page.Limit)
	assert.Equal(t, 5, in.Page.Offset)

	// 报错路径同样不得污染入参：负偏移现在显式拒绝，但回显原始值的契约不变
	bad := Query{UserID: " u1 ", Page: shared.Page{Limit: 10, Offset: -5}}
	_, err = bad.Normalize()
	assert.ErrorIs(t, err, shared.ErrPageOffsetNegative)
	assert.Equal(t, -5, bad.Page.Offset)
}
