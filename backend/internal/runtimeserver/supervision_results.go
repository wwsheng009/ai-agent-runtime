package runtimeserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// P0-4 改动 1/2：结果与产物读出口。
//
// 数据源优先级（plan §3.4）：
//  1. batch task：SubagentTaskRecord.ResultSummary（TaskResult JSON，兼容
//     agentresult.Result 投影）与 ArtifactRef；
//  2. 单子会话：execution run 的 ResultRef/ErrorCode（仅快照 include_results 行）；
//  3. mailbox v2 terminal report（status/summary/body/error_class）兜底。
//
// 读顺序严格只读：不写任何 durable 行，不产生事件，不改变既有输出——默认
// include_results=false 或控制器 nil 时不经过这些代码路径。
const (
	// maxResultBatches bounds the per-scope batch scan of the result readers.
	maxResultBatches = 32
	// maxResultMailboxMessages bounds the mailbox terminal-report fallback scan.
	maxResultMailboxMessages = 64
	// maxResultMailboxPages bounds the forward scan so progress rows cannot
	// starve the terminal report that follows them.
	maxResultMailboxPages = 16
	// maxRunResultLookups bounds per-row execution-run lookups in one snapshot.
	maxRunResultLookups = 32
)

// SupervisionResultSource reads bounded child results for one supervision
// scope. It is shared by the snapshot result decoration
// (ListDescendantResults) and the subagent_inspect_task tool (LoadAgentResult).
type SupervisionResultSource struct {
	// Batches is the durable subagent batch control plane (primary source).
	Batches subagentbatch.BatchStore
	// Mailbox is the durable mailbox-v2 parent inbox used for terminal child
	// reports not covered by the batch store. nil disables the fallback.
	Mailbox agentmailbox.Store
}

// NewSupervisionResultSource builds the read-only result source. Either store
// may be nil: a host without durable batches still answers from mailbox-v2
// terminal reports, and a host without both reports no_result_recorded.
func NewSupervisionResultSource(batches subagentbatch.BatchStore, mailbox agentmailbox.Store) *SupervisionResultSource {
	return &SupervisionResultSource{Batches: batches, Mailbox: mailbox}
}

// NewDescendantResultProvider decorates a descendant provider so
// include_results snapshots carry the bounded result projection. The returned
// provider implements both supervision.DescendantProvider and
// supervision.ResultSource; a nil base is returned unchanged so a host without
// a provider keeps behaving exactly as before.
func NewDescendantResultProvider(base supervision.DescendantProvider, source supervision.ResultSource, runs supervision.ExecutionRunStore, agents agentcontrol.AgentRegistryReader) supervision.DescendantProvider {
	if base == nil {
		return nil
	}
	return &resultDescendantProvider{base: base, source: source, runs: runs, agents: agents}
}

type resultDescendantProvider struct {
	base   supervision.DescendantProvider
	source supervision.ResultSource
	runs   supervision.ExecutionRunStore
	agents agentcontrol.AgentRegistryReader
}

func (p *resultDescendantProvider) ListDescendants(ctx context.Context, scope supervision.Scope) ([]supervision.DescendantState, error) {
	return p.base.ListDescendants(ctx, scope)
}

// ListDescendantsWithResults is the include_results read path: the base
// runtime projection plus bounded results (batch → execution run reference).
func (p *resultDescendantProvider) ListDescendantsWithResults(ctx context.Context, scope supervision.Scope) ([]supervision.DescendantState, error) {
	states, err := p.base.ListDescendants(ctx, scope)
	if err != nil {
		return nil, err
	}
	if p.source == nil || len(states) == 0 {
		return states, nil
	}
	results, err := p.source.ListDescendantResults(ctx, scope)
	if err != nil {
		return nil, err
	}
	lookups := 0
	for index := range states {
		sessionID := strings.TrimSpace(states[index].ID)
		if result, ok := results[sessionID]; ok {
			applyResultToState(&states[index], result)
			continue
		}
		if p.runs == nil || sessionID == "" || lookups >= maxRunResultLookups {
			continue
		}
		if states[index].Kind != supervision.SubjectAgentSession && states[index].Kind != supervision.SubjectAgentRun {
			continue
		}
		lookups++
		if result := p.executionRunResult(ctx, sessionID); result != nil {
			applyResultToState(&states[index], *result)
		}
	}
	return states, nil
}

