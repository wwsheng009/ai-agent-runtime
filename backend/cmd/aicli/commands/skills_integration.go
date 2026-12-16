package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimeprofileinput "github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const (
	skillFunctionPrefix   = "skill__"
	maxSkillFunctionName  = 64
	maxSkillHistoryWindow = 12
	defaultSkillExposureK = 5
	skillExposureAuto     = "auto"
	skillExposurePrefer   = "prefer"
	skillExposureOnly     = "only"
	aicliExecToolName     = "aicli_exec"
	directBridgeTimeout   = "2m"
	// skillModelVisibleBudgetBytes 是 skill 函数结果的默认模型可见窗口。技能
	// 正文（尤其文本类技能：全部载荷就是正文本身）不应被工具结果通用回退预算
	// （12 KiB 层预算）折叠；该默认值可由 skills_runtime.skill_output_window_bytes
	// 覆盖。渲染层会把声明值夹在 [层预算, 64 KiB 上限] 区间内；超过窗口的部分
	// 由渲染层折叠，并按 fold_recovery=artifact_read 提示用 artifact_read 续读。
	skillModelVisibleBudgetBytes = config.DefaultSkillOutputWindowBytes
	// skillsRuntimeRefreshDebounce 合并连续热加载事件（一次安装通常产生
	// mkdir + 多个文件事件），避免函数面被重复重建。
	skillsRuntimeRefreshDebounce = 300 * time.Millisecond
)

type skillExecutor interface {
	Execute(ctx context.Context, skill *runtimeskill.Skill, req *runtimetypes.Request) (*runtimeskill.ExecuteResult, error)
	// BuildMainLoopPrompt 渲染说明型技能注入主循环的指令文本（见方案 A：
	// 技能正文进入正常 LLM 对话，由主循环模型决定如何调用工具）。
	BuildMainLoopPrompt(skill *runtimeskill.Skill, req *runtimetypes.Request) (string, error)
}

type skillsRuntimeBinding struct {
	// mu 保护全部可变字段：热刷新（buildSkillsRuntimeBindingFromManager 的
	// reuse 分支）会整体替换 count/skillFunctions/skillFunctionsByPath/roots/
	// exposure* 等，请求线程读字段必须经访问器（锁内取快照）；字段替换后
	// 不再原地变更，快照可锁外使用。锁序约定：catalog.mu → binding.mu
	// （function_catalog 持 catalog 锁时只经访问器读 binding）；刷新路径
	// 先取 binding 写锁完成字段替换、释放后再取 catalog 锁（不得嵌套）。
	mu      sync.RWMutex
	manager *runtimebootstrap.Manager
	// ownsManager is true when this binding created the bootstrap manager and
	// must stop it on Close. Shared host bootstrap managers set this false so
	// LocalRuntimeHost remains the single owner.
	ownsManager    bool
	count          int
	exposureTopK   int
	exposureMode   string
	exposureRouter *runtimeskill.Router
	// mcpRuntime 供热刷新（per-skill 启停）复用手柄：refresh 不重新解析 MCP 来源，
	// 避免刷新后的函数面与初始函数面指向不同的 MCP 通道。
	mcpRuntime           runtimeskill.MCPManager
	catalog              *aicliFunctionCatalog
	skillFunctions       map[string]*SkillFunction
	skillFunctionsByPath map[string]*SkillFunction
	skillNameCounts      map[string]int
	// roots 是本次加载实际扫描的 skill 目录（按优先级顺序），供 /skills 清单
	// 展示来源层：工作区 .agents/skills、用户 ~/.aicli/skills 等。清单必须能回答
	// “我改的那个 skill 到底被扫到了没有”，所以这里存的是加载时的真实目录，
	// 而不是命令执行时再解析一次（后者会与函数面漂移）。
	roots []string
	// hotReloadAttached 确保热加载回调只注册一次：binding 会被 in-place 复用
	//（启停 / 热加载刷新），重复注册会让一次事件触发多次函数面重建。
	hotReloadAttached bool
}

type skillExposureCandidate struct {
	FunctionName string  `json:"function_name"`
	SkillName    string  `json:"skill_name"`
	Score        float64 `json:"score"`
	MatchedBy    string  `json:"matched_by,omitempty"`
	Details      string  `json:"details,omitempty"`
}

type skillExposureDetails struct {
	Mode             string                   `json:"mode,omitempty"`
	TopK             int                      `json:"top_k"`
	RoutingPrompt    string                   `json:"routing_prompt,omitempty"`
	ExplicitMentions []string                 `json:"explicit_mentions,omitempty"`
	PreviouslyCalled []string                 `json:"previously_called,omitempty"`
	Candidates       []skillExposureCandidate `json:"candidates,omitempty"`
	ExposedFunctions []string                 `json:"exposed_functions,omitempty"`
}

type aicliFunctionExposureReport struct {
	Prompt             string                    `json:"prompt,omitempty"`
	CatalogStats       aicliFunctionCatalogStats `json:"catalog_stats"`
	Mode               string                    `json:"mode,omitempty"`
	IncludeBuiltin     bool                      `json:"include_builtin"`
	BuiltinFunctions   []string                  `json:"builtin_functions,omitempty"`
	SkillFunctions     []string                  `json:"skill_functions,omitempty"`
	FinalFunctionNames []string                  `json:"final_function_names,omitempty"`
	TopK               int                       `json:"top_k"`
	RoutingPrompt      string                    `json:"routing_prompt,omitempty"`
	ExplicitMentions   []string                  `json:"explicit_mentions,omitempty"`
	PreviouslyCalled   []string                  `json:"previously_called,omitempty"`
	Candidates         []skillExposureCandidate  `json:"candidates,omitempty"`
	RoutedSkills       []string                  `json:"routed_skills,omitempty"`
}

func (b *skillsRuntimeBinding) Count() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.count
}

func (b *skillsRuntimeBinding) Close() error {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	manager := b.manager
	ownsManager := b.ownsManager
	b.mu.RUnlock()
	if manager == nil || !ownsManager {
		return nil
	}
	return manager.Stop()
}

// Manager / MCPRuntime / Roots / ExposureMode / ExposureTopK / SkillFunctions
// 是热刷新可变字段的锁内快照访问器：请求线程不得直读字段。
func (b *skillsRuntimeBinding) Manager() *runtimebootstrap.Manager {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.manager
}

func (b *skillsRuntimeBinding) MCPRuntime() runtimeskill.MCPManager {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.mcpRuntime
}

func (b *skillsRuntimeBinding) Roots() []string {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.roots
}

func (b *skillsRuntimeBinding) ExposureMode() string {
	if b == nil {
		return ""
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.exposureMode
}

func (b *skillsRuntimeBinding) ExposureTopK() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.exposureTopK
}

// SkillFunctions 返回当前 skill 函数表（锁内取引用；刷新整体替换 map，
// 返回的 map 不再被写入，可锁外遍历）。
func (b *skillsRuntimeBinding) SkillFunctions() map[string]*SkillFunction {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.skillFunctions
}

// SkillFunctionForName 按函数名（map 键，如 skill__alpha）查函数。
func (b *skillsRuntimeBinding) SkillFunctionForName(functionName string) *SkillFunction {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.skillFunctions[strings.TrimSpace(functionName)]
}

func (b *skillsRuntimeBinding) ResolveExposedSkillFunctions(session *ChatSession, prompt string) map[string]struct{} {
	exposed, _ := b.AnalyzeSkillExposure(session, prompt)
	return exposed
}

func (b *skillsRuntimeBinding) AnalyzeSkillExposure(session *ChatSession, prompt string) (map[string]struct{}, *skillExposureDetails) {
	if b == nil {
		return nil, nil
	}
	// 热刷新会整体替换这些字段：锁内取快照，锁外使用。
	b.mu.RLock()
	skillFunctions := b.skillFunctions
	exposureMode := b.exposureMode
	exposureTopK := b.exposureTopK
	exposureRouter := b.exposureRouter
	b.mu.RUnlock()
	if len(skillFunctions) == 0 {
		return nil, nil
	}

	exposed := make(map[string]struct{})
	details := &skillExposureDetails{
		Mode: normalizeSkillExposureMode(exposureMode),
		TopK: resolveSkillExposureTopK(exposureTopK),
	}
	// disable-model-invocation（标准字段）：技能仍在 skillFunctions 中注册，
	// 显式 /skill 回合可用，但不得进入模型隐式暴露面（路由候选 / 历史回补 /
	// 文本提及触发）。
	modelInvocable := func(name string) bool {
		fn, ok := skillFunctions[name]
		if !ok || fn == nil {
			return false
		}
		if fn.summary != nil {
			return fn.summary.ModelInvocable()
		}
		if fn.skill != nil {
			return fn.skill.ModelInvocable()
		}
		return true
	}
	addFunction := func(name string) {
		fn, ok := skillFunctions[name]
		if !ok || fn == nil || !modelInvocable(name) {
			return
		}
		// P3：交互式回合 + 开关开启时，文本类技能由 `$mention` 注入路径接管，
		// 不再进入模型隐式暴露面（路由候选 / explicit-mention / 历史回补都无法
		// 重新暴露）。handler/workflow 技能、headless/JSON 与显式 hide=false 不受影响。
		if skillMentionHideTextSkillFunction(session, fn) {
			return
		}
		exposed[name] = struct{}{}
	}

	// ExplicitMentions 保留原始词法命中用于诊断：P3 隐藏文本类函数后，该列表
	// 仍可能包含未进入 exposed 的技能名，便于复盘"用户提到了什么"与"实际暴露
	// 了什么"的差异（路由候选 Candidates 同理保留）。
	explicitMentions := b.findExplicitSkillMentions(prompt)
	details.ExplicitMentions = append(details.ExplicitMentions, explicitMentions...)
	for _, name := range explicitMentions {
		addFunction(name)
	}

	routingPrompt := strings.TrimSpace(prompt)
	if routingPrompt == "" && session != nil {
		routingPrompt = deriveRoutingPrompt(cloneRuntimeMessages(session.Messages))
	}
	details.RoutingPrompt = routingPrompt
	if routingPrompt != "" && exposureRouter != nil {
		for _, result := range exposureRouter.Route(context.Background(), routingPrompt) {
			if result == nil || result.Skill == nil {
				continue
			}
			functionName := b.functionNameForSkill(result.Skill)
			details.Candidates = append(details.Candidates, skillExposureCandidate{
				FunctionName: functionName,
				SkillName:    result.Skill.Name,
				Score:        result.Score,
				MatchedBy:    result.MatchedBy,
				Details:      result.Details,
			})
			addFunction(functionName)
		}
	}

	if session != nil {
		previouslyCalled := extractPreviouslyCalledSkillFunctions(cloneRuntimeMessages(session.Messages))
		for name := range previouslyCalled {
			details.PreviouslyCalled = append(details.PreviouslyCalled, name)
			addFunction(name)
		}
		sort.Strings(details.PreviouslyCalled)
	}

	for name := range exposed {
		details.ExposedFunctions = append(details.ExposedFunctions, name)
	}
	sort.Strings(details.ExposedFunctions)

	if details.Mode == "" {
		details.Mode = skillExposureAuto
	}

	return exposed, details
}

