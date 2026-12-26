//go:build ignore

// Command memory-p25-verify opens a retained, isolated memory workspace and
// runs a small, deterministic P2.5 lifecycle harness against a copied SQLite
// database. It never opens the source database for writes: all mutations are
// made in --evidence-dir/p25-memory-copy.
//
// Run from backend:
//
//	go run ./scripts/memory-p25-verify.go --workspace <workspace> --evidence-dir <dir>
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const evidenceVersion = 1

type cliOptions struct {
	workspace   string
	evidenceDir string
	projectKey  string
	tenantID    string
}

type checkEvidence struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

type inputEvidence struct {
	Workspace     string            `json:"workspace"`
	SourceDB      string            `json:"source_db"`
	SourceSHA256  string            `json:"source_sha256,omitempty"`
	SourceSidecar map[string]string `json:"source_sidecar_sha256,omitempty"`
}

type copyEvidence struct {
	DB            string            `json:"db"`
	DBSHA256      string            `json:"db_sha256,omitempty"`
	MatchesInput  bool              `json:"matches_input"`
	SidecarSHA256 map[string]string `json:"sidecar_sha256,omitempty"`
}

type rawEvidence struct {
	IntegrityCheck          string         `json:"integrity_check,omitempty"`
	Checkpoint              string         `json:"checkpoint,omitempty"`
	FinalDBSHA256           string         `json:"final_db_sha256,omitempty"`
	SuppressionCounts       map[string]int `json:"suppression_counts,omitempty"`
	IdempotentCandidateRows int            `json:"idempotent_candidate_rows,omitempty"`
	JobStatus               string         `json:"job_status,omitempty"`
	JobAttempt              int            `json:"job_attempt,omitempty"`
}

type evidence struct {
	EvidenceVersion int             `json:"evidence_version"`
	StartedAt       string          `json:"started_at"`
	FinishedAt      string          `json:"finished_at,omitempty"`
	Passed          bool            `json:"passed"`
	Workspace       string          `json:"workspace,omitempty"`
	ProjectKey      string          `json:"project_key,omitempty"`
	TenantID        string          `json:"tenant_id,omitempty"`
	Input           inputEvidence   `json:"input,omitempty"`
	Copy            copyEvidence    `json:"copy,omitempty"`
	Raw             rawEvidence     `json:"raw,omitempty"`
	Checks          []checkEvidence `json:"checks"`
	Failures        []string        `json:"failures,omitempty"`
	Error           string          `json:"error,omitempty"`
}

type scopeValues struct {
	Projects map[string]map[string]struct{}
}

type scenarioIDs struct {
	CorrectedOriginal  string
	CorrectedSuccessor string
	Forgotten          string
	Idempotent         string
	Private            string
	RetryJob           string
}

func main() {
	var opts cliOptions
	flag.StringVar(&opts.workspace, "workspace", "", "retained workspace directory or memory.db path")
	flag.StringVar(&opts.evidenceDir, "evidence-dir", "", "directory for the copied DB and JSON evidence")
	flag.StringVar(&opts.projectKey, "project-key", "", "override the project key (needed only for nonstandard DB paths)")
	flag.StringVar(&opts.tenantID, "tenant-id", "", "override the tenant id (normally inferred from the copied DB)")
	flag.Parse()

	ev := evidence{
		EvidenceVersion: evidenceVersion,
		StartedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		Passed:          true,
		Checks:          make([]checkEvidence, 0, 24),
	}
	if abs, err := filepath.Abs(opts.workspace); err == nil {
		ev.Workspace = abs
	}

	runErr := runHarness(opts, &ev)
	ev.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if runErr != nil {
		ev.Passed = false
		ev.Error = runErr.Error()
	}
	if ev.Error == "" && len(ev.Failures) > 0 {
		ev.Passed = false
	}

	if opts.evidenceDir != "" {
		if err := writeEvidence(opts.evidenceDir, ev); err != nil {
			ev.Passed = false
			if ev.Error == "" {
				ev.Error = "write evidence: " + err.Error()
			}
		}
	}
	encoded, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode evidence: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(encoded))
	if !ev.Passed {
		os.Exit(1)
	}
}

