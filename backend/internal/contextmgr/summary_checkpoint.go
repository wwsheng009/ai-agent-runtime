package contextmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// SummaryVersion applies only to summary reuse. Previously persisted text
// remains readable; the independent fact ledger keeps its existing identity.
const SummaryVersion = "rules-v2"

// SummaryHistoryHash includes structured inputs even when the rendered text is
// identical (e.g. two different tool calls both returned "ok"). Encode one
// row at a time with deterministic JSON map ordering. On unsupported metadata
// disable reuse rather than matching a partial fingerprint.
func SummaryHistoryHash(history []types.Message) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, m := range history {
		if err := enc.Encode(m); err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
