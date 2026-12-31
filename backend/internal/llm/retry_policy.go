package llm

import (
	"context"
	"encoding/json"
	stderrs "errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

const (
	defaultLLMRetryBaseDelay  = 200 * time.Millisecond
	defaultLLMRetryMaxDelay   = 5 * time.Second
	defaultLLMRetryMultiplier = 2.0
	// defaultLLMRetryRandomization aligns the default backoff jitter with
	// codex-rs (codex-rs/codex-client/src/retry.rs backoff(): random_range
	// 0.9..1.1, i.e. ±10%). Randomized backoff avoids synchronized retry
	// storms against a shared upstream after an outage. Semantics: zero
	// (unset) uses this default; an explicit negative value disables jitter;
	// values > 1 are clamped to 1.
	defaultLLMRetryRandomization = 0.1
)

type retryDecision struct {
	Retryable   bool
	Delay       time.Duration
	BaseDelay   time.Duration
	Reason      string
	MaxAttempts int
	Multiplier  float64
}

// FailureDiagnostic is the vendor-neutral final disposition exposed to agent
// events and result contracts after provider retry handling has finished.
type FailureDiagnostic struct {
	ErrorCode  string `json:"error_code"`
	Retryable  bool   `json:"retryable"`
	NextAction string `json:"next_action"`
}

type RetryTuning struct {
	BaseDelay      time.Duration   `yaml:"baseDelay,omitempty" json:"baseDelay,omitempty"`
	MaxDelay       time.Duration   `yaml:"maxDelay,omitempty" json:"maxDelay,omitempty"`
	MaxElapsedTime time.Duration   `yaml:"maxElapsedTime,omitempty" json:"maxElapsedTime,omitempty"`
	Multiplier     float64         `yaml:"multiplier,omitempty" json:"multiplier,omitempty"`
	Randomization  float64         `yaml:"randomization,omitempty" json:"randomization,omitempty"`
	Schedule       []time.Duration `yaml:"schedule,omitempty" json:"schedule,omitempty"`
}

type RetryRule struct {
	Name              string                 `yaml:"name,omitempty" json:"name,omitempty"`
	Description       string                 `yaml:"description,omitempty" json:"description,omitempty"`
	Enabled           bool                   `yaml:"enabled" json:"enabled"`
	Action            RetryRuleAction        `yaml:"action,omitempty" json:"action,omitempty"`
	MaxRetries        int                    `yaml:"maxRetries,omitempty" json:"maxRetries,omitempty"`
	RetryDelay        time.Duration          `yaml:"retryDelay,omitempty" json:"retryDelay,omitempty"`
	BackoffMultiplier float64                `yaml:"backoffMultiplier,omitempty" json:"backoffMultiplier,omitempty"`
	Keyword           RetryKeywordMatcher    `yaml:"keyword,omitempty" json:"keyword,omitempty"`
	ErrorCode         RetryErrorCodeMatcher  `yaml:"errorCode,omitempty" json:"errorCode,omitempty"`
	StatusCode        RetryStatusCodeMatcher `yaml:"statusCode,omitempty" json:"statusCode,omitempty"`
}

// RetryRuleAction controls the generic policy outcome after a configured
// matcher succeeds. Provider/account semantics belong in adapter output or
// deployment configuration; the retry kernel only applies this disposition.
type RetryRuleAction string

const (
	RetryRuleActionRetry RetryRuleAction = "retry"
	RetryRuleActionStop  RetryRuleAction = "stop"
	// RetryRuleActionStripClientState 不是通用重试：它标记一种定向恢复——
	// 上游拒绝回放的加密推理内容时，剥离客户端推理回放状态后重试一次。
	// 该动作本身不把错误分类为可重试，避免同一份坏密文被反复重放。
	RetryRuleActionStripClientState RetryRuleAction = "strip_client_state"
)

type RetryKeywordMatcher struct {
	CaseSensitive bool     `yaml:"caseSensitive" json:"caseSensitive"`
	Values        []string `yaml:"values,omitempty" json:"values,omitempty"`
	Patterns      []string `yaml:"patterns,omitempty" json:"patterns,omitempty"`
}

type RetryErrorCodeMatcher struct {
	Codes   []string `yaml:"codes,omitempty" json:"codes,omitempty"`
	Pattern string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
}

type RetryStatusCodeMatcher struct {
	Codes []int  `yaml:"codes,omitempty" json:"codes,omitempty"`
	Range string `yaml:"range,omitempty" json:"range,omitempty"`
}

type retryPolicy struct {
	MaxAttempts          int
	DefaultMaxAttempts   int
	MaxTransportAttempts int
	// DefaultMaxTransportAttempts mirrors DefaultMaxAttempts for the
	// transport-level budget (connection / header-timeout failures).
	DefaultMaxTransportAttempts int
	BaseDelay                   time.Duration
	MaxDelay                    time.Duration
	MaxElapsedTime              time.Duration
	Multiplier                  float64
	Randomization               float64
	Schedule                    []time.Duration
	Rules                       []RetryRule
	// StripClientStateOnInvalidEncryptedContent enables the one-shot recovery
	// for HTTP 400 invalid_encrypted_content: rebuild the request without
	// replayed reasoning items and retry once.
	StripClientStateOnInvalidEncryptedContent bool
}

type retryExhaustedError struct {
	message string
	cause   error
	// retryAtNextLayer is reserved for a lower-level fast-fail guard. A
	// normal budget exhaustion remains terminal to avoid multiplying retry
	// budgets across nested loops.
	retryAtNextLayer bool
}

func (e *retryExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.message) != "" {
		return e.message
	}
	if e.cause != nil {
		return e.cause.Error()
	}
	return ""
}

func (e *retryExhaustedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

type retrySuppressedError struct {
	message string
	cause   error
}

func (e *retrySuppressedError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.message) != "" {
		return e.message
	}
	if e.cause != nil {
		return e.cause.Error()
	}
	return ""
}