func runHarness(opts cliOptions, ev *evidence) error {
	if strings.TrimSpace(opts.workspace) == "" {
		return errors.New("--workspace is required")
	}
	if strings.TrimSpace(opts.evidenceDir) == "" {
		return errors.New("--evidence-dir is required")
	}

	sourceDB, projectRoot, err := locateWorkspaceDB(opts.workspace)
	if err != nil {
		return err
	}
	tempRoot, err := canonicalPath(os.TempDir())
	if err != nil {
		return fmt.Errorf("resolve system temp directory: %w", err)
	}
	canonicalRoot, err := canonicalPath(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve workspace directory: %w", err)
	}
	if !pathWithin(tempRoot, canonicalRoot) {
		return fmt.Errorf("refusing non-temporary workspace %q; use a fresh isolated directory under %q", canonicalRoot, tempRoot)
	}
	if forbiddenRealDB(sourceDB) {
		return fmt.Errorf("refusing to access a protected real .aicli/memory/memory.db; use --keep-workspace output from memory-conpty-e2e.py")
	}
	if err := ensureRegularFile(sourceDB); err != nil {
		return fmt.Errorf("source database: %w", err)
	}
	sourceDB, _ = canonicalPath(sourceDB)
	ev.Input.SourceDB = sourceDB
	sourceSum, err := sha256File(sourceDB)
	if err != nil {
		return fmt.Errorf("hash source database: %w", err)
	}
	ev.Input.SourceSHA256 = sourceSum
	ev.Input.Workspace = ev.Workspace
	ev.Input.SourceSidecar = sidecarHashes(sourceDB)

	evidenceDir, err := filepath.Abs(opts.evidenceDir)
	if err != nil {
		return fmt.Errorf("evidence directory: %w", err)
	}
	if err := os.MkdirAll(evidenceDir, 0o755); err != nil {
		return fmt.Errorf("create evidence directory: %w", err)
	}
	copyDB := filepath.Join(evidenceDir, "p25-memory-copy.db")
	if samePath(sourceDB, copyDB) {
		return errors.New("evidence copy must not overwrite the workspace database")
	}
	if err := copyDatabase(sourceDB, copyDB); err != nil {
		return fmt.Errorf("copy database: %w", err)
	}
	ev.Copy.DB = copyDB
	copySum, err := sha256File(copyDB)
	if err != nil {
		return fmt.Errorf("hash copied database: %w", err)
	}
	ev.Copy.DBSHA256 = copySum
	ev.Copy.SidecarSHA256 = sidecarHashes(copyDB)
	ev.Copy.MatchesInput = copySum == sourceSum &&
		sameStringMap(ev.Input.SourceSidecar, ev.Copy.SidecarSHA256)
	addCheck(ev, "temporary DB backup matches source SHA256 and sidecars",
		ev.Copy.MatchesInput,
		fmt.Sprintf("source=%s copy=%s sidecars=%t",
			sourceSum, copySum,
			sameStringMap(ev.Input.SourceSidecar, ev.Copy.SidecarSHA256)))

	scope, err := inspectScope(copyDB)
	if err != nil {
		return fmt.Errorf("inspect copied database scope: %w", err)
	}
	derivedProject := memorystore.ResolveProjectKey(projectRoot)
	projectKey, err := chooseProjectKey(opts.projectKey, derivedProject, scope.Projects)
	if err != nil {
		return err
	}
	tenantID, err := chooseTenantID(opts.tenantID, projectKey, scope.Projects)
	if err != nil {
		return err
	}
	ev.ProjectKey = projectKey
	ev.TenantID = tenantID

	storeConfig := memorystore.Config{
		Root:       filepath.Dir(copyDB),
		StorePath:  filepath.Base(copyDB),
		Mode:       "on",
		ProjectKey: projectKey,
		Scope: memorystore.ScopeContext{
			TenantID: tenantID, ProjectKey: projectKey,
		},
		InjectionMode: "hybrid",
	}
	store, err := memorystore.New(storeConfig)
	if err != nil {
		return fmt.Errorf("open copied memory store: %w", err)
	}
	ctx := memorystore.WithMemoryScope(context.Background(), memorystore.ScopeContext{
		TenantID: tenantID, ProjectKey: projectKey,
	})
	ids := scenarioIDs{}
	runCitationCheck(ev)
	runCorrectionChecks(ctx, store, copyDB, projectKey, tenantID, runID(), &ids, ev)
	runForgetChecks(ctx, store, copyDB, projectKey, tenantID, runID(), &ids, ev)
	runIdempotencyChecks(ctx, store, projectKey, runID(), &ids, ev)
	runRetryChecks(ctx, store, projectKey, runID(), &ids, ev)
	runSecretAndPrivateChecks(ctx, store, copyDB, projectKey, tenantID, runID(), &ids, ev)
	runMaintenanceLeaseChecks(ctx, store, projectKey, runID(), ev)

	// Reopen the copied store after a live worker lease has expired. This is a
	// bounded restart simulation: the source workspace is never reopened for
	// writes, and the replacement store must reclaim the same durable job
	// without creating another row.
	if restarted, ok := runRestartRecoveryCheck(ctx, store, storeConfig, projectKey, runID(), ev); ok {
		store = restarted
	} else {
		store = nil
	}
	if store != nil {
		if err := store.Close(); err != nil {
			addCheck(ev, "copied store closes cleanly", false, err.Error())
		}
	}

	// Verify isolation using a second store only after the mutating store has
	// closed. The second store never points at the source database.
	if ids.CorrectedOriginal != "" {
		otherKey := projectKey + ":p25-other-project"
		other, openErr := memorystore.New(memorystore.Config{
			Root: filepath.Dir(copyDB), StorePath: filepath.Base(copyDB), Mode: "on",
			ProjectKey: otherKey,
			Scope:      memorystore.ScopeContext{TenantID: tenantID, ProjectKey: otherKey},
		})
		if openErr != nil {
			addCheck(ev, "project scope rejects another project", false, openErr.Error())
		} else {
			otherCtx := memorystore.WithMemoryScope(context.Background(), memorystore.ScopeContext{
				TenantID: tenantID, ProjectKey: otherKey,
			})
			_, getErr := other.GetRecord(otherCtx, ids.CorrectedOriginal)
			addCheck(ev, "project scope rejects another project", errors.Is(getErr, sql.ErrNoRows), "record is not visible outside its project")
			_ = other.Close()
		}
	}

	if raw, err := inspectFinal(copyDB, projectKey, tenantID, ids); err != nil {
		addCheck(ev, "copied DB final inspection", false, err.Error())
	} else {
		ev.Raw = raw
		addCheck(ev, "PRAGMA integrity_check", raw.IntegrityCheck == "ok", raw.IntegrityCheck)
		finalSum, hashErr := sha256File(copyDB)
		if hashErr != nil {
			addCheck(ev, "final copied DB SHA256", false, hashErr.Error())
		} else {
			ev.Raw.FinalDBSHA256 = finalSum
			addCheck(ev, "final copied DB SHA256", finalSum != "", finalSum)
		}
		if ids.Forgotten != "" {
			addCheck(ev, "deleted suppression remains durable", raw.SuppressionCounts["deleted"] == 1, fmt.Sprintf("count=%d", raw.SuppressionCounts["deleted"]))
		}
		if ids.CorrectedOriginal != "" {
			addCheck(ev, "rollback removes correction suppression", raw.SuppressionCounts["corrected"] == 0, fmt.Sprintf("count=%d", raw.SuppressionCounts["corrected"]))
		}
	}
	return nil
}

