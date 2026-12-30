package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// TestRenderLayer_TextParity_LiveUserInputBlocks 固化切片 10 的核心等价：
// 用户输入经 coordinator live 提交点注入统一渲染数据面后，旧路径完整块
// 序列与 Scene cell 序列对用户块也一一对应（此前仅事件流覆盖的块成立）。
//
// 会话序列：U1 → turn-1（你好）→ U2 → turn-2（世界），与真实运行时一致
// （用户输入与 turn 事件流交错进入数据面）。探针逐块对照全部 matched
// （4 块 = 2 user + 2 assistant），且 Scene 快照 RenderText 与旧路径输出
// 全量一致（含 gap 空行位置）。
func TestRenderLayer_TextParity_LiveUserInputBlocks(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	ui.SetTheme(ui.ThemeAuto)

	session := &ChatSession{}
	bridge := newChatRuntimeEventBridge(session)
	session.RuntimeEventBridge = bridge

	// 交错注入：用户输入（经 coordinator live 提交点）与 turn 事件流
	// 按真实顺序进入数据面——用户提交 → turn-1 事件 → 用户提交 →
	// turn-2 事件。
	evs := renderParityTwoTurnEvents()
	coord := newTestChatInteractionCoordinator(t, session)
	var out bytes.Buffer
	coord.SetWriter(&out)
	coord.RenderSubmittedUserInput("U1")
	for _, ev := range evs[:5] {
		bridge.encodeRenderModelEvent(ev) // turn-1：你好
	}
	coord.RenderAssistant("你好")
	// prompt 重绘的 gap 消费（与切片 7 同款：U2 前的空行来自此处）。
	coord.writePromptGapLocked()
	coord.RenderSubmittedUserInput("U2")
	for _, ev := range evs[5:] {
		bridge.encodeRenderModelEvent(ev) // turn-2：世界
	}
	coord.RenderAssistant("世界")

	// 探针：4 个完整块全部 matched。
	blocks, matched, missed, lastErr := bridge.textParityStats()
	if blocks != 4 || matched != 4 || missed != 0 {
		t.Fatalf("parity: blocks=%d matched=%d missed=%d last=%q\nlegacy out=%q",
			blocks, matched, missed, lastErr, out.String())
	}

	// 全量对照：Scene 快照 RenderText == 旧路径输出（含 gap 空行）。
	// 样式归一化与探针一致：user cell 行在旧路径带 "> " 前缀（RenderText
	// 只投影语义内容，样式属于 presenter 层）。
	legacyLines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	snap := bridge.sceneSnapshot()
	want := scene.RenderText(snap.Cells, snap.Revision)
	if len(legacyLines) != len(want) {
		t.Fatalf("lines: legacy=%d (%q) scene=%d (%q)", len(legacyLines), legacyLines, len(want), want)
	}
	layoutRows := scene.LayoutTranscript(snap.Cells, snap.Revision)
	userRow := make(map[int]bool)
	userCell := make(map[scene.CellID]bool)
	for _, c := range snap.Cells {
		if c != nil && c.Kind == scene.KindUser {
			userCell[c.ID] = true
		}
	}
	for _, row := range layoutRows {
		if userCell[row.CellID] {
			userRow[row.Index] = true
		}
	}
	for i := range legacyLines {
		legacy := legacyLines[i]
		if userRow[i] {
			legacy = strings.TrimPrefix(legacy, "> ")
		}
		if legacy != want[i] {
			t.Fatalf("line %d: legacy=%q scene=%q", i, legacyLines[i], want[i])
		}
	}
	// gap 位置逐项一致（LayoutTranscript 规则表 vs 旧路径空行）。
	rows := scene.LayoutTranscript(snap.Cells, snap.Revision)
	var newGaps []int
	for i, row := range rows {
		if row.Gap > 0 {
			newGaps = append(newGaps, i)
		}
	}
	legacyGaps := blankLinePositions(legacyLines)
	if len(legacyGaps) != len(newGaps) {
		t.Fatalf("gap count: legacy=%v layout=%v", legacyGaps, newGaps)
	}
	for i := range legacyGaps {
		if legacyGaps[i] != newGaps[i] {
			t.Fatalf("gap position %d: legacy=%d layout=%d", i, legacyGaps[i], newGaps[i])
		}
	}
}

