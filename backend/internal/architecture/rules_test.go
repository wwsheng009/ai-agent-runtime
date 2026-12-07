package architecture

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"sort"
	"strings"
)

// ---------------------------------------------------------------------------
// 规则集
// ---------------------------------------------------------------------------
//
// 每个 rule 对应 docs/plan/supervision-architecture-convergence-plan-20261206.md
// 第 5.1 节的一条断言。policy 决定门禁强度：
//
//	"ratchet"  债务只允许减少（与基线比较）
//	"zero"     当前必须为 0
//	"freeze:N" 上限 N（用于冻结既有开关数量）
//
// 任何 violation 带 Hard=true 时无视基线与策略直接失败，用于"必须立即为 0"的子项。

var (
	// A1：终态/闭合类谓词的命名特征。
	terminalityNameRe = regexp.MustCompile(`(?i)(terminal|closed|finished|settled)`)

	// A2：义务身份被编码成字符串标签。
	obligationTagLits       = map[string]bool{"agent_session:": true, "team:": true, "job:": true}
	obligationPrefixIdentRe = regexp.MustCompile(`ObligationPrefix$`)
	obligationTagHelperRe   = regexp.MustCompile(`^(Is(AgentSession|Team|BackgroundJob)Obligation|(AgentSession|Team|BackgroundJob|Subject)IDFromObligation)$`)

	// A3：外部包状态常量的命名特征。
	statusNameRe  = regexp.MustCompile(`(?i)(Status|State|Phase)$`)
	statusValueRe = regexp.MustCompile(`(?i)(Queued|Running|Parked|Completed|CompletedWithFailures|Failed|FailedWithResult|Canceled|Cancelled|TimedOut|Orphaned|OrphanSuspected|Succeeded|Abandoned|Rejected|Superseded|Pending|Ready|Blocked|Done|Active|Stale|Closed|Settled|Consumed|Claimed|Submitted|Released|Skipped|Starting|WaitingApproval|WaitingInput|CancelRequested|Canceling|PartiallyCompleted|ReclaimPending|Paused|Archived|Published|Draft|Idle|Busy|Offline|Healthy|Stalled|Invalid|Unresolved|Recovered|Deferred|Acknowledged|Actioned|Unacknowledged|Exhausted|Terminated)$`)

	// A5：绕过唯一转移函数、直接写状态列的 SQL。
	sqlStatusWriteRe = regexp.MustCompile(`(?i)\bSET\s+(status|state|delivery_state|phase)\s*=`)

	// A4：健康/停滞判定函数名（Phase 6 应收敛为 1 个 Judge）。
	healthJudgeNameRe = regexp.MustCompile(`^(Judge|runHealthy|progressStalled|EvaluateAlerts|MisKillCandidates\w*|ComputeRuntimeCancelMetrics\w*|evaluateRunLadder|watchdogForceTerminal)$`)

	// A6：只约束配置类结构上的开关；DTO/载荷上的 *bool（例如
	// ReadResultPayload.EOF）表达的是"字段是否给出"，不是兼容开关，不在禁令 P1 范围内。
	configStructNameRe = regexp.MustCompile(`Config$`)
)

// foreignPkgs 是"状态定义在别处"的包；A3 只统计对这些包状态常量的比较。
var foreignPkgs = map[string]bool{
	"supervision":   true,
	"subagentbatch": true,
	"team":          true,
	"agentcontrol":  true,
	"agent":         true,
	"agentresult":   true,
	"agentstatus":   true,
	"background":    true,
	"events":        true,
}

// modulePrefix 用于判定 import 是否指向本仓库。
const modulePrefix = "github.com/wwsheng009/ai-agent-runtime/"

type ruleResult struct {
	violations []violation
	notes      []string
}

type rule struct {
	id     string
	title  string
	policy string
	why    string
	run    func(*corpus) ruleResult
}

