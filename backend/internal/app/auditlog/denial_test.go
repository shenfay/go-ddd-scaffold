package auditlog

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 拒绝记录器的价值全在"记下来但没有被写爆"这个平衡上，因此测试围绕三件事：
// 写入形状是否可用于检索、去重是否只吞重复而不吞差异、失败是否真的不外溢。

func newDenialRecorder(repo audit.Repository) *DenialRecorder {
	return NewDenialRecorder(repo)
}

func adminDenial(actor, route string) AccessDenial {
	return AccessDenial{ActorID: actor, Scope: DenialScopeAdmin, Method: "PATCH", Route: route, IP: "203.0.113.9"}
}

// TestDenialRecorderWritesRetrievableRecord 落库形状必须能按 action + 执行者检索。
//
// email 留空是刻意的：越权者不一定填过邮箱，按 email 建索引会漏掉整类事件，
// 而 actor_id 来自已校验的登录态，是唯一可靠的关联键。
func TestDenialRecorderWritesRetrievableRecord(t *testing.T) {
	repo := &fakeAuditRepo{}
	newDenialRecorder(repo).RecordAccessDenied(context.Background(), adminDenial("user-1", "/api/v1/admin/users"))

	require.Len(t, repo.logs, 1)
	got := repo.logs[0]
	assert.Equal(t, ActionAdminDenied, got.Action)
	assert.Equal(t, audit.StatusFailed, got.Status)
	assert.Equal(t, "user-1", got.UserID)
	assert.Empty(t, got.Email)
	assert.Equal(t, "203.0.113.9", got.IP)
	assert.Equal(t, "/api/v1/admin/users", got.Metadata["route"])
	assert.Equal(t, "PATCH", got.Metadata["method"])
}

// TestDenialRecorderOwnershipScopeGetsOwnAction 水平越权必须落在独立 action 上，
// 否则管理端事件流里分不清"试探权限"与"换别人的 ID"。
func TestDenialRecorderOwnershipScopeGetsOwnAction(t *testing.T) {
	repo := &fakeAuditRepo{}
	newDenialRecorder(repo).RecordAccessDenied(context.Background(), AccessDenial{
		ActorID: "user-1",
		Scope:   DenialScopeOwnership,
		Method:  "GET",
		Route:   "/api/v1/users/:id",
	})

	require.Len(t, repo.logs, 1)
	assert.Equal(t, ActionOwnershipDenied, repo.logs[0].Action)
}

// TestDenialRecorderDedupsOnlyExactRepeats 去重只该吞"同一人对同一端点"的重放。
//
// 换路由、换执行者、换越权类型都必须是新事件——把它们混成一个键，
// 等于让攻击者用一次高频试探顺手屏蔽掉自己后续的其它试探。
func TestDenialRecorderDedupsOnlyExactRepeats(t *testing.T) {
	cases := []struct {
		name   string
		second AccessDenial
		want   int
	}{
		{"完全重复被吞", adminDenial("user-1", "/api/v1/admin/users"), 1},
		{"换路由要记", adminDenial("user-1", "/api/v1/admin/security-events"), 2},
		{"换人要记", adminDenial("user-2", "/api/v1/admin/users"), 2},
		{"换越权类型要记", AccessDenial{ActorID: "user-1", Scope: DenialScopeOwnership, Method: "GET", Route: "/api/v1/admin/users"}, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeAuditRepo{}
			d := newDenialRecorder(repo)
			d.RecordAccessDenied(context.Background(), adminDenial("user-1", "/api/v1/admin/users"))
			d.RecordAccessDenied(context.Background(), tc.second)

			assert.Len(t, repo.logs, tc.want)
		})
	}
}

// TestDenialRecorderRecordsAfterWindow 窗口过后同一人同一端点仍可再记一条。
//
// 把 window 调成负数等价于"上次记录已经很旧"，比 sleep 一个真实窗口快且不会因
// 调度抖动偶发失败——这条测的是时间判定，不是时钟本身。
func TestDenialRecorderRecordsAfterWindow(t *testing.T) {
	repo := &fakeAuditRepo{}
	d := newDenialRecorder(repo)
	d.RecordAccessDenied(context.Background(), adminDenial("user-1", "/api/v1/admin/users"))
	require.Len(t, repo.logs, 1)

	d.window = -time.Second
	d.RecordAccessDenied(context.Background(), adminDenial("user-1", "/api/v1/admin/users"))
	assert.Len(t, repo.logs, 2, "节流只该限制频率，不该变成永久静默")
}

