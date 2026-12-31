package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/httpclient"
)

func TestParseRetryAfterFromMessage_ParsesFractionalSeconds(t *testing.T) {
	delay, ok := parseRetryAfterFromMessage("Rate limit reached. Please try again in 11.054s.")
	require.True(t, ok)
	assert.Equal(t, 11054*time.Millisecond, delay)
}

func TestClassifyRetryableLLMError_UsesRetryAfterHint(t *testing.T) {
	decision := classifyRetryableLLMError(fmt.Errorf("HTTP 429: rate limit reached, please try again in 1.5s"))
	assert.True(t, decision.Retryable)
	assert.Equal(t, 1500*time.Millisecond, decision.Delay)
	assert.Equal(t, "rate_limit", decision.Reason)
}

func TestClassifyRetryableLLMError_TreatsUnclassifiedHTTP429AsRetryable(t *testing.T) {
	decision := classifyRetryableLLMError(fmt.Errorf("HTTP 429: {\"error\":{\"code\":\"provider_resource_state\",\"message\":\"request rejected\"}}"))
	assert.True(t, decision.Retryable)
	assert.Equal(t, "http_429", decision.Reason)

	decision = classifyRetryableLLMError(fmt.Errorf("HTTP 429: {\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"rate limit reached\"}}"))
	assert.True(t, decision.Retryable)
	assert.Equal(t, "rate_limit", decision.Reason)
}

func TestClassifyRetryableLLMError_UnsupportedBuiltinToolIsTerminal(t *testing.T) {
	err := retryPolicyTestError{
		message: "codex unsupported built-in tool (code=unsupported_builtin_tool): upstream returned built-in tool events/items that this adapter does not execute: response.audio.delta",
		code:    "unsupported_builtin_tool",
	}
	decision := classifyRetryableLLMError(err)
	assert.False(t, decision.Retryable)
	assert.Equal(t, "unsupported_builtin_tool", decision.Reason)
	assert.Equal(t, "Do not retry unchanged; switch model/provider or disable the upstream built-in tool.", llmFailureNextAction(ClassifyFailureCode(err), decision))
}

func TestClassifyFailureCodeUsesVendorNeutralTaxonomy(t *testing.T) {
	assert.Equal(t, "STREAM_INTERRUPTED", ClassifyFailureCode(fmt.Errorf("stream_interrupted: connection closed")))
	assert.Equal(t, "UPSTREAM_UNAVAILABLE", ClassifyFailureCode(newProviderHTTPError(503, "temporarily unavailable", nil)))
	assert.Equal(t, "CONTEXT_BUDGET_EXCEEDED", ClassifyFailureCode(fmt.Errorf("input exceeds the context window")))
	assert.Equal(t, "PERMISSION_DENIED", ClassifyFailureCode(newProviderHTTPError(403, "forbidden", nil)))
	assert.Equal(t, "UPSTREAM_QUOTA_EXHAUSTED", ClassifyFailureCode(newProviderHTTPError(403, "insufficient_user_quota", nil)))
	assert.Equal(t, "UPSTREAM_RATE_LIMITED", ClassifyFailureCode(newProviderHTTPError(429, "rate limit exceeded", nil)))
}

func TestDiagnoseFailureHistoryRejectionBoundaries(t *testing.T) {
	const denial = `本站不支持上下文压缩，请直接新开一个会话继续`
	for _, message := range []string{
		`HTTP 404: {"error":{"message":"missing /compact endpoint"}}`,
		`HTTP 400: {"error":{"message":"不支持上下文压缩"}}`,
		`HTTP 400: {"error":{"message":"unknown parameter"},"input":"` + denial + `"}`,
		`HTTP 400: {"error":{"message":"unknown parameter"},"input":{"code":"invalid_vault_reference"}}`,
		`HTTP 503: {"error":{"code":"invalid_request_error","message":"` + denial + `"}}`,
		`codex response failed (code=server_error): ` + denial,
		`codex response failed (code=invalid_request_error): unsupported tool`,
	} {
		assert.False(t, IsHistoryRejection(fmt.Errorf("%s", message)), message)
	}

	err := fmt.Errorf(`wrapped: HTTP 400: {"code":400,"error":{"code":"invalid_vault_reference","message":"input exceeds the context window"}}`)
	diagnostic := DiagnoseFailure(err)
	assert.Equal(t, "UPSTREAM_HISTORY_REFERENCE_INVALID", diagnostic.ErrorCode)
	assert.False(t, diagnostic.Retryable)
	assert.False(t, IsContextWindowError(err), "a rejected reference cannot be recovered by compacting it")
}

func TestDiagnoseFailureRetainsCauseCodeWhenRetriesExhausted(t *testing.T) {
	// 模拟上游挂死：请求已发出，但等不到响应头。
	cause := &url.Error{
		Op:  "Post",
		URL: "https://ttai.online/v1/responses",
		Err: fmt.Errorf("http2: timeout awaiting response headers"),
	}
	exhausted := markRetryExhausted("streaming aggregate call failed after retries", 2, cause)
	diag := DiagnoseFailure(exhausted)
	assert.Equal(t, "UPSTREAM_UNAVAILABLE", diag.ErrorCode)
	// 底层 cause 是瞬态 transport 错误：即使预算耗尽，也应按 cause 还原为可重试，
	// 让会话层自动继续而不是要求手动 continue。
	assert.True(t, diag.Retryable)
	assert.Contains(t, diag.NextAction, "bounded backoff")
	assert.NotContains(t, diag.NextAction, "Inspect the provider error")

	// quota 类错误在重试耗尽后也应保留原始分类（确定性错误仍不可重试）。
	quotaExhausted := markRetryExhausted("all retry attempts failed", 2, newProviderHTTPError(403, "insufficient_user_quota", nil))
	quotaDiag := DiagnoseFailure(quotaExhausted)
	assert.Equal(t, "UPSTREAM_QUOTA_EXHAUSTED", quotaDiag.ErrorCode)
	assert.False(t, quotaDiag.Retryable)
}

func TestRetryDecisionForRetryHandoffReclassifiesOnlyMarkedExhaustion(t *testing.T) {
	policy := newRuntimeRetryPolicy(3, 0, RetryTuning{
		BaseDelay:     time.Millisecond,
		MaxDelay:      time.Millisecond,
		Randomization: -1,
	}, nil)
	transient := fmt.Errorf("failed to send request: timeout awaiting response headers")

	handoff := markRetryExhaustedForNextLayer("provider call failed after retries", 2, transient)
	assert.False(t, policy.decisionForError(handoff).Retryable,
		"the exhausted marker must stay terminal for final diagnostics")
	decision := policy.decisionForRetry(handoff)
	assert.True(t, decision.Retryable)
	assert.Equal(t, "transport", decision.Reason)
	nested := fmt.Errorf("gateway exhausted: %w", handoff)
	assert.True(t, policy.decisionForRetry(nested).Retryable,
		"an enclosing retry layer must preserve a marked handoff")

	unlimitedOuter := newRuntimeRetryPolicy(-1, 0, RetryTuning{}, nil)
	assert.True(t, unlimitedOuter.decisionForRetry(handoff).Retryable,
		"an unlimited outer loop must reclassify a marked handoff; the consecutive-handoff guard bounds the retry rounds")

	terminal := markRetryExhausted("provider call failed after retries", 2, transient)
	assert.False(t, policy.decisionForRetry(terminal).Retryable,
		"ordinary budget exhaustion must not multiply nested retry loops")

	quota := markRetryExhaustedForNextLayer(
		"provider call failed after retries",
		2,
		newProviderHTTPError(http.StatusForbidden, "insufficient_user_quota", nil),
	)
	assert.False(t, policy.decisionForRetry(quota).Retryable,
		"the handoff must still honor non-retryable provider causes")
}

func TestDiagnoseFailureSeparatesQuotaAndTransientFailures(t *testing.T) {
	quota := DiagnoseFailure(newProviderHTTPError(403, "insufficient_user_quota", nil))
	assert.Equal(t, "UPSTREAM_QUOTA_EXHAUSTED", quota.ErrorCode)
	assert.False(t, quota.Retryable)
	assert.Contains(t, quota.NextAction, "do not retry unchanged")
	plainQuota := DiagnoseFailure(fmt.Errorf("HTTP 403: insufficient_user_quota"))
	assert.Equal(t, "UPSTREAM_QUOTA_EXHAUSTED", plainQuota.ErrorCode)
	assert.False(t, plainQuota.Retryable)

	transient := DiagnoseFailure(newProviderHTTPError(503, "temporarily unavailable", nil))
	assert.Equal(t, "UPSTREAM_UNAVAILABLE", transient.ErrorCode)
	assert.True(t, transient.Retryable)
	assert.Contains(t, transient.NextAction, "bounded backoff")
}

func TestDiagnoseFailureWebSocketForbidden(t *testing.T) {
	for route, hint := range map[httpclient.ProxyRoute]string{
		"direct": "direct", "bypass": "NO_PROXY", "unknown": "route",
		"environment": "environment", "explicit": "configured proxy", "inherited": "transport proxy",
	} {
		t.Run(string(route), func(t *testing.T) {
			outcome := &AttemptOutcome{Stage: "handshake", Code: "upgrade_rejected", Status: 403, Safety: ReplayTerminal, ProxyRoute: route}
			d := DiagnoseFailure(fmt.Errorf("provider: %w", outcome))
			assert.Equal(t, "PERMISSION_DENIED", d.ErrorCode)
			assert.False(t, d.Retryable)
			assert.Contains(t, d.NextAction, "WebSocket")
			assert.Contains(t, d.NextAction, "403")
			assert.Contains(t, d.NextAction, hint)
			assert.Contains(t, d.NextAction, "Upgrade")
			assert.Contains(t, d.NextAction, "model access")
			if route == "direct" {
				assert.Contains(t, d.NextAction, "proxy")
				assert.Contains(t, d.NextAction, "egress")
				assert.Less(t, strings.Index(d.NextAction, "proxy"), strings.Index(d.NextAction, "Upgrade"))
			} else {
				assert.NotContains(t, d.NextAction, "direct")
			}
		})
	}
	for _, err := range []error{
		newProviderHTTPError(403, "Forbidden", nil),
		&AttemptOutcome{Stage: "handshake", Status: 401, Safety: ReplayTerminal},
		&AttemptOutcome{Stage: "read", Status: 403, Safety: ReplayTerminal},
	} {
		d := DiagnoseFailure(err)
		assert.Equal(t, "PERMISSION_DENIED", d.ErrorCode)
		assert.Equal(t, "Verify provider credentials and model access before retrying.", d.NextAction)
	}
}