func (b *skillsRuntimeBinding) findExplicitSkillMentions(prompt string) []string {
	skillFunctions := b.SkillFunctions()
	if len(skillFunctions) == 0 {
		return nil
	}

	normalizedPrompt := strings.ToLower(strings.TrimSpace(prompt))
	if normalizedPrompt == "" {
		return nil
	}

	matches := make([]string, 0)
	for functionName, fn := range skillFunctions {
		if fn != nil && !fn.ModelInvocable() {
			continue
		}
		if strings.Contains(normalizedPrompt, strings.ToLower(functionName)) {
			matches = append(matches, functionName)
			continue
		}
		skillName := ""
		if fn != nil {
			if fn.summary != nil {
				skillName = strings.TrimSpace(fn.summary.Name)
			} else if fn.skill != nil {
				skillName = strings.TrimSpace(fn.skill.Name)
			}
		}
		if skillName != "" && strings.Contains(normalizedPrompt, strings.ToLower(skillName)) {
			matches = append(matches, functionName)
		}
	}
	sort.Strings(matches)
	return uniqueStrings(matches)
}

func (b *skillsRuntimeBinding) functionNameForSkill(skill *runtimeskill.Skill) string {
	if b == nil || skill == nil {
		return ""
	}

	if sourcePath := skillSourcePath(skill); sourcePath != "" {
		if fn := b.skillFunctionByPath(sourcePath); fn != nil {
			return fn.Name()
		}
	}

	skillName := strings.TrimSpace(skill.Name)
	if skillName == "" {
		return ""
	}
	if fn := b.skillFunctionByName(skillName); fn != nil {
		return fn.Name()
	}
	return buildSkillFunctionName(skillName)
}

func (b *skillsRuntimeBinding) skillFunctionByPath(path string) *SkillFunction {
	if b == nil {
		return nil
	}
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if fn, ok := b.skillFunctionsByPath[path]; ok {
		return fn
	}
	return nil
}

func (b *skillsRuntimeBinding) skillFunctionByName(skillName string) *SkillFunction {
	if b == nil {
		return nil
	}
	skillName = strings.TrimSpace(skillName)
	if skillName == "" {
		return nil
	}

	skillFunctions := b.SkillFunctions()
	var candidate *SkillFunction
	for _, fn := range skillFunctions {
		if fn == nil {
			continue
		}
		currentName := ""
		if fn.summary != nil {
			currentName = strings.TrimSpace(fn.summary.Name)
		} else if fn.skill != nil {
			currentName = strings.TrimSpace(fn.skill.Name)
		}
		if !strings.EqualFold(currentName, skillName) {
			continue
		}
		if candidate != nil {
			return nil
		}
		candidate = fn
	}
	return candidate
}

func skillSourcePath(skill *runtimeskill.Skill) string {
	if skill == nil || skill.Source == nil {
		return ""
	}
	path := filepath.Clean(strings.TrimSpace(skill.Source.Path))
	if path == "" || path == "." {
		return ""
	}
	return path
}

type SkillFunction struct {
	summary          *runtimeskill.SkillSummary
	functionName     string
	sourcePath       string
	skill            *runtimeskill.Skill
	skillResolver    func() (*runtimeskill.Skill, error)
	executor         skillExecutor
	historyProvider  func() []runtimetypes.Message
	contextProvider  func() map[string]interface{}
	metadataProvider func() runtimetypes.Metadata
	// skillOutputWindow 解析本会话 skills_runtime.skill_output_window_bytes；
	// 未接线或返回 0 时 ExecuteWithMeta 回退 skillModelVisibleBudgetBytes。
	skillOutputWindow func() int
	schema            map[string]interface{}
	// invocationPublisher 把技能调用发布到本地 runtime 总线（SK-3 观测）；
	// nil 时退化为结构化日志（宿主尚未建立 EventBus 的场景）。
	invocationPublisher func(runtimeskill.ImplicitInvocation)
}

func (f *SkillFunction) Name() string {
	return f.functionName
}

// ModelInvocable 报告该 skill 函数是否允许被模型隐式暴露/调用（默认允许）。
func (f *SkillFunction) ModelInvocable() bool {
	if f == nil {
		return false
	}
	if f.summary != nil {
		return f.summary.ModelInvocable()
	}
	if f.skill != nil {
		return f.skill.ModelInvocable()
	}
	return true
}

// UserInvocable 报告该 skill 函数是否允许出现在用户可见的 /skills 菜单（默认允许）。
func (f *SkillFunction) UserInvocable() bool {
	if f == nil {
		return false
	}
	if f.summary != nil {
		return f.summary.UserInvocable()
	}
	if f.skill != nil {
		return f.skill.UserInvocable()
	}
	return true
}

func (f *SkillFunction) Description() string {
	skillName := ""
	description := ""
	category := ""
	var capabilities []string
	var tags []string
	var tools []string

	if f.summary != nil {
		skillName = strings.TrimSpace(f.summary.Name)
		description = strings.TrimSpace(f.summary.Description)
		category = strings.TrimSpace(f.summary.Category)
		capabilities = append([]string(nil), f.summary.Capabilities...)
		tags = append([]string(nil), f.summary.Tags...)
		tools = append([]string(nil), f.summary.Tools...)
	} else if f.skill != nil {
		skillName = strings.TrimSpace(f.skill.Name)
		description = strings.TrimSpace(f.skill.Description)
		category = strings.TrimSpace(f.skill.Category)
		capabilities = append([]string(nil), f.skill.Capabilities...)
		tags = append([]string(nil), f.skill.Tags...)
		tools = append([]string(nil), f.skill.Tools...)
	}

	if skillName == "" {
		return "Execute an AI skill"
	}

	parts := []string{
		fmt.Sprintf("Execute skill %q.", skillName),
	}
	if description != "" {
		parts = append(parts, description)
	}
	if category != "" {
		parts = append(parts, "Category: "+category+".")
	}
	if len(capabilities) > 0 {
		parts = append(parts, "Capabilities: "+strings.Join(capabilities, ", ")+".")
	}
	if len(tags) > 0 {
		parts = append(parts, "Tags: "+strings.Join(tags, ", ")+".")
	}
	if len(tools) > 0 {
		parts = append(parts, "Backed by tools: "+strings.Join(tools, ", ")+".")
	}
	// 引导模型优先通过本函数加载正文：否则模型常先用文件工具读 SKILL.md、
	// 再调用本函数，同一份正文会在同一回合进入上下文两次（实测 2×2.2KB）。
	parts = append(parts, "Prefer this function to load the skill's full instructions; do not re-read the skill's SKILL.md with file tools and do not call this function repeatedly in the same turn.")

	return strings.Join(parts, " ")
}

func (f *SkillFunction) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"prompt": map[string]interface{}{
				"type":        "string",
				"description": "Natural-language instruction to execute with this skill.",
			},
			"context": map[string]interface{}{
				"type":        "object",
				"description": "Optional structured context for the skill execution.",
			},
			"options": map[string]interface{}{
				"type":        "object",
				"description": "Optional execution options passed to the skill runtime.",
			},
		},
		"required": []string{"prompt"},
	}
}

// publishSkillInvocations 发布本技能调用的观测事件：显式一次（本函数被点名执行）
// + 执行中命中的隐式调用（去重后逐条）。显式事件不依赖执行结果：调用已经发生，
// 失败回合同样应能被远程观测；隐式命中由执行器只对成功调用填充。
func (f *SkillFunction) publishSkillInvocations(skillItem *runtimeskill.Skill, result *runtimeskill.ExecuteResult) {
	if f == nil || skillItem == nil || result == nil {
		return
	}
	hits := runtimeskill.DedupeInvocations(result.ImplicitInvocations)
	if f.invocationPublisher == nil {
		if len(hits) > 0 {
			logpkg.Info("skill implicit invocation observed",
				logpkg.String("skill", skillItem.Name),
				logpkg.Int("count", len(hits)),
				logpkg.String("tool", hits[0].Tool))
		}
		return
	}
	scope := ""
	if f.summary != nil && f.summary.Source != nil {
		scope = strings.TrimSpace(f.summary.Source.Layer)
	}
	seen := make(map[string]struct{}, len(hits)+1)
	publish := func(inv runtimeskill.ImplicitInvocation) {
		key := runtimeskill.InvocationKey(inv)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		f.invocationPublisher(inv)
	}
	publish(runtimeskill.NewExplicitInvocation(skillItem.Name, scope, f.sourcePath))
	for _, hit := range hits {
		publish(hit)
	}
	if len(hits) > 0 {
		logpkg.Info("skill invocation observed",
			logpkg.String("skill", skillItem.Name),
			logpkg.Int("implicit", len(hits)),
			logpkg.String("tool", hits[0].Tool))
	}
}

// newSkillInvocationPublisher 返回技能调用事件的本地总线发布器（SK-3）。
//
// 事件保持总线级：Event.SessionID 留空（避免被 A 通道记为「未落盘丢弃」），
// 会话归属只写载荷 session_id；本地 observe 平面订阅同一 EventBus
// （cmd/aicli/commands/chat_observe_local.go），因此远程可按会话查询。
// host/EventBus 尚未建立时返回的安全闭包会在调用时静默跳过。
func newSkillInvocationPublisher(session *ChatSession) func(runtimeskill.ImplicitInvocation) {
	if session == nil {
		return nil
	}
	return func(inv runtimeskill.ImplicitInvocation) {
		if session.LocalRuntimeHost == nil || session.LocalRuntimeHost.EventBus == nil {
			return
		}
		if !session.claimSkillInvocationObservation(inv) {
			return
		}
		payload := runtimeskill.SkillInvokedEventPayload(inv)
		payload["source"] = "tui_skill_bridge"
		if session.RuntimeSession != nil {
			if sessionID := strings.TrimSpace(session.RuntimeSession.ID); sessionID != "" {
				payload["session_id"] = sessionID
			}
		}
		session.LocalRuntimeHost.EventBus.Publish(runtimeevents.Event{
			Type:      runtimeskill.SkillInvokedEventType,
			AgentName: "aicli-skill-bridge",
			Payload:   payload,
		})
	}
}

