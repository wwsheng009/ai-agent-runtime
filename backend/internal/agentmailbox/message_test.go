package agentmailbox

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testMessage(id, session, task string, kind Kind, status Status) Message {
	return Message{
		MessageID:       id,
		ParentSessionID: session,
		TaskID:          task,
		Kind:            kind,
		Status:          status,
		Summary:         "summary",
		CreatedAt:       time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	}
}

func TestMessageNormalizeAndValidation(t *testing.T) {
	valid := []Message{
		testMessage("m1", "s", "t", KindProgress, StatusRunning),
		testMessage("m2", "s", "t", KindAttention, StatusNeedsAttention),
		testMessage("m3", "s", "t", KindTerminal, StatusCompleted),
		testMessage("m4", "s", "t", KindTerminal, StatusFailed),
		testMessage("m5", "s", "t", KindTerminal, StatusCanceled),
		testMessage("m6", "s", "t", KindTerminal, StatusTimedOut),
	}
	for _, msg := range valid {
		normalized, err := msg.Normalize()
		if err != nil {
			t.Fatalf("valid message rejected: %+v: %v", msg, err)
		}
		if normalized.CreatedAt.Location() != time.UTC {
			t.Fatalf("created_at not normalized to UTC: %v", normalized.CreatedAt)
		}
	}

	invalid := []struct {
		name string
		msg  Message
		want error
	}{
		{"missing identity", Message{Kind: KindTerminal, Status: StatusCompleted}, ErrMessageIdentity},
		{"invalid kind", testMessage("m", "s", "t", "unknown", StatusCompleted), ErrInvalidKind},
		{"progress wrong status", testMessage("m", "s", "t", KindProgress, StatusCompleted), ErrInvalidStatus},
		{"attention wrong status", testMessage("m", "s", "t", KindAttention, StatusCompleted), ErrInvalidStatus},
		{"terminal running", testMessage("m", "s", "t", KindTerminal, StatusRunning), ErrInvalidStatus},
		{"terminal attention", testMessage("m", "s", "t", KindTerminal, StatusNeedsAttention), ErrInvalidStatus},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.msg.Normalize()
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestStableMessageIDIsDeterministic(t *testing.T) {
	a := StableMessageID("task", "child", 3, KindTerminal, StatusCompleted, "result-v1")
	b := StableMessageID(" task ", "child", 3, KindTerminal, StatusCompleted, "result-v1")
	if a != b {
		t.Fatalf("stable ids differ: %q %q", a, b)
	}
	c := StableMessageID("task", "child", 4, KindTerminal, StatusCompleted, "result-v1")
	if a == c {
		t.Fatal("execution version must participate in the idempotency key")
	}
}

func TestSameMessagePayloadIgnoresStoreFields(t *testing.T) {
	a := testMessage("m", "s", "t", KindTerminal, StatusCompleted)
	b := a
	b.Seq = 99
	b.CreatedAt = a.CreatedAt.Add(time.Hour)
	if !SameMessagePayload(a, b) {
		t.Fatal("store-assigned seq and retry timestamp must not change payload identity")
	}
	b.Summary = "different"
	if SameMessagePayload(a, b) {
		t.Fatal("different payload must be reported")
	}
}

func TestExecutionGenerationIsInternalOnModelJSONButPresentInStorage(t *testing.T) {
	message := testMessage("m-generation", "s", "t", KindTerminal, StatusCompleted)
	message.OriginTurnID = "turn-1"
	message.ExecutionGeneration = 7

	modelJSON, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("marshal model message: %v", err)
	}
	if strings.Contains(string(modelJSON), "execution_generation") {
		t.Fatalf("model-facing message leaked execution generation: %s", modelJSON)
	}

	storedJSON, err := marshalStoredMessage(message)
	if err != nil {
		t.Fatalf("marshal stored message: %v", err)
	}
	if !strings.Contains(string(storedJSON), `"execution_generation":7`) {
		t.Fatalf("stored message lost execution generation: %s", storedJSON)
	}
	restored, err := unmarshalStoredMessage(storedJSON)
	if err != nil {
		t.Fatalf("unmarshal stored message: %v", err)
	}
	if restored.ExecutionGeneration != message.ExecutionGeneration {
		t.Fatalf("restored execution generation = %d, want %d", restored.ExecutionGeneration, message.ExecutionGeneration)
	}
}

func TestMessageValidationEnforcesUTF8ByteCaps(t *testing.T) {
	summary := testMessage("m-summary", "s", "t", KindTerminal, StatusCompleted)
	summary.Summary = strings.Repeat("汉", DefaultMaxSummaryBytes/3+2)
	if err := summary.Validate(); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("multibyte summary error = %v, want %v", err, ErrMessageTooLarge)
	}

	body := testMessage("m-body", "s", "t", KindTerminal, StatusCompleted)
	body.ResultBody = strings.Repeat("汉", DefaultMaxResultBodyBytes/3+2)
	if err := body.Validate(); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("multibyte body error = %v, want %v", err, ErrMessageTooLarge)
	}

	clipped := ClipTextBytes(strings.Repeat("汉", 100), 64)
	if len(clipped) > 64 || !strings.HasSuffix(clipped, "...") {
		t.Fatalf("ClipTextBytes = %q (%d bytes)", clipped, len(clipped))
	}
}