func TestDiagnoseFailureFailsFastForExpiredProviderCredential(t *testing.T) {
	tests := []error{
		&AttemptOutcome{Stage: "handshake", Status: 403, Safety: ReplayTerminal, ErrorCode: "API_KEY_EXPIRED"},
		newProviderHTTPError(http.StatusForbidden, `{"error":{"code":"API_KEY_EXPIRED","message":"API key expired"}}`, nil),
		fmt.Errorf("provider rejected request: API_KEY_EXPIRED"),
	}
	for _, err := range tests {
		diagnostic := DiagnoseFailure(err)
		assert.Equal(t, "PERMISSION_DENIED", diagnostic.ErrorCode)
		assert.False(t, diagnostic.Retryable)
		assert.Contains(t, strings.ToLower(diagnostic.NextAction), "expired provider credential")
		assert.Contains(t, strings.ToLower(diagnostic.NextAction), "do not retry with the same credential")
	}
}

func TestClassifyRetryableLLMErrorWithRules_ConfiguredStopUsesStructuredCode(t *testing.T) {
	decision := classifyRetryableLLMErrorWithRules(retryPolicyTestError{
		message: "provider rejected request",
		code:    "account_resource_exhausted",
	}, []RetryRule{
		{
			Name:    "resource_exhausted_stop",
			Enabled: true,
			Action:  RetryRuleActionStop,
			ErrorCode: RetryErrorCodeMatcher{
				Codes: []string{"account_resource_exhausted"},
			},
		},
	})

	assert.False(t, decision.Retryable)
	assert.Equal(t, "resource_exhausted_stop", decision.Reason)
}

func TestClassifyRetryableLLMError_ToolOutputMissingIsNeverRetried(t *testing.T) {
	err := newProviderHTTPError(http.StatusBadRequest,
		`{"error":{"code":"tool_output_missing","message":"A tool call is missing its matching output"}}`,
		nil)
	retryRule := RetryRule{
		Name:    "retry_all_400s",
		Enabled: true,
		Action:  RetryRuleActionRetry,
		StatusCode: RetryStatusCodeMatcher{
			Codes: []int{http.StatusBadRequest},
		},
	}

	decision := classifyRetryableLLMErrorWithRules(err, []RetryRule{retryRule})
	assert.False(t, decision.Retryable,
		"the deterministic tool trace defect must take precedence over RetryRule")
	assert.Equal(t, "invalid_request", decision.Reason)
	assert.False(t, isRetryableProviderResponseError(err))
	assert.Equal(t, "UPSTREAM_INVALID_REQUEST", ClassifyFailureCode(err))

	diagnostic := DiagnoseFailure(err)
	assert.False(t, diagnostic.Retryable)
	assert.Equal(t, "UPSTREAM_INVALID_REQUEST", diagnostic.ErrorCode)
	assert.Contains(t, diagnostic.NextAction, "matching tool output")
	assert.Contains(t, diagnostic.NextAction, "do not retry the unchanged request")
}

func TestClassifyRetryableLLMError_ToolTraceValidationErrorsStayTerminalWhenWrapped(t *testing.T) {
	local := fmt.Errorf("codex request rejected: %w",
		fmt.Errorf("codex_tool_trace_invalid: duplicate tool call_id %q", "call_1"))
	wrapped := fmt.Errorf("provider response wrapper: %w", local)

	decision := classifyRetryableLLMError(wrapped)
	assert.False(t, decision.Retryable)
	assert.Equal(t, "invalid_request", decision.Reason)
	assert.False(t, isRetryableProviderResponseError(wrapped))
	assert.Equal(t, "UPSTREAM_INVALID_REQUEST", ClassifyFailureCode(wrapped))
}

func TestClassifyRetryableLLMError_DoesNotRetryContextOverflowBehind5xx(t *testing.T) {
	tests := []string{
		"HTTP 502: Your input exceeds the context window of this model.",
		"HTTP 502: input exceeds the context length limit",
		"HTTP 503: input is too long for the context window",
	}
	for _, message := range tests {
		t.Run(message, func(t *testing.T) {
			decision := classifyRetryableLLMError(fmt.Errorf("%s", message))
			assert.False(t, decision.Retryable)
			assert.Equal(t, "non_retryable_response", decision.Reason)
		})
	}
}

func TestIsContextWindowErrorSupportsAgentLevelRecovery(t *testing.T) {
	for _, message := range []string{
		"context_length_exceeded",
		"HTTP 502: Your input exceeds the context window of this model",
		"maximum context length is 128000 tokens",
		"prompt is too long",
		// 2026-10-11 incident (commandgo/ling-3.1-flash): the provider 400
		// body embedded the input size and the model window.
		`HTTP 400: {"error":{"message":"{\"code\":\"500\",\"message\":\"{code=400, message=The input (262948 tokens) is longer than the model's context length (262144 tokens)., param=null, type=BadRequestError, integerCode=400}"}}`,
	} {
		require.True(t, IsContextWindowError(fmt.Errorf("%s", message)), message)
	}
	require.False(t, IsContextWindowError(fmt.Errorf("HTTP 502: upstream unavailable")))
}

func TestParseContextWindowExceededReadsProviderNumbers(t *testing.T) {
	err := fmt.Errorf(`HTTP 400: {"error":{"message":"{\"code\":\"500\",\"message\":\"{code=400, message=The input (262948 tokens) is longer than the model's context length (262144 tokens)., param=null, type=BadRequestError, integerCode=400} trace_id: abc\"}"}}`)
	input, window, ok := ParseContextWindowExceeded(err)
	require.True(t, ok)
	assert.Equal(t, 262948, input)
	assert.Equal(t, 262144, window)

	_, _, ok = ParseContextWindowExceeded(fmt.Errorf("HTTP 400: invalid request"))
	assert.False(t, ok)
	_, _, ok = ParseContextWindowExceeded(nil)
	assert.False(t, ok)
}

func TestParseMaxTokensLimitError_AnthropicClaudeFableStyle(t *testing.T) {
	err := fmt.Errorf(`HTTP 400: {"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 131072 > 128000, which is the maximum allowed number of output tokens for claude-fable-5"}}`)
	limit, ok := ParseMaxTokensLimitError(err)
	require.True(t, ok)
	assert.Equal(t, 128000, limit)
	assert.True(t, IsMaxTokensLimitError(err))
}

func TestApplyMaxTokensLimitRecovery_LowersBudgetOnce(t *testing.T) {
	current := 131072
	err := fmt.Errorf("max_tokens: 131072 > 128000, which is the maximum allowed number of output tokens for claude-fable-5")
	require.True(t, applyMaxTokensLimitRecovery(&current, err))
	assert.Equal(t, 128000, current)
	// Already at or below the limit — do not recover again.
	require.False(t, applyMaxTokensLimitRecovery(&current, err))
	assert.Equal(t, 128000, current)
}

func TestApplyMaxTokensLimitRecovery_IgnoresUnrelatedErrors(t *testing.T) {
	current := 131072
	require.False(t, applyMaxTokensLimitRecovery(&current, fmt.Errorf("HTTP 429: rate limit exceeded")))
	assert.Equal(t, 131072, current)
}

func TestParseMaxTokensLimitError_AlternateForms(t *testing.T) {
	for _, message := range []string{
		"max_tokens must be <= 64000",
		"max_output_tokens at most 8192",
		"maximum allowed number of output tokens for claude-sonnet-4-6 is 128000",
	} {
		limit, ok := ParseMaxTokensLimitError(fmt.Errorf("%s", message))
		require.True(t, ok, message)
		require.Greater(t, limit, 0, message)
	}
	_, ok := ParseMaxTokensLimitError(fmt.Errorf("invalid_request_error: unknown parameter"))
	require.False(t, ok)
}

func TestParseRetryAfterHeaderValue_ParsesSecondsAndHTTPDate(t *testing.T) {
	now := time.Date(2026, time.April, 26, 10, 0, 0, 0, time.UTC)

	delay, ok := parseRetryAfterHeaderValue("0.25", now)
	require.True(t, ok)
	assert.Equal(t, 250*time.Millisecond, delay)

	delay, ok = parseRetryAfterHeaderValue(now.Add(2*time.Second).Format(http.TimeFormat), now)
	require.True(t, ok)
	assert.Equal(t, 2*time.Second, delay)
}

func TestDecisionDelayFromServerHint_PrefersRetryAfterHeaderHint(t *testing.T) {
	err := newProviderHTTPError(http.StatusTooManyRequests, `{"error":{"message":"rate limit reached"}}`, http.Header{
		"Retry-After": []string{"0.05"},
	})
	assert.Equal(t, 50*time.Millisecond, decisionDelayFromServerHint(err))
}

func TestDecisionDelayFromServerHint_UsesHTTPBodyRetryAfterHint(t *testing.T) {
	err := newProviderHTTPError(http.StatusTooManyRequests, `{"error":{"retry_after_ms":125}}`, nil)
	assert.Equal(t, 125*time.Millisecond, decisionDelayFromServerHint(err))
}

