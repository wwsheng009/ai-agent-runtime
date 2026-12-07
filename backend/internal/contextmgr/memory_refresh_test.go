package contextmgr

import (
	"context"
	"errors"
	"strings"
	"testing"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

type memoryRefreshTestPublisher struct {
	events []runtimeevents.Event
}

func (p *memoryRefreshTestPublisher) Publish(event runtimeevents.Event) {
	p.events = append(p.events, event)
}

type memoryRefreshTestRefresher struct {
	result MemoryRefreshResult
	err    error
}

func (r memoryRefreshTestRefresher) RefreshAfterCompact(
	context.Context,
	MemoryRefreshRequest,
) (MemoryRefreshResult, error) {
	return r.result, r.err
}

func TestRefreshMemoryAfterCompactionEventCarriesDetail(t *testing.T) {
	publisher := &memoryRefreshTestPublisher{}
	manager := &Manager{
		Events: publisher,
		MemoryRefresh: memoryRefreshTestRefresher{
			result: MemoryRefreshResult{
				Status:      "degraded",
				Error:       "memory_refresh_failed",
				ErrorDetail: "extraction: resolved_provider=axion http_status=401",
			},
			err: errors.New("provider authentication failed"),
		},
	}

	result, err := manager.RefreshMemoryAfterCompaction(context.Background(), MemoryRefreshRequest{
		SessionID: "session-refresh-detail",
		Phase:     "mid_turn",
		Reason:    "compact_mid_turn",
	})
	if err == nil {
		t.Fatal("expected the provider failure to remain observable")
	}
	if result.ErrorDetail == "" {
		t.Fatal("detail must be preserved on the returned result")
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}
	event := publisher.events[0]
	if event.Type != "context.project_memory.refresh" {
		t.Fatalf("event type = %q", event.Type)
	}
	if event.SessionID != "session-refresh-detail" {
		t.Fatalf("event session = %q", event.SessionID)
	}
	if got := payloadStringForTest(event.Payload["error"]); got != "memory_refresh_failed" {
		t.Fatalf("error classification = %q", got)
	}
	detail := payloadStringForTest(event.Payload["error_detail"])
	if !strings.Contains(detail, "http_status=401") {
		t.Fatalf("event detail does not contain the concrete cause: %q", detail)
	}
}

func payloadStringForTest(value interface{}) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