func allRules() []rule {
	return []rule{
		{"A1", "同一状态类型只能有一个终态谓词", "ratchet",
			"team.TaskStatus 有 3 个终态谓词（2 个在用、1 个死代码），其中两个对 cancelled 给出不同答案，已造成 task 无法进入/离开 cancelled 的死锁。",
			ruleA1},
		{"A2", "义务身份不得用字符串前缀分派", "ratchet",
			"I-2：义务应是 Obligation{Kind,ID} 类型。前缀分派使新增义务族必然漏改，且编译器无法发现。",
			ruleA2},
		{"A3", "跨包状态比较必须收敛到 phaseFrom* 适配器", "ratchet",
			"I-3：109 处跨词汇转换点，任何状态语义修正都要人工核对 109 处。Phase 3 后目标 ≤ 8。",
			ruleA3},
		{"A4", "健康/停滞判定必须单源", "ratchet",
			"现有 5 处独立判定（阶梯 / alerts / snapshot / metrics / watchdog），阈值各不相同，同一 run 可同时被判为 stalled 与 healthy。Phase 6 后目标 1。",
			ruleA4},
		{"A5", "状态列写入必须走唯一转移函数", "ratchet",
			"7 处内联 allowed-from 集合写在 SQL 里，状态机因此无法被穷举测试。",
			ruleA5},
		{"A6", "禁止新增兼容开关（三态 *bool）", "freeze:6",
			"禁令 P1。6 个三态开关的 nil 语义不一致（TurnEndCheck nil=关，其余 nil=开），行为已无法从代码推断。",
			ruleA6},
		{"A7", "依赖方向：控制面不得反向依赖存储与宿主", "ratchet",
			"supervision 有 11 个文件 import subagentbatch（存储包）；反向依赖让控制面与持久化无法独立演化。",
			ruleA7},
		{"A8", "不得存在无引用的未导出函数", "ratchet",
			"isAgentControlClosedTaskStatus 与 IsTerminalTaskStatus 语义重复且 0 调用点，是重复谓词的直接证据。",
			ruleA8},
		{"A9", "无类型字符串常量必须逐批收敛", "ratchet",
			"状态复杂度不取决于行数，而取决于「有多少个词、它们有没有类型」。本仓库 630 个字符串常量中 463 个无类型（73%），" +
				"任意两个不同的词可以互相比较且编译通过——这正是 82 处跨包状态比较能存在的原因。给词表加类型会让错误比较变成编译错误。",
			ruleA9},
	}
}

// ---------------------------------------------------------------------------
// A1
// ---------------------------------------------------------------------------

func ruleA1(c *corpus) ruleResult {
	var res ruleResult
	type groupKey struct{ pkg, typ string }
	groups := map[groupKey][]violation{}

	for _, f := range c.prodFiles("internal/supervision", "internal/subagentbatch", "internal/team", "internal/agentcontrol", "internal/agent") {
		pkg := f.ast.Name.Name
		walkFuncs(f, func(fn *ast.FuncDecl) {
			if fn.Body == nil || !returnsSingleBool(fn) || !terminalityNameRe.MatchString(fn.Name.Name) {
				return
			}
			typ, named := funcSubjectType(fn)
			if !named {
				res.notes = append(res.notes,
					fmt.Sprintf("未类型化终态谓词（登记，不门禁）: %s:%d %s.%s(%s)", f.rel, c.pos(fn).Line, pkg, fn.Name.Name, typ))
				return
			}
			v := c.violationAt("A1", f, fn.Name, fmt.Sprintf("%s.%s", pkg, fn.Name.Name))
			k := groupKey{pkg, typ}
			groups[k] = append(groups[k], v)
		})
	}

	for k, vs := range groups {
		if len(vs) <= 1 {
			continue
		}
		sortViolations(vs)
		var names []string
		for _, v := range vs {
			names = append(names, v.Detail)
		}
		for _, v := range vs {
			v.Detail = fmt.Sprintf("类型 %s.%s 上有 %d 个终态谓词 [%s]",
				k.pkg, k.typ, len(vs), strings.Join(names, ", "))
			res.violations = append(res.violations, v)
		}
	}
	sortViolations(res.violations)
	sort.Strings(res.notes)
	return res
}

// ---------------------------------------------------------------------------
// A2
// ---------------------------------------------------------------------------

func ruleA2(c *corpus) ruleResult {
	var res ruleResult
	for _, f := range c.prodFiles() {
		walkAll(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "strings" &&
					(sel.Sel.Name == "HasPrefix" || sel.Sel.Name == "TrimPrefix") && len(call.Args) == 2 {
					if tag, ok := obligationTagArg(call.Args[1]); ok {
						res.violations = append(res.violations, c.violationAt("A2", f, call,
							fmt.Sprintf("strings.%s 按义务标签分派 %q", sel.Sel.Name, tag)))
					}
				}
			}
			if id, ok := call.Fun.(*ast.Ident); ok && obligationTagHelperRe.MatchString(id.Name) {
				res.violations = append(res.violations, c.violationAt("A2", f, call, "义务标签 helper: "+id.Name))
			}
			return true
		})
	}
	sortViolations(res.violations)
	return res
}

