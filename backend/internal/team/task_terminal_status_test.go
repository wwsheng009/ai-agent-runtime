package team

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// TestCancelledIsATerminalTaskStatus 是删除 isAgentControlTerminalTaskStatus /
// isAgentControlClosedTaskStatus 的许可证（收敛文档 1.4）。
//
// 背景：team 包曾经有三个"是否终态"的谓词，其中两个对 cancelled 给出不同答案。
// 入口校验只认 done/failed，而 18 行后的"已存状态"判定、以及底层 UPDATE 语句里的
// `status NOT IN (done, failed, cancelled)` 都把 cancelled 当作终态。后果是：
//
//   - cancelled 永远进不来（被入口拒绝）；
//   - 一旦由其它路径写入 cancelled，该任务既不能改（终态）也不能重放（目标状态
//     不被接受），永久卡死。
//
// 本测试固定三条不变式。任何一条变红，都说明仓库里又出现了第二个"终态"定义：
//
//  1. cancelled 是合法的终态目标；
//  2. 终态不可迁移到另一个终态；
//  3. 同状态重放是幂等的（不报错、不重复写）。
func TestCancelledIsATerminalTaskStatus(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	defer store.Close()

	teamID, err := store.CreateTeam(ctx, Team{ID: "team-cancel"})
	require.NoError(t, err)
	assignee := "member-cancel"
	_, err = store.UpsertTeammate(ctx, Teammate{ID: assignee, TeamID: teamID, State: TeammateStateBusy})
	require.NoError(t, err)

	leaseUntil := time.Now().UTC().Add(5 * time.Minute)
	taskID, err := store.CreateTask(ctx, Task{
		ID:         "task-cancel",
		TeamID:     teamID,
		Title:      "Cancel me",
		Status:     TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
	})
	require.NoError(t, err)

	registry := NewAgentControlTaskRegistry(store)

	// 1) cancelled 必须能作为终态目标提交。
	record, err := registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:         taskID,
		Workflow:   agentcontrol.WorkflowSpawnTeam,
		Status:     string(TaskStatusCancelled),
		Summary:    "cancelled by user",
		TeammateID: assignee,
	})
	require.NoError(t, err, "cancelled 必须被接受为终态目标")
	require.NotNil(t, record)
	require.Equal(t, string(TaskStatusCancelled), record.Status)

	persisted, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	require.Equal(t, TaskStatusCancelled, persisted.Status)
	require.Nil(t, persisted.Assignee, "进入终态必须释放 assignee")

	mate, err := store.GetTeammate(ctx, assignee)
	require.NoError(t, err)
	require.NotNil(t, mate)
	require.Equal(t, TeammateStateIdle, mate.State, "进入终态必须让 teammate 回到 idle")

	// 2) 终态不可迁移到另一个终态。
	_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:       taskID,
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Status:   string(TaskStatusDone),
		Summary:  "late done",
	})
	require.Error(t, err, "cancelled -> done 必须被拒绝")

	// 3) 同状态重放幂等。
	_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:       taskID,
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Status:   string(TaskStatusCancelled),
		Summary:  "cancelled by user",
	})
	require.NoError(t, err, "cancelled 重放必须幂等")
}
