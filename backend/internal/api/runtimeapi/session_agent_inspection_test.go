package runtimeapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type apiInspectionSessionGuard struct {
	chat.SessionStorage
	writes int
}

func (s *apiInspectionSessionGuard) rejectWrite() error {
	s.writes++
	return errors.New("inspection must not modify child session storage")
}
func (s *apiInspectionSessionGuard) Save(context.Context, *chat.Session) error {
	return s.rejectWrite()
}
func (s *apiInspectionSessionGuard) Update(context.Context, *chat.Session) error {
	return s.rejectWrite()
}
func (s *apiInspectionSessionGuard) Delete(context.Context, string) error { return s.rejectWrite() }
func (s *apiInspectionSessionGuard) Close(context.Context, string) error  { return s.rejectWrite() }
func (s *apiInspectionSessionGuard) AddMessage(context.Context, string, interface{}) error {
	return s.rejectWrite()
}
func (s *apiInspectionSessionGuard) ListAll(ctx context.Context, limit, offset int) ([]*chat.Session, error) {
	return s.SessionStorage.(chat.SessionStorageAllLister).ListAll(ctx, limit, offset)
}

type apiInspectionTeamStore struct{ team.Store }

func (apiInspectionTeamStore) ListRuns(context.Context, team.RunFilter) ([]team.RunRecord, error) {
	return []team.RunRecord{{ID: "inspection-team", LeadSessionID: "signal-parent"}}, nil
}
func (apiInspectionTeamStore) ListRunWorkers(context.Context, string) ([]team.RunWorker, error) {
	return []team.RunWorker{{ID: "inspection-mate", TeamID: "inspection-team", SessionID: "signal-child"}}, nil
}

func TestSessionAgentControllerInspectionDoesNotMutateChild(t *testing.T) {
	for _, status := range []chat.SessionStatus{chat.SessionRunning, chat.SessionWaitingApproval} {
		t.Run(string(status), func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			guard := &apiInspectionSessionGuard{SessionStorage: f.storage}
			manager := chat.NewSessionManager(guard, nil)
			t.Cleanup(manager.Stop)
			f.handler.SetSessionManager(manager)
			f.handler.teamStore = apiInspectionTeamStore{}
			before := &chat.RuntimeState{
				SessionID: "signal-child", Status: status,
				CurrentTurnID: "owned-turn", CurrentEpisodeID: "owned-episode",
				UpdatedAt: time.Now().UTC().Add(-time.Hour),
			}
			if status == chat.SessionWaitingApproval {
				before.PendingApproval = &chat.ApprovalRequest{
					ID: "expired-but-owned", ExpiresAt: time.Now().UTC().Add(-time.Hour),
				}
			}
			require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, before))
			lease, err := f.store.AcquireLease(f.ctx, chat.LeaseRequest{
				SessionID: "signal-child", OwnerID: "old-owner", TTL: time.Minute,
				Now: time.Now().UTC().Add(-time.Hour),
			})
			require.NoError(t, err)
			childBefore, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)

			list, err := f.controller.List(f.ctx, "signal-parent", toolbroker.ListAgentsArgs{
				IncludeClosed: true, PathPrefix: "/root/child",
			})
			require.NoError(t, err)
			require.Len(t, list.Agents, 1)
			require.Equal(t, string(status), list.Agents[0].Status)
			resolved, err := f.controller.resolveTargetSessionID(f.ctx, "/root/child")
			require.NoError(t, err)
			require.Equal(t, "signal-child", resolved)
			_, err = f.controller.ReadEvents(f.ctx, toolbroker.ReadAgentEventsArgs{ID: "/root/child"})
			require.NoError(t, err)
			observed, err := f.controller.Wait(f.ctx, toolbroker.WaitAgentArgs{ID: "signal-child", Peek: true})
			require.NoError(t, err)
			require.Len(t, observed.Agents, 1)
			require.Equal(t, string(status), observed.Agents[0].Status)

			// Reading an earlier result must not reconcile the current execution.
			provider := &fakeResultDescendantProvider{
				found: true,
				record: supervision.AgentResultRecord{
					Source: supervision.ResultSourceTaskResult, SessionID: "signal-child",
					TaskID: "previous-task", Status: "succeeded", Summary: "previous execution",
				},
			}
			f.handler.SetSupervisionDescendantProvider(provider)
			result, err := newHandlerAgentResultReader(f.handler).ReadAgentResult(
				f.ctx, "signal-parent", toolbroker.ReadAgentResultArgs{SessionID: "signal-child"})
			require.NoError(t, err)
			require.Equal(t, "previous execution", result.Summary)
			require.Equal(t, []supervision.Scope{{
				RootSessionID: "signal-parent", RootTeamID: "inspection-team",
			}}, provider.loadScopes)
			require.Zero(t, provider.plainCalls)
			require.Zero(t, provider.withResultsCalls)

			require.Empty(t, f.wakes, "observations must not create or wake a child actor")
			require.Zero(t, f.store.stateWrites.Load())
			require.Zero(t, guard.writes)
			require.Nil(t, f.handler.peekExecutionSupervisor())
			stateAfter, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, before, stateAfter)
			leaseAfter, err := f.store.GetLease(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, lease, leaseAfter)
			childAfter, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)
			require.Equal(t, childBefore, childAfter)
		})
	}
}

