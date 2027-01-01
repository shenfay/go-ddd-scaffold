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
	pkgerrors "github.com/shenfay/go-ddd-scaffold/pkg/errors"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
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

func (r *fakeActivityRepo) DeleteBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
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

// TestAdminQueryRejectsMissingActor 管理端检索同样要求执行者身份。
//
// 这条拦的不是客户端输入（路由已在鉴权之后），而是"忘了把身份传下来"的调用方：
// 跨用户检索本身就是高敏感读操作，无主记录一旦出事无法回溯到是谁查过。
func TestAdminQueryRejectsMissingActor(t *testing.T) {
	svc, auditRepo, activityRepo := newService()
	ctx := logger.ContextWithTraceID(context.Background(), "trace-admin")

	for _, actor := range []string{"", "   "} {
		_, err := svc.ListSecurityEventsForAdmin(ctx, actor, audit.Query{UserID: "victim"})
		assert.ErrorIs(t, err, ErrMissingActor)

		_, err = svc.ListActivityForAdmin(ctx, actor, activity.Query{UserID: "victim"})
		assert.ErrorIs(t, err, ErrMissingActor)
	}

	assert.Zero(t, auditRepo.calls, "身份非法时不得触达仓储")
	assert.Zero(t, activityRepo.calls)
}

// TestAdminQueryKeepsRequestedUserScope 管理端不覆写 UserID。
//
// 与自持查询正好相反：跨用户检索就是管理员能力的全部内容，
// 拿 actor 覆写条件会让 admin 接口退化成"只能查自己"，
// 越权防线因此必须落在路由的 RequireAdmin 上，而不是靠覆写查询条件兜底。
func TestAdminQueryKeepsRequestedUserScope(t *testing.T) {
	svc, auditRepo, activityRepo := newService()
	ctx := context.Background()

	_, err := svc.ListSecurityEventsForAdmin(ctx, "admin-1", audit.Query{UserID: "target"})
	require.NoError(t, err)
	assert.Equal(t, "target", auditRepo.lastQuery.UserID, "检索条件不得被执行者身份替换")
	assert.NotEqual(t, "admin-1", auditRepo.lastQuery.UserID)

	_, err = svc.ListActivityForAdmin(ctx, "admin-1", activity.Query{UserID: "target"})
	require.NoError(t, err)
	assert.Equal(t, "target", activityRepo.lastQuery.UserID)

	// 空白仍需归一：" target " 与 "target" 在 SQL 里是两个条件
	_, err = svc.ListSecurityEventsForAdmin(ctx, "admin-1", audit.Query{UserID: "  target  "})
	require.NoError(t, err)
	assert.Equal(t, "target", auditRepo.lastQuery.UserID)
}

// TestAdminQueryEmptyUserMeansWholeLibrary UserID 留空即全库检索。
//
// 空值不能被翻译成"查无此人的空结果"，也不能被顺手填上 actor 自己：
// 管理员面板默认视图要的正是跨账号的安全时间线。
func TestAdminQueryEmptyUserMeansWholeLibrary(t *testing.T) {
	svc, auditRepo, activityRepo := newService()
	ctx := context.Background()

	_, err := svc.ListSecurityEventsForAdmin(ctx, "admin-1", audit.Query{})
	require.NoError(t, err)
	assert.Empty(t, auditRepo.lastQuery.UserID, "空 UserID 必须原样递到仓储，由 SQL 侧当“不过滤”处理")

	_, err = svc.ListActivityForAdmin(ctx, "admin-1", activity.Query{UserID: "   "})
	require.NoError(t, err)
	assert.Empty(t, activityRepo.lastQuery.UserID, "纯空白同样等于不设检索条件")
}

// TestAdminQueryPreservesOtherConditions 覆写只管 UserID，其余检索条件必须透传。
//
// 否则"只看某账号的失败登录"这类组合条件会静默退化成全量，管理员拿到的数据
// 与界面声明不一致，比报错更难查。
func TestAdminQueryPreservesOtherConditions(t *testing.T) {
	svc, auditRepo, _ := newService()

	since := utils.Now().Add(-24 * time.Hour)
	_, err := svc.ListSecurityEventsForAdmin(context.Background(), "admin-1", audit.Query{
		UserID:    "target",
		Actions:   []string{"auth.login_failed"},
		Status:    audit.StatusFailed,
		TimeRange: shared.TimeRange{From: since},
	})
	require.NoError(t, err)

	assert.Equal(t, "target", auditRepo.lastQuery.UserID)
	assert.Equal(t, []string{"auth.login_failed"}, auditRepo.lastQuery.Actions)
	assert.Equal(t, audit.StatusFailed, auditRepo.lastQuery.Status)
	assert.True(t, auditRepo.lastQuery.TimeRange.From.Equal(since), "时间区间不得被归一逻辑改写")
	assert.Equal(t, shared.DefaultPageSize, auditRepo.lastQuery.Page.Limit, "分页仍要归一")
}

// TestAdminQuerySharesSingleSentinel 本包导出的 ErrMissingActor 必须就是 pkg 层那一条。
//
// 两处各自 var 时 errors.Is 会在"看起来同类"的两个错误上静默返回 false，
// 接入层的 4xx/5xx 分流也就跟着失效。
func TestAdminQuerySharesSingleSentinel(t *testing.T) {
	assert.Same(t, pkgerrors.ErrMissingActor, error(ErrMissingActor),
		"ErrMissingActor 应是 pkg/errors 导出的别名，而不是第二条同名哨兵")
}
