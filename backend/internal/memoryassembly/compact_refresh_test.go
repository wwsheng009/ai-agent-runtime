package memoryassembly

import (
	"errors"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
)

func TestMemoryRefreshFailureDetailSurfacesExtractionCause(t *testing.T) {
	detail := memoryRefreshFailureDetail(errors.New(
		"memoryruntime: stage=extraction resolved_provider=axion "+
			"resolved_model=gpt-6.1-terra error_class=authentication http_status=401",
	), nil, memoryruntime.RunResult{})

	for _, want := range []string{
		"extraction:",
		"resolved_provider=axion",
		"http_status=401",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "consolidation:") {
		t.Fatalf("unexpected consolidation section: %q", detail)
	}
}

func TestMemoryRefreshFailureDetailSurfacesDurableWorkCounts(t *testing.T) {
	detail := memoryRefreshFailureDetail(nil, nil, memoryruntime.RunResult{
		Failed:       2,
		RollupFailed: 1,
	})
	if detail != "extraction: failed=2 rollup_failed=1" {
		t.Fatalf("unexpected detail: %q", detail)
	}
}

func TestMemoryRefreshFailureDetailJoinsBothStagesAndRedactsSecrets(t *testing.T) {
	detail := memoryRefreshFailureDetail(
		errors.New("provider rejected api_key=supersecret1234"),
		errors.New("consolidation database is busy"),
		memoryruntime.RunResult{},
	)
	if !strings.Contains(detail, "extraction:") ||
		!strings.Contains(detail, "consolidation: consolidation database is busy") {
		t.Fatalf("detail does not describe both stages: %q", detail)
	}
	if strings.Contains(detail, "supersecret1234") {
		t.Fatalf("detail leaked a secret-shaped value: %q", detail)
	}
	if !strings.Contains(detail, "[REDACTED:api_key_assignment]") {
		t.Fatalf("detail is missing the redaction marker: %q", detail)
	}
}
