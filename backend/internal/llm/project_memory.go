package llm

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type projectMemoryKey struct{}

// ProjectMemoryAttempt belongs to a single synchronous Call, including its
// retries. Neither the validator nor the evidence travels in request metadata.
type ProjectMemoryAttempt struct {
	current func() bool
	bodies  [][]byte
	revoked bool
	sent    []bool
}

// WithProjectMemoryAttempt binds the exact rendered blocks, in message order.
func WithProjectMemoryAttempt(ctx context.Context, messages []types.Message, current func() bool) (context.Context, *ProjectMemoryAttempt) {
	guard := &ProjectMemoryAttempt{current: current}
	for _, msg := range messages {
		if types.IsProjectMemoryProjection(msg) {
			raw, _ := json.Marshal(msg.Content)
			guard.bodies = append(guard.bodies, raw)
		}
	}
	if len(guard.bodies) == 0 {
		return ctx, nil
	}
	return context.WithValue(ctx, projectMemoryKey{}, guard), guard
}

// Serialized returns nil for an unobserved adapter. A failed attempt must
// never contribute evidence to a later successful request.
func (g *ProjectMemoryAttempt) Serialized() []bool {
	if g == nil {
		return nil
	}
	return g.sent
}

func (g *ProjectMemoryAttempt) Revoked() bool { return g != nil && g.revoked }

// Recheck even inside the provider's local retry loop (including when it
// would otherwise resend a cached stream body). Revocation is monotone.
func revalidateProjectMemory(ctx context.Context, req *LLMRequest) bool {
	g, _ := ctx.Value(projectMemoryKey{}).(*ProjectMemoryAttempt)
	if g == nil || (!g.revoked && g.current()) {
		return false
	}
	g.revoked = true
	clean := types.WithoutProjectMemory(req.Messages)
	if len(clean) == len(req.Messages) {
		return false
	}
	req.Messages = clean
	return true
}

// Observe only the final messages/input/contents field, not tools, metadata
// or instructions. Compare entire JSON string values, including escaping;
// never search for bare IDs or parse/truncate a multi-MB transcript.
func (g *ProjectMemoryAttempt) observe(raw []byte) {
	g.sent = make([]bool, len(g.bodies))
	if g.revoked {
		return
	}
	for i, body := range g.bodies {
		g.sent[i] = bytes.Contains(raw, append([]byte(`"content":`), body...)) ||
			bytes.Contains(raw, append([]byte(`"text":`), body...))
	}
}
