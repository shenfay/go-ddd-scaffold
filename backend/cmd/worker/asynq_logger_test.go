package main

import (
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
)

// 编译期钉住 asynqLogger 满足 asynq.Logger：接口方法集一旦与库版本不符，
// 在这里就编译失败，而不是等 worker 启动到 asynq.NewServer 才炸。
var _ asynq.Logger = asynqLogger{}

func TestAsynqLogLevelMapping(t *testing.T) {
	cases := []struct {
		in   string
		want asynq.LogLevel
	}{
		{"debug", asynq.DebugLevel},
		{"info", asynq.InfoLevel},
		{"INFO", asynq.InfoLevel},
		{"  warn  ", asynq.WarnLevel},
		{"warning", asynq.WarnLevel},
		{"error", asynq.ErrorLevel},
		// 未知/空回落 InfoLevel，与 pkg/logger.parseLevel 默认一致，不让一次笔误关掉整条日志
		{"", asynq.InfoLevel},
		{"trace", asynq.InfoLevel},
	}

	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, asynqLogLevel(tc.in))
		})
	}
}