// ListDescendantResults exposes the source directly (used by subagent_inspect_task
// hosts that only hold the provider).
func (p *resultDescendantProvider) ListDescendantResults(ctx context.Context, scope supervision.Scope) (map[string]supervision.DescendantResult, error) {
	if p.source == nil {
		return nil, nil
	}
	return p.source.ListDescendantResults(ctx, scope)
}

// LoadAgentResult exposes the record lookup to subagent_inspect_task.
func (p *resultDescendantProvider) LoadAgentResult(ctx context.Context, scope supervision.Scope, sessionID, taskID string) (supervision.AgentResultRecord, bool, error) {
	if p.source == nil {
		return supervision.AgentResultRecord{}, false, nil
	}
	record, found, err := p.source.LoadAgentResult(ctx, scope, sessionID, taskID)
	if err != nil || found {
		return record, found, err
	}
	// id may be an agent path ("/root/child"): resolve it through the
	// AgentControl graph and retry once, still inside the caller's scope.
	resolved := p.agentSessionID(ctx, scope, sessionID)
	if resolved == "" || strings.EqualFold(resolved, strings.TrimSpace(sessionID)) {
		return record, false, nil
	}
	return p.source.LoadAgentResult(ctx, scope, resolved, taskID)
}

// agentSessionID maps an agent id / session id / path inside the scope to the
// durable child session id. Best-effort: unknown targets return "".
func (p *resultDescendantProvider) agentSessionID(ctx context.Context, scope supervision.Scope, target string) string {
	target = strings.TrimSpace(target)
	rootSessionID := strings.TrimSpace(scope.RootSessionID)
	if p.agents == nil || target == "" || rootSessionID == "" {
		return ""
	}
	records, err := p.agents.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: rootSessionID,
		IncludeClosed: true,
	})
	if err != nil {
		return ""
	}
	targetPath := strings.Trim(target, "/")
	for _, record := range records {
		if strings.EqualFold(strings.TrimSpace(record.SessionID), target) ||
			strings.EqualFold(strings.TrimSpace(record.AgentID), target) {
			return strings.TrimSpace(record.SessionID)
		}
		if targetPath != "" && strings.EqualFold(strings.Trim(record.AgentPath, "/"), targetPath) {
			return firstNonEmptyResultValue(record.SessionID, record.AgentID)
		}
	}
	return ""
}

func (p *resultDescendantProvider) executionRunResult(ctx context.Context, sessionID string) *supervision.DescendantResult {
	runs, err := p.runs.ListExecutionRunsBySession(ctx, sessionID, 1)
	if err != nil || len(runs) == 0 {
		return nil
	}
	run := runs[0]
	ref := strings.TrimSpace(run.ResultRef)
	errorClass := strings.TrimSpace(run.ErrorCode)
	if ref == "" && errorClass == "" {
		return nil
	}
	result := &supervision.DescendantResult{
		Status:     strings.TrimSpace(run.Status),
		ErrorClass: errorClass,
	}
	if ref != "" {
		result.ArtifactRefs = []string{ref}
	}
	if run.FinishedAt != nil {
		finished := run.FinishedAt.UTC()
		result.FinishedAt = &finished
	}
	return result
}