// publishSkillTurnInvocation 记录一次 `/skill` 显式执行（SK-3 观测）。
//
// 在 pin 解析（回合派发）时发布，而不是等技能函数被调用：`/skill` 回合可能被
// 模型用技能声明的程序工具（如 bash）完成，根本不经过 SkillFunction.Execute；
// 派发即代表"用户显式点名执行了该技能"。路径/作用域取 hydrated 技能定义，
// 缺失时退化为去前缀的函数名。
func publishSkillTurnInvocation(session *ChatSession, functionName string, skillItem *runtimeskill.Skill) {
	publish := newSkillInvocationPublisher(session)
	if publish == nil {
		return
	}
	name := strings.TrimSpace(functionName)
	scope := ""
	path := ""
	if skillItem != nil {
		if hydrated := strings.TrimSpace(skillItem.Name); hydrated != "" {
			name = hydrated
		}
		if skillItem.Source != nil {
			scope = strings.TrimSpace(skillItem.Source.Layer)
			path = strings.TrimSpace(skillItem.Source.Path)
		}
	}
	name = strings.TrimPrefix(name, skillFunctionPrefix)
	if name == "" {
		return
	}
	publish(runtimeskill.NewExplicitInvocation(name, scope, path))
}

// claimSkillInvocationObservation 认领一次技能调用事件（回合内同键只发一次）。
// 键 = kind + 调用去重键：显式（pin 派发 / 点名函数）与隐式（执行中命中）互不抑制。
func (s *ChatSession) claimSkillInvocationObservation(inv runtimeskill.ImplicitInvocation) bool {
	if s == nil {
		return false
	}
	key := string(inv.Kind) + "|" + runtimeskill.InvocationKey(inv)
	s.skillInvocationSeenMu.Lock()
	defer s.skillInvocationSeenMu.Unlock()
	if s.skillInvocationSeen == nil {
		s.skillInvocationSeen = make(map[string]struct{})
	}
	if _, dup := s.skillInvocationSeen[key]; dup {
		return false
	}
	s.skillInvocationSeen[key] = struct{}{}
	return true
}

// resetSkillInvocationObservation 开启新回合：清空上回合的事件去重键。
func (s *ChatSession) resetSkillInvocationObservation() {
	if s == nil {
		return
	}
	s.skillInvocationSeenMu.Lock()
	s.skillInvocationSeen = nil
	s.skillInvocationSeenMu.Unlock()
}

func (f *SkillFunction) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	if f.executor == nil {
		return "", fmt.Errorf("skill executor is not configured")
	}
	skillItem := f.skill
	if f.skillResolver != nil {
		resolved, err := f.skillResolver()
		if err != nil {
			return "", err
		}
		if resolved != nil {
			if resolved.Handler == nil && skillItem != nil && skillItem.Handler != nil {
				resolved.Handler = skillItem.Handler
			}
			if len(resolved.Tools) == 0 && skillItem != nil && len(skillItem.Tools) > 0 {
				resolved.Tools = append([]string(nil), skillItem.Tools...)
			}
			skillItem = resolved
		}
	}
	if skillItem == nil {
		return "", fmt.Errorf("skill is not configured")
	}

	prompt := resolveSkillPrompt(args)
	if prompt == "" {
		return "", fmt.Errorf("prompt 参数不能为空")
	}

	req := runtimetypes.NewRequest(prompt)
	req.Context = mergeSkillContextMaps(f.context(), extractMapArg(args, "context"))
	req.Options = extractMapArg(args, "options")
	// 方案 A：说明型技能把指令注入主循环（当前对话），由主循环的模型用常规工具
	// 执行；不再另起技能桥 LLM 交互。workflow/handler 技能与显式
	// options.execution="bridge" 仍走技能桥。
	if skillUsesDefaultExecution(skillItem) && !skillBridgeExecutionRequested(req.Options) {
		if injected, injectErr := f.executor.BuildMainLoopPrompt(skillItem, req); injectErr == nil {
			if strings.TrimSpace(injected) != "" {
				return injected, nil
			}
		}
	}
	if skillUsesDefaultExecution(skillItem) {
		// 说明型技能（无 handler / workflow，例如 Codex SKILL.md 技能）经
		// /skill 调用时必须能执行工具：开启运行时工具循环，否则模型发起的
		// 工具调用只会以 DSML 文本回显、技能实际不会执行。
		req.Options = enableSkillToolLoopOption(req.Options)
	}
	req.History = trimRuntimeHistory(f.history())
	req.Metadata = f.metadata()

	result, err := f.executor.Execute(ctx, skillItem, req)
	if err != nil {
		return "", err
	}
	if result == nil {
		return "", nil
	}

	// SK-3 观测：显式调用与执行中命中的隐式调用都发布 skills.invoked。
	f.publishSkillInvocations(skillItem, result)

	if result.Success && result.Error == "" && strings.TrimSpace(result.Output) != "" {
		return result.Output, nil
	}

	if !result.Success || result.Error != "" || len(result.Observations) > 0 || result.Usage != nil {
		payload := map[string]interface{}{
			"skill":   result.SkillName,
			"success": result.Success,
			"output":  result.Output,
		}
		if result.Error != "" {
			payload["error"] = result.Error
		}
		if len(result.Observations) > 0 {
			payload["observations"] = result.Observations
		}
		if result.Usage != nil {
			payload["usage"] = result.Usage
		}
		data, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return result.Output, nil
		}
		return string(data), nil
	}

	return result.Output, nil
}

// ExecuteWithMeta 实现 functions.FunctionWithMetadata：技能函数在返回正文的
// 同时声明模型可见窗口与折叠恢复方式，让超出通用预算的文本类技能正文按
// skills_runtime.skill_output_window_bytes 完整进入历史；真正超出窗口的部分
// 由渲染层折叠，并按 fold_recovery=artifact_read 提示用 artifact_read 续读。
func (f *SkillFunction) ExecuteWithMeta(ctx context.Context, args map[string]interface{}) (string, map[string]interface{}, error) {
	output, err := f.Execute(ctx, args)
	window := skillModelVisibleBudgetBytes
	if f.skillOutputWindow != nil {
		if configured := f.skillOutputWindow(); configured > 0 {
			window = configured
		}
	}
	return output, map[string]interface{}{
		toolresult.MetadataModelVisibleBudgetKey: window,
		toolresult.MetadataFoldRecoveryKey:       toolresult.FoldRecoveryArtifactRead,
	}, err
}

// skillOutputWindowBytesForConfig 解析 skills_runtime.skill_output_window_bytes；
// 未配置回退默认（32 KiB）。渲染层最终会把声明值夹在 [层预算, 64 KiB] 区间内。
func skillOutputWindowBytesForConfig(cfg *config.Config) int {
	return skillRuntimeConfig(cfg).SkillOutputWindowBytesValue()
}

// skillUsesDefaultExecution reports whether the skill is executed by the LLM
// bridge (no explicit handler or workflow). Instruction-only skills such as
// Codex SKILL.md skills go through this path and need the tool loop to run.
func skillUsesDefaultExecution(skill *runtimeskill.Skill) bool {
	if skill == nil {
		return false
	}
	return skill.Handler == nil && !skill.HasWorkflow()
}

// skillBridgeExecutionRequested 判断调用方是否显式要求走技能桥执行器
// （options.execution="bridge"），用于保留旧的“独立 LLM 循环”行为。
func skillBridgeExecutionRequested(options map[string]interface{}) bool {
	if options == nil {
		return false
	}
	value, ok := options["execution"].(string)
	return ok && strings.EqualFold(strings.TrimSpace(value), "bridge")
}

// buildSkillMainLoopInjection 为 /skill 直调构造注入主循环的文本：说明型技能
// 返回渲染后的技能指令与用户请求；handler/workflow 技能或渲染失败返回 ok=false，
// 调用方回退到技能桥执行。
func buildSkillMainLoopInjection(session *ChatSession, functionName string, args map[string]interface{}) (string, bool) {
	if session == nil || session.SkillsBinding == nil {
		return "", false
	}
	fn := session.SkillsBinding.SkillFunctionForName(functionName)
	if fn == nil || fn.executor == nil {
		return "", false
	}
	skillItem := fn.skill
	if fn.skillResolver != nil {
		resolved, err := fn.skillResolver()
		if err != nil || resolved == nil {
			return "", false
		}
		skillItem = resolved
	}
	if !skillUsesDefaultExecution(skillItem) {
		return "", false
	}
	prompt := resolveSkillPrompt(args)
	if prompt == "" {
		return "", false
	}
	req := runtimetypes.NewRequest(prompt)
	if contextProvider := fn.context; contextProvider != nil {
		req.Context = contextProvider()
	}
	req.Options = extractMapArg(args, "options")
	if skillBridgeExecutionRequested(req.Options) {
		return "", false
	}
	injected, err := fn.executor.BuildMainLoopPrompt(skillItem, req)
	if err != nil || strings.TrimSpace(injected) == "" {
		return "", false
	}
	return injected, true
}

// enableSkillToolLoopOption opts the skill invocation into the runtime tool
// loop so model-issued tool calls are executed instead of being echoed back as
// raw text (for example DeepSeek DSML markup).
func enableSkillToolLoopOption(options map[string]interface{}) map[string]interface{} {
	if options == nil {
		options = map[string]interface{}{}
	}
	if _, exists := options["tool_loop"]; !exists {
		options["tool_loop"] = true
	}
	return options
}

func (f *SkillFunction) Schema() map[string]interface{} {
	if f == nil {
		return nil
	}
	if len(f.schema) > 0 {
		return cloneFunctionSchema(f.schema)
	}
	return map[string]interface{}{
		"name":        f.Name(),
		"description": f.Description(),
		"parameters":  f.Parameters(),
	}
}

func (f *SkillFunction) history() []runtimetypes.Message {
	if f.historyProvider == nil {
		return nil
	}
	return f.historyProvider()
}

func (f *SkillFunction) context() map[string]interface{} {
	if f.contextProvider == nil {
		return nil
	}
	return cloneSkillContextMap(f.contextProvider())
}

func (f *SkillFunction) metadata() runtimetypes.Metadata {
	if f.metadataProvider == nil {
		return runtimetypes.NewMetadata()
	}
	metadata := f.metadataProvider()
	if metadata == nil {
		return runtimetypes.NewMetadata()
	}
	return metadata.Clone()
}

func attachDirectToolBridgeSkillHandler(summary *runtimeskill.SkillSummary, skillItem *runtimeskill.Skill, mcpRuntime runtimeskill.MCPManager) {
	toolName := resolveDirectToolBridgeName(summary, skillItem)
	if toolName == "" {
		return
	}
	handler := newDirectToolBridgeSkillHandler(toolName, mcpRuntime)
	if skillItem != nil {
		skillItem.Handler = handler
		skillItem.Tools = appendUniqueCaseInsensitive(skillItem.Tools, toolName)
	}
	if summary != nil {
		summary.Handler = handler
		summary.Tools = appendUniqueCaseInsensitive(summary.Tools, toolName)
	}
}

func resolveDirectToolBridgeName(summary *runtimeskill.SkillSummary, skillItem *runtimeskill.Skill) string {
	if summary != nil {
		if toolName := directToolBridgeNameFromCodex(summary.Codex); toolName != "" {
			return toolName
		}
	}
	if skillItem != nil {
		if toolName := directToolBridgeNameFromCodex(skillItem.Codex); toolName != "" {
			return toolName
		}
	}
	return ""
}

