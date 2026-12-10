package runtimeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextreconcile"
	errors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimehost "github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	sessionRuntimeSubmitSyncWaitBudget = 100 * time.Millisecond
	sessionRuntimeSubmitPollInterval   = 10 * time.Millisecond
	// 尾部优先窗口（tail-first 回放）的默认/上限页大小：首屏只回放最近一页，
	// 旧内容由用户上滚按需逐页向前取。
	sessionRuntimeEventWindowDefault = 200
	sessionRuntimeEventWindowMax     = 1000
)

type sessionRuntimeSubmitOutcome struct {
	result *agent.Result
	err    error
}

// teamRunStartApprovalReplayContext carries a one-shot approval marker only
// when an explicit host approval matches the actor's currently pending
// team_run_start request. Model-driven subagent_approve calls do not pass
// through this helper and therefore cannot manufacture the marker.
func teamRunStartApprovalReplayContext(
	ctx context.Context,
	actor *chat.SessionActor,
	requestID string,
	allow bool,
) context.Context {
	if !allow || actor == nil {
		return ctx
	}
	pending := actor.PendingApproval()
	if pending == nil ||
		strings.TrimSpace(pending.ID) != strings.TrimSpace(requestID) ||
		toolregistry.Canonical(pending.ToolName) != toolbroker.ToolTeamRunStart {
		return ctx
	}
	return team.WithTeamRunStartApproval(ctx)
}