func applyResultToState(state *supervision.DescendantState, result supervision.DescendantResult) {
	if state == nil {
		return
	}
	if strings.TrimSpace(result.Status) != "" {
		state.ResultStatus = strings.TrimSpace(result.Status)
	}
	state.ResultSummary, state.ResultTruncated = supervision.BoundResultSummary(result.Summary, result.Truncated)
	state.ArtifactRefs = append(state.ArtifactRefs, supervision.BoundArtifactRefs(result.ArtifactRefs)...)
	if strings.TrimSpace(result.ErrorClass) != "" {
		state.ErrorClass = strings.TrimSpace(result.ErrorClass)
	}
	if result.FinishedAt != nil {
		finished := result.FinishedAt.UTC()
		state.FinishedAt = &finished
	}
}

// ListDescendantResults returns bounded results keyed by child session id:
// batch task records first, mailbox-v2 terminal reports for the sessions the
// batch store does not cover.
func (s *SupervisionResultSource) ListDescendantResults(ctx context.Context, scope supervision.Scope) (map[string]supervision.DescendantResult, error) {
	if s == nil {
		return nil, nil
	}
	out := make(map[string]supervision.DescendantResult)
	refs, err := s.scopeTasks(ctx, scope)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		sessionID := taskChildSessionID(ref.task)
		if sessionID == "" {
			continue
		}
		out[sessionID] = descendantResultFromTask(ref.task)
	}
	// Mailbox fallback: best-effort only. A missing/failed mailbox read must
	// not fail the snapshot when the batch source already answered.
	for _, record := range s.mailboxRecords(ctx, scope) {
		sessionID := strings.TrimSpace(record.SessionID)
		if sessionID == "" {
			continue
		}
		if _, exists := out[sessionID]; exists {
			continue
		}
		out[sessionID] = descendantResultFromRecord(record)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// LoadAgentResult resolves one target: batch task TaskResult first, terminal
// mailbox-v2 report second, found=false ("no_result_recorded")
// otherwise.
func (s *SupervisionResultSource) LoadAgentResult(ctx context.Context, scope supervision.Scope, sessionID, taskID string) (supervision.AgentResultRecord, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	taskID = strings.TrimSpace(taskID)
	if s == nil || (sessionID == "" && taskID == "") {
		return supervision.AgentResultRecord{}, false, nil
	}
	if s.Batches != nil {
		refs, err := s.scopeTasks(ctx, scope)
		if err != nil {
			return supervision.AgentResultRecord{}, false, err
		}
		// The parent-facing contract is task-id-first (architecture §8.5):
		// callers commonly pass the mailbox task id as id, and sometimes omit
		// id entirely. Resolve that alias locally inside the already-scoped
		// task set; it never widens the caller's scope.
		idIsTask := false
		for _, ref := range refs {
			if strings.EqualFold(strings.TrimSpace(ref.task.TaskID), sessionID) {
				idIsTask = true
				break
			}
		}
		taskTarget := taskID
		if taskTarget == "" && idIsTask {
			taskTarget = sessionID
		}
		var pending *supervision.AgentResultRecord
		for _, ref := range refs {
			refTaskID := strings.TrimSpace(ref.task.TaskID)
			if taskTarget != "" && !strings.EqualFold(refTaskID, taskTarget) {
				continue
			}
			record, ok := loadBatchTaskResult(ref.task)
			if !ok {
				// P1-1 / H7: the durable task row exists but has no result
				// capsule yet. A task that is still in flight must answer
				// pending_binding instead of "no result recorded", so the
				// caller waits for the binding rather than re-dispatching it.
				if taskTarget != "" && !ref.task.Status.Terminal() && pending == nil {
					entry := supervision.AgentResultRecord{
						Source:    supervision.ResultSourceTaskResult,
						TaskID:    refTaskID,
						SessionID: taskChildSessionID(ref.task),
						Status:    supervision.ReadResultStatusPendingBinding,
						Summary: fmt.Sprintf("task %s is %s; its child session binding/result is not durable yet",
							refTaskID, ref.task.Status),
					}
					pending = &entry
				}
				continue
			}
			if sessionID != "" &&
				!strings.EqualFold(strings.TrimSpace(record.SessionID), sessionID) &&
				!(idIsTask && strings.EqualFold(refTaskID, sessionID)) {
				continue
			}
			return record, true, nil
		}
		// A pending task still loses to a real mailbox terminal report: the
		// fallback below gets its chance first, then we answer pending_binding.
		if pending != nil {
			for _, record := range s.mailboxRecords(ctx, scope) {
				if sessionID != "" &&
					!strings.EqualFold(strings.TrimSpace(record.SessionID), sessionID) &&
					!strings.EqualFold(strings.TrimSpace(record.TaskID), sessionID) {
					continue
				}
				if taskTarget != "" && !strings.EqualFold(strings.TrimSpace(record.TaskID), taskTarget) {
					continue
				}
				return record, true, nil
			}
			return *pending, true, nil
		}
	}
	taskTarget := taskID
	if taskTarget == "" {
		taskTarget = sessionID
	}
	for _, record := range s.mailboxRecords(ctx, scope) {
		if sessionID != "" &&
			!strings.EqualFold(strings.TrimSpace(record.SessionID), sessionID) &&
			!strings.EqualFold(strings.TrimSpace(record.TaskID), sessionID) {
			continue
		}
		if taskTarget != "" && strings.EqualFold(strings.TrimSpace(record.SessionID), sessionID) {
			// A child-session read may match without task_id; a task-target read
			// still has to match the mailbox task identity.
			if taskID != "" && !strings.EqualFold(strings.TrimSpace(record.TaskID), taskID) {
				continue
			}
		} else if taskTarget != "" && !strings.EqualFold(strings.TrimSpace(record.TaskID), taskTarget) {
			continue
		}
		return record, true, nil
	}
	return supervision.AgentResultRecord{}, false, nil
}

// batchTaskRef pairs a task with its batch for scope-bound reads.
type batchTaskRef struct {
	batch subagentbatch.SubagentBatch
	task  subagentbatch.SubagentTaskRecord
}

// scopeTasks lists the scope's batch tasks with two bounded reads: one keyed
// by parent session, one by durable root scope (team lead), deduped by batch.
func (s *SupervisionResultSource) scopeTasks(ctx context.Context, scope supervision.Scope) ([]batchTaskRef, error) {
	if s == nil || s.Batches == nil {
		return nil, nil
	}
	batches := make([]subagentbatch.SubagentBatch, 0, maxResultBatches)
	seen := make(map[string]bool)
	appendBatches := func(list []subagentbatch.SubagentBatch) {
		for _, batch := range list {
			batchID := strings.TrimSpace(batch.BatchID)
			if batchID == "" || seen[batchID] {
				continue
			}
			seen[batchID] = true
			batches = append(batches, batch)
		}
	}
	if parentSessionID := strings.TrimSpace(scope.RootSessionID); parentSessionID != "" {
		list, err := s.Batches.ListBatches(ctx, subagentbatch.BatchFilter{
			ParentSessionID: parentSessionID,
			Limit:           maxResultBatches,
		})
		if err != nil {
			return nil, err
		}
		appendBatches(list)
	}
	if rootScopeID := strings.TrimSpace(scope.RootTeamID); rootScopeID != "" {
		list, err := s.Batches.ListBatches(ctx, subagentbatch.BatchFilter{
			RootScopeID: rootScopeID,
			Limit:       maxResultBatches,
		})
		if err != nil {
			return nil, err
		}
		appendBatches(list)
	}
	refs := make([]batchTaskRef, 0, len(batches))
	for _, batch := range batches {
		tasks, err := s.Batches.ListTasks(ctx, batch.BatchID)
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			refs = append(refs, batchTaskRef{batch: batch, task: task})
		}
	}
	return refs, nil
}

