package providercompat

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

// inlineReasoningSegment is one contiguous slice of assistant output routed to
// either the visible content channel or the reasoning channel.
type inlineReasoningSegment struct {
	reasoning bool
	text      string
}

type inlineReasoningState int

const (
	inlineReasonStateLeading inlineReasoningState = iota
	inlineReasonStateContent
	inlineReasonStateAnswerWrapper
	inlineReasonStateReasoningStreaming
	inlineReasonStateReasoningDeferred
)

// inlineReasoningChoiceState is the per-choice state machine used for both
// streamed and non-streamed assistant content.
//
// Only control tags at the beginning of the message (or nested inside an
// explicitly opened answer wrapper) are recognized. Once normal content starts,
// tags in the body are left untouched to avoid false positives in code blocks
// or prose discussing markup.
type inlineReasoningChoiceState struct {
	policy     *agentconfig.InlineReasoningConfig
	tags       map[string]struct{}
	answerTags map[string]struct{}
	maxTagLen  int

	state     inlineReasoningState
	parent    inlineReasoningState
	activeTag string
	pending   string

	sawToolCalls           bool
	sawStructuredReasoning bool
	finished               bool
}

func newInlineReasoningChoiceState(policy *agentconfig.InlineReasoningConfig) *inlineReasoningChoiceState {
	normalized := agentconfig.NormalizeInlineReasoningConfig(policy)
	if normalized == nil {
		return nil
	}
	state := &inlineReasoningChoiceState{
		policy:     normalized,
		tags:       make(map[string]struct{}, len(normalized.Tags)),
		answerTags: make(map[string]struct{}, len(normalized.AnswerTags)),
		state:      inlineReasonStateLeading,
	}
	for _, tag := range normalized.Tags {
		if tag == "" {
			continue
		}
		state.tags[tag] = struct{}{}
		if len(tag)+2 > state.maxTagLen {
			state.maxTagLen = len(tag) + 2
		}
	}
	for _, tag := range normalized.AnswerTags {
		if tag == "" {
			continue
		}
		state.answerTags[tag] = struct{}{}
		if len(tag)+3 > state.maxTagLen {
			state.maxTagLen = len(tag) + 3
		}
	}
	return state
}

func leadingWhitespaceLen(value string) int {
	index := 0
	for index < len(value) {
		r, size := utf8.DecodeRuneInString(value[index:])
		if !unicode.IsSpace(r) && r != '\ufeff' {
			return index
		}
		index += size
	}
	return index
}

func normalizeInlineTag(raw string) string {
	value := strings.TrimSpace(raw)
	value = strings.TrimPrefix(value, "<")
	value = strings.TrimPrefix(value, "/")
	value = strings.TrimSuffix(value, ">")
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

// parseInlineOpeningTag inspects s (which starts with '<') and returns the
// normalized tag name and bytes consumed when a complete opening tag exists.
func parseInlineOpeningTag(s string, final bool, maxTagLen int) (name string, consumed int, complete bool, wait bool) {
	gt := strings.IndexByte(s, '>')
	if gt < 0 {
		if !final && len(s) <= maxTagLen+2 {
			return "", 0, false, true
		}
		return "", 0, false, false
	}
	raw := s[1:gt]
	if raw == "" || strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "<>") {
		return "", 0, false, false
	}
	name = normalizeInlineTag(raw)
	if name == "" {
		return "", 0, false, false
	}
	return name, gt + 1, true, false
}

// findInlineOpeningTag returns the earliest recognized opening tag in s.
func findInlineOpeningTag(s string, tags map[string]struct{}) (index int, name string, tokenLen int, found bool) {
	search := 0
	for search < len(s) {
		rel := strings.IndexByte(s[search:], '<')
		if rel < 0 {
			return 0, "", 0, false
		}
		start := search + rel
		gt := strings.IndexByte(s[start:], '>')
		if gt < 0 {
			return 0, "", 0, false
		}
		gt += start
		raw := s[start+1 : gt]
		if raw != "" && !strings.HasPrefix(raw, "/") && !strings.ContainsAny(raw, "<>") {
			candidate := normalizeInlineTag(raw)
			if _, ok := tags[candidate]; ok {
				return start, candidate, gt - start + 1, true
			}
		}
		search = gt + 1
	}
	return 0, "", 0, false
}

