package commands

import (
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestMemoryStoreStatusLinesExposeOperationalBacklog(t *testing.T) {
	report := memorystore.StatusReport{
		Scope:                         "project",
		SchemaVersion:                 34,
		Total:                         703,
		ByStatus:                      map[string]int{"active": 678, "candidate": 25},
		ByFreshness:                   map[string]int{"stale": 0},
		SearchBackend:                 "fts5",
		TurnDigests:                   map[string]int{"pending": 153, "done": 75},
		PendingDigestSessions:         35,
		PendingDigestBacklogBatches:   8,
		OldestPendingDigestAgeSeconds: 954194,
		RollupPendingDigests:          40,
		TurnWindows:                   map[string]int{"done": 2, "processing": 3},
		PendingExtractionJobs:         15,
		PendingExtractionSessions:     8,
		OldestPendingJobAgeSeconds:    572831,
		DeadLetterJobs:                0,
		LastExtractionAt:              "2026-11-29T01:26:46.8126879Z",
		ExtractionJobsTotal:           235,
		JobsByKind: map[string]map[string]int{
			"phase1_extract": {
				"pending": 7, "succeeded": 1, "failed": 10, "cancelled": 1,
			},
		},
		ExtractionJobs: []memorystore.JobDiagnostic{{
			Kind: "phase1_extract", ID: "job-current", Status: "pending",
			Attempt: 1, Priority: 350,
			LastError: "memoryruntime: stage=extraction resolved_provider=axion " +
				"resolved_model=gpt-6.1-terra error_class=authentication http_status=401",
		}},
	}

	rendered := strings.Join(memoryStoreStatusLines(report), "\n")
	for _, want := range []string{
		"turn_digest_rollup: pending=40",
		"turn_windows: pending=0 processing=3 done=2 failed=0 invalidated=0",
		"extraction_backlog: pending_jobs=15 pending_sessions=8",
		"jobs_by_kind: kind=phase1_extract pending=7 running=0 succeeded=1 failed=10 dead_letter=0 cancelled=1",
		"extraction_jobs: shown=1 total=235",
		"last_error=present last_error_class=authentication last_error_http_status=401",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("status output missing %q:\n%s", want, rendered)
		}
	}
}

func TestMemoryStatusErrorSummaryRedactsUnknownDetails(t *testing.T) {
	const secret = "sk-123456789012345678901234"
	detail := memoryStatusErrorSummary("provider returned " + secret)
	if strings.Contains(detail, secret) {
		t.Fatalf("error summary leaked secret: %q", detail)
	}
	if !strings.Contains(detail, "last_error_detail=") ||
		!strings.Contains(detail, "[REDACTED:openai_key]") {
		t.Fatalf("error summary missing redacted detail: %q", detail)
	}
}

func TestMemoryStatusErrorSummaryRejectsUnsafeClassToken(t *testing.T) {
	const secret = "sk-123456789012345678901234"
	detail := memoryStatusErrorSummary("error_class=" + secret + " http_status=401")
	if strings.Contains(detail, secret) {
		t.Fatalf("error summary leaked an unsafe class token: %q", detail)
	}
	if !strings.Contains(detail, "last_error_http_status=401") {
		t.Fatalf("safe numeric status should remain visible: %q", detail)
	}
}
