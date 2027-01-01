package historyguard

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// BudgetData serializes read/modify/write across all senders. A nil update
// means read only. Neither stale transcript saves nor analytics own this data.
type BudgetStore interface {
	BudgetData(context.Context, string, func([]byte) ([]byte, error)) ([]byte, error)
}
type budgetOwner struct {
	store   BudgetStore
	session string
}
type ownerKey struct{}

func WithBudgetStore(ctx context.Context, store BudgetStore, id string) context.Context {
	return context.WithValue(ctx, ownerKey{}, budgetOwner{store, id})
}
func BudgetSession(ctx context.Context) string {
	o, _ := ctx.Value(ownerKey{}).(budgetOwner)
	return o.session
}

var ErrBudgetBlocked = errors.New("upstream session budget blocked")

type SessionTotals struct {
	AssistantTurns    int   `json:"assistant_turns"`
	ModelAttempts     int   `json:"model_attempts"`
	LogicalRequests   int   `json:"logical_requests"`
	RetryAttempts     int   `json:"retry_attempts"`
	CompactAttempts   int   `json:"compact_attempts"`
	ToolContinuations int   `json:"tool_continuations"`
	ToolExecutions    int   `json:"tool_executions"`
	ToolFailures      int   `json:"tool_failures"`
	ToolPairs         int   `json:"tool_pairs"`
	UserInteractions  int   `json:"user_interactions"`
	UserMessages      int   `json:"user_messages"`
	PayloadBytes      int64 `json:"payload_bytes"`
	InputTokens       int   `json:"input_tokens"`
	OutputTokens      int   `json:"output_tokens"`
	CacheRead         int   `json:"cache_read"`
	CacheReports      int   `json:"cache_reports"`
	ReportedInput     int   `json:"reported_input"`
	Successes         int   `json:"successes"`
}

func (s *SessionTotals) addUsage(u *types.TokenUsage) {
	s.Successes++
	if u == nil {
		return
	}
	input := u.InputTotal()
	s.InputTokens += input
	s.OutputTokens += u.CompletionTokens
	read := max(u.CacheReadTokens, u.CachedTokens)
	if (u.CacheReadReported || read > 0) && read <= input && read >= 0 {
		s.CacheRead += read
		s.ReportedInput += input
		s.CacheReports++
	}
}

// TransportIssue carries only local categories and numeric protocol codes.
// Never store error text, server messages or close reasons in the monitor.
type TransportIssue struct {
	Kind string `json:"kind"`
	Code int    `json:"code,omitempty"`
}

type RequestMetric struct {
	ID            int64           `json:"id"`
	TurnRef       int64           `json:"turn_ref,omitempty"` // first observed attempt in this turn
	RetryOf       int64           `json:"retry_of,omitempty"`
	Issue         *TransportIssue `json:"issue,omitempty"`
	Provider      string          `json:"provider"`
	WindowID      int             `json:"window_id"`
	Generation    int             `json:"generation"`
	Transport     string          `json:"transport"`
	SentAt        int64           `json:"sent_at"`
	Bytes         int             `json:"bytes"`
	FullBytes     int             `json:"full_bytes"`
	Status        string          `json:"status"`
	DurationMS    int64           `json:"duration_ms"`
	Input         int             `json:"input"`
	Output        int             `json:"output"`
	Cached        *int            `json:"cached"`
	Retry         bool            `json:"retry"`
	Compact       bool            `json:"compact"`
	Prewarm       bool            `json:"prewarm,omitempty"`
	UsageReported bool            `json:"usage_reported,omitempty"`
	Requirements  *Assessment     `json:"requirements,omitempty"`
}
type UpstreamSessionProgress struct {
	SessionTotals
	Provider   string                    `json:"provider"`
	Generation int                       `json:"generation"`
	Policy     agentconfig.SessionPolicy `json:"policy"`
	Unknown    bool                      `json:"unknown"`
	Pending    int                       `json:"pending"`
	// Proposed calls waiting for their first observable return. A shortfall
	// against the policy is not evidence of a lost tool result.
	PendingPairs *int       `json:"pending_pairs,omitempty"`
	Uncertain    int        `json:"uncertain"`
	Reasons      []string   `json:"reasons,omitempty"`
	Requirements Assessment `json:"requirements"`
	Calls        *Allowance `json:"calls,omitempty"`
	Turns        *Allowance `json:"turns,omitempty"`
}

