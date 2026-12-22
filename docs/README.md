# Runtime Docs

This directory hosts the runtime-side documentation migrated from `ai-gateway`.

Current source sync note (2026-05-09):

- Treat `backend/internal/api/skills/handler.go` as the HTTP route source of truth.
- The current standalone runtime exposes `POST /api/agent/chat` plus `/api/runtime/*`.
- Skill management, search, usage, governance, sessions, teams, agent-control, logs, background jobs, generated images, and runtime config are under `/api/runtime/...`.
- Historical references to `/api/skills/*`, `/api/skills/runtime/*`, or `/api/skills/teams/*` are gateway-era or older runtime notes unless a document explicitly marks them as current compatibility behavior.
- System skills now live under `.agents/skills`, not `docs/skill_runtime/skills`.

Migration notes:

- `skill_runtime/` and `multi-agents/` are now maintained in `ai-agent-runtime`.
- `ai-gateway` keeps only stub pointers for these doc trees.
- Many historical design and analysis documents still mention old paths such as `internal/runtime/*` or `internal/api/skills/*`.
- In this repository, read those old paths as the corresponding locations under `backend/internal/*` unless a document explicitly says it is describing a historical state.
- For current `aicli` behavior, start with `docs/aicli/quickstart.md`, then `docs/aicli/install.md` / `docs/aicli/faq.md`; these cover first-use setup, starter config bootstrap, `aicli login`, chat preferences, session/resume, slash commands, shell/background, MCP, and troubleshooting.
- For headless `aicli exec`, portable agents, runtime profiles, and image generation, see `docs/aicli/exec.md`, `docs/aicli/agents.md`, `docs/aicli/profiles.md`, and `docs/aicli/tool_image_generate.md`.
- For local SQLite data management, age-based session pruning, orphan cleanup, and offline `VACUUM`, see `docs/aicli/storage-maintenance.md`.
- For current background jobs HTTP operations, see `docs/skill_runtime/runtime_operations_api.md`.

Main sections:

- `aicli/` - CLI behavior, default `aicli` -> `chat` startup, headless exec, native session export/import, cross-agent session transfer implementation (DSH / WorkBuddy), portable agents, runtime profiles, image generation, plan mode (review loop + plan artifact archive), tool output rendering, metadata propagation, and provider integration notes
- `profile/` - profile 体系专题：架构与运行时、设计与决策、使用手册（CLI / TUI / Web）、配置参考（含项目绑定 FR-14 第一阶段与 D29 信任分级门控）
- `aicli-mesh/` - 多进程网格运维专题（aicli-mesh）：快速上手、拉起与可执行文件解析、生命周期与租约、排障手册
- `user-guide/` - 操作手册：安装部署、配置、启动、日常操作、构建、故障排查与升级
- `e2e/` - 端到端场景指南（独立进程启动 aicli + `/debug/endpoints` 端点发现 + 屏幕回读 / `invoke` 的验收场景，见 `e2e/debug-guide.md`）
- `codex/` - Codex provider behavior, native tool exposure, and image generation diagnostics
- `mcp/` - MCP 服务器集成手册（quickstart：一分钟接入 / 命令参考 / recipes / 症状式排错；chrome-devtools：连接已打开浏览器、配置模板、使用与排查）
- `skill_runtime/` - runtime APIs, governance, contracts, search, persistence, and design notes
- `multi-agents/` - multi-agent design, profile, team, and rollout plans
- `plan/` - [子 Agent 跨工作区权限与技能可见性修复计划](plan/subagent-workspace-policy-repair-20261213.md)（复现、实施顺序、验收与回退）、[Agent 邮箱协作实施方案](plan/agent-mailbox-coordination-implementation-20261213.md)（主流程非阻塞、邮箱消息、分阶段迁移）与 [Mailbox 子会话关闭缺口梳理](plan/mailbox-subagent-close-gap-20261220.md)（`subagent_close` 关闭运行中子会话导致的 required-task/mailbox 状态一致性缺口）
- `bots/` - IM 通道接入专题（飞书/QQ/微信/Telegram）：需求分析、连接器核心方案、三宿主接入与前端 schema 配置、从 codex-server 的移植路线（入口见 `bots/README.md`）
- `gateway-app/` - 网关全网页 App 专题：Tauri 2 WebView 容器、原生通知桥、ntfy 路由修复、跨端实施与运维（入口见 `gateway-app/README.md`）
- `architecture/` - 沙箱与运行时架构专题：命令执行通道（envd）、FUSE 本地目录挂载（功能口径见 `architecture/fuse-local-mount.md`，实测证据见 `architecture/sandbox-local-folder-mount-mechanism.md`，基于 runtime-server 基座的动态目标挂载设计见 `architecture/fuse-dynamic-mount-design.md`）、envd 能力与自建（客户端 offset 扩展方案见 `architecture/envd-client-offset-extension.md`）；Team 当前架构、实施状态及与普通 subagent 的边界见 `architecture/team-architecture.md`；父 agent 与子 agent 的邮箱协作、步骤就绪与 turn 收尾分离见 `architecture/agent-mailbox-coordination-v2.md`
- `design/` - design baseline documents (checkpoint / restore-point design, planned architecture notes)
- `working/` - point-in-time debugging notes and implementation snapshots
- `performance/` - 性能专题：实测驱动的诊断与优化记录（现象口径、根因代码路径、改动前后同一口径的数字、以及被否决方案的留档），入口见 `performance/README.md`
- `agent-memory/` - Agent Memory v2 专题：Codex 记忆机制分析、当前运行时差距、目标架构、数据模型/API、实施与验收方案
- `dsh-superagent-prototype/` - dsh-superagent 原型借鉴与利用分析：授权分诊、工单生命周期、durable 副作用/出站回执、Source 连接器契约，及面向 AAR 既有设施的落点矩阵与落地顺序（分析入口 `dsh-superagent-prototype/README.md`；实施方案 `dsh-superagent-prototype/implementation-plan.md`）
- Provider configuration and model capability references live under `backend/docs/config/`

Recommended starting points:

- `development-guidelines.md`
- `design/checkpoint-design.md`
- `aicli/quickstart.md`
- `aicli/README.md`
- `aicli/install.md`
- `aicli/faq.md`
- `aicli/exec.md`
- `aicli/plan-mode.md`
- `aicli/session-export-import.md`
- `aicli/storage-maintenance.md`
- `aicli/agents.md`
- `aicli/profiles.md`
- `profile/README.md`
- `user-guide/README.md`
- `aicli/tool_image_generate.md`
- `skill_runtime/README.md`
- `multi-agents/README.md`
- `architecture/team-architecture.md`
- `agent-memory/README.md`
- `working/README.md`