func (e *retrySuppressedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

type streamEmissionState struct {
	emittedText      bool
	emittedReasoning bool
	emittedImage     bool
}

func (s *streamEmissionState) markText(content string) {
	if s == nil || content == "" {
		return
	}
	s.emittedText = true
}

func (s *streamEmissionState) markReasoning(content string) {
	if s == nil || content == "" {
		return
	}
	s.emittedReasoning = true
}

func (s *streamEmissionState) markImage(metadata map[string]interface{}) {
	if s == nil || len(metadata) == 0 {
		return
	}
	s.emittedImage = true
}

func (s *streamEmissionState) emittedAnything() bool {
	if s == nil {
		return false
	}
	// 只有真正发出了可见正文时才算“已经输出过内容”。
	// reasoning-only 片段不应阻止后续的空回复重试，
	// 否则会把“只吐了思考过程、但最终没有正文”的场景误判为已完成。
	return s.emittedText || s.emittedImage
}

func (c RetryTuning) normalized() RetryTuning {
	c.Schedule = normalizeRetrySchedule(c.Schedule)
	if c.BaseDelay <= 0 {
		if len(c.Schedule) > 0 {
			c.BaseDelay = c.Schedule[0]
		} else {
			c.BaseDelay = defaultLLMRetryBaseDelay
		}
	}
	if c.MaxDelay <= 0 {
		if len(c.Schedule) > 0 {
			c.MaxDelay = maxRetryScheduleDelay(c.Schedule)
		} else {
			c.MaxDelay = defaultLLMRetryMaxDelay
		}
	}
	if c.MaxDelay < c.BaseDelay {
		c.MaxDelay = c.BaseDelay
	}
	if c.Multiplier < 1 {
		c.Multiplier = defaultLLMRetryMultiplier
	}
	// Unset randomization (zero) defaults to codex-style ±10% jitter instead
	// of deterministic backoff. An explicit negative value stays the off
	// switch (mapped to 0 below); values in (0,1] are honored as-is.
	if c.Randomization == 0 {
		c.Randomization = defaultLLMRetryRandomization
	}
	if c.Randomization < 0 {
		c.Randomization = 0
	}
	if c.Randomization > 1 {
		c.Randomization = 1
	}
	return c
}

func normalizeRetrySchedule(schedule []time.Duration) []time.Duration {
	if len(schedule) == 0 {
		return nil
	}
	normalized := make([]time.Duration, 0, len(schedule))
	for _, delay := range schedule {
		if delay > 0 {
			normalized = append(normalized, delay)
		}
	}
	return normalized
}

func maxRetryScheduleDelay(schedule []time.Duration) time.Duration {
	var maximum time.Duration
	for _, delay := range schedule {
		if delay > maximum {
			maximum = delay
		}
	}
	return maximum
}

// retryAttemptsCeiling mirrors codex-rs MAX_REQUEST_MAX_RETRIES /
// MAX_STREAM_MAX_RETRIES (100): a sanity cap for positive retry budgets.
const retryAttemptsCeiling = 100

// maxConsecutiveFastFailHandoffs bounds how many consecutive outer-loop
// attempts may end in a provider fast-fail handoff before the runtime gives
// up. The inner loop fast-fails on its tight transport budget; without this
// guard the outer loop would keep spending its whole budget on the same dead
// upstream. Any non-handoff error (or a success) resets the streak.
const maxConsecutiveFastFailHandoffs = 3

// clampRetryAttempts caps a positive attempt budget at retryAttemptsCeiling.
// Non-positive budgets (-1 unlimited, 0 disabled) pass through unchanged.
func clampRetryAttempts(n int) int {
	if n > retryAttemptsCeiling {
		return retryAttemptsCeiling
	}
	return n
}

func newRuntimeRetryPolicy(maxRetries int, transportMaxRetries int, tuning RetryTuning, rules []RetryRule) retryPolicy {
	attempts := 0
	if maxRetries >= 0 {
		attempts = maxRetries + 1
	}
	if maxRetries >= 0 && attempts < 1 {
		attempts = 1
	}
	transportAttempts := 0
	if transportMaxRetries > 0 {
		transportAttempts = transportMaxRetries
	}
	tuning = tuning.normalized()
	rules = cloneRetryRules(rules)
	maxAttempts := maxRetryPolicyInt(attempts, maxRetryRuleAttempts(rules))
	if attempts == 0 {
		maxAttempts = 0
	}
	return retryPolicy{
		MaxAttempts:                 clampRetryAttempts(maxAttempts),
		DefaultMaxAttempts:          clampRetryAttempts(attempts),
		MaxTransportAttempts:        clampRetryAttempts(transportAttempts),
		DefaultMaxTransportAttempts: clampRetryAttempts(transportAttempts),
		BaseDelay:                   tuning.BaseDelay,
		MaxDelay:                    tuning.MaxDelay,
		MaxElapsedTime:              tuning.MaxElapsedTime,
		Multiplier:                  tuning.Multiplier,
		Randomization:               tuning.Randomization,
		Schedule:                    append([]time.Duration(nil), tuning.Schedule...),
		Rules:                       rules,
		StripClientStateOnInvalidEncryptedContent: retryRulesStripClientState(rules),
	}
}

func newProviderRetryPolicy(maxRetries int, transportMaxRetries int, tuning RetryTuning, rules []RetryRule) retryPolicy {
	attempts := maxRetries
	if maxRetries == 0 {
		attempts = 1
	} else if maxRetries < 0 {
		attempts = 0
	}
	transportAttempts := 0
	if transportMaxRetries > 0 {
		transportAttempts = transportMaxRetries
	}
	tuning = tuning.normalized()
	rules = cloneRetryRules(rules)
	maxAttempts := maxRetryPolicyInt(attempts, maxRetryRuleAttempts(rules))
	if attempts == 0 {
		maxAttempts = 0
	}
	return retryPolicy{
		MaxAttempts:                 clampRetryAttempts(maxAttempts),
		DefaultMaxAttempts:          clampRetryAttempts(attempts),
		MaxTransportAttempts:        clampRetryAttempts(transportAttempts),
		DefaultMaxTransportAttempts: clampRetryAttempts(transportAttempts),
		BaseDelay:                   tuning.BaseDelay,
		MaxDelay:                    tuning.MaxDelay,
		MaxElapsedTime:              tuning.MaxElapsedTime,
		Multiplier:                  tuning.Multiplier,
		Randomization:               tuning.Randomization,
		Schedule:                    append([]time.Duration(nil), tuning.Schedule...),
		Rules:                       rules,
		StripClientStateOnInvalidEncryptedContent: retryRulesStripClientState(rules),
	}
}

func (p retryPolicy) decisionForError(err error) retryDecision {
	return classifyRetryableLLMErrorWithRules(err, p.Rules)
}

// decisionForRetry is the execution-time counterpart of decisionForError.
//
// A provider may have its own retry loop nested below the runtime (for
// example, ProviderWrapper's transport/business loop). When a lower-level
// fast-fail guard ends that loop, it marks the exhaustion for handoff so the
// caller's outer retry loop gets a chance to make a fresh request. A normal
// budget exhaustion remains terminal, preventing nested loops from multiplying
// requests. The outer retry rounds are bounded by the caller's consecutive
// handoff guard (maxConsecutiveFastFailHandoffs), which stops an unlimited
// outer loop after a few fast-fail rounds instead of spinning forever.
// Reclassification is for execution only; DiagnoseFailure continues to use
// decisionForError and therefore still reports an exhausted error as
// non-retryable after all layers finish.
func (p retryPolicy) decisionForRetry(err error) retryDecision {
	if ReplayBlocked(err) {
		return retryDecision{Reason: "replay_blocked"}
	}
	decision := p.decisionForError(err)
	if decision.Reason != "retry_exhausted" {
		return decision
	}
	// A suppressed error means that a streaming response already emitted
	// user-visible data. Even if its cause contains a lower-level handoff
	// marker, replaying the request would duplicate that output.
	var suppressedErr *retrySuppressedError
	if stderrs.As(err, &suppressedErr) {
		return decision
	}

	// Follow the exhaustion chain defensively. In normal operation there is
	// only one marker, but a GatewayClient can wrap a provider's marked error
	// in its own ordinary exhaustion error before the runtime sees it.
	current := err
	for depth := 0; depth < 16; depth++ {
		var exhaustedErr *retryExhaustedError
		if !stderrs.As(current, &exhaustedErr) || exhaustedErr == nil ||
			exhaustedErr.cause == nil {
			return decision
		}

		if exhaustedErr.retryAtNextLayer {
			causeDecision := p.decisionForError(exhaustedErr.cause)
			if causeDecision.Reason != "retry_exhausted" {
				if causeDecision.Retryable {
					return causeDecision
				}
				return decision
			}
		}
		current = exhaustedErr.cause
	}

	return decision
}

func (p retryPolicy) maxAttemptsForDecision(decision retryDecision) int {
	if decision.MaxAttempts > 0 {
		return clampRetryAttempts(decision.MaxAttempts)
	}
	if p.DefaultMaxAttempts > 0 {
		return p.DefaultMaxAttempts
	}
	return p.MaxAttempts
}

func (p retryPolicy) initialMaxAttempts() int {
	return p.maxAttemptsForDecision(retryDecision{})
}

func applyRequestRetryPolicy(policy retryPolicy, metadata map[string]interface{}) retryPolicy {
	if !metadataBool(metadata[MetadataKeyDisableRetries]) {
		return policy
	}
	policy.MaxAttempts = 1
	policy.DefaultMaxAttempts = 1
	policy.MaxTransportAttempts = 1
	policy.DefaultMaxTransportAttempts = 1
	policy.Rules = nil
	// 显式关闭重试时，一次性恢复也必须停用：否则它会在用户要求"不重试"的
	// 请求上多发一次上游调用。
	policy.StripClientStateOnInvalidEncryptedContent = false
	return policy
}

func retryAttemptAllowed(maxAttempts int, attempt int) bool {
	return attempt > 0 && (maxAttempts <= 0 || attempt <= maxAttempts)
}

// transportAttemptAllowed reports whether another attempt may start under the
// transport-level budget. A non-positive budget means the budget is not
// enabled (legacy behavior: the business-level budget governs).
func transportAttemptAllowed(maxTransportAttempts int, transportAttempts int) bool {
	return maxTransportAttempts <= 0 || transportAttempts < maxTransportAttempts
}

// isTransportBudgetError classifies an error as a transport-layer failure for
// the two-tier retry budget: raw connection / header-timeout / TLS errors,
// excluding provider HTTP status errors (429/5xx -> business budget) and
// business-level errors (quota, context-window, ...).
func isTransportBudgetError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *providerHTTPError
	if stderrs.As(err, &httpErr) {
		return false
	}
	return isRetryableTransportError(err, strings.ToLower(err.Error()))
}

func (p retryPolicy) delayForDecision(attempt int, decision retryDecision) time.Duration {
	if decision.Delay > 0 && len(p.Schedule) == 0 {
		return capServerHintDelay(p.MaxDelay, decision.Delay)
	}
	delay := time.Duration(0)
	if len(p.Schedule) > 0 && decision.BaseDelay <= 0 && decision.Multiplier < 1 {
		delay = retryScheduleDelay(p.Schedule, attempt)
	} else {
		baseDelay := p.BaseDelay
		if decision.BaseDelay > 0 {
			baseDelay = decision.BaseDelay
		}
		multiplier := p.Multiplier
		if decision.Multiplier >= 1 {
			multiplier = decision.Multiplier
		}
		delay = nextRetryDelay(baseDelay, multiplier, attempt, p.MaxDelay)
	}
	delay = p.randomizeDelay(delay)
	if decision.Delay > delay {
		delay = capServerHintDelay(p.MaxDelay, decision.Delay)
	}
	// Degenerate-output retries (reasoning-only / empty reply) are a fresh
	// sampling attempt, not upstream congestion: the next draw is what
	// recovers, so a long backoff only stretches the stall. Observed in the
	// wild: 30s -> 60s backoff turned a single retry chain into 6+ minutes of
	// wall clock while every attempt returned the same degenerate sample.
	if isDegenerateOutputRetryReason(decision.Reason) && delay > degenerateOutputRetryMaxDelay {
		return degenerateOutputRetryMaxDelay
	}
	return delay
}

// degenerateOutputRetryMaxDelay caps the backoff of retry reasons whose cause
// is the sampled response itself rather than the transport or the upstream.
const degenerateOutputRetryMaxDelay = 2 * time.Second

// isDegenerateOutputRetryReason reports whether a retry reason is a degenerate
// model output (reasoning only / nothing substantive / a tool call cut off
// mid-markup / tool arguments that are not a JSON object) that is resolved by
// sampling again rather than by backing off. truncated_tool_call and
// invalid_tool_arguments belong here because the retry reuses the same prompt:
// the next sample is what recovers (with invalid_tool_arguments the completion
// budget is widened when the arguments were cut off), so the 2s cap applies
// instead of the full exponential backoff.
func isDegenerateOutputRetryReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "empty_reply", "reasoning_only_empty_reply", "truncated_tool_call", "invalid_tool_arguments":
		return true
	default:
		return false
	}
}

// capServerHintDelay 限制服务端 Retry-After 类提示延迟的上限，防止上游
// 返回异常巨大的等待时间（如月度限额 Reset 需要 1 天）时请求挂死数小时，
// 让请求在 MaxDelay 预算内快速失败并回报错误。
func capServerHintDelay(max time.Duration, hint time.Duration) time.Duration {
	if max > 0 && hint > max {
		return max
	}
	return hint
}

func retryScheduleDelay(schedule []time.Duration, attempt int) time.Duration {
	if len(schedule) == 0 {
		return 0
	}
	if attempt < 1 {
		attempt = 1
	}
	index := attempt - 1
	if index >= len(schedule) {
		index = len(schedule) - 1
	}
	return schedule[index]
}

var retryPolicyRandomFloat64 = rand.Float64

func nextRetryDelay(base time.Duration, multiplier float64, attempt int, max time.Duration) time.Duration {
	if base <= 0 {
		base = defaultLLMRetryBaseDelay
	}
	if multiplier < 1 {
		multiplier = defaultLLMRetryMultiplier
	}
	if attempt < 1 {
		attempt = 1
	}

	delay := time.Duration(float64(base) * math.Pow(multiplier, float64(attempt-1)))
	if delay <= 0 {
		delay = base
	}
	if max > 0 && delay > max {
		return max
	}
	return delay
}

func (p retryPolicy) randomizeDelay(delay time.Duration) time.Duration {
	if delay <= 0 || p.Randomization <= 0 {
		return delay
	}
	factor := 1 + ((retryPolicyRandomFloat64()*2 - 1) * p.Randomization)
	if factor < 0 {
		factor = 0
	}
	randomized := time.Duration(float64(delay) * factor)
	if p.MaxDelay > 0 && randomized > p.MaxDelay {
		return p.MaxDelay
	}
	return randomized
}