// Used includes unresolved reservations. Remaining is never a second
// admission gate: the authoritative check is inside the write transaction.
type Allowance struct {
	Used         int `json:"used"`
	Limit        int `json:"limit"`
	Remaining    int `json:"remaining"`
	UntilHandoff int `json:"until_handoff"`
}

func allowance(used int, limit, reserve *int) *Allowance {
	if limit == nil || *limit <= 0 {
		return nil
	}
	return &Allowance{Used: used, Limit: *limit, Remaining: max(0, *limit-used),
		UntilHandoff: max(0, *limit-agentconfig.PolicyInt(reserve)-used)}
}

type SessionMonitor struct {
	// ArchiveID distinguishes independent ledgers even if a local ID is reused.
	// It is not an upstream thread identifier or an access credential.
	ArchiveID      string                    `json:"archive_id,omitempty"`
	Revision       int64                     `json:"revision"`
	UpdatedAt      int64                     `json:"updated_at"`
	Scope          string                    `json:"scope"`
	Local          SessionTotals             `json:"local"`
	Current        UpstreamSessionProgress   `json:"current"`
	WindowID       int                       `json:"window_id"`
	Window         SentWindow                `json:"window"`
	InputRequestID int64                     `json:"input_request_id,omitempty"`
	MessageBytes   int                       `json:"message_bytes"`
	Attachments    *AttachmentStats          `json:"attachments,omitempty"`
	Largest        []MessageSize             `json:"largest"`
	Tools          []ToolMetric              `json:"tools"`
	Requests       []RequestMetric           `json:"requests"`
	RecentTurns    MonitorTurns              `json:"recent_turns,omitempty"`
	Rotations      []UpstreamSessionProgress `json:"rotations"`
}

// MonitorTurns is a read-time projection, not a second budget counter. Keys
// are first send IDs, unique across all providers and generations in a ledger.
type MonitorTurns map[int64]*MonitorTurn

type MonitorTurn struct {
	Sends            int             `json:"sends"`
	NoOutput         int             `json:"no_output"`
	Uncertain        int             `json:"uncertain"`
	ToolFailures     int             `json:"tool_failures"`
	Retries          int             `json:"retries"`
	CompletedRetries int             `json:"completed_retries"`
	Issues           int             `json:"issues"`
	LastIssueID      int64           `json:"last_issue_id,omitempty"`
	LastIssue        *TransportIssue `json:"last_issue,omitempty"`
}

// Add counts only observed evidence. A completed retry does not establish
// whether the whole turn recovered, nor whether a missing receipt failed.
func (turns MonitorTurns) Add(r RequestMetric, failedTools int) {
	if r.TurnRef <= 0 {
		return
	}
	t := turns[r.TurnRef]
	if t == nil {
		t = &MonitorTurn{}
		turns[r.TurnRef] = t
	}
	t.Sends++
	t.ToolFailures += failedTools
	switch r.Status {
	case "no_output":
		t.NoOutput++
	case "uncertain":
		t.Uncertain++
	}
	if r.Retry {
		t.Retries++
		if r.Status == "completed" {
			t.CompletedRetries++
		}
	}
	if r.Issue != nil {
		t.Issues++
		if r.ID > t.LastIssueID {
			t.LastIssueID, t.LastIssue = r.ID, r.Issue
		}
	}
}

// SummarizeRecentTurns covers the retained request and receipt tails only.
// Never populate this derived field in the persisted budgetBook.
func (m *SessionMonitor) SummarizeRecentTurns() {
	failed := make(map[int64]int)
	for _, tool := range m.Tools {
		if tool.RequestID > 0 && tool.Failed {
			failed[tool.RequestID]++
		}
	}
	m.RecentTurns = make(MonitorTurns)
	for _, r := range m.Requests {
		m.RecentTurns.Add(r, failed[r.ID])
	}
}

