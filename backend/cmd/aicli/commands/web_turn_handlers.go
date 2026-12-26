package commands

import (
	"net/http"
	"strings"
	"sync"
	"time"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// ============================================================================
// GET /web/api/turn — turn 后验查询（P2）
//
// 配合异步 /web/api/input 使用：input 立即返回 queued，调用方随后可凭
// turn_id（或直接查询最近 turn）拿到终态、耗时与 token 用量，而不必轮询
// 整个屏幕快照。数据源为进程内 turn 记录环：
//   - 记录器按需（首次 invoke / 首次查询时）订阅会话 host EventBus；
//   - session_start 打开记录（running），session_end / session_interrupted
//     收尾（completed / failed / interrupted）并结算本轮 token 增量。
// 只保留最近 chatWebTurnRecordMax 条、chatWebTurnRecordTTL 内有效的记录。
// ============================================================================

const (
	chatWebTurnRecordMax = 128
	chatWebTurnRecordTTL = 30 * time.Minute

	// chatWebTurnAssistantPreviewRunes 限制 assistant 预览长度：turn 记录
	// 是"后验摘要"，完整回复应走 /web/api/screen（transcript）或 invoke 响应。
	chatWebTurnAssistantPreviewRunes = 200

	// usage 口径标识（见 chatWebTurnRecord.UsageScope）。
	chatWebTurnUsageScopeTurn    = "turn"
	chatWebTurnUsageScopeSession = "session"
)

// chatWebTurnRecord 是单个 turn 的终态/进行态记录。
type chatWebTurnRecord struct {
	TurnID      string `json:"turn_id"`
	SessionID   string `json:"session_id,omitempty"`
	Status      string `json:"status"` // running | waiting | attention_required | completed | failed | interrupted
	Reason      string `json:"reason,omitempty"`
	episodeID   string
	awaitingEnd bool
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	Steps       int    `json:"steps,omitempty"`
	Error       string `json:"error,omitempty"`
	// 工具失败计数（与 session_end 载荷同名，见 internal/chat/actor.go 的
	// appendSessionActorToolErrorPayload）。status=failed 而 Error 为空时，
	// 消费方靠它们区分「工具失败但模型已恢复」（recovered 非零）与
	// 「上游/模型失败」（Error 非空），不必去猜。
	ToolErrorCount            int                 `json:"tool_error_count,omitempty"`
	RecoveredToolErrorCount   int                 `json:"recovered_tool_error_count,omitempty"`
	UnrecoveredToolErrorCount int                 `json:"unrecovered_tool_error_count,omitempty"`
	Usage                     *chatWebInvokeUsage `json:"usage,omitempty"`
	// UsageScope 说明 Usage 的口径：turn=本轮增量（优先取 session_end /
	// session_interrupted 事件载荷里的 usage_*，其次取会话计数器差值）；
	// session=本轮增量不可得（事件未携带 usage 且计数器未变化）时回退为会话
	// 累计快照——仅作参考，采集时刻与 /web/api/invoke 可能不同，避免把
	// "看起来没消耗 token"误读成本轮真的零消耗。
	UsageScope string `json:"usage_scope,omitempty"`
	// UsageSource 透传事件载荷的 usage_source（provider_reported / estimated
	// 等），便于区分"provider 真实回报"与"本地估算"。
	UsageSource string `json:"usage_source,omitempty"`
	// AssistantPreview 是本轮最后一条 assistant 消息的截断预览（≤200 rune），
	// AssistantChars 是其完整字符数（大于预览长度说明有截断）。
	AssistantPreview string `json:"assistant_preview,omitempty"`
	AssistantChars   int    `json:"assistant_chars,omitempty"`

	// 内部字段：本轮起点 token 计数，用于结算增量（不参与 JSON）。
	baseInput  int `json:"-"`
	baseOutput int `json:"-"`
	baseTotal  int `json:"-"`
	// baseAssistantCount 是本轮起点（session_start 时刻）的 assistant 消息条数，
	// 供 assistant_message 事件缺失时从会话历史回填预览做「是否增长」判定。
	baseAssistantCount int `json:"-"`
	startedAt          time.Time
	finishedAt         time.Time
}

// chatWebTurnQueryResponse 是 GET /web/api/turn 的响应体。
type chatWebTurnQueryResponse struct {
	Found   bool                `json:"found"`
	Turn    *chatWebTurnRecord  `json:"turn,omitempty"`
	Current *chatWebTurnCurrent `json:"current,omitempty"`
	Recent  []chatWebTurnRecord `json:"recent,omitempty"`
	Reason  string              `json:"reason,omitempty"`
}

// chatWebTurnCurrent 是当前活动 turn 的实时探测结果。
type chatWebTurnCurrent struct {
	TurnID         string `json:"turn_id,omitempty"`
	Busy           bool   `json:"busy"`
	PendingInputs  int    `json:"pending_inputs"`
	PendingApprove bool   `json:"pending_approval"`
	PendingAnswer  bool   `json:"pending_question"`
}

// ---------------------------------------------------------------------------
// 记录器与注册表
// ---------------------------------------------------------------------------

// chatWebTurnRecorder 订阅单个会话 host EventBus 并维护 turn 记录环。
type chatWebTurnRecorder struct {
	session *ChatSession

	mu      sync.Mutex
	records map[string]*chatWebTurnRecord // turn_id → record
	order   []string                      // 打开顺序（最新在末尾）
	// assistantBaseline 是记录器订阅时刻的 assistant 消息条数：session_end
	// 兜底建账（未观测到 session_start）时用它当本轮基线，只有条数增长才回填
	// 预览，避免把订阅前就存在的上一轮回复误挂到本轮。
	assistantBaseline int
}

var chatWebTurnRecorders = struct {
	mu sync.Mutex
	m  map[*runtimeevents.Bus]*chatWebTurnRecorder
}{m: map[*runtimeevents.Bus]*chatWebTurnRecorder{}}

// ensureChatWebTurnRecorder 为会话 host EventBus 幂等安装 turn 记录器。
// 无 host / 无 bus（测试或降级形态）时静默跳过。
func ensureChatWebTurnRecorder(session *ChatSession) {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.EventBus == nil {
		return
	}
	bus := session.LocalRuntimeHost.EventBus
	chatWebTurnRecorders.mu.Lock()
	if _, ok := chatWebTurnRecorders.m[bus]; ok {
		chatWebTurnRecorders.mu.Unlock()
		return
	}
	recorder := &chatWebTurnRecorder{
		session:           session,
		records:           map[string]*chatWebTurnRecord{},
		assistantBaseline: chatWebInvokeAssistantMessageCount(session),
	}
	chatWebTurnRecorders.m[bus] = recorder
	chatWebTurnRecorders.mu.Unlock()
	bus.SubscribeCancelable("", recorder.observe)
}

// recorderForSession 返回会话对应 bus 上已安装的记录器（可能为 nil）。
func recorderForSession(session *ChatSession) *chatWebTurnRecorder {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.EventBus == nil {
		return nil
	}
	chatWebTurnRecorders.mu.Lock()
	defer chatWebTurnRecorders.mu.Unlock()
	return chatWebTurnRecorders.m[session.LocalRuntimeHost.EventBus]
}

// observe 只做加锁更新，绝不阻塞（Bus.Publish 同步调用）。
func (r *chatWebTurnRecorder) observe(event runtimeevents.Event) {
	if r == nil {
		return
	}
	switch event.Type {
	case runtimechat.EventSessionStart:
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		if turnID == "" {
			return
		}
		r.mu.Lock()
		if existing := r.records[turnID]; existing != nil {
			if existing.SessionID != "" && event.SessionID != "" && existing.SessionID != event.SessionID {
				r.mu.Unlock()
				return
			}
			switch existing.Status {
			case "running":
				// 同一 turn_id 的重复 session_start（重试/自动续跑）不得覆盖记录：
				// 覆盖会把 token 增量基线推到本轮中途，结算出 0 增量（历史上出现过）。
				r.mu.Unlock()
				return
			case "waiting", "attention_required":
				// mailbox parked 的父 turn 会以同一 turn_id 被 continuation
				// 重新打开。保留原始 token/耗时基线，避免把 continuation
				// 误记成一条新的独立 turn。
				existing.Status = "running"
				existing.episodeID = payloadStringValue(event.Payload["episode_id"])
				existing.Reason = ""
				existing.FinishedAt = ""
				existing.finishedAt = time.Time{}
				r.mu.Unlock()
				return
			default:
				r.mu.Unlock()
				return
			}
		}
		record := &chatWebTurnRecord{
			TurnID:    turnID,
			episodeID: payloadStringValue(event.Payload["episode_id"]),
			SessionID: event.SessionID,
			Status:    "running",
			StartedAt: time.Now().UTC().Format(time.RFC3339),
			startedAt: time.Now(),
		}
		if r.session != nil {
			record.baseInput = r.session.InputTokenCount
			record.baseOutput = r.session.OutputTokenCount
			record.baseTotal = r.session.TokenCount
			record.baseAssistantCount = chatWebInvokeAssistantMessageCount(r.session)
		}
		r.records[turnID] = record
		r.order = append(r.order, turnID)
		r.pruneLocked()
		r.mu.Unlock()

	case "parent.turn.waiting", "parent.turn.attention_required", "parent.turn.canceled", "parent.turn.finalized":
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		if turnID == "" {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		record := r.records[turnID]
		if record == nil || !record.acceptsEvent(event.SessionID, event.Payload) {
			return
		}
		switch event.Type {
		case "parent.turn.waiting", "parent.turn.attention_required":
			record.Status = strings.TrimPrefix(event.Type, "parent.turn.")
			record.Reason = payloadStringValue(event.Payload["reason"])
		default:
			record.Status = "completed"
			if event.Type == "parent.turn.canceled" {
				record.Status = "interrupted"
			}
			record.finishedAt = time.Now()
			record.FinishedAt = record.finishedAt.UTC().Format(time.RFC3339)
			record.Reason = payloadStringValue(event.Payload["reason"])
			// session_end carries usage and success, after the logical edge.
			record.awaitingEnd = true
		}
	case runtimechat.EventSessionEnd:
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		status := "completed"
		if success, ok := event.Payload["success"].(bool); ok && !success {
			status = "failed"
		}
		if raw := strings.TrimSpace(payloadStringValue(event.Payload["status"])); raw != "" &&
			strings.EqualFold(raw, "interrupted") {
			status = "interrupted"
		}
		// SessionActor emits session_end when the model request returns, even
		// when TurnGate parks the logical parent turn for required mailbox
		// results. That request boundary is not a completed user turn.
		switch phase := strings.ToLower(strings.TrimSpace(payloadStringValue(event.Payload["turn_phase"]))); phase {
		case "waiting", "attention_required":
			status = phase
		case "canceled":
			status = "interrupted"
		}
		r.finish(turnID, event.SessionID, status,
			strings.TrimSpace(payloadStringValue(event.Payload["error"])),
			chatWebPayloadInt(event.Payload["steps"]), event.Payload)

	case runtimechat.EventSessionInterrupted:
		turnID := strings.TrimSpace(payloadStringValue(event.Payload["turn_id"]))
		r.finish(turnID, event.SessionID, "interrupted", "", 0, event.Payload)

	case runtimechat.EventAssistantMessage, "assistant.message":
		// 记录本轮最后一条 assistant 消息的预览，供 /web/api/turn 直接给摘要
		// （不必为了"这轮回了什么"去拉整份 transcript）。
		if content := strings.TrimSpace(payloadStringValue(event.Payload["content"])); content != "" {
			r.mu.Lock()
			if record := r.latestRunningLocked(event.SessionID); record != nil {
				record.AssistantPreview, record.AssistantChars = chatWebTurnAssistantPreview(content)
			}
			r.mu.Unlock()
		}
	}
}

func (r *chatWebTurnRecord) acceptsEvent(sessionID string, payload map[string]interface{}) bool {
	episode := payloadStringValue(payload["episode_id"])
	return (r.Status == "running" || r.Status == "waiting" || r.Status == "attention_required") &&
		(r.SessionID == "" || sessionID == "" || r.SessionID == sessionID) &&
		(r.episodeID == "" || episode == "" || r.episodeID == episode)
}

// finish 收尾指定 turn；turnID 为空时收尾该会话最近一条 running/waiting 记录。
// payload 为终态事件载荷（可为 nil），优先从中取本轮 usage——actor 在结算时刻
// 已把 result.Usage 写入载荷，这是无竞态的权威增量；会话计数器只是兜底。
func (r *chatWebTurnRecorder) finish(turnID, sessionID, status, errText string, steps int, payload map[string]interface{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record := r.records[turnID]
	if turnID == "" {
		// Only legacy, unidentified events may use the latest open turn. A
		// delayed identified event must never finish a different, newer turn.
		for i := len(r.order) - 1; i >= 0; i-- {
			candidate := r.records[r.order[i]]
			if candidate != nil && candidate.acceptsEvent(sessionID, payload) {
				record = candidate
				break
			}
		}
	}
	if record == nil && turnID != "" {
		// 冷启动首回合兜底：能力面（含 EventBus）在 turn 进行中才懒装载，
		// session_start 早于记录器订阅建立。此时只能从 session_end 反推一条
		// 最小记录（耗时取载荷 duration），否则 /web/api/turn 对首回合永远
		// 查不到（实测 invoke 冷启动场景）。
		record = &chatWebTurnRecord{
			TurnID:    turnID,
			SessionID: sessionID,
			Status:    "running",
		}
		if duration := chatWebPayloadInt(payload["duration"]); duration > 0 {
			record.DurationMs = int64(duration)
		}
		r.records[turnID] = record
		r.order = append(r.order, turnID)
		r.pruneLocked()
	}
	if record == nil {
		return
	}
	if record.awaitingEnd && (status == "completed" || status == "failed" || status == "interrupted") {
		if record.SessionID != sessionID || record.episodeID != payloadStringValue(payload["episode_id"]) {
			return
		}
		record.awaitingEnd = false
	} else if !record.acceptsEvent(sessionID, payload) {
		return
	}
	now := time.Now()
	record.Status = status
	if status == "waiting" || status == "attention_required" {
		// A parked parent remains logically open until a mailbox continuation
		// consumes the required child result. Keep finished_at empty so API
		// consumers cannot mistake this request boundary for completion.
		record.FinishedAt = ""
		record.finishedAt = time.Time{}
	} else {
		record.FinishedAt = now.UTC().Format(time.RFC3339)
		record.finishedAt = now
	}
	record.Error = errText
	record.Steps = steps
	record.ToolErrorCount, record.RecoveredToolErrorCount, record.UnrecoveredToolErrorCount = chatWebTurnToolErrorCounts(payload)
	if !record.startedAt.IsZero() {
		record.DurationMs = now.Sub(record.startedAt).Milliseconds()
	}
	if r.session != nil {
		usage, scope, source := chatWebTurnResolveUsage(record, payload, r.session)
		if usage != nil {
			usage.ContextTokens = r.session.ContextTokenCount
			usage.ContextWindowTokens = r.session.ContextWindowTokenCount
			record.Usage = usage
			record.UsageScope = scope
			record.UsageSource = source
		}
	}
	// assistant_message 事件缺失（记录器晚订阅/事件丢失）时从会话历史回填本轮
	// 预览：正常记录以本轮起点条数为基线；session_end 兜底记录以订阅时刻条数为
	// 基线。只有条数确实增长才认领最后一条 assistant 消息，避免串轮。
	if record.AssistantPreview == "" && r.session != nil {
		baseline := record.baseAssistantCount
		if record.startedAt.IsZero() {
			baseline = r.assistantBaseline
		}
		if chatWebInvokeAssistantMessageCount(r.session) > baseline {
			if content := chatWebInvokeAssistantContent(r.session); content != "" {
				record.AssistantPreview, record.AssistantChars = chatWebTurnAssistantPreview(content)
			}
		}
	}
}

// chatWebTurnToolErrorCounts 提取终态载荷里的工具失败计数；载荷缺失/类型不符时
// 返回全零（与 actor 的 omitempty 口径一致：0 表示没发生，不写字段）。
func chatWebTurnToolErrorCounts(payload map[string]interface{}) (int, int, int) {
	if payload == nil {
		return 0, 0, 0
	}
	total, _ := payloadIntValue(payload["tool_error_count"])
	recovered, _ := payloadIntValue(payload["recovered_tool_error_count"])
	unrecovered, _ := payloadIntValue(payload["unrecovered_tool_error_count"])
	return total, recovered, unrecovered
}

// chatWebTurnResolveUsage 按确定性从高到低解析本轮 usage：
//  1. 终态事件载荷的 usage_*（actor 结算时写入的 result.Usage，即本轮权威增量）；
//  2. 会话计数器相对本轮基线的差值（载荷缺失时的传统口径）；
//  3. 会话累计快照（增量确实不可得，标记 usage_scope=session 且仅作参考）。
func chatWebTurnResolveUsage(record *chatWebTurnRecord, payload map[string]interface{}, session *ChatSession) (*chatWebInvokeUsage, string, string) {
	if usage, source := chatWebTurnUsageFromPayload(payload); usage != nil {
		return usage, chatWebTurnUsageScopeTurn, source
	}
	if session == nil {
		return nil, "", ""
	}
	delta := &chatWebInvokeUsage{
		InputTokens:  max(session.InputTokenCount-record.baseInput, 0),
		OutputTokens: max(session.OutputTokenCount-record.baseOutput, 0),
		TotalTokens:  max(session.TokenCount-record.baseTotal, 0),
	}
	if delta.InputTokens != 0 || delta.OutputTokens != 0 || delta.TotalTokens != 0 {
		return delta, chatWebTurnUsageScopeTurn, ""
	}
	// 增量不可得（计数器在事件之后才落账等）：回退到会话累计快照，并用
	// usage_scope=session 明确口径，避免静默报 0。
	if absolute := chatWebInvokeUsageFrom(session); absolute != nil &&
		(absolute.InputTokens != 0 || absolute.OutputTokens != 0 || absolute.TotalTokens != 0) {
		return absolute, chatWebTurnUsageScopeSession, ""
	}
	return nil, "", ""
}

// chatWebTurnUsageFromPayload 提取终态事件载荷里的本轮 usage；
// 载荷未携带任何 token 数字时返回 nil（调用方继续走兜底口径）。
func chatWebTurnUsageFromPayload(payload map[string]interface{}) (*chatWebInvokeUsage, string) {
	if payload == nil {
		return nil, ""
	}
	input, _ := payloadIntValue(payload["usage_prompt_tokens"])
	output, _ := payloadIntValue(payload["usage_completion_tokens"])
	total, _ := payloadIntValue(payload["usage_total_tokens"])
	if input == 0 && output == 0 && total == 0 {
		return nil, ""
	}
	if total <= 0 {
		total = input + output
	}
	return &chatWebInvokeUsage{
		InputTokens:  input,
		OutputTokens: output,
		TotalTokens:  total,
	}, strings.TrimSpace(payloadStringValue(payload["usage_source"]))
}

// latestRunningLocked 返回该会话最近一条 running 记录（调用方持锁）。
func (r *chatWebTurnRecorder) latestRunningLocked(sessionID string) *chatWebTurnRecord {
	if r == nil {
		return nil
	}
	for i := len(r.order) - 1; i >= 0; i-- {
		candidate := r.records[r.order[i]]
		if candidate == nil || candidate.Status != "running" {
			continue
		}
		if sessionID != "" && candidate.SessionID != "" && candidate.SessionID != sessionID {
			continue
		}
		return candidate
	}
	return nil
}

// chatWebTurnAssistantPreview 生成 assistant 消息预览：按 rune 截断，
// 返回（预览, 完整字符数）。
func chatWebTurnAssistantPreview(content string) (string, int) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "", 0
	}
	runes := []rune(trimmed)
	if len(runes) <= chatWebTurnAssistantPreviewRunes {
		return trimmed, len(runes)
	}
	return string(runes[:chatWebTurnAssistantPreviewRunes]) + "…", len(runes)
}

// pruneLocked 淘汰过期与超量记录（调用方持锁）。
func (r *chatWebTurnRecorder) pruneLocked() {
	cutoff := time.Now().Add(-chatWebTurnRecordTTL)
	for i, turnID := range r.order {
		record := r.records[turnID]
		if record == nil {
			continue
		}
		if record.Status != "running" && !record.finishedAt.IsZero() && record.finishedAt.Before(cutoff) {
			delete(r.records, turnID)
			r.order[i] = ""
		}
	}
	if len(r.order) > chatWebTurnRecordMax {
		excess := len(r.order) - chatWebTurnRecordMax
		kept := r.order[:0]
		for _, turnID := range r.order {
			if excess > 0 && turnID != "" {
				if record := r.records[turnID]; record != nil && record.Status != "running" {
					delete(r.records, turnID)
					excess--
					continue
				}
			}
			if turnID != "" {
				kept = append(kept, turnID)
			}
		}
		r.order = kept
	}
}

// lookup 返回指定 turn 的记录副本；未找到返回 nil。
func (r *chatWebTurnRecorder) lookup(turnID string) *chatWebTurnRecord {
	if r == nil || turnID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	record := r.records[turnID]
	if record == nil {
		return nil
	}
	clone := *record
	return &clone
}

// recent 返回最近 limit 条记录（最新在前）的副本。
func (r *chatWebTurnRecorder) recent(limit int) []chatWebTurnRecord {
	if r == nil || limit <= 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]chatWebTurnRecord, 0, limit)
	for i := len(r.order) - 1; i >= 0 && len(out) < limit; i-- {
		if r.order[i] == "" {
			continue
		}
		if record := r.records[r.order[i]]; record != nil {
			out = append(out, *record)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// HTTP handler
// ---------------------------------------------------------------------------

// HandleChatWebAPITurn 处理 turn 后验查询：
//
//	GET /web/api/turn?id={turn_id}  → 单条记录 + 当前活动 turn 实时探测
//	GET /web/api/turn               → 当前活动 turn + 最近 20 条记录
func HandleChatWebAPITurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "rejected",
			"reason": "method not allowed",
		})
		return
	}
	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, &chatWebTurnQueryResponse{
			Found:  false,
			Reason: "no active chat session",
		})
		return
	}
	ensureChatWebTurnRecorder(session)
	recorder := recorderForSession(session)

	sessionID, turnID, busy, approval, question := chatWebInvokeProbeFn(session)
	pending := 0
	if session.InputQueue != nil {
		pending = session.InputQueue.queuedSubmissionCount()
	}
	current := &chatWebTurnCurrent{
		TurnID:         turnID,
		Busy:           busy,
		PendingInputs:  pending,
		PendingApprove: approval != nil,
		PendingAnswer:  question != nil,
	}

	queryID := strings.TrimSpace(r.URL.Query().Get("id"))
	resp := &chatWebTurnQueryResponse{Current: current}
	if queryID != "" {
		if record := recorder.lookup(queryID); record != nil {
			resp.Found = true
			resp.Turn = record
		} else if turnID != "" && queryID == turnID {
			resp.Found = true
			resp.Turn = &chatWebTurnRecord{
				TurnID:    turnID,
				SessionID: sessionID,
				Status:    "running",
				StartedAt: time.Now().UTC().Format(time.RFC3339),
			}
		} else {
			resp.Reason = "turn not recorded (records keep the most recent " +
				"turns for up to 30m)"
		}
	} else {
		resp.Recent = recorder.recent(20)
	}
	writeWebAPIJSON(w, http.StatusOK, resp)
}

// chatWebPayloadInt 从事件 payload 中读取整数值（JSON 数字可能是 float64）。
func chatWebPayloadInt(value interface{}) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case float32:
		return int(v)
	default:
		return 0
	}
}
