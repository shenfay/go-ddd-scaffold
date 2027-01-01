// Package retention 活动日志保留期清理的应用服务。
//
// 定位是运维性质的一条业务规则（"超过 N 天的操作轨迹不再在线保留"），
// 由 worker 侧的 Asynq 周期任务驱动。审计日志不在射程内：
// audit.Repository 端口上没有删除入口是既定契约（见 domain/audit），
// 保留期若可配置到审计表，等于给配置面开了拆审计链的后门。
package retention

import (
	"context"
	"time"

	"github.com/shenfay/go-ddd-scaffold/internal/domain/activity"
	"github.com/shenfay/go-ddd-scaffold/pkg/logger"
)

// Params 清理策略参数。默认值口径由 config 层下发（retention 段），
// app 层不 import infra/config，与 authentication.LockoutPolicy 同一模式。
type Params struct {
	// ActivityDays 事务记录保留天数；<=0 表示不清理
	ActivityDays int
	// BatchSize 单批删除行数上限，必须为正
	BatchSize int
}

// Result 一次清理的统计，供任务日志与排障回看。
type Result struct {
	// ActivityDeleted 本次删除的活动记录总行数
	ActivityDeleted int64
	// Rounds 实际执行的批次数（含最后一批不满额的那轮）
	Rounds int
}

// Service 保留期清理服务。
type Service struct {
	activity activity.Repository
	params   Params
}

// NewService 装配清理服务。
func NewService(activityRepo activity.Repository, params Params) *Service {
	return &Service{activity: activityRepo, params: params}
}

// Enabled 报告是否存在任何生效的保留期（worker 据此决定是否注册周期任务）。
func (p Params) Enabled() bool {
	return p.ActivityDays > 0
}

// Cleanup 删除超过保留期的活动记录。
//
// now 由调用方注入而非函数内取当前时间：测试可以钉住时钟断言删除水位，
// 与 pkg/utils.Now 的可注入约定同源。分批循环直到某批删不满（< BatchSize）
// 即视为清完；单批出错时带着已删计数返回错误——已删的部分不可回滚也不该回滚，
// 下一轮调度天然续传（删除按时间水位切片，与执行次数无关）。
func (s *Service) Cleanup(ctx context.Context, now time.Time) (Result, error) {
	var out Result
	if s.params.ActivityDays <= 0 {
		return out, nil
	}

	cutoff := now.AddDate(0, 0, -s.params.ActivityDays)
	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}

		deleted, err := s.activity.DeleteBefore(ctx, cutoff, s.params.BatchSize)
		out.Rounds++
		if err != nil {
			return out, err
		}
		out.ActivityDeleted += deleted
		if deleted < int64(s.params.BatchSize) {
			break
		}
	}

	if out.ActivityDeleted > 0 {
		logger.Infow("retention cleanup finished",
			"activity_deleted", out.ActivityDeleted,
			"rounds", out.Rounds,
			"cutoff", cutoff.UTC().Format(time.RFC3339),
		)
	}
	return out, nil
}
