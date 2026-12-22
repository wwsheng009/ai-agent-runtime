package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// localAgentResultReader exposes the CLI host's mailbox/batch result reader to
// subagent_inspect_task. It has no supervision notification or lifecycle
// dependency.
type localAgentResultReader struct {
	host *localChatRuntimeHost
}

func newLocalAgentResultReader(host *localChatRuntimeHost) *localAgentResultReader {
	if host == nil || host.Supervision == nil || host.Supervision.Results == nil {
		return nil
	}
	return &localAgentResultReader{host: host}
}

func (c *localAgentResultReader) resolution(ctx context.Context, parentSessionID string) (string, string) {
	sessionID := strings.TrimSpace(parentSessionID)
	if sessionID == "" {
		return "", ""
	}
	if c == nil || c.host == nil || c.host.TeamStore == nil {
		return sessionID, ""
	}
	teams, err := c.host.TeamStore.ListTeams(ctx, team.TeamFilter{})
	if err != nil {
		return sessionID, ""
	}
	fallback := ""
	for _, record := range teams {
		if strings.TrimSpace(record.LeadSessionID) != sessionID {
			continue
		}
		teamID := strings.TrimSpace(record.ID)
		if teamID == "" {
			continue
		}
		if record.Status == team.TeamStatusActive {
			return teamID, teamID
		}
		if fallback == "" {
			fallback = teamID
		}
	}
	if fallback != "" {
		return fallback, fallback
	}
	return sessionID, ""
}

func (c *localAgentResultReader) ReadAgentResult(ctx context.Context, parentSessionID string, args toolbroker.ReadAgentResultArgs) (supervision.ReadResultPayload, error) {
	rootScopeID, targetTeamID := c.resolution(ctx, parentSessionID)
	if rootScopeID == "" {
		return supervision.ReadResultPayload{}, fmt.Errorf("subagent result scope is required")
	}
	if c == nil || c.host == nil {
		return supervision.NoResultRecordedPayload(args.SessionID, args.TaskID), nil
	}
	for _, candidate := range []string{args.SessionID, args.TaskID} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || !strings.HasPrefix(strings.ToLower(candidate), "batch") {
			continue
		}
		if batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, c.host.SubagentBatches, parentSessionID, candidate); err != nil {
			return supervision.ReadResultPayload{}, err
		} else if ok {
			return supervision.ReadResultPayload{}, toolbroker.AgentBatchIDNotSessionError(batch.BatchID)
		}
	}
	if c.host.Supervision == nil || c.host.Supervision.Results == nil {
		return supervision.NoResultRecordedPayload(args.SessionID, args.TaskID), nil
	}
	scope := supervision.Scope{RootSessionID: strings.TrimSpace(parentSessionID)}
	if targetTeamID != "" {
		scope.RootTeamID = targetTeamID
	}
	record, found, err := c.host.Supervision.Results.LoadAgentResult(ctx, scope, args.SessionID, args.TaskID)
	if err != nil {
		return supervision.ReadResultPayload{}, err
	}
	if !found {
		return supervision.NoResultRecordedPayload(args.SessionID, args.TaskID), nil
	}
	return supervision.BuildReadResultPayload(record, supervision.ReadResultArgs{
		SessionID: args.SessionID,
		TaskID:    args.TaskID,
		Sections:  args.Sections,
		Offset:    args.Offset,
		Limit:     args.Limit,
		MaxChars:  args.MaxChars,
	}), nil
}
