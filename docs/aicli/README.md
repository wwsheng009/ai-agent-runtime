# aicli Docs

This directory contains `aicli`-specific runtime documentation.

Recommended entry points:

- [quickstart.md](./quickstart.md)
  - Shortest path and first-install checklist with success signals: install → `aicli init --global` → `aicli login` → `aicli` chat, plus doctor checks and the first few commands after setup.
- [install.md](./install.md)
  - Full install/config guide: configuration loading order, starter bootstrap, `aicli init`, `aicli login`, default `aicli` / `aicli chat` startup, session/resume flags, MCP / skill / plugin / agent CLI overview, shell/background notes, current chat slash commands, subagent difficulty routing dry-run/debug notes, and uninstall.
- [faq.md](./faq.md)
  - Common troubleshooting: empty providers, login models validation, `/model` switch failures, HTTP 401, Windows PATH, config overrides, logs, and doctor usage.
- [隐私/脱敏](../config/outbound-privacy.md)
  - 在两个前端设置出站替换规则、按模型启用脱敏，以及 YAML 示例和处理范围。
- [../user-guide/shell-auto-detection.md](../user-guide/shell-auto-detection.md)
  - Shell auto-detection defaults, `doctor shell` diagnostics, config-layer overrides (`path` / `prefer` / `autoDetect` / `strictProbe`), WSL opt-in, Web/TUI/API entry points, and `SHELL_UNAVAILABLE` troubleshooting.
- [storage-maintenance.md](./storage-maintenance.md)
  - 本地 SQLite 数据管理手册：数据库分布、在线保留默认值、`storage prune-runtime` / `storage prune-sessions` / `storage compact` 的分工，按龄会话与 orphan 选择、活跃/lease/job/agent/schedule/team 保护规则、跨库删除范围、dry-run/apply 运行手册、退出码与常见问题。
- [storage-databases.md](./storage-databases.md)
  - 本地九个 SQLite 库的功能与作用总览：每个库的核心表、写入/读取模块、权威数据与派生/镜像/缓存边界、跨库身份键与关系图、生命周期与恢复优先级，以及新增存储时的设计约定。
- [permissions.md](./permissions.md)
  - aicli 权限手册：一分钟快速版（五种模式 + 最常用 5 条规则）→ 规则语法参考（命令/路径/域名/参数/工具名 specifier 与锚点）→ 决策阶梯（11 级流水线、规则管不到的根/主目录断路器、敏感写、外部目录门）→ 常用 recipes（只读 git、推送前确认、lockfile、`.git/`、CI `dont_ask`、`--add-dir`、三层分层写法）→ 审批与记忆（remember 作用域/grants/拒绝反馈/按需解释）→ 已知限制；项目文件 schema 与合并语义互链 `docs/product/project-permissions.md`。
- [exec.md](./exec.md)
  - Headless `aicli exec` usage, JSON/JSONL output contracts, session resume, code review, schema validation, config overrides, exit codes, and CI examples.
- [interactive-mode.md](./interactive-mode.md)
  - 交互模式使用指南：启动入口、快捷键、输入区编辑、审批/问答卡片与日常操作。
- [plan-mode.md](./plan-mode.md)
  - Plan 模式手册：只读规划、计划审阅与切回执行模式的工作流。
- [session-export-import.md](./session-export-import.md)
  - Session export/import manual: `aicli export` formats (`--full` JSON vs `--body` / `--tools` / `--trace` Markdown), the full-JSON envelope (`version` / `stats` / `session`), and `aicli import` semantics — original ID and user by default, never-overwrite on ID conflict (`--new-id` keeps both), unaddressable-ID rejection, write normalization (createdAt kept, updatedAt refreshed, expiresAt dropped, duplicate message identities reminted), read-back verification, exit codes, JSON summary contract, and troubleshooting.
- [cross-agent-session-transfer.md](./cross-agent-session-transfer.md)
  - Cross-agent session history transfer implementation guide: `aicli transfer` full-screen action menu, working `aicli transfer detect/inspect/list/import/export`, interactive full-screen detect browser with `--no-interactive` fallback, complete interactive export wizard (`transfer export --interactive`), ZIP candidate inspection and interactive selection, registry-based DSH/WorkBuddy adapter dispatch, WorkBuddy/WorkBuddy AI SQLite + JSONL layout, `resend-fork-notice` surface/transcript branch handling, safe bundle-first export, non-standard `--root`/`--db`/`--projects-dir` handling, privacy boundaries, and remaining `--apply`/other-agent work.
- [workbuddy-session-transfer.md](./workbuddy-session-transfer.md)
  - WorkBuddy / WorkBuddy AI implementation guide: `.workbuddy` and `.workbuddy-ai` roots, SQLite `sessions` index + `projects/<slug>/<id>.jsonl`, event mapping, `resend-fork-notice` active branch, `<user_query>` context cleaning, tool pairing, non-standard DB/projects layout, and bundle-first export with no direct `workbuddy.db` writes.
- [deepseek-harness-session-transfer.md](./deepseek-harness-session-transfer.md)
  - DeepSeek Harness compatibility and implementation notes: versioned v4 JSONL/event-log model, zstd multi-frame storage, surface fold and compaction replacement semantics, official `/export` ZIP import path, v0–v3 migration boundary, native v4 bundle export, workspace/projection-cache notes, and remaining `--apply` gates.
- [agents.md](./agents.md)
  - Portable AgentDefinition, `aicli chat --agent` (with or without profile), `subagent_spawn.agent_type` defaults, `aicli agent stdio` ACP host, agents three-layer meanings, and difference from skill `openai.yaml`.