func TestRetryAfterDelayFromHeader_ParsesRetryAfterMillisecondsHeader(t *testing.T) {
	delay, ok := retryAfterDelayFromHeader(http.Header{
		"Retry-After-Ms": []string{"125"},
	}, time.Time{})
	require.True(t, ok)
	assert.Equal(t, 125*time.Millisecond, delay)
}

func TestRetryAfterDelayFromBody_ParsesNestedRetryAfterFields(t *testing.T) {
	delay, ok := retryAfterDelayFromBody(`{"error":{"retry_after_ms":125}}`)
	require.True(t, ok)
	assert.Equal(t, 125*time.Millisecond, delay)

	delay, ok = retryAfterDelayFromBody(`{"error":{"details":{"retry_after":"0.25"}}}`)
	require.True(t, ok)
	assert.Equal(t, 250*time.Millisecond, delay)
}

func TestNewProviderRetryPolicy_UsesConfiguredTuning(t *testing.T) {
	// Randomization: -1 显式关闭抖动（默认已改为 codex 式 ±10%），
	// 精确断言保持可读。
	policy := newProviderRetryPolicy(3, 0, RetryTuning{
		BaseDelay:     400 * time.Millisecond,
		MaxDelay:      3 * time.Second,
		Multiplier:    1.5,
		Randomization: -1,
	}, nil)

	assert.Equal(t, 3, policy.MaxAttempts)
	assert.Equal(t, 400*time.Millisecond, policy.BaseDelay)
	assert.Equal(t, 3*time.Second, policy.MaxDelay)
	assert.Equal(t, 1.5, policy.Multiplier)
	assert.Equal(t, 400*time.Millisecond, policy.delayForDecision(1, policy.decisionForError(fmt.Errorf("HTTP 500"))))
	assert.Equal(t, 600*time.Millisecond, policy.delayForDecision(2, policy.decisionForError(fmt.Errorf("HTTP 500"))))
}

func TestRetryPolicy_UsesConfiguredStaircaseAndRepeatsFinalDelay(t *testing.T) {
	schedule := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 3 * time.Minute, 5 * time.Minute}
	policy := newProviderRetryPolicy(-1, 0, RetryTuning{
		Schedule:      schedule,
		MaxDelay:      6 * time.Minute,
		Randomization: -1, // 关闭默认抖动，精确断言 schedule 值
	}, nil)
	decision := policy.decisionForError(fmt.Errorf("HTTP 503: upstream unavailable"))

	require.Zero(t, policy.MaxAttempts)
	require.Zero(t, policy.DefaultMaxAttempts)
	for index, expected := range schedule {
		require.Equal(t, expected, policy.delayForDecision(index+1, decision))
	}
	require.Equal(t, 5*time.Minute, policy.delayForDecision(6, decision))
	require.True(t, retryAttemptAllowed(policy.MaxAttempts, 1_000_000))
}

func TestRetryPolicy_ServerHintCanExtendButNotShortenSchedule(t *testing.T) {
	policy := newProviderRetryPolicy(-1, 0, RetryTuning{
		Schedule:      []time.Duration{30 * time.Second, time.Minute},
		MaxDelay:      2 * time.Minute,
		Randomization: -1, // 关闭默认抖动，精确断言 schedule 值
	}, nil)

	require.Equal(t, 30*time.Second, policy.delayForDecision(1, retryDecision{Delay: time.Second}))
	require.Equal(t, 90*time.Second, policy.delayForDecision(1, retryDecision{Delay: 90 * time.Second}))
}

func TestRetryTuning_UnsetRandomizationDefaultsToCodexStyleJitter(t *testing.T) {
	// 对齐 codex-rs backoff()（retry.rs）的固定 ±10% jitter：未配置时默认 0.1。
	assert.Equal(t, 0.1, RetryTuning{}.normalized().Randomization)
	assert.Equal(t, 0.1, RetryTuning{BaseDelay: 400 * time.Millisecond}.normalized().Randomization)
	// 显式配置被尊重。
	assert.Equal(t, 0.25, RetryTuning{Randomization: 0.25}.normalized().Randomization)
	// 显式负值是关闭开关。
	assert.Zero(t, RetryTuning{Randomization: -1}.normalized().Randomization)
	// 超过 1 被钳制。
	assert.Equal(t, 1.0, RetryTuning{Randomization: 1.5}.normalized().Randomization)
}

func TestRetryPolicy_DefaultJitterBoundsBackoffWithinTenPercent(t *testing.T) {
	policy := newProviderRetryPolicy(3, 0, RetryTuning{
		BaseDelay:  400 * time.Millisecond,
		MaxDelay:   10 * time.Second,
		Multiplier: 2.0,
	}, nil)
	decision := policy.decisionForError(fmt.Errorf("HTTP 500: upstream unavailable"))

	original := retryPolicyRandomFloat64
	defer func() { retryPolicyRandomFloat64 = original }()

	// factor = 1 - 0.1 = 0.9 → 360ms。
	retryPolicyRandomFloat64 = func() float64 { return 0 }
	assert.Equal(t, 360*time.Millisecond, policy.delayForDecision(1, decision))

	// factor = 1 + 0.1 = 1.1 → 440ms。
	retryPolicyRandomFloat64 = func() float64 { return 1 }
	assert.Equal(t, 440*time.Millisecond, policy.delayForDecision(1, decision))
}

func TestRetryPolicy_NegativeRandomizationDisablesJitter(t *testing.T) {
	policy := newProviderRetryPolicy(3, 0, RetryTuning{
		BaseDelay:     400 * time.Millisecond,
		MaxDelay:      10 * time.Second,
		Multiplier:    2.0,
		Randomization: -1,
	}, nil)
	decision := policy.decisionForError(fmt.Errorf("HTTP 500: upstream unavailable"))

	original := retryPolicyRandomFloat64
	defer func() { retryPolicyRandomFloat64 = original }()
	// 若抖动仍启用，rand=1 会把 400ms 放大到 440ms。
	retryPolicyRandomFloat64 = func() float64 { return 1 }
	assert.Equal(t, 400*time.Millisecond, policy.delayForDecision(1, decision))
}

func TestRetryPolicy_KeepsRuleAttemptLimitsErrorSpecific(t *testing.T) {
	rules := []RetryRule{
		{
			Name:       "rate_limit_retry",
			Enabled:    true,
			MaxRetries: 10,
			Keyword: RetryKeywordMatcher{
				Values: []string{"rate limit"},
			},
		},
		{
			Name:       "http_5xx_retry",
			Enabled:    true,
			MaxRetries: 3,
			StatusCode: RetryStatusCodeMatcher{
				Range: "500-504",
			},
		},
	}

	policy := newProviderRetryPolicy(3, 0, RetryTuning{}, rules)
	assert.Equal(t, 10, policy.MaxAttempts)
	assert.Equal(t, 3, policy.DefaultMaxAttempts)
	assert.Equal(t, 3, policy.initialMaxAttempts())

	transportDecision := policy.decisionForError(fmt.Errorf("Post https://example.test: net/http: TLS handshake timeout"))
	require.True(t, transportDecision.Retryable)
	assert.Equal(t, "transport", transportDecision.Reason)
	assert.Equal(t, 3, policy.maxAttemptsForDecision(transportDecision))

	rateLimitDecision := policy.decisionForError(fmt.Errorf("HTTP 429: rate limit reached"))
	require.True(t, rateLimitDecision.Retryable)
	assert.Equal(t, "rate_limit_retry", rateLimitDecision.Reason)
	assert.Equal(t, 10, policy.maxAttemptsForDecision(rateLimitDecision))

	serverDecision := policy.decisionForError(fmt.Errorf("HTTP 503: upstream unavailable"))
	require.True(t, serverDecision.Retryable)
	assert.Equal(t, "http_5xx_retry", serverDecision.Reason)
	assert.Equal(t, 3, policy.maxAttemptsForDecision(serverDecision))
}

func TestApplyRequestRetryPolicy_DisablesConfiguredAndRuleRetries(t *testing.T) {
	policy := newProviderRetryPolicy(3, 0, RetryTuning{}, []RetryRule{{
		Name:       "rate_limit_retry",
		Enabled:    true,
		MaxRetries: 10,
		Keyword: RetryKeywordMatcher{
			Values: []string{"rate limit"},
		},
	}})

	policy = applyRequestRetryPolicy(policy, map[string]interface{}{MetadataKeyDisableRetries: true})
	require.Equal(t, 1, policy.MaxAttempts)
	require.Equal(t, 1, policy.DefaultMaxAttempts)
	require.Empty(t, policy.Rules)

	result, err := prepareRetry(context.Background(), policy, time.Now(), 1, fmt.Errorf("HTTP 429: rate limit reached"), retryExecutionMeta{})
	require.NoError(t, err)
	require.False(t, result.Retry)
	require.Equal(t, 1, result.MaxAttempts)
}

func TestRetryPolicy_DefaultAttemptLimitWithoutRulesRemainsUnchanged(t *testing.T) {
	providerPolicy := newProviderRetryPolicy(3, 0, RetryTuning{}, nil)
	assert.Equal(t, 3, providerPolicy.MaxAttempts)
	assert.Equal(t, 3, providerPolicy.DefaultMaxAttempts)
	assert.Equal(t, 3, providerPolicy.maxAttemptsForDecision(providerPolicy.decisionForError(fmt.Errorf("temporary failure"))))

	runtimePolicy := newRuntimeRetryPolicy(2, 0, RetryTuning{}, nil)
	assert.Equal(t, 3, runtimePolicy.MaxAttempts)
	assert.Equal(t, 3, runtimePolicy.DefaultMaxAttempts)
	assert.Equal(t, 3, runtimePolicy.maxAttemptsForDecision(runtimePolicy.decisionForError(fmt.Errorf("temporary failure"))))
}

