package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	cacheanalytics "github.com/wwsheng009/ai-agent-runtime/internal/cacheanalytics"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/mesh"
)

// ---------------------------------------------------------------------------
// 全局互斥锁（§4.2.4 — 并发安全）
// ---------------------------------------------------------------------------

// webInputMu 防止多个 Web 客户端同时注入输入。
var webInputMu sync.Mutex

// ---------------------------------------------------------------------------
// 辅助函数
// ---------------------------------------------------------------------------

// chatWebSession 返回当前活动会话，供 SSE 端点每次事件时重新解析（§8.5）。
func chatWebSession() *ChatSession {
	return chatDebugDisplaySession()
}

// chatWebSessionActor 返回当前会话对应的 SessionActor。
func chatWebSessionActor(session *ChatSession) *runtimechat.SessionActor {
	if session == nil || session.LocalRuntimeHost == nil || session.LocalRuntimeHost.SessionHub == nil {
		return nil
	}
	sessionID := currentRuntimeSessionID(session)
	if sessionID == "" {
		return nil
	}
	actor, ok := session.LocalRuntimeHost.SessionHub.Get(sessionID)
	if !ok {
		return nil
	}
	return actor
}

// writeWebAPIJSON 写入 JSON 响应并设置 Content-Type。
func writeWebAPIJSON(w http.ResponseWriter, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(data)
}

// ---------------------------------------------------------------------------
// HTTP 处理函数
// ---------------------------------------------------------------------------

// HandleChatWebAPIScreen 返回当前屏幕合成帧（§4.2.2）。
//   - ?format=text（默认）：纯文本面板内容
//   - ?format=json：结构化 JSON 快照
//   - ?tail=N：只返回末尾 N 行（长会话下避免整屏搬运；N 钳制到 [1, 2000]）
//   - ?msg_limit=N / ?msg_before=M：只物化窗口内的结构化消息（分页拉取历史，
//     O(窗口) 而非 O(总量)；响应含 message_window 元信息）
//   - ?msg_limit=all：显式请求完整 transcript（不分页）。缺省不带 msg_limit 时
//     按 chatWebMessageWindowDefaultLimit 截断——见该常量的动机说明。
//   - ?roles=a,b / ?q=text：结构化消息过滤（角色多选 + 正文子串搜索，服务端
//     过滤后仍按 msg_limit/msg_before 分页 = 搜索结果分页；响应 message_window
//     的 total 为匹配总数、unfiltered_total 为过滤前总数）
//
// web 客户端展示的是完整聊天历史，而非终端视口帧：使用
// buildChatWebScreenSnapshotFor（完整语义 transcript 派生，窗口激活时只提取
// 窗口内消息），避免 resume
// 历史会话后视口裁剪导致只显示最后一个 turn。
func HandleChatWebAPIScreen(w http.ResponseWriter, r *http.Request) {
	requestStart := time.Now()
	tail := chatWebScreenTailParam(r)
	window := chatWebMessageWindowParam(r)
	// 默认窗口（§4.2.2 降级）：不带 msg_limit 的请求过去会物化整段 transcript
	// （实测长会话单次约 20MB）。本端点是前端秒级刷新 + 调试/脚本随手调用的
	// 高频端点，一次「忘了带窗口」的调用就足以让服务端搬运一个大对象、把浏览器
	// 连接占用到超时。这里给缺省请求一个保守上限，让成本与意图都显式化：确需
	// 全量的调用方显式传 `msg_limit=all`（整会话复制、导出脚本等）。
	if !window.active() && !chatWebScreenFullTranscriptRequested(r) {
		window.Limit = chatWebMessageWindowDefaultLimit
	}
	filter := chatWebMessageFilterParam(r)
	// view=tui：返回终端视口的真实合成帧（与 /debug/chat/screen 同源），
	// 供远程调用方获取"用户当前实际看到的 TUI 界面渲染"，而不是 web 客户端
	// 使用的完整语义 transcript（默认视图，见下方注释）。
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("view")), "tui") {
		renderStart := time.Now()
		// T8b-4：?window=N / ?full=1（residency 开启时缺省窗口）只作用于
		// transcript fallback 通道；geometry 通道本身已是窗口化帧。
		snap := BuildChatDebugScreenSnapshotWithWindow(chatDebugTranscriptWindowForRequest(r, transcriptResidencyRuntimeEnabled()))
		chatWebApplyScreenTail(snap, tail)
		if r.URL.Query().Get("format") == "json" {
			body, err := json.MarshalIndent(snap, "", "  ")
			if err != nil {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			renderDur := time.Since(renderStart)
			etag := webHTTPBodyETag(body, "tui", chatWebScreenParamsKey(r))
			webHTTPServerTiming(w,
				webHTTPTiming{Name: "screen-render", Dur: renderDur},
				webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
			if webHTTPETagMatches(r, etag) {
				webHTTPWriteNotModified(w, etag)
				return
			}
			webHTTPWriteBody(w, r, webAPIJSONContentType, body, etag)
			return
		}
		payload := []byte("Debug Screen: " + snap.Reason + "\n")
		if snap.Available {
			payload = []byte(chatWebTailTextLines(snap.Text, tail) + "\n")
		}
		etag := webHTTPBodyETag(payload, "tui-text", chatWebScreenParamsKey(r))
		webHTTPServerTiming(w,
			webHTTPTiming{Name: "screen-render", Dur: time.Since(renderStart)},
			webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
		if webHTTPETagMatches(r, etag) {
			webHTTPWriteNotModified(w, etag)
			return
		}
		webHTTPWriteBody(w, r, "text/plain; charset=utf-8", payload, etag)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		renderStart := time.Now()
		jsonWindow := window
		jsonWindow.Compact = chatWebScreenCompactRequested(r)
		body, err := marshalChatWebScreenJSONWindowFiltered(jsonWindow, filter)
		if err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		etag := webHTTPBodyETag(body, "json", chatWebScreenParamsKey(r))
		webHTTPServerTiming(w,
			webHTTPTiming{Name: "screen-render", Dur: time.Since(renderStart)},
			webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
		if webHTTPETagMatches(r, etag) {
			webHTTPWriteNotModified(w, etag)
			return
		}
		webHTTPWriteBody(w, r, webAPIJSONContentType, body, etag)
		return
	}
	renderStart := time.Now()
	snap := buildChatWebScreenSnapshotForFilter(window, filter)
	renderDur := time.Since(renderStart)
	if !snap.Available {
		webHTTPServerTiming(w,
			webHTTPTiming{Name: "screen-render", Dur: renderDur},
			webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
		writeWebAPITextBody(w, r, []byte("Debug Screen: "+snap.Reason+"\n"))
		return
	}
	payload := []byte(chatWebTailTextLines(snap.Text, tail) + "\n")
	etag := webHTTPBodyETag(payload, "text", chatWebScreenParamsKey(r))
	webHTTPServerTiming(w,
		webHTTPTiming{Name: "screen-render", Dur: renderDur},
		webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
	if webHTTPETagMatches(r, etag) {
		webHTTPWriteNotModified(w, etag)
		return
	}
	webHTTPWriteBody(w, r, "text/plain; charset=utf-8", payload, etag)
}

// chatWebScreenCompactRequested 解析 ?compact=1：仅供按结构化消息渲染的
// 客户端（gateway 控制台）使用。响应省略与 messages 同源的 lines/text，
// 并改用无缩进 JSON；历史调用方不传该参数，响应形状保持逐字节兼容。
func chatWebScreenCompactRequested(r *http.Request) bool {
	if r == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("compact"))) {
	case "1", "true", "yes", "compact":
		return true
	default:
		return false
	}
}

// chatWebScreenTailMaxLines 限制 ?tail=N 的上限：避免调用方用超大 N 绕过
// "只取末尾"的意图（整帧本来也可以不分页取，见 /web/api/screen 默认视图）。
const chatWebScreenTailMaxLines = 2000

// chatWebMessageWindowDefaultLimit 是 /web/api/screen 未显式指定 msg_limit 时的
// 默认窗口（条）。把「无参请求」的最坏响应体积从 O(全量 transcript)（实测长
// 会话约 20MB）压到 O(默认窗口)。
//
// 为什么需要：/web/api/screen 既是前端秒级刷新的数据源，也是调试/脚本随手调用
// 的端点；缺省全量意味着「一次误用 = 一次大对象搬运」——服务端要物化整段
// transcript、浏览器连接被长时间占用（HTTP/1.1 连接池一旦被常驻流占满，这类
// 大响应会进一步放大排队），而调用方往往只想看最近几屏。
//
// 需要全量的场景（整会话复制、离线导出）显式传 `msg_limit=all`：让「我要全量」
// 与「全量的成本」一起显式化，而不是靠省略参数隐式获得。
const chatWebMessageWindowDefaultLimit = 200

// chatWebScreenFullTranscriptRequested 解析显式全量请求 `?msg_limit=all|full|0`。
//
// 0 在历史上与缺省同义（不分页），这里保留「0 = 不限」的直觉语义，避免既有
// 脚本传 msg_limit=0 时被新默认窗口静默截断。
func chatWebScreenFullTranscriptRequested(r *http.Request) bool {
	if r == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("msg_limit"))) {
	case "all", "full", "0":
		return true
	default:
		return false
	}
}

// chatWebScreenTailParam 解析 ?tail=N：缺省/非法/非正数返回 0（不裁剪），
// 超过上限时钳制到 chatWebScreenTailMaxLines。
func chatWebScreenTailParam(r *http.Request) int {
	if r == nil {
		return 0
	}
	raw := strings.TrimSpace(r.URL.Query().Get("tail"))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	if n > chatWebScreenTailMaxLines {
		return chatWebScreenTailMaxLines
	}
	return n
}

// chatWebApplyScreenTail 按 ?tail=N 截取快照末尾 N 行，并同步重建 Text
// （Text 与 Lines 同源；行数不足 N 时不改动）。
func chatWebApplyScreenTail(snap *chatDebugScreenSnapshot, n int) {
	if snap == nil || n <= 0 || len(snap.Lines) == 0 || len(snap.Lines) <= n {
		return
	}
	snap.Lines = snap.Lines[len(snap.Lines)-n:]
	snap.Text = strings.Join(snap.Lines, "\n")
}

// chatWebMessageWindowParam 解析 ?msg_limit=N&msg_before=M（结构化 messages
// 分页窗口）。缺省/非法值按"未指定"处理（保持完整 transcript 的历史行为）；
// msg_limit 钳制到 [1, chatWebMessageWindowMaxLimit]。
//
// 注意：调用方（HandleChatWebAPIScreen）会在"未指定"之上再套一层默认窗口，
// 因此本函数只负责解析，不负责兜底——这样窗口参数的解析契约（缺省 = 0/0）
// 与端点的响应体积策略（缺省 = chatWebMessageWindowDefaultLimit）各自独立。
func chatWebMessageWindowParam(r *http.Request) chatWebMessageWindow {
	var window chatWebMessageWindow
	if r == nil {
		return window
	}
	query := r.URL.Query()
	if raw := strings.TrimSpace(query.Get("msg_limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > chatWebMessageWindowMaxLimit {
				n = chatWebMessageWindowMaxLimit
			}
			window.Limit = n
		}
	}
	if raw := strings.TrimSpace(query.Get("msg_before")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			window.Before = n
		}
	}
	return window
}

