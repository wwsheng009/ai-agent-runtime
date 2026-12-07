package supervision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// Wake-related sentinel errors kept for hosts that distinguish a busy parent
// from a lost claim while handling direct delivery errors.
var (
	ErrWakeRateLimited    = errors.New("supervision: auto wake rate limit reached; notification kept durable")
	ErrWakeParentBusy     = errors.New("supervision: parent not runnable; wake kept pending")
	ErrWakeClaimFenceLost = errors.New("supervision: wake claim fencing token is no longer current")
)

// WakeBudgetMode and the event-kind constants remain part of the durable
// notification identity even though no wake row is persisted anymore.
type WakeBudgetMode string

const (
	WakeBudgetModeMemory  WakeBudgetMode = "memory"
	WakeBudgetModeDurable WakeBudgetMode = "durable"
)

const (
	WakeEventTerminal            = "terminal"
	WakeEventProgress            = "progress"
	WakeEventApproval            = "approval"
	WakeEventWaitFeedback        = "wait_feedback"
	WakeEventWaitFeedbackSilence = "wait_feedback_silence"
	WakeEventLifecycle           = "lifecycle"
)

// DeriveNotifyKey computes the stable notification idempotency key used by
// notification-producing paths and their tests.
func DeriveNotifyKey(turnID, obligationID, eventKind string, eventSeq int64) string {
	turnID = strings.TrimSpace(turnID)
	obligationID = strings.TrimSpace(obligationID)
	eventKind = strings.TrimSpace(eventKind)
	if turnID == "" && obligationID == "" {
		return ""
	}
	if eventKind == "" {
		eventKind = WakeEventLifecycle
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		turnID, obligationID, eventKind, strconv.FormatInt(eventSeq, 10),
	}, "|")))
	return "nk-" + hex.EncodeToString(sum[:12])
}

type WakeRequest struct {
	RootScopeID           string
	TargetParentSessionID string
	TargetParentTeamID    string
	WakeReason            string
	NotificationSeq       int64
	TurnID                string
	ParentTurnID          string
	ParentEpisodeID       string
	FinalizationPolicy    string
	SettlementID          string
	SettlementCohortID    string
	ObligationID          string
	EventKind             string
	EventSeq              int64
	NotifyKey             string
}

type WakeResult struct {
	WakeID     string `json:"wake_id,omitempty"`
	DedupKey   string `json:"dedup_key,omitempty"`
	Seq        int64  `json:"seq,omitempty"`
	NotifyKey  string `json:"notify_key,omitempty"`
	Suppressed bool   `json:"suppressed,omitempty"`
	Coalesced  bool   `json:"coalesced,omitempty"`
}

type WakeSchedulerConfig struct {
	WakeClaimStaleAfter      time.Duration
	DebounceWindow           time.Duration
	RateWindow               time.Duration
	MaxAutoWakePerWindow     int
	MaxApprovalWakePerWindow int
	MaxProgressWakePerWindow int
	BudgetMode               WakeBudgetMode
	HostCapabilities         func() *HostCapabilities
	Progress                 ProgressSource
	TurnHint                 TurnHintFunc
	EpisodeHint              func(ctx context.Context, parentSessionID, turnID string) string
	Obligations              ObligationSource
	ResumeBudget             ResumeBudget
}

type ParentRunnable func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool

// WakeScheduler is a deprecated placeholder kept only so legacy signatures
// compile while the wake subsystem is removed. It holds no state.
type WakeScheduler struct{}

func NewWakeScheduler(Store, WakeSchedulerConfig) *WakeScheduler { return &WakeScheduler{} }

const WakeClaimOwner = "wake_scheduler"

// WakeBudgetClass groups wake reasons for diagnostics and legacy configs.
type WakeBudgetClass string

const (
	WakeBudgetClassApproval WakeBudgetClass = "approval"
	WakeBudgetClassFailure  WakeBudgetClass = "failure"
	WakeBudgetClassOther    WakeBudgetClass = "other"
	WakeBudgetClassProgress WakeBudgetClass = "progress"
)

const (
	WakeReasonApprovalRequired = "approval_required"
	WakeReasonQuestionAsked    = "question_asked"
	WakeReasonExecutionFailed  = "execution_failed"
	WakeReasonExecutionTimeout = "execution_timeout"
	WakeReasonLifecycleFailed  = "lifecycle_failed"
	WakeReasonProgressCheck    = "progress_check"
)