func (p retryPolicy) canRetryAfter(startedAt time.Time, now time.Time, delay time.Duration) bool {
	if p.MaxElapsedTime <= 0 {
		return true
	}
	if startedAt.IsZero() {
		return delay <= p.MaxElapsedTime
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Sub(startedAt)+delay <= p.MaxElapsedTime
}

func waitRetryDelay(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func markRetryExhausted(prefix string, attempts int, err error) error {
	if err == nil || attempts <= 1 {
		return err
	}
	message := strings.TrimSpace(prefix)
	if message == "" {
		message = "all retry attempts failed"
	}
	return &retryExhaustedError{
		message: fmt.Sprintf("%s: %v", message, err),
		cause:   err,
	}
}

// markRetryExhaustedForNextLayer preserves the terminal diagnostic semantics
// of retryExhaustedError while explicitly handing a lower-level exhaustion to
// an enclosing retry loop.  This is used when a fast-fail guard (rather than
// the configured business budget) ends a provider attempt.
func markRetryExhaustedForNextLayer(prefix string, attempts int, err error) error {
	exhausted := markRetryExhausted(prefix, attempts, err)
	exhaustedErr, ok := exhausted.(*retryExhaustedError)
	if !ok || exhaustedErr == nil {
		return exhausted
	}
	exhaustedErr.retryAtNextLayer = true
	return exhaustedErr
}

// isNextLayerHandoffError reports whether err is a lower-level exhaustion that
// was explicitly handed to the enclosing retry loop (retryAtNextLayer=true).
// Such handoffs are bounded by the enclosing loop's own consecutive-handoff
// guard and may legitimately be answered by a different provider/key, so they
// are excluded from the degenerate-reply streak bound.
func isNextLayerHandoffError(err error) bool {
	if err == nil {
		return false
	}
	var exhaustedErr *retryExhaustedError
	return stderrs.As(err, &exhaustedErr) && exhaustedErr != nil && exhaustedErr.retryAtNextLayer
}

func suppressRetry(err error) error {
	if err == nil {
		return nil
	}
	return &retrySuppressedError{
		message: err.Error(),
		cause:   err,
	}
}

// mustSuppressRetryAfterEmission reports whether a streamed response that
// already emitted user-visible content must stay suppressed instead of being
// replayed through the retry loop.
//
// Partial-output replay policy (2026-08-31): transient causes — SSE stream
// EOF, connection reset, idle timeout, 5xx/429, stream interruption, empty
// reply — keep retrying even when partial text was already emitted. The retry
// regenerates the full response and duplicated partial output is accepted;
// callers publish a partial_output marker on the llm.retry event so the UI
// can annotate the replay. Only non-retryable failures keep the historical
// no-replay guarantee: quota exhaustion, deterministic request errors,
// content filter, malformed tool calls, user cancellation, and errors that
// already exhausted an enclosing retry budget.
func mustSuppressRetryAfterEmission(err error) bool {
	if err == nil {
		return false
	}
	return !classifyRetryableLLMError(err).Retryable
}

// partialOutputError marks an error raised by a streaming attempt that already
// emitted user-visible content. The wrapper is transparent to classification
// (Error/Unwrap delegate to the cause); it exists so enclosing retry loops can
// annotate their llm.retry events with partial_output.
type partialOutputError struct {
	cause error
}

func (e *partialOutputError) Error() string {
	if e == nil || e.cause == nil {
		return ""
	}
	return e.cause.Error()
}

func (e *partialOutputError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// withPartialOutputMarker wraps err so enclosing retry loops can detect that
// the failed attempt already emitted user-visible content.
func withPartialOutputMarker(err error) error {
	if err == nil {
		return nil
	}
	var partialErr *partialOutputError
	if stderrs.As(err, &partialErr) {
		return err
	}
	return &partialOutputError{cause: err}
}

// errHasPartialOutput reports whether err was raised by a streaming attempt
// that already emitted user-visible content.
func errHasPartialOutput(err error) bool {
	if err == nil {
		return false
	}
	var partialErr *partialOutputError
	return stderrs.As(err, &partialErr)
}

var retryAfterPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:retry[- ]after|try again in)\s*([0-9]+(?:\.[0-9]+)?)\s*(ms|milliseconds?|s|sec|secs|seconds?|m|min|mins|minutes?)`),
	regexp.MustCompile(`(?i)(?:retry[- ]after|try again in)\s*([0-9]+(?:\.[0-9]+)?)`),
	regexp.MustCompile(`(?i)please\s+try\s+again\s+in\s*([0-9]+(?:\.[0-9]+)?)\s*(ms|milliseconds?|s|sec|secs|seconds?|m|min|mins|minutes?)`),
}

func parseRetryAfterFromMessage(msg string) (time.Duration, bool) {
	for _, pattern := range retryAfterPatterns {
		matches := pattern.FindStringSubmatch(msg)
		if len(matches) < 2 {
			continue
		}
		unit := ""
		if len(matches) >= 3 {
			unit = matches[2]
		}
		if duration, ok := parseRetryAfterDuration(matches[1], unit); ok {
			return duration, true
		}
	}
	return 0, false
}

func parseRetryAfterDuration(rawValue string, rawUnit string) (time.Duration, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(rawValue), 64)
	if err != nil || value <= 0 {
		return 0, false
	}

	switch strings.ToLower(strings.TrimSpace(rawUnit)) {
	case "", "s", "sec", "secs", "second", "seconds":
		return time.Duration(value * float64(time.Second)), true
	case "ms", "millisecond", "milliseconds":
		return time.Duration(value * float64(time.Millisecond)), true
	case "m", "min", "mins", "minute", "minutes":
		return time.Duration(value * float64(time.Minute)), true
	default:
		return 0, false
	}
}

type retryErrorCoder interface {
	RetryErrorCode() string
}

type retryDelayHinter interface {
	RetryAfterDelay() time.Duration
}

func classifyRetryableLLMError(err error) retryDecision {
	return classifyRetryableLLMErrorWithRules(err, nil)
}

// ClassifyFailureCode exposes a stable, vendor-neutral failure taxonomy for
// runtime events and result contracts. Provider-specific meanings remain in
// adapter RetryErrorCode values and configurable retry rules.
func ClassifyFailureCode(err error) string {
	return classifyLLMFailureCode(err, classifyRetryableLLMError(err))
}

// IsTruncatedToolCallError reports whether err belongs to the aggregated-response
// truncation class (retry reason truncated_tool_call): the completion budget cut
// a tool call off, so the whole response was discarded by the aggregate
// validator before it could reach the caller. The budget-bound signal therefore
// only lives in the error object, and the agent loop uses this predicate to
// apply the same one-shot max_tokens escalation it applies on the success path
// (shouldEscalateTruncatedToolCallBudget). The wrap chain is walked because the
// runtime's terminal retryExhaustedError swallows the inner classification.
func IsTruncatedToolCallError(err error) bool {
	for candidate := err; candidate != nil; candidate = stderrs.Unwrap(candidate) {
		if classifyRetryableLLMError(candidate).Reason == "truncated_tool_call" {
			return true
		}
	}
	return false
}

// IsEmptyReplyError reports whether err belongs to the empty_reply class: the
// aggregate validator discarded a response that carried no content, no tool
// calls and no reasoning at all. reasoning_only_empty_reply and
// truncated_tool_call are classified before it, so reaching this class implies
// the failed attempt rendered nothing user-visible. Unlike the other degenerate
// classes it is not budget-bound (isOutputBudgetEscalationReason excludes it),
// so widening max_tokens is not a recovery lever and a fresh bounded replay is
// what remains. The wrap chain is walked because the runtime's terminal
// retryExhaustedError swallows the inner classification.
func IsEmptyReplyError(err error) bool {
	for candidate := err; candidate != nil; candidate = stderrs.Unwrap(candidate) {
		if classifyRetryableLLMError(candidate).Reason == "empty_reply" {
			return true
		}
	}
	return false
}

// IsReasoningOnlyReplyError reports whether err belongs to the
// reasoning_only_empty_reply class: the provider returned a non-empty reasoning
// (思维链) but no visible content and no tool call at all.
//
// 与 IsEmptyReplyError 的区别是这里**有** reasoning：对用户而言两者同样"没有
// 任何实质输出"，因为 streamEmissionState.emittedAnything 只统计正文与图片
// （reasoning 明确不计入），所以上层可以安全地用反馈回注 / 有界重跑恢复，
// 而不会重复展示半截输出。wrap 链要逐层判定：runtime 的
// retryExhaustedError 会吞掉内层分类。
func IsReasoningOnlyReplyError(err error) bool {
	for candidate := err; candidate != nil; candidate = stderrs.Unwrap(candidate) {
		if classifyRetryableLLMError(candidate).Reason == "reasoning_only_empty_reply" {
			return true
		}
	}
	return false
}

// ReasoningOnlyReplyFinishReason extracts the finish_reason evidence recorded on
// a reasoning-only failure ("" when the producing layer had none).
//
// 调用方用它区分两种根因：正常 stop（模型自认为已经答完，同样的 prompt 重放
// 只会抽到同一个退化样本）与 length/budget 截断（扩大 max_tokens 才是杠杆）。
func ReasoningOnlyReplyFinishReason(err error) string {
	for candidate := err; candidate != nil; candidate = stderrs.Unwrap(candidate) {
		if typed, ok := candidate.(*reasoningOnlyEmptyReplyError); ok {
			return strings.TrimSpace(typed.finishReason)
		}
	}
	// 流式聚合错误由 fmt.Errorf 构造（没有类型可断言），只能从取证后缀还原。
	return finishReasonFromErrorMessage(err)
}

// finishReasonFromErrorMessage parses the "finish_reason=<value>" forensics
// suffix that reasoning-only errors carry in their message text.
func finishReasonFromErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	const marker = "finish_reason="
	text := err.Error()
	index := strings.Index(text, marker)
	if index < 0 {
		return ""
	}
	value := text[index+len(marker):]
	if end := strings.IndexAny(value, ":,; \t\r\n"); end >= 0 {
		value = value[:end]
	}
	return strings.TrimSpace(value)
}

// isNormalStopFinishReason reports whether a provider finish reason describes a
// deliberate model stop rather than an exhausted/truncated completion budget.
// 只有显式的正常停止值才返回 true：未知/空值必须保持旧行为，避免把"没有取证"
// 误判成"模型已答完"。
func isNormalStopFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "stop", "end_turn", "eos", "stop_sequence", "completed":
		return true
	default:
		return false
	}
}

// isReasoningOnlyEmptyReplyRetryable reports whether a reasoning-only reply is
// worth re-sampling *inside the provider retry loop*.
//
// 正常 stop 的 reasoning-only 是"模型认为已经答完"：同一条 prompt 重放大概率
// 抽到同一个退化样本，只会把 attempt 预算烧在相同请求上（线上事故里连续 3 次
// 退化后直接终态报错）。这类失败必须交回 agent loop，由反馈回注改变 prompt 后
// 再请求，所以这里返回 false。length 型保留可重试：扩大 max_tokens 是真实杠杆
// （配合 escalateOutputBudgetForDegenerateReply 的 8k→16k→32k→64k）。
// 没有 finish_reason 取证（旧路径、聚合层未记录）时按可重试处理，保持既有行为。
func isReasoningOnlyEmptyReplyRetryable(err error) bool {
	reason := ReasoningOnlyReplyFinishReason(err)
	if reason == "" {
		return true
	}
	return !isNormalStopFinishReason(reason)
}

// isReasoningOnlyStopReply reports whether err is a reasoning-only failure whose
// finish_reason is a deliberate normal stop. These must not be re-sampled
// identically by the provider inner loop: the model already considered the turn
// finished, so the same prompt reproduces the same degenerate sample. The
// recovery lever is a changed prompt (agent-loop feedback re-prompt), not
// another attempt.
func isReasoningOnlyStopReply(err error) bool {
	return IsReasoningOnlyReplyError(err) && !isReasoningOnlyEmptyReplyRetryable(err)
}

// DiagnoseFailure classifies an LLM failure and explains the safe recovery
// action. Retryable describes whether a fresh bounded attempt can help; it is
// false after retry exhaustion and for account, permission, and request errors.
//
// When the error is a retry-exhaustion wrapper whose underlying cause is itself
// a transient, retryable failure (5xx, transport, stream interruption, system
// resource pressure, rate limit), the diagnostic reports Retryable=true so
// session-level recovery (goal auto-continuation, provider failover, next user
// turn) keeps trying with a fresh bounded attempt instead of requiring a manual
// continue.  classifyLLMFailureCode already mirrors this: it unwraps exhaustion
// to restore the vendor-neutral error code (e.g. UPSTREAM_UNAVAILABLE).
// retrySuppressedError (content already emitted) and deterministic causes
// (quota, invalid request, content filter, user cancel) stay terminal.
func DiagnoseFailure(err error) FailureDiagnostic {
	decision := classifyRetryableLLMError(err)
	code := classifyLLMFailureCode(err, decision)

	if !decision.Retryable {
		if cause := exhaustionCause(err); cause != nil {
			if causeDecision := classifyRetryableLLMError(cause); causeDecision.Retryable {
				decision = causeDecision
			}
		}
	}

	nextAction := llmFailureNextAction(code, decision)
	if isMissingToolOutputError(err) {
		nextAction = "Repair the tool-call history by adding the matching tool output, then start a new request; do not retry the unchanged request."
	}
	if code == "PERMISSION_DENIED" {
		if isCredentialExpiredError(err) {
			nextAction = "Replace or refresh the expired provider credential, then retry; do not retry with the same credential."
		} else if route, ok := webSocketHandshakeForbiddenRoute(err); ok {
			nextAction = webSocketHandshakeForbiddenAction(route)
		}
	}
	return FailureDiagnostic{
		ErrorCode:  code,
		Retryable:  decision.Retryable,
		NextAction: nextAction,
	}
}

func webSocketHandshakeForbiddenRoute(err error) (httpclient.ProxyRoute, bool) {
	var outcome *AttemptOutcome
	if !stderrs.As(err, &outcome) || outcome == nil || outcome.Stage != "handshake" || outcome.Status != http.StatusForbidden {
		return "", false
	}
	return outcome.ProxyRoute.Safe(), true
}

// webSocketHandshakeForbiddenAction names the proxy path that was actually
// selected before suggesting credential fixes. A 403 during Upgrade can come
// from a proxy, egress filter or gateway long before model authorization.
func webSocketHandshakeForbiddenAction(route httpclient.ProxyRoute) string {
	var routing string
	switch route.Safe() {
	case httpclient.ProxyDirect:
		routing = "The request connected direct without using a proxy; confirm whether this provider requires a proxy, then check the egress IP, region restrictions, and gateway WebSocket policy"
	case httpclient.ProxyBypass:
		routing = "NO_PROXY or a configured bypass rule skipped the proxy; confirm that the bypass is intended, then check the egress IP, region restrictions, and gateway WebSocket policy"
	case httpclient.ProxyExplicit:
		routing = "The request used the configured proxy; check that proxy's egress IP, region restrictions, and WebSocket Upgrade policy"
	case httpclient.ProxyEnvironment:
		routing = "The request used the environment proxy; check that proxy's egress IP, region restrictions, and WebSocket Upgrade policy"
	case httpclient.ProxyInherited:
		routing = "The request used the transport proxy; check that proxy's egress IP, region restrictions, and WebSocket Upgrade policy"
	default:
		routing = "The effective proxy route is unknown; verify which route the request actually used, then check the egress IP, region restrictions, and gateway WebSocket policy"
	}
	return routing + ". HTTP 403 rejected the WebSocket Upgrade handshake before model generation. Also verify provider credentials, model access, and account permissions. Retry with /retry after fixing the connection."
}

// exhaustionCause unwraps retryExhaustedError chains to the underlying failure
// cause.  It returns nil when err is not an exhaustion marker or the chain
// contains a retrySuppressedError (which must remain terminal: visible content
// was already emitted and retrying would duplicate output).
func exhaustionCause(err error) error {
	if err == nil {
		return nil
	}
	var suppressed *retrySuppressedError
	if stderrs.As(err, &suppressed) {
		return nil
	}
	var exhausted *retryExhaustedError
	if !stderrs.As(err, &exhausted) || exhausted == nil {
		return nil
	}
	cause := exhausted.cause
	for cause != nil {
		var nested *retryExhaustedError
		if !stderrs.As(cause, &nested) || nested == nil {
			break
		}
		cause = nested.cause
	}
	return cause
}

// isResponseHeaderTimeoutError reports whether err is the HTTP client's
// response-header wait timeout ("net/http: timeout awaiting response
// headers", also surfaced as http2errTimeout once the request bytes have been
// sent). It fires when the upstream accepted the connection and the request
// but never returns response headers — the hung-upstream signature. String
// matching is deliberate: the error is wrapped by *url.Error with no stable
// exported sentinel, and the message is identical across HTTP/1.1 and HTTP/2.
func isResponseHeaderTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "timeout awaiting response headers")
}

// trackHeaderTimeoutStreak advances the hung-upstream streak and reports when
// the retry loop must abort. A response-header timeout increments the streak;
// any other error (or any received response, via the caller clearing on
// resp != nil) resets it. Two consecutive increments mean the upstream
// accepted connections/requests twice without ever returning headers, so
// further attempts would just burn another ResponseHeaderTimeout each.
func trackHeaderTimeoutStreak(consecutive *int, err error) (abort bool) {
	if isResponseHeaderTimeoutError(err) {
		*consecutive++
		return *consecutive >= 2
	}
	*consecutive = 0
	return false
}

func classifyLLMFailureCode(err error, decision retryDecision) string {
	if err == nil {
		return ""
	}
	if stderrs.Is(err, context.Canceled) {
		return "USER_CANCELLED"
	}
	var attempt *AttemptOutcome
	if stderrs.As(err, &attempt) && attempt.Code == "queue_overflow" {
		return "LOCAL_STREAM_QUEUE_OVERFLOW"
	}
	if code := historyRejectionCode(err); code != "" {
		return code
	}
	if IsContextWindowError(err) {
		return "CONTEXT_BUDGET_EXCEEDED"
	}
	if isQuotaExhaustionError(err) {
		return "UPSTREAM_QUOTA_EXHAUSTED"
	}
	if isCredentialExpiredError(err) {
		return "PERMISSION_DENIED"
	}
	// 报文里的瞬时故障信号优先于裸状态码：网关可能把 "bad gateway" /
	// "service unavailable" / 连接中断包在 400/404 里。若按状态码上报成
	// UPSTREAM_INVALID_REQUEST，next_action 会退化为误导性的
	// "Correct the provider request or unsupported parameters"。
	if decision.Retryable && (decision.Reason == "transient_stream_or_server" || decision.Reason == "transport") {
		return "UPSTREAM_UNAVAILABLE"
	}
	if statusCode, ok := providerCallHTTPStatus(err); ok {
		switch {
		case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
			return "PERMISSION_DENIED"
		case statusCode == http.StatusBadRequest:
			return "UPSTREAM_INVALID_REQUEST"
		case statusCode >= 500:
			return "UPSTREAM_UNAVAILABLE"
		}
	}
	switch decision.Reason {
	case "rate_limit", "http_429":
		return "UPSTREAM_RATE_LIMITED"
	case "stream_interrupted", "transient_stream_or_server", "empty_reply", "reasoning_only_empty_reply":
		return "STREAM_INTERRUPTED"
	case "insufficient_system_resource":
		return "UPSTREAM_UNAVAILABLE"
	case "malformed_tool_call", "truncated_tool_call", "invalid_tool_arguments":
		// 工具调用标记被 completion 预算截断、或参数不是合法 JSON 对象，都
		// 属于响应完整性问题，不是请求参数错误。这些 reason 现在都是可重试
		// 的（见 classifyRetryableLLMErrorWithRules），错误码必须落在
		// UPSTREAM_INVALID_RESPONSE，否则 next_action 会退化成误导性的
		// "Correct the provider request or unsupported parameters"。
		return "UPSTREAM_INVALID_RESPONSE"
	case "content_filter":
		return "CONTENT_FILTERED"
	case "transport":
		return "UPSTREAM_UNAVAILABLE"
	case "context_canceled":
		return "USER_CANCELLED"
	case "invalid_request", "non_retryable_response", "content_inspection_failed":
		return "UPSTREAM_INVALID_REQUEST"
	case "retry_exhausted", "retry_suppressed":
		// retryExhaustedError/retrySuppressedError 已吞掉底层错误的分类。
		// 还原底层语义，否则上游挂死（如 http2: timeout awaiting response
		// headers）会退化为笼统 UPSTREAM_ERROR，且 next_action 变成误导性的
		// "Inspect the provider error and correct the cause"。
		if cause := stderrs.Unwrap(err); cause != nil {
			return classifyLLMFailureCode(cause, classifyRetryableLLMError(cause))
		}
		return "UPSTREAM_ERROR"
	}
	if code := extractRetryErrorCode(err); code != "" {
		return code
	}
	return "UPSTREAM_ERROR"
}

// An invalid history reference is not invalid_encrypted_content: dropping
// reasoning or retrying with a different account is not a documented repair.
// A missing /compact endpoint alone is NOT a policy against local summaries.
func historyRejectionCode(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	historyReference := strings.Contains(message, "历史上下文引用无效")
	if !historyReference && !containsAny(strings.ToLower(message), "invalid_vault_reference", "不支持上下文压缩", `\u`) {
		return ""
	}
	code, message := historyErrorFields(err, message)
	if strings.EqualFold(code, "invalid_vault_reference") || historyReference || strings.Contains(message, "历史上下文引用无效") {
		return "UPSTREAM_HISTORY_REFERENCE_INVALID"
	}
	if strings.Contains(message, "不支持上下文压缩") && strings.Contains(message, "新开一个会话") {
		// A Responses error event arrives after the HTTP stream has opened.
		// In that case only the protocol error code survives the stream bridge.
		status, ok := providerCallHTTPStatus(err)
		if status == http.StatusBadRequest || (!ok && strings.EqualFold(code, "invalid_request_error")) {
			return "UPSTREAM_COMPACTION_DENIED"
		}
	}
	return ""
}

// HTTP errors may be wrapped and the JSON message may use Unicode escapes.
// Inspect the provider's error fields, not unrelated echoed request fields.
func historyErrorFields(err error, message string) (string, string) {
	start := strings.IndexByte(message, '{')
	var body struct {
		Code    any // a gateway may put its numeric HTTP status here
		Message string
		Error   struct{ Code, Type, Message string }
	}
	if start < 0 || json.NewDecoder(strings.NewReader(message[start:])).Decode(&body) != nil {
		return extractRetryErrorCode(err), message
	}
	code, _ := body.Code.(string)
	if body.Error.Code != "" && !strings.EqualFold(code, "invalid_vault_reference") {
		code = body.Error.Code
	}
	if code == "" {
		code = body.Error.Type
	}
	if body.Error.Message != "" {
		return code, body.Error.Message
	}
	return code, body.Message
}

// IsHistoryRejection reports a terminal rejection of the supplied history.
// Do not rewrite the transcript as a fallback for this class of error.
func IsHistoryRejection(err error) bool {
	return historyRejectionCode(err) != ""
}

func isQuotaExhaustionError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return containsAny(lower,
		"insufficient_user_quota",
		"insufficient quota",
		"quota exhausted",
		"quota exceeded",
		"exceeded your current quota",
		"billing hard limit",
		"account balance is insufficient",
		"usage limit reached",
		"usage limit exceeded",
		"usage_limit_reached",
		"usage_limit_exceeded",
	)
}

func isCredentialExpiredError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return containsAny(lower,
		"api_key_expired",
		"api key expired",
		"expired api key",
		"credential expired",
		"credentials expired",
	)
}

func llmFailureNextAction(code string, decision retryDecision) string {
	switch strings.TrimSpace(code) {
	case "LOCAL_STREAM_QUEUE_OVERFLOW":
		return "The local WebSocket receive queue stayed full. Check the stream consumer or switch to HTTP/SSE. Review partial output and completed tools before retrying."
	case "UPSTREAM_QUOTA_EXHAUSTED":
		return "Increase provider quota or switch to an available provider/model; do not retry unchanged."
	case "PERMISSION_DENIED":
		return "Verify provider credentials and model access before retrying."
	case "CONTEXT_BUDGET_EXCEEDED":
		return "Compact or reduce the prompt and tool history, then retry with a smaller request."
	case "UPSTREAM_HISTORY_REFERENCE_INVALID":
		return "The provider rejected a history reference. Use /compact handoff for a local text summary and start a new session; do not replay the same history."
	case "UPSTREAM_COMPACTION_DENIED":
		return "The provider disallows context compaction. Use /compact handoff for a local text summary and start a new session."
	case "UPSTREAM_INVALID_REQUEST":
		return "Correct the provider request or unsupported parameters before retrying."
	case "UPSTREAM_RATE_LIMITED":
		return "Retry with bounded backoff using the provider retry hint, or switch providers."
	case "CONTENT_FILTERED":
		return "Do not retry unchanged; revise the request only when policy-compliant output is possible."
	case "unsupported_builtin_tool":
		return "Do not retry unchanged; switch model/provider or disable the upstream built-in tool."
	case "UPSTREAM_INVALID_RESPONSE":
		if decision.Reason == "truncated_tool_call" {
			return "Retry with bounded backoff; never execute the incomplete tool call, and split oversized writes into smaller chunks."
		}
		if decision.Reason == "invalid_tool_arguments" {
			return "Retry with bounded backoff; never execute malformed tool arguments. When retries are exhausted the tool loop re-prompts the model with the tool schema."
		}
		if decision.Retryable {
			return "Retry once with bounded backoff; never execute malformed tool arguments."
		}
		return "Do not execute malformed tool arguments; inspect the provider response."
	case "UPSTREAM_UNAVAILABLE", "STREAM_INTERRUPTED":
		if decision.Retryable {
			return "Retry with bounded backoff, then switch providers or report the blocker after repeated failure."
		}
		return "Automatic retries are exhausted; switch providers or report the upstream blocker."
	case "USER_CANCELLED":
		return "Do not retry automatically; start a new run only when continuation is still required."
	default:
		if decision.Retryable {
			return "Retry with bounded backoff and stop after repeated failure."
		}
		return "Inspect the provider error and correct the cause before starting another request."
	}
}

func classifyRetryableLLMErrorWithRules(err error, rules []RetryRule) retryDecision {
	if ReplayBlocked(err) {
		return retryDecision{Reason: "replay_blocked"}
	}
	if err == nil {
		return retryDecision{}
	}

	var exhaustedErr *retryExhaustedError
	if stderrs.As(err, &exhaustedErr) {
		return retryDecision{Retryable: false, Reason: "retry_exhausted"}
	}
	var suppressedErr *retrySuppressedError
	if stderrs.As(err, &suppressedErr) {
		return retryDecision{Retryable: false, Reason: "retry_suppressed"}
	}

	if stderrs.Is(err, context.Canceled) {
		return retryDecision{Retryable: false, Reason: "context_canceled"}
	}
	if IsHistoryRejection(err) {
		return retryDecision{Retryable: false, Reason: "history_rejected"}
	}

	// A replayed tool call without its matching output is a deterministic
	// request-history defect. It must be classified before RetryRule matching:
	// retrying the same normalized input can only send the same invalid trace
	// again, and a deployment rule must not override this safety boundary.
	if isCodexToolTraceValidationError(err) || isMissingToolOutputError(err) {
		return retryDecision{Retryable: false, Reason: "invalid_request"}
	}

	if decision, ok := decisionFromRetryRules(err, rules); ok {
		return decision
	}
	if isQuotaExhaustionError(err) {
		return retryDecision{Retryable: false, Reason: "quota_exhausted"}
	}

	if !isRetryableProviderResponseError(err) {
		return retryDecision{Retryable: false, Reason: "non_retryable_response"}
	}
	switch strings.ToLower(strings.TrimSpace(extractRetryErrorCode(err))) {
	case "content_filter", "safety", "safety_filter":
		return retryDecision{Retryable: false, Reason: "content_filter"}
	case "unsupported_builtin_tool":
		// The request advertised no executable built-in tool, so replaying the
		// same input cannot repair this capability mismatch. Surface it
		// immediately so the caller can switch model/provider or disable the
		// upstream tool instead of burning the retry budget.
		return retryDecision{Retryable: false, Reason: "unsupported_builtin_tool"}
	case "insufficient_system_resource":
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "insufficient_system_resource",
		}
	case "missing_tool_call", "ambiguous_tool_call_delta":
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "malformed_tool_call",
		}
	case "invalid_tool_call":
		// 工具调用缺函数名等结构性缺陷与 invalid_tool_arguments 同类：同一
		// prompt 的重采样是有界随机重试（unsee 中转空 function_call 占位对象
		// 导致的 invalid_tool_call 换一次采样即可恢复），不是上游拥塞。按退化
		// 输出治理：短退避 + 连续 3 次收敛（trackDegenerateOutputReply），
		// 不做外层 handoff，避免三层循环把同一退化样本各重放满预算。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "invalid_tool_arguments",
		}
	case "empty_provider_choices":
		// 200 携带空/缺失的 choices 数组：这是退化采样（和空流回复同类），
		// 不是上游拥塞。复用 empty_reply reason 让该错误获得：短采样退避
		// （isDegenerateOutputRetryReason，2s 上限）、连续退化上限
		// （trackDegenerateOutputReply，3 次后终止）以及 handoff 资格。
		// 旧分类会落到 default_retryable：虽然同样重试，但要等完整指数退避，
		// 且不受退化 streak 保护。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "empty_reply",
		}
	case "invalid_tool_arguments":
		// 工具参数不是合法 JSON 对象（截断或类型错误）：这是模型输出的退化
		// 采样，不是请求参数错误，重新采样有机会拿到合法参数。按退化输出
		// 治理（isDegenerateOutputRetryReason + trackDegenerateOutputReply）：
		// 短退避、连续 3 次即收敛，避免重放同一非法样本烧穿预算；执行层
		// re-prompt（附 schema）仍是重试耗尽后的第二恢复通道。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "invalid_tool_arguments",
		}
	}

	lower := strings.ToLower(err.Error())
	// 上游网关把「工具调用被 max_tokens 截断」包装成流内错误：OpenAI 兼容网关
	// （commandgo 等）在 SSE error 事件里塞 "HttpError: HTTP 400: Tool calls
	// cutoff by max_tokens"，外层再套一层 stream_interrupted。报文里的 400 是
	// 网关对截断的转述，不是请求参数缺陷；判定必须放在状态码分支之前，否则会
	// 落到 http_400 终态，既不重试也不扩容。归类为 truncated_tool_call 后即可
	// 复用既有恢复通道：输出预算升级（isOutputBudgetEscalationReason →
	// escalateOutputBudgetForDegenerateReply，8k→16k→32k→64k）、退化短退避与
	// 连续退化上限（isDegenerateOutputRetryReason / trackDegenerateOutputReply），
	// 以及 caller 侧一次性升级（IsTruncatedToolCallError →
	// shouldEscalateTruncatedToolCallBudget）。
	if isMaxTokensToolCallCutoffText(lower) {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "truncated_tool_call",
		}
	}
	if statusCode, ok := providerCallHTTPStatus(err); ok {
		switch statusCode {
		case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooEarly:
			return retryDecision{
				Retryable: true,
				Delay:     decisionDelayFromServerHint(err),
				Reason:    fmt.Sprintf("http_%d", statusCode),
			}
		case http.StatusTooManyRequests:
			if containsAny(lower, "rate limit", "rate_limit_exceeded", "too many requests", "slow_down") {
				return retryDecision{
					Retryable: true,
					Delay:     decisionDelayFromServerHint(err),
					Reason:    "rate_limit",
				}
			}
			return retryDecision{
				Retryable: true,
				Delay:     decisionDelayFromServerHint(err),
				Reason:    "http_429",
			}
		case http.StatusBadRequest:
			if containsAny(lower, "data_inspection_failed", "content_inspection_failed", "inappropriate content") {
				return retryDecision{
					Retryable: false,
					Reason:    "content_inspection_failed",
				}
			}
			if containsAny(lower, "invalid_request_error", "missing required parameter", "unsupported parameter", "unrecognized request argument", "unknown parameter", "unexpected parameter") {
				return retryDecision{
					Retryable: false,
					Reason:    "invalid_request",
				}
			}
			// 网关可能把上游瞬时故障包在 400 里（例如 body 是 "bad gateway" /
			// "upstream connect error" / "timed out"）。显式瞬时提示优先于裸状态码：
			// 重放有机会命中已恢复的上游。判定放在确定性请求缺陷之后，
			// 因此 invalid_request / content inspection 仍然是终态。
			if transientUpstreamTextHint(lower) || isRetryableTransportError(err, lower) {
				return retryDecision{
					Retryable: true,
					Delay:     decisionDelayFromServerHint(err),
					Reason:    "transient_stream_or_server",
				}
			}
			return retryDecision{Retryable: false, Reason: fmt.Sprintf("http_%d", statusCode)}
		default:
			if statusCode >= 500 {
				return retryDecision{
					Retryable: true,
					Delay:     decisionDelayFromServerHint(err),
					Reason:    fmt.Sprintf("http_%d", statusCode),
				}
			}
			// 认证/计费类 4xx 重放无意义，保持终态。
			if statusCode == http.StatusUnauthorized || statusCode == http.StatusPaymentRequired || statusCode == http.StatusForbidden {
				return retryDecision{Retryable: false, Reason: fmt.Sprintf("http_%d", statusCode)}
			}
			// 其余 4xx（404/405/422/499 等）默认是确定性请求缺陷；只有报文里
			// 出现显式瞬时提示时才重试。
			if transientUpstreamTextHint(lower) || isRetryableTransportError(err, lower) {
				return retryDecision{
					Retryable: true,
					Delay:     decisionDelayFromServerHint(err),
					Reason:    "transient_stream_or_server",
				}
			}
			return retryDecision{Retryable: false, Reason: fmt.Sprintf("http_%d", statusCode)}
		}
	}

	if containsAny(lower, "data_inspection_failed", "content_inspection_failed", "inappropriate content") {
		return retryDecision{
			Retryable: false,
			Reason:    "content_inspection_failed",
		}
	}
	if containsAny(lower, "code=content_filter", "finish_reason=content_filter") {
		return retryDecision{Retryable: false, Reason: "content_filter"}
	}
	if containsAny(lower, "code=insufficient_system_resource", "finish_reason=insufficient_system_resource") {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "insufficient_system_resource",
		}
	}
	if containsAny(lower, "code=missing_tool_call", "code=ambiguous_tool_call_delta") {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "malformed_tool_call",
		}
	}
	if containsAny(lower, "code=invalid_tool_call") {
		// 与上方 switch 分支一致：缺名等结构性缺陷按退化采样重试（短退避 +
		// 连续退化上限），不做外层 handoff。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "invalid_tool_arguments",
		}
	}
	if containsAny(lower, "code=invalid_tool_arguments") {
		// 与上方 switch 分支一致：非法 JSON 参数按退化采样重试（短退避 +
		// 连续退化上限），重试耗尽后由执行层降级 re-prompt。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "invalid_tool_arguments",
		}
	}
	if containsAny(lower, "truncated_tool_call", "incomplete tool call markup", "truncated before completing a tool call") {
		// 输出被 completion 预算截断，工具调用标记不完整（常伴
		// finish_reason=length）。这是采样/预算问题，不是请求参数错误：换一次
		// 采样有机会生成完整调用，因此标记为可重试。为避免同一截断样本被反复
		// 重放烧预算，配合三重有界：退化输出短退避
		// （isDegenerateOutputRetryReason）、连续退化上限
		// （trackDegenerateOutputReply，3 次）、以及输出预算升级
		// （escalateOutputBudgetForDegenerateReply）。
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "truncated_tool_call",
		}
	}
	if containsAny(lower, "reasoning_only_empty_reply", "reasoning-only empty reply", "reasoning only empty reply") {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "reasoning_only_empty_reply",
		}
	}
	if containsAny(lower, "stream_interrupted", "stream disconnected before completion", "stream closed before response.completed", "stream closed before completion") {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "stream_interrupted",
		}
	}
	if containsAny(lower, "empty_reply", "empty_stream_response", "stream ended without substantive output") {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "empty_reply",
		}
	}
	if isRetryableTransportError(err, lower) {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "transport",
		}
	}

	if containsAny(lower,
		"rate limit",
		"rate_limit_exceeded",
		"too many requests",
		"slow_down",
	) {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "rate_limit",
		}
	}

	if transientUpstreamTextHint(lower) || containsAny(lower,
		"empty_stream_response",
		"only ping events",
		"heartbeat timeout",
		"request timeout",
		"timed out",
		"timeout awaiting response headers",
		"stream disconnected before completion",
		"stream closed before response.completed",
		"stream closed before completion",
		"connection reset by peer",
		"temporary upstream failure",
		"unexpected eof",
	) {
		return retryDecision{
			Retryable: true,
			Delay:     decisionDelayFromServerHint(err),
			Reason:    "transient_stream_or_server",
		}
	}

	return retryDecision{
		Retryable: true,
		Delay:     decisionDelayFromServerHint(err),
		Reason:    "default_retryable",
	}
}

func decisionFromRetryRules(err error, rules []RetryRule) (retryDecision, bool) {
	if err == nil || len(rules) == 0 {
		return retryDecision{}, false
	}

	statusCode, _ := providerCallHTTPStatus(err)
	errorCode := extractRetryErrorCode(err)
	message := err.Error()

	for _, rule := range rules {
		if !rule.Enabled || !retryRuleHasMatcher(rule) {
			continue
		}
		if !retryRuleMatches(rule, statusCode, errorCode, message) {
			continue
		}
		action := normalizeRetryRuleAction(rule.Action)
		decision := retryDecision{
			Retryable:   action != RetryRuleActionStop && action != RetryRuleActionStripClientState,
			Delay:       decisionDelayFromServerHint(err),
			BaseDelay:   rule.RetryDelay,
			Reason:      strings.TrimSpace(rule.Name),
			MaxAttempts: rule.MaxRetries,
			Multiplier:  rule.BackoffMultiplier,
		}
		if decision.Reason == "" {
			switch action {
			case RetryRuleActionStop:
				decision.Reason = "configured_stop_rule"
			case RetryRuleActionStripClientState:
				decision.Reason = "configured_strip_client_state_rule"
			default:
				decision.Reason = "configured_retry_rule"
			}
		}
		return decision, true
	}

	return retryDecision{}, false
}

func normalizeRetryRuleAction(action RetryRuleAction) RetryRuleAction {
	switch RetryRuleAction(strings.ToLower(strings.TrimSpace(string(action)))) {
	case RetryRuleActionStop:
		return RetryRuleActionStop
	case RetryRuleActionStripClientState:
		return RetryRuleActionStripClientState
	default:
		return RetryRuleActionRetry
	}
}

// retryRulesStripClientState reports whether an enabled rule asks the provider
// retry loop for the one-shot client-state strip recovery. The rule only
// enables that recovery; it never makes the matched error generically
// retryable, so a still-failing request surfaces as a terminal 400 instead of
// replaying the same unverifiable ciphertext.
func retryRulesStripClientState(rules []RetryRule) bool {
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if normalizeRetryRuleAction(rule.Action) == RetryRuleActionStripClientState {
			return true
		}
	}
	return false
}

func decisionDelayFromServerHint(err error) time.Duration {
	if delay, ok := errorRetryAfterDelay(err); ok {
		return delay
	}
	if delay, ok := parseRetryAfterFromMessage(err.Error()); ok {
		return delay
	}
	return 0
}

func errorRetryAfterDelay(err error) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	var hinter retryDelayHinter
	if stderrs.As(err, &hinter) {
		if delay := hinter.RetryAfterDelay(); delay > 0 {
			return delay, true
		}
	}
	return 0, false
}

func retryAfterDelayFromHeader(header http.Header, now time.Time) (time.Duration, bool) {
	if len(header) == 0 {
		return 0, false
	}
	if delay, ok := parseRetryAfterMillisecondsValue(header.Get("Retry-After-Ms")); ok {
		return delay, true
	}
	return parseRetryAfterHeaderValue(header.Get("Retry-After"), now)
}

func parseRetryAfterHeaderValue(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if delay, ok := parseRetryAfterDuration(value, ""); ok {
		return delay, true
	}
	parsedTime, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	delay := parsedTime.Sub(now)
	if delay <= 0 {
		return 0, false
	}
	return delay, true
}

func parseRetryAfterMillisecondsValue(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
		return duration, true
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number <= 0 {
		return 0, false
	}
	return time.Duration(number * float64(time.Millisecond)), true
}

func retryAfterDelayFromBody(body string) (time.Duration, bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		return 0, false
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var payload interface{}
	if err := decoder.Decode(&payload); err != nil {
		return 0, false
	}
	return findRetryAfterDelayInValue(payload)
}

func findRetryAfterDelayInValue(value interface{}) (time.Duration, bool) {
	switch typed := value.(type) {
	case map[string]interface{}:
		for _, key := range []string{"retry_after_ms", "retryAfterMs", "retry_after_milliseconds"} {
			if delay, ok := parseRetryDelayValue(typed[key], true); ok {
				return delay, true
			}
		}
		for _, key := range []string{"retry_after", "retryAfter"} {
			if delay, ok := parseRetryDelayValue(typed[key], false); ok {
				return delay, true
			}
		}
		for _, nested := range typed {
			if delay, ok := findRetryAfterDelayInValue(nested); ok {
				return delay, true
			}
		}
	case []interface{}:
		for _, nested := range typed {
			if delay, ok := findRetryAfterDelayInValue(nested); ok {
				return delay, true
			}
		}
	}
	return 0, false
}

func parseRetryDelayValue(value interface{}, milliseconds bool) (time.Duration, bool) {
	if value == nil {
		return 0, false
	}
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		if err != nil || number <= 0 {
			return 0, false
		}
		return retryDelayFromFloat(number, milliseconds), true
	case float64:
		if typed <= 0 {
			return 0, false
		}
		return retryDelayFromFloat(typed, milliseconds), true
	case float32:
		if typed <= 0 {
			return 0, false
		}
		return retryDelayFromFloat(float64(typed), milliseconds), true
	case int:
		if typed <= 0 {
			return 0, false
		}
		return retryDelayFromFloat(float64(typed), milliseconds), true
	case int64:
		if typed <= 0 {
			return 0, false
		}
		return retryDelayFromFloat(float64(typed), milliseconds), true
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		if duration, err := time.ParseDuration(text); err == nil && duration > 0 {
			return duration, true
		}
		if milliseconds {
			return parseRetryAfterMillisecondsValue(text)
		}
		return parseRetryAfterHeaderValue(text, time.Time{})
	default:
		return 0, false
	}
}

func retryDelayFromFloat(value float64, milliseconds bool) time.Duration {
	if milliseconds {
		return time.Duration(value * float64(time.Millisecond))
	}
	return time.Duration(value * float64(time.Second))
}

func retryRuleHasMatcher(rule RetryRule) bool {
	return retryKeywordMatcherConfigured(rule.Keyword) ||
		retryErrorCodeMatcherConfigured(rule.ErrorCode) ||
		retryStatusCodeMatcherConfigured(rule.StatusCode)
}

func retryKeywordMatcherConfigured(matcher RetryKeywordMatcher) bool {
	return len(matcher.Values) > 0 || len(matcher.Patterns) > 0
}

func retryErrorCodeMatcherConfigured(matcher RetryErrorCodeMatcher) bool {
	return len(matcher.Codes) > 0 || strings.TrimSpace(matcher.Pattern) != ""
}

func retryStatusCodeMatcherConfigured(matcher RetryStatusCodeMatcher) bool {
	return len(matcher.Codes) > 0 || strings.TrimSpace(matcher.Range) != ""
}

func retryRuleMatches(rule RetryRule, statusCode int, errorCode string, message string) bool {
	if retryStatusCodeMatcherConfigured(rule.StatusCode) && !retryStatusCodeMatches(rule.StatusCode, statusCode) {
		return false
	}
	if retryErrorCodeMatcherConfigured(rule.ErrorCode) && !retryErrorCodeMatches(rule.ErrorCode, errorCode) {
		return false
	}
	if retryKeywordMatcherConfigured(rule.Keyword) && !retryKeywordMatches(rule.Keyword, message) {
		return false
	}
	return true
}

func retryStatusCodeMatches(matcher RetryStatusCodeMatcher, statusCode int) bool {
	if statusCode == 0 {
		return false
	}
	for _, code := range matcher.Codes {
		if code == statusCode {
			return true
		}
	}
	rangeSpec := strings.TrimSpace(matcher.Range)
	if rangeSpec == "" {
		return len(matcher.Codes) > 0
	}
	parts := strings.SplitN(rangeSpec, "-", 2)
	if len(parts) == 2 {
		minValue, minErr := strconv.Atoi(strings.TrimSpace(parts[0]))
		maxValue, maxErr := strconv.Atoi(strings.TrimSpace(parts[1]))
		if minErr == nil && maxErr == nil && statusCode >= minValue && statusCode <= maxValue {
			return true
		}
		return false
	}
	exact, err := strconv.Atoi(rangeSpec)
	return err == nil && statusCode == exact
}

func retryErrorCodeMatches(matcher RetryErrorCodeMatcher, errorCode string) bool {
	errorCode = strings.TrimSpace(errorCode)
	if errorCode == "" {
		return false
	}
	for _, code := range matcher.Codes {
		if strings.EqualFold(strings.TrimSpace(code), errorCode) {
			return true
		}
	}
	pattern := strings.TrimSpace(matcher.Pattern)
	if pattern == "" {
		return len(matcher.Codes) > 0
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(errorCode)
}

func retryKeywordMatches(matcher RetryKeywordMatcher, message string) bool {
	haystack := message
	if !matcher.CaseSensitive {
		haystack = strings.ToLower(message)
	}
	for _, value := range matcher.Values {
		needle := value
		if !matcher.CaseSensitive {
			needle = strings.ToLower(value)
		}
		if needle != "" && strings.Contains(haystack, needle) {
			return true
		}
	}
	for _, pattern := range matcher.Patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		if re.MatchString(message) {
			return true
		}
	}
	return false
}

func extractRetryErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var coder retryErrorCoder
	if stderrs.As(err, &coder) {
		return strings.TrimSpace(coder.RetryErrorCode())
	}

	message := err.Error()
	if idx := strings.Index(message, ":"); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(message[:idx]))
		if isRetryCodePrefix(prefix) {
			return prefix
		}
	}
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:error_?code|code)\b["'=:\s\[]+([a-z0-9_]+)`),
		regexp.MustCompile(`(?i)\b(request_timeout|rate_limit_exceeded|slow_down|context_length_exceeded|invalid_request_error|missing_required_parameter)\b`),
	}
	for _, pattern := range patterns {
		matches := pattern.FindStringSubmatch(message)
		if len(matches) >= 2 {
			return strings.TrimSpace(matches[1])
		}
	}
	return ""
}

