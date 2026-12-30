package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

var errCommitCompaction = errors.New("persist compacted prompt history")

// CompactionCheckpoint separates the transcript still awaiting an ordinary
// (possibly throttled) save from the model window to load on the next turn.
// The host must commit both views before the loop publishes the new epoch.
type CompactionCheckpoint struct {
	Before        []types.Message
	History       []types.Message
	Epoch         int
	Progress      historyguard.RequestProgress
	RefreshIntent *contextmgr.MemoryRefreshRequest
	LedgerIntent  *contextmgr.CompactionLedgerIntent
}

// Recovery and proactive compaction must cross the same commit boundary.
// Keep the old progress and provider anchor if the write was rejected.
func (loop *ReActLoop) installCompaction(ctx context.Context, session HistorySession, result *compactruntime.Result, epoch int, payload map[string]any) error {
	if session != nil {
		if err := loop.commitCompaction(ctx, session, result, epoch); err != nil {
			return fmt.Errorf("%w: %w", errCommitCompaction, err)
		}
	}
	payload["prompt_only"] = session == nil
	payload["durable_history_replaced"] = session != nil
	if session != nil {
		loop.requestProgress.AddEventSnapshot(payload, loop.requestTarget.Provider, loop.requestTarget.Model)
		loop.requestWindow.AddEventSnapshot(payload)
	}
	loop.clearContextLedger()
	return nil
}

func (loop *ReActLoop) commitCompaction(ctx context.Context, session HistorySession, result *compactruntime.Result, epoch int) error {
	replacement := result.ReplacementHistory
	before := session.GetMessages()
	identifyCompactReplay(before, replacement, loop.turnID)
	history := stripSystemMessages(DurableMessagesForPersist(replacement))
	if len(history) == 0 {
		return errors.New("empty compacted session history")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := loop.requestProgress.Inputs.ValidateReplacement(before, history); err != nil {
		return err
	}
	progress := loop.requestProgress.Replaced(history)
	if commit := loop.config.CommitCompaction; commit != nil {
		if err := commit(ctx, CompactionCheckpoint{
			Before: before, History: history, Epoch: epoch,
			Progress: progress, RefreshIntent: result.RefreshIntent, LedgerIntent: result.LedgerIntent,
		}); err != nil {
			return err
		}
	} else if marker, ok := session.(interface{ MarkHistoryReplaced() }); ok {
		// A standalone session may be saved by its caller after the run.
		marker.MarkHistoryReplaced()
	}
	session.ReplaceHistory(history)
	loop.requestWindow = historyguard.IndexWindow(loop.agent.config.UserContext.Inject(history))
	setSessionPromptCacheEpoch(session, epoch)
	loop.publishRequestProgress(progress)
	return nil
}

// The prompt builder deliberately omits local IDs on new rows. Restore them
// only at the checkpoint, before subsequent builder writes. Tool results can
// share identical text or carry prompt-only advisories: match by call ID.
func identifyCompactReplay(before, replacement []types.Message, turnID string) {
	calls := make(map[string]types.Message)
	var current []types.Message
	for _, msg := range before {
		if msg.ToolCallID != "" {
			calls[msg.ToolCallID] = msg
		} else if types.TurnID(msg) == turnID {
			// Older rows already carry their IDs. Matching against them
			// would turn a new "Continue" into a duplicate of an old one.
			current = append(current, msg)
		}
	}
	identity := NewBuilderIdentity(turnID)
	for i := range replacement {
		msg := &replacement[i]
		if msg.Role == "system" {
			continue
		}
		if types.IsCompactionMessage(*msg) {
			identity.GrantMessage(msg)
		} else if msg.ToolCallID != "" && types.MessageID(*msg) == "" {
			if old, ok := calls[msg.ToolCallID]; ok {
				if msg.Metadata == nil {
					msg.Metadata = types.NewMetadata()
				}
				msg.Metadata.Set(types.MetadataKeyMessageID, types.MessageID(old))
				msg.Metadata.Set(types.MetadataKeyTurnID, types.TurnID(old))
			}
		}
	}
	types.InheritMessageIdentities(current, replacement, true)
	for i := range replacement {
		if replacement[i].Role != "system" && types.MessageID(replacement[i]) == "" {
			identity.GrantMessage(&replacement[i])
		}
	}
	// The retention pass may have seen no IDs, or only an older user ID.
	// Do not count the retained tail as new user turns after resume.
	for i, msg := range replacement {
		if msg.Metadata.GetString(types.MetadataKeyContextStage, "") == "compaction" && i+1 < len(replacement) {
			msg.Metadata.Set("replacement_tail_message_id", types.MessageID(replacement[len(replacement)-1]))
			break
		}
	}
}
