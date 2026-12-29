package chat

import (
	"context"
	"database/sql"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// healCompactedToolProjection repairs the gaps left by the old role/text
// anchor. Only inspect tool batches appended after the compacted replacement.
// A healthy projection (including a pending call) needs no canonical reads.
func (s *SQLiteSessionStorage) healCompactedToolProjection(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sessionID string, history []types.Message) ([]types.Message, error) {
	start := len(history)
	for i := len(history) - 1; i >= 0; i-- {
		if !strings.EqualFold(history[i].Metadata.GetString(types.MetadataKeyContextStage, ""), "compaction") {
			continue
		}
		start = i + 1
		if id := history[i].Metadata.GetString("replacement_tail_message_id", ""); id != "" {
			for start < len(history) {
				start++
				if canonicalMessageID(history[start-1]) == id {
					break
				}
			}
		}
		break
	}
	var repaired, canonical []types.Message
	var loadedTurn string
	copied := 0
	for i := start; i < len(history); {
		first := i
		turn := types.TurnID(history[i])
		i++
		if turn == "" || history[first].Role != "assistant" || len(history[first].ToolCalls) == 0 {
			continue
		}
		for i < len(history) && types.TurnID(history[i]) == turn &&
			(history[i].Role == "tool" || history[i].Role == "assistant" && len(history[i].ToolCalls) > 0) {
			i++
		}
		block := history[first:i]
		if validProjectionToolBatches(block, true) {
			continue
		}
		if turn != loadedTurn {
			// Read the entire sequence interval, including intervening context
			// rows. Filtering them out could falsely prove a contiguous batch.
			rows, err := db.QueryContext(ctx, `
				WITH bounds AS (
					SELECT MIN(seq) lo, MAX(seq) hi FROM session_messages
					WHERE session_id = ? AND turn_id = ?
				)
				SELECT payload_json, artifact_path, byte_count, sha256
				FROM session_messages, bounds
				WHERE session_id = ? AND seq BETWEEN lo AND hi ORDER BY seq
			`, sessionID, turn, sessionID)
			if err != nil {
				return history, err
			}
			canonical, err = s.scanCanonicalMessages(rows)
			rows.Close()
			if err != nil {
				return history, err
			}
			loadedTurn = turn
		}
		if restored := restoreProjectionToolBlock(block, canonical); restored != nil {
			repaired = append(repaired, history[copied:first]...)
			repaired = append(repaired, restored...)
			copied = i
		}
	}
	if copied == 0 {
		return history, nil
	}
	return append(repaired, history[copied:]...), nil
}

// Every retained row must have a unique identity in the same turn, in
// order. A gap is attributable to the old bug only if its last skipped
// row would have matched the previous checkpoint by role and text.
func restoreProjectionToolBlock(block, canonical []types.Message) []types.Message {
	pos := make(map[string]int, len(canonical))
	for i, row := range canonical {
		id := canonicalMessageID(row)
		if _, duplicate := pos[id]; duplicate || id == "" {
			pos[id] = -1
		} else {
			pos[id] = i
		}
	}
	var restored []types.Message
	prev := -1
	for _, row := range block {
		index, ok := pos[canonicalMessageID(row)]
		if !ok || index <= prev || types.TurnID(row) != types.TurnID(canonical[index]) ||
			row.ToolCallID != canonical[index].ToolCallID ||
			!transcriptCommitMessageEqual(row, canonical[index]) {
			return nil
		}
		if prev >= 0 && index > prev+1 {
			if !messageIdentityEqual(canonical[prev], canonical[index-1]) {
				return nil
			}
			restored = append(restored, canonical[prev+1:index]...)
		}
		restored = append(restored, row)
		prev = index
	}
	if len(restored) <= len(block) || !validProjectionToolBatches(restored, false) {
		return nil
	}
	return restored
}

// Results may arrive in any order within a parallel batch. Never insert
// user text, cross a turn boundary, or guess an output for an unfinished call.
func validProjectionToolBatches(rows []types.Message, allowPending bool) bool {
	pending := make(map[string]bool)
	remaining := 0
	for _, row := range rows {
		if types.TurnID(row) != types.TurnID(rows[0]) {
			return false
		}
		switch row.Role {
		case "assistant":
			if remaining != 0 || len(row.ToolCalls) == 0 {
				return false
			}
			for _, call := range row.ToolCalls {
				if _, seen := pending[call.ID]; call.ID == "" || seen {
					return false
				}
				pending[call.ID] = true
				remaining++
			}
		case "tool":
			if !pending[row.ToolCallID] {
				return false
			}
			pending[row.ToolCallID] = false
			remaining--
		default:
			return false
		}
	}
	return allowPending || remaining == 0
}