// TestRenderLayer_Scene_ReplayRestoresUserInput 固化切片 10 的日志闭环：
// 用户输入与事件交错落同一事件日志，新 bridge 重放后 Scene 与实时路径
// 等价（cell 顺序/kinds/RenderText 一致）。
func TestRenderLayer_Scene_ReplayRestoresUserInput(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "runtime-events.jsonl")

	bridge1 := newChatRuntimeEventBridge(&ChatSession{})
	bridge1.eventLogPathOverride = logPath
	evs := renderParityTwoTurnEvents()
	bridge1.submitUserInput("U1")
	for _, ev := range evs[:5] {
		bridge1.encodeRenderModelEvent(ev)
	}
	bridge1.submitUserInput("U2")
	for _, ev := range evs[5:] {
		bridge1.encodeRenderModelEvent(ev)
	}

	path, count, replayed, failures := bridge1.eventLogStats()
	if path != logPath || count != 11 || replayed != 0 || failures != 0 {
		t.Fatalf("stats after write: path=%q count=%d replayed=%d failures=%d", path, count, replayed, failures)
	}
	chatEventLogFlush()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read event log: %v", err)
	}
	if lines := len(strings.Split(strings.TrimSpace(string(raw)), "\n")); lines != 11 {
		t.Fatalf("event log lines=%d want 11", lines)
	}

	snap1 := bridge1.sceneSnapshot()
	want := scene.RenderText(snap1.Cells, snap1.Revision)

	// 新 bridge（模拟会话重启）重放日志：user 输入记录同样恢复。
	bridge2 := newChatRuntimeEventBridge(&ChatSession{})
	bridge2.eventLogPathOverride = logPath
	n, err := bridge2.replayEventLog()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if n != 11 {
		t.Fatalf("replayed=%d want 11", n)
	}
	snap2 := bridge2.sceneSnapshot()
	if len(snap2.Cells) != len(snap1.Cells) {
		t.Fatalf("cells after replay=%d want %d", len(snap2.Cells), len(snap1.Cells))
	}
	for i := range snap1.Cells {
		if snap1.Cells[i].Kind != snap2.Cells[i].Kind {
			t.Fatalf("cell %d kind: live=%v replay=%v", i, snap1.Cells[i].Kind, snap2.Cells[i].Kind)
		}
	}
	got := scene.RenderText(snap2.Cells, snap2.Revision)
	if len(got) != len(want) {
		t.Fatalf("render rows after replay=%d want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("render row %d: live=%q replay=%q", i, want[i], got[i])
		}
	}
}

// TestRenderLayer_UserInput_ReplayPathDoesNotInject 固化切片 10 的边界：
// 历史回放路径（RenderReplayedUserInput）不注入数据面——回放由
// replayEventLog 从事件日志恢复，重复注入会产生重复 user cell。live
// 提交（RenderSubmittedUserInput）才注入。两者输出行为均不变。
func TestRenderLayer_UserInput_ReplayPathDoesNotInject(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	// 本测试断言旧路径（非 Scene presenter）的跨块空行输出；外部环境若
	// 设置了 AICLI_SCENE_PRESENTER=1，coordinator 会切换到 Scene 投影并
	// 吞掉 replay 路径的空行，因此显式固定该开关（t.Setenv 进程级，顺序
	// 测试间自动恢复）。
	t.Setenv("AICLI_SCENE_PRESENTER", "")
	ui.SetTheme(ui.ThemeAuto)

	session := &ChatSession{}
	bridge := newChatRuntimeEventBridge(session)
	session.RuntimeEventBridge = bridge
	for _, ev := range renderParityTwoTurnEvents() {
		bridge.encodeRenderModelEvent(ev)
	}
	before := len(bridge.sceneSnapshot().Cells)

	// 回放路径：不注入（Scene cell 数不变）。
	coord := newTestChatInteractionCoordinator(t, session)
	var out bytes.Buffer
	coord.SetWriter(&out)
	coord.RenderReplayedUserInput("旧消息")
	coord.RenderAssistant("你好")
	after := len(bridge.sceneSnapshot().Cells)
	if after != before {
		t.Fatalf("replay path injected: cells before=%d after=%d", before, after)
	}
	got := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	want := []string{"> 旧消息", "", "你好"}
	if len(got) != len(want) {
		t.Fatalf("lines=%d want %d got=%q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d=%q want %q", i, got[i], want[i])
		}
	}

	// live 提交：注入（Scene cell 数 +1，RenderText 含用户文本）。
	coord2 := newTestChatInteractionCoordinator(t, session)
	var out2 bytes.Buffer
	coord2.SetWriter(&out2)
	coord2.RenderSubmittedUserInput("新消息")
	afterLive := len(bridge.sceneSnapshot().Cells)
	if afterLive != before+1 {
		t.Fatalf("live path not injected: cells before=%d after=%d", before, afterLive)
	}
	snap := bridge.sceneSnapshot()
	rows := scene.RenderText(snap.Cells, snap.Revision)
	found := false
	for _, r := range rows {
		if r == "新消息" {
			found = true
		}
	}
	if !found {
		t.Fatalf("live path: RenderText 缺少用户文本，rows=%q", rows)
	}
}