func runID() string {
	return fmt.Sprintf("%d-%d", time.Now().UTC().UnixNano(), os.Getpid())
}

func addCheck(ev *evidence, name string, passed bool, detail string) {
	ev.Checks = append(ev.Checks, checkEvidence{Name: name, Passed: passed, Detail: detail})
	if !passed {
		ev.Passed = false
		ev.Failures = append(ev.Failures, name)
	}
}

func runCitationCheck(ev *evidence) {
	result := memorystore.ParseMemoryCitations(
		"answer <agent-memory-citation><entry id=\"allowed-id\"/><entry id=\"not-allowed\"/></agent-memory-citation>",
		[]string{"allowed-id"},
	)
	passed := len(result.Cited) == 1 && result.Cited[0] == "allowed-id" &&
		len(result.Invalid) == 1 && result.Invalid[0] == "not-allowed" &&
		result.CleanText == "answer"
	addCheck(ev, "citation allowlist rejects an unallowed id", passed, "unallowed citation is invalid and hidden block is stripped")
}

func runCorrectionChecks(
	ctx context.Context,
	store *memorystore.Store,
	dbPath, projectKey, tenantID, idPrefix string,
	ids *scenarioIDs,
	ev *evidence,
) {
	text := "p25 verifier original claim " + idPrefix
	candidate, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "p25-correct-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic source",
		SourceRefs: []string{"p25:original:" + idPrefix}, ProjectKey: projectKey,
		Kind: "fact", Text: text, Confidence: 0.95, Sensitivity: "internal",
		SourceHash: "hash-original-" + idPrefix, SourceRevision: 1,
	})
	if err != nil {
		addCheck(ev, "correction fixture candidate inserts", false, err.Error())
		return
	}
	active, err := store.PromoteCandidate(ctx, candidate.ID)
	if err != nil {
		addCheck(ev, "correction fixture candidate promotes", false, err.Error())
		return
	}
	addCheck(ev, "correction fixture is active", active.Status == memorystore.StatusActive, string(active.Status))
	ids.CorrectedOriginal = candidate.ID

	corrected, err := store.CorrectRecord(ctx, candidate.ID, "p25 verifier corrected claim "+idPrefix)
	if err != nil {
		addCheck(ev, "correct creates a successor", false, err.Error())
		return
	}
	ids.CorrectedSuccessor = corrected.ID
	old, oldErr := store.GetRecord(ctx, candidate.ID)
	if oldErr != nil {
		addCheck(ev, "correct leaves the old record auditable", false, oldErr.Error())
		return
	}
	addCheck(ev, "correct marks the old record superseded", old.Status == memorystore.StatusSuperseded && old.SupersededBy == corrected.ID, fmt.Sprintf("status=%s", old.Status))
	addCheck(ev, "correct creates an active successor", corrected.Status == memorystore.StatusActive && corrected.SupersedesID == candidate.ID, fmt.Sprintf("status=%s", corrected.Status))

	suppressed, suppErr := suppressionCount(dbPath, projectKey, tenantID, candidate.ID, "corrected")
	addCheck(ev, "correct writes a suppression", suppErr == nil && suppressed == 1, fmt.Sprintf("count=%d", suppressed))
	if suppErr != nil {
		addCheck(ev, "correct suppression query succeeds", false, suppErr.Error())
	}
	visible, listErr := store.ListRecords(ctx, memorystore.RecordFilter{Query: text, Limit: 20})
	if listErr != nil {
		addCheck(ev, "superseded correction is not ordinarily searchable", false, listErr.Error())
	} else {
		addCheck(ev, "superseded correction is not ordinarily searchable", !containsRecord(visible.Items, candidate.ID), "old id absent from active search")
	}

	rolled, rollbackErr := store.RollbackRecord(ctx, candidate.ID, memorystore.RecordRollbackOptions{
		TargetVersion: 2, ExpectedRevision: old.Revision, Reason: "p25 verifier rollback", ChangedBy: "p25-verifier", RevertSupersede: true,
	})
	if rollbackErr != nil {
		addCheck(ev, "rollback restores the selected content", false, rollbackErr.Error())
		return
	}
	addCheck(ev, "rollback restores the original content", rolled.Status == memorystore.StatusActive && rolled.Text == text, fmt.Sprintf("status=%s revision=%d", rolled.Status, rolled.Revision))
	addCheck(ev, "rollback creates a new revision", rolled.Revision > old.Revision, fmt.Sprintf("revision=%d", rolled.Revision))
	versions, versionsErr := store.ListRecordVersions(ctx, candidate.ID)
	if versionsErr != nil {
		addCheck(ev, "rollback version history is readable", false, versionsErr.Error())
	} else {
		lastIsRollback := len(versions) > 0 && versions[len(versions)-1].Version == rolled.Revision && versions[len(versions)-1].ChangeType == "rollback"
		addCheck(ev, "rollback appends a rollback version", lastIsRollback, fmt.Sprintf("versions=%d", len(versions)))
	}
}