// chatWebMessageFilterMaxQueryRunes 限制 ?q= 的长度：搜索是子串匹配，超长
// 查询没有检索价值，还会让每个请求都对全部消息做长串比较；按 rune 截断
// 避免切断 UTF-8 多字节字符。
const chatWebMessageFilterMaxQueryRunes = 200

// chatWebMessageFilterParam 解析 ?roles=a,b&q=text（结构化消息过滤：角色多选 +
// 正文子串搜索）。缺省/空值 = 不过滤；roles 只接受已知角色（未知项忽略，
// 避免拼写错误把结果集变成空）；q 去首尾空白、按 rune 截断并小写化。
func chatWebMessageFilterParam(r *http.Request) chatWebMessageFilter {
	var filter chatWebMessageFilter
	if r == nil {
		return filter
	}
	query := r.URL.Query()
	if raw := strings.TrimSpace(query.Get("roles")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			role := strings.ToLower(strings.TrimSpace(part))
			if !chatWebMessageFilterRoleKnown(role) {
				continue
			}
			if filter.Roles == nil {
				filter.Roles = make(map[string]bool)
			}
			filter.Roles[role] = true
		}
	}
	if raw := strings.TrimSpace(query.Get("q")); raw != "" {
		if utf8.RuneCountInString(raw) > chatWebMessageFilterMaxQueryRunes {
			raw = string([]rune(raw)[:chatWebMessageFilterMaxQueryRunes])
		}
		filter.Query = strings.ToLower(raw)
	}
	return filter
}

// chatWebTailTextLines 返回文本末尾 n 行（n<=0 或行数不足时原样返回）。
// 默认 transcript 视图只有 Text（无 Lines），因此文本输出单独走这里。
func chatWebTailTextLines(text string, n int) string {
	if n <= 0 || text == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	if len(lines) <= n {
		return text
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

// HandleChatWebAPIStatus 返回当前渲染器状态快照（§4.2.6）。
//   - ?format=json（默认）：结构化 JSON 快照
//   - ?format=text：纯文本摘要
//   - ?fast=1：有界降级（跳过重区块，见 skipped_sections）
//
// B5：该端点与 /debug/chat/status 同源，因此同样受跨区块预算约束——
// 风暴期它必须能返回「部分 + 明确登记」而不是把 web 客户端挂住。
func HandleChatWebAPIStatus(w http.ResponseWriter, r *http.Request) {
	// T8b-4：?window=N / ?full=1（residency 开启时缺省窗口）只影响布局摘要
	// 的 cell 窗口；预算与降级语义不变。
	opts := chatDebugDisplayOptionsForRequest(r, ChatDebugDisplayBoundedOptions())
	if r.URL.Query().Get("fast") == "1" {
		opts = chatDebugDisplayOptionsForRequest(r, ChatDebugDisplayFastOptions())
	}
	renderStart := time.Now()
	if r.URL.Query().Get("format") == "text" {
		payload := []byte(BuildChatDebugDisplayTextWithOptions(opts))
		webHTTPServerTiming(w, webHTTPTiming{Name: "status-render", Dur: time.Since(renderStart)})
		writeWebAPITextBody(w, r, payload)
		return
	}
	body, err := MarshalChatDebugDisplayJSONWithOptions(opts)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	// 状态快照含随时钟变化的字段（runtime/stage 等），ETag 命中率低但内容寻址
	// 不会误判：命中即省一次传输。
	etag := webHTTPBodyETag(body, "status", chatWebScreenParamsKey(r))
	webHTTPServerTiming(w, webHTTPTiming{Name: "status-render", Dur: time.Since(renderStart)})
	if webHTTPETagMatches(r, etag) {
		webHTTPWriteNotModified(w, etag)
		return
	}
	webHTTPWriteBody(w, r, webAPIJSONContentType, body, etag)
}

// HandleChatWebAPIEventsSchema 返回 SSE 事件类型定义文档（§4.2.5）。
func HandleChatWebAPIEventsSchema(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(chatWebSSESchema())
}

// ---------------------------------------------------------------------------
// SSE 发射器（§4.2.3 — 背压安全异步写入）
// ---------------------------------------------------------------------------

// chatWebSSEWriteTimeout 是单帧写 + Flush 的硬上限。web 客户端停止消费导致
// TCP 背压时，写入必须在此时间内失败并把流判死，绝不允许无限期阻塞发布者。
//
// 历史事故：writeEvent 曾在持锁状态下做无界 Flush()，一个停滞的客户端即可
// 经同步 Bus.Publish 把 agent 并行工具批次、UI actor、停滞看门狗与主循环
// 同时钉死（会话显示 "Analyzing (5m 15s)" 永不刷新）。
const chatWebSSEWriteTimeout = 10 * time.Second

// chatWebSSEQueueCapacity 是发布者 goroutine（EventBus 订阅回调）与专用
// writer goroutine 之间的缓冲帧数。慢客户端只丢帧（Dropped 计数），
// 从不阻塞发布者。
const chatWebSSEQueueCapacity = 256

// chatWebSSEFrame 是写入队列中的一帧。
type chatWebSSEFrame struct {
	event       string
	data        map[string]interface{} // 事件数据；keepalive 帧为 nil
	sourceEvent string
	keepalive   bool
	// id 非空时在帧首写 `id: <id>` 行（SSE 断点续传游标，§6.3 的 mesh 流用）。
	id string
	// payload 非空时直接作为 data 行写出（帧由发布方预先渲染，扇入共享同一份
	// 只读字节；此时忽略 data，也不追加 _event 信封）。
	payload []byte
	// ack 非空时，writer goroutine 在成功写出该帧后关闭它（flush 同步用）；
	// 帧被丢弃或流判死时不会关闭，由调用方超时兜底。
	ack chan struct{}
}

// chatWebSSEStream 是异步 SSE 发射器：
//   - writeEvent / keepalive 只做非阻塞入队（队列满或流已死则丢帧计数），
//     可在任意发布者 goroutine（含持锁路径）安全调用，永不阻塞；
//   - 唯一 writer goroutine 独占 http.ResponseWriter，逐帧设置写截止时间；
//     写失败/超时后把流判死、关闭 Done 并回调 onDead（用于退订 EventBus）。
type chatWebSSEStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	rc      *http.ResponseController

	queue chan chatWebSSEFrame
	done  chan struct{}
	// writerDone 在 runWriter 退出时关闭。handler 返回前必须等它，保证
	// 所有 Write/Flush 都发生在 net/http 收尾响应之前（ResponseWriter
	// 不可在 handler 返回后并发使用，否则内部数据竞争/panic）。
	writerDone chan struct{}

	closeOnce sync.Once
	// writeTimeout 测试可缩短；0 使用 chatWebSSEWriteTimeout。
	writeTimeout time.Duration
	seq          atomic.Int64 // 序列号只在 writer goroutine 内分配（FIFO 单调）
	lastAt       atomic.Int64 // unix nanos：最近一次成功写时刻
	dropped      atomic.Uint64
	dead         atomic.Bool
}

// newChatWebSSEStream 创建异步 SSE 发射器。
func newChatWebSSEStream(w http.ResponseWriter, flusher http.Flusher) *chatWebSSEStream {
	return &chatWebSSEStream{
		w:          w,
		flusher:    flusher,
		rc:         http.NewResponseController(w),
		queue:      make(chan chatWebSSEFrame, chatWebSSEQueueCapacity),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
}

// Done 在流判死（写失败/超时）或 Close 时关闭，供 handler 主循环/订阅循环退出。
func (s *chatWebSSEStream) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.done
}

// Dropped 返回因队列满或流已死而丢弃的帧数（发布者不阻塞的代价）。
func (s *chatWebSSEStream) Dropped() uint64 {
	if s == nil {
		return 0
	}
	return s.dropped.Load()
}

// Closed 报告流是否已判死/关闭（不再接受新帧）。
func (s *chatWebSSEStream) Closed() bool {
	if s == nil {
		return true
	}
	return s.dead.Load()
}

// writeEvent 入队一个 SSE 事件帧（event: + data: 两行）。非阻塞；帧的
// _event 信封（sequence/timestamp）由 writer goroutine 写时按 FIFO 分配。
func (s *chatWebSSEStream) writeEvent(event string, data map[string]interface{}, sourceEvent string) {
	s.enqueue(chatWebSSEFrame{event: event, data: data, sourceEvent: sourceEvent})
}

// writeRawEvent 入队一个预渲染帧（mesh 扇入）：payload 是 data 行的原始 JSON
// 字节，id 是 SSE 续传游标。非阻塞，payload 由发布方共享（只读，不再复制）。
func (s *chatWebSSEStream) writeRawEvent(event, id string, payload []byte) {
	if len(payload) == 0 {
		return
	}
	s.enqueue(chatWebSSEFrame{event: event, id: id, payload: payload})
}

// keepalive 入队一行 SSE 注释帧（`: keepalive`），维持连接存活。非阻塞。
func (s *chatWebSSEStream) keepalive() {
	s.enqueue(chatWebSSEFrame{keepalive: true})
}

// flush 入队一个 keepalive 帧并等待其被 writer goroutine 写出，用于流式
// 响应收尾时确认最终结果帧已落盘；超时或队列满/流已死返回 false。
func (s *chatWebSSEStream) flush(timeout time.Duration) bool {
	if s == nil || s.Closed() {
		return false
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ack := make(chan struct{})
	select {
	case s.queue <- chatWebSSEFrame{keepalive: true, ack: ack}:
	default:
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ack:
		return true
	case <-s.done:
		return false
	case <-timer.C:
		return false
	}
}

// lastEventAge 返回距最近一次成功写入的时间（无锁原子读）。
func (s *chatWebSSEStream) lastEventAge() time.Duration {
	if s == nil {
		return 0
	}
	return time.Since(time.Unix(0, s.lastAt.Load()))
}

// start 启动专用 writer goroutine。onDead 在流判死时调用（通常用于退订
// EventBus），最多触发一次。
func (s *chatWebSSEStream) start(onDead func()) {
	if s == nil {
		return
	}
	go s.runWriter(onDead)
}

// Close 幂等关闭流（handler 退出时调用）；未写出的帧被丢弃。
func (s *chatWebSSEStream) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.dead.Store(true)
		close(s.done)
	})
}