// mailboxRecords reads terminal mailbox-v2 reports for the scope's parent
// session and normalizes them to result records. The mailbox is partitioned by
// parent session, so the scope's root session is the only query key.
func (s *SupervisionResultSource) mailboxRecords(ctx context.Context, scope supervision.Scope) []supervision.AgentResultRecord {
	parentSessionID := strings.TrimSpace(scope.RootSessionID)
	if s == nil || s.Mailbox == nil || parentSessionID == "" {
		return nil
	}
	const pageSize = 256
	latest := make(map[string]mailboxResultRecord)
	var afterSeq int64
	for page := 0; page < maxResultMailboxPages && len(latest) < maxResultMailboxMessages; page++ {
		messages, err := s.Mailbox.ReadAfter(ctx, parentSessionID, agentmailbox.ConsumerDebug, afterSeq, pageSize)
		if err != nil {
			break
		}
		for _, message := range messages {
			if message.Kind != agentmailbox.KindTerminal {
				continue
			}
			record, ok := completionRecord(message)
			if !ok {
				continue
			}
			key := strings.TrimSpace(message.TaskID)
			if key == "" {
				key = strings.TrimSpace(message.ChildID)
			}
			if key == "" {
				continue
			}
			existing, exists := latest[key]
			if !exists || message.Seq > existing.seq {
				latest[key] = mailboxResultRecord{seq: message.Seq, record: record}
			}
		}
		if len(messages) < pageSize {
			break
		}
		lastSeq := messages[len(messages)-1].Seq
		if lastSeq <= afterSeq {
			break
		}
		afterSeq = lastSeq
	}
	ordered := make([]mailboxResultRecord, 0, len(latest))
	for _, record := range latest {
		ordered = append(ordered, record)
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].seq < ordered[j].seq })
	out := make([]supervision.AgentResultRecord, 0, len(ordered))
	for _, record := range ordered {
		out = append(out, record.record)
	}
	return out
}