func indexInlineClosingTag(s, tag string) int {
	if tag == "" {
		return -1
	}
	closing := "</" + tag + ">"
	search := 0
	for search < len(s) {
		rel := strings.IndexByte(s[search:], '<')
		if rel < 0 {
			return -1
		}
		start := search + rel
		if len(s)-start < len(closing) {
			return -1
		}
		if strings.EqualFold(s[start:start+len(closing)], closing) {
			return start
		}
		search = start + 1
	}
	return -1
}

func inlineClosingTagLen(tag string) int {
	return len("</") + len(tag) + len(">")
}

func partitionInlineSegments(segments []inlineReasoningSegment) []inlineReasoningSegment {
	if len(segments) == 0 {
		return nil
	}
	out := make([]inlineReasoningSegment, 0, len(segments))
	for _, segment := range segments {
		if segment.text == "" {
			continue
		}
		if len(out) > 0 && out[len(out)-1].reasoning == segment.reasoning {
			out[len(out)-1].text += segment.text
			continue
		}
		out = append(out, segment)
	}
	return out
}

func appendInlineSegment(segments *[]inlineReasoningSegment, reasoning bool, text string) {
	if text == "" {
		return
	}
	if len(*segments) > 0 && (*segments)[len(*segments)-1].reasoning == reasoning {
		(*segments)[len(*segments)-1].text += text
		return
	}
	*segments = append(*segments, inlineReasoningSegment{reasoning: reasoning, text: text})
}

// markStructuredReasoning switches the choice to "structured reasoning already
// present" mode. Any buffered inline text is emitted conservatively as content
// so it is never silently dropped.
func (s *inlineReasoningChoiceState) markStructuredReasoning(segments *[]inlineReasoningSegment) {
	if s.sawStructuredReasoning {
		return
	}
	s.sawStructuredReasoning = true
	if s.pending != "" {
		appendInlineSegment(segments, false, s.pending)
		s.pending = ""
	}
	s.state = inlineReasonStateContent
	s.parent = inlineReasonStateContent
	s.activeTag = ""
}

// noteToolCalls records that this choice carries tool calls. For the
// "tool_calls" unclosed policy, a buffered unclosed reasoning block is committed
// to reasoning immediately.
func (s *inlineReasoningChoiceState) noteToolCalls(segments *[]inlineReasoningSegment) {
	s.sawToolCalls = true
	if s.state != inlineReasonStateReasoningDeferred {
		return
	}
	if s.policy.UnclosedPolicy != agentconfig.InlineReasoningUnclosedToolCalls {
		return
	}
	if s.pending != "" {
		appendInlineSegment(segments, true, s.pending)
		s.pending = ""
	}
	s.state = inlineReasonStateReasoningStreaming
}

func (s *inlineReasoningChoiceState) enterReasoning(tag string, parent inlineReasoningState) {
	s.activeTag = tag
	s.parent = parent
	if s.policy.UnclosedPolicy == agentconfig.InlineReasoningUnclosedAlways {
		s.state = inlineReasonStateReasoningStreaming
		return
	}
	s.state = inlineReasonStateReasoningDeferred
}

// Process feeds content for one chunk and optionally finalizes the stream. It
// returns ordered segments for this step.
func (s *inlineReasoningChoiceState) Process(content string, toolCalls bool, final bool) []inlineReasoningSegment {
	if s == nil {
		if content == "" {
			return nil
		}
		return []inlineReasoningSegment{{text: content}}
	}
	if s.finished {
		if content == "" {
			return nil
		}
		return []inlineReasoningSegment{{text: content}}
	}

	var segments []inlineReasoningSegment
	if toolCalls {
		s.noteToolCalls(&segments)
	}
	if content != "" {
		if s.sawStructuredReasoning {
			appendInlineSegment(&segments, false, content)
		} else {
			s.pending += content
			s.consume(false, &segments)
		}
	}
	if final {
		if !s.sawStructuredReasoning {
			s.consume(true, &segments)
			s.flushUnclosedPending(&segments)
		}
		s.finished = true
	}
	return partitionInlineSegments(segments)
}