// fail 把流判死：关闭 Done、回调 onDead（均只一次）。
func (s *chatWebSSEStream) fail(onDead func()) {
	if s == nil || !s.dead.CompareAndSwap(false, true) {
		return
	}
	s.closeOnce.Do(func() { close(s.done) })
	if onDead != nil {
		onDead()
	}
}

// enqueue 非阻塞入队：队列满或流已死时丢帧并计数，绝不阻塞调用方。
func (s *chatWebSSEStream) enqueue(f chatWebSSEFrame) {
	if s == nil || s.dead.Load() {
		if s != nil {
			s.dropped.Add(1)
		}
		return
	}
	select {
	case s.queue <- f:
	default:
		s.dropped.Add(1)
	}
}

// runWriter 是唯一写 socket 的 goroutine：逐帧写 + Flush，均带写截止时间。
func (s *chatWebSSEStream) runWriter(onDead func()) {
	defer close(s.writerDone)
	timeout := s.writeTimeout
	if timeout <= 0 {
		timeout = chatWebSSEWriteTimeout
	}
	for {
		select {
		case f := <-s.queue:
			if err := s.writeFrame(s.renderFrame(f), timeout); err != nil {
				s.fail(onDead)
				return
			}
			if f.ack != nil {
				close(f.ack)
			}
		case <-s.done:
			return
		}
	}
}

// renderFrame 生成帧字节。writer goroutine 独占调用，sequence 按 FIFO 单调。
func (s *chatWebSSEStream) renderFrame(f chatWebSSEFrame) []byte {
	var sb strings.Builder
	if f.keepalive {
		sb.WriteString(": keepalive\n\n")
		return []byte(sb.String())
	}
	if f.id != "" {
		sb.WriteString("id: ")
		sb.WriteString(f.id)
		sb.WriteString("\n")
	}
	sb.WriteString("event: ")
	sb.WriteString(f.event)
	sb.WriteString("\ndata: ")
	switch {
	case f.payload != nil:
		// 预渲染载荷（mesh 扇入帧）：字节由发布方生成且只读，不再追加 _event
		// 信封——seq / ts / source_node_id 已在载荷内（§6.3）。
		sb.Write(f.payload)
	case f.data != nil:
		f.data["_event"] = map[string]interface{}{
			"sequence":       s.seq.Add(1),
			"schema_version": chatWebSchemaVersion,
			"timestamp":      time.Now().UTC().Format(time.RFC3339),
			"source_event":   f.sourceEvent,
		}
		payload, err := json.Marshal(f.data)
		if err != nil {
			s.dropped.Add(1)
			return nil
		}
		sb.Write(payload)
	}
	sb.WriteString("\n\n")
	return []byte(sb.String())
}

// writeFrame 带写截止时间写出单帧；失败/超时即返回错误，由 runWriter 判死。
//
// recover 边界：writer goroutine 在 handler 返回后仍可能短暂写已收尾的
// net/http response（客户端断开竞态），此时 net/http 内部 Flush 可能 panic；
// 该 goroutine 不属于 handler，panic 会直接崩进程，必须在此转成错误走
// 正常的判死路径。
func (s *chatWebSSEStream) writeFrame(payload []byte, timeout time.Duration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("sse write/flush panic: %v", r)
		}
	}()
	if len(payload) == 0 {
		return nil
	}
	if s.rc != nil {
		// httptest / 不支持 deadline 的 ResponseWriter 会返回 ErrNotSupported，
		// 忽略即可；真实 TCP 连接上该 deadline 是判死停滞客户端的关键。
		_ = s.rc.SetWriteDeadline(time.Now().Add(timeout))
	}
	if _, err := s.w.Write(payload); err != nil {
		return err
	}
	s.flusher.Flush()
	s.lastAt.Store(time.Now().UnixNano())
	return nil
}

// ---------------------------------------------------------------------------
// GET /web/api/events — SSE（§4.2.3）
// ---------------------------------------------------------------------------

// chatWebEventKeepaliveInterval 是无事件时发送 `: keepalive` 注释的周期。
const chatWebEventKeepaliveInterval = 15 * time.Second

// chatWebEventHeartbeatInterval 是无事件超过该时长后发送 heartbeat 事件的阈值。
const chatWebEventHeartbeatInterval = 30 * time.Second

// chatWebEventResubscribeInterval 是重新解析当前会话 EventBus 的周期（§8.5）。
const chatWebEventResubscribeInterval = 2 * time.Second

// chatWebSessionWatchInterval 是检测「当前会话已切换」的周期（P2 ④）。
//
// 动机：/resume、/new、/load 只切换当前会话，不产生任何 turn，运行时 actor
// 因此不会发布 session_start/session_end（二者是 turn 边界事件，见
// internal/chat/actor.go 的 publish 点）。Web 前端过去只能靠 8×300ms 轮询
// /web/api/sessions 感知切换完成。这里由 SSE handler 自己盯住会话身份变化，
// 合成 session_switched 事件，前端改为事件驱动（保留一个断连兜底定时器）。
const chatWebSessionWatchInterval = 250 * time.Millisecond

// chatWebSessionSwitchNotice 构造 session_switched 事件的载荷（P2 ④）。
//
// 返回 ok=false 表示无需通知：当前会话身份与上次一致，或当前会话缺失
// （会话拆卸/重建的中间态不通知，避免前端在无会话时刷新出空列表）。
func chatWebSessionSwitchNotice(previous, current string) (map[string]any, bool) {
	previous = strings.TrimSpace(previous)
	current = strings.TrimSpace(current)
	if current == "" || current == previous {
		return nil, false
	}
	return map[string]any{
		"session_id":          current,
		"previous_session_id": previous,
	}, true
}

// HandleChatWebAPIEvents 提供 SSE 事件流。
//
// 实现要点（§4.2.3 + §8.5）：
//  1. 先发送 connected 事件（session_active/session_id/session_busy/turn_id/
//     last_sequence/server_version，以及可选的 pending_approval/pending_question）；
//  2. 订阅 session.LocalRuntimeHost.EventBus（host 级总线），事件经 §5.1 映射后转发；
//  3. 每次事件处理时重新解析 chatDebugDisplaySession()，若 EventBus 实例变化
//     （会话切换/重建）则重新订阅并取消旧订阅；
//  4. 每 250ms 检查当前会话身份是否变化（/resume、/new、/load 不产生 turn），
//     变化时合成 session_switched 事件（P2 ④）；
//  5. 定期发送 `: keepalive` 注释；无事件超过 30s 时发送 heartbeat 事件；
//  6. 连接断开（r.Context() 取消）时 Unsubscribe 并停止定时器，避免泄漏。
func HandleChatWebAPIEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	stream := newChatWebSSEStream(w, flusher)
	// meshPumpDone 非 nil 表示本流已按 `?mesh=1` 合并订阅了网格扇入（见下方
	// 「1b. 合并模式」）。handler 返回前必须等订阅泵退出：ResponseWriter 在
	// handler 返回后由 net/http 收尾，泵不得再往里写（与 writer goroutine 同一约束）。
	var meshPumpDone chan struct{}
	// handler 返回前必须先停掉 writer goroutine：ResponseWriter 在 handler
	// 返回后由 net/http 收尾，并发 Write/Flush 会数据竞争/panic。
	defer func() {
		stream.Close()
		<-stream.writerDone
		if meshPumpDone != nil {
			// stream.Close() 已关闭 Done，泵会立刻退出（它只做非阻塞入队）。
			<-meshPumpDone
		}
	}()

	// 订阅管理（§8.5）：curBus 与 unsub 只在本 handler 的 goroutine 间通过 subMu 访问。
	var (
		subMu  sync.Mutex
		curBus *runtimeevents.Bus
		unsub  runtimeevents.Unsubscribe = func() {}
	)

	// 死流回调：writer goroutine 写入失败/超时（web 客户端停滞）时退订
	// EventBus。退订幂等（once），与主循环 ctx.Done 路径的重叠退订安全。
	stream.start(func() {
		subMu.Lock()
		unsub()
		subMu.Unlock()
	})

	// 1. connected 首事件（入队，由 writer goroutine 写出）
	stream.writeEvent("connected", chatWebConnectedPayload(chatWebSession()), "connected")

	// 1b. 合并模式（`?mesh=1`）：把网格扇入帧并入这条流（Web 子方案 §5.6 单连接契约）。
	//
	// 动机：HTTP/1.1 下浏览器对单 host 只有 ~6 条并发连接，而每个页面过去要开两条
	// 常驻 SSE（本流 + /web/api/mesh/events）。多开两个标签页就占满连接池，之后的
	// /web/api/* 请求全部在浏览器侧排队——页面既不报错也不恢复（既不超时也没有
	// 降级提示）。合并后每页只占一条连接，且不依赖 HTTP/2 多路复用。
	//
	// 订阅语义与独立端点逐字一致（since_seq 游标 / peers 拓扑 / mesh.ready /
	// mesh.lagged），只是换了承载流；mesh.ready 帧带 merged=true 便于前端与诊断
	// 区分来源。peers=auto 时浏览器同样只看本进程，peer 事件由本节点扇入（§6.3）。
	//
	// 降级（§4.7）：网格未启用或订阅超限（429）都**不**影响主事件流，只补一条
	// mesh.unavailable 提示帧；前端据此保持 10s 轮询兜底（§5.6），不报错、不重连风暴。
	if chatWebMeshMergeRequested(r) {
		sub, err := attachChatWebMeshStream(stream, chatWebMeshStreamOptions{
			SinceSeq:  chatWebMeshSinceSeq(r),
			PeersMode: chatWebMeshPeersMode(r),
			Merged:    true,
		})
		if err != nil {
			stream.writeEvent("mesh.unavailable", map[string]interface{}{
				"reason":       err.Error(),
				"status":       chatWebMeshSubscribeStatus(err),
				"node_id":      chatWebMeshNodeID(),
				"frame_schema": mesh.FrameSchemaVersion,
			}, "mesh.unavailable")
		} else {
			meshPumpDone = make(chan struct{})
			go func() {
				defer close(meshPumpDone)
				sub.run(ctx)
			}()
		}
	}

	// 事件转发 handler：由 EventBus.Publish 调用（发布者 goroutine）。
	// 只做会话过滤 + 非阻塞入队；任何写/背压处理都在 stream 的 writer
	// goroutine 内完成，发布者（含 agent、UI actor、停滞看门狗）永不被阻塞。
	onEvent := func(ev runtimeevents.Event) {
		// 每次事件时重新解析当前会话（§8.5），按会话过滤。
		sessionID := ""
		if session := chatWebSession(); session != nil {
			sessionID = currentRuntimeSessionID(session)
		}
		if sessionID != "" && ev.SessionID != "" && ev.SessionID != sessionID {
			return
		}
		name, _ := chatWebSSEEventName(ev.Type)
		data := chatWebSSEDataForEvent(ev)
		stream.writeEvent(name, data, ev.Type)
		// 方法二屏幕刷新辅助：关键低频事件后附带 screen_refresh 提示（§8.6）。
		switch name {
		case "turn_end", "session_end", "session_interrupted", "error":
			stream.writeEvent("screen_refresh", map[string]interface{}{
				"reason": name,
			}, "screen_refresh")
		}
	}

	// 重新订阅循环（§8.5）：周期检查当前会话 EventBus 是否变化。
	go func() {
		ticker := time.NewTicker(chatWebEventResubscribeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stream.Done():
				return
			case <-ticker.C:
				var bus *runtimeevents.Bus
				if session := chatWebSession(); session != nil && session.LocalRuntimeHost != nil {
					bus = session.LocalRuntimeHost.EventBus
				}
				subMu.Lock()
				if bus != curBus {
					unsub()
					unsub = func() {}
					if bus != nil {
						unsub = bus.SubscribeCancelable("", onEvent)
					}
					curBus = bus
				}
				subMu.Unlock()
			}
		}
	}()

	// 会话切换看门狗（P2 ④）：lastSessionID 只在本 goroutine 读写。
	lastSessionID := currentRuntimeSessionID(chatWebSession())
	sessionWatch := time.NewTicker(chatWebSessionWatchInterval)
	defer sessionWatch.Stop()

	// 主循环：keepalive 注释 + heartbeat。
	ticker := time.NewTicker(chatWebEventKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			subMu.Lock()
			unsub()
			subMu.Unlock()
			return
		case <-stream.Done():
			// writer 已因写入失败/超时判死并退订；这里幂等收尾退出。
			subMu.Lock()
			unsub()
			subMu.Unlock()
			return
		case <-sessionWatch.C:
			// 会话身份变化即通知（P2 ④）：/resume、/new、/load 不产生 turn，
			// 没有这条合成事件，前端只能靠轮询 /web/api/sessions 感知完成。
			current := currentRuntimeSessionID(chatWebSession())
			if notice, ok := chatWebSessionSwitchNotice(lastSessionID, current); ok {
				stream.writeEvent("session_switched", notice, "session_switched")
			}
			if current != "" {
				lastSessionID = current
			}
		case <-ticker.C:
			if stream.lastEventAge() >= chatWebEventHeartbeatInterval {
				// 载荷带权威 session_busy：前端据此在 turn_end 丢帧时收口流式气泡
				// （见 chatWebHeartbeatPayload 的说明）。
				stream.writeEvent("heartbeat", chatWebHeartbeatPayload(chatWebSession()), "heartbeat")
				continue
			}
			stream.keepalive()
		}
	}
}