type mailboxResultRecord struct {
	seq    int64
	record supervision.AgentResultRecord
}

// loadBatchTaskResult decodes one durable task result capsule. A terminal task
// with a recorded artifact ref or error class counts as a result even when the
// inline capsule is empty.
func loadBatchTaskResult(task subagentbatch.SubagentTaskRecord) (supervision.AgentResultRecord, bool) {
	record := batchTaskRecord(task)
	if len(task.ResultSummary) == 0 && strings.TrimSpace(task.ArtifactRef) == "" && strings.TrimSpace(task.ErrorClass) == "" {
		return record, false
	}
	return record, true
}

func batchTaskRecord(task subagentbatch.SubagentTaskRecord) supervision.AgentResultRecord {
	record := supervision.AgentResultRecord{
		Source:     supervision.ResultSourceTaskResult,
		TaskID:     strings.TrimSpace(task.TaskID),
		SessionID:  strings.TrimSpace(task.ChildSessionID),
		Status:     taskStatusText(task.Status),
		FinishedAt: task.FinishedAt,
	}
	capsule, contract := decodeStoredResult(task.ResultSummary)
	switch {
	case contract != nil:
		record.Summary = strings.TrimSpace(contract.Summary)
		if status := strings.TrimSpace(string(contract.Status)); status != "" {
			record.Status = status
		}
		for _, finding := range contract.Findings {
			if summary := strings.TrimSpace(finding.Summary); summary != "" {
				record.Findings = append(record.Findings, summary)
			}
		}
		for _, change := range contract.Changes {
			record.Changes = append(record.Changes, supervision.AgentResultChange{
				Path:         strings.TrimSpace(change.Path),
				Summary:      strings.TrimSpace(change.Summary),
				Status:       strings.TrimSpace(change.Status),
				ArtifactRefs: append([]string(nil), change.ArtifactRefs...),
			})
		}
		for _, artifact := range contract.Artifacts {
			if ref := firstNonEmptyResultValue(artifact.URI, artifact.ID); ref != "" {
				record.Artifacts = append(record.Artifacts, ref)
			}
		}
		for _, item := range contract.Errors {
			record.Errors = append(record.Errors, supervision.AgentResultError{
				Code:       strings.TrimSpace(item.Code),
				Message:    strings.TrimSpace(item.Message),
				Retryable:  item.Retryable,
				NextAction: strings.TrimSpace(item.NextAction),
			})
		}
		record.Usage = supervision.AgentResultUsage{
			InputTokens:  contract.Usage.InputTokens,
			OutputTokens: contract.Usage.OutputTokens,
			TotalTokens:  contract.Usage.TotalTokens,
			ToolCalls:    contract.Usage.ToolCalls,
			DurationMS:   contract.Usage.DurationMS,
		}
		record.Success = contract.Status == agentresult.StatusSucceeded || contract.Status == agentresult.StatusPartiallyCompleted
	case capsule != nil:
		record.Success = capsule.Success
		record.Summary = strings.TrimSpace(capsule.Summary)
		for _, finding := range capsule.Findings {
			if finding = strings.TrimSpace(finding); finding != "" {
				record.Findings = append(record.Findings, finding)
			}
		}
		for _, patch := range capsule.Patches {
			record.Changes = append(record.Changes, supervision.AgentResultChange{
				Path:         strings.TrimSpace(patch.Path),
				Summary:      strings.TrimSpace(patch.Summary),
				Status:       strings.TrimSpace(patch.ApplyStatus),
				ArtifactRefs: append([]string(nil), patch.ArtifactRefs...),
			})
		}
		if capsule.UsageTotal > 0 {
			record.Usage.TotalTokens = capsule.UsageTotal
		}
		if errorText := strings.TrimSpace(capsule.Error); errorText != "" {
			record.Errors = append(record.Errors, supervision.AgentResultError{
				Code:    strings.TrimSpace(task.ErrorCode),
				Message: errorText,
			})
		}
		if ref := strings.TrimSpace(capsule.ArtifactRef); ref != "" {
			record.Artifacts = append(record.Artifacts, ref)
		}
	}
	if ref := strings.TrimSpace(task.ArtifactRef); ref != "" {
		record.Artifacts = append(record.Artifacts, ref)
	}
	if record.SessionID == "" && capsule != nil {
		// Production note (2026-09-17): SubagentTaskRecord.ChildSessionID has no
		// writer in the batch coordinator; the per-task capsule carries the child
		// session id (SubagentResult.SessionID → TaskResult.SessionID).
		record.SessionID = strings.TrimSpace(capsule.SessionID)
	}
	if len(record.Errors) == 0 && strings.TrimSpace(task.ErrorClass) != "" {
		record.Errors = append(record.Errors, supervision.AgentResultError{
			Code:    strings.TrimSpace(task.ErrorCode),
			Message: strings.TrimSpace(task.ErrorClass),
		})
	}
	if record.Status == "" && record.Success {
		record.Status = string(agentresult.StatusSucceeded)
	}
	if record.Status == "" && (len(record.Errors) > 0 || task.Status.Terminal()) && !record.Success {
		record.Status = taskStatusText(task.Status)
	}
	return record
}

