package historyguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type BudgetRequest struct {
	Provider, Thread string
	TurnID           string
	Policy           agentconfig.SessionPolicy
	Progress         RequestProgress
	History          []types.Message
	Compact          bool
	checkpoint       bool
}
type requestKey struct{}

func WithBudgetRequest(ctx context.Context, b BudgetRequest) context.Context {
	return context.WithValue(ctx, requestKey{}, b)
}
func CurrentBudget(ctx context.Context) BudgetRequest {
	b, _ := ctx.Value(requestKey{}).(BudgetRequest)
	return b
}
func (r BudgetRequest) Enabled() bool {
	return r.Policy.HasHardLimit() || r.Policy.SessionRequirements != nil
}
func (r BudgetRequest) state(b *budgetBook) (*threadState, error) {
	t := b.Threads[r.Provider]
	gen := 1
	if t != nil {
		if r.Progress.WindowID < t.Window || !r.checkpoint && r.Progress.WindowID != t.Window {
			return nil, errors.New("stale window")
		}
		if t.Thread == r.Thread {
			t.Policy = r.Policy
			t.Window = r.Progress.WindowID
			return t, nil
		}
		if !r.checkpoint || r.Progress.WindowID <= t.Window {
			return nil, errors.New("uncommitted upstream handoff")
		}
		if len(t.PendingIDs) != 0 {
			return nil, errors.New("cannot rotate with unresolved sends")
		}
		if b.Retired == nil {
			b.Retired = map[string]bool{}
		}
		if r.Thread == "" || b.Retired[r.Provider+"/"+r.Thread] {
			return nil, errors.New("cannot reuse a retired upstream thread")
		}
		b.Retired[r.Provider+"/"+t.Thread] = true
		gen = t.Generation + 1
		b.Rotations = append(b.Rotations, t.UpstreamSessionProgress)
	}
	unknown := false
	if gen == 1 {
		for _, m := range r.Progress.Models {
			if m.Provider == r.Provider && m.Count > 0 {
				unknown = true
			}
		}
		if r.Thread == r.Progress.SessionID && (r.Progress.WindowID > 0 || IndexWindow(r.History).Assistants > 0) {
			unknown = true
		}
	}
	t = &threadState{Thread: r.Thread, Window: r.Progress.WindowID, UpstreamSessionProgress: UpstreamSessionProgress{Provider: r.Provider, Generation: gen, Policy: r.Policy, Unknown: unknown}, PendingIDs: map[int64]bool{}, Receipts: map[string]ToolMetric{}, Pairs: map[string]bool{}, Batches: map[string]bool{}}
	b.Threads[r.Provider] = t
	return t, nil
}

// AdvanceBudget is called by the storage owner, not by a request claiming
// to belong to a newer window. A candidate cannot open a fresh allowance.
func AdvanceBudget(raw []byte, progress RequestProgress, thread string) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	b, err := decodeBook(raw)
	if err != nil {
		return nil, err
	}
	changed := false
	for provider, previous := range b.Threads {
		if progress.WindowID <= previous.Window {
			if progress.WindowID == previous.Window && thread != previous.Thread {
				return nil, fmt.Errorf("%w: conflicting checkpoint", ErrBudgetBlocked)
			}
			continue
		}
		r := BudgetRequest{Provider: provider, Thread: thread, Progress: progress, Policy: previous.Policy, checkpoint: true}
		t, err := r.state(&b)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBudgetBlocked, err)
		}
		if provider == b.Current.Provider {
			b.publish(t)
		}
		changed = true
	}
	if !changed {
		return raw, nil
	}
	b.WindowID, b.Window = progress.WindowID, SentWindow{}
	b.InputRequestID, b.MessageBytes, b.Largest, b.Attachments = 0, 0, nil, nil
	b.Revision++
	b.UpdatedAt = time.Now().UnixMilli()
	return json.Marshal(b)
}

// CompactDecision keeps the legacy successful-request waterline independent
// of a projected message threshold and the two thread dimensions.
func (r BudgetRequest) CompactDecision(ctx context.Context, model, mode string, limit int) ([]string, error) {
	var reasons []string
	if r.Enabled() {
		o, _ := ctx.Value(ownerKey{}).(budgetOwner)
		if o.store == nil {
			if r.Policy.HasHardLimit() {
				return nil, fmt.Errorf("%w: no budget storage", ErrBudgetBlocked)
			}
		} else {
			raw, err := o.store.BudgetData(ctx, o.session, nil)
			if err != nil {
				return nil, err
			}
			b, err := decodeBook(raw)
			if err != nil {
				return nil, err
			}
			t, err := r.state(&b)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrBudgetBlocked, err)
			}
			reasons = t.reasons(false)
		}
	}
	item := r.Progress.Get(r.Provider, model)
	if CountsRequests(mode) && r.Progress.LimitReached(nil, item, mode, limit) {
		reasons = append(reasons, "request_round_limit")
	}
	if r.Policy.AutoCompactMessageLimit != nil {
		limit = *r.Policy.AutoCompactMessageLimit
	} else if CountsRequests(mode) {
		limit = 0
	}
	if r.Progress.LimitReached(r.History, item, "turn", limit) {
		reasons = append(reasons, "user_turn_limit")
	}
	return reasons, nil
}

type Send struct {
	Bytes, FullBytes int
	Retry, Prewarm   bool
	RetryOf          int64
	Transport        string
	Wire             WireEvidence
}
type Outcome struct {
	Success, NoOutput bool
	Usage             *types.TokenUsage
	Calls             []types.ToolCall
}
type Attempt struct {
	owner budgetOwner
	req   BudgetRequest
	send  Send
	id    int64
	issue atomic.Pointer[TransportIssue]
}