type sessionRuntimeCommandRequest struct {
	Type   string `json:"type"`
	Prompt string `json:"prompt,omitempty"`
	// TeamRef is a per-command published Team Blueprint selection. The handler
	// validates it against the trusted owner/workspace before binding it to the
	// actor run context; model/UI supplied identity fields are never trusted.
	TeamRef *team.TeamReference `json:"team_ref,omitempty"`
	// Images 是本次 prompt 携带的图片附件路径（来自 POST /api/runtime/uploads）。
	// 只有落在附件目录内的路径会被接受，见 resolveRuntimeUploadImages。
	Images []string `json:"images,omitempty"`
	// Occurrences 是调度投递的交付键（S2，§12.1）：带键时按交付账本去重——
	// 已送达直接回 200 duplicate，不重复入 actor；提交成功后落账。
	Occurrences          []string               `json:"occurrences,omitempty"`
	ContinuationMetadata map[string]interface{} `json:"continuation_metadata,omitempty"`
	StripMetadataKeys    []string               `json:"strip_metadata_keys,omitempty"`
	RunMeta              *team.RunMeta          `json:"run_meta,omitempty"`
	RequestID            string                 `json:"request_id,omitempty"`
	Allow                *bool                  `json:"allow,omitempty"`
	PatchedArgs          json.RawMessage        `json:"patched_args,omitempty"`
	// §4.8 审批选项：remember_scope 取 once|session|project（缺省 once，未知值
	// 400 而不是静默降级）；feedback 是用户的拒绝说明，随决策原因回给模型。
	// 故意不暴露 remember_pattern：模式恒由引擎按调用参数派生，避免宿主用
	// 自由文本把记忆范围放宽。
	RememberScope string `json:"remember_scope,omitempty"`
	Feedback      string `json:"feedback,omitempty"`
	// TurnID 可选：interrupt 命令据此做回合身份校验 —— 只有与当前在途回合
	// 一致才取消（建议 3 契约）。空值表示「取消当前在途回合」，不做身份约束。
	TurnID       string `json:"turn_id,omitempty"`
	QuestionID   string `json:"question_id,omitempty"`
	Answer       string `json:"answer,omitempty"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	Mode         string `json:"mode,omitempty"`
	// Profile 可选：`set_profile` 命令的目标 profile 引用（名称 / 路径 / auto）。
	Profile string `json:"profile,omitempty"`
}

func (h *Handler) SpawnSessionAgent(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	parentSessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if parentSessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}
	var req toolbroker.SpawnAgentArgs
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err.Error() != "EOF" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "failed to parse request body"))
		return
	}
	// The child runs asynchronously, so its lifetime must not be tied to this
	// HTTP request. Passing r.Context() here makes every delegated run die with
	// "context canceled" the moment the spawn response is written: the handler
	// returns, the request context is cancelled, and childExecutionContext's
	// AfterFunc propagates that to the child. Keep the request values (tracing,
	// identity) but detach cancellation; explicit child cancel/stop still works
	// through the actor and the child's own limits.
	spawnCtx := context.WithoutCancel(r.Context())
	result, err := controller.Spawn(spawnCtx, parentSessionID, req)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	statusCode := http.StatusCreated
	if result != nil && result.Queued {
		statusCode = http.StatusAccepted
	}
	h.writeJSON(w, statusCode, map[string]interface{}{
		"agent": result,
	})
}

func (h *Handler) GetSessionAgentStatus(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	agentID := strings.TrimSpace(mux.Vars(r)["agent_id"])
	if agentID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "agent id is required"))
		return
	}
	result, err := controller.snapshot(r.Context(), agentID)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"agent": result,
	})
}

func (h *Handler) SendSessionAgentInput(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	agentID := strings.TrimSpace(mux.Vars(r)["agent_id"])
	if agentID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "agent id is required"))
		return
	}
	var req toolbroker.SendAgentInputArgs
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "failed to parse request body"))
		return
	}
	req.ID = firstNonEmptyString(req.ID, agentID)
	result, err := controller.SendInput(r.Context(), req)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	h.writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"agent": result,
	})
}

func (h *Handler) WaitSessionAgents(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	parentSessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if parentSessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}
	var req toolbroker.WaitAgentArgs
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err.Error() != "EOF" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "failed to parse request body"))
		return
	}
	if sessionAgentWaitHasNoTarget(req) {
		req.SessionID = parentSessionID
		req.MailboxOnly = true
	}
	result, err := controller.Wait(r.Context(), req)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"result": result,
	})
}

func sessionAgentWaitHasNoTarget(req toolbroker.WaitAgentArgs) bool {
	return strings.TrimSpace(req.ID) == "" &&
		strings.TrimSpace(req.SessionID) == "" &&
		len(req.IDs) == 0 &&
		len(req.SessionIDs) == 0
}

func (h *Handler) ListSessionAgentEvents(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	parentSessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if parentSessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}
	agentID := strings.TrimSpace(mux.Vars(r)["agent_id"])
	after := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid after_seq value"))
			return
		}
		after = parsed
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	waitMs := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("wait_ms")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid wait_ms value"))
			return
		}
		waitMs = parsed
	}
	result, err := controller.ReadEvents(r.Context(), toolbroker.ReadAgentEventsArgs{
		ID:          agentID,
		SessionID:   parentSessionID,
		AfterSeq:    after,
		Limit:       limit,
		WaitMs:      waitMs,
		MailboxOnly: agentID == "",
	})
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"result": result,
	})
}

// ListSessionAgentControlMailbox lists durable AgentControl mailbox rows for a
// session without converting them through legacy runtime event shape.
func (h *Handler) ListSessionAgentControlMailbox(w http.ResponseWriter, r *http.Request) {
	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}
	store := h.getSessionEventStore()
	if store == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session event store not configured"))
		return
	}
	reader, ok := store.(chat.AgentControlMailboxReaderStore)
	if !ok || reader == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent control mailbox reader not configured"))
		return
	}
	after := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid after_seq value"))
			return
		}
		after = parsed
	}
	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	if limit <= 0 {
		limit = 20
	}
	waitMs := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("wait_ms")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid wait_ms value"))
			return
		}
		waitMs = parsed
	}

	// 共享数据库（session_history.sqlite）可能被并发 aicli CLI 进程持写锁，
	// mailbox 存储打开/读取会阻塞在 sqlite busy_timeout。waitMs==0（前端
	// fetchRuntimeJson，10s AbortSignal.timeout）时必须带截止时间快速失败，
	// 否则前端显示 "signal timed out"。waitMs>0（SSE 长轮询）保留原语义，
	// 由 AbortController 控制生命周期。
	ctx := r.Context()
	cancel := func() {}
	if waitMs > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(waitMs)*time.Millisecond)
	} else {
		ctx, cancel = sessionStoreQueryContext(r)
	}
	defer cancel()

	var mailboxWake <-chan team.MailMessage
	unwatch := func() {}
	if watcher, ok := store.(chat.AgentControlMailboxWatcherStore); ok && watcher != nil {
		mailboxWake, unwatch = watcher.WatchAgentControlMailbox(ctx, sessionID)
	}
	defer unwatch()

	for {
		messages, err := reader.ListAgentControlMailbox(ctx, sessionID, after, limit)
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		latestSeq := int64(0)
		if sequencer, ok := store.(chat.AgentControlMailboxSequenceStore); ok && sequencer != nil {
			seq, err := sequencer.LastAgentControlMailboxSeq(ctx, sessionID)
			if err != nil {
				h.writeError(w, http.StatusInternalServerError, err)
				return
			}
			latestSeq = seq
		} else if len(messages) > 0 {
			latestSeq = messages[len(messages)-1].Seq
		}
		if len(messages) > 0 || waitMs == 0 {
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"result": map[string]interface{}{
					"session_id":   sessionID,
					"messages":     messages,
					"count":        len(messages),
					"latest_seq":   latestSeq,
					"source":       "agent_control_mailbox",
					"after_seq":    after,
					"control_only": true,
				},
			})
			return
		}
		select {
		case <-ctx.Done():
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"result": map[string]interface{}{
					"session_id":   sessionID,
					"messages":     []team.MailMessage{},
					"count":        0,
					"latest_seq":   latestSeq,
					"source":       "agent_control_mailbox",
					"after_seq":    after,
					"control_only": true,
					"timed_out":    true,
				},
			})
			return
		case <-mailboxWake:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (h *Handler) CloseSessionAgent(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	agentID := strings.TrimSpace(mux.Vars(r)["agent_id"])
	if agentID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "agent id is required"))
		return
	}
	result, err := controller.Close(r.Context(), agentID)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	// 子会话已关闭：它的待投递 wake 与巡检计时器同样失去投递目标。Use the
	// resolved session ids, not the caller's alias (path/task/batch): releasing
	// by alias leaves the real child's obligations behind.
	cleanupCtx := context.Background()
	if result != nil {
		if resolved := strings.TrimSpace(result.SessionID); resolved != "" {
			h.releaseSessionSupervisionObligations(cleanupCtx, resolved)
		}
		for _, closedID := range result.ClosedSessionIDs {
			h.releaseSessionSupervisionObligations(cleanupCtx, closedID)
		}
	} else {
		h.releaseSessionSupervisionObligations(cleanupCtx, agentID)
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"agent": result,
	})
}

func (h *Handler) ResumeSessionAgent(w http.ResponseWriter, r *http.Request) {
	controller := h.getAgentSessionController()
	if controller == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "agent session controller not configured"))
		return
	}
	agentID := strings.TrimSpace(mux.Vars(r)["agent_id"])
	if agentID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "agent id is required"))
		return
	}
	result, err := controller.Resume(r.Context(), agentID)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"agent": result,
	})
}

// GetSessionRuntimeState returns the session actor runtime state.
//
// 契约（P2-1A 快照消费方按此实现）：
//   - 200 {state, active_turn, ...execution_route} —— 该会话有 durable runtime state；
//   - 200 {session_id, state: null, active_turn}   —— 会话存在但从未进入 durable session
//     actor（例如只经无状态 `/api/agent/chat` 的 web 会话）。空快照是正常终态：
//     不生成状态行、也不伪造未决审批 / 提问；
//   - 404 SESSION_NOT_FOUND             —— 会话不存在（已删除 / 未知 id），
//     与会话读取端点（/turns、/backtrack/audit、/history）同一约定；
//   - 503 STORE_UNAVAILABLE             —— 会话存储不可用（锁定 / 超时）。
//
// `active_turn`（P4-刷新续传）：本进程此刻在该会话上执行的在途回合
// （{session_id, turn_id, source, detached, started_at}），无则为 null。
// 页面刷新后据此重新挂载在途回合身份，让 runtime/stream 上落库的增量帧
// 继续渲染到同一条 streaming 消息。
//
// 查询参数 `view`（后台会话低频轮询省流量）：
//   - `view=light`（trim + 大小写不敏感）：`state` 先经
//     RuntimeState.CloneForInspection() 投影再序列化，丢弃 stable_tool_surface /
//     frozen_turn_tools / pending_tool 落库结果等大字段，保留 status、
//     pending_approval、pending_question、head_offset、active_job_ids、updated_at
//     等控制流字段；`active_turn` 与 execution_route 注入不受影响；
//   - 缺省 / `full` / 未知取值：返回完整 state，不报错（保持既有契约）。
func (h *Handler) GetSessionRuntimeState(w http.ResponseWriter, r *http.Request) {
	store := h.getSessionRuntimeStore()
	if store == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session runtime store not configured"))
		return
	}

	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}

	// runtime state store 可能后置在共享的 session_history.sqlite 上
	// （win7 配置下与 aicli 共享主库），读取带截止时间快速失败，
	// 避免前端 fetchRuntimeJson 10s 超时显示 "signal timed out"。
	queryCtx, queryCancel := sessionStoreQueryContext(r)
	defer queryCancel()
	// A status poll is also a recovery boundary: an expired lease must not keep
	// a crashed "running" state visible forever. LoadRuntimeStateForInspection
	// only mutates the row when an observed lease proves the run is stale.
	state, err := chat.LoadRuntimeStateForInspection(queryCtx, store, sessionID)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	if state == nil {
		// 「会话不存在」与「会话存在但从未进入 durable session actor」是两种
		// 不同终态，旧实现都用 404 表达：调用方无法区分，只能把 404 当作常规
		// 空态吞掉——于是每个只经无状态 /api/agent/chat 的 web 会话都会在浏览器
		// 控制台留下一条误导性的 404（shared.ts:247 的 performRuntimeJsonFetch）。
		//
		// 这里显式区分：会话存在（sessionManager 可解析，与 /sessions/{id}、
		// /sessions 列表同源）→ 200 + 显式空快照；只有真正不存在的会话才 404。
		if h.sessionManager == nil {
			// 没有会话存储可判定存在性时保持历史语义，不把未知当作空态。
			h.writeError(w, http.StatusNotFound, errors.New(errors.ErrValidationFailed, "session runtime state not found"))
			return
		}
		session, loadErr := h.sessionManager.GetSession(queryCtx, sessionID)
		if loadErr != nil {
			// 会话不存在 → 404 SESSION_NOT_FOUND；存储被占用 / 超时 → 503。
			writeSessionStoreError(w, loadErr)
			return
		}
		if session == nil {
			h.writeError(w, http.StatusNotFound, errors.New(errors.ErrValidationFailed, "session runtime state not found"))
			return
		}
		projectedState, parkedRecord, _ := h.projectAPIRuntimeState(queryCtx, sessionID, nil)
		payload := map[string]interface{}{
			"session_id":  sessionID,
			"state":       projectedState,
			"active_turn": h.activeTurnSnapshotPayload(sessionID),
			"authority":   h.sessionAuthoritySnapshot(queryCtx, sessionID),
		}
		if parkedRecord != nil {
			if parkedTurn := h.runtimeParkedTurnPayloadFromRecord(projectedState, parkedRecord); parkedTurn != nil {
				payload["parked_turn"] = parkedTurn
			}
		}
		h.writeJSON(w, http.StatusOK, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
		return
	}

	projectedState := state
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("view")), "light") {
		projectedState = state.CloneForInspection()
	}
	projectedState, parkedRecord, parkedErr := h.projectAPIRuntimeState(queryCtx, sessionID, projectedState)
	if parkedErr != nil {
		// A broken suspension ledger must not turn status polling into a 5xx;
		// the digest/preflight path already surfaces the unreadable control
		// plane, and the next poll retries.
		logger.Warnf("session runtime: parked-turn projection failed for %s: %v", sessionID, parkedErr)
	}
	// §4.13 pre_generate：读路径一看到 pending 审批就后台预生成解释
	// （非阻塞、按会话去重；off/on_demand 模式下是空操作）。
	h.MaybeWarmApprovalExplanation(state)
	payload := map[string]interface{}{
		"state":       projectedState,
		"active_turn": h.activeTurnSnapshotPayload(sessionID),
		"authority":   h.sessionAuthoritySnapshot(queryCtx, sessionID),
	}
	if parkedTurn := h.runtimeParkedTurnPayloadFromRecord(projectedState, parkedRecord); parkedTurn != nil {
		payload["parked_turn"] = parkedTurn
	}
	h.writeJSON(w, http.StatusOK, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
}

// runtimeParkedTurnPayload projects the durable TurnSuspension that owns the
// session's parked logical turn. Web clients use it to hydrate the parked
// banner after a reload; without it the banner depends solely on live
// turn.suspended events and disappears when the page did not witness the edge.
func (h *Handler) runtimeParkedTurnPayload(ctx context.Context, sessionID string, state *chat.RuntimeState) map[string]interface{} {
	if h == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	record, err := h.apiParentTurnRecord(ctx, sessionID, state)
	if err != nil || record == nil {
		return nil
	}
	return h.runtimeParkedTurnPayloadFromRecord(state, record)
}

func (h *Handler) runtimeParkedTurnPayloadFromRecord(state *chat.RuntimeState, record *subagentbatch.TurnSuspension) map[string]interface{} {
	if record == nil {
		return nil
	}
	payload := map[string]interface{}{
		"session_id":        strings.TrimSpace(record.SessionID),
		"turn_id":           strings.TrimSpace(record.TurnID),
		"episode_id":        strings.TrimSpace(record.EpisodeID),
		"status":            string(record.Status),
		"obligation_count":  len(record.ObligationIDs),
		"epoch":             record.Epoch,
		"attempt":           record.Attempt,
		"attempt_limit":     subagentbatch.MaxUnconsumedSettlementRetries,
		"attempt_exhausted": record.ResultsRetryExhausted(),
		"results_consumed":  record.ResultsConsumed,
	}
	if owner := strings.TrimSpace(record.LeaseOwner); owner != "" {
		payload["lease_owner"] = owner
	}
	if !record.LeaseUntil.IsZero() {
		payload["lease_until"] = record.LeaseUntil.UTC().Format(time.RFC3339Nano)
	}
	if !record.ResumedAt.IsZero() {
		payload["resumed_at"] = record.ResumedAt.UTC().Format(time.RFC3339Nano)
	}
	if !record.CompletedAt.IsZero() {
		payload["completed_at"] = record.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	if payload["session_id"] == "" && state != nil {
		payload["session_id"] = strings.TrimSpace(state.SessionID)
	}
	if !record.ParkedAt.IsZero() {
		payload["parked_at"] = record.ParkedAt.UTC().Format(time.RFC3339Nano)
	}
	if state != nil && !state.UpdatedAt.IsZero() {
		payload["updated_at"] = state.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return payload
}

// activeTurnSnapshotPayload 返回 /runtime 快照里的 `active_turn` 字段：
// 无在途回合时显式 null（消费方按 `active_turn == null` 判定终态）。
func (h *Handler) activeTurnSnapshotPayload(sessionID string) interface{} {
	entry, ok := h.getActiveTurnRegistry().get(sessionID)
	if !ok {
		return nil
	}
	return entry
}

// ListSessionRuntimeTools returns the current runtime-server tool surface for a session.
func (h *Handler) ListSessionRuntimeTools(w http.ResponseWriter, r *http.Request) {
	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}

	session := h.sessionByID(r.Context(), sessionID)
	tools := []runtimetypes.ToolDefinition{}
	if !h.sessionRuntimeToolsDisabled(r.Context(), sessionID) {
		tools = h.sessionRuntimeToolDefinitions(r.Context(), sessionID)
	}
	// §2.2-A：观测 payload 由共享构建点补齐 metadata{}/groups[]/filtered[]
	// （可加字段，tools/count/source/session_id 语义与顺序不变）。
	// frozen/live 两条路取回的目录已带 surface_source（live 路已按真实 broker 账本
	// 装配，冻结面是请求前缀快照），这里只补 registry 元数据与 groups[]/filtered[]。
	//
	// R1（已知限制，P0 明确接受）：此处传入的是空账本。第 3 条回退路
	// （sessionRuntimeToolDefinitions：无 runtime config 时退回 MCP+goal 旧口径）
	// 的定义若不带 surface_source，Ledger{}.Classify 会把它们默认判为 core。该路只在
	// 降级宿主触发，其面仍是宿主真实携带的 MCP+goal 面（名单与数量不失真），退化的
	// 只是非 MCP 条目的来源标签——且该默认行为已被 toolsurface.TestClassifyWithoutBrokerKeepsCore
	// 钉死。**不要**在此处手拼 CapabilityTools 名单来"修好"它：那会复活本战役要消灭的
	// 手抄表漂移；正解是 P1 把分类事实收敛到 internal/toolregistry 后按 registry 补标。
	observation := toolsurface.Enrich(tools, toolsurface.Ledger{}, sessionRuntimeFilteredTools(session))
	payload := map[string]interface{}{
		"session_id": sessionID,
		"tools":      observation.Tools,
		"count":      len(observation.Tools),
		"source":     "runtime_server",
		"groups":     observation.Groups,
		"filtered":   observation.Filtered,
	}
	// 会话级 MCP 覆盖随工具面回传：前端据此标注"本会话停用"与恢复入口。
	if disabled := sessionMCPDisabledNames(session); len(disabled) > 0 {
		payload["mcp_session"] = map[string]interface{}{"disabled": disabled}
	}
	h.writeJSON(w, http.StatusOK, payload)
}

// sessionRuntimeFilteredTools 把本会话已有的裁剪事实翻译成 filtered[]（§2.2-A）。
//
// P0 只落地有单一事实来源的 mcp_disabled：会话级 MCP 停用名单（sessionMCPDisabledNames
// 与 sessionScopedMCPManager 的过滤读的是同一份输入），名字口径与 Ledger.Classify 的
// MCP 来源一致（mcp:<server>）。profile_deny / group_disabled / host_read_only 分别在
// profile 投影、disabled_groups（P3）、宿主只读挂载落地时补进来——这里不新增判定点。
func sessionRuntimeFilteredTools(session *chat.Session) []toolsurface.FilteredTool {
	disabled := sessionMCPDisabledNames(session)
	if len(disabled) == 0 {
		return nil
	}
	filtered := make([]toolsurface.FilteredTool, 0, len(disabled))
	for _, server := range disabled {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		filtered = append(filtered, toolsurface.FilteredTool{
			Name:   "mcp:" + server,
			Reason: toolsurface.FilterMCPDisabled,
		})
	}
	return filtered
}

// sessionRuntimeToolDefinitions 返回会话的工具面观测。
//
// 口径统一（docs/architecture/unified-tool-surface-registry.md §9.3/§10）：
//  1. actor 冻结面（StableToolSurface）——actor 路径的真实请求前缀，最优先；
//  2. 真实请求面候选——按 buildSessionAgentForContext 装配同一个 agent
//     （与 inline web turn 同一实现点），取 CollectToolCatalogDefinitions
//     （冻结面前的完整候选目录：内置核心 + MCP + scheduler + broker）；
//  3. 兜底：装配不可行（无 runtime config）时退回 MCP+goal 旧口径。
//
// 此前只有 1/3 两条路，web 直连会话（state=null，从未进 actor）显示的
// 25 工具是 MCP+goal 回退面，与 LLM 实际携带的 ~51 工具不符（2026-10-14
// 阶段 0 裁决，诊断实测 final=51 broker_defs=31）。
func (h *Handler) sessionRuntimeToolDefinitions(ctx context.Context, sessionID string) []runtimetypes.ToolDefinition {
	if h == nil {
		return []runtimetypes.ToolDefinition{}
	}
	if store := h.getSessionRuntimeStore(); store != nil {
		if state, err := store.LoadState(ctx, strings.TrimSpace(sessionID)); err == nil && state != nil && state.StableToolSurfaceSet {
			return cloneSessionRuntimeToolDefinitions(state.StableToolSurface)
		}
	}
	if tools, ok := h.sessionLiveRequestSurface(ctx, sessionID); ok {
		return tools
	}
	surface := h.runtimeServerToolSurfaceForSession(ctx, sessionID, h.sessionBaseMCPManagerByID(ctx, sessionID), true)
	if surface == nil {
		return []runtimetypes.ToolDefinition{}
	}
	infos := surface.ListTools()
	tools := make([]runtimetypes.ToolDefinition, 0, len(infos))
	seen := make(map[string]bool, len(infos))
	for _, info := range infos {
		name := strings.TrimSpace(info.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		tools = append(tools, runtimetypes.ToolDefinition{
			Name:        name,
			Description: info.Description,
			Parameters:  cloneAnyMap(info.InputSchema),
			Metadata:    cloneAnyMap(info.Metadata),
		})
	}
	sort.SliceStable(tools, func(i, j int) bool {
		return strings.TrimSpace(tools[i].Name) < strings.TrimSpace(tools[j].Name)
	})
	return tools
}

// sessionLiveRequestSurface 用与 inline web turn 相同的装配路径取真实请求面候选
// （agent.CollectToolCatalogDefinitions：冻结面前的完整目录，含内置/MCP/scheduler/
// broker 四源），经 internal/toolsurface.Build 装配成带来源账本的 Surface——
// "端点显示"与"请求携带"同源，且分类逻辑双宿主共用（单一实现点，§4.1/§4.2）。
//
// 装配需要会话行（workspace 绑定）与 runtime config；任一不可得返回 ok=false，
// 调用方回退旧口径。这里刻意不走 profile 解析（profile 只影响 provider/model/
// 提示词与裁剪策略，基线目录不含 profile 裁剪——与冻结面 eligibility 口径一致）。
func (h *Handler) sessionLiveRequestSurface(ctx context.Context, sessionID string) ([]runtimetypes.ToolDefinition, bool) {
	if h == nil || h.runtimeConfig == nil {
		return nil, false
	}
	session := h.sessionByID(ctx, sessionID)
	if session == nil {
		return nil, false
	}
	workspacePath := strings.TrimSpace(sessionWorkspaceDir(session))
	sessionCtx := runtimehost.SessionContext{WorkspacePath: workspacePath}
	apiAgent, _ := h.buildSessionAgentForContext(strings.TrimSpace(sessionID), sessionCtx, nil, h.runtimeConfig)
	if apiAgent == nil {
		return nil, false
	}
	catalog := apiAgent.CollectToolCatalogDefinitions(ctx)
	return toolsurface.Build(catalog, toolsurface.Ledger{Broker: apiAgent.GetToolBroker()})
}

func cloneSessionRuntimeToolDefinitions(input []runtimetypes.ToolDefinition) []runtimetypes.ToolDefinition {
	if len(input) == 0 {
		return []runtimetypes.ToolDefinition{}
	}
	output := make([]runtimetypes.ToolDefinition, 0, len(input))
	for _, tool := range input {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		output = append(output, runtimetypes.ToolDefinition{
			Name:        name,
			Description: tool.Description,
			Parameters:  cloneAnyMap(tool.Parameters),
			Metadata:    cloneAnyMap(tool.Metadata),
		})
	}
	sort.SliceStable(output, func(i, j int) bool {
		return strings.TrimSpace(output[i].Name) < strings.TrimSpace(output[j].Name)
	})
	return output
}

func (h *Handler) sessionRuntimeToolsDisabled(ctx context.Context, sessionID string) bool {
	if h == nil || h.sessionManager == nil {
		return false
	}
	// 共享 session_history.sqlite 可能被并发 aicli 进程锁住；查询超时时
	// 保守返回 false（工具不被禁用），避免拖垮主响应。
	queryCtx, cancel := context.WithTimeout(ctx, sessionStoreQueryTimeout)
	defer cancel()
	session, err := h.sessionManager.Get(queryCtx, strings.TrimSpace(sessionID))
	if err != nil || session == nil {
		return false
	}
	disabled, ok := sessionmeta.Bool(session.Metadata.Context, sessionmeta.DisableTools)
	return ok && disabled
}

// ListSessionRuntimeEvents returns session runtime events.
func (h *Handler) ListSessionRuntimeEvents(w http.ResponseWriter, r *http.Request) {
	store := h.getSessionEventStore()
	if store == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session event store not configured"))
		return
	}

	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}

	after := int64(0)
	rawAfter := strings.TrimSpace(r.URL.Query().Get("after"))
	if rawAfter == "" {
		rawAfter = strings.TrimSpace(r.URL.Query().Get("after_seq"))
	}
	if rawAfter != "" {
		parsed, err := strconv.ParseInt(rawAfter, 10, 64)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid after value"))
			return
		}
		after = parsed
	}

	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	// 尾部优先窗口（tail-first 回放）：`tail=1` 取最新一页；`before_seq=N` 取
	// seq < N 的上一页（排他上界，与 /history 的游标语义一致）。默认（都不传）
	// 仍是原有的 after 升序续拉，既有调用方行为不变。
	tailWindow := false
	beforeSeq := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("before_seq")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid before_seq value"))
			return
		}
		beforeSeq = parsed
		tailWindow = true
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		switch strings.ToLower(raw) {
		case "1", "true", "yes":
			tailWindow = true
		case "0", "false", "no":
		default:
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid tail value"))
			return
		}
	}
	waitMs := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("wait_ms")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid wait_ms value"))
			return
		}
		waitMs = parsed
	}

	// 同 ListSessionAgentControlMailbox：waitMs==0 时带截止时间快速失败，
	// 避免 event store 打开/读取在共享数据库锁竞争时阻塞超过前端
	// AbortSignal.timeout(10s)，表现为 "signal timed out"。
	ctx := r.Context()
	cancel := func() {}
	if waitMs > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(waitMs)*time.Millisecond)
	} else {
		ctx, cancel = sessionStoreQueryContext(r)
	}
	defer cancel()

	var eventWake <-chan runtimeevents.Event
	unwatch := func() {}
	if watcher, ok := store.(chat.EventWatcherStore); ok && watcher != nil {
		eventWake, unwatch = watcher.WatchEvents(ctx, sessionID)
	}
	defer unwatch()

	// 窗口模式是一次性历史读取（无 live 等待语义）：首屏只取最近一页，用户上滚
	// 时用 next_before_seq 逐页向前。大会话（实测 2288 条 / 2.25MB）因此不必在
	// 打开时把整份事件日志重放一遍。
	if tailWindow {
		windowStore, ok := store.(chat.EventWindowStore)
		if !ok {
			h.writeError(w, http.StatusNotImplemented, errors.New(errors.ErrConfigInvalid, "session event store does not support windowed reads"))
			return
		}
		windowLimit := limit
		if windowLimit <= 0 {
			windowLimit = sessionRuntimeEventWindowDefault
		}
		if windowLimit > sessionRuntimeEventWindowMax {
			windowLimit = sessionRuntimeEventWindowMax
		}
		upper := beforeSeq
		if upper <= 0 {
			upper = math.MaxInt64
		}
		// 多取一条判断「还有更早一页」（与 /history 的 has_more 同语义）：多出的
		// 那条丢弃，省掉为一次布尔判断再发一次请求。
		events, err := windowStore.ListEventsBefore(ctx, sessionID, upper, windowLimit+1)
		if err != nil {
			writeSessionStoreError(w, err)
			return
		}
		hasMore := len(events) > windowLimit
		if hasMore {
			events = events[len(events)-windowLimit:]
		}
		latestSeq := int64(0)
		if sequenceStore, ok := store.(chat.EventSequenceStore); ok {
			seq, err := sequenceStore.LastEventSeq(ctx, sessionID)
			if err != nil {
				writeSessionStoreError(w, err)
				return
			}
			latestSeq = seq
		}
		firstSeq := int64(0)
		lastSeq := int64(0)
		if len(events) > 0 {
			firstSeq = agentEventSeq(events[0])
			lastSeq = agentEventSeq(events[len(events)-1])
		}
		for _, event := range events {
			if seq := agentEventSeq(event); seq > latestSeq {
				latestSeq = seq
			}
		}
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"events":          buildSessionRuntimeEventViews(events),
			"count":           len(events),
			"latest_seq":      latestSeq,
			"after_seq":       after,
			"first_seq":       firstSeq,
			"last_seq":        lastSeq,
			"has_more":        hasMore,
			"next_before_seq": firstSeq,
		})
		return
	}

	for {
		events, err := store.ListEvents(ctx, sessionID, after, limit)
		if err != nil {
			// 截止时间到期（共享数据库锁竞争）映射为 503，与其余
			// session store handler 语义一致，前端可明确提示重试。
			writeSessionStoreError(w, err)
			return
		}
		latestSeq := int64(0)
		if sequenceStore, ok := store.(chat.EventSequenceStore); ok {
			seq, err := sequenceStore.LastEventSeq(ctx, sessionID)
			if err != nil {
				writeSessionStoreError(w, err)
				return
			}
			latestSeq = seq
		}
		for _, event := range events {
			if seq := agentEventSeq(event); seq > latestSeq {
				latestSeq = seq
			}
		}

		if len(events) > 0 || waitMs == 0 {
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"events":     buildSessionRuntimeEventViews(events),
				"count":      len(events),
				"latest_seq": latestSeq,
				"after_seq":  after,
			})
			return
		}

		select {
		case <-ctx.Done():
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"events":     []map[string]interface{}{},
				"count":      0,
				"latest_seq": latestSeq,
				"after_seq":  after,
				"timed_out":  true,
			})
			return
		case <-eventWake:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ListSessionToolReceipts returns persisted tool receipts for a session.
func (h *Handler) ListSessionToolReceipts(w http.ResponseWriter, r *http.Request) {
	store := h.getSessionToolReceiptStore()
	if store == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session tool receipt store not configured"))
		return
	}

	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}

	limit, err := parseOptionalLimit(r.URL.Query().Get("limit"))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, err)
		return
	}
	toolCallID := strings.TrimSpace(r.URL.Query().Get("tool_call_id"))
	if toolCallID != "" {
		// tool receipt store 可能后置在共享库上；读取带截止时间快速失败，
		// 避免前端 fetchRuntimeJson 10s 超时显示 "signal timed out"。
		queryCtx, queryCancel := sessionStoreQueryContext(r)
		defer queryCancel()
		receipt, err := store.GetToolReceipt(queryCtx, sessionID, toolCallID)
		if err != nil {
			writeSessionStoreError(w, err)
			return
		}
		receipts := make([]chat.ToolExecutionReceipt, 0, 1)
		if receipt != nil {
			receipts = append(receipts, *receipt)
		}
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"receipts": receipts,
			"count":    len(receipts),
		})
		return
	}

	receipts, err := store.ListToolReceipts(r.Context(), sessionID, limit)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"receipts": receipts,
		"count":    len(receipts),
	})
}

// SubmitSessionRuntimeCommand submits a session actor command.
func (h *Handler) SubmitSessionRuntimeCommand(w http.ResponseWriter, r *http.Request) {
	sessionID := chat.NormalizeSessionID(mux.Vars(r)["id"])
	if sessionID == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "session id is required"))
		return
	}

	var req sessionRuntimeCommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "failed to parse request body"))
		return
	}
	validatedTeamRef, teamRefErr := h.validateTeamReferenceForAgentChat(r, req.TeamRef)
	if teamRefErr != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed,
			"team_ref must identify a published Team Blueprint in the authenticated workspace"))
		return
	}

	commandType := strings.ToLower(strings.TrimSpace(req.Type))
	if commandType == "" {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "command type is required"))
		return
	}

	// 建议 3（后端 cancel 契约）：interrupt 先作用在「本进程在途回合」上。
	//
	// 为什么必须在 hub/actor 之前：
	//   - web 直连回合（POST /api/agent/chat，resume_on_disconnect 的 detached
	//     续传）根本不在 actor 里 —— 它只登记在 activeTurnRegistry，先查注册表才
	//     能取消到真回合；
	//   - GetOrCreate 会按需新建 durable actor（一次 stop 不该凭空建出 idle actor），
	//     且它可能因会话租约被别的宿主持有而报冲突 —— 那种情况下本进程的在途回合
	//     其实是可停的，不该因为拿不到 actor 就 503/409 拒掉停止请求。
	if commandType == "interrupt" {
		result, channel, failure, err := h.interruptSessionTurnResult(r.Context(), sessionID, strings.TrimSpace(req.TurnID))
		switch failure {
		case sessionTurnInterruptMismatch:
			// 迟到的 stop 打到新回合上是最危险的误伤：拒绝，并回带当前在途回合，
			// 让调用方自行决定是否重发（不要静默取消一个它没打算取消的回合）。
			h.writeError(w, http.StatusConflict, errors.New(errors.ErrValidationFailed,
				fmt.Sprintf("turn_id does not match the current turn (%s)", result.Turn.TurnID)))
			return
		case sessionTurnInterruptHubUnavailable:
			h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session hub not configured"))
			return
		case sessionTurnInterruptOther:
			if h.writeSessionLeaseConflict(w, err) {
				return
			}
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		h.writeJSON(w, http.StatusOK, sessionTurnInterruptPayload(result, channel))
		return
	}

	// Batch 12：`set_profile` 不经过 actor —— 它写会话身份并驱逐空闲 actor，由
	// 下一次 GetOrCreate 按新 profile 重建（V15/V19 结论）。因此先于 hub 解析
	// 处理：既不为一次切换凭空建出 actor，也不受「会话租约被别的宿主持有」影响。
	if commandType == "set_profile" || commandType == "profile" {
		report, switchErr := h.applySessionProfileSwitch(r.Context(), sessionID, req.Profile)
		switch {
		case switchErr == nil:
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok":            true,
				"switch_report": report,
			})
		case isSessionProfileSwitchValidationError(switchErr):
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, switchErr.Error()))
		case h.writeSessionLeaseConflict(w, switchErr):
		default:
			h.writeError(w, http.StatusInternalServerError, switchErr)
		}
		return
	}

	// 延迟重建兑现（Batch 12）：上一次切换撞上在途 turn 时留下的标记，在 actor
	// 空闲的命令入口驱逐旧 actor，使紧随其后的 GetOrCreate 取新 profile。
	h.reconcilePendingActorRebuild(sessionID)

	// S2（§12.1）：带 occurrence 键的调度投递先查交付账本——已送达直接回
	// duplicate 成功（不重复入 actor）。刻意放在 hub 获取之前：重放恒幂等，
	// 不受"hub 暂时不可用"影响。
	if (commandType == "submit_prompt" || commandType == "submit") && len(req.Occurrences) > 0 {
		if ledger := h.scheduleOccurrenceLedger(); ledger != nil {
			if delivered, ledgerErr := ledger.AllOccurrencesDelivered(req.Occurrences); ledgerErr == nil && delivered {
				h.writeJSON(w, http.StatusOK, map[string]interface{}{
					"duplicate":   true,
					"occurrences": req.Occurrences,
				})
				return
			}
		}
	}

	hub := h.getSessionHub()
	if hub == nil {
		h.writeError(w, http.StatusServiceUnavailable, errors.New(errors.ErrConfigInvalid, "session hub not configured"))
		return
	}

	// gap 3 goal 驱动器：命令通道入口是 CLI 远程模式在场的直接证据
	//（submit_prompt/continue 每轮必经）。观测到 CLI 在场即刷新让位窗口并清
	// strike——goal 推进、记账与容忍计数全部让给 CLI 决策循环，避免双驱动。
	// 无论开关状态都上报（开关关闭时只是无害簿记）。
	if commandType == "submit_prompt" || commandType == "submit" || commandType == "continue" || commandType == "continue_session" {
		// A CLI-driven continuation proves its local goal gate is armed; a
		// user "continue" message is the other shared re-arm signal. Pass both
		// so a server-side disarm from an earlier server-owned interrupt is
		// cleared when control moves back to the CLI (R6c).
		h.goalDriverNoteCLI(sessionID, req.Prompt, commandType == "continue" || commandType == "continue_session")
	}

	actor, err := hub.GetOrCreate(sessionID)
	if err != nil {
		if h.writeSessionLeaseConflict(w, err) {
			return
		}
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}

	switch commandType {
	case "submit_prompt", "submit":
		prompt := strings.TrimSpace(req.Prompt)
		if prompt == "" {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "prompt is required"))
			return
		}
		// S2（§12.1）：账本读取器用于提交成功后的落账（去重判定在上面统一做）。
		ledger := h.scheduleOccurrenceLedger()
		prompt, err = h.injectSupervisionPreflight(r.Context(), sessionID, prompt, req.RunMeta)
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		images, imageNotes := resolveRuntimeUploadImages(req.Images)
		if len(req.Images) > 0 && len(images) == 0 {
			// 带了图片却一张都不可用：明确报错，绝不静默降级成纯文本发送。
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed,
				"images rejected: "+strings.Join(imageNotes, "; ")))
			return
		}
		submitCtx := r.Context()
		if identity, ok := h.trustedTeamIdentityForAgentChat(r); ok {
			submitCtx = team.WithProductIdentity(submitCtx, identity)
		}
		if validatedTeamRef != nil {
			submitCtx = team.WithTeamReference(submitCtx, *validatedTeamRef)
		}
		var turnSystemMessages []runtimetypes.Message
		if validatedTeamRef != nil {
			turnSystemMessages = append(
				turnSystemMessages,
				*runtimetypes.NewSystemMessage(
					selectedTeamPromptMessageForReference(*validatedTeamRef),
				),
			)
		}
		result, state, err, completed := submitSessionPrompt(actor, submitCtx, prompt, req.RunMeta,
			chat.SubmitPromptOption{
				ImagePaths:         images,
				ImageArtifactDir:   RuntimeUploadRootDir(),
				TurnSystemMessages: turnSystemMessages,
			})
		if err != nil {
			if h.writeSessionLeaseConflict(w, err) {
				return
			}
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		// S2（§12.1）：提交被 actor 接受即视为送达，落账（先提交后落账；落账
		// 失败只告警——把"已受理未落账"留给下一次重试，绝不丢消息）。
		if ledger != nil && len(req.Occurrences) > 0 {
			if markErr := ledger.MarkOccurrencesDelivered(req.Occurrences, time.Now()); markErr != nil {
				logger.Warn("schedule: mark occurrences delivered failed", logger.Err(markErr))
			}
		}
		if !completed {
			payload := map[string]interface{}{
				"ok":      true,
				"pending": true,
				"state":   state,
			}
			attachRuntimeImageNotes(payload, images, imageNotes)
			h.writeJSON(w, http.StatusAccepted, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
			return
		}
		payload := map[string]interface{}{
			"result": result,
		}
		attachRuntimeImageNotes(payload, images, imageNotes)
		h.writeJSON(w, http.StatusOK, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
		return

	case "continue", "continue_session":
		continuationPrompt, err := h.injectSupervisionPreflight(r.Context(), sessionID, req.Prompt, req.RunMeta)
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		result, state, err, completed := submitSessionContinue(actor, r.Context(), req.RunMeta, chat.ContinueOption{
			ContinuationPrompt:   continuationPrompt,
			ContinuationMetadata: cloneAnyMap(req.ContinuationMetadata),
			StripMetadataKeys:    append([]string(nil), req.StripMetadataKeys...),
		})
		if err != nil {
			if h.writeSessionLeaseConflict(w, err) {
				return
			}
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !completed {
			payload := map[string]interface{}{
				"ok":      true,
				"pending": true,
				"state":   state,
			}
			h.writeJSON(w, http.StatusAccepted, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
			return
		}
		payload := map[string]interface{}{
			"result": result,
		}
		h.writeJSON(w, http.StatusOK, h.attachSessionExecutionRoute(r.Context(), sessionID, payload))
		return

	case "approve_tool", "approve":
		requestID := strings.TrimSpace(req.RequestID)
		if requestID == "" {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "request_id is required"))
			return
		}
		if req.Allow == nil {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "allow is required"))
			return
		}
		decision := chat.ApproveToolDecision{
			Allow:         *req.Allow,
			PatchedArgs:   req.PatchedArgs,
			RememberScope: req.RememberScope,
			Feedback:      req.Feedback,
		}
		if err := validateApproveToolDecision(decision); err != nil {
			h.writeError(w, http.StatusBadRequest, err)
			return
		}
		approvalCtx := r.Context()
		// A recovered approved-tool replay runs on this request, not the
		// original chat request. Re-derive the authenticated product identity
		// from the approval request; never recover it from persisted chat state.
		if identity, ok := h.trustedTeamIdentityForAgentChat(r); ok {
			approvalCtx = team.WithProductIdentity(approvalCtx, identity)
		}
		approvalCtx = teamRunStartApprovalReplayContext(approvalCtx, actor, requestID, *req.Allow)
		if err := actor.ApproveToolWithDecision(approvalCtx, requestID, decision); err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		// The decision may be recorded without being applied when the original
		// run already reached a terminal cancellation class. Report the same
		// resolution/resumed facts as connector / toolbroker callers; a bare
		// {"ok":true} would claim an approval that never reached the tool.
		resolution, resumed := actor.ApprovalOutcome(requestID)
		resolved := strings.TrimSpace(resolution) != ""
		allowed := *req.Allow && resolved
		if toolbroker.ApprovalResolutionNotApplied(resolution) {
			allowed = false
		}
		h.writeJSON(w, http.StatusOK, h.attachSessionExecutionRoute(r.Context(), sessionID, map[string]interface{}{
			"ok":         true,
			"session_id": sessionID,
			"request_id": requestID,
			"allowed":    allowed,
			"resolved":   resolved,
			"resumed":    resumed,
			"resolution": resolution,
		}))
		return

	case "answer_question", "answer":
		questionID := strings.TrimSpace(req.QuestionID)
		if questionID == "" {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "question_id is required"))
			return
		}
		// §21 交互通道：inline web 的挂起问题优先（waiter 注册表命中即唤醒
		// ask_user_question 的等待者）；未命中回退 durable actor 路径。
		if h.AnswerInlineQuestion(questionID, req.Answer) {
			h.writeJSON(w, http.StatusOK, map[string]interface{}{
				"session_id":  sessionID,
				"question_id": questionID,
				"answered":    true,
				"channel":     "inline_web",
			})
			return
		}
		if err := actor.AnswerQuestion(r.Context(), questionID, req.Answer); err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}

	case "interrupt":
		// durable actor 路径：注册表没有可取消的 web 回合时的回退（aicli chat
		// actor / 已建 actor 的会话）。cancelled 按取消前的运行态如实上报，
		// 不把「本来就空闲」谎报成「已停止」。
		result, interruptErr := applySessionActorInterrupt(r.Context(), actor, req.TurnID)
		if interruptErr != nil {
			h.writeError(w, http.StatusInternalServerError, interruptErr)
			return
		}
		if result.Reason == activeTurnCancelReasonTurnMismatch {
			h.writeError(w, http.StatusConflict, errors.New(errors.ErrValidationFailed,
				fmt.Sprintf("turn_id does not match the current turn (%s)", result.Turn.TurnID)))
			return
		}
		h.writeJSON(w, http.StatusOK, sessionTurnInterruptPayload(result, sessionTurnInterruptChannelSessionActor))
		return

	case "rewind_to", "rewind":
		checkpointID := strings.TrimSpace(req.CheckpointID)
		if checkpointID == "" {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "checkpoint_id is required"))
			return
		}
		// Rewind rewrites session history; the run-scoped lease is taken
		// explicitly while the actor is idle (see buildSessionActor).
		leaseHandle, leaseErr := h.acquireSessionLease(r.Context(), sessionID, sessionActorLeaseOwnerKind, "command-rewind")
		if leaseErr != nil {
			if h.writeSessionLeaseConflict(w, leaseErr) {
				return
			}
			h.writeError(w, http.StatusInternalServerError, leaseErr)
			return
		}
		if leaseHandle != nil {
			defer func() {
				_ = leaseHandle.Release(context.Background())
			}()
		}
		result, err := actor.Rewind(r.Context(), checkpointID, strings.TrimSpace(req.Mode))
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":     true,
			"result": result,
		})
		return

	case "compact":
		// 手动 compact 完全委托 actor.Compact（内部走 handleCompactSession）：
		// 这里只做 mode 归一化与结果映射，skipped（result==nil 且无 err）也算成功。
		mode, ok := normalizeSessionCompactMode(req.Mode)
		if !ok {
			h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "unsupported compact mode"))
			return
		}
		result, status, err := actor.Compact(r.Context(), mode)
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, err)
			return
		}
		payload := compactCommandPayload(result, status)
		payload["ok"] = true
		h.writeJSON(w, http.StatusOK, payload)
		return

	default:
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "unsupported command type"))
		return
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true,
	})
}

// normalizeSessionCompactMode 归一化手动 compact 的 mode 入参。
//
// 只放行 compactruntime 的显式模式与空串（空串交运行时按模型能力解析）；
// 其余值直接拒绝而不是静默降级成 auto —— 静默降级会让调用方误以为
// 强制指定的模式生效了。
func normalizeSessionCompactMode(raw string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", compactruntime.ModeAuto, compactruntime.ModeLocal, compactruntime.ModeRemote:
		return mode, true
	default:
		return "", false
	}
}

// compactCommandPayload 把 compact 的 Result/Status 映射成稳定的 snake_case
// JSON 契约：字符串/数值缺失也保留 key（""/0，前端统一兜底），result 为 nil
// （skipped）时显式回 null，避免前端把「未压缩」误判成字段缺失。
func compactCommandPayload(result *compactruntime.Result, status compactruntime.Status) map[string]interface{} {
	payload := map[string]interface{}{
		"status": map[string]interface{}{
			"mode":                status.Mode,
			"phase":               status.Phase,
			"reason":              status.Reason,
			"provider":            status.ResolvedProvider,
			"model":               status.ResolvedModel,
			"trigger_token_limit": status.TriggerTokenLimit,
			"max_context_tokens":  status.MaxContextTokens,
			"token_before":        status.TokenBefore,
		},
		"result": nil,
	}
	if result == nil {
		return payload
	}

	// checkpoint_ids 对 nil 归一成空数组：前端可直接遍历，不必再做 null 兜底。
	checkpointIDs := result.CheckpointIDs
	if checkpointIDs == nil {
		checkpointIDs = []string{}
	}
	// Usage 为 nil 时显式给 interface{} 零值，保证序列化成 null 而不是类型化空指针。
	var usage interface{}
	if result.Usage != nil {
		usage = result.Usage
	}
	payload["result"] = map[string]interface{}{
		"mode":                result.Mode,
		"phase":               result.Phase,
		"reason":              "",
		"provider":            result.ResolvedProvider,
		"model":               result.ResolvedModel,
		"trigger_token_limit": result.TriggerTokenLimit,
		"max_context_tokens":  result.MaxContextTokens,
		"token_before":        result.TokenBefore,
		"token_after":         result.TokenAfter,
		"compacted_messages":  result.CompactedMessages,
		"checkpoint_ids":      checkpointIDs,
		"usage_source":        result.UsageSource,
		"usage":               usage,
		// 2026-10-14：CLI（aicli chat --runtime-server）在 server 模式执行
		// /compact 时用这两个字段还原展示信息（替换历史条数 / 漂移与修正），
		// 附加字段向后兼容，Web 端不消费。
		"replacement_history_len": len(result.ReplacementHistory),
		"reconciliation":          compactReconciliationView(result.Reconciliation),
	}
	return payload
}

// compactReconciliationView 投影 reconcile.Report 的展示字段：CLI/Web 只需要
// 漂移计数与是否修正；完整 Corrections 列表体积大且无消费方。nil 显式回 null。
func compactReconciliationView(report *contextreconcile.Report) interface{} {
	if report == nil {
		return nil
	}
	return map[string]interface{}{
		"drift_count":     report.DriftCount,
		"correction_made": report.CorrectionMade,
	}
}

// sessionTurnInterruptChannel* 标明 interrupt 命令实际作用在哪条执行通道上，
// 便于前端/日志区分「真的停住了进程内在途回合」与「回退到 durable actor」。
const (
	sessionTurnInterruptChannelActiveTurn   = "active_turn"
	sessionTurnInterruptChannelSessionActor = "session_actor"
)

// ErrSessionTurnMismatch 表示请求携带的 turn_id 与当前在途回合不一致（迟到 stop）。
// HTTP 命令入口映射为 409；连接器宿主（IM /stop）不携带 turn_id，正常不会遇到。
// 失败分类用 sessionTurnInterruptFailure 枚举承载（内部 errors 包按 ErrorCode
// 判等，不适合做哨兵值）。
type sessionTurnInterruptFailure int

const (
	sessionTurnInterruptOK sessionTurnInterruptFailure = iota
	sessionTurnInterruptMismatch
	sessionTurnInterruptHubUnavailable
	sessionTurnInterruptOther
)

// SessionTurnInterruptOutcome 是 InterruptSessionTurn 的机读投影（连接器宿主用）。
type SessionTurnInterruptOutcome struct {
	// Cancelled 表示本次确实触发了取消。
	Cancelled bool
	// Reason: cancelled | already_cancelled | no_active_turn | not_cancelable | turn_mismatch。
	Reason string
	// Channel: active_turn（进程内注册表）| session_actor（durable actor 回退）。
	Channel string
	// AbandonedTurnID is set when a parked logical turn was abandoned.
	AbandonedTurnID string
	// AbandonedBatchIDs identifies accepted durable cancellation requests,
	// not worker exit or durable terminal. Other IDs report the host cascade.
	AbandonedBatchIDs        []string
	AbandonedAgentSessionIDs []string
	AbandonedTeamIDs         []string
	// AbandonError is visible degradation; it does not turn interrupt into an error.
	AbandonError string
}

// applySessionActorInterrupt is the single mapping from the durable actor's
// interrupt outcome to the HTTP/connector result. A parked turn has no active
// run, so "cancelled=false" is not enough to decide that nothing happened: the
// actor reports the abandon identity and any cascade degradation explicitly.
func applySessionActorInterrupt(ctx context.Context, actor *chat.SessionActor, turnID string) (activeTurnCancelResult, error) {
	outcome, err := actor.InterruptTurnWithOutcome(ctx, turnID)
	if err != nil {
		return activeTurnCancelResult{}, err
	}
	if outcome.TurnMismatch {
		return activeTurnCancelResult{
			Turn:   activeTurnSnapshot{TurnID: outcome.ObservedTurnID},
			Reason: activeTurnCancelReasonTurnMismatch,
		}, nil
	}
	result := activeTurnCancelResult{
		Cancelled:                outcome.ActiveRunCancelled,
		AbandonedTurnID:          strings.TrimSpace(outcome.AbandonedTurnID),
		AbandonedBatchIDs:        append([]string(nil), outcome.AbandonedBatchIDs...),
		AbandonedAgentSessionIDs: append([]string(nil), outcome.AbandonedAgentSessionIDs...),
		AbandonedTeamIDs:         append([]string(nil), outcome.AbandonedTeamIDs...),
		AbandonError:             strings.TrimSpace(outcome.AbandonError),
	}
	switch {
	case result.Cancelled:
		result.Reason = activeTurnCancelReasonCancelled
	case result.AbandonError != "":
		result.Reason = activeTurnCancelReasonParkedTurnAbandonFailed
	case result.AbandonedTurnID != "":
		result.Reason = activeTurnCancelReasonParkedTurnAbandoned
	default:
		result.Reason = activeTurnCancelReasonNoActiveTurn
	}
	return result, nil
}

// interruptSessionTurnResult 是 interrupt 命令的共享实现（HTTP 命令入口与连接器
// 宿主 /stop 共用），返回内部结果与通道供 HTTP 契约复用，保证两个平面语义一致：
//   - 先作用在「本进程在途回合」（activeTurnRegistry）：web 直连/detached 回合
//     只登记在注册表，先查它才能取消到真回合；
//   - 未命中时回落到 durable actor（不把「本来就空闲」谎报成「已停止」）；
//   - turn_id 非空且不匹配 → mismatch + 当前回合快照，调用方必须拒绝。
func (h *Handler) interruptSessionTurnResult(ctx context.Context, sessionID, turnID string) (activeTurnCancelResult, string, sessionTurnInterruptFailure, error) {
	sessionID = chat.NormalizeSessionID(sessionID)
	if sessionID == "" {
		return activeTurnCancelResult{}, "", sessionTurnInterruptOther,
			errors.New(errors.ErrValidationFailed, "session id is required")
	}
	result := h.getActiveTurnRegistry().cancel(sessionID, strings.TrimSpace(turnID), activeTurnCancelSourceUserInterrupt)
	switch result.Reason {
	case activeTurnCancelReasonTurnMismatch:
		return result, "", sessionTurnInterruptMismatch, nil
	case activeTurnCancelReasonCancelled, activeTurnCancelReasonAlreadyCancelled:
		return result, sessionTurnInterruptChannelActiveTurn, sessionTurnInterruptOK, nil
	}
	// no_active_turn / not_cancelable → durable actor 路径。
	hub := h.getSessionHub()
	if hub == nil {
		return result, "", sessionTurnInterruptHubUnavailable, nil
	}
	actor, err := hub.GetOrCreate(sessionID)
	if err != nil {
		return result, "", sessionTurnInterruptOther, err
	}
	actorResult, err := applySessionActorInterrupt(ctx, actor, turnID)
	if err != nil {
		return result, "", sessionTurnInterruptOther, err
	}
	if actorResult.Reason == activeTurnCancelReasonTurnMismatch {
		return actorResult, "", sessionTurnInterruptMismatch, nil
	}
	return actorResult, sessionTurnInterruptChannelSessionActor, sessionTurnInterruptOK, nil
}

// InterruptSessionTurn 让连接器宿主（IM /stop）复用与 HTTP interrupt 命令完全相同的
// 取消语义（进程内注册表 → durable actor 回退）。turn_mismatch 时返回校验错误。
func (h *Handler) InterruptSessionTurn(ctx context.Context, sessionID, turnID string) (SessionTurnInterruptOutcome, error) {
	result, channel, failure, err := h.interruptSessionTurnResult(ctx, sessionID, turnID)
	outcome := SessionTurnInterruptOutcome{
		Cancelled:                result.Cancelled,
		Reason:                   string(result.Reason),
		Channel:                  channel,
		AbandonedTurnID:          result.AbandonedTurnID,
		AbandonedBatchIDs:        append([]string(nil), result.AbandonedBatchIDs...),
		AbandonedAgentSessionIDs: append([]string(nil), result.AbandonedAgentSessionIDs...),
		AbandonedTeamIDs:         append([]string(nil), result.AbandonedTeamIDs...),
		AbandonError:             result.AbandonError,
	}
	switch failure {
	case sessionTurnInterruptOK:
		return outcome, nil
	case sessionTurnInterruptMismatch:
		return outcome, errors.Newf(errors.ErrValidationFailed,
			"turn_id does not match the current turn (%s)", result.Turn.TurnID)
	default:
		return SessionTurnInterruptOutcome{}, err
	}
}

// sessionTurnInterruptPayload 是 interrupt 命令的统一响应（建议 3 契约）。
//
// 字段语义（调用方据此决定下一步，而不是只看 HTTP 状态码）：
//   - cancelled：本次调用是否真的触发了取消。重复 stop → false +
//     reason=already_cancelled（同一回合已取消，仍属成功语义，不该报错）；
//   - reason：cancelled / already_cancelled / no_active_turn / not_cancelable /
//     parked_turn_abandoned / parked_turn_abandon_failed；
//   - channel：取消作用在进程内在途回合还是 durable actor；
//   - turn / turn_id / cancel_source：被取消回合的身份与取消来源；
//     无在途回合时整组缺省，避免把「没有回合」编造成一个身份。
//   - abandoned_* / abandon_error：durable actor 放弃 parked turn 时的级联结果；
//     它与 cancelled 分开表达：parked turn 本来就没有 run。abandoned_batch_ids
//     表示已接受的 durable 取消请求，不证明 worker 已退出或 batch 已终态。
func sessionTurnInterruptPayload(result activeTurnCancelResult, channel string) map[string]interface{} {
	payload := map[string]interface{}{
		"ok":        true,
		"cancelled": result.Cancelled,
		"reason":    string(result.Reason),
		"channel":   channel,
	}
	turn := result.Turn
	if strings.TrimSpace(turn.TurnID) != "" {
		payload["turn_id"] = turn.TurnID
		payload["turn"] = turn
		if source := strings.TrimSpace(turn.CancelSource); source != "" {
			payload["cancel_source"] = source
		}
	}
	if result.AbandonedTurnID != "" {
		payload["abandoned_turn_id"] = result.AbandonedTurnID
	}
	if len(result.AbandonedBatchIDs) > 0 {
		payload["abandoned_batch_ids"] = result.AbandonedBatchIDs
	}
	if len(result.AbandonedAgentSessionIDs) > 0 {
		payload["abandoned_agent_session_ids"] = result.AbandonedAgentSessionIDs
	}
	if len(result.AbandonedTeamIDs) > 0 {
		payload["abandoned_team_ids"] = result.AbandonedTeamIDs
	}
	if result.AbandonError != "" {
		payload["abandon_error"] = result.AbandonError
	}
	return payload
}

func submitSessionPrompt(actor *chat.SessionActor, requestCtx context.Context, prompt string, runMeta *team.RunMeta, opts ...chat.SubmitPromptOption) (*agent.Result, *chat.RuntimeState, error, bool) {
	if actor == nil {
		return nil, nil, errors.New(errors.ErrConfigInvalid, "session actor not configured"), false
	}

	runCtx := context.WithoutCancel(requestCtx)
	resultCh := make(chan sessionRuntimeSubmitOutcome, 1)
	go func() {
		result, err := actor.SubmitPrompt(runCtx, prompt, runMeta, opts...)
		resultCh <- sessionRuntimeSubmitOutcome{result: result, err: err}
	}()

	timer := time.NewTimer(sessionRuntimeSubmitSyncWaitBudget)
	defer timer.Stop()
	ticker := time.NewTicker(sessionRuntimeSubmitPollInterval)
	defer ticker.Stop()

	for {
		select {
		case outcome := <-resultCh:
			return outcome.result, nil, outcome.err, true
		case <-ticker.C:
			state := actor.StateForInspection()
			if state == nil {
				continue
			}
			switch state.Status {
			case chat.SessionWaitingApproval, chat.SessionWaitingInput:
				return nil, state, nil, false
			}
		case <-timer.C:
			state := actor.StateForInspection()
			if state == nil {
				state = &chat.RuntimeState{
					Status: chat.SessionRunning,
				}
			} else if state.Status == chat.SessionIdle {
				state.Status = chat.SessionRunning
			}
			return nil, state, nil, false
		}
	}
}

func submitSessionContinue(actor *chat.SessionActor, requestCtx context.Context, runMeta *team.RunMeta, opts chat.ContinueOption) (*agent.Result, *chat.RuntimeState, error, bool) {
	if actor == nil {
		return nil, nil, errors.New(errors.ErrConfigInvalid, "session actor not configured"), false
	}

	runCtx := context.WithoutCancel(requestCtx)
	resultCh := make(chan sessionRuntimeSubmitOutcome, 1)
	go func() {
		result, err := actor.Continue(runCtx, runMeta, opts)
		resultCh <- sessionRuntimeSubmitOutcome{result: result, err: err}
	}()

	timer := time.NewTimer(sessionRuntimeSubmitSyncWaitBudget)
	defer timer.Stop()
	ticker := time.NewTicker(sessionRuntimeSubmitPollInterval)
	defer ticker.Stop()

	for {
		select {
		case outcome := <-resultCh:
			return outcome.result, nil, outcome.err, true
		case <-ticker.C:
			state := actor.StateForInspection()
			if state == nil {
				continue
			}
			switch state.Status {
			case chat.SessionWaitingApproval, chat.SessionWaitingInput:
				return nil, state, nil, false
			}
		case <-timer.C:
			state := actor.StateForInspection()
			if state == nil {
				state = &chat.RuntimeState{
					Status: chat.SessionRunning,
				}
			} else if state.Status == chat.SessionIdle {
				state.Status = chat.SessionRunning
			}
			return nil, state, nil, false
		}
	}
}