func runForgetChecks(
	ctx context.Context,
	store *memorystore.Store,
	dbPath, projectKey, tenantID, idPrefix string,
	ids *scenarioIDs,
	ev *evidence,
) {
	text := "p25 verifier forget claim " + idPrefix
	candidate, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "p25-forget-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-forget-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic source",
		SourceRefs: []string{"p25:forget:" + idPrefix}, ProjectKey: projectKey,
		Kind: "fact", Text: text, Confidence: 0.9, Sensitivity: "internal",
		SourceHash: "hash-forget-" + idPrefix, SourceRevision: 1,
	})
	if err != nil {
		addCheck(ev, "forget fixture candidate inserts", false, err.Error())
		return
	}
	active, err := store.PromoteCandidate(ctx, candidate.ID)
	if err != nil {
		addCheck(ev, "forget fixture candidate promotes", false, err.Error())
		return
	}
	if active.Status != memorystore.StatusActive {
		addCheck(ev, "forget fixture is active", false, string(active.Status))
		return
	}
	ids.Forgotten = candidate.ID
	if err := store.DeleteRecord(ctx, candidate.ID); err != nil {
		addCheck(ev, "forget marks a record deleted", false, err.Error())
		return
	}
	deleted, getErr := store.GetRecord(ctx, candidate.ID)
	addCheck(ev, "forget leaves a deleted tombstone", getErr == nil && deleted.Status == memorystore.StatusDeleted, fmt.Sprintf("status=%s", deleted.Status))
	suppressed, suppErr := suppressionCount(dbPath, projectKey, tenantID, candidate.ID, "deleted")
	addCheck(ev, "forget writes a deleted suppression", suppErr == nil && suppressed == 1, fmt.Sprintf("count=%d", suppressed))
	if suppErr != nil {
		addCheck(ev, "forget suppression query succeeds", false, suppErr.Error())
	}
	visible, listErr := store.ListRecords(ctx, memorystore.RecordFilter{Query: text, Limit: 20})
	if listErr != nil {
		addCheck(ev, "forgotten record is absent from ordinary listing", false, listErr.Error())
	} else {
		addCheck(ev, "forgotten record is absent from ordinary listing", !containsRecord(visible.Items, candidate.ID), "deleted id absent from active listing")
	}
	hits, searchErr := store.Search(memorystore.SearchOptions{Query: text, Limit: 20})
	if searchErr != nil {
		addCheck(ev, "forgotten record is absent from keyword search", false, searchErr.Error())
	} else {
		found := false
		for _, hit := range hits {
			if hit.Note.ID == candidate.ID {
				found = true
				break
			}
		}
		addCheck(ev, "forgotten record is absent from keyword search", !found, "deleted id absent from Search")
	}
	selection, selectErr := store.SelectForInjectV2(memorystore.InjectOptions{
		Query: text, Limit: 5, TokenBudget: 800, SkipTrace: true,
	})
	injected := containsRecord(selection.Stable, candidate.ID) || containsRecord(selection.Recall, candidate.ID)
	addCheck(ev, "forgotten record is absent from bounded injection",
		selectErr == nil && !injected, "deleted id is not selected for injection")
	if selectErr != nil {
		addCheck(ev, "forgotten injection query succeeds", false, selectErr.Error())
	}
	_, reinsertionErr := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "p25-forget-replay-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-forget-replay-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic replay",
		SourceRefs: []string{"p25:forget-replay:" + idPrefix}, ProjectKey: projectKey,
		Kind: "fact", Text: text, Confidence: 0.9, Sensitivity: "internal",
		SourceHash: "hash-forget-replay-" + idPrefix, SourceRevision: 1,
	})
	addCheck(ev, "deleted content cannot be re-extracted as a candidate",
		reinsertionErr != nil, "deletion suppression rejects the repeated content")
}

func runIdempotencyChecks(
	ctx context.Context,
	store *memorystore.Store,
	projectKey, idPrefix string,
	ids *scenarioIDs,
	ev *evidence,
) {
	jobKey := "p25-idempotent-job-" + idPrefix
	firstJob, firstErr := store.EnsureJob(ctx, memorystore.MemoryJob{
		ID: "job-p25-first-" + idPrefix, Kind: "p25_verify", JobKey: jobKey,
		Scope: memorystore.ScopeProject, ProjectKey: projectKey, MaxAttempts: 3,
	})
	secondJob, secondErr := store.EnsureJob(ctx, memorystore.MemoryJob{
		ID: "job-p25-second-" + idPrefix, Kind: "p25_verify", JobKey: jobKey,
		Scope: memorystore.ScopeProject, ProjectKey: projectKey, MaxAttempts: 3,
	})
	jobsSame := firstErr == nil && secondErr == nil && firstJob.ID != "" && firstJob.ID == secondJob.ID
	addCheck(ev, "repeated EnsureJob is idempotent", jobsSame, "same durable job id is returned")

	text := "p25 verifier idempotent candidate " + idPrefix
	candidate := memorystore.Candidate{
		SessionID: "p25-idempotent-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-idempotent-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic source",
		SourceRefs: []string{"p25:idempotent:" + idPrefix}, ProjectKey: projectKey,
		Kind: "fact", Text: text, Confidence: 0.8, Sensitivity: "internal",
		SourceHash: "hash-idempotent-" + idPrefix, SourceRevision: 1,
	}
	first, firstErr := store.InsertCandidate(ctx, candidate)
	second, secondErr := store.InsertCandidate(ctx, candidate)
	idsSame := firstErr == nil && secondErr == nil && first.ID != "" && first.ID == second.ID
	addCheck(ev, "repeated InsertCandidate is idempotent", idsSame, "same durable candidate id is returned")
	if firstErr != nil {
		addCheck(ev, "idempotent candidate first insert succeeds", false, firstErr.Error())
		return
	}
	ids.Idempotent = first.ID
	page, pageErr := store.ListRecords(ctx, memorystore.RecordFilter{Status: memorystore.StatusCandidate, Query: text, Limit: 20})
	if pageErr != nil {
		addCheck(ev, "idempotent candidate count query succeeds", false, pageErr.Error())
	} else {
		matching := 0
		for _, item := range page.Items {
			if item.ID == first.ID {
				matching++
			}
		}
		addCheck(ev, "repeated InsertCandidate leaves one candidate row", matching == 1, fmt.Sprintf("matching=%d", matching))
	}
}