// TestSubmitUserInputPublishesUserSubmittedBusEvent 固化"提交即刷新"优化：
// submitUserInput 在用户 cell 成功注入渲染数据面后，向 EventBus 发布
// aicli.chat.user_submitted 镜像事件（SSE 侧经 chatWebSSEMappings 映射为
// screen_refresh，web 客户端立即重拉 /web/api/screen 确认 pending 气泡，
// 长 turn 无 tool_end/turn_end 时不再等到回合结束才刷新）。
//
// 关键断言：
//  1. 总线上恰好一条事件，类型/SessionID/payload 正确；
//  2. 桥自订阅 Handle 已同步消费该事件（bus.Publish 同步派发）且未死锁
//     —— 发布必须在 renderMu 释放后进行，否则 Handle 重入 renderMu 会
//     死锁挂死本测试（10m 超时）；
//  3. 镜像事件被挡在渲染数据面外：Scene 只有 1 个 KindUser 单元格，
//     无 KindSystem 噪声。
func TestSubmitUserInputPublishesUserSubmittedBusEvent(t *testing.T) {
	bus := runtimeevents.NewBusWithRetention(64)
	session := &ChatSession{
		RuntimeSession: &runtimechat.Session{ID: "session-user-submitted"},
		LocalRuntimeHost: &localChatRuntimeHost{
			EventStore: runtimechat.NewInMemoryRuntimeStore(64),
			EventBus:   bus,
		},
	}
	bridge := newChatRuntimeEventBridge(session)
	session.RuntimeEventBridge = bridge

	var mu sync.Mutex
	var got []runtimeevents.Event
	unsub := bus.SubscribeCancelable("", func(ev runtimeevents.Event) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	})
	defer unsub()
	// 桥自订阅（与生产路径一致：start() 里的 EventBus.Subscribe("", b.Handle)）。
	bus.Subscribe("", bridge.Handle)

	bridge.submitUserInput("hello win7")

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 published event, got %d: %+v", len(got), got)
	}
	ev := got[0]
	if ev.Type != chatWebUserSubmittedBusEvent {
		t.Fatalf("event type = %q, want %q", ev.Type, chatWebUserSubmittedBusEvent)
	}
	if ev.SessionID != "session-user-submitted" {
		t.Fatalf("event session id = %q", ev.SessionID)
	}
	if text, _ := ev.Payload["text"].(string); text != "hello win7" {
		t.Fatalf("payload text = %q, want %q", text, "hello win7")
	}

	snap := bridge.sceneSnapshot()
	if snap == nil {
		t.Fatal("scene snapshot is nil")
	}
	var userCells, systemCells int
	for _, c := range snap.Cells {
		if c == nil {
			continue
		}
		switch c.Kind {
		case scene.KindUser:
			userCells++
		case scene.KindSystem:
			systemCells++
		}
	}
	if userCells != 1 || systemCells != 0 {
		t.Fatalf("scene cells: user=%d system=%d (want user=1 system=0)", userCells, systemCells)
	}
}

