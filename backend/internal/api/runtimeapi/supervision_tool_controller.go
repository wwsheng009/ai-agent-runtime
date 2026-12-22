package runtimeapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// handlerAgentResultReader exposes the HTTP host's mailbox/batch result reader
// to subagent_inspect_task. It deliberately has no supervision notification,
// digest or lifecycle dependency.
type handlerAgentResultReader struct {
	handler *Handler
}

func newHandlerAgentResultReader(h *Handler) *handlerAgentResultReader {
	if h == nil {
		return nil
	}
	// Keep the reader available even when the current descendant provider is
	// not result-aware. The public contract is observation-only
	// (no_result_recorded), not a nil controller that callers must special-case;
	// a provider may also gain result support after handler construction.
	return &handlerAgentResultReader{handler: h}
}

// resolution mirrors the team-lead rule: a team lead reads the team scope,
// every other session its own root scope. The model cannot name either.
func (c *handlerAgentResultReader) resolution(ctx context.Context, parentSessionID string) (string, string) {
	sessionID := strings.TrimSpace(parentSessionID)
	if sessionID == "" {
		return "", ""
	}
	rootScopeID := sessionID
	targetTeamID := ""
	if teamID := c.leadTeamID(ctx, sessionID); teamID != "" {
		rootScopeID = teamID
		targetTeamID = teamID
	}
	return rootScopeID, targetTeamID
}

// leadTeamID returns the id of the team this session leads, preferring an
// active team.
func (c *handlerAgentResultReader) leadTeamID(ctx context.Context, sessionID string) string {
	store := c.handler.getTeamStore()
	if store == nil {
		return ""
	}
	teams, err := store.ListTeams(ctx, team.TeamFilter{})
	if err != nil {
		return ""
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
			return teamID
		}
		if fallback == "" {
			fallback = teamID
		}
	}
	return fallback
}

func (c *handlerAgentResultReader) ReadAgentResult(ctx context.Context, parentSessionID string, args toolbroker.ReadAgentResultArgs) (supervision.ReadResultPayload, error) {
	rootScopeID, targetTeamID := c.resolution(ctx, parentSessionID)
	if rootScopeID == "" {
		return supervision.ReadResultPayload{}, fmt.Errorf("subagent result scope is required")
	}
	if c == nil || c.handler == nil {
		return supervision.ReadResultPayload{}, fmt.Errorf("subagent result scope is required")
	}
	if store := c.handler.peekSubagentBatchStore(); store != nil {
		for _, candidate := range []string{args.SessionID, args.TaskID} {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" || !strings.HasPrefix(strings.ToLower(candidate), "batch") {
				continue
			}
			if batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, store, parentSessionID, candidate); err != nil {
				return supervision.ReadResultPayload{}, err
			} else if ok {
				return supervision.ReadResultPayload{}, toolbroker.AgentBatchIDNotSessionError(batch.BatchID)
			}
		}
	}
	source, _ := c.handler.getSupervisionDescendantProvider().(supervision.ResultSource)
	if source == nil {
		return supervision.NoResultRecordedPayload(args.SessionID, args.TaskID), nil
	}
	scope := supervision.Scope{RootSessionID: strings.TrimSpace(parentSessionID)}
	if targetTeamID != "" {
		scope.RootTeamID = targetTeamID
	}
	record, found, err := source.LoadAgentResult(ctx, scope, args.SessionID, args.TaskID)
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
