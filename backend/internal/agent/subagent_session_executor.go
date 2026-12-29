package agent

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// SessionRunOptions carries batch-task run metadata into a real SessionActor
// run. The scheduler remains responsible for task selection, dependencies,
// concurrency, retries and result parsing; the host executes the prepared
// child through the same Session/Actor runtime as subagent_spawn.
type SessionRunOptions struct {
	Delegation           llm.SessionContext `json:"-"`
	TraceID              string
	ParentSessionID      string
	RootSessionID        string
	SubagentID           string
	Depth                int
	BudgetTokens         int
	ToolWhitelist        []string
	ReportSchema         map[string]interface{}
	ForkAudit            *ForkAuditSpec
	ParentPromptCacheKey string
	TaskAttempt          int
}

type sessionRunOptionsContextKey struct{}

// WithSessionRunOptions attaches per-run overrides for a delegated batch task.
// Values are not persisted and are consumed by SessionActor.runLoop via
// RunWithSessionOptions.
func WithSessionRunOptions(ctx context.Context, opts *SessionRunOptions) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts == nil {
		return ctx
	}
	cloned := *opts
	if opts.ToolWhitelist != nil {
		cloned.ToolWhitelist = append([]string(nil), opts.ToolWhitelist...)
	}
	return context.WithValue(ctx, sessionRunOptionsContextKey{}, &cloned)
}

// SessionRunOptionsFromContext returns the per-run batch overrides, if any.
func SessionRunOptionsFromContext(ctx context.Context) *SessionRunOptions {
	if ctx == nil {
		return nil
	}
	opts, _ := ctx.Value(sessionRunOptionsContextKey{}).(*SessionRunOptions)
	return opts
}

// SubagentChildSessionRequest is the host-facing execution request for one
// prepared batch task. All scheduling decisions have already been made by the
// scheduler; the host only materializes the child session/actor and runs it.
type SubagentChildSessionRequest struct {
	ParentSessionID   string
	ChildSessionID    string
	Task              SubagentTask
	RunOptions        SubagentRunOptions
	Agent             *Agent
	LoopConfig        *LoopReActConfig
	Prompt            string
	Attempt           int
	ForkHistory       []types.Message
	SessionRunOptions *SessionRunOptions
	claimAgent        func()
}

// ClaimAgent transfers cleanup ownership of Agent from the scheduler to the
// host. Until the host claims it, the scheduler closes the prepared agent after
// all attempts complete; once a SessionActor (or explicit duplicate cleanup)
// takes ownership, the scheduler must leave it alone for retries/follow-ups.
func (r SubagentChildSessionRequest) ClaimAgent() {
	if r.claimAgent != nil {
		r.claimAgent()
	}
}

// SubagentChildSessionExecutor executes a prepared batch child through the
// host's normal child-session runtime (Session + SessionActor). Returning the
// standard *Result keeps the scheduler's retry/result-contract logic shared.
type SubagentChildSessionExecutor interface {
	RunChildSession(ctx context.Context, req SubagentChildSessionRequest) (*Result, error)
}
