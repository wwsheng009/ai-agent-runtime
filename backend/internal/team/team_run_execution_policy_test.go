package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
)

func (f gateRunFixture) submit(t *testing.T, task Task) string {
	t.Helper()
	ctx := context.Background()
	team, err := f.store.GetTeam(ctx, f.teamID)
	require.NoError(t, err)
	require.NotNil(t, task.Assignee)
	mate, err := f.store.GetTeammate(ctx, *task.Assignee)
	require.NoError(t, err)
	client := &capturingSessionClient{}
	runner := TeammateRunner{Sessions: client, Context: NewContextBuilder(f.store)}
	_, err = runner.StartTask(ctx, *team, *mate, task)
	require.NoError(t, err)
	require.Equal(t, mate.SessionID, client.sessionID)
	require.Equal(t, task.ID, client.lastRunMeta.Team.CurrentTaskID)
	return client.prompt
}

func TestTeamRunImplicitLeadExecution(t *testing.T) {
	f := newConfiguredGateRunFixture(t, validTeamWorkflowConfig(), json.RawMessage(`{
		"lead_session_id":"session-lead", "members":[{"id":"backend","session_id":"session-backend"}]
	}`))
	preview, err := PreviewTeamRunPrompt(*f.run, "lead", "discovery.scope")
	require.NoError(t, err)
	require.Empty(t, preview.Composition.Manifest.UnavailableSections)
	require.Contains(t, f.submit(t, f.scope), preview.Composition.EffectivePrompt)
	f.requestChanges(t)
	require.Equal(t, TeamRunGateStatusFixRequired, f.listGates(t)[0].Status)
}

func (f gateRunFixture) requestChanges(t *testing.T) {
	t.Helper()
	f.complete(t, f.scope)
	f.markReady(t)
	f.complete(t, f.build)
	f.markReady(t)
	f.completeReview(t, f.review.ID, TaskOutcomeContract{
		ReviewVerdict: "changes_requested", ReviewFindings: []TaskReviewFinding{{Summary: "Cover empty inputs"}},
	})
	f.markReady(t)
}

func TestTeamRunGateReworkExecution(t *testing.T) {
	ctx := context.Background()
	f := newGateRunFixture(t)
	f.requestChanges(t)
	fix := f.findTaskByType(t, "gate_fix")
	require.Equal(t, TaskStatusReady, fix.Status)
	require.Contains(t, f.submit(t, fix), "Cover empty inputs")
	team, err := f.store.GetTeam(ctx, f.teamID)
	require.NoError(t, err)
	mate, err := f.store.GetTeammate(ctx, *fix.Assignee)
	require.NoError(t, err)
	for _, change := range []func(*Task){
		func(task *Task) { task.ID = "unknown-task" },
		func(task *Task) {
			task.ID = deterministicTeamRunProjectionID("task_", f.run.ID, "implementation.fix-2", 5)
		},
		func(task *Task) { task.TaskSubject = "unknown-gate" },
		func(task *Task) { task.Assignee = f.review.Assignee },
		func(task *Task) { task.WritePaths = []string{"other"} },
		func(task *Task) { task.Goal = "unexpected goal" },
	} {
		altered := fix
		change(&altered)
		_, _, err := NewContextBuilder(f.store).composeTeamRunExecutionPrompt(ctx, *team, *mate, altered)
		require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
	}
	f.complete(t, fix)
	f.markReady(t)
	review, err := f.store.GetTask(ctx, f.listGates(t)[0].ReviewTaskID)
	require.NoError(t, err)
	require.Equal(t, TaskStatusReady, review.Status)
	require.Contains(t, f.submit(t, *review), "Review the bounded fix")
	f.completeReview(t, review.ID, TaskOutcomeContract{ReviewVerdict: "approved"})
	require.Equal(t, TeamRunGateStatusApproved, f.listGates(t)[0].Status)
}