func TestSteeredUserInputRefreshDuringAssistantStream(t *testing.T) {
	session, coordinator, output, _ := newRuntimeHostTestSession(t)
	old := chatDebugDisplaySessionProvider
	chatDebugDisplaySessionProvider = func() *ChatSession { return session }
	defer func() { chatDebugDisplaySessionProvider = old }()
	bus := runtimeevents.NewBusWithRetention(64)
	session.LocalRuntimeHost.EventBus = bus
	bridge := ensureChatRuntimeEventBridge(session)
	defer bridge.Shutdown()
	events := renderParityTwoTurnEvents()[:5]
	for i := range events {
		events[i].SessionID = session.RuntimeSession.ID
	}
	for _, ev := range events[:2] {
		bridge.encodeRenderModelEvent(ev)
	}
	coordinator.postTranscriptSnapshotFromBridge(bridge)
	coordinator.waitUIActorIdle()

	// A Web client may fetch /screen on the first notification, before
	// the UI actor has installed the entire batch.
	var atRefresh []chatWebScreenMessage
	defer bus.SubscribeCancelable(chatWebUserSubmittedBusEvent, func(runtimeevents.Event) {
		if atRefresh == nil {
			atRefresh = buildChatWebScreenSnapshotFor(chatWebMessageWindow{Limit: 40}).Messages
		}
	})()
	result := commandTextResult("accepted")
	result.SteeredUserInputs = []string{"follow-up", "second"}
	if err := renderChatCommandResult(session, result, false); err != nil {
		t.Fatal(err)
	}
	coordinator.waitUIActorIdle()
	awaitUnifiedPresenterIdle(t, coordinator)
	if !strings.Contains(output.String(), "> follow-up") || !strings.Contains(output.String(), "> second") {
		t.Errorf("missing TUI echo during stream: %q", output.String())
	}
	var live bool
	var echoed []string
	for _, msg := range atRefresh {
		live = live || msg.Role == "assistant" && msg.Content == "你" && msg.Streaming
		if msg.Role == "user" {
			echoed = append(echoed, msg.Content)
		}
	}
	if !live || strings.Join(echoed, "|") != "follow-up|second" {
		t.Errorf("screen_refresh did not expose both stream and user: %+v", atRefresh)
	}

	// Leave the actor one snapshot behind to exercise a racing screen read.
	for _, ev := range events[2:] {
		bridge.encodeRenderModelEvent(ev)
	}
	var users, replies int
	for _, msg := range buildChatWebScreenSnapshot().Messages {
		if msg.Role == "user" && msg.Content == "follow-up" {
			users++
		}
		if msg.Role == "assistant" && msg.Content == "你好" && !msg.Streaming {
			replies++
		}
	}
	if users != 1 || replies != 1 {
		t.Fatalf("after stream: user=%d reply=%d", users, replies)
	}
	before := output.Len()
	coordinator.postTranscriptSnapshotFromBridge(bridge)
	coordinator.waitUIActorIdle()
	awaitUnifiedPresenterIdle(t, coordinator)
	if final := output.String()[before:]; strings.Count(final, "follow-up") != 1 || strings.Count(final, "second") != 1 {
		t.Fatalf("expected one native history handoff per user: %q", final)
	}
}

// TestReplayEventLogSkipsSuppressedRenderMirrorEvents 固化重放语义等价：
// 被抑制的镜像事件（aicli.chat.user_submitted / aicli.chat.dynamic_status）
// 写入事件日志后，新 bridge 重放时不得 re-encode 成 KindSystem 噪声
// 单元格 —— 实时路径（Handle / encodeRenderModelEvent）已把这类事件挡在
// 渲染数据面外（只进日志与 SSE），重放必须同源跳过（否则重启后消息信息流
// 出现 "aicli.chat.user_submitted" 一类系统消息）。
func TestReplayEventLogSkipsSuppressedRenderMirrorEvents(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "runtime-events.jsonl")

	bridge1 := newChatRuntimeEventBridge(&ChatSession{})
	bridge1.eventLogPathOverride = logPath
	bridge1.submitUserInput("U1")
	bridge1.encodeRenderModelEvent(runtimeevents.Event{
		Type:      chatWebUserSubmittedBusEvent,
		SessionID: "s",
		Payload:   map[string]interface{}{"text": "U1"},
	})
	bridge1.encodeRenderModelEvent(runtimeevents.Event{
		Type:      chatWebDynamicStatusBusEvent,
		SessionID: "s",
		Payload:   map[string]interface{}{"status": "Analyzing"},
	})

	bridge2 := newChatRuntimeEventBridge(&ChatSession{})
	bridge2.eventLogPathOverride = logPath
	if _, err := bridge2.replayEventLog(); err != nil {
		t.Fatalf("replay: %v", err)
	}
	snap := bridge2.sceneSnapshot()
	if snap == nil {
		t.Fatal("replayed scene snapshot is nil")
	}
	var userCells, systemCells int
	for _, c := range snap.Cells {
		if c == nil {
			continue
		}
		switch c.Kind {
		case scene.KindUser:
			userCells++
		case scene.KindSystem:
			systemCells++
		}
	}
	if userCells != 1 || systemCells != 0 {
		t.Fatalf("replayed scene cells: user=%d system=%d (want user=1 system=0)", userCells, systemCells)
	}
}