// ---------------------------------------------------------------------------
// POST /web/api/input — 注入输入（§4.2.4）
// ---------------------------------------------------------------------------

// chatWebInputRequest 是 POST /web/api/input 的请求体。
// type 缺省时按普通 prompt 处理；type=approval / type=question_answer 走反向交互通道。
type chatWebInputRequest struct {
	Type       string `json:"type"`
	Prompt     string `json:"prompt"`
	RequestID  string `json:"request_id"`
	Allow      bool   `json:"allow"`
	QuestionID string `json:"question_id"`
	Answer     string `json:"answer"`
	// DiscardPending 控制中断时是否丢弃已排队的输入。缺省 false 与终端
	// Esc 语义一致（保留排队输入）；显式 true 还原旧的“停止并清队”行为。
	DiscardPending bool `json:"discard_pending"`
	// ImagePaths 是本次输入携带的图片附件路径（来自 POST /web/api/attachments
	// 的返回值）。缺省空表示纯文本输入；非空时先并入会话附件列表，再由下一回合
	// 随文本一起发送（与 CLI 的 /attach 语义一致，见 attachChatWebImages）。
	ImagePaths []string `json:"image_paths"`
}

// HandleChatWebAPIInput 注入用户输入（prompt / 审批决议 / 提问回答）。
// 全部路径由 webInputMu 互斥保护，防止多个 Web 客户端同时注入。
func HandleChatWebAPIInput(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "rejected",
			"reason": "method not allowed",
		})
		return
	}

	webInputMu.Lock()
	defer webInputMu.Unlock()

	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "no active chat session",
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "read body: " + err.Error(),
		})
		return
	}

	var req chatWebInputRequest
	if jsonErr := json.Unmarshal(body, &req); jsonErr != nil {
		// 兼容 text/plain：整个 body 视为 prompt。
		req.Prompt = strings.TrimSpace(string(body))
	}

	switch strings.ToLower(strings.TrimSpace(req.Type)) {
	case "approval":
		handleWebApproval(w, session, req.RequestID, req.Allow)
	case "question_answer":
		handleWebQuestionAnswer(w, session, req.QuestionID, req.Answer)
	case "interrupt":
		handleWebInterrupt(w, session, req.DiscardPending)
	default:
		handleWebPrompt(w, session, req.Prompt, req.ImagePaths)
	}
}

// handleWebInterrupt 中断当前正在执行的 turn（§4.2.4 扩展）。
//
// 缺省语义与终端运行期 Esc 完全一致，并共用同一决策点 chatInterruptDecision
// （2026-10-18 入口审计 R6）：重复 stop 在停止清理在途时折叠为 already_stopping，
// 不再叠加第二次取消；stalled cleanup 会被剥离后重试（与 TUI Esc 一致）。
// discardPending=true 时退回旧的停止并清队行为（preserve=false）。两种路径都
// 幂等，无运行中 turn 时也安全（仅置中断标记并触发一次清理，随后由前端收到
// 的 session_interrupted/turn_end 事件复位）。
//
// 回应契约保持 {"status":"interrupted"} 不变，新增机读字段 "result"
// （started / already_stopping），供调用方区分「已受理」与「已在停止中」。
func handleWebInterrupt(w http.ResponseWriter, session *ChatSession, discardPending bool) {
	result := chatInterruptDecision(session, !discardPending)
	writeWebAPIJSON(w, http.StatusOK, map[string]string{
		"status": "interrupted",
		"result": string(result),
	})
}

// injectChatWebPrompt 把 Web 注入的 prompt 路由到会话 InputQueue
// （§4.2.4 步骤 3-5）。返回路由结果；queue 不可用时 ok=false。
//
// 供 /web/api/input（异步注入，立即返回 queued）与 /web/api/invoke
// （同步远程调用，等待 turn 结束后返回状态/渲染）共用，保证两条路径的
// 流式开关、外部捕获模式与 composer 唤醒行为完全一致。
func injectChatWebPrompt(session *ChatSession, prompt string) (chatInputRouteResult, bool) {
	if session == nil {
		return chatInputRouteResult{}, false
	}
	queue := ensureChatBufferedInputQueue(session)
	if queue == nil {
		return chatInputRouteResult{}, false
	}
	// Web 页面需要打字机效果：确保本轮及后续轮次 LLM 走流式输出，
	// 从而实时产生 assistant_delta / reasoning_delta 增量事件（§5.1）。
	session.Stream = true
	if actor := chatWebSessionActor(session); actor != nil {
		actor.EnableStreaming()
	}
	// Web 注入属于外部（非控制台）输入面：按 web 捕获单独登记，避免与 TUI
	// busy capture 混用同一标志——后者在 TUI 里每个回合都会置真，若共用会让
	// 控制台提问/审批面板被静默跳过（§4.2.4 步骤 4）。
	queue.setWebInputCaptureActive(true)
	// 来源必须显式标 web：bypass 确认门（§13 F3）只接受本机终端来源的行，
	// 否则转发调用方「两条注入」即可满足 yolo 的二次确认。
	result := queue.routeInputTextFromSource(prompt, chatInputSourceWeb)
	switch {
	case result.queued():
		// 交互式 TTY 模式下主循环阻塞在 composer 读取中；唤醒它，
		// 使其在下一轮循环中优先消费输入队列里的 Web 输入（§8.3 竞态修复）。
		// 非 TTY 场景（管道/PTY/普通文件重定向）同样阻塞在可唤醒的读取中，
		// 统一通过 composerWakeCancel 唤醒，下一轮 chatInteractiveReadLine
		// 会优先检查输入队列。
		session.wakeComposerRead()
	}
	return result, true
}

// handleWebPrompt 路由普通 prompt 到 InputQueue（§4.2.4 步骤 3-5）。
// 携带 imagePaths 时先把它们并入会话附件列表（见 attachChatWebImages），
// 再由下一回合的 sendMessage 与文本一起发送并清空——与 CLI /attach 同一语义。
//
// /stop 忙碌期直通（2026-10-18 入口审计 R10）：Web 注入行遵循 preserve 队列
// 语义，忙碌期只会入队、回合结束后才执行——对“停止当前回合”这一条是错误的
// 体感（Web 客户端已有 Stop 按钮/全局 Esc 走 type=interrupt，但键入 /stop 的
// 用户也应立即生效）。有在途回合时把这一行按中断处理（与 TUI 键入 /stop、Esc
// 共用 chatInterruptDecision）；响应沿用客户端已能处理的 interrupted 状态。
// 空闲时保持队列路径，由命令自身给出“没有在途回合”的回执。
func handleWebPrompt(w http.ResponseWriter, session *ChatSession, prompt string, imagePaths []string) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "empty prompt",
		})
		return
	}
	if commandMatches(strings.ToLower(prompt), "/stop") && chatStopCommandHasTarget(session) {
		result := chatInterruptDecision(session, true)
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "interrupted",
			"result": string(result),
		})
		return
	}
	attached, imageNotes := attachChatWebImages(session, imagePaths)
	result, ok := injectChatWebPrompt(session, prompt)
	if !ok {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "input queue unavailable",
		})
		return
	}
	response := map[string]any{"status": "queued"}
	if len(imagePaths) > 0 {
		// 附加字段对旧客户端透明：不带 image_paths 的调用语义与响应完全不变。
		response["attached_images"] = attached
		if len(imageNotes) > 0 {
			response["image_notes"] = imageNotes
		}
	}
	switch {
	case result.rejected():
		response["status"] = "rejected"
		response["reason"] = "input rejected by command gate"
	}
	writeWebAPIJSON(w, http.StatusOK, response)
}