func directToolBridgeNameFromCodex(metadata *runtimeskill.CodexSkillMetadata) string {
	if metadata == nil || metadata.Dependencies == nil {
		return ""
	}
	for _, dependency := range metadata.Dependencies.Tools {
		if !isDirectToolBridgeDependency(dependency) {
			continue
		}
		if value := strings.TrimSpace(dependency.Value); value != "" {
			return value
		}
	}
	return ""
}

func isDirectToolBridgeDependency(dependency runtimeskill.CodexSkillToolDependency) bool {
	kind := strings.ToLower(strings.TrimSpace(dependency.Type))
	switch kind {
	case "tool", "local_tool", "runtime_tool":
		return strings.TrimSpace(dependency.Value) != ""
	case "mcp":
		transport := strings.ToLower(strings.TrimSpace(dependency.Transport))
		return transport == "local_tool" || transport == "runtime_tool"
	default:
		return false
	}
}

func newDirectToolBridgeSkillHandler(toolName string, mcpRuntime runtimeskill.MCPManager) runtimeskill.SkillHandler {
	toolName = strings.TrimSpace(toolName)
	return runtimeskill.SkillHandlerFunc(func(ctx interface{}, req *runtimetypes.Request) (*runtimetypes.Result, error) {
		if req == nil || strings.TrimSpace(req.Prompt) == "" {
			return nil, fmt.Errorf("prompt 参数不能为空")
		}
		if toolName == "" {
			return nil, fmt.Errorf("direct tool bridge 未声明工具名称")
		}
		if mcpRuntime == nil {
			return nil, fmt.Errorf("direct tool bridge 需要 %s 工具，但当前工具运行时未初始化", toolName)
		}

		callCtx := context.Background()
		if typedCtx, ok := ctx.(context.Context); ok && typedCtx != nil {
			callCtx = typedCtx
		}
		toolInfo, err := mcpRuntime.FindTool(toolName)
		if err != nil {
			return nil, fmt.Errorf("direct tool bridge 需要 %s 工具，但当前工具不可用: %w", toolName, err)
		}

		args := buildDirectToolBridgeArgs(toolName, req)
		observation := runtimetypes.NewObservation(toolName, toolName).WithInput(args)
		output, metadata, err := callDirectToolBridgeTool(callCtx, mcpRuntime, toolInfo.MCPName, toolName, args)
		outputText := stringifySkillToolOutput(output)
		observation.WithOutput(output)
		if len(metadata) > 0 {
			observation.WithMetric("metadata", cloneFunctionSchema(metadata))
		}
		if err != nil {
			observation.MarkFailure(err.Error())
			return &runtimetypes.Result{
				Success:      false,
				Output:       outputText,
				Error:        err.Error(),
				Observations: []runtimetypes.Observation{*observation},
			}, nil
		}
		observation.MarkSuccess()
		return &runtimetypes.Result{
			Success:      true,
			Output:       outputText,
			Observations: []runtimetypes.Observation{*observation},
		}, nil
	})
}

func buildDirectToolBridgeArgs(toolName string, req *runtimetypes.Request) map[string]interface{} {
	prompt := ""
	options := map[string]interface{}{}
	if req != nil {
		prompt = req.Prompt
		options = req.Options
	}
	return buildDirectToolBridgeArgsFromPromptOptions(toolName, prompt, options)
}

func buildDirectToolBridgeArgsFromPromptOptions(toolName, prompt string, options map[string]interface{}) map[string]interface{} {
	args := map[string]interface{}{
		"prompt": strings.TrimSpace(prompt),
	}
	if strings.EqualFold(toolName, aicliExecToolName) {
		args["disable_tools"] = true
		args["output"] = "text"
		args["timeout"] = directBridgeTimeout
	}
	for key, value := range options {
		normalizedKey := normalizeDirectToolBridgeOptionKey(key)
		if normalizedKey == "" || normalizedKey == "prompt" {
			continue
		}
		if !isAllowedDirectToolBridgeOption(toolName, normalizedKey) {
			continue
		}
		args[normalizedKey] = cloneSkillContextValue(value)
	}
	return args
}

func callDirectToolBridgeTool(ctx context.Context, mcpRuntime runtimeskill.MCPManager, mcpName, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error) {
	if rich, ok := mcpRuntime.(interface {
		CallToolWithMeta(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error)
	}); ok {
		return rich.CallToolWithMeta(ctx, mcpName, toolName, args)
	}
	output, err := mcpRuntime.CallTool(ctx, mcpName, toolName, args)
	return output, nil, err
}

func stringifySkillToolOutput(value interface{}) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	if data, err := json.Marshal(value); err == nil {
		return string(data)
	}
	return fmt.Sprint(value)
}

func normalizeDirectToolBridgeOptionKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "-", "_")
	return key
}

func isAllowedDirectToolBridgeOption(toolName, key string) bool {
	if !strings.EqualFold(toolName, aicliExecToolName) {
		return true
	}
	switch key {
	case "cwd",
		"config",
		"provider",
		"model",
		"profile",
		"agent",
		"log_dir",
		"session_dir",
		"user",
		"title",
		"output",
		"json",
		"envelope",
		"disable_tools",
		"permission_mode",
		"yolo",
		"skills_dir",
		"skills_mode",
		"timeout",
		"timeout_ms",
		"request_timeout",
		"debug_http",
		"fail_fast",
		"executable_path",
		"allow_nested",
		"output_bytes_cap",
		"disable_output_cap":
		return true
	default:
		return false
	}
}

func appendUniqueCaseInsensitive(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return values
	}
	for _, existing := range values {
		if strings.EqualFold(strings.TrimSpace(existing), value) {
			return values
		}
	}
	return append(values, value)
}

func initSkillFunctions(cfg *config.Config, session *ChatSession, toolManager *runtimetools.Manager, cliSkillDirs []string, cliSkillsTopK int, cliSkillsMode string) (*skillsRuntimeBinding, error) {
	return initSkillFunctionsWithManager(cfg, session, toolManager, nil, cliSkillDirs, cliSkillsTopK, cliSkillsMode)
}

// initSkillFunctionsWithManager builds the skill function surface. When shared
// manager is non-nil it is reused (no second DiscoverOnly scan); ownership stays
// with the caller. When nil, a private DiscoverOnly manager is created and owned
// by the returned binding.
func initSkillFunctionsWithManager(cfg *config.Config, session *ChatSession, toolManager *runtimetools.Manager, shared *runtimebootstrap.Manager, cliSkillDirs []string, cliSkillsTopK int, cliSkillsMode string) (*skillsRuntimeBinding, error) {
	catalog := ensureFunctionCatalog(session)
	if session == nil || catalog == nil || catalog.Registry() == nil {
		return nil, nil
	}
	// 生效配置源 = 会话生效配置（含 profile runtime.overrides）优先，回退调用方配置。
	// 门、目录、runtime 配置路径与 provider 视图都必须读同一份配置，否则 profile
	// 覆盖的 skills_runtime.* 只改了 session.Config、进不了加载面（假开关）。
	cfg = effectiveChatSkillConfig(cfg, session)
	if cfg == nil {
		return nil, nil
	}
	if cfg.SkillsRuntime == nil || !cfg.SkillsRuntime.Enabled {
		return nil, nil
	}

	resolvedSkillDirs := resolveChatSkillDirs(cfg, session, cliSkillDirs)
	if len(resolvedSkillDirs) == 0 && shared == nil {
		// 没有任何技能目录、也没有可复用的长期宿主：保持“无 skills runtime”。
		// 有 shared（chat host）时继续：即使当前 0 个 skill，也要建立空的函数面
		// 并挂上热加载回调，支持运行中第一次安装（动态安装无需重启）。
		return nil, nil
	}

	// MCP 运行时来源优先级：会话工具管理器（已含 toolkit + 会话/本地 MCP 合并面）
	// → 进程级 MCPManagerInstance 兜底 → 无。
	//
	// 关键点：toolManager 非 nil 不等于「带 MCP」——宿主可以在没有任何 MCP 链时用
	// mcp=nil 构造它（chat_setup 的 mcpForTools 在本地 MCP 关闭且无会话 MCP 时为
	// nil）。此时 NewAgentAdapter 返回的是一个空 MCP 面，而旧的 else 分支永远不可达，
	// 技能于是拿不到 MCP。这里必须探测真实可用性，兜底才有效。
	//
	// 两张面何时合并、何时二选一，取决于会话工具管理器是否自带 MCP：
	//   - 自带 MCP：它已经是「toolkit + 会话/本地 MCP」的合并面。按既有优先级
	//     契约，进程级 MCP 不得渗入（见 skills_mcp_source_test.go 的
	//     TestInitSkillFunctions_PrefersToolManagerMCPWhenAvailable）。
	//   - 不带 MCP：此时若只取进程级 MCP 面，就会丢掉本地 builtin 工具。skill 的
	//     tools 依赖校验（loader.CheckSkill / registry.validate）把「FindTool
	//     不到」当作 ErrToolNotRegistered **静默跳过**该 skill，而进程级面里一个
	//     builtin 工具都没有，于是 imagegen / run_shell_command / fetch_url_content /
	//     view_file_content 这类「依赖 builtin 工具」的 skill 会被整批丢弃——表现为
	//     「这些 skill 不见了」，且只在开了本地 MCP 的会话里复现。故此处必须并集。
	var sessionToolSurface runtimeskill.MCPManager
	if toolManager != nil {
		sessionToolSurface = runtimetools.NewAgentAdapter(toolManager)
	}
	var mcpRuntime runtimeskill.MCPManager
	switch {
	case sessionToolSurface != nil && toolManager.MCPAvailable():
		mcpRuntime = sessionToolSurface
	case sessionToolSurface != nil && MCPManagerInstance != nil:
		mcpRuntime = &mergedSkillToolSurface{
			primary:   sessionToolSurface,
			secondary: runtimeskill.NewMCPAdapter(MCPManagerInstance),
		}
	case sessionToolSurface != nil:
		mcpRuntime = sessionToolSurface
	case MCPManagerInstance != nil:
		mcpRuntime = runtimeskill.NewMCPAdapter(MCPManagerInstance)
	}

	manager := shared
	ownsManager := false
	if manager == nil {
		runtimeConfig, _, err := loadCachedRuntimeConfig(resolveChatRuntimeConfigPath(cfg, session))
		if err != nil {
			return nil, fmt.Errorf("加载 skills runtime 配置失败: %w", err)
		}
		if runtimeConfig == nil {
			runtimeConfig = runtimecfg.DefaultRuntimeConfig()
		}
		runtimeConfig.HotReload.Enabled = false
		if session.Model != "" {
			runtimeConfig.Agent.DefaultModel = session.Model
		}

		manager, err = runtimebootstrap.NewManager(&runtimebootstrap.Options{
			Config:          runtimeConfig,
			SkillDir:        resolvedSkillDirs[0],
			SkillDirs:       resolvedSkillDirs,
			DiscoverOnly:    true,
			MCPManager:      mcpRuntime,
			ProviderConfigs: buildSkillsProviderConfigs(cfg),
		})
		if err != nil {
			return nil, fmt.Errorf("初始化 skills runtime 失败: %w", err)
		}
		ownsManager = true
		// 非标准 skill 文件跳过告警：与长期宿主路径同口径投递动态状态栏。
		reportSkillLoadWarnings(manager)
	}

	if err := bindSessionModelAlias(manager, session); err != nil {
		if ownsManager {
			_ = manager.Stop()
		}
		return nil, err
	}

	binding, err := buildSkillsRuntimeBindingFromManager(cfg, session, mcpRuntime, manager, ownsManager, cliSkillsTopK, cliSkillsMode, nil)
	if err != nil {
		return nil, err
	}
	binding.attachHotReloadRefresh(session)
	return binding, nil
}

