package auditlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/audit"
	"github.com/shenfay/go-ddd-scaffold/internal/domain/shared"
	"github.com/shenfay/go-ddd-scaffold/pkg/utils"
)

// 应用层单测用内存替身验证编排规则：SQL 行为属于仓储，
// 这一层要守住的是"身份覆盖、条件归一、视图映射"三件事。

// fakeAuditRepo audit.Repository 的内存实现，记录最近一次收到的查询条件
type fakeAuditRepo struct {
	logs      []*audit.AuditLog
	total     int64
	lastQuery audit.Query
	calls     int
	listErr   error
}

func (r *fakeAuditRepo) Save(_ context.Context, log *audit.AuditLog) error {
	r.logs = append(r.logs, log)
	return nil
}

func (r *fakeAuditRepo) List(_ context.Context, q audit.Query) ([]*audit.AuditLog, int64, error) {
	r.calls++
	r.lastQuery = q
	if r.listErr != nil {
		return nil, 0, r.listErr
	}
	return r.logs, r.total, nil
}

// fakeActivityRepo activity.Repository 的内存实现
type fakeActivityRepo struct {
	logs      []*activity.ActivityLog
	total     int64
	lastQuery activity.Query
	calls     int
}

func (r *fakeActivityRepo) Save(_ context.Context, log *activity.ActivityLog) error {
	r.logs = append(r.logs, log)
	return nil
}

func (r *fakeActivityRepo) List(_ context.Context, q activity.Query) ([]*activity.ActivityLog, int64, error) {
	r.calls++
	r.lastQuery = q
	return r.logs, r.total, nil
}

func newService() (*QueryService, *fakeAuditRepo, *fakeActivityRepo) {
	auditRepo := &fakeAuditRepo{}
	activityRepo := &fakeActivityRepo{}
	return NewQueryService(auditRepo, activityRepo), auditRepo, activityRepo
}

// TestListSecurityEventsRejectsMissingActor 身份缺失必须显式报错。
//
// 原实现把空 user_id 直接送进 SQL，接口恒返回 200 + 空列表，缺陷完全不可见；
// 这条断言保证同类遗漏在第一次调用就暴露。
func TestListSecurityEventsRejectsMissingActor(t *testing.T) {
	svc, auditRepo, activityRepo := newService()

	for _, actor := range []string{"", "   "} {
		_, err := svc.ListSecurityEvents(context.Background(), actor, audit.Query{})
		require.ErrorIs(t, err, ErrMissingActor)
	}
	assert.Zero(t, auditRepo.calls, "身份非法时不应触达仓储")

	_, err := svc.ListActivity(context.Background(), "", activity.Query{})
	assert.ErrorIs(t, err, ErrMissingActor)
	assert.Zero(t, activityRepo.calls)
}

// TestListSecurityEventsForcesActorScope 查询条件里的 UserID 一定被调用者身份覆盖。
//
// 这是越权读取的唯一防线：若允许客户端经由 Query 结构指定他人 ID，
// 审计记录中的登录失败与账号锁定就成了可横向窥探的信息。
func TestListSecurityEventsForcesActorScope(t *testing.T) {
	svc, auditRepo, activityRepo := newService()

	_, err := svc.ListSecurityEvents(context.Background(), "me", audit.Query{UserID: "victim"})
	require.NoError(t, err)
	assert.Equal(t, "me", auditRepo.lastQuery.UserID, "调用者身份必须覆盖查询条件里的 UserID")

	// 身份两侧的空白一并归一，避免 "me " 与 "me" 被当成两个用户
	_, err = svc.ListActivity(context.Background(), " me ", activity.Query{UserID: "victim"})
	require.NoError(t, err)
	assert.Equal(t, "me", activityRepo.lastQuery.UserID)
}