func obligationTagArg(e ast.Expr) (string, bool) {
	if lit, ok := unquoteStringLit(e); ok {
		if obligationTagLits[lit] {
			return lit, true
		}
		return "", false
	}
	if id, ok := e.(*ast.Ident); ok && obligationPrefixIdentRe.MatchString(id.Name) {
		return id.Name, true
	}
	return "", false
}

// ---------------------------------------------------------------------------
// A3
// ---------------------------------------------------------------------------

func ruleA3(c *corpus) ruleResult {
	var res ruleResult
	files := c.prodFiles()
	// 适配器白名单：唯一允许直接消费外部状态词汇的位置。
	allow := enclosingFuncRanges(c, files, func(name string) bool {
		return strings.HasPrefix(name, "phaseFrom") || strings.HasPrefix(name, "PhaseFrom")
	})

	for _, f := range files {
		selfPkg := f.ast.Name.Name
		walkAll(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				if x.Op != token.EQL && x.Op != token.NEQ {
					return true
				}
				for _, side := range []ast.Expr{x.X, x.Y} {
					sel, ok := side.(*ast.SelectorExpr)
					if !ok {
						continue
					}
					if name, ok := foreignStatus(sel, selfPkg); ok && !inRanges(sel.Pos(), allow) {
						res.violations = append(res.violations, c.violationAt("A3", f, sel, "跨包状态比较 "+name))
					}
				}
			case *ast.CaseClause:
				for _, e := range x.List {
					sel, ok := e.(*ast.SelectorExpr)
					if !ok {
						continue
					}
					if name, ok := foreignStatus(sel, selfPkg); ok && !inRanges(sel.Pos(), allow) {
						res.violations = append(res.violations, c.violationAt("A3", f, sel, "跨包状态 case "+name))
					}
				}
			}
			return true
		})
	}
	sortViolations(res.violations)
	return res
}

func foreignStatus(sel *ast.SelectorExpr, selfPkg string) (string, bool) {
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || !foreignPkgs[pkg.Name] || pkg.Name == selfPkg {
		return "", false
	}
	name := sel.Sel.Name
	if !statusNameRe.MatchString(name) && !statusValueRe.MatchString(name) {
		return "", false
	}
	return pkg.Name + "." + name, true
}

// ---------------------------------------------------------------------------
// A4
// ---------------------------------------------------------------------------

func ruleA4(c *corpus) ruleResult {
	var res ruleResult
	for _, f := range c.prodFiles("internal/supervision") {
		walkFuncs(f, func(fn *ast.FuncDecl) {
			if fn.Body == nil || !healthJudgeNameRe.MatchString(fn.Name.Name) {
				return
			}
			res.violations = append(res.violations, c.violationAt("A4", f, fn.Name, "健康判定函数: "+fn.Name.Name))
		})
	}
	sortViolations(res.violations)
	return res
}

// ---------------------------------------------------------------------------
// A5
// ---------------------------------------------------------------------------

func ruleA5(c *corpus) ruleResult {
	var res ruleResult
	for _, f := range c.prodFiles("internal/supervision", "internal/subagentbatch") {
		walkAll(f, func(n ast.Node) bool {
			s, ok := unquoteStringLit(n)
			if !ok {
				return true
			}
			if sqlStatusWriteRe.MatchString(s) {
				res.violations = append(res.violations, c.violationAt("A5", f, n, "SQL 直接写状态列（绕过唯一转移函数）"))
			}
			return true
		})
	}
	sortViolations(res.violations)
	return res
}

// ---------------------------------------------------------------------------
// A6
// ---------------------------------------------------------------------------

func ruleA6(c *corpus) ruleResult {
	var res ruleResult
	seen := map[string][]violation{}
	for _, f := range c.prodFiles("internal/supervision") {
		for _, d := range f.ast.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !configStructNameRe.MatchString(ts.Name.Name) {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range st.Fields.List {
					if !isBoolPointer(field.Type) {
						continue
					}
					for _, name := range field.Names {
						v := c.violationAt("A6", f, name,
							fmt.Sprintf("%s.%s *bool", ts.Name.Name, name.Name))
						seen[name.Name] = append(seen[name.Name], v)
					}
				}
			}
		}
	}
	for name, vs := range seen {
		sortViolations(vs)
		if len(vs) > 1 {
			var where []string
			for _, v := range vs {
				where = append(where, v.Detail)
			}
			res.notes = append(res.notes,
				fmt.Sprintf("同名开关在多个结构重复定义 %s: %s", name, strings.Join(where, " | ")))
		}
		// 每个开关名只计一次（上限针对"概念"而非"字段出现次数"）。
		res.violations = append(res.violations, vs[0])
	}
	sortViolations(res.violations)
	sort.Strings(res.notes)
	return res
}

