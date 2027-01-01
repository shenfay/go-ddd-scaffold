package auth

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// 撤销链路对"取不到会话归属"的容错是刻意的：明细读失败不能打断刷新令牌消费，
// 否则一次 Redis 抖动就会让用户被迫重新登录。但容错不等于沉默——
// 早先 `if session, err := s.get(...); err == nil && session != nil` 把
// "Redis 故障"与"键已过期"合并成同一条静默路径，索引里残留的幽灵成员因此查不出来源。

// captureLogs 把全局 logger 换成内存 observer，用例结束后原样恢复。
// 直接改 pkg/logger.Logger 而不给它加测试钩子：日志出口本就是这一个全局变量，
// 为测试再开一套注入面反而多出一条生产不会走的路径。
func captureLogs(t *testing.T, level zapcore.Level) *observer.ObservedLogs {
	t.Helper()

	core, logs := observer.New(level)
	previous := logger.Logger
	logger.Logger = zap.New(core).Sugar()
	t.Cleanup(func() { logger.Logger = previous })

	return logs
}

// corruptSessionDetail 把会话明细键改成 list 类型，让 GET 返回 WRONGTYPE。
//
// 这比 miniredis 的 SetError 精准：后者会让所有命令都失败，包括前置的 GETDEL，
// 那时测的就是"整体失败"而不是"只有明细读不到"这一条降级分支。
func corruptSessionDetail(t *testing.T, mr *miniredis.Miniredis, sessionID string) {
	t.Helper()

	require.True(t, mr.Del(deviceKey(sessionID)), "明细键必须已存在才有可破坏的对象")
	_, err := mr.Push(deviceKey(sessionID), "not-a-session-json")
	require.NoError(t, err)
}

func TestRevokeSessionCompletesWhenDetailUnreadable(t *testing.T) {
	svc, mr := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	// 令牌还活着时先把会话 ID 抄下来：撤销之后凭证就查不到归属了
	sessionID, err := mr.Get(refreshKey(pair.RefreshToken))
	require.NoError(t, err)
	require.NotEmpty(t, sessionID)

	corruptSessionDetail(t, mr, sessionID)
	logs := captureLogs(t, zapcore.WarnLevel)

	// 读失败仍要完成撤销：返回 nil 表示客户端这次刷新能正常换到新会话
	assert.NoError(t, svc.RevokeSession(ctx, pair.RefreshToken))
	// 凭证必须已被消费，降级不能顺手把令牌还回去
	_, err = mr.Get(refreshKey(pair.RefreshToken))
	assert.Error(t, err, "撤销后刷新凭证必须消失")

	matched := logs.FilterMessage("session store: revoke failed to read session detail").All()
	require.Len(t, matched, 1, "Redis 读失败必须留一条 warn，不能与键不存在一起静默")
	assert.Equal(t, sessionID, matched[0].ContextMap()["session_id"], "日志要带上会话 ID，否则事后无从定位")
	assert.NotEmpty(t, matched[0].ContextMap()["error"])
}

// TestRevokeSessionMissingDetailIsSilent 明细已自然过期（键不存在）不算故障，不该报警。
//
// 把这条与上一条分开，正是本次修复的意义：合在一起时，真正的 Redis 故障会淹没在
// 大量正常的"TTL 先到期"记录里；反过来，若这里也报 warn，日志就被噪音填满了。
func TestRevokeSessionMissingDetailIsSilent(t *testing.T) {
	svc, mr := newTestService(t, nil)
	ctx := context.Background()

	pair := issue(t, svc, "user-1", "chrome")
	sessionID, err := mr.Get(refreshKey(pair.RefreshToken))
	require.NoError(t, err)
	require.True(t, mr.Del(deviceKey(sessionID)))

	logs := captureLogs(t, zapcore.WarnLevel)

	require.NoError(t, svc.RevokeSession(ctx, pair.RefreshToken))
	assert.Zero(t, logs.Len(), "键不存在是正常路径，不得产出告警")
}
