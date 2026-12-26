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

## Protect credentials and evidence

- Never place API keys, access tokens, passwords, private keys, cookies, authorization headers, or credential-bearing URLs in a prompt, command line, environment override, log, or worker result.
- Before invocation, inspect task text for likely credentials. Use `scripts/run_codex_task.py`, which rejects common credential patterns before starting Codex and redacts common patterns from returned text. If a credential is found, remove it and replace it with a placeholder before continuing.
- Pass secrets only through the repository's established secure mechanism when the task truly needs them. Prefer mocks, placeholders, and existing local configuration references. Never ask the worker to print secret values.
- Require actual command or tool evidence for implementation claims. Report commands and their real results. Do not invent tool calls, test output, assistant-turn counts, or successful verification to satisfy an external score.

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

## Review and recover

- Treat a nonzero exit code, timeout, malformed JSONL, missing final answer, or incomplete acceptance evidence as a failed or partial worker run.
- Inspect changed files and diffs before integration. Verify that edits stay within the assigned scope and preserve pre-existing user changes.
- Retry only after diagnosing the failure. Narrow or clarify the prompt, adjust a justified timeout, or resume the same task deliberately. Do not loop retries blindly.
- On completion, report the worker command, scope, changed artifacts, checks and their real results, unresolved issues, and whether the result was integrated.
- Keep task results useful but concise. Never pad a conversation to meet a requested reply-count range. Continue work only while a meaningful implementation, integration, or verification step remains.
