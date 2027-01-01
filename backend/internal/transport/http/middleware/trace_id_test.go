package middleware

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSanitizeTraceID 透传白名单只覆盖日志与响应头的安全字符集。
//
// 换行/控制字符若被回显，调用方就能伪造日志行（拼出伪造的 request completed
// 记录）甚至在旧 HTTP/1.0 代理上注入响应头；超长 ID 则会放大日志存储压力。
// 不合规输入必须返回空串，由 TraceID 中间件自行生成，而不是"清洗后放行"——
// 部分放行同样把攻击者可控内容带进日志。
func TestSanitizeTraceID(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"常规 UUID 风格", "550e8400-e29b-41d4-a716-446655440000", "550e8400-e29b-41d4-a716-446655440000"},
		{"字母数字下划线连字符", "trace_2027-01-01-A1", "trace_2027-01-01-A1"},
		{"首尾空白容忍", "  abc-123\n", "abc-123"},
		{"空串", "", ""},
		{"纯空白", "   ", ""},
		{"内嵌换行-日志伪造", "abc\ndef", ""},
		{"CRLF-响应头注入", "abc\r\nX-Injected: yes", ""},
		{"制表符", "abc\tdef", ""},
		{"特殊字符", "abc/../etc/passwd", ""},
		{"空格在中间", "abc def", ""},
		{"非 ASCII 字符", " trace-用户 ", ""},
		{"恰好上限", strings.Repeat("a", maxTraceIDLen), strings.Repeat("a", maxTraceIDLen)},
		{"超出上限", strings.Repeat("a", maxTraceIDLen+1), ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, sanitizeTraceID(tc.raw))
		})
	}
}