// TestDenialRecorderPrunesExpiredKeys 水位清理只该掉过期键，活跃键与刚写入的键必须留住。
//
// 去重表规模应聚在“活跃试探者”量级，而不是进程启动以来的累计去重人数；
// 但若把未过期的键一并清掉，攻击者就能靠制造水位线来洗掉别人的限流。
func TestDenialRecorderPrunesExpiredKeys(t *testing.T) {
	repo := &fakeAuditRepo{}
	d := newDenialRecorder(repo)

	stale := utils.Now().Add(-time.Hour)
	for i := 0; i < denialKeysHighWater; i++ {
		d.seen[joinDenialKey("old-"+strconv.Itoa(i), DenialScopeAdmin, "/api/v1/admin/users")] = stale
	}
	liveKey := joinDenialKey("live-1", DenialScopeAdmin, "/api/v1/admin/users")
	d.seen[liveKey] = utils.Now()

	d.RecordAccessDenied(context.Background(), adminDenial("fresh", "/api/v1/admin/users"))

	assert.Contains(t, d.seen, liveKey, "仍在窗口内的键不该被水位清理干掉")
	assert.Len(t, d.seen, 2, "水位线之上应只留下未过期的键")
	assert.Len(t, repo.logs, 1)
}

// TestDenialRecorderNeverPanicsWithoutRepo 没接审计仓储时必须退化为无操作：
// 下游可以不用安全事件查询，但不能因此让每个 403 崩掉请求。
func TestDenialRecorderNeverPanicsWithoutRepo(t *testing.T) {
	assert.NotPanics(t, func() {
		newDenialRecorder(nil).RecordAccessDenied(context.Background(), adminDenial("u", "/r"))
	})

	var nilRecorder *DenialRecorder
	assert.NotPanics(t, func() {
		nilRecorder.RecordAccessDenied(context.Background(), adminDenial("u", "/r"))
	})
}

// TestDenialRecorderSwallowsPersistenceFailure 审计写失败只能记日志。
//
// 让一次写失败往上抛，等于把 403 变成 500，被攻击者会误以为自己的越权尝试
// 触达了业务逻辑；而这恰恰是这条记录最不该误导的地方。
func TestDenialRecorderSwallowsPersistenceFailure(t *testing.T) {
	repo := &failingAuditRepo{err: errors.New("disk full")}
	assert.NotPanics(t, func() {
		newDenialRecorder(repo).RecordAccessDenied(context.Background(), adminDenial("user-1", "/api/v1/admin/users"))
	})
}

// failingAuditRepo 写入必定失败的仓储替身
type failingAuditRepo struct{ err error }

func (r *failingAuditRepo) Save(context.Context, *audit.AuditLog) error { return r.err }

func (r *failingAuditRepo) List(context.Context, audit.Query) ([]*audit.AuditLog, int64, error) {
	return nil, 0, nil
}

// TestDenialRecorderRegistersKeyOnlyAfterWriteSuccess 去重键只在审计写入成功后才登记。
//
// 写失败时键必须不存在，否则同一人在 60s 窗口内的后续越权会“既没落审计也被抑制”：
// 去重是限流，但丢失一条安全事件比多记一条严重。因此写失败后下一次仍会调 repo。
func TestDenialRecorderRegistersKeyOnlyAfterWriteSuccess(t *testing.T) {
	ctx := context.Background()
	repo := &countingAuditRepo{err: errors.New("disk full")}
	d := newDenialRecorder(repo)
	denial := adminDenial("user-1", "/api/v1/admin/users")
	key := joinDenialKey("user-1", DenialScopeAdmin, "/api/v1/admin/users")

	d.RecordAccessDenied(ctx, denial)
	assert.Equal(t, 1, repo.calls, "首次尝试应调用一次写入")
	assert.NotContains(t, d.seen, key, "写失败不得占住去重窗口")

	// 窗口未过，但因为上次没落成功，下一次仍会尝试落审计
	d.RecordAccessDenied(ctx, denial)
	assert.Equal(t, 2, repo.calls, "写失败后下一次同类越权仍会尝试落审计")

	// 恢复写入：成功后键才被登记，随后的重复才被去重吞掉
	repo.err = nil
	d.RecordAccessDenied(ctx, denial)
	assert.Equal(t, 3, repo.calls)
	assert.Contains(t, d.seen, key, "写成功后才登记去重键")

	d.RecordAccessDenied(ctx, denial)
	assert.Equal(t, 3, repo.calls, "写成功进入窗口后，重复才应被去重")
}

// countingAuditRepo 可切换写入结果并记录调用次数的仓储替身
type countingAuditRepo struct {
	err   error
	calls int
}

func (r *countingAuditRepo) Save(context.Context, *audit.AuditLog) error {
	r.calls++
	return r.err
}

func (r *countingAuditRepo) List(context.Context, audit.Query) ([]*audit.AuditLog, int64, error) {
	return nil, 0, nil
}