func TestPrepareRetry_UsesTheLimitForTheCurrentErrorClass(t *testing.T) {
	policy := newProviderRetryPolicy(3, 0, RetryTuning{}, []RetryRule{
		{
			Name:       "rate_limit_retry",
			Enabled:    true,
			MaxRetries: 10,
			Keyword: RetryKeywordMatcher{
				Values: []string{"rate limit"},
			},
		},
	})

	transportResult, err := prepareRetry(context.Background(), policy, time.Now(), 3, fmt.Errorf("TLS handshake timeout"), retryExecutionMeta{})
	require.NoError(t, err)
	assert.Equal(t, 3, transportResult.MaxAttempts)
	assert.False(t, transportResult.Retry)

	rateLimitResult, err := prepareRetry(context.Background(), policy, time.Now(), 3, fmt.Errorf("HTTP 429: rate limit reached"), retryExecutionMeta{})
	require.NoError(t, err)
	assert.Equal(t, 10, rateLimitResult.MaxAttempts)
	assert.True(t, rateLimitResult.Retry)
}

func TestClassifyRetryableLLMErrorWithRules_MatchesKeywordRule(t *testing.T) {
	decision := classifyRetryableLLMErrorWithRules(fmt.Errorf("stream closed before response.completed"), []RetryRule{
		{
			Name:              "codex_request_timeout_retry",
			Enabled:           true,
			MaxRetries:        4,
			RetryDelay:        1200 * time.Millisecond,
			BackoffMultiplier: 1.7,
			Keyword: RetryKeywordMatcher{
				Values: []string{"stream closed before response.completed"},
			},
		},
	})

	assert.True(t, decision.Retryable)
	assert.Equal(t, "codex_request_timeout_retry", decision.Reason)
	assert.Equal(t, 4, decision.MaxAttempts)
	assert.Equal(t, 1200*time.Millisecond, decision.BaseDelay)
	assert.Equal(t, 1.7, decision.Multiplier)
}

func TestClassifyRetryableLLMErrorWithRules_MatchesStatusCodeRule(t *testing.T) {
	decision := classifyRetryableLLMErrorWithRules(fmt.Errorf("HTTP 503: upstream temporarily unavailable"), []RetryRule{
		{
			Name:       "http_5xx_retry",
			Enabled:    true,
			MaxRetries: 3,
			StatusCode: RetryStatusCodeMatcher{
				Range: "500-504",
			},
		},
	})

	assert.True(t, decision.Retryable)
	assert.Equal(t, "http_5xx_retry", decision.Reason)
	assert.Equal(t, 3, decision.MaxAttempts)
}

func TestClassifyRetryableLLMErrorWithRules_MatchesErrorCodeRule(t *testing.T) {
	decision := classifyRetryableLLMErrorWithRules(retryPolicyTestError{message: "upstream requested retry", code: "rate_limit_exceeded"}, []RetryRule{
		{
			Name:       "rate_limit_retry",
			Enabled:    true,
			MaxRetries: 10,
			ErrorCode: RetryErrorCodeMatcher{
				Codes: []string{"rate_limit_exceeded"},
			},
		},
	})

	assert.True(t, decision.Retryable)
	assert.Equal(t, "rate_limit_retry", decision.Reason)
	assert.Equal(t, 10, decision.MaxAttempts)
}

// TestReasoningOnlyStopVsBudgetSplit 固化「只输出思维链」的两条处置路径：stop 型
// （模型自认为已答完）不再由 provider 内层做同 prompt 重采样，改由 agent loop 用
// 反馈回注改写 prompt 后再请求；length 型保留重采样 + 预算升级（8k→16k→32k→64k）。
// 分类本身必须保持可重试：外层 runtime 重试与 turn 级重跑的杠杆不能被削弱。
func TestReasoningOnlyStopVsBudgetSplit(t *testing.T) {
	stopErr := fmt.Errorf("reasoning_only_empty_reply: stream ended with reasoning only and no substantive output: finish_reason=stop")
	require.True(t, IsReasoningOnlyReplyError(stopErr))
	require.Equal(t, "stop", ReasoningOnlyReplyFinishReason(stopErr))
	require.True(t, isReasoningOnlyStopReply(stopErr))
	require.False(t, isReasoningOnlyEmptyReplyRetryable(stopErr))
	decision := classifyRetryableLLMError(stopErr)
	require.True(t, decision.Retryable, "分类保持可重试：外层 runtime 重试与 turn 级重跑不能被削弱")
	require.Equal(t, "reasoning_only_empty_reply", decision.Reason)

	lengthErr := fmt.Errorf("reasoning_only_empty_reply: stream ended with reasoning only and no substantive output: finish_reason=length")
	require.True(t, IsReasoningOnlyReplyError(lengthErr))
	require.False(t, isReasoningOnlyStopReply(lengthErr))
	require.True(t, isReasoningOnlyEmptyReplyRetryable(lengthErr), "length 型继续吃重采样与预算升级")

	// 没有 finish_reason 取证（旧路径 / 聚合层未记录）时保持既有行为：仍可重采样，
	// 避免把「无取证」误判成「模型已答完」。
	unknownErr := fmt.Errorf("reasoning_only_empty_reply: stream ended with reasoning only and no substantive output")
	require.True(t, IsReasoningOnlyReplyError(unknownErr))
	require.Empty(t, ReasoningOnlyReplyFinishReason(unknownErr))
	require.False(t, isReasoningOnlyStopReply(unknownErr))
	require.True(t, isReasoningOnlyEmptyReplyRetryable(unknownErr))

	// 非流式的类型化错误走 finishReason 字段，且 wrap 链逐层判定（runtime 的
	// retryExhaustedError 会吞掉内层分类）。
	typed := &reasoningOnlyEmptyReplyError{finishReason: "stop"}
	wrapped := fmt.Errorf("LLM call failed after retries: %w", typed)
	require.Equal(t, "stop", ReasoningOnlyReplyFinishReason(wrapped))
	require.True(t, isReasoningOnlyStopReply(wrapped))
	require.Contains(t, wrapped.Error(), "finish_reason=stop")

	// 其它退化类别不受影响。
	require.False(t, IsReasoningOnlyReplyError(fmt.Errorf("empty_reply: stream ended without substantive output")))
	require.False(t, isReasoningOnlyStopReply(fmt.Errorf("truncated_tool_call: incomplete tool call markup")))
}

func TestValidateStreamingAggregateResponse_ClassifiesReasoningOnlyContentInspectionAndEmptyReply(t *testing.T) {
	reasoningOnlyErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"reasoning_content":"先确认上下文。"},"finish_reason":"stop"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{
		"reasoning_content": "先确认上下文。",
	})
	require.Error(t, reasoningOnlyErr)
	assert.Contains(t, reasoningOnlyErr.Error(), "reasoning_only_empty_reply")
	assert.True(t, classifyRetryableLLMError(reasoningOnlyErr).Retryable)
	assert.Equal(t, "reasoning_only_empty_reply", classifyRetryableLLMError(reasoningOnlyErr).Reason)

	codexReasoningOnlyErr := validateStreamingAggregateResponse("codex", []byte(strings.Join([]string{
		"event: response.completed",
		`data: {"type":"response.completed","response":{"id":"resp_1","stop_reason":"stop"}}`,
	}, "\n\n")), map[string]interface{}{
		"reasoning": "先确认上下文。",
	})
	require.Error(t, codexReasoningOnlyErr)
	assert.Contains(t, codexReasoningOnlyErr.Error(), "reasoning_only_empty_reply")
	assert.True(t, classifyRetryableLLMError(codexReasoningOnlyErr).Retryable)
	assert.Equal(t, "reasoning_only_empty_reply", classifyRetryableLLMError(codexReasoningOnlyErr).Reason)

	codexImageGenerationErr := validateStreamingAggregateResponse("codex", []byte(strings.Join([]string{
		"event: response.completed",
		`data: {"type":"response.completed","response":{"id":"resp_img_1","stop_reason":"stop"}}`,
	}, "\n\n")), map[string]interface{}{
		"response_output_items": []map[string]interface{}{
			{
				"type":           "image_generation_call",
				"id":             "img:1",
				"status":         "completed",
				"revised_prompt": "a tiny robot",
			},
		},
	})
	require.NoError(t, codexImageGenerationErr)

	streamInterruptedErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{}}]}`,
	}, "\n\n")), map[string]interface{}{})
	require.Error(t, streamInterruptedErr)
	assert.Contains(t, streamInterruptedErr.Error(), "stream_interrupted")
	assert.True(t, classifyRetryableLLMError(streamInterruptedErr).Retryable)
	assert.Equal(t, "stream_interrupted", classifyRetryableLLMError(streamInterruptedErr).Reason)

	nullFinishReasonErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`,
		`event: error`,
		`data: {"error":{"message":"Upstream request failed","type":"upstream_error"}}`,
	}, "\n\n")), map[string]interface{}{
		"content": "partial",
	})
	require.Error(t, nullFinishReasonErr)
	assert.Contains(t, nullFinishReasonErr.Error(), "stream_interrupted")
	assert.True(t, classifyRetryableLLMError(nullFinishReasonErr).Retryable)
	assert.Equal(t, "stream_interrupted", classifyRetryableLLMError(nullFinishReasonErr).Reason)

	finishReasonWithoutDoneErr := validateStreamingAggregateResponse("openai", []byte(
		`data: {"choices":[{"index":0,"delta":{"content":"complete"},"finish_reason":"stop"}]}`,
	), map[string]interface{}{
		"content":       "complete",
		"finish_reason": "stop",
	})
	require.NoError(t, finishReasonWithoutDoneErr)

	contentInspectionErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"error":{"code":"data_inspection_failed","message":"Output data may contain inappropriate content."}}`,
	}, "\n\n")), map[string]interface{}{})
	require.Error(t, contentInspectionErr)
	assert.Contains(t, contentInspectionErr.Error(), "content_inspection_failed")
	assert.False(t, classifyRetryableLLMError(contentInspectionErr).Retryable)
	assert.Equal(t, "content_inspection_failed", classifyRetryableLLMError(contentInspectionErr).Reason)

	emptyReplyErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{})
	require.Error(t, emptyReplyErr)
	assert.Contains(t, emptyReplyErr.Error(), "empty_reply")
	assert.True(t, classifyRetryableLLMError(emptyReplyErr).Retryable)
	assert.Equal(t, "empty_reply", classifyRetryableLLMError(emptyReplyErr).Reason)

	truncatedToolCallErr := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"content":"<tool_call>write<arg_key>file_path</arg_key><arg_value>C:\\temp\\chapter7.md</arg_value><arg_key>content</arg_key><arg_value># 第7章"},"finish_reason":"length"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{
		"content":       `<tool_call>write<arg_key>file_path</arg_key><arg_value>C:\temp\chapter7.md</arg_value><arg_key>content</arg_key><arg_value># 第7章`,
		"finish_reason": "length",
	})
	require.Error(t, truncatedToolCallErr)
	assert.Contains(t, truncatedToolCallErr.Error(), "truncated_tool_call")
	truncatedDecision := classifyRetryableLLMError(truncatedToolCallErr)
	assert.True(t, truncatedDecision.Retryable,
		"a truncated tool call is a sampling/completion-budget failure: the next sample may complete the call")
	assert.Equal(t, "truncated_tool_call", truncatedDecision.Reason)

	// 预算耗尽（连续退化上限/外层 MaxAttempts）后仍按 cause 还原为可重试，
	// 且错误码与 NextAction 不再误导为"修正 provider 请求参数"。
	truncatedExhausted := markRetryExhausted(
		"streaming aggregate call aborted after repeated degenerate replies", 3, truncatedToolCallErr)
	truncatedDiag := DiagnoseFailure(truncatedExhausted)
	assert.Equal(t, "UPSTREAM_INVALID_RESPONSE", truncatedDiag.ErrorCode)
	assert.True(t, truncatedDiag.Retryable)
	assert.Contains(t, truncatedDiag.NextAction, "never execute the incomplete tool call")
	assert.NotContains(t, truncatedDiag.NextAction, "Correct the provider request")
}