// TestListSecurityEventsNormalizesPaging 分页缺省与上限在此层生效
func TestListSecurityEventsNormalizesPaging(t *testing.T) {
	svc, auditRepo, _ := newService()

	_, err := svc.ListSecurityEvents(context.Background(), "u1", audit.Query{})
	require.NoError(t, err)
	assert.Equal(t, shared.DefaultPageSize, auditRepo.lastQuery.Page.Limit)
	assert.Equal(t, "u1", auditRepo.lastQuery.UserID)

	_, err = svc.ListSecurityEvents(context.Background(), "u1", audit.Query{
		Page: shared.Page{Limit: shared.MaxPageSize + 1},
	})
	assert.ErrorIs(t, err, shared.ErrPageLimitExceeded)

	_, err = svc.ListSecurityEvents(context.Background(), "u1", audit.Query{Status: audit.Status("MAYBE")})
	assert.ErrorIs(t, err, audit.ErrInvalidStatus)
}

// TestListSecurityEventsMapsResponse 领域字段逐项映射到对外视图，total 与分页回显一致
func TestListSecurityEventsMapsResponse(t *testing.T) {
	occurred := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	record := audit.NewFailed("u1", "a@b.com", "USER.LOGIN.FAILED").
		FromRequest("203.0.113.9", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Mobile/15E148").
		OccurredAt(occurred).
		WithMetadata("reason", "invalid_credentials")

	svc, auditRepo, _ := newService()
	auditRepo.logs = []*audit.AuditLog{record}
	auditRepo.total = 137

	page, err := svc.ListSecurityEvents(context.Background(), "u1", audit.Query{
		Status: audit.StatusFailed,
		Page:   shared.Page{Limit: 5, Offset: 10},
	})
	require.NoError(t, err)

	assert.Equal(t, int64(137), page.Total)
	assert.Equal(t, 5, page.Limit)
	assert.Equal(t, 10, page.Offset)
	require.Len(t, page.Items, 1)

	item := page.Items[0]
	assert.Equal(t, record.ID, item.ID)
	assert.Equal(t, "u1", item.UserID)
	assert.Equal(t, "a@b.com", item.Email)
	assert.Equal(t, "USER.LOGIN.FAILED", item.Action)
	assert.Equal(t, "FAILED", item.Status)
	assert.Equal(t, "203.0.113.9", item.IP)
	assert.Equal(t, "mobile", item.Device)
	assert.Equal(t, "invalid_credentials", item.Metadata["reason"])
	// 时间只校"能否还原到同一时刻"：FormatRFC3339 会带上本地时区偏移，
	// 写死 Z 后缀会让测试在 UTC+8 环境里假阳性地失败
	parsed, err := utils.ParseRFC3339(item.CreatedAt)
	require.NoError(t, err)
	assert.True(t, parsed.Equal(occurred), "created_at 必须原样表达事件发生时刻")
	assert.Equal(t, audit.StatusFailed, audit.Status(item.Status))
}

// TestEmptyResultStillSerializesItemsAsArray 空结果集里 items 必须是 []，
// 否则每个前端都得为 null 写一次特判。
func TestEmptyResultStillSerializesItemsAsArray(t *testing.T) {
	svc, _, activityRepo := newService()
	activityRepo.total = 0

	page, err := svc.ListActivity(context.Background(), "u1", activity.Query{})
	require.NoError(t, err)
	require.NotNil(t, page.Items)
	assert.Empty(t, page.Items)
}

// TestRepositoryFailurePropagates 仓储故障原样上抛，由 handler 交给统一错误中间件降级为 500，
// 不能在这里被吞成"空列表"——把故障伪装成无数据是最难排查的一类问题。
func TestRepositoryFailurePropagates(t *testing.T) {
	svc, auditRepo, _ := newService()
	boom := errors.New("db down")
	auditRepo.listErr = boom

	_, err := svc.ListSecurityEvents(context.Background(), "u1", audit.Query{})
	assert.ErrorIs(t, err, boom)
}
