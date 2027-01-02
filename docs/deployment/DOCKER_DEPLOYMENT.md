# Docker 部署指南

本文档说明如何使用 Docker 和 Docker Compose 部署项目。

## 📋 目录

- [部署架构](#部署架构)
- [本地开发](#本地开发)
- [生产部署](#生产部署)
- [Dockerfile 说明](#dockerfile-说明)
- [Docker Compose 配置](#docker-compose-配置)
- [环境变量](#环境变量)
- [日志管理](#日志管理)
- [备份与恢复](#备份与恢复)

## 部署架构

```mermaid
graph TB
    Client[客户端] --> Nginx[Nginx 反向代理]
    Nginx --> API[API 服务容器 :8080]
    
    API --> PostgreSQL[(PostgreSQL)]
    API --> Redis[(Redis)]
    Redis -->|Asynq 任务派发| Worker[Worker 服务容器]
    Worker --> PostgreSQL
    Worker --> Redis
    
    Prometheus[Prometheus] --> API
    Grafana[Grafana] --> Prometheus
```

**服务清单**：
| 服务 | 端口 | 说明 |
|------|------|------|
| **api** | 8080 | API 服务 |
| **worker** | - | 异步任务 Worker |
| **postgres** | 5432 | 数据库 |
| **redis** | 6379 | 缓存 |
| **prometheus** | 9090 | 指标采集 |
| **grafana** | 3000 | 监控仪表板 |

## 本地开发

### 快速启动

```bash
# 1. 启动基础设施（仅数据库和缓存）
docker-compose up -d postgres redis

# 2. 等待服务就绪
sleep 10

# 3. 运行数据库迁移
cd backend
make migrate up

# 4. 本地启动 API 服务（热重载）
make run api
```

**优势**：
- ✅ API 服务本地运行，支持热重载
- ✅ 基础设施容器化，环境一致
- ✅ 快速调试和开发

### 完整容器化（可选）

```bash
# 启动所有服务（包括 API 和 Worker）
docker-compose up -d

# 查看日志
docker-compose logs -f api

# 停止所有服务
docker-compose down
```

## 生产部署

### 前置准备

**服务器要求**：
- CPU: 2 核+
- 内存: 4GB+
- 磁盘: 20GB+
- 操作系统: Ubuntu 20.04+ / CentOS 8+

**必需软件**：
```bash
# 安装 Docker
curl -fsSL https://get.docker.com | sh

# 安装 Docker Compose
sudo curl -L "https://github.com/docker/compose/releases/latest/download/docker-compose-$(uname -s)-$(uname -m)" -o /usr/local/bin/docker-compose
sudo chmod +x /usr/local/bin/docker-compose

# 验证安装
docker --version
docker-compose --version
```

### 部署步骤

#### 步骤 1：克隆项目

```bash
git clone <repository-url> /opt/ddd-scaffold
cd /opt/ddd-scaffold
```

#### 步骤 2：配置环境变量

```bash
# 创建生产环境配置
cp backend/configs/.env.example backend/configs/.env.production

# 编辑配置
vim backend/configs/.env.production
```

**关键配置**（统一 `APP_` 前缀，层级用下划线分隔）：
```env
# 服务器
APP_SERVER_PORT=8080
APP_SERVER_MODE=release
# 部署在反代/网关后时必须显式声明可信代理，否则 X-Forwarded-For 可被伪造以绕过限流
APP_SERVER_TRUSTED_PROXIES=10.0.0.0/8

# 数据库
APP_DATABASE_HOST=postgres
APP_DATABASE_PORT=5432
APP_DATABASE_USER=postgres
APP_DATABASE_PASSWORD=<强密码>
APP_DATABASE_NAME=go_ddd_scaffold
APP_DATABASE_SSL_MODE=require

# Redis（地址而非 host/port 两段）
APP_REDIS_ADDR=redis:6379
APP_REDIS_PASSWORD=<强密码>
APP_ASYNQ_ADDR=redis:6379

# JWT：必填，至少 32 字节，禁用占位值
APP_JWT_SECRET=<强随机字符串>
# 访问令牌有效期；它也是“撤销设备/全端下线后的最大生效延迟”
APP_JWT_ACCESS_EXPIRE=15m
APP_JWT_REFRESH_EXPIRE=168h

# 跨域：生产禁用 "*"，且 "*" 与 allow_credentials 不能同时开
APP_CORS_ALLOWED_ORIGINS=https://app.example.com

# 日志
APP_LOGGER_LEVEL=info
APP_LOGGER_FORMAT=json
```

#### 步骤 3：构建镜像

**build context 是仓库根**（Dockerfile 内写的是 `COPY backend/...`），不要在 `backend/` 下直接构建：

```bash
# 在项目根目录构建；api / worker / cli 三个二进制在同一个镜像里
docker build -f backend/Dockerfile -t ddd-scaffold:1.0.0 .

# 查看镜像
docker images | grep ddd-scaffold
```

#### 步骤 4：启动服务

```bash
# 启动所有服务
docker compose up -d

# 检查服务状态
docker compose ps

# 预期输出：
#       Name                     Command                  State            Ports
# -------------------------------------------------------------------------
# ddd-scaffold-api        /app/api                 Up (healthy)   0.0.0.0:8080->8080/tcp
# ddd-scaffold-postgres   docker-entrypoint.sh …  Up (healthy)   5432/tcp
# ddd-scaffold-redis      docker-entrypoint.sh …  Up (healthy)   6379/tcp
# ddd-scaffold-worker     /app/worker              Up
# ddd-scaffold-migrate    /app/cli migrate up      Exited (0)
```

#### 步骤 5：数据库迁移

迁移已编排为一次性服务，`docker compose up` 会先跑它并等它成功退出后才拉起 api/worker，正常部署无需手工执行。
需要补跑或查看版本时：

```bash
# 重跑一次 up（幂等，无待应用迁移时直接返回）
docker compose run --rm migrate

# 查看当前版本与 dirty 状态
docker compose run --rm migrate /app/cli migrate status

# 回滚全部迁移（会清库，慎用）
docker compose run --rm migrate /app/cli migrate down
```

#### 步骤 6：验证部署

```bash
# 健康检查
curl http://localhost:8080/health

# 预期响应：
# {"status":"healthy","timestamp":"2026-04-08T10:00:00Z"}

# 访问 Swagger 文档
open http://localhost:8080/swagger/index.html
```

### 常用运维命令

```bash
# 查看日志
docker-compose logs -f api
docker-compose logs -f worker
docker-compose logs -f postgres

# 重启服务
docker-compose restart api
docker-compose restart worker

# 停止服务
docker-compose stop
docker-compose start

# 完全停止并删除容器
docker-compose down

# 查看资源使用
docker stats

# 清理未使用的镜像
docker image prune -a
```

## Dockerfile 说明

### 一个镜像，三个入口

模板只有一个 `backend/Dockerfile`：api / worker / cli 共用同一份依赖与配置，拆成多个 Dockerfile 只会让它们版本漂移。

| 阶段 | 基础镜像 | 产物 |
|------|----------|------|
| `development` | golang:1.27-alpine | 源码 + 依赖缓存，供 compose 挂载热重载 |
| `builder` | golang:1.27-alpine | `/app/api`、`/app/worker`、`/app/cli`（`CGO_ENABLED=0` + `-ldflags="-w -s"`） |
| 最终镜像 | alpine:3.24 | 三个二进制 + `migrations/` + `configs/*.yaml`，以非 root 用户 `appuser` 运行 |

**构建**（context 必须是仓库根，Dockerfile 内写的是 `COPY backend/...`）：

```bash
docker build -f backend/Dockerfile -t ddd-scaffold:1.0.0 .
```

**三个容易踩空的地方**：
- `WORKDIR /app` 不能省：迁移脚本走 `file://migrations`，配置走 `configs/{APP_ENV}.yaml`，两者都是相对 cwd 的路径
- `configs/` 只拷 `*.yaml`，`.env` 不进镜像：密钥必须由部署环境注入（`env_file` 或编排平台的 secret）
- 健康检查写在 compose 的 `healthcheck` 而不是 Dockerfile 的 `HEALTHCHECK`，本地开发与生产就能共用同一份判活口径

**多阶段构建收益**：
- ✅ 最终镜像不含源码与构建工具，攻击面更小
- ✅ 静态二进制不依赖宿主 glibc
- ✅ 一次构建产出全部进程，版本天然对齐

### Worker 与迁移服务

worker 复用同一镜像，只覆盖命令：

```yaml
  worker:
    image: ddd-scaffold:1.0.0
    command: ["/app/worker"]
```

迁移也是同一镜像，跑完即退，让 api/worker 有明确的就绪屏障：

```yaml
  migrate:
    image: ddd-scaffold:1.0.0
    restart: "no"
    command: ["/app/cli", "migrate", "up"]
```

## Docker Compose 配置

仓库根的 `docker-compose.yml` 面向本地开发：挂载源码、用 `go run` 热重载。下面这份是生产编排示例，落地时另存为 `docker-compose.prod.yml`。

三个要点：**api / worker / migrate 共用同一份环境变量**、**迁移先行且跑完即退**、**数据服务不发布公网端口**。

```yaml
# 密钥与主机由部署环境注入；${VAR:?} 让缺失时 compose 直接报错，
# 而不是带着空值起一个连不上库、或者拿弱密钥签名的服务
x-app-environment: &app-environment
  APP_ENV: production
  APP_SERVER_MODE: release
  # 部署在反代/网关后时必须显式声明可信代理，否则 X-Forwarded-For 可被伪造以绕过限流
  APP_SERVER_TRUSTED_PROXIES: 10.0.0.0/8
  APP_DATABASE_HOST: postgres
  APP_DATABASE_PORT: "5432"
  # 与下面 postgres 的 POSTGRES_DB 引用同一个变量，避免两处名字写岔
  APP_DATABASE_NAME: ${APP_DATABASE_NAME:-go_ddd_scaffold}
  APP_DATABASE_USER: ${APP_DATABASE_USER:?}
  APP_DATABASE_PASSWORD: ${APP_DATABASE_PASSWORD:?}
  # release 模式下 ssl_mode=disable 会被 config.Validate 拒绝
  APP_DATABASE_SSL_MODE: require
  APP_REDIS_ADDR: redis:6379
  APP_REDIS_PASSWORD: ${APP_REDIS_PASSWORD:?}
  APP_ASYNQ_ADDR: redis:6379
  APP_JWT_SECRET: ${APP_JWT_SECRET:?openssl rand -base64 48}
  # 生产禁用 "*"，且 "*" 与 allow_credentials 不能同时开
  APP_CORS_ALLOWED_ORIGINS: https://app.example.com
  APP_LOGGER_LEVEL: info
  APP_LOGGER_FORMAT: json

services:
  # 一次性迁移：跑完退出，api/worker 等它成功再启动，避免 schema 未就绪就接流量
  migrate:
    image: ddd-scaffold:${IMAGE_TAG:-latest}
    container_name: ddd-scaffold-migrate
    restart: "no"
    environment: *app-environment
    command: ["/app/cli", "migrate", "up"]
    depends_on:
      postgres:
        condition: service_healthy
    networks:
      - ddd-network

  # API 服务
  api:
    image: ddd-scaffold:${IMAGE_TAG:-latest}
    container_name: ddd-scaffold-api
    restart: unless-stopped
    environment:
      <<: *app-environment
      APP_SERVER_PORT: "8080"
      # 指标走独立内部端口（server.metrics_port，默认 9091）：
      # 只 expose 不 ports，宿主/公网摸不到，Prometheus 同网络内抓 api:9091
    ports:
      - "8080:8080"
    expose:
      - "9091"
    depends_on:
      postgres:
        condition: service_healthy
      redis:
        condition: service_healthy
      migrate:
        condition: service_completed_successfully
    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://localhost:8080/health"]
      interval: 30s
      timeout: 3s
      retries: 3
      start_period: 10s
    networks:
      - ddd-network

  # Worker 服务：不接收 HTTP 流量，因此不配 ports
  worker:
    image: ddd-scaffold:${IMAGE_TAG:-latest}
    container_name: ddd-scaffold-worker
    restart: unless-stopped
    command: ["/app/worker"]
    environment:
      <<: *app-environment
      APP_ASYNQ_CONCURRENCY: "10"
    depends_on:
      postgres:
        condition: service_healthy
      redis:
        condition: service_healthy
      migrate:
        condition: service_completed_successfully
    networks:
      - ddd-network

  # PostgreSQL
  postgres:
    image: pgvector/pgvector:pg19
    container_name: ddd-scaffold-postgres
    restart: unless-stopped
    environment:
      POSTGRES_DB: ${APP_DATABASE_NAME:-go_ddd_scaffold}
      POSTGRES_USER: ${APP_DATABASE_USER:?}
      POSTGRES_PASSWORD: ${APP_DATABASE_PASSWORD:?}
    volumes:
      - postgres-data:/var/lib/postgresql/data
    # 生产不把 5432 发布到宿主机；需要本机直连时临时加 ports，或走 ssh tunnel
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U ${APP_DATABASE_USER} -d ${APP_DATABASE_NAME:-go_ddd_scaffold}"]
      interval: 5s
      timeout: 3s
      retries: 3
    networks:
      - ddd-network

  # Redis
  redis:
    image: redis:8-alpine
    container_name: ddd-scaffold-redis
    restart: unless-stopped
    environment:
      REDIS_PASSWORD: ${APP_REDIS_PASSWORD:?}
    # 用 $$ 把变量留给容器内的 shell：单个 $ 会在编排阶段就被 compose 替换掉
    command:
      - sh
      - -c
      - redis-server --appendonly yes --requirepass "$$REDIS_PASSWORD"
    volumes:
      - redis-data:/data
    healthcheck:
      test: ["CMD-SHELL", "redis-cli -a \"$$REDIS_PASSWORD\" ping | grep PONG"]
      interval: 5s
      timeout: 3s
      retries: 3
    networks:
      - ddd-network

volumes:
  postgres-data:
  redis-data:

networks:
  ddd-network:
    driver: bridge
```

**配置说明**：
- `x-app-environment` + `<<: *app-environment` - 三个应用进程共用同一份配置。`config.Validate` 对 api/worker/cli 一视同仁，只给 api 下发密钥会让 worker 启动即退出并陷入重启循环
- `depends_on.condition` - `service_healthy` 等就绪探针通过，`service_completed_successfully` 等迁移容器成功退出，替代脆弱的 `sleep`
- `restart: "no"` - 迁移是一次性任务，退出后不该被拉起
- 数据服务不写 `ports` - 只在 `ddd-network` 内部可达；需要运维直连时再临时暴露
- `env_file` 也能替代 `environment`，但变量清单会散到文件里；这里把键名集中写出，方便与 `backend/configs/.env.example` 对照

## 环境变量

### 完整环境变量清单

| 变量名 | 默认值 | 说明 | 必需 |
|--------|--------|------|------|
| `APP_ENV` | development | 加载 `configs/{APP_ENV}.yaml` | 否 |
| `APP_SERVER_PORT` | 8080 | HTTP 服务端口 | 否 |
| `APP_SERVER_MODE` | debug | 运行模式（debug/release/test） | 否 |
| `APP_SERVER_TRUSTED_PROXIES` | 空 | 可信反代 IP/CIDR，逗号分隔 | 否 |
| `APP_SERVER_MAX_BODY_SIZE` | 1048576 | 单请求体上限（字节） | 否 |
| `APP_DATABASE_HOST` | localhost | 数据库主机 | 是 |
| `APP_DATABASE_PORT` | 5432 | 数据库端口 | 否 |
| `APP_DATABASE_USER` | postgres | 数据库用户 | 是 |
| `APP_DATABASE_PASSWORD` | - | 数据库密码 | 是 |
| `APP_DATABASE_NAME` | go_ddd_scaffold | 数据库名称 | 是 |
| `APP_DATABASE_SSL_MODE` | disable | release 模式下不得为 disable | 是 |
| `APP_REDIS_ADDR` | localhost:6379 | Redis 地址（host:port） | 是 |
| `APP_REDIS_PASSWORD` | - | Redis 密码 | 否 |
| `APP_ASYNQ_ADDR` | localhost:6379 | 任务队列 Redis 地址 | 是 |
| `APP_ASYNQ_NAMESPACE` | go_ddd_scaffold | 队列名前缀；api 与 worker 必须同值，多套部署共用一个 Redis 时必须互不相同 | 否 |
| `APP_JWT_SECRET` | - | JWT 密钥，至少 32 字节且非占位值 | 是 |
| `APP_JWT_ACCESS_EXPIRE` | 15m | 访问令牌过期时间 | 否 |
| `APP_JWT_REFRESH_EXPIRE` | 168h | 刷新令牌过期时间（必须大于访问令牌） | 否 |
| `APP_CORS_ALLOWED_ORIGINS` | http://localhost:3000 | 允许来源，逗号分隔 | 否 |
| `APP_AUTH_ENFORCE_SESSION_ALIVE` | false | 开启后撤销即刻生效，但 Redis 成为鉴权硬依赖 | 否 |
| `APP_LOGGER_LEVEL` | info | 日志级别（debug/info/warn/error） | 否 |
| `APP_LOGGER_FORMAT` | console | 日志格式：`json` 输出可直接入采集系统（级别字段不含 ANSI 色码），`console` 保留颜色方便本地扫；非法值启动即报错 | 否 |
| `APP_LOGGER_OUTPUT_PATH` | stdout | `stdout` / `stderr` / 文件路径；容器内保持 stdout，由运行时采集 | 否 |

> 表中未列的键（限流档位、设备上限、邮件模板等）同样遵循 `APP_` + 路径的规则，
> 完整清单见 `backend/configs/.env.example` 与 `backend/internal/infra/config/config.go` 的 `envBindings`。

### 生成安全密钥

```bash
# 生成 JWT Secret
openssl rand -base64 32

# 生成数据库密码
openssl rand -base64 24

# 生成 Redis 密码
openssl rand -base64 24
```

## 日志管理

### 查看日志

```bash
# 查看 API 日志
docker-compose logs -f api

# 查看最近 100 行
docker-compose logs --tail=100 api

# 带时间戳
docker-compose logs -f -t api
```

### 日志持久化

**修改 docker-compose.yml**：
```yaml
services:
  api:
    logging:
      driver: "json-file"
      options:
        max-size: "10m"
        max-file: "3"
```

**配置说明**：
- `max-size` - 单个日志文件最大 10MB
- `max-file` - 保留 3 个日志文件

### 日志收集（生产环境）

接采集系统前先把 `APP_LOGGER_FORMAT=json`：`console` 模式带 ANSI 控制字符，
不适合入库（`json` 模式逐行可解析且级别字段干净）；`APP_LOGGER_OUTPUT_PATH`
在容器里保持 `stdout`，由运行时负责落盘与轮转。

使用 ELK Stack 或 Loki：

```yaml
# docker-compose.override.yml
services:
  api:
    logging:
      driver: "fluentd"
      options:
        fluentd-address: localhost:24224
        tag: ddd-scaffold.api
```

## 备份与恢复

### 数据库备份

```bash
# 备份数据库
docker-compose exec postgres pg_dump -U postgres go_ddd_scaffold > backup_$(date +%Y%m%d_%H%M%S).sql

# 压缩备份
docker-compose exec postgres pg_dump -U postgres go_ddd_scaffold | gzip > backup_$(date +%Y%m%d_%H%M%S).sql.gz
```

### 数据库恢复

```bash
# 恢复数据库
cat backup_20260408_100000.sql | docker-compose exec -T postgres psql -U postgres go_ddd_scaffold

# 恢复压缩备份
gunzip -c backup_20260408_100000.sql.gz | docker-compose exec -T postgres psql -U postgres go_ddd_scaffold
```

### 自动备份脚本

```bash
#!/bin/bash
# backup.sh

BACKUP_DIR="/opt/backups/ddd-scaffold"
DATE=$(date +%Y%m%d_%H%M%S)
BACKUP_FILE="$BACKUP_DIR/backup_$DATE.sql.gz"

# 创建备份目录
mkdir -p $BACKUP_DIR

# 执行备份
docker-compose exec -T postgres pg_dump -U postgres go_ddd_scaffold | gzip > $BACKUP_FILE

# 删除 7 天前的备份
find $BACKUP_DIR -name "backup_*.sql.gz" -mtime +7 -delete

echo "Backup completed: $BACKUP_FILE"
```

**添加 cron 任务**：
```bash
# 每天凌晨 2 点备份
0 2 * * * /opt/ddd-scaffold/scripts/backup.sh
```

## 性能调优

### PostgreSQL 优化

```yaml
# docker-compose.yml
services:
  postgres:
    command: >
      postgres
      -c shared_buffers=256MB
      -c effective_cache_size=1GB
      -c maintenance_work_mem=64MB
      -c max_connections=100
```

### Redis 优化

```yaml
services:
  redis:
    command: >
      redis-server
      --requirepass ${REDIS_PASSWORD}
      --maxmemory 256mb
      --maxmemory-policy allkeys-lru
      --appendonly yes
```

### API 服务优化

```yaml
services:
  api:
    deploy:
      resources:
        limits:
          cpus: '2'
          memory: 1G
        reservations:
          cpus: '1'
          memory: 512M
```

## 📚 延伸阅读

- [监控配置指南](../operations/MONITORING_SETUP.md) - Prometheus + Grafana 配置
- [故障排查](../operations/TROUBLESHOOTING.md) - 常见问题解决