func isRetryCodePrefix(value string) bool {
	if value == "" || !strings.Contains(value, "_") {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_':
		default:
			return false
		}
	}
	return true
}

func isRetryableTransportError(err error, lower string) bool {
	var netErr net.Error
	if stderrs.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	if stderrs.As(err, &urlErr) {
		return true
	}
	if stderrs.Is(err, io.EOF) || stderrs.Is(err, io.ErrUnexpectedEOF) || stderrs.Is(err, context.DeadlineExceeded) {
		return true
	}
	return containsAny(lower,
		"connection refused",
		"connection reset",
		"connection reset by peer",
		"dial tcp",
		"no such host",
		"server closed idle connection",
		"timeout",
		"temporarily unavailable",
		"tls handshake timeout",
		"unexpected eof",
	) || transientUpstreamTextHint(lower)
}

// transientUpstreamTextHint reports whether a provider/gateway message carries
// an explicit upstream-availability signal (rather than a request defect).
//
// It is used in two places: as a text-only classification hint when the message
// carries no HTTP status (bad gateway / service unavailable / overloaded /
// connection aborted ... usually mean the upstream is briefly unreachable), and
// as a rescue for terminal 4xx statuses whose body reports a transient failure
// (a gateway answering 400 while its upstream restarts). Matching is
// substring-based on a lower-cased message, so the caller keeps the
// deterministic needles (invalid_request_error, api key, content inspection)
// ahead of it.
func transientUpstreamTextHint(lower string) bool {
	return containsAny(lower,
		"service unavailable",
		"bad gateway",
		"gateway timeout",
		"upstream connect error",
		"no healthy upstream",
		"temporarily unavailable",
		"overloaded",
		"connection aborted",
		"broken pipe",
		"goaway",
		"internal server error",
	)
}

