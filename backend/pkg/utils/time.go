package utils

import (
	"time"

	"github.com/dromara/carbon/v2"
)

// Now 获取当前时间
func Now() time.Time {
	return carbon.Now().StdTime()
}

// NowRFC3339 获取当前时间的 RFC3339 格式字符串
func NowRFC3339() string {
	return carbon.Now().ToRfc3339String()
}

// ParseRFC3339 解析 RFC3339 格式时间字符串
func ParseRFC3339(s string) (time.Time, error) {
	c := carbon.Parse(s)
	if c.Error != nil {
		return time.Time{}, c.Error
	}
	return c.StdTime(), nil
}

// FormatRFC3339 将时间格式化为 RFC3339 字符串
func FormatRFC3339(t time.Time) string {
	return carbon.CreateFromStdTime(t).ToRfc3339String()
}

// FormatRFC3339Optional 把可空时间转成 RFC3339 字符串；nil 转为空串，
// 配合 DTO 上的 omitempty 直接省略字段。
//
// 放在 pkg/utils 而非各 app 包私有：全仓对外时间字段只该有一种形状
// （秒级 RFC3339 字符串），两套 helper 早晚漂移成双格式契约。
func FormatRFC3339Optional(t *time.Time) string {
	if t == nil {
		return ""
	}

	return FormatRFC3339(*t)
}
