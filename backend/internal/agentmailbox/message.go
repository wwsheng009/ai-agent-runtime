package agentmailbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind is the delivery class of one child mailbox message.
type Kind string

const (
	KindProgress  Kind = "progress"
	KindAttention Kind = "attention"
	KindTerminal  Kind = "terminal"
)

// Status is the child-reported business status carried by one message.
type Status string

const (
	StatusRunning        Status = "running"
	StatusCompleted      Status = "completed"
	StatusFailed         Status = "failed"
	StatusCanceled       Status = "canceled"
	StatusTimedOut       Status = "timed_out"
	StatusNeedsAttention Status = "needs_attention"
)

const (
	ConsumerParent = "parent"
	ConsumerDebug  = "debug"
	ConsumerGate   = "gate"

	DefaultReadLimit = 100
	MaxReadLimit     = 1000

	DefaultMaxSummaryRunes      = 2048
	DefaultMaxResultBodyRunes   = 16 * 1024
	DefaultMaxSummaryBytes      = 4 * 1024
	DefaultMaxResultBodyBytes   = 16 * 1024
	DefaultMaxMessagesPerParent = 10000

	// DefaultWaitReadLimit keeps one subagent_wait result inside the model
	// window. A wait page is an acknowledgement boundary: advancing past more
	// messages than the parent actually received would silently drop reports.
	DefaultWaitReadLimit = 1
)

var (
	ErrInvalidKind       = errors.New("agentmailbox: invalid message kind")
	ErrInvalidStatus     = errors.New("agentmailbox: invalid status for message kind")
	ErrMessageIdentity   = errors.New("agentmailbox: parent session, task id and message id are required")
	ErrMessageConflict   = errors.New("agentmailbox: message id already exists with different content")
	ErrInvalidConsumer   = errors.New("agentmailbox: consumer is required")
	ErrAckBeyondHighMark = errors.New("agentmailbox: ack sequence is beyond the session high-water mark")
	ErrMailboxFull       = errors.New("agentmailbox: parent mailbox capacity reached")
	ErrMessageTooLarge   = errors.New("agentmailbox: message summary or result body exceeds the mailbox budget")
	ErrTerminalPayload   = errors.New("agentmailbox: terminal message must carry a summary, result reference, result body, or error class")
)

