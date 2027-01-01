# 多阶段构建 - 开发环境
# Go 版本需与 backend/go.mod 的 go 指令保持一致
FROM golang:1.27-alpine AS development

# 模块代理逃生门：默认保持官方代理（CI 行为不变），境内构建机可用
# --build-arg GOPROXY=https://goproxy.cn,direct 覆盖，否则 go mod download 会因网络不可达超时
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

# 安装必要的工具
RUN apk add --no-cache git wget ca-certificates

# 设置工作目录
WORKDIR /app

# 复制 go.mod 和 go.sum
COPY backend/go.mod backend/go.sum ./backend/

# 下载依赖
RUN cd backend && go mod download

# 复制源代码
COPY backend/ ./backend/

# 设置工作目录到 backend
WORKDIR /app/backend

# 暴露端口
EXPOSE 8080

# 默认命令（在 docker-compose 中会被覆盖）
CMD ["go", "run", "./cmd/api"]

# 生产环境构建
FROM golang:1.27-alpine AS builder

# 同 development：ARG 不跨阶段继承，需重新声明
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

# 安装必要的工具
RUN apk add --no-cache git ca-certificates

# 设置工作目录
WORKDIR /app

# 复制 go.mod 和 go.sum
COPY backend/go.mod backend/go.sum ./backend/

# 下载依赖
RUN cd backend && go mod download

# 复制源代码
COPY backend/ ./backend/

# 编译 API 服务
RUN cd backend && CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/api ./cmd/api

# 编译 Worker 服务
RUN cd backend && CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/worker ./cmd/worker

# 编译 CLI（含 migrate 子命令）：让部署环境能在同一个镜像里跑一次性迁移，
# 不必为了建表再单独准备一套 Go 构建环境
RUN cd backend && CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/cli ./cmd/cli

# 最终镜像
# 钉定版本而非 latest：latest 会随上游滚动，同一份代码在不同日期构建出的运行时不同，
# 回归无法复现
FROM alpine:3.21

# 安装必要的运行时依赖
RUN apk add --no-cache ca-certificates tzdata

# 创建非 root 用户
RUN addgroup -g 1000 appgroup && \
    adduser -u 1000 -G appgroup -s /bin/sh -D appuser

# WORKDIR 固定为 /app：cmd/cli 用 file://migrations 相对路径读迁移脚本，
# config 用 configs/{APP_ENV}.yaml 相对路径读配置，cwd 不固定则两者都找不到文件
WORKDIR /app

# 迁移脚本与配置模板一并打进镜像，让建表与按环境加载配置在容器里开箱可用；
# 只拷 *.yaml，.env 由部署环境注入，不把密钥封进镜像
COPY --chown=appuser:appgroup backend/migrations ./migrations
COPY --chown=appuser:appgroup backend/configs/*.yaml ./configs/

# 从 builder 复制二进制文件
COPY --from=builder --chown=appuser:appgroup /app/api /app/api
COPY --from=builder --chown=appuser:appgroup /app/worker /app/worker
COPY --from=builder --chown=appuser:appgroup /app/cli /app/cli

# 切换到非 root 用户
USER appuser

# 暴露端口
EXPOSE 8080

# 默认命令
CMD ["/app/api"]