func WakeReasonIsProgressCheck(reason string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(reason)), "progress")
}

func WakeBudgetClassOf(reason string) WakeBudgetClass {
	normalized := strings.ToLower(strings.TrimSpace(reason))
	if normalized == "" {
		return WakeBudgetClassOther
	}
	if WakeReasonIsProgressCheck(normalized) {
		return WakeBudgetClassProgress
	}
	if wakeReasonContainsAny(normalized,
		"approval", "approve", "question", "input_required", "permission", "authorize", "confirm",
	) {
		return WakeBudgetClassApproval
	}
	if wakeReasonContainsAny(normalized,
		"fail", "failure", "error", "timeout", "timed_out", "stalled", "stall", "lost", "unhealthy", "panic",
	) {
		return WakeBudgetClassFailure
	}
	return WakeBudgetClassOther
}

func (c WakeBudgetClass) Bounded() bool { return c != WakeBudgetClassApproval }

func wakeReasonContainsAny(reason string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(reason, needle) {
			return true
		}
	}
	return false
}

type WakeBudgetState struct {
	RootScopeID string          `json:"root_scope_id,omitempty"`
	BudgetClass WakeBudgetClass `json:"budget_class,omitempty"`
	Limit       int             `json:"limit,omitempty"`
	Used        int             `json:"used,omitempty"`
	Window      time.Duration   `json:"window,omitempty"`
	ResetAt     time.Time       `json:"reset_at,omitempty"`
	Unlimited   bool            `json:"unlimited,omitempty"`
}

const WakeReasonObligationSettled = "obligation_settled"

func LifecycleWakeScheduled(notification Notification) bool {
	return notification.Severity == SeverityCritical && notification.ActionRequired()
}

func settlementIdentity(record *subagentbatch.TurnSuspension, parkEpoch int64) string {
	if record == nil {
		return ""
	}
	turnID := strings.TrimSpace(record.TurnID)
	episodeID := strings.TrimSpace(record.EpisodeID)
	if turnID == "" || episodeID == "" || parkEpoch <= 0 {
		return ""
	}
	identity := turnID + ":" + episodeID + ":" + strconv.FormatInt(parkEpoch, 10)
	if record.SettlementEpoch > 0 {
		identity += ":e" + strconv.Itoa(record.SettlementEpoch)
	}
	return identity
}

const WakeReasonResultsConsumptionRetryPrefix = "turn_results_consumption_retry"

func ResultsConsumptionRetryWakeReason(turnID string, identity ...string) string {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return WakeReasonResultsConsumptionRetryPrefix
	}
	reason := WakeReasonResultsConsumptionRetryPrefix + ":" + turnID
	episodeID := ""
	settlementIdentity := ""
	if len(identity) > 0 {
		episodeID = strings.TrimSpace(identity[0])
	}
	if len(identity) > 1 {
		settlementIdentity = strings.TrimSpace(identity[1])
	}
	if episodeID != "" {
		reason += ":" + episodeID
	}
	if settlementIdentity != "" {
		sum := sha256.Sum256([]byte(settlementIdentity))
		reason += ":" + hex.EncodeToString(sum[:8])
	}
	return reason
}

func IsSettlementWakeReason(reason string) bool {
	return strings.EqualFold(strings.TrimSpace(reason), WakeReasonObligationSettled)
}

func IsResultsConsumptionRetryWake(reason string) bool {
	reason = strings.TrimSpace(reason)
	return strings.EqualFold(reason, WakeReasonResultsConsumptionRetryPrefix) ||
		strings.HasPrefix(strings.ToLower(reason), strings.ToLower(WakeReasonResultsConsumptionRetryPrefix)+":")
}

type AcceptedDeliveryError struct {
	Err         error
	RetryMarker bool
}

func (e *AcceptedDeliveryError) Error() string {
	if e == nil || e.Err == nil {
		return "supervision wake delivery accepted with post-acceptance failure"
	}
	return e.Err.Error()
}

func (e *AcceptedDeliveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func NewAcceptedDeliveryError(err error, retryMarker bool) error {
	return &AcceptedDeliveryError{Err: err, RetryMarker: retryMarker}
}

func AcceptedDelivery(err error) (*AcceptedDeliveryError, bool) {
	var accepted *AcceptedDeliveryError
	if errors.As(err, &accepted) {
		return accepted, true
	}
	return nil, false
}
