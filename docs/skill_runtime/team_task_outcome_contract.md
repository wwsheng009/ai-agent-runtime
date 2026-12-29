# Team Task Outcome Contract

## Scope

A running Team worker reports the terminal outcome of its current task with the broker tool `team_task_report`. It is the single Team outcome tool and accepts `done`, `failed`, `blocked`, and `handoff`.

The tool is available only in an active Team Run context. A normal child session does not inherit a Team assignment or the outcome requirement.

## Status fields

All structured outcomes require `summary`. `failed`, `blocked`, and `handoff` require `blocker`; `handoff` also requires `handoff_to`.

| Field | Rule |
| --- | --- |
| `task_status` | Required: `done`, `failed`, `blocked`, or `handoff` |
| `summary` | Required for every status |
| `blocker` | Required for `failed`, `blocked`, and `handoff` |
| `handoff_to` | Required only for `handoff` |
| `result_ref` | Optional result/artifact reference |
| `review_verdict` | Review-gate task only: `approved`, `changes_requested`, or `blocked` |
| `review_findings` | Required and actionable for `changes_requested` |
| `review_evidence` | Optional evidence references |

The runtime resolves the worker's current task by its trusted task context. Normal reports should omit `task_id`; a Plan task ID is not a runtime task ID. A fencing token may be supplied when available; stale attempts are rejected.

Example:

```json
{
  "task_status": "handoff",
  "summary": "Implementation is ready for review",
  "blocker": "Needs an independent security review",
  "handoff_to": "mate_2"
}
```

## Runtime surface

- Canonical broker tool: `team_task_report`.
- `report_task_outcome`, `team_task_block`, and `block_current_task` were removed as broker names. Use `team_task_report` with `task_status=blocked` or `handoff`.
- There is no `/team-runs/{run_id}/tasks/{task_id}/outcome` product route. Product Run task HTTP reads are under `/team-runs/{id}/tasks`; task outcome is reported from the active worker context through the broker. Low-level AgentControl task endpoints are a separate control-plane surface, not the worker outcome contract.

## Worker completion requirement

`complete_task` is injected at the Team worker assignment boundary together with the Run, worker, and task identity. The agent loop requires a successful `team_task_report` observation before considering the worker turn satisfied; it gives a bounded recovery reminder if the model ends a turn without one.

Ordinary `subagent_spawn` children use `completion_requirement=none`. They cannot opt into `complete_task` or inherit a parent's Team task identity. `subagent_spawn_batch` task items may define their own completion requirement, but this does not create a Team identity.

The worker runner can also parse a structured JSON or `TASK_*` status block from the session's final output. This is an execution-result parser, not a second broker tool or a second task write API. A successful broker outcome remains the canonical direct-report path.

## Invariants

- One worker task outcome tool handles all four terminal statuses.
- Task status, mailbox notification, claim release, review-gate transition, and Run reconciliation use the shared outcome-apply path.
- A `blocked` task is not by itself proof that a handoff was accepted; `handoff` records the requested recipient but does not prove that recipient completed the work.
- A product Team Run's Plan is frozen at start: a blocked outcome cannot append tasks to that Run. The outcome remains recorded and returns a replan explanation; pause the Run and use the Run-level replan action to create a new attempt before editing and starting another Plan. Internal runtime Runs without a product Plan may still use their task-graph replan path.
- A terminal Run and a ready final summary are separate states.
