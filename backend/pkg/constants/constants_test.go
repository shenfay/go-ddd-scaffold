package constants

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestAsynqNamespaceMirrorsRedisPrefix 队列前缀与 Redis 键前缀同源于项目标识。
//
// 下游改名时两处都该跟着变；这条断言拦住“业务键改了名、队列还是模板旧名”的
// 半改状态——那种状态下两套部署仍会在同一个队列上互抢任务。
func TestAsynqNamespaceMirrorsRedisPrefix(t *testing.T) {
	assert.Equal(t, strings.TrimSuffix(RedisKeyPrefix, ":"), AsynqNamespace)
}
