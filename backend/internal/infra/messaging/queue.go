package messaging

import (
	"sort"
	"strings"

	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// PhysicalQueue 把逻辑队列名换算成带部署前缀的物理队列名。
//
// asynq 的 Redis 键固定是 asynq:{<队列名>}:pending 这一族（见其
// internal/base.QueueKeyPrefix），v0.26 又没给 RedisClientOpt.Namespace，
// 于是队列名是唯一能把两套部署隔开的位。物理名统一由本函数产出，生产端
// （API 进程入队）与消费端（worker 注册队列）共用这一个换算点：两侧各写一遍
// 迟早漂移，而漂移的后果不是报错，是任务在 Redis 里静默积压到过期。
func PhysicalQueue(namespace string, name constants.QueueName) string {
	return queueNamespace(namespace) + ":" + string(name)
}

// PhysicalQueues 把配置里的权重表（逻辑队列名 -> 权重）翻译成 asynq.Server
// 需要的物理队列名表。权重原样保留，只换键名。
func PhysicalQueues(namespace string, weights map[string]int) map[string]int {
	physical := make(map[string]int, len(weights))
	for name, weight := range weights {
		physical[PhysicalQueue(namespace, constants.QueueName(name))] = weight
	}
	return physical
}

// PhysicalQueueNames 返回排序后的物理队列名，只用于启动日志与自检输出。
// 从 PhysicalQueues 的结果取键，而不是自己再拼一遍，保证日志里看到的
// 就是 worker 真正注册的。
func PhysicalQueueNames(namespace string, weights map[string]int) []string {
	names := make([]string, 0, len(weights))
	for name := range PhysicalQueues(namespace, weights) {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// queueNamespace 归一配置里的前缀：留空即回落默认值。
//
// 回落而不是报错，是为了让脱离配置手工构造（测试、临时脚本）也始终带上前缀，
// 宁可退化到“与本仓库默认部署同名”，也不要退化到“没有前缀”。配置侧的
// asynq.namespace 非空校验（config.Validate）才是面向运维的那道闸。
func queueNamespace(namespace string) string {
	if ns := strings.TrimSpace(namespace); ns != "" {
		return ns
	}
	return constants.AsynqNamespace
}
