.PHONY: build test lint tidy clean aicli aicli-console aicli-mesh aicli-remote-tools install-aicli uninstall-aicli package-server contract contract-check
.PHONY: arch-check arch-baseline arch-report debt-ratio

BACKEND_DIR := backend
FRONTEND_DIR := frontend

# ---- aicli build / install ----
BIN_NAME    := aicli
CMD_PATH    := ./cmd/aicli
CONSOLE_BIN_NAME := aicli-console
CONSOLE_CMD_PATH := ./cmd/aicli-console
MESH_BIN_NAME := aicli-mesh
MESH_CMD_PATH := ./cmd/aicli-mesh
REMOTE_TOOLS_BIN_NAME := aicli-remote-tools
REMOTE_TOOLS_CMD_PATH := ./cmd/aicli-remote-tools
VERSION     ?= $(shell cat VERSION 2>/dev/null || echo dev)
# 在不同平台拿到一个 ISO-8601 的构建时间（GNU date / BusyBox / git bash 都支持 -u）
BUILD_TIME  ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS     := -s -w -X main.version=$(VERSION) -X main.buildTime=$(BUILD_TIME)

build:
	cd $(BACKEND_DIR) && go build ./...

# 单独构建 aicli 二进制到仓库根目录（开发者本地使用）
aicli:
	cd $(BACKEND_DIR) && go build -trimpath -ldflags "$(LDFLAGS)" -o ../$(BIN_NAME) $(CMD_PATH)

# 构建 Windows 原生 Console 启动器。它在 MobaXterm/mintty 等 pipe/PTY
# 环境中通过 CREATE_NEW_CONSOLE 启动同目录的 aicli.exe。
aicli-console:
	cd $(BACKEND_DIR) && go build -trimpath -ldflags "-s -w" -o ../$(CONSOLE_BIN_NAME) $(CONSOLE_CMD_PATH)

# 构建网格运维 CLI（aicli-mesh：ls/show/url/gc/doctor/version）。
# 只注入版本号（与 scripts/build.ps1 的 main-version 口径一致）。
aicli-mesh:
	cd $(BACKEND_DIR) && go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o ../$(MESH_BIN_NAME) $(MESH_CMD_PATH)

# 构建远端工具服务 CLI（aicli-remote-tools：目标机侧的 ssh/http 服务，以及本机侧的
# envd 后端 serve --stdio --backend envd）。
aicli-remote-tools:
	cd $(BACKEND_DIR) && go build -trimpath -ldflags "$(LDFLAGS)" -o ../$(REMOTE_TOOLS_BIN_NAME) $(REMOTE_TOOLS_CMD_PATH)

# 安装 aicli 到 $GOBIN（默认 $(go env GOPATH)/bin）
# 该目录通常已在用户 PATH 中，跨平台一致；可通过 GOBIN=/your/dir make install-aicli 覆盖
install-aicli:
	cd $(BACKEND_DIR) && go install -trimpath -ldflags "$(LDFLAGS)" $(CMD_PATH)
	cd $(BACKEND_DIR) && go install -trimpath -ldflags "-s -w" $(CONSOLE_CMD_PATH)
	@echo "Installed $(BIN_NAME) to $$(go env GOBIN 2>/dev/null || echo $$(go env GOPATH)/bin)"

uninstall-aicli:
	@dir=$$(go env GOBIN); [ -z "$$dir" ] && dir=$$(go env GOPATH)/bin; \
	  rm -f "$$dir/$(BIN_NAME)" "$$dir/$(BIN_NAME).exe" \
	    "$$dir/$(CONSOLE_BIN_NAME)" "$$dir/$(CONSOLE_BIN_NAME).exe" && \
	  echo "Removed $(BIN_NAME) from $$dir"

# 打包 runtime-server（含内嵌前端）到 dist/；版本号复用 VERSION 文件（v0.4.x）
package-server:
	pwsh scripts/package-runtime-server.ps1 -Version $(VERSION) -OutputDir dist

