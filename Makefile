# ITSM Makefile - 构建和部署自动化
.PHONY: help build build-backend build-frontend build-images build-parallel build-no-cache deploy deploy-backend deploy-frontend prod-init prod-deploy prod-health prod-status test test-backend test-frontend test-scripts test-unit test-e2e lint lint-backend lint-frontend type-check check-contracts docs-gate check-handlers-hygiene fresh-install-gate scope-creep product-drift verify-scripts fmt-backend repo-go-gate repo-go-gate-quick entgen entgen-check entgen-verify ci-parity ci-parity-strict health dev-health dev-start-docker dev-start-local dev-stop dev-stop-docker dev-stop-local dev-clean dev-reset dev-rebuild dev-backend-local dev-run-api dev-frontend-only dev-seed-demo swagger-gen clean clean-all logs restart status version

# 默认版本
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "latest")
# 镜像 registry 前缀（供 build-images 统一构建器使用，如 ghcr.io/heidsoft/）
REGISTRY ?=
ENV_FILE ?= .env.prod
# Go 工具链（本机多版本共存时可用 GO=/path/to/go 覆盖）
GO ?= go
COMPOSE_FILE ?= docker-compose.prod.yml

# 颜色
BLUE = \033[0;34m
GREEN = \033[0;32m
NC = \033[0m

help: ## 显示帮助信息
	@echo "$(BLUE)ITSM 构建系统$(NC)"
	@echo ""
	@echo "用法: make [target]"
	@echo ""
	@echo "目标:"
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  $(GREEN)%-20s$(NC) %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: build-backend build-frontend ## 构建所有镜像
	@echo "$(GREEN)构建完成！$(NC)"

build-backend: ## 构建后端镜像
	@echo "$(BLUE)构建后端镜像...$(NC)"
	DOCKER_BUILDKIT=1 docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) \
		build --build-arg "VERSION=$(VERSION)" itsm-backend

build-frontend: ## 构建前端镜像
	@echo "$(BLUE)构建前端镜像...$(NC)"
	DOCKER_BUILDKIT=1 docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) \
		build --build-arg "VERSION=$(VERSION)" itsm-frontend

build-parallel: ## 并行构建前后端
	@echo "$(BLUE)并行构建前后端...$(NC)"
	DOCKER_BUILDKIT=1 COMPOSE_DOCKER_CLI_BUILD=1 \
		docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) \
		build --parallel --build-arg "VERSION=$(VERSION)"

build-no-cache: ## 不使用缓存构建
	@echo "$(BLUE)无缓存构建...$(NC)"
	DOCKER_BUILDKIT=1 docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) \
		build --no-cache --build-arg "VERSION=$(VERSION)"

deploy: ## 部署到生产环境
	@echo "$(BLUE)部署到生产环境...$(NC)"
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) down
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) up -d
	@echo "$(GREEN)部署完成！$(NC)"

deploy-backend: ## 只部署后端
	@echo "$(BLUE)部署后端...$(NC)"
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) up -d itsm-backend itsm-worker

deploy-frontend: ## 只部署前端
	@echo "$(BLUE)部署前端...$(NC)"
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) up -d itsm-frontend

restart: ## 重启所有服务
	@echo "$(BLUE)重启服务...$(NC)"
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) restart

restart-backend: ## 重启后端
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) restart itsm-backend itsm-worker

restart-frontend: ## 重启前端
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) restart itsm-frontend

logs: ## 查看所有日志
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) logs -f

logs-backend: ## 查看后端日志
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) logs -f itsm-backend

logs-frontend: ## 查看前端日志
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) logs -f itsm-frontend

# 单元链路：后端 go test + 前端 jest + 门禁脚本自测。
# 不含 E2E（需整栈，make test-e2e）与 RLS 专项（需 integration_rls tag）。
test: test-backend test-frontend test-scripts ## 运行单元/门禁自测链路（不含 E2E、RLS 专项）
	@echo "$(GREEN)测试完成！$(NC)"

test-backend: ## 运行后端测试
	@echo "$(BLUE)运行后端测试...$(NC)"
	cd itsm-backend && go test ./...

