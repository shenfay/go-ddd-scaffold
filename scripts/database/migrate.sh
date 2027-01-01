#!/bin/bash

# 数据库迁移脚本
# 用法: ./scripts/database/migrate.sh [up|down|status|force]
# 注意：相对路径（backend/configs/.env、migrations）以仓库根为 cwd，
# 请在仓库根执行（backend/Makefile 的 db-status 已先 cd ..）。

set -euo pipefail

# 颜色输出
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

print_info() {
    echo -e "${GREEN}$1${NC}"
}

print_warning() {
    echo -e "${YELLOW}⚠️  $1${NC}"
}

print_error() {
    echo -e "${RED}❌ $1${NC}"
}

# 加载环境变量
# backend/configs/.env 只有 APP_DATABASE_*（APP_ 前缀统一改造后本脚本是漏网之鱼），
# 因此这里优先用用户显式导出的 DATABASE_URL，其次才从 APP_DATABASE_* 拼装。
ENV_FILE="backend/configs/.env"
if [ -z "${DATABASE_URL:-}" ] && [ -f "$ENV_FILE" ]; then
    # 旧写法 export $(grep -v '^#' "$ENV_FILE" | xargs) 会把含空格/引号的值拆坏
    # （xargs 按空白重切词），改为整体 source：set -a 让文件里的赋值自动导出
    set -a
    # shellcheck disable=SC1090
    . "$ENV_FILE"
    set +a
fi

if [ -z "${DATABASE_URL:-}" ]; then
    if [ -n "${APP_DATABASE_HOST:-}" ]; then
        # golang-migrate 的 postgres driver 按 URL 解析；若密码含 : / @ ? 等保留字符，
        # 需先 urlencode 或改为直接导出 DATABASE_URL
        DATABASE_URL="postgres://${APP_DATABASE_USER:-postgres}:${APP_DATABASE_PASSWORD:-}@${APP_DATABASE_HOST}:${APP_DATABASE_PORT:-5432}/${APP_DATABASE_NAME:-go_ddd_scaffold}?sslmode=${APP_DATABASE_SSL_MODE:-disable}"
        export DATABASE_URL
    fi
fi

if [ -z "${DATABASE_URL:-}" ]; then
    print_error "缺少数据库连接信息：既没有 DATABASE_URL，也没有 APP_DATABASE_HOST"
    echo "两种供法任选其一："
    echo "  1. 复制 backend/configs/.env.example 为 backend/configs/.env，填好 APP_DATABASE_*"
    echo "  2. 直接导出完整连接串：export DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable'"
    exit 1
fi

ACTION=${1:-help}

case $ACTION in
    up)
        print_info "🚀 Running migrations up..."
        cd backend
        if command -v migrate &> /dev/null; then
            migrate -path migrations -database "$DATABASE_URL" up
        else
            print_warning "migrate CLI not found, using Makefile..."
            make migrate-up
        fi
        print_info "✅ Migrations completed"
        ;;
    
    down)
        print_warning "⬇️  Rolling back last migration..."
        cd backend
        if command -v migrate &> /dev/null; then
            migrate -path migrations -database "$DATABASE_URL" down 1
        else
            make migrate-down
        fi
        print_info "✅ Rollback completed"
        ;;
    
    status)
        print_info "📊 Migration status..."
        cd backend
        if command -v migrate &> /dev/null; then
            migrate -path migrations -database "$DATABASE_URL" version
        else
            make migrate-status
        fi
        ;;
    
    force)
        VERSION=${2:-}
        if [ -z "$VERSION" ]; then
            print_error "Version required for force"
            echo "Usage: $0 force <version>"
            exit 1
        fi
        print_warning "⚠️  Forcing migration to version $VERSION..."
        cd backend
        if command -v migrate &> /dev/null; then
            migrate -path migrations -database "$DATABASE_URL" force "$VERSION"
        else
            print_error "migrate CLI required for force operation"
            exit 1
        fi
        print_info "✅ Force completed"
        ;;
    
    help|*)
        echo "Usage: $0 {up|down|status|force}"
        echo ""
        echo "Commands:"
        echo "  up      - Run all pending migrations"
        echo "  down    - Rollback last migration"
        echo "  status  - Show current migration version"
        echo "  force   - Force migration to specific version"
        echo ""
        echo "Examples:"
        echo "  $0 up              # Run all migrations"
        echo "  $0 down            # Rollback last migration"
        echo "  $0 status          # Check migration status"
        echo "  $0 force 3         # Force to version 3"
        exit 0
        ;;
esac
