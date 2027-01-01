package bootstrap

import (
	"testing"

	"github.com/shenfay/go-ddd-scaffold/internal/infra/config"
)

// TestAsynqRedisOptMapping 钉住"队列凭据沿用 redis 段"的换算口径。
//
// 这是 api（client、inspector）与 worker（server、scheduler）四处共用的唯一
// 换算点：addr 取 asynq 段、password/db 取 redis 段。哪天有人把 asynq 段
// 补了独立 password 而忘了改这里，本测试的断言即失效报警——提醒两处必须同批改。
func TestAsynqRedisOptMapping(t *testing.T) {
	infra := &Infra{Cfg: &config.Config{
		Redis: config.RedisConfig{
			Addr:     "cache:6379",
			Password: "redis-pass",
			DB:       3,
		},
		Asynq: config.AsynqConfig{Addr: "queue:6380"},
	}}

	opt := infra.AsynqRedisOpt()
	if opt.Addr != "queue:6380" {
		t.Errorf("Addr 应取 asynq 段，实际 %q", opt.Addr)
	}
	if opt.Password != "redis-pass" || opt.DB != 3 {
		t.Errorf("凭据与库号必须沿用 redis 段，实际 password=%q db=%d", opt.Password, opt.DB)
	}
}