func (s *inlineReasoningChoiceState) consume(final bool, segments *[]inlineReasoningSegment) {
	for s.pending != "" {
		var progressed bool
		switch s.state {
		case inlineReasonStateLeading:
			progressed = s.consumeLeading(final, segments)
		case inlineReasonStateContent:
			appendInlineSegment(segments, false, s.pending)
			s.pending = ""
			return
		case inlineReasonStateAnswerWrapper:
			progressed = s.consumeAnswerWrapper(final, segments)
		case inlineReasonStateReasoningStreaming, inlineReasonStateReasoningDeferred:
			progressed = s.consumeReasoning(final, segments)
		default:
			appendInlineSegment(segments, false, s.pending)
			s.pending = ""
			return
		}
		if !progressed {
			return
		}
	}
}

func (s *inlineReasoningChoiceState) consumeLeading(final bool, segments *[]inlineReasoningSegment) bool {
	pending := s.pending
	wsLen := leadingWhitespaceLen(pending)
	rest := pending[wsLen:]
	if rest == "" {
		if final {
			appendInlineSegment(segments, false, pending)
			s.pending = ""
			s.state = inlineReasonStateContent
			return true
		}
		return false
	}
	if rest[0] != '<' {
		appendInlineSegment(segments, false, pending)
		s.pending = ""
		s.state = inlineReasonStateContent
		return true
	}

	name, consumed, complete, wait := parseInlineOpeningTag(rest, final, s.maxTagLen)
	if !complete {
		if wait {
			return false
		}
		appendInlineSegment(segments, false, pending)
		s.pending = ""
		s.state = inlineReasonStateContent
		return true
	}

	if _, ok := s.tags[name]; ok {
		s.pending = rest[consumed:]
		s.enterReasoning(name, inlineReasonStateLeading)
		return true
	}
	if _, ok := s.answerTags[name]; ok {
		s.pending = rest[consumed:]
		s.activeTag = name
		s.parent = inlineReasonStateLeading
		s.state = inlineReasonStateAnswerWrapper
		return true
	}

	appendInlineSegment(segments, false, pending)
	s.pending = ""
	s.state = inlineReasonStateContent
	return true
}

func (s *inlineReasoningChoiceState) consumeReasoning(final bool, segments *[]inlineReasoningSegment) bool {
	pending := s.pending
	idx := indexInlineClosingTag(pending, s.activeTag)
	if idx >= 0 {
		before := pending[:idx]
		closingLen := inlineClosingTagLen(s.activeTag)
		if idx+closingLen <= len(pending) {
			// Closing tag matched case-insensitively; slice by computed length.
			if s.state == inlineReasonStateReasoningStreaming || s.state == inlineReasonStateReasoningDeferred {
				appendInlineSegment(segments, true, before)
			}
			s.pending = pending[idx+closingLen:]
			s.state = s.parent
			s.parent = inlineReasonStateLeading
			s.activeTag = ""
			return true
		}
	}

	if s.state == inlineReasonStateReasoningDeferred {
		if final {
			// flushUnclosedPending decides whether unclosed text is reasoning or
			// content based on UnclosedPolicy and sawToolCalls.
			return false
		}
		// Keep buffering the deferred block until closing tag / tool call / EOF.
		return false
	}

	// Streaming mode: emit everything except a possible partial closing tag tail.
	if final {
		appendInlineSegment(segments, true, pending)
		s.pending = ""
		s.state = s.parent
		s.parent = inlineReasonStateLeading
		s.activeTag = ""
		return true
	}
	keep := inlinePartialSuffixLen(pending, "</"+s.activeTag+">")
	emitLen := len(pending) - keep
	if emitLen > 0 {
		appendInlineSegment(segments, true, pending[:emitLen])
		s.pending = pending[emitLen:]
	}
	return false
}

