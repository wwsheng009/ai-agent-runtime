package runtimeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

const apiChildCompletionRunScan = 200

// Select across terminal AND active history: a late event must not fall through
// a completed old run and accidentally select a newer active one.
func resolveAPIChildCompletionRun(ctx context.Context, store supervision.ExecutionRunStore, parentID, childID string, payload map[string]interface{}) (*supervision.ExecutionRun, error) {
	identity, err := apiChildCompletionRunIdentity(payload)
	if err != nil {
		return nil, err
	}
	parentID, childID = strings.TrimSpace(parentID), strings.TrimSpace(childID)
	if parentID == "" || childID == "" {
		return nil, fmt.Errorf("child completion requires parent and child ids")
	}
	if identity.ExecutionRunID != "" {
		run, err := store.GetExecutionRun(ctx, identity.ExecutionRunID)
		if errors.Is(err, supervision.ErrRunNotFound) {
			return nil, nil
		}
		if err != nil || run == nil {
			return nil, err
		}
		if !apiChildCompletionRunMatches(*run, parentID, childID, identity) {
			return nil, fmt.Errorf("child completion execution identity mismatch: %s", identity.ExecutionRunID)
		}
		return run, nil
	}
	runs, err := store.ListExecutionRunsBySession(ctx, childID, apiChildCompletionRunScan+1)
	if err != nil {
		return nil, fmt.Errorf("list supervised child runs: %w", err)
	}
	if len(runs) > apiChildCompletionRunScan {
		return nil, fmt.Errorf("child completion history truncated; execution_run_id required")
	}
	if identity.ParentTurnID == "" && identity.ExecutionAttempt == 0 && identity.ExecutionFencingToken == 0 && len(runs) > 1 {
		return nil, fmt.Errorf("ambiguous legacy supervised child completion")
	}
	var match *supervision.ExecutionRun
	for _, run := range runs {
		if !apiChildCompletionRunMatches(run, parentID, childID, identity) {
			continue
		}
		// An untagged legacy row may be adopted only if it is the sole row
		// for the child, never as a fallback past a known newer execution.
		if identity.ParentTurnID != "" && strings.TrimSpace(run.TurnID) == "" && len(runs) != 1 {
			return nil, fmt.Errorf("ambiguous untagged supervised child history; execution_run_id required")
		}
		if match != nil {
			return nil, fmt.Errorf("ambiguous supervised child completion; execution identity required")
		}
		copy := run
		match = &copy
	}
	return match, nil
}

func apiChildCompletionRunMatches(run supervision.ExecutionRun, parentID, childID string, identity supervision.AgentCompletionIdentity) bool {
	return strings.TrimSpace(run.SessionID) == childID &&
		strings.TrimSpace(run.ParentSessionID) == parentID &&
		(identity.ParentTurnID == "" || strings.TrimSpace(run.TurnID) == "" || strings.TrimSpace(run.TurnID) == identity.ParentTurnID) &&
		(identity.ExecutionAttempt == 0 || run.Attempt == identity.ExecutionAttempt) &&
		(identity.ExecutionFencingToken == 0 || run.FencingToken == identity.ExecutionFencingToken)
}

func apiChildCompletionRunIdentity(payload map[string]interface{}) (supervision.AgentCompletionIdentity, error) {
	var identity supervision.AgentCompletionIdentity
	for key, target := range map[string]*string{
		"execution_run_id": &identity.ExecutionRunID,
		"origin_turn_id":   &identity.ParentTurnID,
	} {
		if raw, exists := payload[key]; exists {
			text, ok := raw.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return identity, fmt.Errorf("invalid child completion %s", key)
			}
			*target = strings.TrimSpace(text)
		}
	}
	for _, key := range []string{"execution_attempt", "execution_fencing_token", "fencing_token", "execution_generation"} {
		if raw, exists := payload[key]; exists {
			value, err := apiChildCompletionPositiveInt(raw)
			if err != nil {
				return identity, fmt.Errorf("invalid child completion %s: %w", key, err)
			}
			switch key {
			case "execution_attempt":
				if int64(int(value)) != value {
					return identity, fmt.Errorf("child completion attempt overflow")
				}
				identity.ExecutionAttempt = int(value)
			case "execution_generation":
				if identity.ParentTurnID == "" {
					return identity, fmt.Errorf("child completion generation requires origin_turn_id")
				}
			default:
				if identity.ExecutionFencingToken != 0 && identity.ExecutionFencingToken != value {
					return identity, fmt.Errorf("conflicting child completion fencing tokens")
				}
				identity.ExecutionFencingToken = value
			}
		}
	}
	return identity, nil
}

func apiChildCompletionPositiveInt(raw interface{}) (int64, error) {
	encoded, err := json.Marshal(raw)
	if text, ok := raw.(string); ok {
		encoded = []byte(strings.TrimSpace(text))
	}
	if err != nil {
		return 0, err
	}
	value, err := strconv.ParseInt(string(encoded), 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("expected positive integer")
	}
	return value, nil
}