func (a *Attempt) ID() int64 {
	if a == nil {
		return 0
	}
	return a.id
}

// The WS reader can finish after cancellation or replacement. Bind diagnostics
// to the original attempt, never to whichever attempt happens to be active.
func (a *Attempt) NoteIssue(kind string, code int) {
	if a == nil {
		return
	}
	switch kind {
	case "http", "ws_close", "ws_write", "ws_protocol", "ws_terminal", "network", "timeout", "cancelled":
		a.issue.CompareAndSwap(nil, &TransportIssue{Kind: kind, Code: code})
	}
}

// Reserve charges the maximum possible cost durably before the wire write.
// Pending is a subset of used, never added to it. Unknown outcomes stay charged.
func (r BudgetRequest) Reserve(ctx context.Context, s Send) (*Attempt, error) {
	o, _ := ctx.Value(ownerKey{}).(budgetOwner)
	if !r.Enabled() || o.store == nil && !r.Policy.HasHardLimit() {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.Thread == "" || r.Provider == "" || r.Progress.SessionID != "" && r.Progress.SessionID != o.session {
		return nil, fmt.Errorf("%w: invalid session identity", ErrBudgetBlocked)
	}
	a := &Attempt{owner: o, req: r, send: s}
	err := o.update(ctx, func(b *budgetBook) error {
		t, err := r.state(b)
		if err != nil {
			return err
		}
		if hit := t.reasons(r.Compact); len(hit) > 0 {
			return errors.New(hit[0])
		}
		a.id = b.Revision
		t.PendingIDs[a.id] = true
		for _, c := range []*SessionTotals{&t.SessionTotals, &b.Local} {
			c.AssistantTurns++
			c.ModelAttempts++
			c.PayloadBytes += int64(s.Bytes)
			if s.Retry {
				c.RetryAttempts++
			}
			if r.Compact {
				c.CompactAttempts++
			} else if !s.Prewarm && !s.Retry {
				c.LogicalRequests++
			}
			if !r.Compact && !s.Prewarm && !s.Retry && len(r.History) > 0 && r.History[len(r.History)-1].ToolCallID != "" {
				c.ToolContinuations++
			}
		}
		row := RequestMetric{ID: a.id, Provider: r.Provider, WindowID: t.Window, Generation: t.Generation,
			Transport: s.Transport, SentAt: b.UpdatedAt, Bytes: s.Bytes, FullBytes: s.FullBytes,
			Status: "pending", Retry: s.Retry, RetryOf: s.RetryOf, Compact: r.Compact, Prewarm: s.Prewarm}
		if r.TurnID != "" && !s.Prewarm && !r.Compact {
			if t.TurnRefs == nil {
				t.TurnRefs = make(map[string]int64)
			}
			if t.TurnRefs[r.TurnID] == 0 {
				t.TurnRefs[r.TurnID] = a.id
			}
			row.TurnRef = t.TurnRefs[r.TurnID]
		}
		b.Requests = append(b.Requests, row)
		if len(b.Requests) > 128 {
			b.Requests = b.Requests[len(b.Requests)-128:]
		}
		b.publish(t)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return a, nil
}

var errSettled = errors.New("already settled")

func (a *Attempt) Finish(ctx context.Context, result Outcome) error {
	if a == nil {
		return nil
	}
	var attachments *AttachmentStats
	if result.Success && !result.NoOutput && !a.req.Compact && !a.send.Prewarm {
		attachments = measureAttachments(a.req.History)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := a.owner.update(ctx, func(b *budgetBook) error {
		t := b.Threads[a.req.Provider]
		if t == nil || t.Thread != a.req.Thread || !t.PendingIDs[a.id] {
			return errSettled
		}
		delete(t.PendingIDs, a.id)
		status := "uncertain"
		var assessment *Assessment
		switch {
		case result.NoOutput:
			t.AssistantTurns--
			b.Local.AssistantTurns--
			status = "no_output"
		case result.Success:
			status = "completed"
			if !a.req.Compact && !a.send.Prewarm {
				t.addUsage(result.Usage)
				b.Local.addUsage(result.Usage)
				if t.Window == a.req.Progress.WindowID {
					b.observe(t, a.req, a.send.Wire, a.id)
					b.InputRequestID = a.id
					b.Attachments = attachments
					frozen := t.Requirements
					assessment = &frozen
				}
				if t.Proposed == nil {
					t.Proposed = map[string]string{}
				}
				for _, call := range result.Calls {
					if _, dup := t.Proposed[call.ID]; dup {
						t.Proposed[call.ID] = ""
					} else if call.ID != "" && a.send.Wire.Tools[call.Name] {
						t.Proposed[call.ID] = call.Name
					}
				}
				t.PendingPairs = nil
				if a.send.Wire.Known && !t.Unknown {
					pending := 0
					for id, name := range t.Proposed {
						if _, received := t.Receipts[id]; name != "" && !received && !t.Returned[id] {
							pending++
						}
					}
					t.PendingPairs = &pending
				}
			}
		default:
			t.Uncertain++
		}
		for i := range b.Requests {
			m := &b.Requests[i]
			if m.ID != a.id {
				continue
			}
			m.Status = status
			m.Issue = a.issue.Load()
			m.Requirements = assessment
			m.DurationMS = max(0, b.UpdatedAt-m.SentAt)
			if u := result.Usage; u != nil {
				m.UsageReported = true
				m.Input = u.InputTotal()
				m.Output = u.CompletionTokens
				if u.CacheReadReported || u.CacheReadTokens > 0 || u.CachedTokens > 0 {
					m.Cached = new(max(u.CachedTokens, u.CacheReadTokens))
				}
			}
		}
		b.publish(t)
		return nil
	})
	if errors.Is(err, errSettled) {
		return nil
	}
	return err
}