test-frontend: ## 运行前端测试
	@echo "$(BLUE)运行前端测试...$(NC)"
	cd itsm-frontend && npm test

test-scripts: ## 运行门禁脚本自测（node --test，CI docs-gate 同款命令）
	@echo "$(BLUE)运行门禁脚本自测...$(NC)"
	node --test scripts/__tests__/*.test.js

test-unit: ## 运行单元测试
	cd itsm-backend && go test ./...
	cd itsm-frontend && npm run test:unit

test-e2e: ## 运行E2E测试
	cd itsm-frontend && npm run test:e2e

lint: lint-backend lint-frontend ## 运行所有lint
	@echo "$(GREEN)Lint完成！$(NC)"

lint-backend: ## 运行后端lint
	@echo "$(BLUE)运行后端lint...$(NC)"
	cd itsm-backend && golangci-lint run

lint-frontend: ## 运行前端lint
	@echo "$(BLUE)运行前端lint...$(NC)"
	cd itsm-frontend && npm run lint

type-check: ## TypeScript类型检查
	cd itsm-frontend && npm run type-check

check-contracts: ## 校验工程契约（API 同源、部署、CI 与安全门禁）
	@echo "$(BLUE)校验工程契约...$(NC)"
	@node scripts/check-engineering-contracts.js

preflight: ## 升级/部署前预检（环境/端口/镜像/漂移/索引；BLOCKER 退出码 1）
	@echo "$(BLUE)运行升级前预检...$(NC)"
	@bash scripts/preflight.sh $(PREFLIGHT_ARGS)

release-evidence: ## 生成发布证据包（SHA/digest/迁移/E2E 聚合；output/release-evidence-<版本>.md）
	@echo "$(BLUE)生成发布证据包...$(NC)"
	@bash scripts/release-evidence.sh

docs-gate: ## 运行文档质量门禁（C.6 产品口径漂移默认 hard；C.1–C.5 传 DOCS_GATE_ARGS=--strict 才 hard）
	@echo "$(BLUE)运行文档质量门禁...$(NC)"
	@bash scripts/docs-gate/run-all.sh $(DOCS_GATE_ARGS)

product-drift: ## 检查产品口径漂移（成熟度口径/领域清单/零路由域包/表面棘轮/覆盖率口径；默认 hard，--advisory 仅报告）
	@echo "$(BLUE)检查产品口径漂移（Gate C.6）...$(NC)"
	@bash scripts/docs-gate/check-product-drift.sh $(PRODUCT_DRIFT_ARGS)

scope-creep: ## 检查产品需求收敛（空壳前端模块/预览域棘轮/规划能力面冻结；默认 hard，--advisory 仅报告）
	@echo "$(BLUE)检查产品需求收敛（Gate C.7）...$(NC)"
	@bash scripts/docs-gate/check-scope-creep.sh $(SCOPE_CREEP_ARGS)

check-handlers-hygiene: ## 检查 handlers 垂直切片卫生（裸奔域/域间 import；--strict 传 HANDLERS_GATE_ARGS=--strict）
	@echo "$(BLUE)检查 handlers 分层卫生...$(NC)"
	@bash scripts/check-handlers-hygiene.sh $(HANDLERS_GATE_ARGS)

tenant-audit: ## 只读报告：Ent 更新/删除语句链是否带租户谓词（P0-2b，不失败）
	@echo "$(BLUE)扫描无租户谓词的写语句链（报告模式）...$(NC)"
	@cd itsm-backend && go run ./cmd/tenant-write-audit -baseline scripts/tenant-write-audit-baseline.txt

tenant-audit-strict: ## 门禁：基线之外新增无租户写语句链即失败（P0-2b）
	@echo "$(BLUE)扫描无租户谓词的写语句链（基线外新增即失败）...$(NC)"
	@cd itsm-backend && go run ./cmd/tenant-write-audit -baseline scripts/tenant-write-audit-baseline.txt -strict

tenant-idor-matrix: ## 门禁（Gate 4）：两租户 IDOR 负向矩阵，跑全部跨租户 HTTP 用例并留证；任一 FAIL/SKIP 即失败
	@echo "$(BLUE)运行两租户 IDOR 负向矩阵...$(NC)"
	@bash scripts/acceptance/tenant-idor-matrix.sh

fresh-install-gate: ## 空卷首装门禁：postgres+redis+itsm-init 全新安装，断言迁移入账/流程模板已部署/绑定零悬空（GATE_BUILD=0 复用镜像，GATE_KEEP=1 保留现场）
	@echo "$(BLUE)运行空卷首装门禁...$(NC)"
	@bash scripts/fresh-install-gate.sh

# ========================
# 生产语义化入口（README 引用的稳定目标名）
# ========================

# 生产必需的随机密钥变量。docker-compose.prod.yml 用 ${VAR:?...} 语法强制要求它们，
# 缺失时 compose 在**解析阶段**就报错退出（"required variable ... is missing"），
# 用户拿到的却是刚刚由 prod-init 生成的 .env.prod —— 即交付链路自相矛盾。
# 这里的清单必须与 docker-compose.prod.yml 的核心路径（不含 profile 可选服务）
# 必需变量保持同步，由 scripts/__tests__/prod-init-secrets.test.js 守卫。
PROD_INIT_SECRET_VARS = DB_PASSWORD REDIS_PASSWORD JWT_SECRET CONNECTOR_CONFIG_ENCRYPTION_KEY AI_SERVICE_TOKEN

prod-init: ## 生成 .env.prod（不覆盖已有文件），空密钥字段填充随机值
	@if [ -f .env.prod ]; then \
		echo "$(RED).env.prod 已存在，跳过生成以避免覆盖真实凭据$(NC)"; \
	else \
		cp .env.prod.example .env.prod; \
		for k in $(PROD_INIT_SECRET_VARS); do \
			val=$$(openssl rand -hex 32); \
			perl -pi -e "s{^$${k}=.*}{$${k}=$${val}}" .env.prod; \
		done; \
		echo "$(GREEN).env.prod 已生成：$(PROD_INIT_SECRET_VARS) 已填入随机值$(NC)"; \
		echo "$(RED)仍必须手动设置：ADMIN_PASSWORD、VERSION、域名与入口 TLS 等全部 [REQUIRED] 项$(NC)"; \
		echo "$(RED)ITSM_BACKEND_TOKEN 需签发签名 JWT：运行 'make prod-service-token'$(NC)"; \
	fi
	@$(MAKE) --no-print-directory prod-volumes

# 预创建生产 compose 声明为 external 的数据卷。
# docker-compose.prod.yml 把 postgres/redis 数据卷锁定为 external + 固定卷名，
# 以免拆分项目名后 Postgres 挂到空卷导致"数据消失"。但 external 卷必须**预先存在**，
# 否则首次部署的 `docker compose up` 直接报
#   "external volume itsm_postgres_prod_data not found"。
# 已有卷不动（docker volume create 对已存在卷是幂等的）。
prod-volumes: ## 预创建生产 compose 所需的 external 数据卷（幂等）
	@for v in itsm_postgres_prod_data itsm_redis_prod_data; do \
		if docker volume inspect "$$v" >/dev/null 2>&1; then \
			echo "$(GREEN)数据卷已存在：$$v$(NC)"; \
		else \
			docker volume create "$$v" >/dev/null && echo "$(GREEN)已创建数据卷：$$v$(NC)"; \
		fi; \
	done

# 签发 ai-service 回连后端用的 service JWT，写入 .env.prod 的 ITSM_BACKEND_TOKEN。
# 密钥只从 JWT_SECRET 环境变量读（与后端同一密钥），token 落在 .env.prod 而非日志。
#
# 这里用 docker run 直接跑镜像，**不能**用 docker compose run：
# ITSM_BACKEND_TOKEN 是 docker-compose.prod.yml 的必需变量（:? 语法），compose 在
# 解析阶段就要求它非空 —— 而它正是本命令要生成的东西。用 compose run 会形成
# 鸡生蛋死锁，用户永远签不出第一个 token（2027-01-01 R1.0 安装验收实测）。
# docker run 只读取镜像，不解析 compose 文件，因此不受该约束影响。
prod-service-token: ## 用发行镜像内的生成器签发 ITSM_BACKEND_TOKEN 并写入 .env.prod
	@if [ ! -f .env.prod ]; then \
		echo "$(RED).env.prod 不存在，请先运行 make prod-init$(NC)"; exit 1; \
	fi; \
	version=$$(grep -E '^VERSION=' .env.prod | head -1 | cut -d= -f2- | xargs); \
	if [ -z "$$version" ]; then echo "$(RED).env.prod 缺少 VERSION$(NC)"; exit 1; fi; \
	if ! grep -qE '^JWT_SECRET=.+' .env.prod; then \
		echo "$(RED).env.prod 缺少 JWT_SECRET$(NC)"; exit 1; \
	fi; \
	token=$$(docker run --rm --entrypoint ./service-token-gen \
		--env-file .env.prod "itsm-backend:$${version}" \
		-tenant-id 1 -ttl 8760h 2>/dev/null | tail -1); \
	if [ -z "$$token" ]; then \
		echo "$(RED)签发失败：请确认镜像已构建并包含 service-token-gen（make build-images）$(NC)"; \
		echo "$(RED)当前会尝试：docker run --rm itsm-backend:$${version} ./service-token-gen$(NC)"; \
		exit 1; \
	fi; \
	perl -pi -e "s{^ITSM_BACKEND_TOKEN=.*}{ITSM_BACKEND_TOKEN=$$token}" .env.prod; \
	echo "$(GREEN)ITSM_BACKEND_TOKEN 已签发并写入 .env.prod$(NC)"

prod-init-check: ## 校验 .env.prod 是否满足生产 compose 的全部核心必需变量（不修改文件）
	@missing=""; \
	for k in $(PROD_INIT_SECRET_VARS) ADMIN_PASSWORD VERSION ITSM_BACKEND_TOKEN; do \
		val=$$(grep -E "^$${k}=" .env.prod 2>/dev/null | head -1 | cut -d= -f2- | sed 's/[[:space:]]*#.*$$//' | xargs); \
		if [ -z "$$val" ]; then missing="$$missing $$k"; fi; \
	done; \
	if [ -n "$$missing" ]; then \
		echo "$(RED).env.prod 缺少必需值：$$missing$(NC)"; \
		echo "$(RED)请手动补齐后重试（ADMIN_PASSWORD 等需自行设定的项不会被自动生成）$(NC)"; \
		exit 1; \
	fi; \
	echo "$(GREEN).env.prod 核心必需变量齐全$(NC)"

prod-deploy: deploy ## 部署到生产环境（deploy 别名）
prod-health: health ## 生产健康检查（health 别名）
prod-status: status ## 生产状态查询（status 别名）
# 统一构建器：一次构建 backend / frontend / ai-service / guidance_sidecar 四个镜像。
# 历史上这里是 `build-images: build` 的 compose 别名，只构建 2 个镜像且完全忽略
# REGISTRY，与 docs/deployment-optimization.md §5 和 dev-commands-reference.md
# 承诺的用法不符；`make build` 仍保留 compose 语义不变。
build-images: ## 构建全部 4 个服务镜像（统一构建器，支持 VERSION/REGISTRY）
	@echo "$(BLUE)构建全部服务镜像 (VERSION=$(VERSION), REGISTRY=$(REGISTRY))...$(NC)"
	VERSION="$(VERSION)" REGISTRY="$(REGISTRY)" bash scripts/build-images.sh "$(VERSION)"

verify-scripts: ## 校验 scripts 下全部 shell 脚本语法
	@echo "$(BLUE)校验脚本语法...$(NC)"
	@fail=0; for f in scripts/*.sh scripts/docs-gate/*.sh; do \
		bash -n "$$f" || { echo "语法错误: $$f"; fail=1; }; \
	done; if [ $$fail -eq 1 ]; then exit 1; fi
	@echo "$(GREEN)所有脚本语法通过$(NC)"

# ========================
# 开发环境语义化别名
# ========================

dev-health: ## 开发环境健康检查
	@docker compose -f docker-compose.dev.yml exec -T itsm-frontend node scripts/dev-ready.mjs

dev-stop-docker: dev-stop ## 停止 Docker 开发环境（dev-stop 别名）
dev-clean: dev-reset ## 清理开发数据卷（dev-reset 别名：删除本地数据库与对象存储数据）
dev-start-local: dev-backend-local ## 本机热更新开发（DB/Redis 走容器，Go/Next 本地运行）
dev-stop-local: ## 停止本地开发进程说明
	@echo "本地 Go/Next 进程为前台运行：在对应终端按 Ctrl-C 停止；停容器请执行 make dev-stop"

health: ## 健康检查
	@echo "$(BLUE)检查服务状态...$(NC)"
	@curl -s http://localhost/api/v1/health | jq . || echo "后端不健康"
	@curl -s http://localhost | head -1 || echo "前端不健康"

# ========================
# 开发环境优化命令
# ========================

dev-start-docker: ## 启动 Docker 开发环境并等待登录页和数据库初始化就绪
	@DOCKER_BUILDKIT=1 docker compose -f docker-compose.dev.yml up -d --build --wait --wait-timeout 420 || { \
		echo "启动失败，请运行 make dev-status 和 make dev-logs 检查失败的服务"; exit 1; }
	@address=$$(docker compose -f docker-compose.dev.yml port itsm-frontend 3000) && \
		echo "ITSM 已就绪，请访问 http://localhost:$${address##*:}/login （账号 admin）"

dev-rebuild: ## 重建开发环境镜像（启用BuildKit缓存）
	@echo "$(BLUE)重建开发环境（保留缓存）...$(NC)"
	@DOCKER_BUILDKIT=1 docker compose -f docker-compose.dev.yml build --pull itsm-backend itsm-frontend
	@docker compose -f docker-compose.dev.yml up -d itsm-backend itsm-frontend
	@echo "$(GREEN)重建完成$(NC)"

dev-backend-local: ## 准备本机开发所需的数据库、缓存与初始配置
	@docker compose -f docker-compose.dev.yml up -d --wait postgres redis
	@docker compose -f docker-compose.dev.yml run --rm --build --no-deps itsm-init
	@echo "初始化完成。在仓库根目录运行 make dev-run-api，另开终端运行 cd itsm-frontend && npm ci --legacy-peer-deps && ITSM_BACKEND_URL=http://127.0.0.1:8090 npm run dev -- --hostname 127.0.0.1"

dev-run-api: ## 使用开发容器实际映射的端口，在前台运行本机 Go 后端
	@set -e; \
		pg=$$(docker compose -f docker-compose.dev.yml port postgres 5432); \
		cache=$$(docker compose -f docker-compose.dev.yml port redis 6379); \
		for addr in "$$pg" "$$cache"; do \
			case "$$addr" in 127.0.0.1:[0-9]*) continue ;; esac; \
			echo "开发端口不可用，请先运行 make dev-start-local" >&2; exit 1; \
		done; \
		cd itsm-backend; \
		DB_HOST=127.0.0.1 DB_PORT="$${pg##*:}" DB_USER=itsm_user DB_PASSWORD=dev123 DB_NAME=itsm \
		REDIS_HOST=127.0.0.1 REDIS_PORT="$${cache##*:}" REDIS_PASSWORD= \
		ENV=development ITSM_LOCAL_ONLY=true SERVER_MODE=debug ITSM_BOOTSTRAP_ONLY=false \
		ITSM_AUTO_MIGRATE=false ITSM_AUTO_SEED=false \
		JWT_SECRET=dev-secret-key-change-in-production-minimum-32-characters-long \
		$(GO) run .

dev-stop: ## 停止开发环境
	@echo "$(BLUE)停止开发环境...$(NC)"
	docker compose -f docker-compose.dev.yml --profile "*" down
	@echo "$(GREEN)停止完成$(NC)"

dev-logs: ## 查看开发环境日志
	docker compose -f docker-compose.dev.yml logs -f

dev-status: ## 显示开发环境状态
	docker compose -f docker-compose.dev.yml --profile "*" ps -a

dev-reset: ## 重置开发环境（清除所有数据）
	@echo "$(RED)警告：将删除所有开发数据！$(NC)"
	@printf "确认删除本地开发卷和前端缓存？(y/N) "; \
		read -r answer && { [ "$$answer" = y ] || [ "$$answer" = Y ]; } || exit 1
	docker compose -f docker-compose.dev.yml --profile "*" down -v
	rm -rf itsm-frontend/.next
	@echo "$(GREEN)重置完成，执行 make dev-start-docker 重新启动$(NC)"

dev-frontend-only: ## 仅启动前端开发服务器（需要后端已运行）
	@echo "$(BLUE)启动前端热重载开发服务器...$(NC)"
	cd itsm-frontend && npm run dev

dev-seed-demo: ## 播种演示数据（事件/问题/变更/知识库），幂等可重复执行
	@echo "$(BLUE)连接开发数据库播种演示数据...$(NC)"
	@port="$$DB_PORT"; \
		if [ -z "$$port" ]; then \
			address=$$(docker compose -f docker-compose.dev.yml port postgres 5432) || exit 1; \
			port=$${address##*:}; \
		fi; \
		cd itsm-backend && \
		DB_HOST="$${DB_HOST:-127.0.0.1}" DB_PORT="$$port" \
		DB_USER="$${DB_USER:-itsm_user}" DB_PASSWORD="$${DB_PASSWORD:-dev123}" \
		DB_NAME="$${DB_NAME:-itsm}" \
		ITSM_SEED_CONFIG=config/seed/demo.json \
		$(GO) run -tags seed_demo .
	@echo "$(GREEN)完成：使用已有管理员账号登录查看演示数据$(NC)"

entgen: ## 重新生成 ent 代码（隔离暂存 + 差分同步，失败不写 ent/）
	@bash itsm-backend/scripts/entgen.sh

entgen-check: ## 校验 ent 生成代码与 schema 一致（CI 用，不写盘）
	@bash itsm-backend/scripts/entgen.sh --check

entgen-verify: ## 校验 ent 产物格式、编译与测试（本地用，不再跑一次生成）
	@echo "$(BLUE)检查 ent/ gofmt...$(NC)"
	@cd itsm-backend && test -z "$$(gofmt -l ent)" || { echo "ent/ 需要 gofmt:"; gofmt -l ent; exit 1; }
	@echo "$(BLUE)构建后端...$(NC)"
	@cd itsm-backend && $(GO) build ./...
	@echo "$(BLUE)运行后端测试...$(NC)"
	@cd itsm-backend && $(GO) test ./...
	@echo "$(GREEN)entgen-verify 完成$(NC)"

swagger-gen: ## 重新生成 OpenAPI/Swagger 文档（itsm-backend/docs，版本锁定 go.mod）
	@echo "$(BLUE)生成 Swagger 文档...$(NC)"
	cd itsm-backend && $(GO) run github.com/swaggo/swag/cmd/swag init -d . -g main.go -o docs --parseDependency --parseInternal
	@echo "$(GREEN)已更新 itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}$(NC)"

fmt-backend: ## 用 CI 同版本 gofumpt 格式化后端（backend-ci / lint 前置）
	@echo "$(BLUE)格式化 itsm-backend（gofumpt v0.7.0，与 backend-ci.yml pin 一致）...$(NC)"
	cd itsm-backend && \
	  GOBIN="$$($(GO) env GOPATH)/bin"; \
	  if [ ! -x "$$GOBIN/gofumpt" ]; then GOTOOLCHAIN=auto $(GO) install mvdan.cc/gofumpt@v0.7.0; fi; \
	  "$$GOBIN/gofumpt" -w .
	@echo "$(GREEN)完成。请用 git diff --stat 复核，并把格式化改动单独提交。$(NC)"

repo-go-gate: ## 仓库级 Go 质量门禁：全模块 format+vet+build+Ent+Swagger（QA-0363）
	@bash scripts/static-gates/check-repo-go-quality.sh --with-ent --with-swagger

repo-go-gate-quick: ## 快速格式门禁：全模块 gofumpt（与 backend-ci Lint 同作用域）
	@bash scripts/static-gates/check-repo-go-quality.sh --format-only

ci-parity: ## 本地复现远端 CI 高频红灯（报告模式，不阻断）
	@bash scripts/check-ci-parity.sh

ci-parity-strict: ## 本地复现远端 CI 高频红灯（有差异即失败）
	@bash scripts/check-ci-parity.sh --strict

status: ## 显示服务状态
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) ps

clean: ## 清理构建缓存
	@echo "$(BLUE)清理构建缓存...$(NC)"
	docker system prune -f
	docker volume prune -f
	rm -rf .build-cache
	@echo "$(GREEN)清理完成！$(NC)"

clean-all: ## 清理所有（包括数据）
	@echo "$(BLUE)清理所有数据...$(NC)"
	docker compose -f $(COMPOSE_FILE) --env-file $(ENV_FILE) down -v
	docker system prune -af
	@echo "$(GREEN)清理完成！$(NC)"

db-shell: ## 连接数据库
	docker exec -it itsm-postgres-prod psql -U itsm -d itsm_prod

redis-shell: ## 连接Redis
	docker exec -it itsm-redis-prod redis-cli -a $(REDIS_PASSWORD)

backend-shell: ## 进入后端容器
	docker exec -it itsm-backend-prod sh

frontend-shell: ## 进入前端容器
	docker exec -it itsm-frontend-prod sh

backup: ## 备份数据库
	@echo "$(BLUE)备份数据库...$(NC)"
	docker exec itsm-postgres-prod pg_dump -U itsm itsm_prod > backup_$(shell date +%Y%m%d_%H%M%S).sql
	@echo "$(GREEN)备份完成！$(NC)"

restore: ## 恢复数据库（需要指定BACKUP_FILE）
	@if [ -z "$(BACKUP_FILE)" ]; then echo "用法: make restore BACKUP_FILE=backup.sql"; exit 1; fi
	@echo "$(BLUE)恢复数据库...$(NC)"
	docker exec -i itsm-postgres-prod psql -U itsm itsm_prod < $(BACKUP_FILE)
	@echo "$(GREEN)恢复完成！$(NC)"

version: ## 显示版本信息
	@echo "版本: $(VERSION)"
	@echo "环境文件: $(ENV_FILE)"
	@echo "Compose文件: $(COMPOSE_FILE)"

prod-backup: ## prod 数据库备份（原子落盘+完整性校验，保留 KEEP_BACKUPS=7 份；--verify 附加完整标记校验）
	./scripts/prod-backup.sh $(BACKUP_ARGS)

prod-restore-drill: ## prod 备份恢复演练（隔离临时库恢复+行数断言，输出 RTO/RPO；可指定 DRILL_FILE=<file>）
	./scripts/prod-restore-drill.sh $(DRILL_FILE)

PLIST_LABEL=com.itsm.prod-backup
PLIST_PATH=$(HOME)/Library/LaunchAgents/$(PLIST_LABEL).plist
prod-backup-install: ## 安装 launchd 定时备份（每日 03:00 自动备份+完整性校验）
	@mkdir -p $(HOME)/Library/LaunchAgents
	sed -e "s|__REPO_ROOT__|$(CURDIR)|g" scripts/com.itsm.prod-backup.plist.template > $(PLIST_PATH)
	launchctl unload $(PLIST_PATH) 2>/dev/null || true
	launchctl load $(PLIST_PATH)
	@echo "$(GREEN)launchd 备份任务已安装: $(PLIST_PATH)（每日 03:00）$(NC)"
	@echo "查看运行日志: $(CURDIR)/backups/launchd.log"

prod-backup-uninstall: ## 卸载 launchd 定时备份
	launchctl unload $(PLIST_PATH) 2>/dev/null || true
	rm -f $(PLIST_PATH)
	@echo "$(GREEN)launchd 备份任务已卸载$(NC)"

prod-backup-status: ## 查看 launchd 定时备份状态与最近一次运行结果
	@if [ ! -f "$(PLIST_PATH)" ]; then echo "未安装（make prod-backup-install 安装）"; exit 0; fi
	launchctl list | grep $(PLIST_LABEL) || echo "launchd 未加载该任务"
	@tail -5 $(CURDIR)/backups/launchd.log 2>/dev/null || echo "尚无运行日志"