func (s *inlineReasoningChoiceState) consumeAnswerWrapper(final bool, segments *[]inlineReasoningSegment) bool {
	pending := s.pending
	closeIdx := indexInlineClosingTag(pending, s.activeTag)
	openIdx, openName, openLen, hasOpen := findInlineOpeningTag(pending, s.tags)

	// Pick the earliest complete control token.
	tokenIdx := -1
	tokenKind := ""
	switch {
	case closeIdx >= 0 && (!hasOpen || closeIdx <= openIdx):
		tokenIdx = closeIdx
		tokenKind = "close"
	case hasOpen:
		tokenIdx = openIdx
		tokenKind = "open"
	}

	if tokenIdx >= 0 {
		appendInlineSegment(segments, false, pending[:tokenIdx])
		switch tokenKind {
		case "close":
			closingLen := inlineClosingTagLen(s.activeTag)
			s.pending = pending[tokenIdx+closingLen:]
			s.state = s.parent
			s.parent = inlineReasonStateLeading
			s.activeTag = ""
			return true
		case "open":
			s.pending = pending[tokenIdx+openLen:]
			s.enterReasoning(openName, inlineReasonStateAnswerWrapper)
			return true
		}
	}

	if final {
		appendInlineSegment(segments, false, pending)
		s.pending = ""
		return false
	}

	// Avoid splitting a possible control tag across chunks: keep the suffix
	// starting at the last unmatched '<'.
	emitLen := len(pending)
	if lastLt := strings.LastIndexByte(pending, '<'); lastLt >= 0 && !strings.Contains(pending[lastLt:], ">") {
		emitLen = lastLt
	}
	if emitLen > 0 {
		appendInlineSegment(segments, false, pending[:emitLen])
		s.pending = pending[emitLen:]
	}
	return false
}

func (s *inlineReasoningChoiceState) flushUnclosedPending(segments *[]inlineReasoningSegment) {
	if s.pending == "" {
		if s.state == inlineReasonStateReasoningStreaming || s.state == inlineReasonStateReasoningDeferred {
			s.state = s.parent
			s.parent = inlineReasonStateLeading
			s.activeTag = ""
		}
		return
	}
	switch s.state {
	case inlineReasonStateLeading, inlineReasonStateContent:
		appendInlineSegment(segments, false, s.pending)
	case inlineReasonStateAnswerWrapper:
		appendInlineSegment(segments, false, s.pending)
	case inlineReasonStateReasoningStreaming:
		appendInlineSegment(segments, true, s.pending)
	case inlineReasonStateReasoningDeferred:
		reasoning := false
		switch s.policy.UnclosedPolicy {
		case agentconfig.InlineReasoningUnclosedAlways:
			reasoning = true
		case agentconfig.InlineReasoningUnclosedToolCalls:
			reasoning = s.sawToolCalls
		default:
			reasoning = false
		}
		appendInlineSegment(segments, reasoning, s.pending)
	}
	s.pending = ""
	s.state = inlineReasonStateContent
	s.parent = inlineReasonStateContent
	s.activeTag = ""
}

// inlinePartialSuffixLen returns the length of the longest suffix of s that is
// a case-insensitive prefix of target.
func inlinePartialSuffixLen(s, target string) int {
	maxLen := len(target) - 1
	if len(s) < maxLen {
		maxLen = len(s)
	}
	for length := maxLen; length > 0; length-- {
		if strings.EqualFold(s[len(s)-length:], target[:length]) {
			return length
		}
	}
	return 0
}

// inlineReasoningStreamNormalizer holds per-choice state for one response
// stream. It is created once per providercompat Chain and reused across chunks.
type inlineReasoningStreamNormalizer struct {
	policy  *agentconfig.InlineReasoningConfig
	choices map[int]*inlineReasoningChoiceState
}

func newInlineReasoningStreamNormalizer(policy *agentconfig.InlineReasoningConfig) *inlineReasoningStreamNormalizer {
	normalized := agentconfig.NormalizeInlineReasoningConfig(policy)
	if normalized == nil {
		return nil
	}
	return &inlineReasoningStreamNormalizer{
		policy:  normalized,
		choices: make(map[int]*inlineReasoningChoiceState),
	}
}

func (n *inlineReasoningStreamNormalizer) stateForChoice(index int) *inlineReasoningChoiceState {
	if state, ok := n.choices[index]; ok {
		return state
	}
	state := newInlineReasoningChoiceState(n.policy)
	n.choices[index] = state
	return state
}

func inlineStreamChoiceIndex(choice map[string]interface{}, position int) int {
	raw, ok := choice["index"]
	if !ok || raw == nil {
		return position
	}
	switch value := raw.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		if value == float64(int(value)) {
			return int(value)
		}
	case float32:
		return int(value)
	}
	return position
}

func inlineDeltaHasStructuredReasoning(delta map[string]interface{}) bool {
	if value, ok := delta["reasoning_content"].(string); ok && strings.TrimSpace(value) != "" {
		return true
	}
	if value, ok := delta["reasoning"].(string); ok && strings.TrimSpace(value) != "" {
		return true
	}
	return false
}