func runRetryChecks(
	ctx context.Context,
	store *memorystore.Store,
	projectKey, idPrefix string,
	ids *scenarioIDs,
	ev *evidence,
) {
	job, err := store.EnsureJob(ctx, memorystore.MemoryJob{
		ID: "job-p25-retry-" + idPrefix, Kind: "p25_verify_retry",
		JobKey: "p25-retry-key-" + idPrefix, Scope: memorystore.ScopeProject,
		ProjectKey: projectKey, MaxAttempts: 3,
	})
	if err != nil {
		addCheck(ev, "retry fixture job inserts", false, err.Error())
		return
	}
	ids.RetryJob = job.ID
	firstClaim, err := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "p25-worker-a-" + idPrefix, Kind: job.Kind, JobKey: job.JobKey,
		ProjectKey: projectKey, Lease: 10 * time.Millisecond, Limit: 1, Now: time.Now().UTC(),
	})
	if err != nil || len(firstClaim) != 1 {
		addCheck(ev, "retry fixture job is claimed", err == nil && len(firstClaim) == 1, fmt.Sprintf("claims=%d", len(firstClaim)))
		return
	}
	claimedA := firstClaim[0]
	addCheck(ev, "first worker owns attempt one", claimedA.Attempt == 1 && strings.Contains(claimedA.WorkerID, "p25-worker-a"), fmt.Sprintf("attempt=%d", claimedA.Attempt))
	time.Sleep(60 * time.Millisecond)
	secondClaim, secondErr := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "p25-worker-b-" + idPrefix, Kind: job.Kind, JobKey: job.JobKey,
		ProjectKey: projectKey, Lease: time.Minute, Limit: 1, Now: time.Now().UTC(),
	})
	if secondErr != nil || len(secondClaim) != 1 {
		addCheck(ev, "expired lease is taken over", false, fmt.Sprintf("claims=%d err=%v", len(secondClaim), secondErr))
		return
	}
	claimedB := secondClaim[0]
	addCheck(ev, "expired lease is taken over", claimedB.Attempt == 2 && strings.Contains(claimedB.WorkerID, "p25-worker-b"), fmt.Sprintf("attempt=%d", claimedB.Attempt))

	staleErr := store.FailJobForWorkerAttempt(ctx, job.ID, claimedA.WorkerID, claimedA.Attempt, "stale worker", time.Now().Add(-time.Second))
	addCheck(ev, "stale worker cannot fail a taken-over job", staleErr != nil, "old lease owner is fenced")
	current, currentErr := store.GetJob(ctx, job.ID)
	addCheck(ev, "takeover keeps the replacement owner", currentErr == nil && current.Attempt == 2 && strings.Contains(current.WorkerID, "p25-worker-b"), fmt.Sprintf("attempt=%d", current.Attempt))

	failBErr := store.FailJobForWorkerAttempt(ctx, job.ID, claimedB.WorkerID, claimedB.Attempt, "retryable worker error", time.Now().Add(-time.Second))
	if failBErr != nil {
		addCheck(ev, "replacement worker failure is retryable", false, failBErr.Error())
		return
	}
	thirdClaim, thirdErr := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "p25-worker-c-" + idPrefix, Kind: job.Kind, JobKey: job.JobKey,
		ProjectKey: projectKey, Lease: time.Minute, Limit: 1, Now: time.Now().UTC(),
	})
	addCheck(ev, "failed job can be retried", thirdErr == nil && len(thirdClaim) == 1 && thirdClaim[0].Attempt == 3, fmt.Sprintf("claims=%d", len(thirdClaim)))
	if thirdErr != nil || len(thirdClaim) != 1 {
		return
	}
	failCErr := store.FailJobForWorkerAttempt(ctx, job.ID, thirdClaim[0].WorkerID, thirdClaim[0].Attempt, "final worker error", time.Now().Add(time.Second))
	final, finalErr := store.GetJob(ctx, job.ID)
	addCheck(ev, "max-attempt retry becomes failed", failCErr == nil && finalErr == nil && final.Status == memorystore.JobStatusFailed, fmt.Sprintf("status=%s", final.Status))
}