// buildSkillsRuntimeBindingFromManager 从已就绪的 manager 构建（或就地刷新）
// 会话的 skill 函数面。
//
// reuse 非 nil 时表示热刷新：原地更新同一个 binding 指针（保持 catalog 与
// session 上已捕获的引用有效），并撤销新集合之外的 skill 函数。
func buildSkillsRuntimeBindingFromManager(cfg *config.Config, session *ChatSession, mcpRuntime runtimeskill.MCPManager, manager *runtimebootstrap.Manager, ownsManager bool, cliSkillsTopK int, cliSkillsMode string, reuse *skillsRuntimeBinding) (*skillsRuntimeBinding, error) {
	catalog := ensureFunctionCatalog(session)
	if catalog == nil || catalog.Registry() == nil || manager == nil {
		return nil, nil
	}
	summaries := manager.Registry().ListSummaries()
	if len(summaries) == 0 {
		// 全部停用/无可用 skill：reuse 模式（热刷新）仍要撤销旧函数面，
		// 否则停用后 /skills 还能选中并执行——假开关。
		if reuse != nil {
			reuse.mu.Lock()
			reuse.count = 0
			reuse.skillFunctions = map[string]*SkillFunction{}
			reuse.skillFunctionsByPath = map[string]*SkillFunction{}
			reuse.skillNameCounts = map[string]int{}
			reuse.roots = append([]string(nil), manager.SkillDirs()...)
			reuse.mu.Unlock()
			catalog.PruneSkillFunctionsExcept(nil)
			return reuse, nil
		}
		if manager.HotReload() == nil {
			if ownsManager {
				_ = manager.Stop()
			}
			return nil, nil
		}
		// 空集合但具备热加载能力（长期宿主）：保留一个空 binding，运行中安装
		// skill 后由 HotReload 回调触发 refresh，无需重启。
		empty := &skillsRuntimeBinding{
			manager:              manager,
			ownsManager:          ownsManager,
			mcpRuntime:           mcpRuntime,
			count:                0,
			exposureTopK:         resolveConfiguredSkillExposureTopK(cfg.SkillsRuntime, cliSkillsTopK),
			exposureMode:         resolveConfiguredSkillExposureMode(cfg.SkillsRuntime, cliSkillsMode),
			catalog:              catalog,
			skillFunctions:       map[string]*SkillFunction{},
			skillFunctionsByPath: map[string]*SkillFunction{},
			skillNameCounts:      map[string]int{},
			roots:                append([]string(nil), manager.SkillDirs()...),
		}
		catalog.PruneSkillFunctionsExcept(nil)
		session.SkillsBinding = empty
		return empty, nil
	}

	sort.Slice(summaries, func(i, j int) bool {
		leftPath := ""
		rightPath := ""
		if summaries[i].Source != nil {
			leftPath = strings.TrimSpace(summaries[i].Source.Path)
		}
		if summaries[j].Source != nil {
			rightPath = strings.TrimSpace(summaries[j].Source.Path)
		}
		if summaries[i].Name == summaries[j].Name {
			return leftPath < rightPath
		}
		return summaries[i].Name < summaries[j].Name
	})

	executor := runtimeskill.NewExecutor(manager.Registry(), mcpRuntime, manager.LLMRuntime())
	// 技能桥必须使用会话当前模型：复用 runtime host 的共享 bootstrap 时，
	// runtime 的默认模型可能是别的模型（曾观测到 claude-3-5-sonnet 被路由到
	// 非会话 provider 并返回 HTTP 500），而用户期望 /skill 与会话模型一致。
	if session != nil {
		executor.SetDefaultModel(session.Model)
	}
	// SK-3：执行前刷新隐式调用判定索引，保证与当前技能面一致。
	executor.RefreshImplicitInvocationIndex()
	skillNameCounts := make(map[string]int, len(summaries))
	for _, summaryItem := range summaries {
		if summaryItem == nil {
			continue
		}
		skillNameCounts[strings.ToLower(strings.TrimSpace(summaryItem.Name))]++
	}
	skillFunctions := make(map[string]*SkillFunction, len(summaries))
	skillFunctionsByPath := make(map[string]*SkillFunction, len(summaries))
	for _, summaryItem := range summaries {
		if summaryItem == nil {
			continue
		}
		summaryRef := summaryItem
		skillRef := summaryRef.ToSkillStub()
		attachDirectToolBridgeSkillHandler(summaryRef, skillRef, mcpRuntime)
		// SK-7：文档模式技能（Codex 格式、无 handler/workflow、无可绑定工具）不注册
		// skill__<name> 函数；正文由 injection path（catalog / /skill 回合）注入上下文，
		// 模型用既有工具完成任务。auto 识别受 skills.document_mode 灰度控制（默认 off）。
		if skillRef.IsDocumentModeEnabled(cfg != nil && cfg.SkillsRuntime != nil && cfg.SkillsRuntime.DocumentModeAuto()) {
			continue
		}
		skillName := summaryRef.Name
		sourcePath := ""
		if summaryRef.Source != nil {
			sourcePath = strings.TrimSpace(summaryRef.Source.Path)
		}
		var resolver func() (*runtimeskill.Skill, error)
		if source := summaryRef.Source; source != nil && sourcePath != "" {
			resolver = func() (*runtimeskill.Skill, error) {
				return skillRef, nil
			}
			// 缓存解析结果：pin 解析与函数执行会重复调用 resolver，文件版本
			// （mtime/size）未变时不再重复读盘 + 解析。
			if loader := manager.Loader(); loader != nil {
				resolver = newSkillSourceResolver(
					loader,
					skillRef,
					sourcePath,
					strings.TrimSpace(source.Dir),
					strings.TrimSpace(source.Layer),
					strings.TrimSpace(source.PromptPath),
				).resolve
			}
		}
		functionName := buildSkillFunctionNameForSummary(summaryRef, skillNameCounts)
		fn := &SkillFunction{
			summary:         summaryRef,
			functionName:    functionName,
			sourcePath:      sourcePath,
			skill:           skillRef,
			skillResolver:   resolver,
			executor:        executor,
			historyProvider: func() []runtimetypes.Message { return runtimeHistorySnapshot(session) },
			contextProvider: func() map[string]interface{} { return cloneSkillContextMap(session.ProfileContext) },
			metadataProvider: func() runtimetypes.Metadata {
				return buildSkillMetadata(session, skillName, functionName, sourcePath)
			},
			skillOutputWindow:   func() int { return skillOutputWindowBytesForConfig(session.Config) },
			invocationPublisher: newSkillInvocationPublisher(session),
		}
		fn.schema = map[string]interface{}{
			"name":        fn.Name(),
			"description": fn.Description(),
			"parameters":  fn.Parameters(),
		}
		catalog.RegisterSkillFunction(fn)
		skillFunctions[fn.functionName] = fn
		if fn.sourcePath != "" {
			skillFunctionsByPath[filepath.Clean(fn.sourcePath)] = fn
		}
	}

	exposureTopK := resolveConfiguredSkillExposureTopK(cfg.SkillsRuntime, cliSkillsTopK)
	var exposureRouter *runtimeskill.Router
	if manager != nil {
		exposureRouter = runtimeskill.NewRouter(manager.Registry())
		exposureRouter.SetMaxResults(resolveSkillExposureTopK(exposureTopK))
		if embeddingRouter := manager.EmbeddingRouter(); embeddingRouter != nil {
			exposureRouter.SetEmbeddingRouter(embeddingRouter)
		}
	}

	binding := reuse
	if binding == nil {
		binding = &skillsRuntimeBinding{}
	}
	// 热刷新路径（reuse != nil）下 binding 对请求线程可见：字段替换必须在
	// 写锁内整体完成，释放后才调用 catalog（锁序：binding → catalog 不嵌套）。
	binding.mu.Lock()
	binding.manager = manager
	binding.ownsManager = ownsManager
	binding.mcpRuntime = mcpRuntime
	binding.count = len(summaries)
	binding.exposureTopK = exposureTopK
	binding.exposureMode = resolveConfiguredSkillExposureMode(cfg.SkillsRuntime, cliSkillsMode)
	binding.exposureRouter = exposureRouter
	binding.catalog = catalog
	binding.skillFunctions = skillFunctions
	binding.skillFunctionsByPath = skillFunctionsByPath
	binding.skillNameCounts = skillNameCounts
	binding.roots = append([]string(nil), manager.SkillDirs()...)
	binding.mu.Unlock()
	if reuse != nil {
		// 热刷新：撤销新集合之外的 skill 函数（停用即不可再被 /skills 选中）。
		catalog.PruneSkillFunctionsExcept(skillFunctionKeepSet(skillFunctions))
		return binding, nil
	}
	catalog.SetSkillsBinding(binding)
	session.SkillsBinding = binding
	return binding, nil
}

// refreshSkillsRuntimeBinding 按当前生效配置的 disabled_skills 重建会话 skill 面。
//
// 顺序不可交换：先让 loader 过滤器 + registry 重建（撤销/恢复注册），再用新的
// summaries 重建函数面并撤销 stale 函数。配置落盘与内存更新由调用方负责。
func refreshSkillsRuntimeBinding(session *ChatSession, cfg *config.Config) error {
	if session == nil || session.SkillsBinding == nil {
		return fmt.Errorf("当前会话没有可刷新的 skills runtime")
	}
	// 串行化刷新：/skills 启停命令与文件监听回调都可能触发重建。
	session.skillsBindingMu.Lock()
	defer session.skillsBindingMu.Unlock()

	binding := session.SkillsBinding
	manager := binding.Manager()
	if manager == nil {
		return fmt.Errorf("当前会话没有可刷新的 skills runtime")
	}
	mcpRuntime := binding.MCPRuntime()
	exposureTopK := binding.ExposureTopK()
	exposureMode := binding.ExposureMode()

	cfg = effectiveChatSkillConfig(cfg, session)
	if cfg == nil {
		return fmt.Errorf("skills 配置不可用")
	}
	if err := manager.ApplySkillNameFilter(runtimeprofileinput.WithDisabledSkills(
		runtimeprofileinput.BuildSkillFilter(session.ProfileSkillSelection),
		disabledSkillNames(cfg),
	)); err != nil {
		return fmt.Errorf("应用 skills 启停名单失败: %w", err)
	}
	_, err := buildSkillsRuntimeBindingFromManager(cfg, session, mcpRuntime, manager, false, exposureTopK, exposureMode, binding)
	return err
}