func isBoolPointer(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && id.Name == "bool"
}

// ---------------------------------------------------------------------------
// A7
// ---------------------------------------------------------------------------

func ruleA7(c *corpus) ruleResult {
	var res ruleResult
	for _, f := range c.prodFiles("internal/supervision") {
		imports := map[string]bool{}
		for _, spec := range f.ast.Imports {
			path, ok := unquoteStringLit(spec.Path)
			if !ok || !strings.HasPrefix(path, modulePrefix) {
				continue
			}
			imports[strings.TrimPrefix(path, modulePrefix)] = true
		}
		for path := range imports {
			switch path {
			case "internal/team", "internal/agentcontrol", "internal/agent",
				"internal/chat", "internal/chatcore", "internal/agentresult",
				"internal/toolbroker", "internal/api", "internal/runtimeapi":
				res.violations = append(res.violations, violation{
					Rule: "A7", File: f.rel, Line: 1, Hard: true,
					Detail: "控制面反向依赖宿主/上层包: " + path,
				})
			case "internal/subagentbatch":
				res.violations = append(res.violations, violation{
					Rule: "A7", File: f.rel, Line: 1,
					Detail: "控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型）",
				})
			}
		}
	}
	sortViolations(res.violations)
	return res
}

// ---------------------------------------------------------------------------
// A9
// ---------------------------------------------------------------------------

// ruleA9 统计"无类型的字符串常量"数量。
//
// 这是状态复杂度的代理指标（proxy）：常量多不等于状态多，但没有类型的字符串
// 常量意味着任意两个词可以互相比较、互相赋值且编译器无从发现。给一个常量块
// 加上命名类型（type Xxx string），那一块的所有比较就获得编译期检查。
//
// 为什么不能直接"删掉"它：463 个无类型常量里绝大多数是活的（0 个死常量），
// 只能靠"给类型 + 合并同义词"收敛，不能靠删除。这也是 Phase 0 之前只在
// "净删率"上打转、却一直动不了状态轴的原因——收紧类型的动作会增加行数。
func ruleA9(c *corpus) ruleResult {
	var res ruleResult
	for _, f := range c.prodFiles(scanPackages...) {
		for _, d := range f.ast.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			carryTyped := false
			for _, s := range gd.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if vs.Type != nil {
					carryTyped = true
				}
				isString := false
				for _, v := range vs.Values {
					if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						isString = true
					}
				}
				if !isString || vs.Type != nil || carryTyped {
					continue
				}
				for _, n := range vs.Names {
					res.violations = append(res.violations,
						c.violationAt("A9", f, n, "无类型字符串常量: "+n.Name))
				}
			}
		}
	}
	sortViolations(res.violations)
	return res
}

func ruleA8(c *corpus) ruleResult {
	var res ruleResult
	dirs := []string{"internal/supervision", "internal/subagentbatch", "internal/team", "internal/agentcontrol"}

	// 统计每个目录内所有标识符出现次数（含测试文件：仅被测试引用不算死代码）。
	counts := map[string]map[string]int{}
	for _, f := range c.files {
		m := counts[f.dir]
		if m == nil {
			m = map[string]int{}
			counts[f.dir] = m
		}
		walkAll(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				m[id.Name]++
			}
			return true
		})
	}

	for _, f := range c.prodFiles(dirs...) {
		m := counts[f.dir]
		walkFuncs(f, func(fn *ast.FuncDecl) {
			if fn.Recv != nil || fn.Body == nil {
				return
			}
			name := fn.Name.Name
			if name == "init" || name == "main" || ast.IsExported(name) {
				return
			}
			// 声明本身贡献 1 次出现；只有未被引用才会是 1。
			if m[name] <= 1 {
				res.violations = append(res.violations, c.violationAt("A8", f, fn.Name, "无引用的未导出函数: "+name))
			}
		})
	}
	sortViolations(res.violations)
	return res
}