func inlineDeltaHasToolCalls(delta map[string]interface{}) bool {
	if raw, ok := delta["tool_calls"]; ok && raw != nil {
		switch calls := raw.(type) {
		case []interface{}:
			if len(calls) > 0 {
				return true
			}
		case []map[string]interface{}:
			if len(calls) > 0 {
				return true
			}
		}
	}
	if fn, ok := delta["function_call"].(map[string]interface{}); ok && len(fn) > 0 {
		name, _ := fn["name"].(string)
		args, _ := fn["arguments"].(string)
		return strings.TrimSpace(name) != "" || strings.TrimSpace(args) != ""
	}
	return false
}

func inlineChunkWithDelta(base map[string]interface{}, choiceIndex int, delta map[string]interface{}, finishReason interface{}, includeFinish bool) map[string]interface{} {
	out := make(map[string]interface{}, len(base))
	for key, value := range base {
		if key == "choices" {
			continue
		}
		out[key] = value
	}
	choice := map[string]interface{}{
		"index": choiceIndex,
		"delta": delta,
	}
	if includeFinish {
		choice["finish_reason"] = finishReason
	}
	out["choices"] = []interface{}{choice}
	return out
}

func buildInlineSegmentChunks(
	base map[string]interface{},
	choiceIndex int,
	originalDelta map[string]interface{},
	finishReason interface{},
	includeFinish bool,
	segments []inlineReasoningSegment,
) []map[string]interface{} {
	if len(segments) == 0 {
		return nil
	}
	out := make([]map[string]interface{}, 0, len(segments))
	for i, segment := range segments {
		delta := map[string]interface{}{}
		if i == len(segments)-1 && originalDelta != nil {
			for key, value := range originalDelta {
				if key == "content" || key == "reasoning_content" || key == "reasoning" {
					continue
				}
				delta[key] = value
			}
		}
		if segment.reasoning {
			delta["reasoning_content"] = segment.text
		} else {
			delta["content"] = segment.text
		}
		out = append(out, inlineChunkWithDelta(base, choiceIndex, delta, finishReason, includeFinish && i == len(segments)-1))
	}
	return out
}

// NormalizeChunk transforms one OpenAI-style streaming chunk. It may return
// zero (content buffered/dropped), one, or multiple output chunks (when a
// single input chunk crosses a reasoning/content boundary).
func (n *inlineReasoningStreamNormalizer) NormalizeChunk(chunk map[string]interface{}) []map[string]interface{} {
	if n == nil || len(chunk) == 0 {
		return []map[string]interface{}{chunk}
	}
	choices, ok := chunk["choices"].([]interface{})
	if !ok || len(choices) == 0 {
		return []map[string]interface{}{chunk}
	}

	var outputs []map[string]interface{}
	for position, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]interface{})
		if !ok {
			continue
		}
		delta, _ := choice["delta"].(map[string]interface{})
		if delta == nil {
			delta = map[string]interface{}{}
		}
		choiceIndex := inlineStreamChoiceIndex(choice, position)
		state := n.stateForChoice(choiceIndex)
		finishReason, hasFinish := choice["finish_reason"]
		finishNonEmpty := false
		if hasFinish {
			if text, ok := finishReason.(string); ok && strings.TrimSpace(text) != "" {
				finishNonEmpty = true
			}
		}

		content, hasContent := delta["content"].(string)
		hasToolCalls := inlineDeltaHasToolCalls(delta)

		if inlineDeltaHasStructuredReasoning(delta) {
			var prefix []inlineReasoningSegment
			state.markStructuredReasoning(&prefix)
			if len(prefix) > 0 {
				outputs = append(outputs, buildInlineSegmentChunks(chunk, choiceIndex, nil, nil, false, prefix)...)
			}
			outputs = append(outputs, chunk)
			continue
		}

		if !hasContent || content == "" {
			segments := state.Process("", hasToolCalls, finishNonEmpty)
			if len(segments) > 0 {
				outputs = append(outputs, buildInlineSegmentChunks(chunk, choiceIndex, delta, finishReason, finishNonEmpty, segments)...)
			} else {
				outputs = append(outputs, chunk)
			}
			continue
		}

		segments := state.Process(content, hasToolCalls, finishNonEmpty)
		if len(segments) == 0 {
			// Content was buffered (deferred reasoning / answer wrapper) and no
			// other delta fields need to be emitted right now. If the chunk still
			// carries tool calls, other delta fields or a finish_reason, preserve
			// those with the content removed.
			residual := make(map[string]interface{}, len(delta))
			for key, value := range delta {
				if key == "content" || key == "reasoning_content" || key == "reasoning" {
					continue
				}
				residual[key] = value
			}
			if finishNonEmpty || len(residual) > 0 {
				outputs = append(outputs, inlineChunkWithDelta(chunk, choiceIndex, residual, finishReason, finishNonEmpty))
			}
			continue
		}
		outputs = append(outputs, buildInlineSegmentChunks(chunk, choiceIndex, delta, finishReason, finishNonEmpty, segments)...)
	}
	return outputs
}