// taskChildSessionID resolves the child session id of one durable task: the
// explicit column when a host recorded it, otherwise the id inside the
// TaskResult capsule (see batchTaskRecord).
func taskChildSessionID(task subagentbatch.SubagentTaskRecord) string {
	if id := strings.TrimSpace(task.ChildSessionID); id != "" {
		return id
	}
	if capsule, _ := decodeStoredResult(task.ResultSummary); capsule != nil {
		return strings.TrimSpace(capsule.SessionID)
	}
	return ""
}

func descendantResultFromTask(task subagentbatch.SubagentTaskRecord) supervision.DescendantResult {
	record := batchTaskRecord(task)
	result := descendantResultFromRecord(record)
	if result.Status == "" {
		result.Status = taskStatusText(task.Status)
	}
	if result.ErrorClass == "" {
		result.ErrorClass = strings.TrimSpace(task.ErrorClass)
	}
	return result
}

func descendantResultFromRecord(record supervision.AgentResultRecord) supervision.DescendantResult {
	summary, truncated := supervision.BoundResultSummary(record.Summary, false)
	result := supervision.DescendantResult{
		Status:     strings.TrimSpace(record.Status),
		Summary:    summary,
		Truncated:  truncated,
		ErrorClass: "",
		FinishedAt: record.FinishedAt,
	}
	refs := append([]string(nil), record.Artifacts...)
	for _, change := range record.Changes {
		refs = append(refs, change.ArtifactRefs...)
	}
	result.ArtifactRefs = supervision.BoundArtifactRefs(refs)
	if len(record.Errors) > 0 {
		result.ErrorClass = firstNonEmptyResultValue(record.Errors[0].Code, record.Errors[0].Message)
	}
	return result
}

