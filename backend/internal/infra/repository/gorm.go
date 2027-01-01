package repository

import (
	gormlogger "gorm.io/gorm/logger"

	"gorm.io/gorm"
)

// NewGORMConfig 组装全仓统一的 gorm 配置，供每个装配处（api / worker / 测试）复用。
//
// ORM 的开关属于持久化实现细节，散在 cmd 里各写一份，迟早只改一处：
// 而 TranslateError 漏掉的后果不是编译错误，是并发重复注册返回 500 而不是 409——
// 一种只在真实并发下才现形、单测几乎撞不到的缺陷。
//
// lg 传 nil 时交由 gorm 使用其默认日志器；测试里传 Silent 以压掉逐条 SQL 输出。
func NewGORMConfig(lg gormlogger.Interface) *gorm.Config {
	cfg := &gorm.Config{TranslateError: true}
	if lg != nil {
		cfg.Logger = lg
	}

	return cfg
}
