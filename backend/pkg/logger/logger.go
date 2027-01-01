package logger

import (
	"fmt"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var Logger *zap.SugaredLogger

// wrapped 供本包的 Debug/Info/Infow 等包装函数使用，比 Logger 多跳一层栈帧。
//
// caller 字段必须指回真实调用点：只挂 AddCaller 时，所有日志都指向 logger.go
// 里那几行包装函数，排障时等于没有 caller。但也不能全局加一层 skip——WithTrace
// 把 *SugaredLogger 交给调用方自己调，那条路径本来就没有包装层。
// 因此拆成两个实例：skip 只加给包装函数用的那一个。
var wrapped *zap.SugaredLogger

// 日志输出格式，取值与 config.LoggerConfig.Format 一致
const (
	FormatJSON    = "json"
	FormatConsole = "console"
)

// 默认输出目的地
const defaultOutput = "stdout"

// closeOutput 释放 Init 打开的文件句柄；stdout/stderr 时为空操作
var closeOutput func()

// Config 日志初始化参数，字段与 config.LoggerConfig 一一对应。
//
// 早先 Init 只收 level，format 与 output_path 因此一直是死的：yaml 里写着
// console/json，实际却永远输出带 ANSI 颜色的 JSON。改收整份配置后三个键都有
// 生效路径，不再存在“配置项看着能改、其实没人读”。
type Config struct {
	Level      string // debug | info | warn | error
	Format     string // json | console，空按 json
	OutputPath string // stdout | stderr | 文件路径，空按 stdout
}

// Init 初始化日志系统。
//
// console 用带颜色的可读输出，json 用机器可解析的结构化输出，两者必须各自配套
// 合适的 EncodeLevel：无条件挂 CapitalColorLevelEncoder 会让 JSON 里出现
// "level":"\u001b[33mWARN\u001b[0m"，采集端得先剥 ANSI 才能按级别过滤。
// 空 format 回落 json 而不是 console，是为了让“没配置”时的默认值在生产可直接用。
func Init(cfg Config) error {
	writer, cleanup, err := openOutput(cfg.OutputPath)
	if err != nil {
		return fmt.Errorf("failed to open log output %q: %w", cfg.OutputPath, err)
	}

	encoder, err := newEncoder(cfg.Format)
	if err != nil {
		cleanup()
		return err
	}

	logger := zap.New(
		zapcore.NewCore(encoder, writer, zap.NewAtomicLevelAt(parseLevel(cfg.Level))),
		zap.AddCaller(),
		zap.AddStacktrace(zapcore.ErrorLevel),
	)

	// 重复 Init（测试、热重启）时先释放上一份输出，否则文件模式会漏句柄
	if closeOutput != nil {
		closeOutput()
	}
	raw := logger.Sugar()
	Logger = raw
	wrapped = logger.WithOptions(zap.AddCallerSkip(1)).Sugar()
	closeOutput = cleanup
	return nil
}

// newEncoder 按格式组装编码器；级别/时间/字段名两种格式共用同一套键，
// 只换 LevelEncoder 与 Encoder 本体，避免本地看到的字段名与线上对不上。
func newEncoder(format string) (zapcore.Encoder, error) {
	ec := zapcore.EncoderConfig{
		TimeKey:        "time",
		LevelKey:       "level",
		NameKey:        "logger",
		CallerKey:      "caller",
		MessageKey:     "message",
		StacktraceKey:  "stacktrace",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.CapitalLevelEncoder,
		EncodeTime:     zapcore.ISO8601TimeEncoder,
		EncodeDuration: zapcore.SecondsDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}

	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", FormatJSON:
		return zapcore.NewJSONEncoder(ec), nil
	case FormatConsole:
		// 颜色只留给终端：本地扫日志时一眼能看到 WARN/ERROR
		ec.EncodeLevel = zapcore.CapitalColorLevelEncoder
		return zapcore.NewConsoleEncoder(ec), nil
	default:
		return nil, fmt.Errorf("logger.format 只支持 json 或 console，当前为 %q", format)
	}
}

// openOutput 解析输出目的地；zap.Open 已处理 stdout/stderr/文件三种形态。
func openOutput(path string) (zapcore.WriteSyncer, func(), error) {
	target := strings.TrimSpace(path)
	if target == "" {
		target = defaultOutput
	}
	return zap.Open(target)
}

// parseLevel 解析日志级别字符串
func parseLevel(level string) zapcore.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return zapcore.DebugLevel
	case "info":
		return zapcore.InfoLevel
	case "warn", "warning":
		return zapcore.WarnLevel
	case "error":
		return zapcore.ErrorLevel
	default:
		return zapcore.InfoLevel
	}
}

// 以下包装函数统一走 wrapped（带一层 caller skip），Init 之前调用会静默丢弃，
// 调用方无需自己判空。

// Debug 输出调试日志
func Debug(args ...interface{}) {
	if wrapped != nil {
		wrapped.Debug(args...)
	}
}

// Info 输出信息日志
func Info(args ...interface{}) {
	if wrapped != nil {
		wrapped.Info(args...)
	}
}

// Warn 输出警告日志
func Warn(args ...interface{}) {
	if wrapped != nil {
		wrapped.Warn(args...)
	}
}

// Error 输出错误日志
func Error(args ...interface{}) {
	if wrapped != nil {
		wrapped.Error(args...)
	}
}

// Infow 输出结构化信息日志（字段成对传入：key, value, key, value...）
func Infow(msg string, keysAndValues ...interface{}) {
	if wrapped != nil {
		wrapped.Infow(msg, keysAndValues...)
	}
}

// Warnw 输出结构化警告日志
func Warnw(msg string, keysAndValues ...interface{}) {
	if wrapped != nil {
		wrapped.Warnw(msg, keysAndValues...)
	}
}

// Errorw 输出结构化错误日志
func Errorw(msg string, keysAndValues ...interface{}) {
	if wrapped != nil {
		wrapped.Errorw(msg, keysAndValues...)
	}
}

// Sync 刷新日志缓冲区到磁盘。
//
// 输出到 stdout/stderr 时可能报 EBADF（对端不是可同步的文件），属正常现象，
// 按惯例忽略即可；只有文件模式下的错误才值得告警。
func Sync() error {
	if Logger != nil {
		return Logger.Sync()
	}
	return nil
}

// Close 刷新并释放输出：文件模式下真正关闭句柄。
// 进程退出前用它替掉 Sync，否则输出到文件时尾段日志可能未落盘。
// 重复调用安全，返回值沿用 Sync 的口径（stdout 上的同步错误可忽略）。
func Close() error {
	err := Sync()
	if closeOutput != nil {
		closeOutput()
		closeOutput = nil
	}
	return err
}
