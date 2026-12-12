package toolbroker

import (
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type AgentSessionCompletionLoader func(context.Context, subagentbatch.ExecutionRecord) (string, error)

type AgentSessionCompletionReader interface {
	ListAgentControlMailbox(context.Context, string, int64, int) ([]team.MailMessage, error)
}

// ReadAgentSessionCompletion reads the exact mailbox row named by the latest
// lifecycle projection, not the first historical completion of a reused child.
// A generic completion is an explicit no-product outcome, NOT an audit result.
// Legacy lifecycle rows without a reference remain unproven and unconsumed.
func ReadAgentSessionCompletion(ctx context.Context, reader AgentSessionCompletionReader, owner string, record subagentbatch.ExecutionRecord) (string, error) {
	if reader == nil || strings.TrimSpace(owner) == "" || record.ResultRef == "" || record.Version <= 0 ||
		record.Kind != subagentbatch.ExecutionKindAgentSession || !subagentbatch.ExecutionTerminal(record.Status) {
		return "", nil
	}
	const pageSize = 128
	var cursor int64
	for page := 0; page < 32; page++ {
		rows, err := reader.ListAgentControlMailbox(ctx, owner, cursor, pageSize)
		if err != nil {
			return "", err
		}
		next := cursor
		for _, row := range rows {
			if row.Seq > next {
				next = row.Seq
			}
			if row.ID != record.ResultRef {
				continue
			}
			metadata := row.Metadata
			if row.Kind != SubagentCompletionMailboxKind || metadata["message_type"] != SubagentCompletionMessageType ||
				metadata["session_id"] != record.ExecutionID || metadata["parent_session_id"] != owner ||
				row.FromAgent != record.ExecutionID || row.CreatedAt.IsZero() || record.LastProgressAt.IsZero() ||
				row.CreatedAt.After(record.LastProgressAt) || strings.TrimSpace(row.Body) == "" {
				return "", fmt.Errorf("terminal wait: completion reference does not match child/parent/lifecycle")
			}
			status, _ := metadata["status"].(string)
			expected := subagentbatch.ExecutionSucceeded
			switch subagentbatch.ClassifyChildCompletion(status) {
			case subagentbatch.ChildCompletionFailed:
				expected = subagentbatch.ExecutionFailed
			case subagentbatch.ChildCompletionCanceled:
				expected = subagentbatch.ExecutionCanceled
			}
			if normalized := subagentbatch.ExecutionStatusFromRuntimeStatus(status); subagentbatch.ExecutionTerminal(normalized) {
				expected = normalized
			}
			if synthesisStatusClass(status) == "pending" || expected != record.Status {
				return "", fmt.Errorf("terminal wait: completion status does not match lifecycle")
			}
			// Persist the whole record in the wait body. Summaries/usage alone
			// cannot substitute for the result read or manufacture useful work.
			body, err := json.Marshal(row)
			if err != nil {
				return "", err
			}
			valid := completionStringsValid(reflect.ValueOf(metadata))
			for _, text := range []string{row.ID, row.TeamID, row.FromAgent, row.ToAgent, row.Kind, row.Body} {
				valid = valid && utf8.ValidString(text)
			}
			if row.TaskID != nil {
				valid = valid && utf8.ValidString(*row.TaskID)
			}
			if !valid {
				return "", fmt.Errorf("terminal wait: completion cannot be represented losslessly as UTF-8")
			}
			return "No verified final child report was recorded; this durable completion may contain partial work and is not proof of task success:\n" + string(body), nil
		}
		if len(rows) < pageSize || next <= cursor {
			return "", nil
		}
		cursor = next
	}
	return "", fmt.Errorf("terminal wait: completion reference is beyond the bounded mailbox scan")
}

// Marshal rejects cycles/unsupported data before this check. JSON otherwise
// silently replaces invalid UTF-8, which must not become full-body evidence.
// Metadata is durable JSON-like data. Opaque structs/custom encoders are not
// native lossless-read evidence, even if a custom marshal happens to succeed.
func completionStringsValid(value reflect.Value) bool {
	if value.IsValid() && value.CanInterface() {
		if _, ok := value.Interface().(json.Marshaler); ok {
			return false
		}
		if _, ok := value.Interface().(encoding.TextMarshaler); ok {
			return false
		}
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		return value.IsNil() || completionStringsValid(value.Elem())
	case reflect.String:
		return utf8.ValidString(value.String())
	case reflect.Map:
		iter := value.MapRange()
		for iter.Next() {
			if !completionStringsValid(iter.Key()) || !completionStringsValid(iter.Value()) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < value.Len(); i++ {
			if !completionStringsValid(value.Index(i)) {
				return false
			}
		}
	case reflect.Struct:
		return false
	}
	return true
}
