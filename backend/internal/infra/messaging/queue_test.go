package messaging

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

func TestPhysicalQueue(t *testing.T) {
	tests := []struct {
		name      string
		namespace string
		want      string
	}{
		{"显式前缀", "crm", "crm:critical"},
		{"缺省回落模板前缀", "", constants.AsynqNamespace + ":critical"},
		{"纯空白视同缺省", "   ", constants.AsynqNamespace + ":critical"},
		{"前缀大小写原样保留", "CRM_Prod", "CRM_Prod:critical"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, PhysicalQueue(tt.namespace, constants.QueueCritical))
		})
	}
}

// TestPhysicalQueueIsolatesDeployments 不同前缀必须产出不相交的键名——
// 整套改动的意义就在这条断言上：键名一旦相同，两套部署的 worker 就会互抢任务。
func TestPhysicalQueueIsolatesDeployments(t *testing.T) {
	assert.NotEqual(t,
		PhysicalQueue("staging", constants.QueueDefault),
		PhysicalQueue("production", constants.QueueDefault),
	)
}

func TestPhysicalQueues(t *testing.T) {
	weights := map[string]int{"critical": 6, "default": 3, "low": 1}
	assert.Equal(t,
		map[string]int{"crm:critical": 6, "crm:default": 3, "crm:low": 1},
		PhysicalQueues("crm", weights),
	)

	// 空表不会自己造出队列。注意 asynq 收到空 Queues 会回落成不带前缀的裸
	// default（server.go 的 defaultQueueConfig），正是本套前缀要避开的情形，
	// 因此“队列表不能为空”由 config.Validate 卡住，而不是靠这里兜底
	assert.Empty(t, PhysicalQueues("crm", nil))
}

// TestPhysicalQueueNeverCollidesWithBareDefault asynq 自带的默认队列名就叫
// default，物理名一旦跟它相同，本部署的任务就会被同 Redis 上任何一套部署消费。
func TestPhysicalQueueNeverCollidesWithBareDefault(t *testing.T) {
	for _, ns := range []string{"", "   ", "go_ddd_scaffold", "branch-42"} {
		assert.NotEqual(t, string(constants.QueueDefault), PhysicalQueue(ns, constants.QueueDefault))
	}
}

// TestBridgeQueuesAreDeclared constants.AllQueues 是配置校验判定“队列是否齐全”
// 的依据。桥接器一旦往一个未登记的队列名投任务，配置侧不会拦，任务只是
// 永远不被消费，所以两个集合的对齐关系靠本测试兜住。
func TestBridgeQueuesAreDeclared(t *testing.T) {
	declared := make(map[constants.QueueName]bool, len(constants.AllQueues))
	for _, q := range constants.AllQueues {
		declared[q] = true
	}

	for event, queue := range NewBridge(nil, "").queueMap {
		assert.Truef(t, declared[queue], "事件 %s 投向的队列 %s 不在 constants.AllQueues 里", event, queue)
	}
}

// TestPhysicalQueueNamesMatchesRegistry 启动日志里的队列名必须与服务器真正注册的
// 键集一致，否则排障时日志会把人往错的方向带。
func TestPhysicalQueueNamesMatchesRegistry(t *testing.T) {
	weights := map[string]int{"low": 1, "critical": 6, "default": 3}
	names := PhysicalQueueNames("crm", weights)
	assert.Equal(t, []string{"crm:critical", "crm:default", "crm:low"}, names)

	registry := PhysicalQueues("crm", weights)
	for _, name := range names {
		_, ok := registry[name]
		assert.Truef(t, ok, "日志名 %s 不在实际注册表里", name)
	}
}
