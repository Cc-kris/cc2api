.PHONY: build build-backend build-frontend build-datamanagementd test test-backend test-frontend test-frontend-critical test-datamanagementd secret-scan secret-scan-tracked secret-scan-test verify-staging-manifest generate-platform-catalog

FRONTEND_CRITICAL_VITEST := \
	src/api/__tests__/client.spec.ts \
	src/api/__tests__/tokenRefresh.spec.ts \
	src/views/auth/__tests__/LinuxDoCallbackView.spec.ts \
	src/views/auth/__tests__/WechatCallbackView.spec.ts \
	src/views/user/__tests__/PaymentView.spec.ts \
	src/views/user/__tests__/PaymentResultView.spec.ts \
	src/components/user/profile/__tests__/ProfileInfoCard.spec.ts \
	src/components/user/profile/__tests__/ProfileIdentityBindingsSection.spec.ts \
	src/views/admin/__tests__/SettingsView.spec.ts

# 一键编译前后端
build: build-backend build-frontend

# 编译后端（复用 backend/Makefile）
build-backend:
	@$(MAKE) -C backend build

# 编译前端（需要已安装依赖）
build-frontend:
	@pnpm --dir frontend run build

# 编译 datamanagementd（宿主机数据管理进程）
build-datamanagementd:
	@cd datamanagement && go build -o datamanagementd ./cmd/datamanagementd

# 运行测试（后端 + 前端）
test: test-backend test-frontend

test-backend:
	@$(MAKE) -C backend test

test-frontend:
	@pnpm --dir frontend run lint:check
	@pnpm --dir frontend run typecheck
	@$(MAKE) test-frontend-critical

test-frontend-critical:
	@pnpm --dir frontend exec vitest run $(FRONTEND_CRITICAL_VITEST)

test-datamanagementd:
	@cd datamanagement && go test ./...

# 发布门禁：严格 worktree 模式，扫描「已跟踪 ∪ V06_STAGING_MANIFEST.tsv include」
# 并排除 action=exclude。manifest 缺失或存在未分类路径时直接失败，不静默降级。
secret-scan:
	@python3 tools/secret_scan.py --mode worktree

# 仅扫描已跟踪文件（本地自检用；不覆盖未跟踪的 V06 源码，不能当发布门禁）。
secret-scan-tracked:
	@python3 tools/secret_scan.py --mode tracked

secret-scan-test:
	@python3 tools/test_secret_scan.py
	@python3 tools/test_verify_staging_manifest.py

# 校验 staging manifest 与当前 git status 一致（计数动态计算，避免漂移）。
verify-staging-manifest:
	@python3 tools/verify_staging_manifest.py

# 后端平台清单 domain/platforms.go 变更后，运行本目标重新生成前端内置清单。
# TestFrontendBuiltinPlatformCatalogInSync 失败时也应运行本目标。
generate-platform-catalog:
	@cd backend && GOTOOLCHAIN=go1.27.4 GENERATE_PLATFORM_CATALOG=1 go test ./internal/service -run '^TestGenerateFrontendBuiltinPlatformCatalog$$' -count=1