func runMaintenanceLeaseChecks(
	ctx context.Context,
	store *memorystore.Store,
	projectKey, idPrefix string,
	ev *evidence,
) {
	ownerA := "p25-maint-a-" + idPrefix
	ownerB := "p25-maint-b-" + idPrefix
	leaseA, acquiredA, acquireErr := store.AcquireMaintenanceLease(
		ctx, ownerA, "p25-verifier", time.Minute,
	)
	addCheck(ev, "maintenance lease is acquired", acquireErr == nil && acquiredA && leaseA.FencingToken > 0, fmt.Sprintf("acquired=%t err=%v", acquiredA, acquireErr))
	if acquireErr != nil || !acquiredA {
		return
	}

	observed, acquiredB, observedErr := store.AcquireMaintenanceLease(
		ctx, ownerB, "p25-verifier", time.Minute,
	)
	addCheck(ev, "live maintenance lease blocks another owner",
		observedErr == nil && !acquiredB && observed.OwnerID == ownerA,
		fmt.Sprintf("acquired=%t owner=%s err=%v", acquiredB, observed.OwnerID, observedErr))

	releaseErr := store.ReleaseMaintenanceLease(ctx, leaseA)
	addCheck(ev, "maintenance lease release expires the owner",
		releaseErr == nil, fmt.Sprintf("err=%v", releaseErr))
	if releaseErr != nil {
		return
	}

	leaseB, tookOver, takeoverErr := store.AcquireMaintenanceLease(
		ctx, ownerB, "p25-verifier", time.Minute,
	)
	addCheck(ev, "released maintenance lease is taken over",
		takeoverErr == nil && tookOver && leaseB.OwnerID == ownerB &&
			leaseB.FencingToken > leaseA.FencingToken,
		fmt.Sprintf("acquired=%t token=%d previous=%d err=%v",
			tookOver, leaseB.FencingToken, leaseA.FencingToken, takeoverErr))
	if takeoverErr != nil || !tookOver {
		return
	}

	renewed, renewErr := store.RenewMaintenanceLease(ctx, leaseB, time.Minute)
	addCheck(ev, "maintenance lease renewal preserves the fence",
		renewErr == nil && renewed.OwnerID == ownerB &&
			renewed.FencingToken == leaseB.FencingToken &&
			renewed.ExpiresAt.After(renewed.HeartbeatAt),
		fmt.Sprintf("token=%d err=%v", renewed.FencingToken, renewErr))
	if renewErr == nil {
		addCheck(ev, "replacement maintenance lease releases cleanly",
			store.ReleaseMaintenanceLease(ctx, renewed) == nil, "released replacement owner")
	}
}

// runRestartRecoveryCheck simulates a process restart around an expired worker
// lease. It returns the reopened store so callers can still close it normally.
func runRestartRecoveryCheck(
	ctx context.Context,
	store *memorystore.Store,
	config memorystore.Config,
	projectKey, idPrefix string,
	ev *evidence,
) (*memorystore.Store, bool) {
	job, err := store.EnsureJob(ctx, memorystore.MemoryJob{
		ID: "job-p25-restart-" + idPrefix, Kind: "p25_verify_restart",
		JobKey: "p25-restart-key-" + idPrefix, Scope: memorystore.ScopeProject,
		ProjectKey: projectKey, MaxAttempts: 3,
	})
	if err != nil {
		addCheck(ev, "restart fixture job inserts", false, err.Error())
		return store, true
	}
	first, err := store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "p25-restart-worker-a-" + idPrefix, Kind: job.Kind,
		JobKey: job.JobKey, ProjectKey: projectKey, Lease: 15 * time.Millisecond,
		Limit: 1, Now: time.Now().UTC(),
	})
	if err != nil || len(first) != 1 {
		addCheck(ev, "restart fixture job is claimed", err == nil && len(first) == 1,
			fmt.Sprintf("claims=%d err=%v", len(first), err))
		return store, true
	}
	addCheck(ev, "restart fixture has first attempt", first[0].Attempt == 1,
		fmt.Sprintf("attempt=%d", first[0].Attempt))

	if err := store.Close(); err != nil {
		addCheck(ev, "store closes before restart", false, err.Error())
		return nil, false
	}
	reopened, err := memorystore.New(config)
	if err != nil {
		addCheck(ev, "store reopens after restart", false, err.Error())
		return nil, false
	}
	persisted, persistedErr := reopened.GetJob(ctx, job.ID)
	addCheck(ev, "running job survives store restart",
		persistedErr == nil && persisted.Status == memorystore.JobStatusRunning &&
			persisted.Attempt == 1 && persisted.WorkerID == first[0].WorkerID,
		fmt.Sprintf("status=%s attempt=%d err=%v", persisted.Status, persisted.Attempt, persistedErr))

	time.Sleep(60 * time.Millisecond)
	second, secondErr := reopened.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: "p25-restart-worker-b-" + idPrefix, Kind: job.Kind,
		JobKey: job.JobKey, ProjectKey: projectKey, Lease: time.Minute,
		Limit: 1, Now: time.Now().UTC(),
	})
	addCheck(ev, "expired worker lease is recovered after restart",
		secondErr == nil && len(second) == 1 && second[0].Attempt == 2 &&
			second[0].WorkerID == "p25-restart-worker-b-"+idPrefix,
		fmt.Sprintf("claims=%d attempt=%d err=%v", len(second), attemptOf(second), secondErr))
	if secondErr == nil && len(second) == 1 {
		completeErr := reopened.CompleteJobForWorkerAttempt(
			ctx, job.ID, second[0].WorkerID, second[0].Attempt, "p25-restart-recovered",
		)
		addCheck(ev, "recovered restart job completes once",
			completeErr == nil, fmt.Sprintf("err=%v", completeErr))
	}
	return reopened, true
}

func attemptOf(jobs []memorystore.MemoryJob) int {
	if len(jobs) == 0 {
		return 0
	}
	return jobs[0].Attempt
}