func TestSessionAgentControllerInspectionDoesNotInitializeRuntime(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.handler.sessionHub = nil
	f.handler.sessionRuntimeStore = nil
	f.handler.sessionEventStore = nil
	status, err := f.controller.snapshot(f.ctx, "signal-child")
	require.NoError(t, err)
	require.True(t, status.Exists)
	_, err = f.controller.ReadEvents(f.ctx, toolbroker.ReadAgentEventsArgs{ID: "signal-child"})
	require.ErrorContains(t, err, "event store not configured")
	_, err = f.controller.Wait(f.ctx, toolbroker.WaitAgentArgs{ID: "signal-child", Peek: true})
	require.NoError(t, err)
	result, err := newHandlerAgentResultReader(f.handler).ReadAgentResult(
		f.ctx, "signal-parent", toolbroker.ReadAgentResultArgs{SessionID: "signal-child"})
	require.NoError(t, err)
	require.Equal(t, supervision.ResultSourceNone, result.Source)
	require.Nil(t, f.handler.peekSessionHub())
	require.Nil(t, f.handler.sessionRuntimeStore)
	require.Nil(t, f.handler.sessionEventStore)
	require.Nil(t, f.handler.peekSubagentBatchStore())
	require.Nil(t, f.handler.peekExecutionSupervisor())
	require.Empty(t, f.wakes)
}

func TestSessionAgentHTTPInspectionDoesNotInitializeRuntime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		call   func(*Handler, http.ResponseWriter, *http.Request)
	}{
		{"status", "", http.StatusOK, (*Handler).GetSessionAgentStatus},
		{"wait", `{"id":"signal-child","peek":true}`, http.StatusOK, (*Handler).WaitSessionAgents},
		{"events", "", http.StatusInternalServerError, (*Handler).ListSessionAgentEvents},
		{"mailbox", "", http.StatusServiceUnavailable, (*Handler).ListSessionAgentControlMailbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			guard := &apiInspectionSessionGuard{SessionStorage: f.storage}
			manager := chat.NewSessionManager(guard, nil)
			t.Cleanup(manager.Stop)
			f.handler.SetSessionManager(manager)
			f.handler.sessionHub = nil
			f.handler.sessionRuntimeStore = nil
			f.handler.sessionEventStore = nil

			req := httptest.NewRequest(http.MethodGet, "/api/runtime/sessions/signal-parent/agents/signal-child", strings.NewReader(tc.body))
			req = mux.SetURLVars(req.WithContext(f.ctx), map[string]string{
				"id": "signal-parent", "agent_id": "signal-child",
			})
			response := httptest.NewRecorder()
			tc.call(f.handler, response, req)

			require.Equal(t, tc.status, response.Code, response.Body.String())
			require.Nil(t, f.handler.peekSessionHub(), "even the controller accessor must remain observation-only")
			require.Nil(t, f.handler.sessionRuntimeStore)
			require.Nil(t, f.handler.sessionEventStore)
			require.Nil(t, f.handler.peekExecutionSupervisor())
			require.Zero(t, guard.writes)
			require.Empty(t, f.wakes)
		})
	}
}
