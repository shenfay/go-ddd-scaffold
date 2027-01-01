package retention

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
)

// fakeActivity activity.Repository 的最小内存实现：
// 只演"还有多少过期行可删"，按 limit 切批返回，验证调用方的循环协议。
type fakeActivity struct {
	expired   int64     // 截至 cutoff 前仍有待删的行数
	limit     int       // 断言仓储收到的批上限
	cutoff    time.Time // 断言水位
	errOnCall int       // 第 N 次调用返回错误（0 表示不报错）
	calls     int       // DeleteBefore 实际被调次数
	seen      []int     // 每批收到的 limit
}

func (f *fakeActivity) Save(context.Context, *activity.ActivityLog) error { return nil }

func (f *fakeActivity) List(context.Context, activity.Query) ([]*activity.ActivityLog, int64, error) {
	return nil, 0, nil
}

func (f *fakeActivity) DeleteBefore(_ context.Context, before time.Time, limit int) (int64, error) {
	f.calls++
	f.seen = append(f.seen, limit)
	f.cutoff = before
	if f.errOnCall == f.calls {
		return 0, errors.New("boom")
	}
	if f.expired <= int64(limit) {
		deleted := f.expired
		f.expired = 0
		return deleted, nil
	}
	f.expired -= int64(limit)
	return int64(limit), nil
}

func TestCleanupDisabledIsNoop(t *testing.T) {
	repo := &fakeActivity{expired: 100}
	svc := NewService(repo, Params{ActivityDays: 0, BatchSize: 10})

	res, err := svc.Cleanup(context.Background(), time.Now())
	if err != nil || res.ActivityDeleted != 0 || repo.calls != 0 {
		t.Fatalf("days=0 必须完全不动仓储: res=%+v calls=%d err=%v", res, repo.calls, err)
	}
}

func TestCleanupLoopsUntilShortBatch(t *testing.T) {
	repo := &fakeActivity{expired: 5}
	svc := NewService(repo, Params{ActivityDays: 90, BatchSize: 2})

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	res, err := svc.Cleanup(context.Background(), now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 2+2+1：第三批不满额即停，不能再发起第四次
	if res.ActivityDeleted != 5 || res.Rounds != 3 {
		t.Fatalf("期望删 5 行 3 轮，实际 %+v", res)
	}
	wantCutoff := now.AddDate(0, 0, -90)
	if !repo.cutoff.Equal(wantCutoff) {
		t.Fatalf("删除水位应为 now-90d，实际 %v", repo.cutoff)
	}
	for _, limit := range repo.seen {
		if limit != 2 {
			t.Fatalf("每批 limit 必须固定为 BatchSize，实际 %v", repo.seen)
		}
	}
}

func TestCleanupPropagatesRepoErrorWithPartialCount(t *testing.T) {
	repo := &fakeActivity{expired: 10, errOnCall: 2}
	svc := NewService(repo, Params{ActivityDays: 30, BatchSize: 4})

	res, err := svc.Cleanup(context.Background(), time.Now())
	// 第一批成功删 4，第二批报错：已删计数必须随错误返回，供日志定位中断点
	if err == nil {
		t.Fatal("仓储错误必须透传，不能吞掉当 noop")
	}
	if res.ActivityDeleted != 4 || repo.calls != 2 {
		t.Fatalf("期望中断于第 2 轮且保留部分计数，实际 %+v calls=%d", res, repo.calls)
	}
}

func TestCleanupHonoursContextCancellation(t *testing.T) {
	repo := &fakeActivity{expired: 1000}
	svc := NewService(repo, Params{ActivityDays: 90, BatchSize: 10})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 已取消：循环顶部的 ctx.Err() 必须截停，不把千行清理跑完

	_, err := svc.Cleanup(ctx, time.Now())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消信号必须透传，实际 err=%v", err)
	}
}