// isMaxTokensToolCallCutoffText reports whether a provider message describes a
// tool call cut off by the exhausted completion budget. OpenAI-compatible
// gateways report that inside the stream (SSE error event) as an HTTP 400 body
// ("Tool calls cutoff by max_tokens"), so the text is the only budget-bound
// signal available and the caller must classify it before the HTTP status
// switch turns the embedded 400 into a terminal request defect.
func isMaxTokensToolCallCutoffText(lower string) bool {
	return containsAny(lower,
		"cutoff by max",
		"cut off by max",
		"truncated by max",
		"tool_calls_cutoff",
		"tool_call_cutoff",
	)
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if needle != "" && strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func cloneRetryRules(input []RetryRule) []RetryRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]RetryRule, len(input))
	for i, rule := range input {
		cloned := rule
		cloned.Keyword.Values = append([]string(nil), rule.Keyword.Values...)
		cloned.Keyword.Patterns = append([]string(nil), rule.Keyword.Patterns...)
		cloned.ErrorCode.Codes = append([]string(nil), rule.ErrorCode.Codes...)
		cloned.StatusCode.Codes = append([]int(nil), rule.StatusCode.Codes...)
		output[i] = cloned
	}
	return output
}

func maxRetryRuleAttempts(rules []RetryRule) int {
	maxAttempts := 0
	for _, rule := range rules {
		if !rule.Enabled || rule.MaxRetries <= 0 {
			continue
		}
		if rule.MaxRetries > maxAttempts {
			maxAttempts = rule.MaxRetries
		}
	}
	return maxAttempts
}

