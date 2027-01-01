package logger

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeToFile 按给定格式初始化日志、写一条带 trace_id 的记录，返回落盘内容。
//
// 一律写临时文件而不是抓 stdout：Logger 与输出句柄是包级状态，靠 stdout 断言会把
// 测试输出搅乱；写文件还能顺带验证 output_path 这个配置项真的生效。
func writeToFile(t *testing.T, format string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "app.log")
	require.NoError(t, Init(Config{Level: "debug", Format: format, OutputPath: path}))
	t.Cleanup(func() {
		_ = Close()
		Logger = nil
		wrapped = nil
	})

	WithTrace(ContextWithTraceID(context.Background(), "trace-xyz")).Info("hello world")
	require.NoError(t, Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestInitJSONFormatIsMachineReadable(t *testing.T) {
	out := writeToFile(t, FormatJSON)

	var entry map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &entry),
		"json 格式必须逐行可解析，实际输出：%s", out)
	assert.Equal(t, "INFO", entry["level"])
	assert.Equal(t, "hello world", entry["message"])
	assert.Equal(t, "trace-xyz", entry["trace_id"])
	// 回归点：级别字段曾被无条件挂上 ANSI 颜色码，采集端得先剥色才能按级别过滤
	assert.NotContains(t, out, "\x1b[", "json 输出不得包含 ANSI 颜色码")
}

func TestInitConsoleFormatKeepsColor(t *testing.T) {
	out := writeToFile(t, FormatConsole)

	assert.Contains(t, out, "hello world")
	assert.Contains(t, out, "\x1b[", "console 格式保留颜色，本地扫日志才够快")
	// 行首不是 { 即可判定走的不是 JSON 编码器；console 会把结构化字段
	// 补在行尾，那里出现花括号属正常
	assert.False(t, strings.HasPrefix(strings.TrimSpace(out), "{"), "console 不该输出 JSON 结构")
}

func TestInitRejectsUnknownFormat(t *testing.T) {
	err := Init(Config{Level: "info", Format: "text", OutputPath: filepath.Join(t.TempDir(), "x.log")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "logger.format")
}

func TestInitDefaultsToStdoutWhenPathEmpty(t *testing.T) {
	// 空 output_path 回落 stdout：不能因为“没配”就报错，也不能写进当前目录
	require.NoError(t, Init(Config{Level: "info", Format: FormatJSON}))
	t.Cleanup(func() {
		_ = Close()
		Logger = nil
		wrapped = nil
	})
}

// TestCallerPointsAtCallSite 包装函数与直接持有 *SugaredLogger 两条路径的 caller
// 都必须指回调用点。只挂 AddCaller 时前者会指向 logger.go 里的包装行，
// 排障时等于没有 caller；全局加 skip 则又会把后者指到上游一层。
func TestCallerPointsAtCallSite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "caller.log")
	require.NoError(t, Init(Config{Level: "debug", Format: FormatJSON, OutputPath: path}))
	t.Cleanup(func() {
		_ = Close()
		Logger = nil
		wrapped = nil
	})

	Info("via wrapper")
	Logger.Info("via sugared logger")
	require.NoError(t, Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 2)
	for _, line := range lines {
		var entry map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		assert.Contains(t, entry["caller"], "logger_test.go",
			"caller 必须指向真实调用点，实际输出：%s", line)
	}
}

// TestCloseIsIdempotent 退出路径上 Close 常被 defer 与显式调用各触发一次，
// 第二次不得 panic，也不得拿已释放的句柄再操作一遍。
// 用文件输出而不是 stdout：stdout 上的 Sync 会因环境报 EBADF，断言会被环境噪声带偏。
func TestCloseIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	require.NoError(t, Init(Config{Level: "info", Format: FormatJSON, OutputPath: path}))
	require.NoError(t, Close())
	assert.NotPanics(t, func() { _ = Close() })
	Logger = nil
	wrapped = nil
}

// TestWithTraceWithoutInit 未初始化时回退 no-op logger，调用方不必自己判空。
func TestWithTraceWithoutInit(t *testing.T) {
	Logger = nil
	wrapped = nil
	t.Cleanup(func() { Logger = nil })

	assert.NotPanics(t, func() {
		WithTrace(context.Background()).Info("should be dropped silently")
	})
}