func runSecretAndPrivateChecks(
	ctx context.Context,
	store *memorystore.Store,
	dbPath, projectKey, tenantID, idPrefix string,
	ids *scenarioIDs,
	ev *evidence,
) {
	_, secretErr := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "p25-secret-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-secret-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic source", ProjectKey: projectKey,
		Kind: "fact", Text: "api_key=sk-123456789012345678901234", Confidence: 0.8,
		Sensitivity: "internal", SourceHash: "hash-secret-" + idPrefix, SourceRevision: 1,
	})
	addCheck(ev, "secret-shaped candidate is rejected", secretErr != nil, "secret-shaped content must not be persisted")

	privateText := "p25 verifier private evidence " + idPrefix
	privateCandidate, privateErr := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "p25-private-" + idPrefix, SessionGeneration: 1,
		TurnID: "turn-private-" + idPrefix, SourceKind: "session_extract",
		SourceType: "test", SourceQuote: "p25 synthetic source", ProjectKey: projectKey,
		Kind: "fact", Text: privateText, Confidence: 0.8, Sensitivity: "private",
		SourceHash: "hash-private-" + idPrefix, SourceRevision: 1,
	})
	if privateErr != nil {
		addCheck(ev, "private evidence fixture inserts", false, privateErr.Error())
		return
	}
	privateActive, privateErr := store.PromoteCandidate(ctx, privateCandidate.ID)
	if privateErr != nil {
		addCheck(ev, "private evidence fixture promotes", false, privateErr.Error())
		return
	}
	ids.Private = privateActive.ID
	selection, selectErr := store.SelectForInjectV2(memorystore.InjectOptions{Query: privateText, Limit: 5, TokenBudget: 800, SkipTrace: true})
	selectionFound := containsRecord(selection.Stable, privateActive.ID) || containsRecord(selection.Recall, privateActive.ID)
	addCheck(ev, "private evidence is excluded from injection", selectErr == nil && !selectionFound, "private record is not injectable")
	if selectErr != nil {
		addCheck(ev, "private injection query succeeds", false, selectErr.Error())
	}
	_, summaryErr := store.CompileSummary(ctx, memorystore.Summary{
		Text: "p25 verifier must not summarize private evidence",
	}, []string{privateActive.ID})
	addCheck(ev, "private evidence is rejected from injectable summaries", summaryErr != nil, "private record cannot enter a summary")
	_, coreErr := store.CreateCoreCandidate(ctx, memorystore.CoreMemoryCandidateOptions{
		ScopeKind: memorystore.ScopeProject, ScopeKey: projectKey,
		Content:   "p25 verifier core candidate from private evidence " + idPrefix,
		SourceIDs: []string{privateActive.ID}, GeneratedBy: "p25-verifier", Reason: "private evidence negative case",
	})
	addCheck(ev, "private evidence is rejected as core evidence", coreErr != nil, "private source is not eligible for core memory")
	if _, err := suppressionCount(dbPath, projectKey, tenantID, privateActive.ID, "deleted"); err != nil {
		// This read is deliberately not a required lifecycle assertion; it only
		// proves that the negative case did not accidentally delete the source.
		addCheck(ev, "private negative case leaves no deletion suppression", false, err.Error())
	}
}

func containsRecord(records []memorystore.Record, id string) bool {
	for _, record := range records {
		if record.ID == id {
			return true
		}
	}
	return false
}

func locateWorkspaceDB(input string) (string, string, error) {
	path, err := filepath.Abs(strings.TrimSpace(input))
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("workspace path: %w", err)
	}
	if info.IsDir() {
		base := strings.ToLower(filepath.Base(path))
		switch base {
		case "memory":
			return filepath.Join(path, "memory.db"), filepath.Dir(filepath.Dir(path)), nil
		case ".aicli":
			return filepath.Join(path, "memory", "memory.db"), filepath.Dir(path), nil
		default:
			return filepath.Join(path, ".aicli", "memory", "memory.db"), path, nil
		}
	}
	root := filepath.Dir(path)
	if strings.EqualFold(filepath.Base(path), "memory.db") &&
		strings.EqualFold(filepath.Base(root), "memory") &&
		strings.EqualFold(filepath.Base(filepath.Dir(root)), ".aicli") {
		root = filepath.Dir(filepath.Dir(root))
	}
	return path, root, nil
}

func forbiddenRealDB(path string) bool {
	canonical, err := canonicalPath(path)
	if err != nil {
		return false
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	cwd, _ = canonicalPath(cwd)
	roots := []string{cwd}
	for current := cwd; ; current = filepath.Dir(current) {
		roots = append(roots, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
	}
	// The recommended command is run from backend/, while some callers run it
	// from the repository root. Check both layouts without ever opening the
	// protected path.
	if gitRoot := strings.TrimSpace(gitRepositoryRoot(cwd)); gitRoot != "" {
		roots = append(roots, gitRoot, filepath.Join(gitRoot, "backend"))
	}
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		root, err = canonicalPath(root)
		if err != nil {
			continue
		}
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		for _, candidate := range []string{
			filepath.Join(root, ".aicli", "memory", "memory.db"),
			filepath.Join(root, "backend", ".aicli", "memory", "memory.db"),
		} {
			if samePath(canonical, candidate) {
				return true
			}
		}
	}
	return false
}

func gitRepositoryRoot(cwd string) string {
	command := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel")
	output, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func ensureRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func canonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return filepath.Clean(resolved), nil
	}
	return absolute, nil
}

func samePath(left, right string) bool {
	leftCanonical, leftErr := canonicalPath(left)
	rightCanonical, rightErr := canonicalPath(right)
	if leftErr != nil || rightErr != nil {
		return filepath.Clean(left) == filepath.Clean(right)
	}
	return strings.EqualFold(leftCanonical, rightCanonical)
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	rel = filepath.Clean(rel)
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func copyDatabase(source, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := source + suffix
		dst := destination + suffix
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return err
		}
		if _, err := os.Stat(src); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if err := copyFile(src, dst); err != nil {
			return fmt.Errorf("copy %s: %w", suffix, err)
		}
	}
	return nil
}