func maxRetryPolicyInt(a int, b int) int {
	if a > b {
		return a
	}
	return b
}

func validateStreamingAggregateResponse(protocol string, responseBody []byte, assistantMsg map[string]interface{}) error {
	body := strings.TrimSpace(string(responseBody))
	if body == "" {
		return fmt.Errorf("stream_interrupted: empty response body")
	}

	if detail, ok := streamBodyHasContentInspectionFailure(body); ok {
		return fmt.Errorf("content_inspection_failed: %s", detail)
	}

	// Gateways can replace the entire event stream with a JSON failure
	// envelope. Do not downgrade a rejection to a retryable disconnect.
	codex := strings.EqualFold(strings.TrimSpace(protocol), "codex")
	if codex && strings.HasPrefix(body, "{") {
		var payload map[string]interface{}
		if json.Unmarshal(responseBody, &payload) == nil {
			if err := adapter.CodexResponseFailure(payload); err != nil {
				return err
			}
		}
	}
	if streamBodyLooksIncomplete(protocol, body) {
		if codex {
			return fmt.Errorf("stream_interrupted: stream closed before response.completed")
		}
		return fmt.Errorf("stream_interrupted: stream disconnected before completion")
	}

	if assistantMessageHasReasoningOnlyOutput(assistantMsg) {
		// 取证后缀（finish_reason）决定 provider 内层是否还值得重采样：
		// stop 型交给 agent loop 做反馈回注，length 型继续吃预算升级。
		return fmt.Errorf("reasoning_only_empty_reply: stream ended with reasoning only and no substantive output%s",
			reasoningOnlyStreamForensics(assistantMsg))
	}

	if assistantMessageHasTruncatedToolCall(assistantMsg) {
		return fmt.Errorf("truncated_tool_call: incomplete tool call markup in aggregated assistant response")
	}

	if err := validateAssistantMessageSemantics(assistantMsg); err != nil {
		return err
	}

	if !assistantMessageHasSubstantiveOutput(assistantMsg) {
		return fmt.Errorf("empty_reply: stream ended without substantive output")
	}

	return nil
}

