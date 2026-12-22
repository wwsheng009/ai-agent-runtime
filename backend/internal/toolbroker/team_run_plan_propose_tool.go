package toolbroker

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const teamRunPlanProposeInstructionLimit = 4096

func teamRunPlanProposeToolDefinition() types.ToolDefinition {
	return types.ToolDefinition{
		Name: ToolTeamRunPlanPropose,
		Description: "Generate a reviewable Lead Plan proposal for a goal_driven Team Run draft. " +
			"This is read-only: it does not apply the plan, modify the Run, create tasks, or start execution. " +
			"Use team_run_create to create the draft first, then inspect the returned proposal and findings. " +
			"Applying the reviewed plan requires the existing Run Plan Edit/CAS surface; starting still requires explicit user approval.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"run_id":           map[string]interface{}{"type": "string", "description": "Draft Team Run ID returned by team_run_create."},
				"expected_version": map[string]interface{}{"type": "integer", "minimum": 1, "description": "Current Run draft version; stale versions are rejected."},
				"instruction":      map[string]interface{}{"type": "string", "description": "Optional bounded planning guidance from the user."},
				"provider":         map[string]interface{}{"type": "string", "description": "Optional provider override for the Lead planning call."},
				"model":            map[string]interface{}{"type": "string", "description": "Optional model override for the Lead planning call."},
				"reasoning_effort": map[string]interface{}{"type": "string", "description": "Optional reasoning effort for the Lead planning call."},
			},
			"required":             []string{"run_id", "expected_version"},
			"additionalProperties": false,
		},
	}
}

func (b *Broker) executeTeamRunPlanPropose(
	ctx context.Context,
	toolCallID string,
	args map[string]interface{},
) (*TeamRunPlanProposeResult, map[string]interface{}, error) {
	if b == nil || b.TeamPlanProposer == nil {
		return nil, nil, fmt.Errorf("Lead Plan proposer is not configured")
	}
	runID, _ := args["run_id"].(string)
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil, fmt.Errorf("run_id is required")
	}
	expectedVersion, ok, err := toolArgInt64(ToolTeamRunPlanPropose, args, "expected_version")
	if err != nil {
		return nil, nil, err
	}
	if !ok || expectedVersion <= 0 {
		return nil, nil, fmt.Errorf("expected_version is required and must be positive")
	}
	instruction, _ := args["instruction"].(string)
	instruction = strings.TrimSpace(instruction)
	if utf8.RuneCountInString(instruction) > teamRunPlanProposeInstructionLimit {
		return nil, nil, fmt.Errorf("instruction must be at most %d characters", teamRunPlanProposeInstructionLimit)
	}
	provider, _ := args["provider"].(string)
	model, _ := args["model"].(string)
	reasoning, _ := args["reasoning_effort"].(string)
	requestID := strings.TrimSpace(toolCallID)
	if requestID == "" {
		requestID = "team-plan-" + runID
	} else {
		requestID = "team-plan-" + requestID
	}
	result, err := b.TeamPlanProposer.ProposeTeamRunPlan(ctx, TeamRunPlanProposeRequest{
		RunID:           runID,
		ExpectedVersion: expectedVersion,
		Instruction:     instruction,
		Provider:        strings.TrimSpace(provider),
		Model:           strings.TrimSpace(model),
		ReasoningEffort: strings.TrimSpace(reasoning),
		RequestID:       requestID,
	})
	if err != nil {
		return nil, nil, err
	}
	if result == nil {
		return nil, nil, fmt.Errorf("Lead Plan proposer returned no result")
	}
	result.Operation = ToolTeamRunPlanPropose
	if strings.TrimSpace(result.RunID) == "" {
		result.RunID = runID
	}
	if strings.TrimSpace(result.RequestID) == "" {
		result.RequestID = requestID
	}
	if result.Planner == nil {
		result.Planner = map[string]interface{}{
			"adapter":        result.Provenance.Adapter,
			"tools_enabled":  false,
			"skills_enabled": false,
			"persisted":      false,
		}
	}
	if strings.TrimSpace(result.ProposalHash) == "" {
		result.ProposalHash = result.Proposal.ContentHash
	}
	if result.Findings == nil {
		result.Findings = []team.TeamPlanFinding{}
	}
	metadata := map[string]interface{}{
		"run_id":           result.RunID,
		"valid":            result.Valid,
		"proposal_hash":    result.ProposalHash,
		"request_id":       result.RequestID,
		"tools_enabled":    false,
		"skills_enabled":   false,
		"persisted":        false,
		"base_run_version": result.BaseRunVersion,
	}
	return result, metadata, nil
}