// attachHotReloadRefresh 把 bootstrap 的 HotReload 事件接到会话级防抖刷新：
// 运行中新增/删除/修改 skill 后，函数面与 /skills 清单无需重启即可更新。
//
// 只对"长期宿主"的 manager 生效（EnableHotReload 开启后才有 HotReload）；
// 一次性扫描的私有 manager 不注册，避免无意义的重建。
func (b *skillsRuntimeBinding) attachHotReloadRefresh(session *ChatSession) {
	manager := b.Manager()
	if manager == nil || session == nil || b.hotReloadAttached {
		return
	}
	hotReload := manager.HotReload()
	if hotReload == nil {
		return
	}
	b.hotReloadAttached = true
	hotReload.AddCallback(func(event *runtimeskill.ReloadEvent) {
		if event == nil {
			return
		}
		switch event.Type {
		case runtimeskill.ReloadEventSkillAdded,
			runtimeskill.ReloadEventSkillUpdated,
			runtimeskill.ReloadEventSkillRemoved:
			session.scheduleSkillsRuntimeRefresh()
		case runtimeskill.ReloadEventError:
			// 运行中的单文件失败（含非标准 skill 文件跳过）只告警：
			// 投递动态状态栏，绝不裸写 stderr 覆盖底部保留区。
			line := strings.TrimSpace(event.Error)
			if line == "" {
				line = "skill 热加载失败: " + strings.TrimSpace(event.FilePath)
			}
			if !strings.HasPrefix(line, "Warning:") {
				line = "Warning: " + line
			}
			if !NotifyChatDiagnostic(line) {
				logpkg.Warnf("%s", line)
			}
		}
	})
}

// scheduleSkillsRuntimeRefresh 把同一会话的多次热加载事件合并为一次防抖刷新。
func (s *ChatSession) scheduleSkillsRuntimeRefresh() {
	if s == nil {
		return
	}
	s.skillsRefreshMu.Lock()
	if s.skillsRefreshTimer != nil {
		s.skillsRefreshTimer.Stop()
	}
	s.skillsRefreshTimer = time.AfterFunc(skillsRuntimeRefreshDebounce, func() {
		s.skillsRefreshMu.Lock()
		s.skillsRefreshTimer = nil
		s.skillsRefreshMu.Unlock()

		cfg := effectiveChatSkillConfig(s.Config, s)
		if cfg == nil {
			return
		}
		if err := refreshSkillsRuntimeBinding(s, cfg); err != nil {
			logpkg.Warnf("skills hot reload refresh failed: %v", err)
		}
	})
	s.skillsRefreshMu.Unlock()
}

func skillFunctionKeepSet(functions map[string]*SkillFunction) map[string]struct{} {
	keep := make(map[string]struct{}, len(functions))
	for name := range functions {
		keep[name] = struct{}{}
	}
	return keep
}

func resolveChatRuntimeConfigPath(cfg *config.Config, session *ChatSession) string {
	if session != nil && strings.TrimSpace(session.RuntimeConfigPath) != "" {
		return strings.TrimSpace(session.RuntimeConfigPath)
	}
	return resolveGlobalRuntimeConfigPath(cfg)
}

// resolveConfiguredSkillDirs 解析生效的 skill 目录集合。
// includeDiscovered=false（--no-skills）时只保留 CLI 显式目录，跳过配置目录、
// Codex 兼容发现、cwd 祖先锚点与 plugin 根。
func resolveConfiguredSkillDirs(cfg *config.SkillsRuntimeConfig, cliSkillDirs []string, includeDiscovered bool) []string {
	return resolveConfiguredSkillDirsForRoot(cfg, cliSkillDirs, includeDiscovered, "", projectScopeAllowed())
}

// resolveConfiguredSkillDirsForRoot is the session-aware variant: project
// discovery is anchored on the session workspace and project scope follows the
// session folder-trust decision.
func resolveConfiguredSkillDirsForRoot(cfg *config.SkillsRuntimeConfig, cliSkillDirs []string, includeDiscovered bool, projectRoot string, projectAllowed bool) []string {
	if !includeDiscovered {
		return appendUniqueExistingDirs(nil, cliSkillDirs)
	}
	projectRoot = strings.TrimSpace(projectRoot)
	if projectRoot == "" {
		if cwd, err := os.Getwd(); err == nil {
			projectRoot = strings.TrimSpace(cwd)
		}
	}
	seen := make(map[string]struct{})
	capacity := len(cliSkillDirs) + 6
	if cfg != nil {
		capacity += 1 + len(cfg.SkillDirs) + len(cfg.ExtraSkillDirs)
	}
	resolved := make([]string, 0, capacity)

	addDir := func(dir string) {
		resolvedDir := resolveExistingPathValue(dir, true)
		if resolvedDir == "" {
			return
		}
		if _, exists := seen[resolvedDir]; exists {
			return
		}
		seen[resolvedDir] = struct{}{}
		resolved = append(resolved, resolvedDir)
	}

	if cfg != nil {
		addDir(cfg.SkillDir)
		for _, dir := range cfg.SkillDirs {
			addDir(dir)
		}
		for _, dir := range cfg.ExtraSkillDirs {
			addDir(dir)
		}
	}
	for _, dir := range cliSkillDirs {
		addDir(dir)
	}
	// Codex 兼容发现无条件参与：用户级标准安装位（~/.agents/skills、
	// ~/.aicli/skills、~/.aicli/agents/skills、~/.aicli/.agents/skills）不能依赖
	// skills_runtime.config_file 显式配置——用户配置的常态是不写 config_file
	//（只写 enabled: true），此前发现分支被整体跳过，用户目录技能永远进不了
	// chat 会话，而 `aicli skills list` 无条件调用同一套发现，两条链路口径分叉。
	// 锚点统一走 aiclipaths.ResolveRuntimeConfigAnchorPath（cwd 优先；显式覆盖
	// 时才用配置文件目录——注意 resolveExistingPathValue 的「可执行文件目录向上
	// 回溯」可能命中另一个工作区的配置，因此只有解析出真实存在的覆盖文件才
	// 用它的目录）。config_file 仅作为 `<config 目录>/skills` 管理层的补充来源。
	resolvedConfigFile := ""
	if cfg != nil {
		if configFile := strings.TrimSpace(cfg.ConfigFile); configFile != "" {
			resolvedConfigFile = resolveExistingPathValue(configFile, false)
		}
	}
	anchorDir := aiclipaths.ResolveRuntimeConfigAnchorPath(resolvedConfigFile)
	if projectAllowed && projectRoot != "" {
		anchorDir = projectRoot
	} else if !projectAllowed {
		// Untrusted project scope: do not let the project workspace (or a
		// project-local config file) reintroduce project discovery through the
		// Codex-compatible anchor. User-home discovery still runs.
		anchorDir = ""
		if resolvedConfigFile != "" && projectRoot != "" {
			if rel, err := filepath.Rel(projectRoot, resolvedConfigFile); err == nil &&
				rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				resolvedConfigFile = ""
			}
		}
	}
	for _, dir := range runtimeskill.DiscoverCodexCompatibleSkillDirs(anchorDir, resolvedConfigFile) {
		addDir(dir)
	}

	// 工作区锚点：进程 cwd（及项目根以内的祖先目录）下的 .agents/skills 必须
	// 无条件参与加载，与 web「Codex skills list」（internal/api/runtimeapi/codex_list.go
	// 以 cwd 为锚点）和文档承诺（仓库 skill 目录默认进入 loader/registry）一致。
	// 只以「配置文件所在目录」为锚点时，配置文件位于 ~/.aicli（用户级配置的
	// 常态）或未配置 config_file 时，<workspace>/.agents/skills 永远不会进入
	// loader/registry，chat 的 skill catalog 恒为 total=0。
	// 扫描范围与 codex 对齐：以项目根（默认 marker .git）为界，不越界到仓库外
	// 的父目录（internal/skill.ProjectAgentsSkillDirs）。
	if projectAllowed && projectRoot != "" {
		for _, dir := range runtimeskill.ProjectAgentsSkillDirs(projectRoot) {
			addDir(dir)
		}
	}

	// Trusted+enabled plugins contribute skill roots into the existing skill loader path.
	return mergeActivePluginSkillDirsForRoot(resolved, projectRoot, projectAllowed)
}

// disabledSkillNames 返回 skills_runtime.disabled_skills 的归一化名单（SK-6）。
// cfg 为 nil 或未配置时返回 nil，调用方据此保持"未配置不改变行为"。
func disabledSkillNames(cfg *config.Config) []string {
	if cfg == nil || cfg.SkillsRuntime == nil {
		return nil
	}
	return cfg.SkillsRuntime.DisabledSkillNames()
}

func bindSessionModelAlias(manager *runtimebootstrap.Manager, session *ChatSession) error {
	if manager == nil || manager.LLMRuntime() == nil || session == nil {
		return nil
	}
	if session.ProviderName == "" || session.Model == "" {
		return nil
	}

	knownProviders := manager.LLMRuntime().ListProviders()
	for _, providerName := range knownProviders {
		if providerName == session.ProviderName {
			return manager.LLMRuntime().RegisterProviderAlias(session.Model, session.ProviderName)
		}
	}
	return nil
}