func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func sidecarHashes(dbPath string) map[string]string {
	out := make(map[string]string)
	for _, suffix := range []string{"-wal", "-shm"} {
		path := dbPath + suffix
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if sum, err := sha256File(path); err == nil {
			out[suffix] = sum
		}
	}
	return out
}

func sameStringMap(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func inspectScope(dbPath string) (scopeValues, error) {
	result := scopeValues{Projects: make(map[string]map[string]struct{})}
	db, err := sqliteutil.OpenFile(dbPath, true)
	if err != nil {
		return result, err
	}
	defer db.Close()
	// Entries are authoritative when present. Jobs/suppressions cover a
	// retained DB whose extraction produced no durable entry yet.
	for _, table := range []string{"memory_entries", "memory_jobs", "memory_suppressions"} {
		rows, queryErr := db.QueryContext(context.Background(),
			"SELECT DISTINCT TRIM(COALESCE(project_key,'')), TRIM(COALESCE(tenant_id,'')) FROM "+table+" WHERE TRIM(COALESCE(project_key,'')) <> ''")
		if queryErr != nil {
			continue
		}
		for rows.Next() {
			var project, tenant string
			if scanErr := rows.Scan(&project, &tenant); scanErr != nil {
				_ = rows.Close()
				return result, scanErr
			}
			if result.Projects[project] == nil {
				result.Projects[project] = make(map[string]struct{})
			}
			result.Projects[project][tenant] = struct{}{}
		}
		_ = rows.Close()
	}
	return result, nil
}

func chooseProjectKey(explicit, derived string, projects map[string]map[string]struct{}) (string, error) {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit, nil
	}
	derived = strings.TrimSpace(derived)
	if derived != "" {
		if _, ok := projects[derived]; ok || len(projects) == 0 {
			return derived, nil
		}
	}
	if len(projects) == 1 {
		for project := range projects {
			return project, nil
		}
	}
	if len(projects) == 0 {
		return "", errors.New("cannot infer project key; pass --project-key for a nonstandard workspace")
	}
	keys := make([]string, 0, len(projects))
	for project := range projects {
		keys = append(keys, project)
	}
	sort.Strings(keys)
	return "", fmt.Errorf("copied DB contains multiple project keys (%s); pass --project-key", strings.Join(keys, ", "))
}

func chooseTenantID(explicit, project string, projects map[string]map[string]struct{}) (string, error) {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit, nil
	}
	values := projects[project]
	if len(values) == 0 {
		return "", nil
	}
	if len(values) == 1 {
		for tenant := range values {
			return tenant, nil
		}
	}
	// A mixed empty/non-empty tenant set is ambiguous: selecting the empty
	// tenant would silently hide the non-empty rows.
	keys := make([]string, 0, len(values))
	for tenant := range values {
		keys = append(keys, tenant)
	}
	sort.Strings(keys)
	return "", fmt.Errorf("project %q contains multiple tenant ids (%s); pass --tenant-id", project, strings.Join(keys, ", "))
}

func suppressionCount(dbPath, projectKey, tenantID, sourceID, reason string) (int, error) {
	db, err := sqliteutil.OpenFile(dbPath, true)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var count int
	err = db.QueryRowContext(context.Background(), `
SELECT COUNT(1) FROM memory_suppressions
WHERE project_key = ? AND tenant_id = ? AND source_memory_id = ? AND reason = ?
`, projectKey, tenantID, sourceID, reason).Scan(&count)
	return count, err
}

func inspectFinal(dbPath, projectKey, tenantID string, ids scenarioIDs) (rawEvidence, error) {
	result := rawEvidence{SuppressionCounts: make(map[string]int)}
	db, err := sqliteutil.OpenFile(dbPath, true)
	if err != nil {
		return result, err
	}
	defer db.Close()
	if err := db.QueryRowContext(context.Background(), "PRAGMA integrity_check").Scan(&result.IntegrityCheck); err != nil {
		return result, err
	}
	var checkpoint string
	_ = db.QueryRowContext(context.Background(), "PRAGMA wal_checkpoint(PASSIVE)").Scan(new(int), new(int), &checkpoint)
	result.Checkpoint = checkpoint
	for _, item := range []struct {
		id     string
		reason string
		key    string
	}{
		{ids.CorrectedOriginal, "corrected", "corrected"},
		{ids.Forgotten, "deleted", "deleted"},
	} {
		if item.id == "" {
			continue
		}
		var count int
		if err := db.QueryRowContext(context.Background(), `
SELECT COUNT(1) FROM memory_suppressions
WHERE project_key = ? AND tenant_id = ? AND source_memory_id = ? AND reason = ?
`, projectKey, tenantID, item.id, item.reason).Scan(&count); err != nil {
			return result, err
		}
		result.SuppressionCounts[item.key] = count
	}
	if ids.Idempotent != "" {
		if err := db.QueryRowContext(context.Background(),
			"SELECT COUNT(1) FROM memory_entries WHERE id = ? AND project_key = ?", ids.Idempotent, projectKey).Scan(&result.IdempotentCandidateRows); err != nil {
			return result, err
		}
	}
	if ids.RetryJob != "" {
		var status string
		if err := db.QueryRowContext(context.Background(),
			"SELECT status, attempt FROM memory_jobs WHERE id = ? AND project_key = ?", ids.RetryJob, projectKey).Scan(&status, &result.JobAttempt); err != nil {
			return result, err
		}
		result.JobStatus = status
	}
	return result, nil
}

func writeEvidence(dir string, ev evidence) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "memory-p25-evidence.json")
	data, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o600)
}
