package commands

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type localInspectionRuntimeGuard struct {
	*runtimechat.InMemoryRuntimeStore
	writes int
}

func (s *localInspectionRuntimeGuard) SaveState(context.Context, *runtimechat.RuntimeState) error {
	s.writes++
	return errors.New("inspection must not save runtime state")
}

func (s *localInspectionRuntimeGuard) DeleteState(context.Context, string) error {
	s.writes++
	return errors.New("inspection must not delete runtime state")
}

// An existing Team binding used to cause list/path resolution to rewrite the
// session and registry. Read projections may discover it, but never persist it.
type localInspectionTeamStore struct{ team.Store }

func (localInspectionTeamStore) ListRuns(context.Context, team.RunFilter) ([]team.RunRecord, error) {
	return []team.RunRecord{{ID: "inspection-team", LeadSessionID: mailboxSignalParent}}, nil
}

func (localInspectionTeamStore) ListRunWorkers(context.Context, string) ([]team.RunWorker, error) {
	return []team.RunWorker{{ID: "inspection-mate", TeamID: "inspection-team", SessionID: mailboxSignalChild}}, nil
}

func TestLocalActorRegistryInspectionDoesNotMutateChild(t *testing.T) {
	for _, registry := range []bool{false, true} {
		for _, status := range []runtimechat.SessionStatus{runtimechat.SessionRunning, runtimechat.SessionWaitingApproval} {
			name := string(status) + "/fallback"
			if registry {
				name = string(status) + "/registry"
			}
			t.Run(name, func(t *testing.T) {
				f := newMailboxSignalFixture(t)
				ctx := mailboxSignalContext()
				before := &runtimechat.RuntimeState{
					SessionID: mailboxSignalChild, Status: status,
					CurrentTurnID: "owned-turn", CurrentEpisodeID: "owned-episode",
					UpdatedAt: time.Now().UTC().Add(-time.Hour),
				}
				if status == runtimechat.SessionWaitingApproval {
					before.PendingApproval = &runtimechat.ApprovalRequest{
						ID: "expired-but-owned", ExpiresAt: time.Now().UTC().Add(-time.Hour),
					}
				}
				require.NoError(t, f.events.SaveState(ctx, before))
				lease, err := f.events.AcquireLease(ctx, runtimechat.LeaseRequest{
					SessionID: mailboxSignalChild, OwnerID: "old-owner", TTL: time.Minute,
					Now: time.Now().UTC().Add(-time.Hour),
				})
				require.NoError(t, err)
				guard := &localInspectionRuntimeGuard{InMemoryRuntimeStore: f.events}
				f.registry.Host.RuntimeStore = guard
				f.registry.Host.TeamStore = localInspectionTeamStore{}
				if !registry {
					f.registry.Host.AgentRegistryStore = nil
				}
				childBefore, err := f.sessions.Load(ctx, mailboxSignalChild)
				require.NoError(t, err)

				list, err := f.registry.List(ctx, mailboxSignalParent, toolbroker.ListAgentsArgs{IncludeClosed: true})
				require.NoError(t, err)
				require.Len(t, list.Agents, 1)
				require.Equal(t, string(status), list.Agents[0].Status)
				resolved, err := f.registry.resolveLocalAgentTargetSessionID(ctx, "/root/child")
				require.NoError(t, err)
				require.Equal(t, mailboxSignalChild, resolved)
				_, err = f.registry.ReadEvents(ctx, toolbroker.ReadAgentEventsArgs{ID: "/root/child"})
				require.NoError(t, err)
				observed, err := f.registry.Wait(ctx, toolbroker.WaitAgentArgs{ID: mailboxSignalChild, Peek: true})
				require.NoError(t, err)
				require.Len(t, observed.Agents, 1)
				require.Equal(t, string(status), observed.Agents[0].Status)

				require.Zero(t, f.wakes, "observations must not create or wake a child actor")
				require.Zero(t, guard.writes)
				require.Zero(t, f.sessions.writes)
				require.Zero(t, f.identities.writes)
				stateAfter, err := f.events.LoadState(ctx, mailboxSignalChild)
				require.NoError(t, err)
				require.Equal(t, before, stateAfter)
				leaseAfter, err := f.events.GetLease(ctx, mailboxSignalChild)
				require.NoError(t, err)
				require.Equal(t, lease, leaseAfter)
				childAfter, err := f.sessions.Load(ctx, mailboxSignalChild)
				require.NoError(t, err)
				require.Equal(t, childBefore, childAfter)
			})
		}
	}
}