// Message is one immutable child report delivered to a parent mailbox.
// Seq is assigned by the store. All other fields are producer-owned.
type Message struct {
	MessageID       string `json:"message_id"`
	ParentSessionID string `json:"parent_session_id"`
	OriginTurnID    string `json:"origin_turn_id,omitempty"`
	// ExecutionGeneration is an internal fencing dimension for direct child
	// executions. Zero keeps compatibility with generic/batch reports and is
	// interpreted as generation one by the direct-terminal adapter. It is
	// deliberately omitted from model-facing JSON; durable stores use
	// marshalStoredMessage so the fencing value is retained on disk.
	ExecutionGeneration int64     `json:"-"`
	TaskID              string    `json:"task_id"`
	ChildID             string    `json:"child_id,omitempty"`
	DisplayName         string    `json:"display_name,omitempty"`
	Kind                Kind      `json:"kind"`
	Status              Status    `json:"status"`
	Summary             string    `json:"summary,omitempty"`
	ResultRef           string    `json:"result_ref,omitempty"`
	ResultBody          string    `json:"result_body,omitempty"`
	Partial             bool      `json:"partial,omitempty"`
	ErrorClass          string    `json:"error_class,omitempty"`
	Retryable           bool      `json:"retryable,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	Seq                 int64     `json:"seq"`
}

// storedMessage is the persistence wire format for a mailbox message. The
// execution generation is required for direct-terminal arbitration after a
// restart, but it is an internal fencing field and must not leak through the
// model-facing Message JSON used by wait/snapshot results.
type storedMessage struct {
	Message
	ExecutionGeneration int64 `json:"execution_generation,omitempty"`
}

func marshalStoredMessage(message Message) ([]byte, error) {
	return json.Marshal(storedMessage{
		Message:             message,
		ExecutionGeneration: message.ExecutionGeneration,
	})
}

func unmarshalStoredMessage(payload []byte) (Message, error) {
	var stored storedMessage
	if err := json.Unmarshal(payload, &stored); err != nil {
		return Message{}, err
	}
	stored.Message.ExecutionGeneration = stored.ExecutionGeneration
	return stored.Message, nil
}

// Normalize trims identifiers and applies stable defaults. It does not mutate
// the receiver and does not assign Seq.
func (m Message) Normalize() (Message, error) {
	m.MessageID = strings.TrimSpace(m.MessageID)
	m.ParentSessionID = strings.TrimSpace(m.ParentSessionID)
	m.OriginTurnID = strings.TrimSpace(m.OriginTurnID)
	m.TaskID = strings.TrimSpace(m.TaskID)
	m.ChildID = strings.TrimSpace(m.ChildID)
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	m.Kind = Kind(strings.ToLower(strings.TrimSpace(string(m.Kind))))
	m.Status = Status(strings.ToLower(strings.TrimSpace(string(m.Status))))
	m.Summary = strings.TrimSpace(m.Summary)
	m.ResultRef = strings.TrimSpace(m.ResultRef)
	m.ErrorClass = strings.TrimSpace(m.ErrorClass)
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	} else {
		m.CreatedAt = m.CreatedAt.UTC()
	}
	if err := m.Validate(); err != nil {
		return Message{}, err
	}
	return m, nil
}

// Validate checks the stable model-facing contract, including both rune and
// byte caps. The byte caps are the important bound for CJK and other
// multi-byte text: the model-visible window is measured in bytes.
func (m Message) Validate() error {
	if strings.TrimSpace(m.ParentSessionID) == "" || strings.TrimSpace(m.TaskID) == "" ||
		strings.TrimSpace(m.MessageID) == "" {
		return ErrMessageIdentity
	}
	switch m.Kind {
	case KindProgress:
		if m.Status != StatusRunning {
			return fmt.Errorf("%w: progress requires status %q", ErrInvalidStatus, StatusRunning)
		}
	case KindAttention:
		if m.Status != StatusNeedsAttention {
			return fmt.Errorf("%w: attention requires status %q", ErrInvalidStatus, StatusNeedsAttention)
		}
	case KindTerminal:
		switch m.Status {
		case StatusCompleted, StatusFailed, StatusCanceled, StatusTimedOut:
		default:
			return fmt.Errorf("%w: terminal does not accept status %q", ErrInvalidStatus, m.Status)
		}
		if m.Summary == "" && m.ResultRef == "" && m.ResultBody == "" && m.ErrorClass == "" {
			return ErrTerminalPayload
		}
	default:
		return fmt.Errorf("%w: %q", ErrInvalidKind, m.Kind)
	}
	if len([]rune(m.Summary)) > DefaultMaxSummaryRunes ||
		len([]rune(m.ResultBody)) > DefaultMaxResultBodyRunes ||
		len(m.Summary) > DefaultMaxSummaryBytes ||
		len(m.ResultBody) > DefaultMaxResultBodyBytes {
		return ErrMessageTooLarge
	}
	return nil
}

// ClipText bounds one model-visible text field without splitting a rune.
func ClipText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

// ClipTextBytes bounds one model-visible field by UTF-8 bytes. It never
// returns invalid UTF-8 and is intended for producers that already work with a
// rune budget but must also respect the mailbox byte cap.
func ClipTextBytes(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	if limit <= 3 {
		return boundUTF8Prefix(value, limit)
	}
	return boundUTF8Prefix(value, limit-3) + "..."
}

func boundUTF8Prefix(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.ValidString(value[:cut]) {
		cut--
	}
	return value[:cut]
}

// StableMessageID builds a deterministic idempotency key. executionVersion is
// internal and never rendered to the parent model.
func StableMessageID(taskID, childID string, executionVersion int64, kind Kind, status Status, resultVersion string) string {
	parts := []string{
		strings.TrimSpace(taskID),
		strings.TrimSpace(childID),
		fmt.Sprintf("%d", executionVersion),
		string(kind),
		string(status),
		strings.TrimSpace(resultVersion),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "msg_" + hex.EncodeToString(sum[:16])
}

// SameMessagePayload reports whether two normalized messages describe the same
// immutable report. Seq is store-assigned and intentionally ignored.
func SameMessagePayload(a, b Message) bool {
	return a.MessageID == b.MessageID &&
		a.ParentSessionID == b.ParentSessionID &&
		a.OriginTurnID == b.OriginTurnID &&
		effectiveExecutionGeneration(a) == effectiveExecutionGeneration(b) &&
		a.TaskID == b.TaskID &&
		a.ChildID == b.ChildID &&
		a.DisplayName == b.DisplayName &&
		a.Kind == b.Kind &&
		a.Status == b.Status &&
		a.Summary == b.Summary &&
		a.ResultRef == b.ResultRef &&
		a.ResultBody == b.ResultBody &&
		a.Partial == b.Partial &&
		a.ErrorClass == b.ErrorClass &&
		a.Retryable == b.Retryable
}

func effectiveExecutionGeneration(m Message) int64 {
	if m.ExecutionGeneration > 0 {
		return m.ExecutionGeneration
	}
	if m.Kind == KindTerminal && strings.TrimSpace(m.OriginTurnID) != "" {
		return 1
	}
	return 0
}

// ExecutionGenerationOf returns the fencing generation used by arbitration
// and coordination. Generic/batch messages remain generation zero; legacy
// direct terminal messages without the field are treated as generation one.
func ExecutionGenerationOf(m Message) int64 {
	return effectiveExecutionGeneration(m)
}