// completionRecord normalizes one terminal mailbox-v2 child report. The v2
// message is already the authoritative result carrier; no AgentControl
// completion envelope or metadata map participates in this projection.
func completionRecord(message agentmailbox.Message) (supervision.AgentResultRecord, bool) {
	if message.Kind != agentmailbox.KindTerminal {
		return supervision.AgentResultRecord{}, false
	}
	summary := strings.TrimSpace(message.Summary)
	body := strings.TrimSpace(message.ResultBody)
	if summary == "" {
		summary = body
	}
	record := supervision.AgentResultRecord{
		Source:    supervision.ResultSourceMailbox,
		SessionID: strings.TrimSpace(message.ChildID),
		TaskID:    strings.TrimSpace(message.TaskID),
		Status:    string(message.Status),
		Success:   message.Status == agentmailbox.StatusCompleted,
		Summary:   summary,
	}
	if ref := strings.TrimSpace(message.ResultRef); ref != "" {
		record.Artifacts = append(record.Artifacts, ref)
	}
	if message.Status != agentmailbox.StatusCompleted {
		code := strings.TrimSpace(message.ErrorClass)
		if code == "" {
			code = string(message.Status)
		}
		record.Errors = append(record.Errors, supervision.AgentResultError{
			Code:      code,
			Message:   summary,
			Retryable: message.Retryable,
		})
	}
	if message.Partial {
		partialSummary := body
		if partialSummary == "" {
			partialSummary = summary
		}
		record.PartialProduct = &supervision.AgentResultPartial{
			Summary: partialSummary,
			Source:  "mailbox",
		}
	}
	if !message.CreatedAt.IsZero() {
		createdAt := message.CreatedAt.UTC()
		record.FinishedAt = &createdAt
	}
	if record.SessionID == "" && record.TaskID == "" {
		return supervision.AgentResultRecord{}, false
	}
	return record, true
}

// decodeStoredResult reads the inline durable capsule, accepting both the
// TaskResult shape and a projected agentresult.Result JSON.
func decodeStoredResult(raw []byte) (*subagentbatch.TaskResult, *agentresult.Result) {
	if len(raw) == 0 {
		return nil, nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, nil
	}
	if _, ok := probe["status"]; ok {
		var contract agentresult.Result
		if err := json.Unmarshal(raw, &contract); err == nil && strings.TrimSpace(contract.Summary) != "" {
			return nil, &contract
		}
	}
	var capsule subagentbatch.TaskResult
	if err := json.Unmarshal(raw, &capsule); err == nil {
		return &capsule, nil
	}
	return nil, nil
}

func taskStatusText(status subagentbatch.TaskStatus) string {
	switch status {
	case subagentbatch.TaskSucceeded:
		return string(agentresult.StatusSucceeded)
	case subagentbatch.TaskFailed:
		return string(agentresult.StatusFailed)
	case subagentbatch.TaskFailedWithResult:
		// Backward-compatible rendering (plan §P0-2 风险缓解): renderers that
		// predate the enum see the familiar "failed" text, while the payload's
		// result-available guidance is what tells the model not to re-dispatch.
		return string(agentresult.StatusFailed)
	case subagentbatch.TaskCanceled:
		return string(agentresult.StatusCanceled)
	case subagentbatch.TaskTimedOut:
		return string(agentresult.StatusTimedOut)
	case subagentbatch.TaskSkipped:
		return "skipped"
	default:
		return ""
	}
}

func firstNonEmptyResultValue(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
