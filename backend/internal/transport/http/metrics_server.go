package http

import (
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewMetricsServer 在独立端口上暴露 Prometheus 抓取端点。
//
// 指标响应体包含队列深度、连接池水位、路由清单这类运维信息，
// 与业务 API 共用端口就意味着任何能访问 8080 的主体都能拉走；
// 拆到内部端口后，编排层只需不发布该端口即可完成网络隔离
// （docker-compose 用 expose 而非 ports，生产由抓取侧走内部网络）。
//
// 这里刻意不用 gin，也不挂任何业务中间件：内部端点不参与限流豁免、
// CORS 与链路追踪的语义，独立 mux 让"这个端口只干一件事"由类型保证。
func NewMetricsServer(port int) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())

	return &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
}