// handleWebApproval 提交审批决议（§4.2.4 步骤 6）。
func handleWebApproval(w http.ResponseWriter, session *ChatSession, requestID string, allow bool) {
	if strings.TrimSpace(requestID) == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "request_id is required",
		})
		return
	}
	actor := chatWebSessionActor(session)
	if actor == nil {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "not_found",
			"reason": "session actor not available",
		})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := actor.ApproveTool(ctx, requestID, allow); err != nil {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "error",
			"reason": err.Error(),
		})
		return
	}
	// 双入口一致性：审批已被 web 端解决，唤醒 console 端可能挂起的优先级读取，
	// 使其通过哨兵错误跳过本次提示（见 chat_input_queue.go）。
	chatSignalPriorityResolvedElsewhere(session, runtimechat.EventApprovalRequested, requestID)
	writeWebAPIJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

// handleWebQuestionAnswer 提交提问回答（§4.2.4 步骤 6）。
func handleWebQuestionAnswer(w http.ResponseWriter, session *ChatSession, questionID, answer string) {
	if strings.TrimSpace(questionID) == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "question_id is required",
		})
		return
	}
	actor := chatWebSessionActor(session)
	if actor == nil {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "not_found",
			"reason": "session actor not available",
		})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// 先判定是否真的还有挂起提问：actor 侧对 PendingQuestion == nil 是幂等
	// no-op（handleAnswerQuestion 直接回 nil），若这里仍回 resolved，前端会
	// 关闭对话框并提示「已提交」，而答案从未进入模型上下文 —— 这正是
	// 「页面上提交了回答，但没有回传 LLM」的静默丢失路径。这里如实区分。
	if state := actor.State(); state == nil || state.PendingQuestion == nil {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "stale",
			"reason": "该提问已结束（已被回答或本轮已终止），回答未送达模型",
		})
		return
	} else if id := strings.TrimSpace(state.PendingQuestion.ID); id != "" && id != strings.TrimSpace(questionID) {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "stale",
			"reason": "挂起提问与提交的 question_id 不匹配，回答未送达模型",
		})
		return
	}
	if err := actor.AnswerQuestion(ctx, questionID, answer); err != nil {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "error",
			"reason": err.Error(),
		})
		return
	}
	// 双入口一致性：问题已被 web 端回答，唤醒 console 端可能挂起的优先级读取。
	chatSignalPriorityResolvedElsewhere(session, runtimechat.EventQuestionAsked, questionID)
	// 迟到的回答：该轮可能已被 drain 超时终结（EndRun 会 retire 该 turn 并清
	// runActive），但运行时仍会继续被挂起的工具调用。若不把该轮标记为「待恢
	// 复」，续跑事件会因 turn 不匹配/已退役被整段丢弃：模型续跑了，页面却毫无
	// 反应。见 chatRuntimeEventBridge.expectResumedTurnAfterAnswer。
	if bridge := session.RuntimeEventBridge; bridge != nil && !bridge.isRunActive() {
		bridge.expectResumedTurnAfterAnswer(questionID)
	}
	writeWebAPIJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

// ---------------------------------------------------------------------------
// GET /web/api/sessions — 会话列表（§4.2.8）
// ---------------------------------------------------------------------------

