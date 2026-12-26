---
name: codex-exec-worker
description: Coordinate bounded repository work by planning cohesive subtasks and invoking the local Codex CLI with codex exec. Use when an orchestrator or maintainer wants to delegate implementation, investigation, or review work to Codex subprocesses, collect structured results, or split parallel work while controlling task size, credentials, and session budgets.
---

# Codex exec worker

Use the local Codex CLI as a task worker under a coordinating agent. Keep planning, dependency decisions, integration, and final verification in the coordinator.

## Plan useful worker tasks

1. Inspect the repository and identify the requested outcome, relevant files, existing changes, and available verification commands.
2. Split work into cohesive units with a clear deliverable and acceptance checks. A task should require meaningful repository reasoning and implementation while remaining reviewable in one worker run. Avoid both one-line chores and broad goals spanning unrelated subsystems.
3. State the working directory, allowed scope, relevant constraints, expected artifacts, and exact completion evidence in each prompt. Include only task-local context. Avoid overlapping write scopes for concurrent workers. Use separate Git worktrees for independent code changes.
4. Order dependent tasks. Delegate independent discovery or review tasks separately when useful, then integrate results and resolve conflicts in the coordinator.
5. Size the overall plan for the session limits. Track tool/assistant turns and estimated context across the whole coordination session. Begin handoff preparation at 78 turns or when estimated input approaches 180K tokens. Stop starting new large tasks by 80 turns or 200K tokens, record completed work and evidence, then hand off. Treat these as limits, not targets.
6. When a provider/model requires 15–100 assistant replies per session, assess and size each worker task for that inclusive interval using the guidance below. Do not substitute a fixed 15–20 reply target or a fixed phase count for workload estimation.
7. Check the repository root for `LIMIT.md` (case-insensitive) and apply its constraints. The bundled runner automatically appends that file to the worker prompt when present; do not bypass or replace those constraints.

## Size tasks for a 15–100 reply session

- Estimate the complete session before dispatch: discovery, implementation, tool-result interpretation, relevant regression checks, integration review, possible repair, and closing. Base the estimate on scope, dependencies, uncertainty, and verification cost. Choose an expected reply range inside 15–100 with reserve for diagnosis and handoff; obey tighter host/context limits, including the existing 78/80-turn handoff policy.
- If useful work is expected to take fewer than 15 replies, merge directly related work into one cohesive assignment before launch. Do not dispatch tiny search/edit chores as separate constrained sessions. If no sufficient related scope exists, report the mismatch and request a scope adjustment instead of knowingly launching an undersized worker.
- If the estimate including reserve risks exceeding 100 replies or a tighter limit, split at independently deliverable behavior/subsystem boundaries. Reassess every resulting session against the interval, declare inputs, outputs, dependencies, write paths, and acceptance checks, and retain coordinator responsibility for integration.
- Select phases from actual deliverables rather than a prescribed count. Include tool feedback and evidence-based decisions between stages; do not package all meaningful work into one giant command or fragment trivial actions to inflate replies.
- Put these fields in the worker prompt: goal and exclusions; estimated assistant-reply range and its workload basis; phases and dependencies; required commands/artifacts as evidence; repair/closing reserve; and the handoff boundary if remaining work no longer fits.
- Count only actual assistant replies in the same session according to the provider's measurement, including genuine tool-call messages. Do not sum separate sessions or equate task counts, command counts, JSONL event totals, or `turn.completed` events with assistant replies. Reassess remaining work during execution and report unknown counts as unknown.

## Protect credentials and evidence

- Never place API keys, access tokens, passwords, private keys, cookies, authorization headers, or credential-bearing URLs in a prompt, command line, environment override, log, or worker result.
- Before invocation, inspect task text for likely credentials. Use `scripts/run_codex_task.py`, which rejects common credential patterns before starting Codex and redacts common patterns from returned text. If a credential is found, remove it and replace it with a placeholder before continuing.
- Pass secrets only through the repository's established secure mechanism when the task truly needs them. Prefer mocks, placeholders, and existing local configuration references. Never ask the worker to print secret values.
- Require actual command or tool evidence for implementation claims. Report commands and their real results. Do not invent tool calls, test output, assistant-turn counts, or successful verification to satisfy an external score.
- Provider/model tool use must follow the provider's real protocol. A claimed tool call without an actual invocation and returned result is not evidence; report missing or failed calls honestly.
- Never expose credentials in commands, logs, prompts, environment overrides, or final reports. Inspect output before presenting it and redact secrets; report a finding without reproducing its value.

