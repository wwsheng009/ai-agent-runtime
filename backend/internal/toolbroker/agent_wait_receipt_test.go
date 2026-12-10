package toolbroker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func receiptTestSettlement() AgentWaitSettlement {
	return AgentWaitSettlement{SessionID: "parent", TurnID: "turn", EpisodeID: "episode",
		ParkedAt: time.Unix(100, 123).UTC(), Epoch: 2, ObligationIDs: []string{"batch-a"}}
}

func receiptTestRows() []AgentWaitObligation {
	return []AgentWaitObligation{{ObligationID: "batch-a", SubjectID: "batch-a", SubjectKind: "batch", Terminal: true}}
}

func receiptTestReader(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
	return []AgentStatusResult{{ID: "child", SessionID: "child", Exists: true, CurrentTaskStatus: "succeeded", Output: "complete result"}}, nil
}

func TestAgentWaitReceiptPinsGenerationIdentityAndCannotBeDecoded(t *testing.T) {
	identity := receiptTestSettlement()
	original := cloneAgentWaitSettlement(identity)
	reads := 0
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement {
		reads++
		return &identity
	})
	require.Zero(t, reads, "installing a source must not eagerly pin a pre-wait identity")
	result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil,
		func(ctx context.Context, row AgentWaitObligation) ([]AgentStatusResult, error) {
			require.Equal(t, 1, reads, "identity must be captured before loading child bodies")
			identity.Epoch++
			identity.ObligationIDs[0] = "next"
			return receiptTestReader(ctx, row)
		})
	require.NoError(t, err)
	receipt := result.MaterializedReceipt()
	require.NotNil(t, receipt)
	require.Equal(t, original, receipt.Settlement())
	copy := receipt.Settlement()
	copy.ObligationIDs[0] = "mutated"
	require.Equal(t, original, receipt.Settlement(), "receipt accessors must not leak mutable cohort storage")
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "parked_at")
	require.NotContains(t, string(encoded), "receipt")
	var decoded AgentWaitResult
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.True(t, decoded.ChildrenSettled)
	require.Nil(t, decoded.MaterializedReceipt(), "wire lifecycle flags cannot attest native result loading")
}

func TestAgentWaitReceiptRejectsIncompleteOrUnprovenCohorts(t *testing.T) {
	for _, mode := range []string{"complete", "no_source", "missing_identity", "partial", "duplicate", "unknown_subject",
		"empty", "usage_only", "missing", "running", "one_child_missing", "error_result"} {
		t.Run(mode, func(t *testing.T) {
			identity := receiptTestSettlement()
			if mode == "partial" {
				identity.ObligationIDs = append(identity.ObligationIDs, "batch-b")
			}
			if mode == "missing_identity" {
				identity.EpisodeID = ""
			}
			ctx := context.Background()
			if mode != "no_source" {
				ctx = WithAgentWaitSettlementSource(ctx, func(context.Context) *AgentWaitSettlement { return &identity })
			}
			rows := receiptTestRows()
			if mode == "duplicate" {
				rows = append(rows, rows[0])
			}
			if mode == "unknown_subject" {
				rows[0].SubjectKind = "unknown"
			}
			result, err := BuildTerminalAgentWaitResult(ctx, nil, rows, nil,
				func(ctx context.Context, row AgentWaitObligation) ([]AgentStatusResult, error) {
					agents, _ := receiptTestReader(ctx, row)
					switch mode {
					case "empty":
						return nil, nil
					case "usage_only":
						agents[0].Output = ""
						agents[0].MessageCount = 5
					case "missing":
						agents[0].Exists = false
					case "running":
						agents[0].CurrentTaskStatus = "running"
					case "one_child_missing":
						agents = append(agents, AgentStatusResult{ID: "second", Exists: true, CurrentTaskStatus: "succeeded"})
					case "error_result":
						agents[0].Output = ""
						agents[0].Error = "actual child failure"
						agents[0].CurrentTaskStatus = "failed"
					}
					return agents, nil
				})
			require.NoError(t, err)
			require.Equal(t, mode == "complete" || mode == "error_result", result.MaterializedReceipt() != nil)
		})
	}
}

func TestAgentWaitReceiptBindsBodiesAndSurvivesOnlyTrustedAliases(t *testing.T) {
	for _, mutation := range []string{"none", "agent", "agents", "removed", "obligation"} {
		t.Run(mutation, func(t *testing.T) {
			identity := receiptTestSettlement()
			ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
			result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil, receiptTestReader)
			require.NoError(t, err)
			require.NotNil(t, result.MaterializedReceipt())
			switch mutation {
			case "agent":
				result.Agent.Output = "replaced with summary"
			case "agents":
				result.Agents[0].Output = "replaced with summary"
			case "removed":
				result.Agents = nil
			case "obligation":
				result.Obligations[0].ObligationID = "different"
			}
			aliases := loadHandleAliasRegistry(nil)
			aliases.Sessions.ActualToAlias["child"] = "session_ref_child"
			aliases.Sessions.AliasToActual["session_ref_child"] = "child"
			aliased := aliasAgentWaitResult(result, aliases)
			if mutation != "none" {
				require.Nil(t, result.MaterializedReceipt())
				require.Nil(t, aliased.MaterializedReceipt(), "alias projection must not reseal a tampered packet")
				return
			}
			require.NotEqual(t, result.Agent.SessionID, aliased.Agent.SessionID)
			require.Equal(t, result.Agent.Output, aliased.Agent.Output)
			require.NotNil(t, aliased.MaterializedReceipt())
			require.Equal(t, identity, aliased.MaterializedReceipt().Settlement())
		})
	}
}

func TestAgentWaitReceiptDoesNotReuseObservedAttestation(t *testing.T) {
	identity := receiptTestSettlement()
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
	observed, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil, receiptTestReader)
	require.NoError(t, err)
	require.NotNil(t, observed.MaterializedReceipt())
	result, err := BuildTerminalAgentWaitResult(ctx, observed, receiptTestRows(), nil,
		func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) { return nil, nil })
	require.NoError(t, err)
	require.Nil(t, result.MaterializedReceipt())
	require.NotNil(t, observed.MaterializedReceipt(), "do not mutate the earlier result while refreshing")
}
