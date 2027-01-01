#!/bin/bash

# 运行所有测试脚本
# 用法: ./scripts/testing/run-all-tests.sh

set -euo pipefail

# 颜色输出
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

print_header() {
    echo ""
    echo "======================================"
    echo -e "${GREEN}$1${NC}"
    echo "======================================"
    echo ""
}

print_success() {
    echo -e "${GREEN}✅ $1${NC}"
}

print_warning() {
    echo -e "${YELLOW}⚠️  $1${NC}"
}

print_error() {
    echo -e "${RED}❌ $1${NC}"
}

TOTAL_TESTS=0
PASSED_TESTS=0
FAILED_TESTS=0
SKIPPED_TESTS=0
FAILED_NAMES=()
SKIPPED_NAMES=()

run_test() {
    local test_name=$1
    local test_command=$2
    
    TOTAL_TESTS=$((TOTAL_TESTS + 1))
    
    echo ""
    print_header "Running: $test_name"
    
    # 两个必须点：
    # 1) 放到 bash -c 的子进程里执行，否则 test_command 中的 "cd backend" 会永久改变
    #    当前 shell 的 cwd，后面的 ./scripts/testing/core-flow-test.sh 一类的相对路径全部失效；
    # 2) 失败不再向外 return 1（set -e 下会让脚本当场退出、汇总永远打不出来），
    #    改用 if 判定吞掉退出码，失败名记入数组后继续跑下一个用例。
    if bash -c "$test_command"; then
        print_success "$test_name PASSED"
        PASSED_TESTS=$((PASSED_TESTS + 1))
    else
        print_error "$test_name FAILED"
        FAILED_TESTS=$((FAILED_TESTS + 1))
        FAILED_NAMES+=("$test_name")
    fi
    return 0
}

echo "🧪 Running all tests..."

# 1. 单元测试
run_test "Unit Tests" "cd backend && go test -v ./internal/... ./pkg/... -count=1"

# 2. 集成测试
run_test "Integration Tests" "cd backend && go test -v ./test/integration/... -count=1"

# 3. 核心功能测试（需要服务运行）
echo ""
print_warning "Checking if services are running for E2E tests..."
if curl -s http://localhost:8080/health > /dev/null 2>&1; then
    run_test "E2E Core Flow Tests" "./scripts/testing/core-flow-test.sh"
else
    # 环境条件不满足属于 SKIPPED，不是用例失败，计入 FAILED 会把退出码带假阳性
    print_warning "Skipping E2E tests (services not running)"
    TOTAL_TESTS=$((TOTAL_TESTS + 1))
    SKIPPED_TESTS=$((SKIPPED_TESTS + 1))
    SKIPPED_NAMES+=("E2E Core Flow Tests")
fi

# 总结
echo ""
echo "======================================"
echo "📊 Test Summary"
echo "======================================"
echo "Total:   $TOTAL_TESTS"
echo -e "Passed:  ${GREEN}$PASSED_TESTS${NC}"
echo -e "Failed:  ${RED}$FAILED_TESTS${NC}"
echo -e "Skipped: ${YELLOW}$SKIPPED_TESTS${NC}"
echo ""

if [ ${#FAILED_NAMES[@]} -gt 0 ]; then
    echo "失败用例:"
    for name in "${FAILED_NAMES[@]}"; do
        echo "  - $name"
    done
    echo ""
fi

if [ ${#SKIPPED_NAMES[@]} -gt 0 ]; then
    echo "跳过用例（服务未运行）:"
    for name in "${SKIPPED_NAMES[@]}"; do
        echo "  - $name"
    done
    echo ""
fi

if [ $FAILED_TESTS -eq 0 ]; then
    print_success "All tests passed!"
    exit 0
else
    print_error "Some tests failed"
    exit 1
fi