func TestTeamRunPreflightFrozenRoute(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	config := strings.Replace(string(teamRunPlanRuntimeConfig()), `"strategy":"guided"`, `"routing_override":{"provider":"chosen","model":"specific","reasoning_effort":"high"}`, 1)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal: "Ship the feature", Config: json.RawMessage(config), IdempotencyKey: "preview-route",
	})
	require.NoError(t, err)
	enabled := true
	resolver := modelrouting.Resolver{Config: &agentconfig.AICLISubagentRoutingConfig{
		Enabled: &enabled, CompatibilityMode: modelrouting.CompatibilityStrict,
		AllowExplicitProviderOverride: true, AllowExplicitModelOverride: true, AllowExplicitReasoningOverride: true,
	}}
	store.SetTeamRunRouteResolver(preflightRouteResolverFunc(func(_ context.Context, req TaskRouteRequest) (*TaskRouteResolution, error) {
		require.Equal(t, run.SnapshotChecksum, req.Team.ExecutionPromptChecksum)
		require.Equal(t, run.Snapshot, req.Team.ExecutionPromptSnapshot)
		return ResolveTaskModelRoute(req, modelrouting.ParentDefaults{Provider: "base", Model: "base-model"}, resolver)
	}))
	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID})
	require.NoError(t, err)
	require.True(t, report.Ready, "%+v", report.Findings)
	require.Len(t, report.RoutePreviews, 3)
	for _, preview := range report.RoutePreviews {
		require.Equal(t, PreflightRouteCapabilityResolved, preview.Capability)
		require.Equal(t, "chosen", preview.Route.Provider)
		require.Equal(t, "specific", preview.Route.Model)
		require.Equal(t, "high", preview.Route.ReasoningEffort)
	}
	request := TaskRouteRequest{Team: Team{ExecutionPromptSnapshot: run.Snapshot, ExecutionPromptChecksum: "invalid"}}
	blocked, err := ResolveTaskModelRoute(request, modelrouting.ParentDefaults{}, resolver)
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
	require.True(t, blocked.Strict)
	require.Nil(t, blocked.Route)
}

func TestTeamRunPreflightProjectsBlueprintWithoutProvisioning(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	for _, lead := range []string{"chat-session", ""} {
		run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
			OwnerID: "owner-a", WorkspaceID: "workspace-a",
			TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
			Goal: "Ship the feature", SourceSessionID: lead, IdempotencyKey: "slots-" + lead,
		})
		require.NoError(t, err)
		req := TeamRunPreflightRequest{OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID}
		store.SetTeamRunSessionProvisioner(nil)
		report, err := store.PreflightTeamRun(ctx, req)
		require.NoError(t, err)
		require.False(t, report.Ready, "no provisioner: missing sessions must block")
		provisioner := &cleanupRecordingProvisioner{}
		store.SetTeamRunSessionProvisioner(provisioner)
		previewed := make(map[string]Teammate)
		store.SetTeamRunRouteResolver(preflightRouteResolverFunc(func(_ context.Context, r TaskRouteRequest) (*TaskRouteResolution, error) {
			previewed[r.Task.ID] = r.Teammate
			return &TaskRouteResolution{Route: &TaskExecutionRoute{Provider: "preview"}}, nil
		}))
		report, err = store.PreflightTeamRun(ctx, req)
		require.NoError(t, err)
		require.True(t, report.Ready, "%+v", report.Findings)
		require.Contains(t, teamRunPreflightFindingCodes(report.Warnings), PreflightCodeTeammateSessionMissing)
		require.Len(t, previewed, 3)
		require.Zero(t, provisioner.created)
		persisted, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
		require.NoError(t, err)
		require.Equal(t, run.Version, persisted.Version)
		require.Equal(t, run.Snapshot, persisted.Snapshot)
		started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
			OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
			ExpectedVersion: run.Version, IdempotencyKey: "start-" + run.ID, RequestID: "req-" + run.ID,
		})
		require.NoError(t, err)
		tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
		require.NoError(t, err)
		require.Len(t, tasks, 3)
		for _, task := range tasks {
			mate, err := store.GetTeammate(ctx, *task.Assignee)
			require.NoError(t, err)
			require.NotEmpty(t, mate.SessionID)
			before := previewed[task.ID]
			require.Equal(t, mate.ID, before.ID)
			require.Equal(t, mate.MemberKey, before.MemberKey)
			if mate.SessionID != lead {
				require.Empty(t, before.SessionID, "preview must not invent a session")
			}
		}
	}
}