func TestOpenAIStreamBodyHasCompletionRecognizesNamedTerminalEvents(t *testing.T) {
	for _, eventType := range []string{"done", "response.completed", "response.done"} {
		body := "event: " + eventType + "\ndata: {}\n\n"
		assert.True(t, openAIStreamBodyHasCompletion(body), eventType)
	}
	assert.False(t, openAIStreamBodyHasCompletion("event: error\ndata: {\"error\":{}}\n\n"))
}

func TestCodexStreamBodyHasCompletionParsesLifecycleEvents(t *testing.T) {
	for _, eventType := range []string{
		"response.completed",
		"response.done",
		"response.failed",
		"response.incomplete",
		"response.cancelled",
	} {
		body := "event: " + eventType + "\ndata: {\"type\":\"" + eventType + "\"}\n\n"
		assert.True(t, codexStreamBodyHasCompletion(body), eventType)
	}
	assert.True(t, codexStreamBodyHasCompletion("data: {\"type\":\"response.completed\"}\n\n"))
	assert.False(t, codexStreamBodyHasCompletion("data: {\"type\":\"response.output_text.delta\",\"delta\":\"response.completed\"}\n\n"))
}

func TestValidateAssistantMessageSemanticsRejectsUnsafeToolCallsAndClassifiesFinishReasons(t *testing.T) {
	err := validateAssistantMessageSemantics(map[string]interface{}{
		"finish_reason": "tool_calls",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing_tool_call")
	assert.True(t, classifyRetryableLLMError(err).Retryable)
	assert.Equal(t, "malformed_tool_call", classifyRetryableLLMError(err).Reason)

	err = validateAssistantMessageSemantics(map[string]interface{}{
		"finish_reason": "tool_calls",
		"tool_calls": []map[string]interface{}{{
			"id": "call_1",
			"function": map[string]interface{}{
				"name":      "write",
				"arguments": `{"content":"truncated`,
			},
		}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_tool_arguments")
	// invalid_tool_arguments 按退化采样重试：参数被 completion 预算截断或不是
	// JSON 对象是模型输出的随机退化，重采样有机会拿到合法参数。走短退避
	// （degenerateOutputRetryMaxDelay，2s 上限）：语法类最多 1 次同预算重采样
	// （trackMalformedSyntaxResample，P0-3b），真截断则走预算扩容；
	// 重试耗尽后执行层 re-prompt（附 schema）仍是第二恢复通道。
	malformedDecision := classifyRetryableLLMError(err)
	assert.True(t, malformedDecision.Retryable)
	assert.Equal(t, "invalid_tool_arguments", malformedDecision.Reason)
	assert.True(t, isDegenerateOutputRetryReason(malformedDecision.Reason))
	// 退化采样只在本层重采样，不做外层 handoff：否则三层循环会把同一个非法
	// 样本各自重放满预算（见 retry-architecture §4.3 的 handoff 白名单）。
	assert.False(t, isHandoffEligibleError(err))

	// invalid_tool_call（缺函数名等结构性缺陷）与 invalid_tool_arguments 同类：
	// unsee 中转在纯文本收尾 chunk 附带空 function_call 占位对象导致流被误判
	// 缺名，换一次采样即可恢复；因此同样按退化采样治理（短退避 + 连续收敛 +
	// 不 handoff），不能落回 default_retryable 烧穿完整指数退避预算。
	namelessCall := fmt.Errorf("openai_stream_protocol_error: code=invalid_tool_call: tool call 0 is missing a function name")
	namelessDecision := classifyRetryableLLMError(namelessCall)
	assert.True(t, namelessDecision.Retryable)
	assert.Equal(t, "invalid_tool_arguments", namelessDecision.Reason)
	assert.True(t, isDegenerateOutputRetryReason(namelessDecision.Reason))
	assert.False(t, isHandoffEligibleError(namelessCall))

	contentFilterErr := validateAssistantMessageSemantics(map[string]interface{}{
		"finish_reason": "content_filter",
	})
	require.Error(t, contentFilterErr)
	assert.False(t, classifyRetryableLLMError(contentFilterErr).Retryable)
	assert.Equal(t, "content_filter", classifyRetryableLLMError(contentFilterErr).Reason)
	assert.Equal(t, "CONTENT_FILTERED", ClassifyFailureCode(contentFilterErr))

	resourceErr := validateAssistantMessageSemantics(map[string]interface{}{
		"finish_reason": "insufficient_system_resource",
	})
	require.Error(t, resourceErr)
	assert.True(t, classifyRetryableLLMError(resourceErr).Retryable)
	assert.Equal(t, "insufficient_system_resource", classifyRetryableLLMError(resourceErr).Reason)
}

type retryPolicyTestError struct {
	message string
	code    string
}

func (e retryPolicyTestError) Error() string {
	return e.message
}

func (e retryPolicyTestError) RetryErrorCode() string {
	return e.code
}

// TestRetryAttemptsCeiling mirrors codex-rs MAX_REQUEST_MAX_RETRIES=100: any
// positive budget above the ceiling is clamped, while unlimited (-1) and
// disabled (0) budgets pass through unchanged.
func TestRetryAttemptsCeiling(t *testing.T) {
	require.Equal(t, -1, clampRetryAttempts(-1))
	require.Equal(t, 0, clampRetryAttempts(0))
	require.Equal(t, 100, clampRetryAttempts(100))
	require.Equal(t, 100, clampRetryAttempts(500))

	policy := newProviderRetryPolicy(500, 4, RetryTuning{}, nil)
	require.Equal(t, 100, policy.MaxAttempts, "business budget must be clamped to 100")
	require.Equal(t, 100, policy.DefaultMaxAttempts)
	require.Equal(t, 4, policy.MaxTransportAttempts)

	policy = newProviderRetryPolicy(10, 500, RetryTuning{}, nil)
	require.Equal(t, 10, policy.MaxAttempts)
	require.Equal(t, 100, policy.MaxTransportAttempts, "transport budget must be clamped to 100")

	policy = newProviderRetryPolicy(10, 0, RetryTuning{}, nil)
	require.Equal(t, 0, policy.MaxTransportAttempts, "0 means the transport budget is not enabled")

	policy = newProviderRetryPolicy(10, -1, RetryTuning{}, nil)
	require.Equal(t, 0, policy.MaxTransportAttempts, "-1 means unlimited transport retries")
}

func TestClassifyRetryableLLMError_UsageLimitIsQuotaExhausted(t *testing.T) {
	// opencode.ai GoUsageLimitError：月度限额已用完，重试无意义，必须
	// 立即失败而不是按服务端 hint 等待数小时（曾实测 retry_delay 47.8h）。
	decision := classifyRetryableLLMError(fmt.Errorf("HTTP 429: {\"type\":\"error\",\"error\":{\"type\":\"GoUsageLimitError\",\"message\":\"Monthly usage limit reached. Resets in 1 day. To continue using this model now, enable usage from your available balance: https://opencode.ai/workspace/x/go\"}}"))
	assert.False(t, decision.Retryable)
	assert.Equal(t, "quota_exhausted", decision.Reason)
}

func TestClassifyRetryableLLMError_RescuesTransient4xxStatuses(t *testing.T) {
	// 网关会把上游瞬时故障包在 4xx 里（自建网关/反代尤其常见）。报文里出现
	// 显式瞬时信号时按可重试处理，否则重放机会被裸状态码吞掉。
	for _, body := range []string{
		"bad gateway: upstream connect error",
		"upstream connect error: no healthy upstream",
		"service unavailable",
		"overloaded",
		"connection aborted",
		"i/o timeout",
	} {
		err := newProviderHTTPError(http.StatusBadRequest, body, nil)
		decision := classifyRetryableLLMError(err)
		assert.True(t, decision.Retryable, body)
		assert.Equal(t, "transient_stream_or_server", decision.Reason, body)
		assert.Equal(t, "UPSTREAM_UNAVAILABLE", ClassifyFailureCode(err),
			"瞬时故障不能被上报成 UPSTREAM_INVALID_REQUEST，否则 next_action 会误导")
	}

	// 非认证类 4xx（404/422 等）同样按瞬时信号救援。
	assert.True(t, classifyRetryableLLMError(
		newProviderHTTPError(http.StatusNotFound, "gateway timeout while contacting upstream", nil)).Retryable)
	assert.True(t, classifyRetryableLLMError(
		newProviderHTTPError(http.StatusUnprocessableEntity, "connection reset by peer", nil)).Retryable)

	// 确定性请求缺陷仍然是终态：显式 invalid_request / 内容检查优先于瞬时信号。
	invalid := newProviderHTTPError(http.StatusBadRequest,
		`{"error":{"type":"invalid_request_error","message":"missing required parameter: tools"}}`, nil)
	assert.False(t, classifyRetryableLLMError(invalid).Retryable)
	assert.Equal(t, "non_retryable_response", classifyRetryableLLMError(invalid).Reason)
	assert.Equal(t, "UPSTREAM_INVALID_REQUEST", ClassifyFailureCode(invalid))

	inspection := newProviderHTTPError(http.StatusBadRequest, "data_inspection_failed: content flagged", nil)
	assert.False(t, classifyRetryableLLMError(inspection).Retryable)
	assert.Equal(t, "content_inspection_failed", classifyRetryableLLMError(inspection).Reason)

	// 认证/计费类 4xx 重放无意义：即使报文里带瞬时字样也保持终态。
	auth := newProviderHTTPError(http.StatusForbidden, "service unavailable", nil)
	assert.False(t, classifyRetryableLLMError(auth).Retryable)
	assert.Equal(t, "http_403", classifyRetryableLLMError(auth).Reason)
}

func TestClassifyRetryableLLMError_HTTP425TooEarlyIsRetryable(t *testing.T) {
	// RFC 8470 425 Too Early 是明确的瞬时状态：重放请求即可恢复。
	decision := classifyRetryableLLMError(newProviderHTTPError(http.StatusTooEarly, "too early", nil))
	assert.True(t, decision.Retryable)
	assert.Equal(t, "http_425", decision.Reason)
}

func TestClassifyRetryableLLMError_EmptyProviderChoicesIsDegenerateEmptyReply(t *testing.T) {
	err := &emptyProviderChoicesError{model: "gpt-4o-mini"}
	decision := classifyRetryableLLMError(err)
	assert.True(t, decision.Retryable)
	assert.Equal(t, "empty_reply", decision.Reason,
		"空 choices 是退化采样，必须复用 empty_reply 的短退避与 streak 保护")
	assert.True(t, isDegenerateOutputRetryReason(decision.Reason))
	assert.True(t, isHandoffEligibleError(err))

	policy := newProviderRetryPolicy(3, 0, RetryTuning{
		BaseDelay:     30 * time.Second,
		MaxDelay:      60 * time.Second,
		Multiplier:    2,
		Randomization: -1,
	}, nil)
	assert.LessOrEqual(t, policy.delayForDecision(1, decision), degenerateOutputRetryMaxDelay,
		"退化采样必须用短退避，而不是 30s 起的指数退避")
}

func TestIsHandoffEligibleError_CoversAllRetryable5xx(t *testing.T) {
	// 任意 5xx（529 Anthropic overloaded / 520-524 Cloudflare 源站故障 /
	// 598 等）都应交给外层循环做 provider/key 轮换，而不是内层预算耗尽即终态。
	for _, status := range []int{http.StatusInternalServerError, 520, 524, 529, 598} {
		err := newProviderHTTPError(status, "upstream unavailable", nil)
		require.True(t, classifyRetryableLLMError(err).Retryable, status)
		assert.True(t, isHandoffEligibleError(err), "status %d must hand off to the outer loop", status)
	}

	terminal := newProviderHTTPError(http.StatusBadRequest, "invalid_request_error: unknown parameter", nil)
	assert.False(t, isHandoffEligibleError(terminal))
}

func TestDelayForDecision_CapsServerHintDelay(t *testing.T) {
	policy := newProviderRetryPolicy(3, 0, RetryTuning{
		BaseDelay:     400 * time.Millisecond,
		MaxDelay:      5 * time.Second,
		Multiplier:    1.5,
		Randomization: -1,
	}, nil)

	// 服务端 hint（Retry-After 头/body）超过 MaxDelay 时截断，
	// 防止上游返回极端等待时间（如月度限额 Reset）导致请求挂死。
	hugeHint := retryDecision{Retryable: true, Delay: 48 * time.Hour, Reason: "http_429"}
	require.Equal(t, 5*time.Second, policy.delayForDecision(1, hugeHint))

	// 第二分支：退避计算值小于 hint 时，hint 同样受 MaxDelay 约束。
	hint := retryDecision{Retryable: true, Delay: 90 * time.Second, Reason: "http_429"}
	require.Equal(t, 5*time.Second, policy.delayForDecision(1, hint))

	// hint 未超上限时保持原值。
	smallHint := retryDecision{Retryable: true, Delay: 2 * time.Second, Reason: "http_429"}
	require.Equal(t, 2*time.Second, policy.delayForDecision(1, smallHint))
}

func TestMustSuppressRetryAfterEmission_ClassifiesPartialOutputReplay(t *testing.T) {
	// 瞬态错误(SSE EOF / 连接重置 / 5xx / 空回复)在已输出部分正文后仍然重试。
	transient := []error{
		fmt.Errorf("failed to handle stream response: read SSE stream: unexpected EOF"),
		fmt.Errorf("HTTP 503: temporary upstream failure"),
		fmt.Errorf("HTTP 429: rate limit reached"),
		fmt.Errorf("stream disconnected before completion"),
	}
	for _, err := range transient {
		assert.False(t, mustSuppressRetryAfterEmission(err), "transient error must replay after partial emission: %v", err)
	}

	// 确定性错误在已输出部分正文后保持抑制,重放同一请求必然再失败。
	deterministic := []error{
		fmt.Errorf("HTTP 403: insufficient_user_quota"),
		fmt.Errorf("HTTP 400: invalid_request_error: unknown parameter"),
		fmt.Errorf("HTTP 400: content_filter: response blocked"),
		context.Canceled,
	}
	for _, err := range deterministic {
		assert.True(t, mustSuppressRetryAfterEmission(err), "deterministic error must stay suppressed after partial emission: %v", err)
	}

	assert.False(t, mustSuppressRetryAfterEmission(nil))
}

func TestPartialOutputMarker_WrapsAndDetectsOnce(t *testing.T) {
	base := fmt.Errorf("failed to handle stream response: read SSE stream: unexpected EOF")

	marked := withPartialOutputMarker(base)
	require.True(t, errHasPartialOutput(marked))
	assert.Equal(t, base.Error(), marked.Error(), "marker must stay transparent to error text")
	assert.ErrorIs(t, marked, base, "marker must unwrap to the cause")

	// 重复包装只保留一层标记。
	remarked := withPartialOutputMarker(marked)
	require.True(t, errHasPartialOutput(remarked))
	assert.Equal(t, base.Error(), remarked.Error())

	// 未标记的错误不误报。
	assert.False(t, errHasPartialOutput(base))
	assert.False(t, errHasPartialOutput(nil))
	assert.Nil(t, withPartialOutputMarker(nil))
}

func TestSuppressRetryAfterEmission_PreservesPartialOutputMarker(t *testing.T) {
	base := fmt.Errorf("failed to handle stream response: read SSE stream: unexpected EOF")
	suppressed := suppressRetry(withPartialOutputMarker(base))

	// 抑制错误依旧对分类器呈 retryable=false(终态),
	// 同时保留 partial_output 标记供上层 UI 注记。
	decision := classifyRetryableLLMError(suppressed)
	assert.False(t, decision.Retryable)
	assert.True(t, errHasPartialOutput(suppressed))
	assert.Contains(t, suppressed.Error(), "read SSE stream: unexpected EOF")
}

// TestEscalateOutputBudgetForDegenerateReply covers the incident signature:
// the model spends the whole completion budget on reasoning and returns neither
// content nor a tool call, so replaying the identical max_tokens mostly
// reproduces the degenerate sample. A tool call truncated mid-markup is the
// same class of budget exhaustion. The escalation must widen the next attempt's
// budget, stay bounded, and never touch other failure classes.
func TestEscalateOutputBudgetForDegenerateReply(t *testing.T) {
	reasoningOnly := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"reasoning_content":"再确认一次。"},"finish_reason":"length"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{
		"reasoning_content": "再确认一次。",
	})
	require.Error(t, reasoningOnly)
	require.Equal(t, "reasoning_only_empty_reply", classifyRetryableLLMError(reasoningOnly).Reason)

	maxTokens := 8000
	require.True(t, escalateOutputBudgetForDegenerateReply(&maxTokens, 0, reasoningOnly))
	require.Equal(t, 16000, maxTokens)
	require.True(t, escalateOutputBudgetForDegenerateReply(&maxTokens, 1, reasoningOnly))
	require.Equal(t, 32000, maxTokens)
	require.False(t, escalateOutputBudgetForDegenerateReply(&maxTokens, 2, reasoningOnly),
		"the per-call escalation count bounds the widening")
	require.Equal(t, 32000, maxTokens)

	// A truncated tool call is budget-bound too: widening lets the next sample
	// finish the markup instead of replaying the same truncated budget.
	truncatedToolCall := fmt.Errorf("truncated_tool_call: incomplete tool call markup in aggregated assistant response")
	truncatedBudget := 4000
	require.True(t, escalateOutputBudgetForDegenerateReply(&truncatedBudget, 0, truncatedToolCall))
	require.Equal(t, 8000, truncatedBudget)

	// 天花板与 caller 侧的一次性升级目标对齐（EscalatedMaxTokens）：显式预算
	// （loop 按设计不做一次性升级）也必须能爬到同一个目标，而不是停在旧值 32768。
	require.Equal(t, EscalatedMaxTokens, outputBudgetEscalationCeiling)
	explicitBudget := 20000
	require.True(t, escalateOutputBudgetForDegenerateReply(&explicitBudget, 0, truncatedToolCall))
	require.Equal(t, 40000, explicitBudget)
	require.True(t, escalateOutputBudgetForDegenerateReply(&explicitBudget, 1, truncatedToolCall))
	require.Equal(t, EscalatedMaxTokens, explicitBudget)
	require.False(t, escalateOutputBudgetForDegenerateReply(&explicitBudget, 2, truncatedToolCall),
		"the per-call escalation count bounds the widening")
	require.Equal(t, EscalatedMaxTokens, explicitBudget)

	// Malformed tool arguments cut off by the completion budget stay
	// budget-bound: the widened budget lets the next sample finish the JSON.
	malformedTruncated := &testMalformedToolCallError{truncated: true}
	malformedBudget := 4000
	require.True(t, escalateOutputBudgetForDegenerateReply(&malformedBudget, 0, malformedTruncated))
	require.Equal(t, 8000, malformedBudget)

	// A JSON syntax degeneration (e.g. `{"timeout": 60s}` with
	// finish_reason=tool_calls) carries no truncation evidence: widening
	// max_tokens cannot change the sample, so escalation must not fire.
	// 2026-09-27 evidence: 65/66 invalid_tool_arguments responses were bare
	// durations with finish_reason=tool_calls and completion_tokens far below
	// the budget, yet each retry doubled max_tokens anyway.
	malformedSyntax := &testMalformedToolCallError{truncated: false}
	syntaxBudget := 4000
	require.False(t, escalateOutputBudgetForDegenerateReply(&syntaxBudget, 0, malformedSyntax),
		"a syntax-only malformed tool call must not widen the output budget")
	require.Equal(t, 4000, syntaxBudget)

	// Only budget-bound classes are widened; other failure classes are untouched.
	rateLimited := 8000
	require.False(t, escalateOutputBudgetForDegenerateReply(&rateLimited, 0,
		newProviderHTTPError(http.StatusTooManyRequests, "rate limit reached", nil)))
	require.Equal(t, 8000, rateLimited)
	emptyReply := 8000
	require.False(t, escalateOutputBudgetForDegenerateReply(&emptyReply, 0,
		fmt.Errorf("empty_reply: stream ended without substantive output")),
		"a truly empty reply is not budget-bound and must not widen the request")
	require.Equal(t, 8000, emptyReply)

	// A request without an explicit budget used to replay untouched because the
	// provider default governs it; that replay never changes a degenerate
	// sample, so the model default budget is now the escalation baseline and the
	// widened value is pinned to the shared ceiling.
	unset := 0
	require.True(t, escalateOutputBudgetForDegenerateReply(&unset, 0, reasoningOnly))
	require.Equal(t, outputBudgetEscalationCeiling, unset)
	require.False(t, escalateOutputBudgetForDegenerateReply(&unset, 1, reasoningOnly),
		"an unset budget widened to the ceiling must not widen again")
	require.Equal(t, outputBudgetEscalationCeiling, unset)

	require.False(t, escalateOutputBudgetForDegenerateReply(nil, 0, reasoningOnly))
	require.False(t, escalateOutputBudgetForDegenerateReply(&maxTokens, 0, nil))
}

// testMalformedToolCallError stands in for adapter.MalformedToolCallError so the
// retry policy tests can exercise truncation-evidence gating without importing
// the adapter package (which keeps the test focused on llm policy semantics).
type testMalformedToolCallError struct {
	truncated bool
}

func (e *testMalformedToolCallError) Error() string {
	return "openai_stream_protocol_error: code=invalid_tool_arguments: " +
		"tool call 0 (write) has incomplete or non-object JSON arguments"
}

func (e *testMalformedToolCallError) RetryErrorCode() string {
	return "invalid_tool_arguments"
}

func (e *testMalformedToolCallError) ToolCallArgumentsTruncated() bool {
	return e != nil && e.truncated
}

// TestTrackMalformedSyntaxResampleBoundsIdenticalReplays 锁定 P0-3b：
// 语法类 invalid_tool_arguments 只允许 1 次同预算重采样；真截断走预算扩容路径
// 不消耗该额度；其它错误不计数。
func TestTrackMalformedSyntaxResampleBoundsIdenticalReplays(t *testing.T) {
	syntax := &testMalformedToolCallError{truncated: false}
	truncated := &testMalformedToolCallError{truncated: true}

	count := 0
	require.False(t, trackMalformedSyntaxResample(&count, syntax),
		"first failure may be resampled once")
	require.Equal(t, 1, count)
	require.True(t, trackMalformedSyntaxResample(&count, syntax),
		"a second identical syntax failure must stop the replay")
	require.Equal(t, 2, count)

	truncatedCount := 0
	require.False(t, trackMalformedSyntaxResample(&truncatedCount, truncated))
	require.False(t, trackMalformedSyntaxResample(&truncatedCount, truncated))
	require.Equal(t, 0, truncatedCount,
		"budget truncation escalates the budget instead of consuming the resample budget")

	otherCount := 0
	require.False(t, trackMalformedSyntaxResample(&otherCount, fmt.Errorf("rate_limit: too many requests")))
	require.Equal(t, 0, otherCount)

	require.False(t, trackMalformedSyntaxResample(nil, syntax))
	require.False(t, trackMalformedSyntaxResample(&count, nil))
}

// TestIsTruncatedToolCallError pin 聚合校验层截断形态的可判定性：响应在到达
// caller 之前就被丢弃，错误对象是上层唯一的预算信号来源；判定还必须穿透
// runtime 终态（retryExhaustedError）吞掉内层分类的那层包装。
func TestIsTruncatedToolCallError(t *testing.T) {
	truncated := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"content":"writing"},"finish_reason":"length"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{
		"content":       "writing",
		"finish_reason": "length",
		"tool_calls":    []map[string]interface{}{{"id": "call_1"}},
	})
	require.Error(t, truncated)
	require.Equal(t, "truncated_tool_call", classifyRetryableLLMError(truncated).Reason)
	require.True(t, IsTruncatedToolCallError(truncated))
	require.True(t, IsTruncatedToolCallError(
		markRetryExhausted("provider call failed after retries", 3, truncated)),
		"the terminal runtime wrapper must stay classifiable")

	require.False(t, IsTruncatedToolCallError(nil))
	require.False(t, IsTruncatedToolCallError(fmt.Errorf("rate_limit: too many requests")))
	require.False(t, IsTruncatedToolCallError(fmt.Errorf(
		"openai_stream_protocol_error: code=invalid_tool_arguments: tool call 0 (write) has incomplete or non-object JSON arguments")),
		"the adapter class is matched by its Truncated field, not by reason")
}

// TestUpstreamMaxTokensToolCallCutoffClassification pins the commandgo incident
// signature: the gateway reports the truncation inside the SSE stream as
// "HttpError: HTTP 400: Tool calls cutoff by max_tokens" wrapped in a
// stream_interrupted error. The embedded 400 must not turn a budget-bound
// truncation into a terminal http_400 request defect — it has to classify as
// truncated_tool_call so the retry loop widens the completion budget and the
// caller-side one-shot escalation stays reachable.
func TestUpstreamMaxTokensToolCallCutoffClassification(t *testing.T) {
	upstream := fmt.Errorf("stream_interrupted: openai stream error (type=internal_server_error, code=500): HttpError: HTTP 400: Tool calls cutoff by max_tokens")

	decision := classifyRetryableLLMError(upstream)
	require.True(t, decision.Retryable, "an embedded 400 must not make the truncation terminal")
	require.Equal(t, "truncated_tool_call", decision.Reason)
	require.True(t, IsTruncatedToolCallError(upstream))
	require.True(t, isOutputBudgetEscalationReason(decision.Reason))
	require.True(t, isDegenerateOutputRetryReason(decision.Reason))

	maxTokens := 8000
	require.True(t, escalateOutputBudgetForDegenerateReply(&maxTokens, 0, upstream))
	require.Equal(t, 16000, maxTokens)

	// The same wording on a bare provider 400 (no stream wrapper) classifies
	// the same way.
	bare := newProviderHTTPError(http.StatusBadRequest, "Tool calls cutoff by max_tokens", nil)
	bareDecision := classifyRetryableLLMError(bare)
	require.True(t, bareDecision.Retryable)
	require.Equal(t, "truncated_tool_call", bareDecision.Reason)

	// A real request defect stays terminal: the matcher only fires on the
	// budget-truncation wording, not on every 400 mentioning max_tokens.
	defect := newProviderHTTPError(http.StatusBadRequest, "invalid_request_error: unknown parameter max_tokens", nil)
	defectDecision := classifyRetryableLLMError(defect)
	require.False(t, defectDecision.Retryable)
	require.NotEqual(t, "truncated_tool_call", defectDecision.Reason)
}

// TestTrackDegenerateOutputReplyBoundsConsecutiveStreak pins the fast-fail
// bound added after the live incident: a call whose every sample returned
// reasoning only kept retrying for the whole attempt budget (10 attempts x
// ~64s per step) while the response never changed. The two budget widenings
// must still happen, the third consecutive degenerate sample must stop the
// loop, and any other failure class must reset the streak.
func TestTrackDegenerateOutputReplyBoundsConsecutiveStreak(t *testing.T) {
	reasoningOnly := validateStreamingAggregateResponse("openai", []byte(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"reasoning_content":"再确认一次。"},"finish_reason":"length"}]}`,
		"data: [DONE]",
	}, "\n\n")), map[string]interface{}{
		"reasoning_content": "再确认一次。",
	})
	require.Equal(t, "reasoning_only_empty_reply", classifyRetryableLLMError(reasoningOnly).Reason)

	streak := 0
	require.False(t, trackDegenerateOutputReply(&streak, reasoningOnly),
		"the first degenerate sample still gets a widened retry")
	require.Equal(t, 1, streak)
	require.False(t, trackDegenerateOutputReply(&streak, reasoningOnly),
		"the second degenerate sample still gets a widened retry")
	require.Equal(t, 2, streak)
	require.True(t, trackDegenerateOutputReply(&streak, reasoningOnly),
		"the third consecutive degenerate sample stops the loop")
	require.Equal(t, degenerateOutputReplyMaxStreak, streak)

	// A truncated tool call belongs to the same degenerate class: the same
	// prompt and budget keep producing the same cut-off markup.
	truncated := fmt.Errorf("truncated_tool_call: incomplete tool call markup in aggregated assistant response")
	streak = 0
	require.False(t, trackDegenerateOutputReply(&streak, truncated))
	require.False(t, trackDegenerateOutputReply(&streak, truncated))
	require.True(t, trackDegenerateOutputReply(&streak, truncated),
		"the third consecutive truncated tool call stops the loop")

	// Malformed tool arguments are the same degenerate class: resampling the
	// same prompt keeps producing non-object JSON until the streak bound stops.
	malformedArgs := fmt.Errorf("openai_stream_protocol_error: code=invalid_tool_arguments: tool call 0 (write) has incomplete or non-object JSON arguments")
	streak = 0
	require.False(t, trackDegenerateOutputReply(&streak, malformedArgs))
	require.False(t, trackDegenerateOutputReply(&streak, malformedArgs))
	require.True(t, trackDegenerateOutputReply(&streak, malformedArgs),
		"the third consecutive malformed-arguments sample stops the loop")

	// A nameless tool call (unsee relay empty function_call placeholder) is the
	// same degenerate class since the invalid_tool_call split: resampling the
	// same prompt must be bounded instead of burning the full attempt budget.
	namelessCall := fmt.Errorf("openai_stream_protocol_error: code=invalid_tool_call: tool call 0 is missing a function name")
	streak = 0
	require.False(t, trackDegenerateOutputReply(&streak, namelessCall))
	require.False(t, trackDegenerateOutputReply(&streak, namelessCall))
	require.True(t, trackDegenerateOutputReply(&streak, namelessCall),
		"the third consecutive nameless-tool-call sample stops the loop")

	// Any other failure class resets the streak instead of accumulating.
	require.False(t, trackDegenerateOutputReply(&streak,
		newProviderHTTPError(http.StatusTooManyRequests, "rate limit reached", nil)))
	require.Zero(t, streak)
	require.False(t, trackDegenerateOutputReply(&streak, nil))
	require.Zero(t, streak)
}

// TestDegenerateOutputRetryDelayIsCapped pins the backoff class: a
// reasoning-only / empty reply is a fresh sample, not upstream congestion, so a
// configured 30s business backoff must not stretch the retry chain into minutes
// (observed live: 30s -> 60s backoff produced 6+ minute chains while every
// attempt returned the same degenerate sample).
func TestDegenerateOutputRetryDelayIsCapped(t *testing.T) {
	policy := retryPolicy{
		BaseDelay:   30 * time.Second,
		MaxDelay:    60 * time.Second,
		Multiplier:  2,
		MaxAttempts: 10,
	}

	require.Equal(t, degenerateOutputRetryMaxDelay,
		policy.delayForDecision(1, retryDecision{Retryable: true, Reason: "reasoning_only_empty_reply"}))
	require.Equal(t, degenerateOutputRetryMaxDelay,
		policy.delayForDecision(3, retryDecision{Retryable: true, Reason: "empty_reply"}))
	require.Equal(t, degenerateOutputRetryMaxDelay,
		policy.delayForDecision(1, retryDecision{Retryable: true, Reason: "truncated_tool_call"}))
	require.Equal(t, degenerateOutputRetryMaxDelay,
		policy.delayForDecision(1, retryDecision{Retryable: true, Reason: "invalid_tool_arguments"}))

	// A nameless tool call is classified into the same degenerate class, so it
	// also gets the capped short backoff instead of full exponential backoff.
	namelessCall := fmt.Errorf("openai_stream_protocol_error: code=invalid_tool_call: tool call 0 is missing a function name")
	namelessDecision := classifyRetryableLLMError(namelessCall)
	require.True(t, namelessDecision.Retryable)
	require.Equal(t, "invalid_tool_arguments", namelessDecision.Reason)
	require.Equal(t, degenerateOutputRetryMaxDelay,
		policy.delayForDecision(1, namelessDecision))

	// Congestion-class retries keep the configured backoff.
	require.Equal(t, 30*time.Second,
		policy.delayForDecision(1, retryDecision{Retryable: true, Reason: "http_503"}))
	require.Equal(t, 60*time.Second,
		policy.delayForDecision(2, retryDecision{Retryable: true, Reason: "http_503"}))
}

// TestIsEmptyReplyError 固化 empty_reply 判定：必须穿透 runtime 的终态包装，且
// 不能把先分流的 reasoning_only_empty_reply / truncated_tool_call 误判进来
// （CLI 只对 empty_reply 做 turn 级整轮重放，误判会重放已渲染过半截输出的轮次）。
func TestIsEmptyReplyError(t *testing.T) {
	emptyReply := fmt.Errorf("empty_reply: stream ended without substantive output")
	require.True(t, IsEmptyReplyError(emptyReply))
	require.True(t, IsEmptyReplyError(fmt.Errorf("LLM call aborted after repeated degenerate replies: %w", emptyReply)))
	require.True(t, IsEmptyReplyError(fmt.Errorf("failed to handle stream response: %w", emptyReply)))

	require.False(t, IsEmptyReplyError(nil))
	require.False(t, IsEmptyReplyError(fmt.Errorf("truncated_tool_call: incomplete tool call markup in aggregated assistant response")))
	require.False(t, IsEmptyReplyError(fmt.Errorf("reasoning_only_empty_reply: stream ended with reasoning only and no substantive output")))
	require.False(t, IsEmptyReplyError(fmt.Errorf("stream_interrupted: stream disconnected before completion")))
	require.False(t, IsEmptyReplyError(fmt.Errorf("provider http error: 429 too many requests")))
}

func TestIsInvalidEncryptedContentError(t *testing.T) {
	body := `{"error":{"message":"The encrypted content for item rs_0d80d06281e34ae1016ab895fba8148190b1357911c4ad8bcc could not be verified. Reason: Encrypted content could not be decrypted or parsed.","type":"invalid_request_error","param":"","code":"invalid_encrypted_content"}}`
	err := newProviderHTTPError(http.StatusBadRequest, body, nil)
	require.True(t, isInvalidEncryptedContentError(err))
	require.True(t, isInvalidEncryptedContentError(fmt.Errorf("streaming aggregate call failed after retries: %w", err)))

	require.False(t, isInvalidEncryptedContentError(nil))
	require.False(t, isInvalidEncryptedContentError(newProviderHTTPError(http.StatusTooManyRequests, body, nil)))
	require.False(t, isInvalidEncryptedContentError(newProviderHTTPError(http.StatusBadRequest, `{"error":{"message":"Unsupported parameter: metadata"}}`, nil)))
}

func TestApplyInvalidEncryptedContentRecoveryIsOneShot(t *testing.T) {
	err := newProviderHTTPError(http.StatusBadRequest, `{"error":{"code":"invalid_encrypted_content"}}`, nil)

	var missingLatch *bool
	require.False(t, applyInvalidEncryptedContentRecovery(missingLatch, true, err))

	stripped := false
	require.False(t, applyInvalidEncryptedContentRecovery(&stripped, false, err), "disabled recovery must not fire")
	require.False(t, stripped)

	require.True(t, applyInvalidEncryptedContentRecovery(&stripped, true, err))
	require.True(t, stripped)
	require.False(t, applyInvalidEncryptedContentRecovery(&stripped, true, err), "recovery is one-shot")
}

func TestRetryPolicyStripClientStateRuleArmsOneShotRecoveryOnly(t *testing.T) {
	rules := []RetryRule{{
		Name:       "invalid_encrypted_content_strip_client_state",
		Enabled:    true,
		Action:     RetryRuleActionStripClientState,
		MaxRetries: 1,
		ErrorCode:  RetryErrorCodeMatcher{Codes: []string{"invalid_encrypted_content"}},
	}}
	policy := newProviderRetryPolicy(-1, 0, RetryTuning{}, rules)
	require.True(t, policy.StripClientStateOnInvalidEncryptedContent)

	// The rule arms the targeted recovery; it must not turn the same 400 into a
	// generic retry (that would replay the unverifiable ciphertext forever).
	err := newProviderHTTPError(http.StatusBadRequest, `{"error":{"code":"invalid_encrypted_content"}}`, nil)
	decision := policy.decisionForError(err)
	require.False(t, decision.Retryable)

	// Disabling retries for one request must disable the recovery too.
	disabled := applyRequestRetryPolicy(policy, map[string]interface{}{MetadataKeyDisableRetries: true})
	require.False(t, disabled.StripClientStateOnInvalidEncryptedContent)
}