// chatWebSessionListItem 是 GET /web/api/sessions 响应的单个会话条目。
type chatWebSessionListItem struct {
	ID               string    `json:"id"`
	Title            string    `json:"title"`
	Summary          string    `json:"summary,omitempty"`
	MessageCount     *int      `json:"message_count"`
	MeshOnly         bool      `json:"mesh_only,omitempty"`
	Protocol         string    `json:"protocol,omitempty"`
	ProtocolMismatch bool      `json:"protocol_mismatch,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	Current          bool      `json:"current,omitempty"`

	// 以下为网格便捷视图（Web 子方案 §6.2，S11）：网格关闭时 session_state
	// 为 unknown、ownership 为 none、endpoint 恒为 null（前端据此回退旧视图）。
	SessionState  string                   `json:"session_state,omitempty"`
	Ownership     string                   `json:"ownership,omitempty"`
	ConflictCount int                      `json:"conflict_count,omitempty"`
	WorkspacePath string                   `json:"workspace_path,omitempty"`
	WorkspaceName string                   `json:"workspace_name,omitempty"`
	Endpoint      *chatWebSessionEndpoint  `json:"endpoint"`
	LastKnown     *chatWebSessionLastKnown `json:"last_known"`
}

// HandleChatWebAPISessions 返回历史会话列表（含当前会话，带 current 标记）。
//
// 响应结构：
//
//	{
//	  "sessions": [ {id,title,summary,message_count,created_at,updated_at,current,
//	                 session_state,ownership,conflict_count,
//	                 workspace_path,workspace_name,endpoint,last_known}, ... ],
//	  "current_session_id": "<当前会话 ID，无会话时为空>",
//	  "self": {node_id,mesh_root,workspace_path,workspace_name,counts} | null,
//	  "workspaces": [ {path,name,nodes,session_count,running_count}, ... ]
//	}
//
// 列表顺序按 sort 参数决定：
//   - ?sort=created_at（默认）→ 按 CreatedAt 降序，当前会话带 current 标记但不置顶
//   - ?sort=updated_at      → 按 UpdatedAt 降序
//
// 跨协议历史可见，但 protocol_mismatch 条目不能在当前进程恢复。
//
// 网格便捷视图（Web 子方案 §6.2，S11）：
//   - ?scope=all 额外并入 peers 发现的跨工作区会话（默认只列本进程清单）；
//   - session_state / ownership / endpoint / last_known 与 self / workspaces 全部
//     来自同一次 mesh.BuildView（与 /web/api/mesh/peers 同源，§0.2 纪律 2）；
//   - 网格关闭 / 根不可读时整体退化：self=null、endpoint=null、清单口径不变（MN1）。
func HandleChatWebAPISessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "error",
			"reason": "method not allowed",
		})
		return
	}

	requestStart := time.Now()
	index := buildChatWebMeshSessionIndex(mesh.Current())

	session := chatWebSession()
	if session == nil || session.SessionManager == nil {
		writeWebAPIJSONBody(w, r, http.StatusOK, chatWebSessionsResponse([]chatWebSessionListItem{}, "", index), "")
		return
	}

	currentID := currentRuntimeSessionID(session)
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	// 侧栏列表只读元数据：候选不再逐个完整 Get（历史反序列化会把单连接会话库
	// 排队到相互饿死）。标题/摘要缺失的少数行由 helper 按需回退一次完整加载。
	dbStart := time.Now()
	candidates, err := listChatWebSessionMetadata(
		r.Context(),
		session.SessionManager,
		session.SessionUserID,
		session.SessionFilter,
		currentID,
	)
	dbDur := time.Since(dbStart)
	if err != nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": err.Error(),
		})
		return
	}

	items := make([]chatWebSessionListItem, 0, len(candidates)+1)
	currentProtocol := session.Provider.GetProtocol()
	if current := session.RuntimeSession; current != nil {
		items = append(items, buildChatWebSessionListItem(current, true, currentProtocol))
	}
	for _, candidate := range candidates {
		items = append(items, buildChatWebSessionListItem(candidate, false, currentProtocol))
	}

	// ?scope=all 才并入 peers 发现的跨工作区会话（默认口径逐字不变）。
	if scope == "all" {
		seen := make(map[string]bool, len(items))
		for _, item := range items {
			seen[item.ID] = true
		}
		items = append(items, index.peerSessionItems(r.Context(), session, seen)...)
	}

	// 条件请求短路：指纹覆盖元数据行 + 当前会话 + 网格视图 + binding 文件状态，
	// 命中即返回 304 —— 这批请求不产生任何完整加载，也不做序列化。
	// 需要历史才能渲染预览的少数行（标题/摘要缺失）不参与指纹：它们的内容
	// 来自历史而不是元数据行，指纹无法证明其未变（补齐预览后自然消失，
	// 见 chatWebSessionPreviewReplacements 的调用方注释）。
	version := chatWebSessionsVersion(items, currentID, sortBy, scope, index)
	etag := webHTTPWeakETag("sessions", version)
	if !chatWebSessionsVersionCacheable(candidates) {
		etag = ""
	}
	if webHTTPETagMatches(r, etag) {
		webHTTPServerTiming(w,
			webHTTPTiming{Name: "sessions-db", Dur: dbDur},
			webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
		webHTTPWriteNotModified(w, etag)
		return
	}

	// 渲染阶段：只对元数据渲染不出预览的行回退一次完整加载。
	renderStart := time.Now()
	if replacements, dropped := chatWebSessionPreviewReplacements(session, candidates, currentID); len(replacements) > 0 || len(dropped) > 0 {
		compacted := items[:0]
		for _, item := range items {
			if dropped[item.ID] {
				continue
			}
			if replacement, ok := replacements[item.ID]; ok {
				item = replacement
			}
			compacted = append(compacted, item)
		}
		items = compacted
	}
	// 网格提示（ownership / session_state / endpoint / last_known）写回条目。
	index.decorate(items)

	// 解析排序参数，默认按创建时间降序。
	sortByUpdatedAt := sortBy == "updated_at"
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		lt, rt := left.CreatedAt, right.CreatedAt
		if sortByUpdatedAt {
			lt, rt = left.UpdatedAt, right.UpdatedAt
		}
		if !lt.Equal(rt) {
			return lt.After(rt)
		}
		return strings.TrimSpace(left.ID) < strings.TrimSpace(right.ID)
	})
	renderDur := time.Since(renderStart)

	// 微缓存 + 单飞：TTL 窗口内多 tab / 多事件的重复请求合并成一次构建。
	payload := chatWebSessionsResponse(items, currentID, index)
	body, _, err := chatWebSessionsCache.get(version, func() ([]byte, error) {
		return marshalWebAPIJSON(payload)
	})
	if err != nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": err.Error(),
		})
		return
	}
	webHTTPServerTiming(w,
		webHTTPTiming{Name: "sessions-db", Dur: dbDur},
		webHTTPTiming{Name: "sessions-render", Dur: renderDur},
		webHTTPTiming{Name: "total", Dur: time.Since(requestStart)})
	webHTTPWriteBody(w, r, webAPIJSONContentType, body, etag)
}

// buildChatWebSessionListItem 从 runtimechat.Session 构建列表条目。
// 标题为空时回退为 "(untitled)"，保持列表可扫描。
func buildChatWebSessionListItem(s *runtimechat.Session, current bool, currentProtocol string) chatWebSessionListItem {
	item := chatWebSessionListItem{
		ID:       s.ID,
		Current:  current,
		Protocol: runtimeSessionContextString(s, chatRuntimeContextProtocol),
	}
	if current && currentProtocol != "" {
		item.Protocol = currentProtocol
	}
	item.ProtocolMismatch = chatSessionProtocolsDiffer(item.Protocol, currentProtocol)
	if preview := s.BuildPreview(); preview != nil {
		item.Title = strings.TrimSpace(preview.Title)
		item.Summary = strings.TrimSpace(preview.Summary)
		item.MessageCount = &preview.MessageCount
		item.CreatedAt = preview.CreatedAt
		// updated_at is the sidebar's activity sort key. Use the message-derived
		// activity time so idle sweeps and metadata syncs cannot reorder it.
		item.UpdatedAt = preview.ActivityAt()
	}
	if item.Title == "" {
		item.Title = "(untitled)"
	}
	item.WorkspacePath = chatWebSessionWorkspacePath(s)
	if item.WorkspacePath != "" {
		item.WorkspaceName = chatWebWorkspaceName(item.WorkspacePath)
	}
	return item
}

// loadChatWebSessionCandidateForPreview 把候选元数据行补全到可渲染预览：
//
//   - 元数据已带标题与摘要（PreviewNeedsHistory=false）→ 原样返回，零额外读取；
//   - 否则回退一次完整 Get（含历史），并沿用旧的「必须有对话」判定，保证这些
//     少数行的标题/摘要与旧的逐候选加载行为逐字一致（真实库中该比例 <3%）。
//
// 返回 nil 表示该候选应被跳过（完整加载失败或没有真实对话）。
func loadChatWebSessionCandidateForPreview(session *ChatSession, candidate *runtimechat.Session, currentID string) *runtimechat.Session {
	if candidate == nil {
		return nil
	}
	if !candidate.PreviewNeedsHistory() {
		return candidate
	}
	if session == nil || session.SessionManager == nil {
		return candidate
	}
	loaded, err := session.SessionManager.Get(context.Background(), candidate.ID)
	if err != nil || shouldSkipRuntimeResumeSession(loaded, currentID, true) {
		return nil
	}
	return loaded
}

// chatWebSessionsVersionCacheable 报告这批候选能否用元数据指纹做条件请求短路。
// 只要有候选的预览需要历史（标题/摘要缺失），指纹就不足以证明响应内容未变
// —— 这些行的显示值来自历史而不是元数据列，因此整批退回无条件请求。
func chatWebSessionsVersionCacheable(candidates []*runtimechat.Session) bool {
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		if candidate.PreviewNeedsHistory() {
			return false
		}
	}
	return true
}

// chatWebSessionPreviewReplacements 对「元数据渲染不出预览」的少数行回退一次
// 完整加载，返回 {会话 ID → 渲染条目} 与应剔除的会话集合（加载失败 / 没有真实
// 对话）。调用方在条件请求短路之后、序列化之前调用：命中 304 的请求不产生
// 任何完整加载（真实库 top100 中这类行 <3%，补齐持久化预览后归零，见
// Session.PreviewNeedsHistory 的注释）。
func chatWebSessionPreviewReplacements(session *ChatSession, candidates []*runtimechat.Session, currentID string) (map[string]chatWebSessionListItem, map[string]bool) {
	replacements := map[string]chatWebSessionListItem{}
	dropped := map[string]bool{}
	for _, candidate := range candidates {
		if candidate == nil || !candidate.PreviewNeedsHistory() {
			continue
		}
		loaded := loadChatWebSessionCandidateForPreview(session, candidate, currentID)
		if loaded == nil {
			dropped[candidate.ID] = true
			continue
		}
		// 懒修复：把本次渲染用到的派生预览写回元数据行，使这一行以后不再需要
		// 完整加载。失败只影响下次是否再加载一次，绝不影响本次响应。
		if session.SessionManager != nil {
			_ = session.SessionManager.PersistPreviewMetadata(context.Background(), loaded)
		}
		replacements[candidate.ID] = buildChatWebSessionListItem(loaded, false, session.Provider.GetProtocol())
	}
	return replacements, dropped
}

// ---------------------------------------------------------------------------
// POST /web/api/sessions/new — 新建会话（§4.2.8）
// ---------------------------------------------------------------------------

// HandleChatWebAPISessionsNew 将 "/new" 注入输入队列，由主循环安全地
// 结束当前会话并创建全新运行时会话。
//
// 与 resume 共用同一机制（输入队列 + wakeComposerRead），保证会话状态
// 只被主循环单写者修改，避免与正在运行的 turn 竞态。注入成功后 SSE 会
// 继续投递 session_end/session_start/screen_refresh，前端据此刷新屏幕；
// 会话列表通过 current_session_id 变化轮询感知完成时机。
func HandleChatWebAPISessionsNew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "error",
			"reason": "method not allowed",
		})
		return
	}
	// 写路径立即失效列表微缓存：新建/切换后的第一次刷新必须看到新状态。
	chatWebSessionsCache.invalidate()

	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "no active chat session",
		})
		return
	}

	queue := ensureChatBufferedInputQueue(session)
	if queue == nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "input queue unavailable",
		})
		return
	}
	result := queue.routeInputText("/new")
	switch {
	case result.queued():
		session.wakeComposerRead()
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "queued",
		})
	case result.rejected():
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "rejected",
			"reason": "input rejected by command gate",
		})
	default:
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "queued",
		})
	}
}

// ---------------------------------------------------------------------------
// POST /web/api/sessions/resume — 恢复历史会话（§4.2.9）
// ---------------------------------------------------------------------------

// chatWebSessionsResumeRequest 是 POST /web/api/sessions/resume 的请求体。
type chatWebSessionsResumeRequest struct {
	SessionID string `json:"session_id"`
	// Force 跳过网格归属检查（§6.3）：用户在前端确认「仍在本进程切换」时置真。
	Force bool `json:"force"`
	// Takeover 显式回收目标会话的租约后再切换（§4.4 / §6.3，S15）：用户在前端
	// 二次确认「接管并切换」时置真。只在 running_elsewhere 分支生效，conflict
	// 仍然拒绝（§5.7）。
	Takeover bool `json:"takeover"`
}

// HandleChatWebAPISessionsResume 将 "/resume <session-id>" 注入输入队列，
// 由主循环安全地执行会话切换。
//
// 与 POST /web/api/input 的 prompt 注入共用同一机制（输入队列 +
// wakeComposerRead），保证会话状态只被主循环单写者修改，避免 HTTP
// goroutine 与正在运行的 turn 竞态。注入只是排队，切换由主循环稍后执行：
// 该过程不产生 turn，运行时不会发布 session_end/session_start，前端感知
// 「切换完成」依赖 SSE handler 合成的 session_switched（P2 ④，见
// chatWebSessionWatchInterval）；事件到达前不要依赖任何“已切换”状态。
//
// 网格归属（Web 子方案 §6.3，S11）：请求体可带 force=true 跳过检查。
// 未带 force 且目标会话正被另一个活节点服务时返回 status=running_elsewhere
// （附 node_id / endpoint / web_url / workspace），被 ≥2 个活节点声称时返回
// status=conflict（附节点清单）；两者都不注入队列。网格关闭 / 不可读时不检查
// （旧语义，MN1）。
func HandleChatWebAPISessionsResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "error",
			"reason": "method not allowed",
		})
		return
	}
	// 写路径立即失效列表微缓存：切换后的第一次刷新必须看到新状态。
	chatWebSessionsCache.invalidate()

	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "no active chat session",
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "read body: " + err.Error(),
		})
		return
	}

	var req chatWebSessionsResumeRequest
	if jsonErr := json.Unmarshal(body, &req); jsonErr != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "invalid JSON: " + jsonErr.Error(),
		})
		return
	}
	targetID := strings.TrimSpace(req.SessionID)
	if targetID == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "session_id is required",
		})
		return
	}

	// 校验目标会话存在且属于当前用户，避免注入无效命令。
	manager := session.SessionManager
	if manager == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "session manager unavailable",
		})
		return
	}
	// 目标校验只需要存在性 + 归属，走元数据单行读取：完整 Get 会为一次校验
	// 反序列化整段历史（大会话上足以让切换本身明显变慢）。
	target, err := manager.GetMetadata(context.Background(), targetID)
	if err != nil {
		writeWebAPIJSON(w, http.StatusNotFound, map[string]string{
			"status": "error",
			"reason": "session not found",
		})
		return
	}
	if target.UserID != session.SessionUserID {
		writeWebAPIJSON(w, http.StatusForbidden, map[string]string{
			"status": "error",
			"reason": "session belongs to another user",
		})
		return
	}
	if currentID := currentRuntimeSessionID(session); currentID != "" && strings.EqualFold(currentID, targetID) {
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status":     "already_current",
			"session_id": targetID,
		})
		return
	}

	if err := ensureRuntimeSessionCompatible(session, target); err != nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "protocol_mismatch",
			"reason": err.Error(),
		})
		return
	}

	// 归属前置检查：拦下「另一个活节点正在服务该会话」与「多节点冲突」两种
	// 情况，避免两个进程同时写同一会话（§6.5）。takeover=true 时把
	// running_elsewhere 留到队列接受后再回收租约（§4.4）：注入被拒时不会
	// 已经抢走别人的租约。
	takeoverCandidate := false
	if !req.Force {
		if _, payload := chatWebResumeMeshGuard(targetID); payload != nil {
			if !req.Takeover || payload["status"] != "running_elsewhere" {
				writeWebAPIJSON(w, http.StatusOK, payload)
				return
			}
			takeoverCandidate = true
		}
	}

	queue := ensureChatBufferedInputQueue(session)
	if queue == nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "input queue unavailable",
		})
		return
	}
	takenOver := mesh.SessionTakeoverStatus{}
	if takeoverCandidate {
		takenOver = chatWebTakeoverSession(targetID)
		if !takenOver.OK {
			// 接管失败：不注入 /resume（旧语义 = 不切换），也不上报 5xx。
			writeWebAPIJSON(w, http.StatusOK, map[string]any{
				"status":     "takeover_failed",
				"session_id": targetID,
				"reason":     takenOver.Reason,
				"held_by":    takenOver.PreviousOwnerNodeID,
			})
			return
		}
	}
	result := queue.routeInputText("/resume " + targetID)
	status := "queued"
	if takenOver.OK {
		status = "taken_over"
	}
	switch {
	case result.queued():
		session.wakeComposerRead()
		writeWebAPIJSON(w, http.StatusOK, chatWebObligationIDsdPayload(status, targetID, takenOver))
	case result.rejected():
		reason := "input rejected by command gate"
		if takenOver.OK {
			// 租约已回收但注入被拒：明确告知可重试，避免误以为已经切换。
			reason += "（租约已回收；重试 resume 即可完成切换）"
		}
		writeWebAPIJSON(w, http.StatusOK, map[string]string{
			"status": "rejected",
			"reason": reason,
		})
	default:
		writeWebAPIJSON(w, http.StatusOK, chatWebObligationIDsdPayload(status, targetID, takenOver))
	}
}

// chatWebObligationIDsdPayload 是 resume 已入队（或已接管并入队）的响应体。
func chatWebObligationIDsdPayload(status, targetID string, takenOver mesh.SessionTakeoverStatus) map[string]any {
	payload := map[string]any{
		"status":     status,
		"session_id": targetID,
	}
	if takenOver.OK && strings.TrimSpace(takenOver.PreviousOwnerNodeID) != "" {
		payload["previous_owner_node_id"] = takenOver.PreviousOwnerNodeID
	}
	return payload
}

// ---------------------------------------------------------------------------
// POST /web/api/sessions/delete — 删除历史会话（§3.5）
// ---------------------------------------------------------------------------

// chatWebSessionsDeleteRequest 是 POST /web/api/sessions/delete 的请求体。
type chatWebSessionsDeleteRequest struct {
	SessionID string `json:"session_id"`
}

// HandleChatWebAPISessionsDelete 删除一个非当前历史会话。
//
// 安全约束与 resume 一致：会话必须存在且属于当前用户；当前活动会话
// 不可删除（主循环持有其引用，删除会导致会话状态与列表不一致）。
// 删除成功只影响存储层与会话列表，SSE 流不受影响。
func HandleChatWebAPISessionsDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "error",
			"reason": "method not allowed",
		})
		return
	}
	// 写路径立即失效列表微缓存：删除后的第一次刷新必须看到新状态。
	chatWebSessionsCache.invalidate()

	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "no active chat session",
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "read body: " + err.Error(),
		})
		return
	}

	var req chatWebSessionsDeleteRequest
	if jsonErr := json.Unmarshal(body, &req); jsonErr != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "invalid JSON: " + jsonErr.Error(),
		})
		return
	}
	targetID := strings.TrimSpace(req.SessionID)
	if targetID == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "session_id is required",
		})
		return
	}

	manager := session.SessionManager
	if manager == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "session manager unavailable",
		})
		return
	}
	if currentID := currentRuntimeSessionID(session); currentID != "" && strings.EqualFold(currentID, targetID) {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "cannot delete current session",
		})
		return
	}
	if len(buildChatWebMeshSessionIndex(mesh.Current()).claimants[targetID]) > 0 {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "cannot delete a running session",
		})
		return
	}
	target, err := loadSessionMetadataBestEffort(r.Context(), manager.GetStorage(), targetID)
	switch {
	case errors.Is(err, runtimechat.ErrSessionNotFound):
		writeWebAPIJSON(w, http.StatusNotFound, map[string]string{
			"status": "error",
			"reason": "session not found",
		})
		return
	case errors.Is(err, runtimechat.ErrSessionExpired):
		writeWebAPIJSON(w, http.StatusGone, map[string]string{
			"status": "error",
			"reason": "session expired",
		})
		return
	case err != nil || target == nil:
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "failed to read session metadata",
		})
		return
	case target.UserID != session.SessionUserID:
		writeWebAPIJSON(w, http.StatusForbidden, map[string]string{
			"status": "error",
			"reason": "session belongs to another user",
		})
		return
	case target.IsExpired():
		writeWebAPIJSON(w, http.StatusGone, map[string]string{
			"status": "error",
			"reason": "session expired",
		})
		return
	}

	// Mailbox cleanup is a deletion admission check.  Do it before removing
	// the durable session row so a pending required result is never orphaned
	// behind an already-deleted parent.  PurgeSession is re-checked under the
	// store's lock/transaction and returns ErrPurgeBlocked when evidence is
	// incomplete.
	if host := session.LocalRuntimeHost; host != nil {
		if store, ok := host.AgentMailbox.(agentmailbox.MaintenanceStore); ok && store != nil {
			if purgeErr := store.PurgeSession(r.Context(), targetID); purgeErr != nil {
				writeWebAPIJSON(w, http.StatusConflict, map[string]string{
					"status": "error",
					"reason": "mailbox purge blocked: " + purgeErr.Error(),
				})
				return
			}
		}
	}
	if err := manager.Delete(r.Context(), targetID); err != nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "delete failed: " + err.Error(),
		})
		return
	}

	writeWebAPIJSON(w, http.StatusOK, map[string]string{
		"status":     "ok",
		"session_id": targetID,
	})
}

// ---------------------------------------------------------------------------
// POST /web/api/sessions/rename — 重命名会话（§3.5）
// ---------------------------------------------------------------------------

// chatWebSessionsRenameRequest 是 POST /web/api/sessions/rename 的请求体。
type chatWebSessionsRenameRequest struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
}

// chatWebSessionTitleMaxRunes 是会话标题允许的最大字符数（按 rune 计）。
const chatWebSessionTitleMaxRunes = 100

// HandleChatWebAPISessionsRename 重命名一个会话。
//
// 通过 manager.SetTitle 持久化到存储层；若目标是当前活动会话，同时更新
// 内存中 RuntimeSession 的 Metadata，保证列表与屏幕状态一致（主循环
// 单写者原则下，这里只改元数据标题，不触碰对话内容）。
func HandleChatWebAPISessionsRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"status": "error",
			"reason": "method not allowed",
		})
		return
	}
	// 写路径立即失效列表微缓存：改名后的第一次刷新必须看到新标题。
	chatWebSessionsCache.invalidate()

	session := chatWebSession()
	if session == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "no active chat session",
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "read body: " + err.Error(),
		})
		return
	}

	var req chatWebSessionsRenameRequest
	if jsonErr := json.Unmarshal(body, &req); jsonErr != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "invalid JSON: " + jsonErr.Error(),
		})
		return
	}
	targetID := strings.TrimSpace(req.SessionID)
	if targetID == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "session_id is required",
		})
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "title is required",
		})
		return
	}
	if utf8.RuneCountInString(title) > chatWebSessionTitleMaxRunes {
		writeWebAPIJSON(w, http.StatusBadRequest, map[string]string{
			"status": "rejected",
			"reason": "title too long (max 100 characters)",
		})
		return
	}

	manager := session.SessionManager
	if manager == nil {
		writeWebAPIJSON(w, http.StatusConflict, map[string]string{
			"status": "error",
			"reason": "session manager unavailable",
		})
		return
	}
	target, err := manager.Get(context.Background(), targetID)
	if err != nil {
		writeWebAPIJSON(w, http.StatusNotFound, map[string]string{
			"status": "error",
			"reason": "session not found",
		})
		return
	}
	if target.UserID != session.SessionUserID {
		writeWebAPIJSON(w, http.StatusForbidden, map[string]string{
			"status": "error",
			"reason": "session belongs to another user",
		})
		return
	}

	if err := manager.SetTitle(context.Background(), targetID, title); err != nil {
		writeWebAPIJSON(w, http.StatusInternalServerError, map[string]string{
			"status": "error",
			"reason": "rename failed: " + err.Error(),
		})
		return
	}

	// 当前会话：同步内存中的 RuntimeSession 元数据标题。
	if currentID := currentRuntimeSessionID(session); currentID != "" &&
		strings.EqualFold(currentID, targetID) && session.RuntimeSession != nil {
		session.RuntimeSession.Metadata.Title = title
	}

	writeWebAPIJSON(w, http.StatusOK, map[string]string{
		"status":     "ok",
		"session_id": targetID,
		"title":      title,
	})
}

// ---------------------------------------------------------------------------
// SSE 事件 schema 文档（§4.2.5）
// ---------------------------------------------------------------------------

// webSSEFieldSpec 描述一个 SSE data 字段。
type webSSEFieldSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

// webSSEEventSpec 描述一个 SSE 事件定义。
type webSSEEventSpec struct {
	Event       string            `json:"event"`
	Description string            `json:"description"`
	SourceEvent string            `json:"source_event"`
	Fields      []webSSEFieldSpec `json:"fields"`
	Example     string            `json:"example"`
}

// chatWebSSESchema 返回静态事件类型文档（与 §5.1 映射表保持同步）。
func chatWebSSESchema() []webSSEEventSpec {
	specs := []webSSEEventSpec{
		{
			Event:       "connected",
			Description: "连接建立时的初始状态同步",
			SourceEvent: "",
			Fields: []webSSEFieldSpec{
				{Name: "session_active", Type: "boolean", Description: "是否存在活动会话"},
				{Name: "session_id", Type: "string", Description: "活动会话 ID"},
				{Name: "session_busy", Type: "boolean", Description: "会话是否忙碌"},
				{Name: "turn_id", Type: "string", Description: "当前 turn 标识"},
				{Name: "last_sequence", Type: "integer", Description: "连接内已确认的最后序列号"},
				{Name: "server_version", Type: "string", Description: "服务端版本"},
				{Name: "pending_approval", Type: "object", Description: "可选的待处理审批请求"},
				{Name: "pending_question", Type: "object", Description: "可选的待处理提问"},
			},
			Example: `{"session_active":true,"session_id":"sess_abc","session_busy":false,"last_sequence":0,"server_version":"aicli/1.0.0"}`,
		},
		{
			Event:       "heartbeat",
			Description: "无事件超过 30s 时发送，保持连接存活并通知序列号状态",
			SourceEvent: "",
			Fields: []webSSEFieldSpec{
				{Name: "timestamp", Type: "string (RFC3339)", Description: "心跳时间"},
			},
			Example: `{"timestamp":"2026-09-01T12:00:30Z"}`,
		},
		{
			Event:       "screen_refresh",
			Description: "屏幕内容已变化，前端应重新拉取 /web/api/screen",
			SourceEvent: "",
			Fields: []webSSEFieldSpec{
				{Name: "reason", Type: "string", Description: "触发原因（turn_end/session_end 等）"},
			},
			Example: `{"reason":"turn_end"}`,
		},
		{
			Event:       "session_switched",
			Description: "当前会话已切换（/resume、/new、/load）：服务端按会话身份变化合成，前端据此重拉会话列表与屏幕",
			SourceEvent: "",
			Fields: []webSSEFieldSpec{
				{Name: "session_id", Type: "string", Description: "切换后的会话 ID"},
				{Name: "previous_session_id", Type: "string", Description: "切换前的会话 ID（进程内首次切换时可能为空）"},
			},
			Example: `{"session_id":"sess_new","previous_session_id":"sess_old"}`,
		},
		{
			Event:       "error",
			Description: "订阅或处理异常",
			SourceEvent: "",
			Fields: []webSSEFieldSpec{
				{Name: "code", Type: "string", Description: "错误码"},
				{Name: "message", Type: "string", Description: "错误信息"},
				{Name: "turn_id", Type: "string", Description: "当前 turn 标识"},
			},
			Example: `{"code":"subscribe_failed","message":"event bus unavailable","turn_id":"turn_abc"}`,
		},
	}

	for _, m := range chatWebSSEMappings {
		specs = append(specs, webSSEEventSpec{
			Event:       m.SSEEvent,
			Description: m.Desc,
			SourceEvent: m.BusEvent,
			Fields:      chatWebSSEFieldsFor(m.BusEvent),
			Example:     chatWebSSEExampleFor(m.BusEvent),
		})
	}
	return specs
}

// chatWebSSEFieldsFor 返回指定 EventBus 事件的 data 字段定义。
func chatWebSSEFieldsFor(busEvent string) []webSSEFieldSpec {
	fields := []webSSEFieldSpec{
		{Name: "session_id", Type: "string", Description: "会话 ID"},
		{Name: "turn_id", Type: "string", Description: "当前 turn 标识"},
	}
	switch busEvent {
	case runtimechat.EventLLMRequestStarted:
		fields = append(fields,
			webSSEFieldSpec{Name: "request_id", Type: "string", Description: "LLM 请求标识"},
			webSSEFieldSpec{Name: "model", Type: "string", Description: "使用的模型名称"},
			webSSEFieldSpec{Name: "timestamp", Type: "string (RFC3339)", Description: "事件时间戳"},
		)
	case runtimechat.EventAssistantDelta:
		fields = append(fields,
			webSSEFieldSpec{Name: "stream_id", Type: "string", Description: "流式块标识"},
			webSSEFieldSpec{Name: "sequence", Type: "integer", Description: "流内序号"},
			webSSEFieldSpec{Name: "text", Type: "string", Description: "文本增量"},
		)
	case runtimechat.EventAssistantReasoningDelta, runtimechat.EventAssistantReasoning:
		fields = append(fields,
			webSSEFieldSpec{Name: "stream_id", Type: "string", Description: "流式块标识"},
			webSSEFieldSpec{Name: "sequence", Type: "integer", Description: "流内序号"},
			webSSEFieldSpec{Name: "content", Type: "string", Description: "推理增量内容"},
		)
	case runtimechat.EventLLMRequestFinished:
		fields = append(fields,
			webSSEFieldSpec{Name: "request_id", Type: "string", Description: "LLM 请求标识"},
			webSSEFieldSpec{Name: "finish_reason", Type: "string", Description: "结束原因"},
			webSSEFieldSpec{Name: "usage", Type: "object", Description: "token 用量"},
		)
	case runtimechat.EventToolStarted:
		fields = append(fields,
			webSSEFieldSpec{Name: "tool_name", Type: "string", Description: "工具名称"},
			webSSEFieldSpec{Name: "tool_call_id", Type: "string", Description: "工具调用标识"},
			webSSEFieldSpec{Name: "arguments", Type: "object", Description: "工具参数"},
		)
	case runtimechat.EventToolFinished:
		fields = append(fields,
			webSSEFieldSpec{Name: "tool_name", Type: "string", Description: "工具名称"},
			webSSEFieldSpec{Name: "tool_call_id", Type: "string", Description: "工具调用标识"},
			webSSEFieldSpec{Name: "result_summary", Type: "string", Description: "结果摘要"},
			webSSEFieldSpec{Name: "todo_snapshot", Type: "object", Description: "任务列表全量快照（仅 todos 工具带；items:[{content,status,active_form}] + session_id/goal_id）"},
		)
	case runtimechat.EventApprovalRequested:
		fields = append(fields,
			webSSEFieldSpec{Name: "request_id", Type: "string", Description: "审批请求标识"},
			webSSEFieldSpec{Name: "tool_name", Type: "string", Description: "工具名称"},
			webSSEFieldSpec{Name: "prompt", Type: "string", Description: "审批提示"},
		)
	case runtimechat.EventApprovalResolved:
		fields = append(fields,
			webSSEFieldSpec{Name: "request_id", Type: "string", Description: "审批请求标识"},
			webSSEFieldSpec{Name: "allowed", Type: "boolean", Description: "是否允许"},
		)
	case runtimechat.EventQuestionAsked:
		fields = append(fields,
			webSSEFieldSpec{Name: "question_id", Type: "string", Description: "提问标识"},
			webSSEFieldSpec{Name: "prompt", Type: "string", Description: "提问内容"},
			webSSEFieldSpec{Name: "suggestions", Type: "array", Description: "建议答案"},
		)
	case runtimechat.EventQuestionAnswered:
		fields = append(fields,
			webSSEFieldSpec{Name: "question_id", Type: "string", Description: "提问标识"},
			webSSEFieldSpec{Name: "answer", Type: "string", Description: "用户回答"},
		)
	case runtimechat.EventCheckpointCreated:
		fields = append(fields,
			webSSEFieldSpec{Name: "checkpoint_id", Type: "string", Description: "checkpoint 标识"},
		)
	case chatWebModelSelectionChangedBusEvent:
		fields = append(fields,
			webSSEFieldSpec{Name: "provider", Type: "string", Description: "切换后的 provider 名"},
			webSSEFieldSpec{Name: "model", Type: "string", Description: "切换后的模型名"},
			webSSEFieldSpec{Name: "reasoning_effort", Type: "string", Description: "切换后的 reasoning_effort（可为空表示默认）"},
			webSSEFieldSpec{Name: "base_url", Type: "string", Description: "切换后的 baseURL"},
		)
	case cacheanalytics.EventCacheRequestFinished:
		fields = append(fields,
			webSSEFieldSpec{Name: "llm_request_id", Type: "string", Description: "LLM 请求标识"},
			webSSEFieldSpec{Name: "step", Type: "integer", Description: "turn 内步序"},
			webSSEFieldSpec{Name: "provider", Type: "string", Description: "provider 名"},
			webSSEFieldSpec{Name: "model", Type: "string", Description: "模型名"},
			webSSEFieldSpec{Name: "status", Type: "string", Description: "请求终态（success/error）"},
			webSSEFieldSpec{Name: "cache_status", Type: "string", Description: "缓存状态（hit/write/confirmed_miss/reported_zero/not_reported/error）"},
			webSSEFieldSpec{Name: "cache_hit_ratio", Type: "number", Description: "缓存命中率（未上报时缺省）"},
			webSSEFieldSpec{Name: "cache_write_ratio", Type: "number", Description: "缓存写入率（未上报时缺省）"},
			webSSEFieldSpec{Name: "duration_ms", Type: "integer", Description: "请求耗时（毫秒）"},
			webSSEFieldSpec{Name: "error_category", Type: "string", Description: "错误归类（仅 error 终态）"},
			webSSEFieldSpec{Name: "user_message_id", Type: "string", Description: "触发用户消息 ID"},
			webSSEFieldSpec{Name: "assistant_message_id", Type: "string", Description: "产出助手消息 ID"},
			webSSEFieldSpec{Name: "correlation_source", Type: "string", Description: "消息关联来源（event/history_inferred）"},
			webSSEFieldSpec{Name: "usage", Type: "object", Description: "归一化 usage（与 /web/api/cache 契约一致）"},
		)
	}
	return fields
}

// chatWebSSEExampleFor 返回指定 EventBus 事件的 data 示例。
func chatWebSSEExampleFor(busEvent string) string {
	switch busEvent {
	case runtimechat.EventLLMRequestStarted:
		return `{"turn_id":"turn_abc","request_id":"req_123","model":"gpt-4","timestamp":"2026-09-01T12:00:00Z"}`
	case runtimechat.EventAssistantDelta:
		return `{"turn_id":"turn_abc","stream_id":"s1","sequence":1,"text":"你好"}`
	case runtimechat.EventAssistantReasoningDelta, runtimechat.EventAssistantReasoning:
		return `{"turn_id":"turn_abc","stream_id":"s1","sequence":1,"content":"思考中","text":"思考中","mode":"summary"}`
	case runtimechat.EventLLMRequestFinished:
		return `{"turn_id":"turn_abc","request_id":"req_123","finish_reason":"stop","usage":{"input_tokens":10,"output_tokens":20}}`
	case runtimechat.EventToolStarted:
		return `{"turn_id":"turn_abc","tool_name":"grep","tool_call_id":"call_1","arguments":{"pattern":"foo"}}`
	case runtimechat.EventToolFinished:
		return `{"turn_id":"turn_abc","tool_name":"grep","tool_call_id":"call_1","result_summary":"3 matches"}`
	case runtimechat.EventApprovalRequested:
		return `{"turn_id":"turn_abc","request_id":"req_1","tool_name":"bash","prompt":"允许执行?"}`
	case runtimechat.EventApprovalResolved:
		return `{"turn_id":"turn_abc","request_id":"req_1","allowed":true}`
	case runtimechat.EventQuestionAsked:
		return `{"turn_id":"turn_abc","question_id":"q_1","prompt":"继续吗?","suggestions":["yes","no"]}`
	case runtimechat.EventQuestionAnswered:
		return `{"turn_id":"turn_abc","question_id":"q_1","answer":"yes"}`
	case runtimechat.EventCheckpointCreated:
		return `{"turn_id":"turn_abc","checkpoint_id":"cp_1"}`
	case chatWebModelSelectionChangedBusEvent:
		return `{"provider":"beta","model":"beta-model","reasoning_effort":"medium","base_url":"https://beta.example.com/v1"}`
	case cacheanalytics.EventCacheRequestFinished:
		return `{"llm_request_id":"req_123","turn_id":"turn_abc","step":2,"provider":"beta","model":"beta-model","status":"success","cache_status":"hit","cache_hit_ratio":0.85,"duration_ms":1230,"assistant_message_id":"msg_a1","usage":{"prompt_tokens":1000,"cache_read_tokens":850,"cache_read_reported":true}}`
	default:
		return `{"turn_id":"turn_abc"}`
	}
}

// HandleChatWebPage 定义于 web_page.go（go:embed 嵌入 web/index.html）。
