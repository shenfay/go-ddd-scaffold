package main

import (
	"os"
	"strings"

	"github.com/hibiken/asynq"

	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// asynqLogger 把 asynq 内部日志接到项目统一 logger。
//
// 不接时 asynq 的 processor 日志（handler panic recover、任务失败归档）走 stderr 的
// 自有格式；一旦 logger.output_path 配成文件，排障就要跨两个输出源对时间线。
// 这里把 asynq.Logger 的五个级别原样映射到 pkg/logger，收进同一格式、同一去处。
type asynqLogger struct{}

func (asynqLogger) Debug(args ...interface{}) { logger.Debug(args...) }
func (asynqLogger) Info(args ...interface{})  { logger.Info(args...) }
func (asynqLogger) Warn(args ...interface{})  { logger.Warn(args...) }
func (asynqLogger) Error(args ...interface{}) { logger.Error(args...) }

// Fatal 保留"进程终止"语义，而不是退化成一条普通 Error。
//
// 依据 asynq 文档，Logger.Fatal 的契约是"process will exit with status set to 1"：
// 调用点按"该函数不返回"编写其后逻辑，吞掉退出会让 server 带着已被判定不可恢复的
// 状态继续跑，比崩掉更危险。但直接 os.Exit 会跳过 main 里的 defer 收尾（sqlDB /
// redisClient / logger 关闭），缓冲区里这条致命日志及之前的条目可能还没落文件——
// 因此先 Sync 再退出。经核实 v0.26.0 的 server/processor/scheduler 生产路径并不调用
// Fatal（仅测试与 doc 示例出现），保留此语义是为契约正确与前向兼容。
func (asynqLogger) Fatal(args ...interface{}) {
	logger.Error(args...)
	_ = logger.Sync()
	os.Exit(1)
}

// asynqLogLevel 把 logger.level 配置映射到 asynq.LogLevel，让 worker 与 asynq 内部
// 日志共用同一个噪声门：配置已收敛到 error 时，不该让 asynq 还在刷 info。
// 未知取值回落 InfoLevel，与 pkg/logger.parseLevel 的默认口径一致。
func asynqLogLevel(level string) asynq.LogLevel {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return asynq.DebugLevel
	case "warn", "warning":
		return asynq.WarnLevel
	case "error":
		return asynq.ErrorLevel
	default:
		return asynq.InfoLevel
	}
}