func TestTeamRunBestEffortReviewer(t *testing.T) {
	var workflow TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(validTeamWorkflowConfig(), &workflow))
	phase := &workflow.Phases[1]
	phase.TaskTemplates = append(phase.TaskTemplates, TeamWorkflowTaskTemplate{
		TaskKey: "extra-review", Role: "backend", GoalTemplate: "Review additional coverage", Required: false,
		Deliverables: []string{"coverage"}, DependsOn: []string{"discovery.scope"},
	})
	raw, err := json.Marshal(workflow)
	require.NoError(t, err)
	ctx := context.Background()
	for _, failed := range []string{"extra-review", "build"} {
		t.Run(failed, func(t *testing.T) {
			f := newConfiguredGateRunFixture(t, raw, teamRunPlanRuntimeConfig())
			f.complete(t, f.scope)
			f.markReady(t)
			tasks, err := f.store.ListTasks(ctx, TaskFilter{TeamID: f.teamID})
			require.NoError(t, err)
			var optional Task
			for _, task := range tasks {
				if task.Title == "extra-review" {
					optional = task
				}
			}
			require.Equal(t, TaskStatusReady, optional.Status)
			bad, good := optional, f.build
			if failed == "build" {
				bad, good = good, bad
			}
			f.complete(t, good)
			f.markReady(t)
			require.Equal(t, TeamRunGateStatusPending, f.listGates(t)[0].Status)
			_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: f.store}, TerminalTaskOutcomeRequest{
				Task: bad, DefaultStatus: TaskOutcomeFailed, SkipStateUpdate: true,
				Outcome: TaskOutcomeContract{Status: TaskOutcomeFailed, Summary: "unavailable", Blocker: "provider unavailable"},
			})
			require.NoError(t, err)
			failures, err := ReconcileFailedTaskDependencies(ctx, f.store, f.teamID)
			require.NoError(t, err)
			f.markReady(t)
			if failed == "build" {
				require.Len(t, failures, 1)
				require.Equal(t, TeamRunGateStatusFailed, f.listGates(t)[0].Status)
				return
			}
			require.Empty(t, failures)
			require.Equal(t, TeamRunGateStatusWaitingReview, f.listGates(t)[0].Status)
			require.Contains(t, f.submit(t, f.review), "unverified")
			f.completeReview(t, f.review.ID, TaskOutcomeContract{ReviewVerdict: "approved"})
			require.Equal(t, TeamRunGateStatusApproved, f.listGates(t)[0].Status)
			result, err := ReconcileTerminalTeamState(ctx, TerminalTeamServices{Store: f.store}, f.teamID)
			require.NoError(t, err)
			require.Equal(t, TeamStatusPartiallyCompleted, result.Status)
			tasks, err = f.store.ListTasks(ctx, TaskFilter{TeamID: f.teamID})
			require.NoError(t, err)
			require.Contains(t, buildSummaryPrompt(f.teamID, tasks, ""), "unverified")
			require.Contains(t, buildSummaryFallback(f.teamID, tasks), "unverified")
			payload := map[string]interface{}{}
			appendTerminalOutcomePayload(payload, result.Status, tasks)
			data, err := json.Marshal(payload["failed_tasks"])
			require.NoError(t, err)
			require.Contains(t, string(data), `"unverified":true`)
			require.Contains(t, string(data), bad.ID)
		})
	}
}