type assistantProtocolError struct {
	code    string
	message string
}

func (e *assistantProtocolError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("assistant_protocol_error: code=%s: %s", e.code, e.message)
}

func (e *assistantProtocolError) RetryErrorCode() string {
	if e == nil {
		return ""
	}
	return e.code
}

func validateAssistantMessageSemantics(assistantMsg map[string]interface{}) error {
	finishReason := strings.ToLower(strings.TrimSpace(stringValue(assistantMsg["finish_reason"])))
	switch finishReason {
	case "content_filter":
		return &assistantProtocolError{code: "content_filter", message: "provider blocked the response by content policy"}
	case "insufficient_system_resource":
		return &assistantProtocolError{code: "insufficient_system_resource", message: "provider ended the response because upstream resources were unavailable"}
	}

	toolCalls := assistantMessageToolCalls(assistantMsg)
	if (finishReason == "tool_calls" || finishReason == "function_call") && len(toolCalls) == 0 {
		// Protocol-agnostic recovery for OpenAI-compatible relays that label a
		// complete text answer as a tool-call finish while dropping the call.
		// Replaying cannot recover a call that was never emitted and only causes
		// the same answer to be streamed repeatedly. A non-empty assistant body is
		// the authoritative final output in this shape; normalize it to stop.
		if strings.TrimSpace(stringValue(assistantMsg["content"])) != "" {
			assistantMsg["finish_reason"] = "stop"
			return nil
		}
		return &assistantProtocolError{code: "missing_tool_call", message: fmt.Sprintf("finish_reason=%s was returned without a tool call", finishReason)}
	}
	for index, call := range toolCalls {
		kind := strings.ToLower(strings.TrimSpace(stringValue(call["type"])))
		if kind == "custom_tool_call" {
			if strings.TrimSpace(stringValue(call["name"])) == "" {
				return &assistantProtocolError{code: "invalid_tool_call", message: fmt.Sprintf("custom tool call %d is missing a name", index)}
			}
			continue
		}

		name := strings.TrimSpace(stringValue(call["name"]))
		arguments := stringValue(call["arguments"])
		if function := decodeMapAny(call["function"]); function != nil {
			name = strings.TrimSpace(stringValue(function["name"]))
			arguments = stringValue(function["arguments"])
		}
		if name == "" {
			return &assistantProtocolError{code: "invalid_tool_call", message: fmt.Sprintf("tool call %d is missing a function name", index)}
		}
		if strings.TrimSpace(arguments) == "" {
			continue
		}
		var decoded map[string]interface{}
		if err := json.Unmarshal([]byte(arguments), &decoded); err != nil || decoded == nil {
			return &assistantProtocolError{code: "invalid_tool_arguments", message: fmt.Sprintf("tool call %d (%s) has incomplete or non-object JSON arguments", index, name)}
		}
	}
	return nil
}

