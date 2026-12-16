# 2026-12-15 记忆抽取故障修复与跨会话复验

在 `e79d298f` 加本地工作区改动上构建了 CLI 和 Runtime Server。新 CLI 通过真实模型双会话验证，25 项检查全部通过。本次只读核查真实库，恢复操作只在临时副本和合成数据上执行。没有替换或重启运行中的实例。

## 真实工作区的使用情况

2026-12-15 上午以 SQLite `mode=ro` 和 `query_only=ON` 读取聚合计数。运行中的进程仍会更新数据，以下为核查时的快照。

| 指标 | 结果 |
|---|---|
| 活跃记忆 | 1,576 条，其中会话抽取 1,535 条，窗口摘要 41 条 |
| 实际注入 | 留存的注入记录覆盖 96 个会话 |
| 使用反馈 | `cited` 33 条，`injected_only` 4,839 条 |
| `phase1_extract/v2` | 成功 189 条，失败 294 条，待处理 6 条 |
| 全部任务 | 失败 306 条，待处理 49 条。另有 11 条旧版抽取失败和 1 条窗口汇总失败，已计入 306 条 |

294 条 v2 抽取失败中有 130 条 HTTP 404。仅凭一次普通对话成功无法判断后台抽取是否正常。曾测得同一模型通过 `mdkj` 完成聊天，抽取请求仍返回 400。此次成功使用 `mdkj_openai`。400 的具体上游字段未确定。

## 配置如何生效

本地 CLI 从项目根目录读取分层配置。通过 `loadCachedRuntimeConfig(resolveGlobalRuntimeConfigPath(nil))` 实测，项目 `.aicli/runtime.yaml` 覆盖了下列三个值，用户层的 `mode=on`、`generation.enabled=true`、`trigger=session_end` 和 `injection.mode=hybrid` 均保留。该文件被 Git 忽略，下列值仅记录本机已验证的路线。

```yaml
memory:
  generation:
    provider: mdkj_openai
    model: gpt-6.1-sol
    reasoningEffort: low
```

Runtime Server 通过 `loadRuntimeServerManager` 读取用户层或显式的 `skills_runtime.config_file`。`EnableMemoryRuntimeForWorkspace` 按工作区复用实例，构建时使用服务进程的配置。服务启动目录里的 `.aicli/runtime.yaml` 不会覆盖所有工作区。要在服务端使用这条路线，需在服务使用的完整配置中设置对应字段，并在部署后验证新实例。此次保留用户级配置和运行实例，未验证常驻进程已切换。

另一次隔离验证仅将上述三个字段写入临时工作区，沿用用户层开关。前台聊天指定 `mdkj`，新 CLI 的 `/memory status` 显示 `trigger=session_end`、`extraction_provider=mdkj_openai` 和 `extraction_model=gpt-6.1-sol`。退出后检查临时库，v2 抽取、窗口汇总和项目汇总各成功一次，产生 4 条活跃记忆。脱敏结果保存在 `output/memory-conpty/session-end-20261215-114151.json`。

## 失败处理与恢复

- 抽取阶段明确返回 HTTP 401、403、404 时，当前任务按实际尝试次数标为失败，本批停止领取其余抽取任务。后续轮次仍能尝试其他任务。429 和 5xx 保留退避重试。维护阶段会报告单项失败数量。
- HTTP 404 的历史 `stage=extraction error_class=request http_status=404` 和新诊断归入 `provider_route`。普通批量重试跳过此类任务。401、403 沿用 `auth` 分类。
- CLI 可用 `/memory status` 核对运行时的抽取路线。以下命令只预览一个符合条件的任务。

```text
/memory jobs backlog 1 --retry --class provider_route --dry-run
```

对应管理接口为 `POST /api/runtime/memory/jobs/backlog-recover`，预览请求体为 `{"mode":"retry","class":"provider_route","limit":1}`。确认目标工作区、备份和模型路线后，CLI 的 `--apply --yes` 或管理接口的 `apply=true` 与 `confirm=true` 会把匹配的失败任务重新入队。后续 worker 可能向模型发送历史会话内容并产生费用。

临时副本中扫描 357 个积压任务，符合条件的有 130 个。预览未写入，限量应用 1 个后剩 129 个。该任务恢复为 `pending`，保留原任务 ID、3 次尝试和 digest 关联。另一个合成用例验证同一任务经重试完成抽取。真实库重排 0 个，副本未向模型发送历史对话。

## 记忆质量

- 开启新鲜度检查时，`revalidate_after` 到期即生效。清理任务运行前，单条记忆、项目摘要和核心记忆都会检查来源。`warn` 仅允许低风险类型的单条记忆带提示进入上下文。无截止日期的记录保持原有语义。关闭新鲜度检查仍遵守 `valid_until` 和已存储的失效状态。
- 召回查询和会话压缩事实过滤运行时提醒、子任务通知和临时提示。混合消息保留用户文本。已存储的截断子任务通知也会从会话事实展示中排除。
- 有效期无法保证内容仍符合当前代码。手动或会话结束时的强制汇总可以绕过定时批次，旧记忆中相反的说法仍需通过纠正流程更新。本次没有批量修改历史记忆。

## 验证范围

以下命令从 `backend/` 执行。7 个核心包全量测试和 6 个相关包定向测试通过。构建通过后使用真实 provider 测试合成会话。

```bash
export GOMAXPROCS=1 GOMEMLIMIT=850MiB GOGC=50
AICLI_MEMORY_LIVE=0 go test -p 1 ./internal/memorystore ./internal/memoryruntime ./internal/memoryassembly ./internal/memorypolicy ./internal/contextmgr ./internal/memoryeval ./internal/runtimehost -count=1 -timeout=5m
AICLI_MEMORY_LIVE=0 go test -p 1 ./internal/config ./internal/agent ./internal/toolkit/tools ./internal/api/runtimeapi ./cmd/runtime-server ./cmd/aicli/commands -run 'Test.*Memory|TestLoadRuntimeServerManager|TestLoadCachedRuntimeConfig' -count=1 -timeout=5m
go build -p 1 -o .tmp/aicli-memory-check-20261215.exe ./cmd/aicli
go build -p 1 -o .tmp/runtime-server-memory-check-20261215.exe ./cmd/runtime-server
python -u scripts/memory-conpty-e2e.py --exe "$(pwd -W)/.tmp/aicli-memory-check-20261215.exe" --provider mdkj_openai --model gpt-6.1-sol --reasoning low --timeout 100
```

本地证据位于 `output/memory-conpty/20261215-113232/run-manifest.json`，CLI SHA-256 为 `c358744dd311c8fab483f9fde57e843cbb49794183a4f7f0a6e21ed90a943826`。测试脚本使用临时项目和 `trigger=both`，单独验证了真实请求。首轮 capture、digest、v2 抽取、窗口汇总和项目汇总成功，产生 4 条活跃记忆。第二个会话召回首轮内容，请求中包含注入的记忆，引用与召回记录使用相同的回合 ID。取样时第二轮自身的抽取还在等待，脚本随后清理了临时工作区、会话及请求日志。此次没有执行全仓测试或在线服务升级。