// Association keys are private to storage and never serialized in the API.
type threadState struct {
	UpstreamSessionProgress
	Thread     string                `json:"thread"`
	Window     int                   `json:"window"`
	Batches    map[string]bool       `json:"batches"`
	TurnRefs   map[string]int64      `json:"turn_refs,omitempty"`
	Proposed   map[string]string     `json:"proposed"`
	Returned   map[string]bool       `json:"returned,omitempty"`
	Receipts   map[string]ToolMetric `json:"receipts"`
	Pairs      map[string]bool       `json:"pairs"`
	PendingIDs map[int64]bool        `json:"pending_ids"`
}
type budgetBook struct {
	SessionMonitor
	Threads map[string]*threadState `json:"threads"`
	Retired map[string]bool         `json:"retired,omitempty"`
}

func decodeBook(data []byte) (budgetBook, error) {
	var b budgetBook
	if len(data) == 0 {
		b.Threads = make(map[string]*threadState)
		b.Scope = "client_sends"
		return b, nil
	}
	if json.Unmarshal(data, &b) != nil || b.Threads == nil || b.Revision < 1 {
		return b, errors.New("invalid upstream session ledger")
	}
	for _, v := range b.Threads {
		if v == nil || v.Generation < 1 || v.PendingIDs == nil || v.Receipts == nil || v.Pairs == nil || v.Batches == nil {
			return b, errors.New("incomplete upstream session ledger")
		}
	}
	return b, nil
}
func ReadMonitor(ctx context.Context, s BudgetStore, id string) (*SessionMonitor, error) {
	if s == nil || id == "" {
		return nil, nil
	}
	raw, err := s.BudgetData(ctx, id, nil)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	b, err := decodeBook(raw)
	if err != nil {
		return nil, err
	}
	b.SummarizeRecentTurns()
	return &b.SessionMonitor, nil
}
func (o budgetOwner) update(ctx context.Context, fn func(*budgetBook) error) error {
	if o.store == nil || o.session == "" {
		return fmt.Errorf("%w: missing durable session owner", ErrBudgetBlocked)
	}
	_, err := o.store.BudgetData(ctx, o.session, func(raw []byte) ([]byte, error) {
		b, err := decodeBook(raw)
		if err != nil {
			return nil, err
		}
		if b.ArchiveID == "" {
			b.ArchiveID = rand.Text()
		}
		b.Revision++
		b.UpdatedAt = time.Now().UnixMilli()
		if err := fn(&b); err != nil {
			return nil, err
		}
		return json.Marshal(b)
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBudgetBlocked, err)
	}
	return nil
}
func (b *budgetBook) publish(t *threadState) {
	t.Pending = len(t.PendingIDs)
	t.Reasons = t.reasons(false)
	if !t.Unknown {
		t.Calls = allowance(t.ModelAttempts, t.Policy.AutoCompactCallLimit, t.Policy.AutoCompactCallReserve)
		t.Turns = allowance(t.AssistantTurns, t.Policy.AutoCompactAssistantTurnLimit, t.Policy.AutoCompactAssistantTurnReserve)
	}
	if t.Requirements.Status == "" {
		t.Requirements.Status = "not_applicable"
		if t.Policy.SessionRequirements != nil {
			t.Requirements.Status = "unknown"
		}
	}
	b.Current = t.UpstreamSessionProgress
}
func (s UpstreamSessionProgress) reasons(compact bool) []string {
	if s.Unknown && s.Policy.HasHardLimit() {
		return []string{"session_usage_unknown"}
	}
	var out []string
	for _, d := range []struct {
		name           string
		used           int
		limit, reserve *int
	}{
		{"session_call_limit", s.ModelAttempts, s.Policy.AutoCompactCallLimit, s.Policy.AutoCompactCallReserve},
		{"session_assistant_turn_limit", s.AssistantTurns, s.Policy.AutoCompactAssistantTurnLimit, s.Policy.AutoCompactAssistantTurnReserve},
	} {
		limit := agentconfig.PolicyInt(d.limit)
		if limit <= 0 {
			continue
		}
		if !compact {
			limit -= agentconfig.PolicyInt(d.reserve)
		}
		if d.used >= limit {
			out = append(out, d.name)
		}
	}
	return out
}