# Fast local feedback loop: skip long-running/live tests that honor -short.
test:
	cd $(BACKEND_DIR) && go test -short -p 1 ./...

# Full backend suite, including integration-tagged Windows E2E tests.
test-full:
	cd $(BACKEND_DIR) && go test -tags integration -p 1 -timeout 30m ./...

test-background:
	cd $(BACKEND_DIR) && go test -p 1 ./internal/background -count=1

lint:
	cd $(BACKEND_DIR) && go vet ./...

# 由后端事件契约注册表（backend/internal/events/contract.go）生成前端类型
# frontend/src/types/runtime/event-contract.ts。只允许改注册表后重新生成，勿手改生成物。
contract:
	cd $(BACKEND_DIR) && go run ./cmd/contractgen

# 校验生成物与注册表一致（CI 用；不一致时退出码 1）。注意 make test 也会跑到
# cmd/contractgen 的 TestGeneratedFileIsUpToDate，二者等价。
contract-check:
	cd $(BACKEND_DIR) && go run ./cmd/contractgen -check

tidy:
	cd $(BACKEND_DIR) && go mod tidy

clean:
	cd $(BACKEND_DIR) && go clean ./...
	rm -f $(BIN_NAME) $(BIN_NAME).exe $(CONSOLE_BIN_NAME) $(CONSOLE_BIN_NAME).exe $(REMOTE_TOOLS_BIN_NAME) $(REMOTE_TOOLS_BIN_NAME).exe

frontend-install:
	cd $(FRONTEND_DIR) && pnpm install

frontend-dev:
	cd $(FRONTEND_DIR) && pnpm dev

frontend-build:
	cd $(FRONTEND_DIR) && pnpm build

# ---- 架构不变量门禁 ----
# 规则与理由见 docs/plan/supervision-architecture-convergence-plan-20261206.md 第 5.1 节。
# 采用“棘轮”模型：既有债务记入 arch_baseline.json，任何让债务**增加**的改动立即失败，
# 因此 Phase 0 可以零风险合入，而后续每个 Phase 都能用同一门禁证明“这次真的变简单了”。

# 8 条断言（A1–A8），严格模式。CI 必过。
# 严格模式下“债务增加”即失败；本地裸跑 go test 为宽松模式（只告警），
# 以免被他人未提交的在途改动阻断。
arch-check:
	cd $(BACKEND_DIR) && go test ./internal/architecture -run TestArchitectureInvariants -count=1 -v \
		-args -arch-strict

# 输出完整债务清单到 docs/plan/supervision-debt-register.generated.md（勿手改）。
arch-report:
	cd $(BACKEND_DIR) && go test ./internal/architecture -run TestArchitectureInvariants -count=1 \
		-args -arch-report

# 重建债务基线。只在**确实删除了债务**的 PR 里执行，并人工 review 基线差异。
# 基线只允许单调下降；如果它变大，说明这次改动退化了架构。
# 建议在干净工作区执行（或对 HEAD 快照执行：ARCH_ROOT=<snapshot>/backend）。
arch-baseline:
	cd $(BACKEND_DIR) && go test ./internal/architecture -run TestArchitectureInvariants -count=1 \
		-args -arch-update

# 净删率门禁（收敛文档第 2.2 节）：deletions/insertions 必须 >= MIN_RATIO。
# 全项目终局要求 1.0；单 Phase 见文档表格。
# 用法: make debt-ratio            # 默认 BASE=origin/main, MIN_RATIO=0.6
#       make debt-ratio MIN_RATIO=1.0
#       make debt-ratio PATH=backend/internal/subagentbatch MIN_RATIO=1.0
BASE      ?= origin/main
MIN_RATIO ?= 0.6
PATH      ?= backend
debt-ratio:
	pwsh scripts/debt-ratio.ps1 -Base "$(BASE)" -MinRatio "$(MIN_RATIO)" -Path "$(PATH)"
