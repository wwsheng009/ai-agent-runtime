package toolbroker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentWaitFlowReceiptFencesLedgerGeneration(t *testing.T) {
	identity := receiptTestSettlement()
	originalEpoch := identity.Epoch
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
	flow := AgentWaitFlow{
		Ledger: func(context.Context) ([]AgentWaitObligation, []string, bool, string) {
			// Reengagement may reuse the obligation ID. A receipt may not
			// upgrade old ledger rows to this later generation.
			identity.Epoch++
			return receiptTestRows(), nil, false, "turn"
		},
		Wait: func(context.Context, WaitAgentArgs) (*AgentWaitResult, error) {
			t.Fatal("a terminal ledger needs no wait window")
			return nil, nil
		},
		TerminalRead: receiptTestReader,
	}
	result, err := flow.Run(ctx, WaitAgentArgs{})
	require.NoError(t, err)
	require.NotNil(t, result.MaterializedReceipt())
	require.Equal(t, originalEpoch, result.MaterializedReceipt().Settlement().Epoch)
}

func TestAgentWaitFlowReceiptRefreshesAfterWait(t *testing.T) {
	identity := receiptTestSettlement()
	nextEpoch := identity.Epoch + 1
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
	reads := 0
	flow := AgentWaitFlow{
		Ledger: func(context.Context) ([]AgentWaitObligation, []string, bool, string) {
			reads++
			rows := receiptTestRows()
			rows[0].Terminal = reads > 1
			return rows, nil, reads == 1, "turn"
		},
		Wait: func(context.Context, WaitAgentArgs) (*AgentWaitResult, error) {
			identity.Epoch = nextEpoch
			return &AgentWaitResult{}, nil
		},
		TerminalRead: receiptTestReader,
	}
	result, err := flow.Run(ctx, WaitAgentArgs{})
	require.NoError(t, err)
	require.Equal(t, 2, reads)
	require.NotNil(t, result.MaterializedReceipt())
	require.Equal(t, nextEpoch, result.MaterializedReceipt().Settlement().Epoch)
}

func TestAgentWaitFlowReceiptFailedSnapshotStaysFailed(t *testing.T) {
	var identity *AgentWaitSettlement
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return identity })
	flow := AgentWaitFlow{
		Ledger: func(context.Context) ([]AgentWaitObligation, []string, bool, string) {
			value := receiptTestSettlement()
			identity = &value
			return receiptTestRows(), nil, false, "turn"
		},
		Wait:         func(context.Context, WaitAgentArgs) (*AgentWaitResult, error) { return nil, nil },
		TerminalRead: receiptTestReader,
	}
	result, err := flow.Run(ctx, WaitAgentArgs{})
	require.NoError(t, err)
	require.Nil(t, result.MaterializedReceipt(), "never recapture a newer identity after loading the ledger")
}