// FlushChunks finalizes all choice states at end of stream.
func (n *inlineReasoningStreamNormalizer) FlushChunks() []map[string]interface{} {
	if n == nil || len(n.choices) == 0 {
		return nil
	}
	indices := make([]int, 0, len(n.choices))
	for index := range n.choices {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	var outputs []map[string]interface{}
	for _, index := range indices {
		state := n.choices[index]
		segments := state.Process("", false, true)
		if len(segments) == 0 {
			continue
		}
		outputs = append(outputs, buildInlineSegmentChunks(map[string]interface{}{}, index, nil, nil, false, segments)...)
	}
	return outputs
}

func messageHasStructuredReasoning(message map[string]interface{}) bool {
	if len(message) == 0 {
		return false
	}
	if value, ok := message["reasoning_content"].(string); ok && strings.TrimSpace(value) != "" {
		return true
	}
	if value, ok := message["reasoning"].(string); ok && strings.TrimSpace(value) != "" {
		return true
	}
	for _, key := range []string{assistantReasoningDetailsKey, "response_output_items"} {
		raw, ok := message[key]
		if !ok || raw == nil {
			continue
		}
		switch typed := raw.(type) {
		case []interface{}:
			if len(typed) > 0 {
				return true
			}
		case []map[string]interface{}:
			if len(typed) > 0 {
				return true
			}
		case map[string]interface{}:
			if len(typed) > 0 {
				return true
			}
		case string:
			if strings.TrimSpace(typed) != "" {
				return true
			}
		}
	}
	return false
}

func messageHasToolCalls(message map[string]interface{}) bool {
	if len(message) == 0 {
		return false
	}
	if raw, ok := message["tool_calls"]; ok && raw != nil {
		switch typed := raw.(type) {
		case []interface{}:
			return len(typed) > 0
		case []map[string]interface{}:
			return len(typed) > 0
		}
	}
	if fn, ok := message["function_call"].(map[string]interface{}); ok && len(fn) > 0 {
		name, _ := fn["name"].(string)
		args, _ := fn["arguments"].(string)
		return strings.TrimSpace(name) != "" || strings.TrimSpace(args) != ""
	}
	return false
}

// normalizeInlineReasoningText runs the same state machine over a complete
// assistant message content string (non-streaming path).
func normalizeInlineReasoningText(policy *agentconfig.InlineReasoningConfig, content string, hasToolCalls bool) (cleanContent, reasoning string) {
	state := newInlineReasoningChoiceState(policy)
	if state == nil || content == "" {
		return content, ""
	}
	segments := state.Process(content, hasToolCalls, true)
	var contentBuilder, reasoningBuilder strings.Builder
	for _, segment := range segments {
		if segment.reasoning {
			reasoningBuilder.WriteString(segment.text)
		} else {
			contentBuilder.WriteString(segment.text)
		}
	}
	return contentBuilder.String(), reasoningBuilder.String()
}

// applyInlineReasoningToAssistantMessage normalizes a non-streaming assistant
// message map in place on a cloned copy.
func applyInlineReasoningToAssistantMessage(policy *agentconfig.InlineReasoningConfig, message map[string]interface{}) map[string]interface{} {
	if len(message) == 0 || agentconfig.NormalizeInlineReasoningConfig(policy) == nil {
		return message
	}
	content, ok := message["content"].(string)
	if !ok || content == "" || messageHasStructuredReasoning(message) {
		return message
	}
	cleanContent, reasoning := normalizeInlineReasoningText(policy, content, messageHasToolCalls(message))
	if cleanContent == content && reasoning == "" {
		return message
	}
	normalized := cloneMapStringAny(message)
	normalized["content"] = cleanContent
	if reasoning != "" {
		normalized["reasoning_content"] = reasoning
	}
	return normalized
}
