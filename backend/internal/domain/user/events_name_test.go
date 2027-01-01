package user

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/shenfay/go-ddd-scaffold/pkg/constants"
)

// 事件名是三条链路的唯一 join key：领域事件的 EventName()、桥接器的队列映射
// (internal/infra/messaging/bridge.go)、worker 的任务绑定 (cmd/worker/main.go)。
// 三处各自硬编码一次字符串，任何一处漂移都不会编译失败，只会让审计静默丢失——
// 事件照样产生、队列照样消费，只是没人再往 audit_logs 里写那一行。
// 这里把"事件类型 ↔ pkg/constants 常量"这一层钉住；另外两层由各自的包测试覆盖同名取值。

// eventNameCase 一条"事件类型 ↔ 常量"对应关系
type eventNameCase struct {
	name  string
	event interface{ EventName() string }
	want  constants.EventName
}

// allEvents 本领域全部事件类型的单例，用于表驱动遍历
func allEvents() []eventNameCase {
	return []eventNameCase{
		{"UserRegistered", &UserRegistered{}, constants.EventUserRegistered},
		{"UserLoggedIn", &UserLoggedIn{}, constants.EventUserLoggedIn},
		{"LoginFailed", &LoginFailed{}, constants.EventUserLoginFailed},
		{"AccountLocked", &AccountLocked{}, constants.EventUserAccountLocked},
		{"UserLoggedOut", &UserLoggedOut{}, constants.EventUserLoggedOut},
		{"TokenRefreshed", &TokenRefreshed{}, constants.EventUserTokenRefreshed},
		{"DeviceSessionsEvicted", &DeviceSessionsEvicted{}, constants.EventUserDeviceSessionsEvicted},
		{"UserProfileUpdated", &UserProfileUpdated{}, constants.EventUserProfileUpdated},
		{"UserRoleChanged", &UserRoleChanged{}, constants.EventUserRoleChanged},
	}
}

// TestEventNamesMatchConstants 每种事件类型的 EventName() 必须等于对应常量。
func TestEventNamesMatchConstants(t *testing.T) {
	for _, tc := range allEvents() {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, string(tc.want), tc.event.EventName(),
				"事件名漂移会让审计链路静默丢失：三处引用必须同时改")
		})
	}
}

// TestEventTypesCoverAllUserConstants 常量集合与事件类型集合必须一一对应。
//
// 只新增常量不新增类型（或反之）都会留下一条"订阅了但永不产生"的断链，
// 这条用例把两侧的数量与取值同时比一遍。
func TestEventTypesCoverAllUserConstants(t *testing.T) {
	var declared []string
	for _, tc := range allEvents() {
		declared = append(declared, tc.event.EventName())
	}

	wanted := []string{
		string(constants.EventUserRegistered),
		string(constants.EventUserLoggedIn),
		string(constants.EventUserLoginFailed),
		string(constants.EventUserAccountLocked),
		string(constants.EventUserLoggedOut),
		string(constants.EventUserTokenRefreshed),
		string(constants.EventUserDeviceSessionsEvicted),
		string(constants.EventUserProfileUpdated),
		string(constants.EventUserRoleChanged),
	}

	assert.ElementsMatch(t, wanted, declared, "user 域事件与 pkg/constants 常量集合不一致")
}