func buildSkillsProviderConfigs(cfg *config.Config) map[string]*runtimellm.ProviderConfig {
	providerConfigs := make(map[string]*runtimellm.ProviderConfig)
	if cfg == nil {
		return providerConfigs
	}

	retryTuning := runtimellm.RetryTuningFromAgentConfig(cfg)
	retryRules := runtimellm.RetryRulesFromAgentConfig(cfg)

	for name, provider := range cfg.Providers.Items {
		if !provider.Enabled {
			continue
		}

		providerType := provider.GetType()
		if providerType == "" {
			continue
		}

		timeout := provider.Timeout
		if timeout <= 0 {
			timeout = cfg.Providers.Timeout
		}

		maxRetries := runtimellm.ProviderMaxRetriesFromAgentConfig(cfg)

		providerConfigs[name] = &runtimellm.ProviderConfig{
			Type:                  providerType,
			APIKey:                provider.GetAPIKey(),
			BaseURL:               provider.BaseURL,
			APIPath:               provider.APIPath,
			CompatibilityProfile:  provider.Compatibility.Profile,
			Timeout:               timeout,
			MaxRetries:            maxRetries,
			MaxTransportRetries:   runtimellm.ProviderMaxTransportRetriesFromAgentConfig(cfg),
			RetryTuning:           retryTuning,
			RetryRules:            retryRules,
			DefaultModel:          provider.DefaultModel,
			SupportedModels:       append([]string(nil), provider.SupportedModels...),
			ModelMappings:         cloneStringMap(provider.ModelMappings),
			ModelCapabilities:     cloneProviderModelCapabilities(provider.ModelCapabilities),
			Headers:               config.EffectiveProviderHeaders(cfg.Providers.Headers, provider.Headers),
			HeaderMappings:        cloneStringMap(provider.HeaderMappings),
			HeaderMappingRules:    cloneHeaderMappingRules(provider.HeaderMappingRules),
			ResponseMarkerRules:   cloneResponseMarkerRules(provider.ResponseMarkerRules),
			Proxy:                 config.EffectiveProxyConfig(&cfg.Providers.Proxy, provider.Proxy),
			RequestsPerMinute:     provider.RequestsPerMinute,
			StreamReadTimeout:     runtimellm.ProviderStreamReadTimeoutFromAgentConfig(cfg),
			ResponseHeaderTimeout: runtimellm.ProviderResponseHeaderTimeoutFromAgentConfig(cfg),
		}
	}

	return providerConfigs
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}

	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func cloneProviderModelCapabilities(input map[string]config.ModelCapabilitySpec) map[string]config.ModelCapabilitySpec {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]config.ModelCapabilitySpec, len(input))
	for key, value := range input {
		cloned := value
		if len(value.InputModalities) > 0 {
			cloned.InputModalities = append([]string(nil), value.InputModalities...)
		}
		if value.InlineReasoning != nil {
			cloned.InlineReasoning = config.CloneInlineReasoningConfig(value.InlineReasoning)
		}
		output[key] = cloned
	}
	return output
}

func cloneResponseMarkerRules(input []config.ResponseMarkerRule) []config.ResponseMarkerRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]config.ResponseMarkerRule, len(input))
	for i, r := range input {
		output[i] = config.ResponseMarkerRule{
			Models:  append([]string(nil), r.Models...),
			Markers: append([]string(nil), r.Markers...),
		}
	}
	return output
}

func cloneHeaderMappingRules(input []config.HeaderMappingRule) []runtimellm.HeaderMappingRule {
	if len(input) == 0 {
		return nil
	}
	output := make([]runtimellm.HeaderMappingRule, len(input))
	for i, r := range input {
		output[i] = runtimellm.HeaderMappingRule{
			Name:         r.Name,
			Enabled:      r.Enabled,
			Header:       r.Header,
			TargetHeader: r.TargetHeader,
			MatchType:    r.MatchType,
			Match:        r.Match,
			Value:        r.Value,
		}
	}
	return output
}

func buildSkillFunctionName(skillName string) string {
	sanitized := strings.ToLower(strings.TrimSpace(skillName))
	if sanitized == "" {
		return skillFunctionPrefix + "unnamed"
	}

	var builder strings.Builder
	lastUnderscore := false
	for _, r := range sanitized {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if valid {
			builder.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			builder.WriteByte('_')
			lastUnderscore = true
		}
	}

	name := strings.Trim(builder.String(), "_-")
	if name == "" {
		name = "unnamed"
	}

	fullName := skillFunctionPrefix + name
	if len(fullName) <= maxSkillFunctionName {
		return fullName
	}

	hash := fnv.New32a()
	_, _ = hash.Write([]byte(skillName))
	suffix := fmt.Sprintf("_%08x", hash.Sum32())
	baseLimit := maxSkillFunctionName - len(skillFunctionPrefix) - len(suffix)
	if baseLimit < 1 {
		baseLimit = 1
	}

	return skillFunctionPrefix + name[:baseLimit] + suffix
}

func buildSkillFunctionNameForSummary(summary *runtimeskill.SkillSummary, nameCounts map[string]int) string {
	if summary == nil {
		return buildSkillFunctionName("")
	}

	skillName := strings.TrimSpace(summary.Name)
	if skillName == "" {
		return buildSkillFunctionName("")
	}
	countKey := strings.ToLower(skillName)
	if nameCounts == nil || nameCounts[countKey] <= 1 {
		return buildSkillFunctionName(skillName)
	}

	sourcePath := ""
	if summary.Source != nil {
		sourcePath = strings.TrimSpace(summary.Source.Path)
	}
	if sourcePath == "" {
		return buildSkillFunctionName(skillName)
	}

	return buildSkillFunctionNameFromIdentity(skillName, sourcePath)
}

func buildSkillFunctionNameFromIdentity(skillName, identity string) string {
	baseName := buildSkillFunctionName(skillName)
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return baseName
	}

	hash := fnv.New32a()
	_, _ = hash.Write([]byte(filepath.Clean(identity)))
	suffix := fmt.Sprintf("_%08x", hash.Sum32())
	baseLimit := maxSkillFunctionName - len(suffix)
	if baseLimit < 1 {
		baseLimit = 1
	}

	prefix := baseName
	if len(prefix) > baseLimit {
		prefix = prefix[:baseLimit]
	}
	return prefix + suffix
}

func resolveSkillPrompt(args map[string]interface{}) string {
	for _, key := range []string{"prompt", "request", "input", "task"} {
		if value, ok := args[key].(string); ok {
			value = strings.TrimSpace(value)
			if value != "" {
				return value
			}
		}
	}
	return ""
}

func extractMapArg(args map[string]interface{}, key string) map[string]interface{} {
	if args == nil {
		return map[string]interface{}{}
	}
	if value, ok := args[key].(map[string]interface{}); ok && value != nil {
		return cloneSkillContextMap(value)
	}
	return map[string]interface{}{}
}

func mergeSkillContextMaps(base, overlay map[string]interface{}) map[string]interface{} {
	if len(base) == 0 && len(overlay) == 0 {
		return map[string]interface{}{}
	}

	merged := make(map[string]interface{}, len(base)+len(overlay))
	for key, value := range base {
		merged[key] = cloneSkillContextValue(value)
	}
	for key, value := range overlay {
		merged[key] = cloneSkillContextValue(value)
	}
	ensureProfileContextPack(merged)
	return merged
}

func cloneSkillContextMap(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(input))
	for key, value := range input {
		cloned[key] = cloneSkillContextValue(value)
	}
	return cloned
}

func cloneSkillContextValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return cloneSkillContextMap(typed)
	case []interface{}:
		cloned := make([]interface{}, len(typed))
		for index, item := range typed {
			cloned[index] = cloneSkillContextValue(item)
		}
		return cloned
	case []string:
		cloned := make([]string, len(typed))
		copy(cloned, typed)
		return cloned
	default:
		return typed
	}
}

func ensureProfileContextPack(context map[string]interface{}) {
	if len(context) == 0 {
		return
	}

	profilePack := map[string]interface{}{}
	if memoryPath, ok := context["profile_memory_path"].(string); ok && strings.TrimSpace(memoryPath) != "" {
		profilePack["memory_path"] = strings.TrimSpace(memoryPath)
	}
	if notesPath, ok := context["profile_notes_path"].(string); ok && strings.TrimSpace(notesPath) != "" {
		profilePack["notes_path"] = strings.TrimSpace(notesPath)
	}
	if resources, ok := context["profile_resources"].(map[string]interface{}); ok && len(resources) > 0 {
		profilePack["resources"] = cloneSkillContextMap(resources)
	}
	if len(profilePack) == 0 {
		return
	}

	pack, _ := context["context_pack"].(map[string]interface{})
	if pack == nil {
		pack = make(map[string]interface{})
	} else {
		pack = cloneSkillContextMap(pack)
	}
	existingProfile, _ := pack["profile"].(map[string]interface{})
	mergedProfile := cloneSkillContextMap(existingProfile)
	if mergedProfile == nil {
		mergedProfile = make(map[string]interface{})
	}
	for key, value := range profilePack {
		if _, exists := mergedProfile[key]; exists {
			continue
		}
		mergedProfile[key] = cloneSkillContextValue(value)
	}
	pack["profile"] = mergedProfile
	context["context_pack"] = pack
}

func runtimeHistorySnapshot(session *ChatSession) []runtimetypes.Message {
	if session == nil {
		return nil
	}
	if history := cloneRuntimeMessages(session.Messages); len(history) > 0 {
		return history
	}
	return nil
}

func trimRuntimeHistory(history []runtimetypes.Message) []runtimetypes.Message {
	if len(history) <= maxSkillHistoryWindow {
		return history
	}
	return append([]runtimetypes.Message(nil), history[len(history)-maxSkillHistoryWindow:]...)
}

func buildSkillMetadata(session *ChatSession, skillName, functionName, sourcePath string) runtimetypes.Metadata {
	metadata := runtimetypes.NewMetadata()
	metadata.Set("source", "aicli_chat_skill_function")
	metadata.Set("skill_name", skillName)
	// Local CLI skill execution is treated as a trusted host surface.
	metadata.Set("permissions", []string{"*"})

	if session == nil {
		return metadata
	}
	if session.ProviderName != "" {
		metadata.Set("provider", session.ProviderName)
	}
	if session.Model != "" {
		metadata.Set("model", session.Model)
	}
	if session.Stream {
		metadata.Set("chat_stream", true)
	}
	if strings.TrimSpace(functionName) != "" {
		metadata.Set("skill_function_name", functionName)
	}
	if strings.TrimSpace(sourcePath) != "" {
		metadata.Set("skill_path", filepath.Clean(strings.TrimSpace(sourcePath)))
	}

	return metadata
}

func resolveConfiguredSkillExposureTopK(cfg *config.SkillsRuntimeConfig, cliTopK int) int {
	if cliTopK > 0 {
		return cliTopK
	}
	if cfg == nil || cfg.AICLISkillExposureTopK <= 0 {
		return defaultSkillExposureK
	}
	return cfg.AICLISkillExposureTopK
}

func resolveConfiguredSkillExposureMode(cfg *config.SkillsRuntimeConfig, cliMode string) string {
	if mode := normalizeSkillExposureMode(cliMode); mode != "" {
		return mode
	}
	if cfg == nil {
		return skillExposureAuto
	}
	if mode := normalizeSkillExposureMode(cfg.AICLISkillExposureMode); mode != "" {
		return mode
	}
	return skillExposureAuto
}

func normalizeSkillExposureMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return ""
	case skillExposureAuto:
		return skillExposureAuto
	case skillExposurePrefer:
		return skillExposurePrefer
	case skillExposureOnly:
		return skillExposureOnly
	default:
		return skillExposureAuto
	}
}