- [profiles.md](./profiles.md)
  - Runtime profile guide (`profile.yaml` + `agents/`): schema fields and narrow-only semantics, the `agent.yaml` tools-shape constraint (profile parser vs portable agentdef — keep tool policy in `profile.yaml` `agents.<id>.tools` or `agents/<id>/tools/policy.yaml`), new chat selection precedence (`--profile` > last workspace choice > `profiles.default_profile`), `aicli profile list/show/validate/create` usage and exit codes, validation error/warning split, and the single-point token estimation.
- [../profile/README.md](../profile/README.md)
  - Profile 文档集（架构与运行时 / 设计与决策 / 使用手册 / 配置参考），含会话内切换语义（TUI `/profile use <ref>` vs Web composer `/profile <ref>`）、项目绑定（`<workspace>/.aicli/profile` 只读发现 + 显式应用）、D29 信任分级门控与 REST 端点表；本目录 `profiles.md` 保留为最短上手路径。
- [tool_image_generate.md](./tool_image_generate.md)
  - `openai_image_generate` / `aicli image` / chat `/image` paths: OpenAI-compatible images API vs Codex native image generation, auto path selection, and output directories.
- [debug-chat-status.md](./debug-chat-status.md)
  - Loopback HTTP endpoint `GET /debug/chat/status` (`--pprof` / `--debug`): live JSON/text snapshot of the chat render pipeline (render encoder, scene, render output, app-state history gates, active cell ranges, executor recovery loop, projection validity) and a five-signal diagnostic method for "renderer only updates the active band and never commits".
- [web-testing.md](./web-testing.md)
  - Frontend testing guide for the micro web client (`/web/`): real-backend vs stub-API test setups, manual regression checklist (tabs, cfg-bar, config page, provider editor), and combo popup test cases for the protocol dropdown.
- [web-remote-api.md](./web-remote-api.md)
  - Remote invocation API for a running chat TUI (`/web/api/*`): synchronous `POST /web/api/invoke` (prompt or `wait_only` → wait for turn end → final state + usage + TUI render; SSE streaming via `Accept: text/event-stream`), idempotent retries via `client_request_id`, `GET /web/api/turn` post-hoc turn lookup, async `POST /web/api/input`, `GET /web/api/screen?view=tui`, SSE events, approval/question continuation, discovery via the `/debug/endpoints` web group, `GET /web/api/token` (write-token discovery, also shown on the About tab and by `/debug display`), and Host/Origin + `X-AICLI-Token` write auth.
- [mesh-cli.md](./mesh-cli.md)
  - Multi-process mesh operations CLI (`aicli-mesh`, also reachable as the `aicli mesh` alias — same implementation, same flags, same exit codes): `ls` / `show` / `url` / `call` / `send` / `screen` / `open` / `new` (create a brand-new session; the child generates the session ID) / `stop` / `watch` / `gc` / `doctor` / `version`, target resolution (node/session ID, ID prefix, `pid:<PID>` — ambiguity lists candidates instead of guessing), the stable `--json` schemas, exit codes 0–6, dry-run-first `gc` (live pids are never deleted), the `doctor` check set, the `AICLI_MESH_DIR` / `AICLI_HOME` layout, and the token policy (hint only; `url --with-token` is the single reveal path).
  - 按主题组织的专题手册（快速上手 / 拉起与二进制解析 / 生命周期 / 排障）见 [../aicli-mesh/README.md](../aicli-mesh/README.md)。
- [../plan/aicli-micro-web-client-plan.md](../plan/aicli-micro-web-client-plan.md)
  - Micro web client plan: loopback `/web/` endpoint family (HTML page + `GET /web/api/screen` + `GET /web/api/events` SSE turn events + `POST /web/api/input` prompt injection) — implemented; remote-call usage in [web-remote-api.md](./web-remote-api.md).
- [../review/aicli-micro-web-client-plan-review.md](../review/aicli-micro-web-client-plan-review.md)
  - Review of the micro web client plan: code-reference verification, risk assessment, and Phase 1 implementation checklist.
- [windows7.md](./windows7.md)
  - Windows 7 end-user installation, shared user config and session database, Win7 runtime settings, console/IME modes, and troubleshooting.
- [windows7-build.md](./windows7-build.md)
  - Developer build and verification recipe for the Go 1.21.4 `win7compat` binaries and release bundle.
- [windows7-compat-internals.md](./windows7-compat-internals.md)
  - Windows 7 兼容层实现细节与构建约束参考。
- [envd-selfhost-deploy.md](./envd-selfhost-deploy.md)
  - `envd` 自托管部署与配置指南。

Related runtime docs:

- [tui-render-architecture.md](./tui-render-architecture.md)
  - TUI 渲染链路与历史兼容层评估。目标架构和写入边界见[渲染器规范](../architecture/aicli-tui-renderer-architecture-design.md)。
- [../skill_runtime/aicli_skills_usage.md](../skill_runtime/aicli_skills_usage.md)
  - How `aicli` / `aicli chat` exposes and routes skills (default-enabled, top-k, exec disable-tools false negatives).
- [../plan/grok-harness-productization-implementation-plan.md](../plan/grok-harness-productization-implementation-plan.md)
  - Harness productization plan / Iteration A checklist.
- [../codex/image-generation-capability-flow.md](../codex/image-generation-capability-flow.md)
  - Codex provider image-generation capability and diagnostic notes.