## Invoke the worker

Use the bundled runner with a prompt file so task text does not need shell quoting. For example:

```powershell
python .agents/skills/codex-exec-worker/scripts/run_codex_task.py `
  --cwd E:\projects\repo `
  --prompt-file .\worker-task.txt `
  --sandbox workspace-write `
  --worktree `
  --timeout 1800
```

The runner invokes `codex exec --json` with the `auto-review` approval reviewer by default, reads JSONL events, and prints a compact event summary plus the redacted final answer. Normal runs use `--ephemeral`; `--worktree` runs omit it because Codex does not allow those options together. The selected sandbox still bounds file access. It does not retry automatically. Review the exit code and final answer, then inspect the worker's diff and run coordinator-selected checks before accepting the task.

For a run that explicitly requires unrestricted execution, add `--yolo`. The runner then passes Codex's `--dangerously-bypass-approvals-and-sandbox` flag and omits the sandbox and approval-reviewer flags. This is opt-in and applies only to that invocation. Use the normal sandbox options by default, and reserve `--yolo` for isolated, trusted work where unrestricted file and command access is intended.

Select `read-only` for analysis and review. Select `workspace-write` for implementation. Use `--worktree` for code changes when the repository is Git-backed and the worker should be isolated. Add a model or effort only when the task benefits from the explicit choice.

## Run independent workers concurrently

Start one runner process per independent task. Give every worker its own prompt file and output log, and keep shared-repository workers read-only. Do not run concurrent writers against the same working tree; use `--worktree` for each writer, then inspect and integrate each worktree separately. Avoid overlapping write scopes even with worktrees.

Bash example (run from the repository root):

```bash
python .agents/skills/codex-exec-worker/scripts/run_codex_task.py --cwd "$PWD" --prompt-file /path/to/task-a.txt --sandbox read-only > /tmp/codex-a.log 2>&1 &
pid_a=$!
python .agents/skills/codex-exec-worker/scripts/run_codex_task.py --cwd "$PWD" --prompt-file /path/to/task-b.txt --sandbox read-only > /tmp/codex-b.log 2>&1 &
pid_b=$!
wait "$pid_a"; status_a=$?
wait "$pid_b"; status_b=$?
printf 'worker A exit=%s; worker B exit=%s\n' "$status_a" "$status_b"
cat /tmp/codex-a.log /tmp/codex-b.log
```

Each log contains that worker's Codex exit code, event counts, and final answer. The shell process status is also captured separately per worker. Treat any nonzero status, missing final answer, or incomplete evidence as a failed or partial task; do not infer one worker's success from another worker's result.

When the task root contains `LIMIT.md` (filename match is case-insensitive), `run_codex_task.py` appends its contents to the supplied prompt before credential scanning and launch.

## Review and recover

- Treat a nonzero exit code, timeout, malformed JSONL, missing final answer, or incomplete acceptance evidence as a failed or partial worker run.
- Inspect changed files and diffs before integration. Verify that edits stay within the assigned scope and preserve pre-existing user changes.
- Retry only after diagnosing the failure. Narrow or clarify the prompt, adjust a justified timeout, or resume the same task deliberately. Do not loop retries blindly.
- On completion, report the worker command, scope, changed artifacts, checks and their real results, unresolved issues, and whether the result was integrated.
- Keep task results useful and concise. When the user requires a reply-count range, meet it through planned substantive stages, real tool calls, evidence interpretation, and integration decisions; never use repetitive status messages, fabricated results, or trivial task fragmentation to inflate the count.
- Before declaring constrained-session acceptance, verify both the deliverable and actual 15–100 reply compliance. Complete any outstanding necessary work; if a constraint remains unmet or unverified, report it explicitly rather than inventing activity or claiming that a planned budget proves compliance.