func resolveSkillExposureTopK(topK int) int {
	if topK > 0 {
		return topK
	}
	return defaultSkillExposureK
}

func deriveRoutingPrompt(messages []runtimetypes.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if strings.TrimSpace(msg.Role) != "user" {
			continue
		}
		if trimmed := strings.TrimSpace(msg.Content); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func extractPreviouslyCalledSkillFunctions(messages []runtimetypes.Message) map[string]struct{} {
	result := make(map[string]struct{})
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			name := strings.TrimSpace(call.Name)
			if strings.HasPrefix(name, skillFunctionPrefix) {
				result[name] = struct{}{}
			}
		}
	}
	return result
}

func analyzeRequestFunctionSchemas(session *ChatSession, prompt string) ([]map[string]interface{}, *skillExposureDetails) {
	catalog := ensureFunctionCatalog(session)
	if session == nil || catalog == nil || catalog.Registry() == nil {
		return nil, nil
	}

	selection, exposureDetails := catalog.SelectRequestFunctions(session, prompt)
	if selection == nil {
		return nil, exposureDetails
	}
	return cloneFunctionSchemas(selection.Schemas), exposureDetails
}

func buildRequestFunctionSchemas(session *ChatSession, prompt string) []map[string]interface{} {
	schemas, _ := analyzeRequestFunctionSchemas(session, prompt)
	return schemas
}

func buildFunctionExposureReport(catalog *aicliFunctionCatalog, prompt string, selection *aicliFunctionSelection, details *skillExposureDetails) *aicliFunctionExposureReport {
	if catalog == nil && selection == nil && details == nil {
		return nil
	}

	report := &aicliFunctionExposureReport{
		Prompt: strings.TrimSpace(prompt),
	}
	if catalog != nil {
		report.CatalogStats = catalog.Stats()
	}
	if selection != nil {
		report.Mode = selection.Mode
		report.IncludeBuiltin = selection.IncludeBuiltin
		report.BuiltinFunctions = append([]string(nil), selection.BuiltinFunctions...)
		report.SkillFunctions = append([]string(nil), selection.SkillFunctions...)
		report.FinalFunctionNames = append([]string(nil), selection.FinalFunctionNames...)
	}
	if details != nil {
		if report.Mode == "" {
			report.Mode = details.Mode
		}
		report.TopK = details.TopK
		report.RoutingPrompt = details.RoutingPrompt
		report.ExplicitMentions = append([]string(nil), details.ExplicitMentions...)
		report.PreviouslyCalled = append([]string(nil), details.PreviouslyCalled...)
		report.Candidates = append([]skillExposureCandidate(nil), details.Candidates...)
		report.RoutedSkills = append([]string(nil), details.ExposedFunctions...)
		if report.Prompt == "" {
			report.Prompt = details.RoutingPrompt
		}
	}
	return report
}

func buildFunctionExposureReportForPrompt(session *ChatSession, prompt string) *aicliFunctionExposureReport {
	catalog := ensureFunctionCatalog(session)
	if session == nil || catalog == nil || catalog.Registry() == nil {
		return nil
	}
	selection, details := catalog.SelectRequestFunctions(session, prompt)
	return buildFunctionExposureReport(catalog, prompt, selection, details)
}

func buildToolLoopRequestMetadataFromExposureReport(report *aicliFunctionExposureReport) map[string]interface{} {
	if report == nil {
		return nil
	}
	metadata := runtimeskill.BuildSkillExposureMetadata(buildSkillExposureProjectionFromReport(report))
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	metadata["executor_path"] = "shared"
	if len(report.FinalFunctionNames) > 0 {
		metadata["tool_surface"] = map[string]interface{}{
			"count": len(report.FinalFunctionNames),
			"names": append([]string(nil), report.FinalFunctionNames...),
		}
	}
	return metadata
}

func buildSkillExposureProjectionFromReport(report *aicliFunctionExposureReport) runtimeskill.ExposureProjection {
	projection := runtimeskill.ExposureProjection{}
	if report == nil {
		return projection
	}

	projection.Mode = report.Mode
	projection.IncludeBuiltin = report.IncludeBuiltin
	projection.BuiltinFunctions = append([]string(nil), report.BuiltinFunctions...)
	projection.SkillFunctions = append([]string(nil), report.SkillFunctions...)
	projection.FinalFunctionNames = append([]string(nil), report.FinalFunctionNames...)
	projection.TopK = report.TopK
	projection.RoutedSkills = append([]string(nil), report.RoutedSkills...)
	projection.ExplicitMentions = append([]string(nil), report.ExplicitMentions...)
	projection.PreviouslyCalled = append([]string(nil), report.PreviouslyCalled...)
	projection.CatalogTotalFunctions = report.CatalogStats.TotalFunctions
	projection.CatalogBuiltinTools = report.CatalogStats.BuiltinTools
	projection.CatalogSkillFunctions = report.CatalogStats.SkillFunctions
	projection.BuiltinFunctionCount = len(report.BuiltinFunctions)
	projection.SkillFunctionCount = len(report.SkillFunctions)
	projection.FinalFunctionCount = len(report.FinalFunctionNames)
	projection.RoutedSkillCount = len(report.RoutedSkills)
	projection.CandidateCount = len(report.Candidates)
	if len(report.Candidates) > 0 {
		projection.Candidates = make([]runtimeskill.ExposureCandidate, 0, len(report.Candidates))
		for _, candidate := range report.Candidates {
			projection.Candidates = append(projection.Candidates, runtimeskill.ExposureCandidate{
				FunctionName: candidate.FunctionName,
				SkillName:    candidate.SkillName,
				Score:        candidate.Score,
				MatchedBy:    candidate.MatchedBy,
				Details:      candidate.Details,
			})
		}
	}

	return projection
}

func formatSkillExposureDebug(report *aicliFunctionExposureReport) string {
	if report == nil {
		return "[skills-debug] no function exposure details"
	}

	lines := make([]string, 0, 16)
	lines = append(lines, fmt.Sprintf("[skills-debug] catalog total=%d builtin=%d skills=%d",
		report.CatalogStats.TotalFunctions, report.CatalogStats.BuiltinTools, report.CatalogStats.SkillFunctions))
	if report.Mode != "" || report.IncludeBuiltin || len(report.FinalFunctionNames) > 0 {
		lines = append(lines, fmt.Sprintf("[skills-debug] request mode=%s include_builtin=%t total_exposed=%d",
			report.Mode, report.IncludeBuiltin, len(report.FinalFunctionNames)))
		if len(report.BuiltinFunctions) == 0 {
			lines = append(lines, "[skills-debug] builtin_exposed=<none>")
		} else {
			lines = append(lines, fmt.Sprintf("[skills-debug] builtin_exposed=%s", strings.Join(report.BuiltinFunctions, ", ")))
		}
		if len(report.SkillFunctions) == 0 {
			lines = append(lines, "[skills-debug] skill_exposed=<none>")
		} else {
			lines = append(lines, fmt.Sprintf("[skills-debug] skill_exposed=%s", strings.Join(report.SkillFunctions, ", ")))
		}
		if len(report.FinalFunctionNames) == 0 {
			lines = append(lines, "[skills-debug] final_functions=<none>")
		} else {
			lines = append(lines, fmt.Sprintf("[skills-debug] final_functions=%s", strings.Join(report.FinalFunctionNames, ", ")))
		}
	}
	if report.TopK <= 0 && report.RoutingPrompt == "" && len(report.ExplicitMentions) == 0 && len(report.PreviouslyCalled) == 0 && len(report.Candidates) == 0 && len(report.RoutedSkills) == 0 {
		return strings.Join(lines, "\n")
	}
	lines = append(lines, fmt.Sprintf("[skills-debug] route mode=%s top_k=%d", report.Mode, report.TopK))
	if report.RoutingPrompt != "" {
		lines = append(lines, fmt.Sprintf("[skills-debug] routing_prompt=%q", report.RoutingPrompt))
	}
	if len(report.ExplicitMentions) > 0 {
		lines = append(lines, fmt.Sprintf("[skills-debug] explicit=%s", strings.Join(report.ExplicitMentions, ", ")))
	}
	if len(report.PreviouslyCalled) > 0 {
		lines = append(lines, fmt.Sprintf("[skills-debug] previous=%s", strings.Join(report.PreviouslyCalled, ", ")))
	}
	if len(report.Candidates) == 0 {
		lines = append(lines, "[skills-debug] candidates=<none>")
	} else {
		for _, candidate := range report.Candidates {
			line := fmt.Sprintf("[skills-debug] candidate=%s skill=%s score=%.3f matched_by=%s",
				candidate.FunctionName, candidate.SkillName, candidate.Score, candidate.MatchedBy)
			if candidate.Details != "" {
				line += fmt.Sprintf(" details=%q", candidate.Details)
			}
			lines = append(lines, line)
		}
	}
	if len(report.RoutedSkills) == 0 {
		lines = append(lines, "[skills-debug] routed_skills=<none>")
	} else {
		lines = append(lines, fmt.Sprintf("[skills-debug] routed_skills=%s", strings.Join(report.RoutedSkills, ", ")))
	}
	return strings.Join(lines, "\n")
}

func (b *skillsRuntimeBinding) orderedSkillFunctionNames() []string {
	if b == nil {
		return nil
	}
	if b.catalog != nil {
		if names := b.catalog.SkillFunctionNames(); len(names) > 0 {
			return names
		}
	}
	skillFunctions := b.SkillFunctions()
	names := make([]string, 0, len(skillFunctions))
	for name := range skillFunctions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (b *skillsRuntimeBinding) schemaForSkillFunction(name string) map[string]interface{} {
	if b == nil || name == "" {
		return nil
	}
	if b.catalog != nil {
		if schema := b.catalog.SkillSchema(name); len(schema) > 0 {
			return schema
		}
	}
	fn, ok := b.SkillFunctions()[name]
	if !ok || fn == nil {
		return nil
	}
	return fn.Schema()
}

func refreshBuiltinFunctionSchemas(session *ChatSession) {
	catalog := ensureFunctionCatalog(session)
	if session == nil || catalog == nil {
		return
	}
	session.BuiltinSchemas = catalog.BuiltinSchemas()
}

func ensureBuiltinFunctionSchemas(session *ChatSession) []map[string]interface{} {
	catalog := ensureFunctionCatalog(session)
	if session == nil || catalog == nil || catalog.Registry() == nil {
		return nil
	}
	if schemas := catalog.BuiltinSchemas(); len(schemas) > 0 {
		return schemas
	}
	refreshBuiltinFunctionSchemas(session)
	return catalog.BuiltinSchemas()
}

func cloneFunctionSchemas(input []map[string]interface{}) []map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	output := make([]map[string]interface{}, 0, len(input))
	for _, item := range input {
		output = append(output, cloneFunctionSchema(item))
	}
	return output
}

func cloneFunctionSchema(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]interface{}, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