func assistantMessageToolCalls(assistantMsg map[string]interface{}) []map[string]interface{} {
	switch calls := assistantMsg["tool_calls"].(type) {
	case []map[string]interface{}:
		return calls
	case []interface{}:
		result := make([]map[string]interface{}, 0, len(calls))
		for _, raw := range calls {
			if call := decodeMapAny(raw); call != nil {
				result = append(result, call)
			}
		}
		return result
	default:
		return nil
	}
}

func streamBodyLooksIncomplete(protocol string, body string) bool {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "codex":
		return !codexStreamBodyHasCompletion(body)
	case "openai":
		return !openAIStreamBodyHasCompletion(body)
	case "anthropic":
		return !strings.Contains(body, "event: message_stop")
	case "gemini":
		return !strings.Contains(body, "\"finishReason\"") && !strings.Contains(body, "\"finish_reason\"")
	default:
		return false
	}
}

func codexStreamBodyHasCompletion(body string) bool {
	completed := false
	_ = adapter.ScanSSEFrames(strings.NewReader(body), func(frame adapter.SSEFrame) (bool, error) {
		payload := strings.TrimSpace(frame.Data)
		eventType := strings.ToLower(strings.TrimSpace(frame.Event))
		if payload == "[DONE]" || isCodexTerminalStreamEvent(eventType) {
			completed = true
			return false, nil
		}
		if payload == "" {
			return true, nil
		}
		var event map[string]interface{}
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return true, nil
		}
		if isCodexTerminalStreamEvent(strings.ToLower(strings.TrimSpace(stringValue(event["type"])))) {
			completed = true
			return false, nil
		}
		return true, nil
	})
	return completed
}

func isCodexTerminalStreamEvent(eventType string) bool {
	return adapter.CodexTerminalEvent(eventType)
}

func openAIStreamBodyHasCompletion(body string) bool {
	completed := false
	_ = adapter.ScanSSEFrames(strings.NewReader(body), func(frame adapter.SSEFrame) (bool, error) {
		payload := strings.TrimSpace(frame.Data)
		eventType := strings.ToLower(strings.TrimSpace(frame.Event))
		if payload == "[DONE]" || eventType == "done" || eventType == "response.completed" || eventType == "response.done" {
			completed = true
			return false, nil
		}
		if payload == "" {
			return true, nil
		}

		var chunk map[string]interface{}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return true, nil
		}
		chunkType := strings.ToLower(strings.TrimSpace(stringValue(chunk["type"])))
		if chunkType == "response.completed" || chunkType == "response.done" {
			completed = true
			return false, nil
		}
		choices, _ := chunk["choices"].([]interface{})
		for _, rawChoice := range choices {
			choice, _ := rawChoice.(map[string]interface{})
			finishReason, _ := choice["finish_reason"].(string)
			if strings.TrimSpace(finishReason) != "" {
				completed = true
				return false, nil
			}
		}
		return true, nil
	})
	return completed
}

func assistantMessageHasSubstantiveOutput(assistantMsg map[string]interface{}) bool {
	if len(assistantMsg) == 0 {
		return false
	}
	if content, ok := assistantMsg["content"].(string); ok && strings.TrimSpace(content) != "" {
		return true
	}
	switch toolCalls := assistantMsg["tool_calls"].(type) {
	case []interface{}:
		return len(toolCalls) > 0
	case []map[string]interface{}:
		return len(toolCalls) > 0
	}
	for _, item := range assistantMessageOutputItems(assistantMsg) {
		if assistantOutputItemHasSubstantiveOutput(item) {
			return true
		}
	}
	return false
}

func assistantMessageHasTruncatedToolCall(assistantMsg map[string]interface{}) bool {
	if len(assistantMsg) == 0 {
		return false
	}
	if content, ok := assistantMsg["content"].(string); ok && hasIncompleteToolCallMarkup(content) {
		return true
	}
	finishReason, _ := assistantMsg["finish_reason"].(string)
	if !strings.EqualFold(strings.TrimSpace(finishReason), "length") {
		return false
	}
	switch toolCalls := assistantMsg["tool_calls"].(type) {
	case []interface{}:
		return len(toolCalls) > 0
	case []map[string]interface{}:
		return len(toolCalls) > 0
	}
	return false
}

func hasIncompleteToolCallMarkup(content string) bool {
	if !strings.Contains(content, "<tool_call>") {
		return false
	}
	return !strings.Contains(content, "</tool_call>")
}

// assistantMessageExplicitFinishReason returns the finish reason the aggregator
// actually carried, without the "stop" default that assistantMessageFinishReason
// applies. A defaulted value must never masquerade as evidence: the stop/truncation
// split downstream depends on distinguishing "the provider said stop" from
// "nobody recorded a finish reason".
func assistantMessageExplicitFinishReason(assistantMsg map[string]interface{}) string {
	for _, key := range []string{"finish_reason", "stop_reason"} {
		if value, ok := assistantMsg[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// reasoningOnlyStreamForensics renders the optional "finish_reason=<value>"
// suffix for the streaming reasoning-only error.
func reasoningOnlyStreamForensics(assistantMsg map[string]interface{}) string {
	if reason := assistantMessageExplicitFinishReason(assistantMsg); reason != "" {
		return fmt.Sprintf(": finish_reason=%s", reason)
	}
	return ""
}

func assistantMessageHasReasoningOnlyOutput(assistantMsg map[string]interface{}) bool {
	if len(assistantMsg) == 0 {
		return false
	}
	if assistantMessageHasSubstantiveOutput(assistantMsg) {
		return false
	}
	if reasoning := assistantMessageReasoningText(assistantMsg); strings.TrimSpace(reasoning) != "" {
		return true
	}
	outputItems := assistantMessageOutputItems(assistantMsg)
	if len(outputItems) == 0 {
		return false
	}
	for _, item := range outputItems {
		if !strings.EqualFold(strings.TrimSpace(stringValue(item["type"])), "reasoning") {
			return false
		}
	}
	return true
}

func assistantMessageOutputItems(assistantMsg map[string]interface{}) []map[string]interface{} {
	if len(assistantMsg) == 0 {
		return nil
	}
	return canonicalizeCodexOutputItems(extractCodexOutputItems(assistantMsg))
}

func assistantMessageReasoningText(assistantMsg map[string]interface{}) string {
	if len(assistantMsg) == 0 {
		return ""
	}
	if reasoning, ok := assistantMsg["reasoning"].(string); ok && strings.TrimSpace(reasoning) != "" {
		return strings.TrimSpace(reasoning)
	}
	if reasoning, ok := assistantMsg["reasoning_content"].(string); ok && strings.TrimSpace(reasoning) != "" {
		return strings.TrimSpace(reasoning)
	}
	if metadata := decodeMapAny(assistantMsg["metadata"]); metadata != nil {
		if reasoning, ok := metadata["reasoning_content"].(string); ok && strings.TrimSpace(reasoning) != "" {
			return strings.TrimSpace(reasoning)
		}
	}
	return ""
}

func assistantOutputItemHasSubstantiveOutput(item map[string]interface{}) bool {
	if len(item) == 0 {
		return false
	}

	switch strings.ToLower(strings.TrimSpace(stringValue(item["type"]))) {
	case "message":
		switch content := item["content"].(type) {
		case string:
			return strings.TrimSpace(content) != ""
		case []interface{}:
			return len(content) > 0
		case []map[string]interface{}:
			return len(content) > 0
		}
		return false
	case "function_call", "custom_tool_call", "image_generation_call":
		return true
	}
	return false
}

func streamBodyHasContentInspectionFailure(body string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "" {
		return "", false
	}
	if !containsAny(lower, "data_inspection_failed", "content_inspection_failed", "inappropriate content") {
		return "", false
	}
	switch {
	case containsAny(lower, "input data may contain inappropriate content", "input may contain inappropriate content"):
		return "input data may contain inappropriate content", true
	case containsAny(lower, "output data may contain inappropriate content", "output may contain inappropriate content"):
		return "output data may contain inappropriate content", true
	default:
		return "data may contain inappropriate content", true
	}
}
