package architecture

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 支持 -args 传参，避免依赖 shell 的 VAR=value 语法（Windows cmd 不支持）。
var (
	flagUpdate = flag.Bool("arch-update", false, "重建架构债务基线")
	flagReport = flag.Bool("arch-report", false, "生成债务登记到 docs/plan/supervision-debt-register.generated.md")
	flagStrict = flag.Bool("arch-strict", false, "严格模式：任何债务增加都失败（CI 使用）")
)

func updateRequested() bool {
	return *flagUpdate || os.Getenv("ARCH_UPDATE") != ""
}

func reportRequested() bool {
	return *flagReport || os.Getenv("ARCH_REPORT") != ""
}

// strictMode 决定"债务增加"是失败还是告警。
//
// 本地工作区常有并发改动（本仓库实测同一时刻 80+ 个未提交文件），
// 若默认严格，开发者会被他人未提交的在途改动阻断；因此：
//
//	本地 go test ./...                  → 宽松（告警），不阻断
//	make arch-check / CI（-arch-strict）→ 严格（失败）
//
// 两者使用同一基线，因此不会出现"本地绿、CI 红"的语义差异：
// 宽松模式只是把 CI 会失败的项打印出来。
func strictMode() bool {
	return *flagStrict || os.Getenv("ARCH_STRICT") != ""
}

// baselineRel 相对于 backend/。基线是"棘轮"的锚点：债务只允许减少。
const baselineRel = "internal/architecture/arch_baseline.json"

type ruleBaseline struct {
	Title  string         `json:"title"`
	Policy string         `json:"policy"`
	Total  int            `json:"total"`
	ByFile map[string]int `json:"by_file,omitempty"`
}

type baselineFile struct {
	Note  string                  `json:"note"`
	Rules map[string]ruleBaseline `json:"rules"`
}

// TestArchitectureInvariants 是 Phase 0 的门禁。
//
// 三种运行方式：
//
//	go test ./internal/architecture                          # 门禁（CI 必过）
//	ARCH_UPDATE=1 go test ./internal/architecture            # 重建基线（make arch-baseline）
//	ARCH_REPORT=<path> go test ./internal/architecture       # 生成债务登记（make arch-report）
func TestArchitectureInvariants(t *testing.T) {
	c := loadCorpus(t)
	rules := allRules()

	results := make(map[string]ruleResult, len(rules))
	for _, r := range rules {
		results[r.id] = r.run(c)
	}

	for _, dir := range c.missing {
		t.Logf("注意: 扫描包不存在，已跳过: %s", dir)
	}

	// 基线必须与代码在同一个提交里，否则门禁会把"他人的在途改动"报成本次回归。
	// 扫描外部快照（ARCH_ROOT）时不做该检查：那不是工作区。
	if !snapshotMode() {
		if dirty := gitDirtyScannedPaths(); len(dirty) > 0 {
			shown := dirty
			if len(shown) > 5 {
				shown = shown[:5]
			}
			t.Logf("提示: 被扫描包存在 %d 个未提交改动（例如 %s）。基线与代码必须同提交；"+
				"若失败项落在这些文件上，请先提交改动再 make arch-baseline。",
				len(dirty), strings.Join(shown, ", "))
		}
	}

	if updateRequested() {
		writeBaseline(t, rules, results)
		t.Logf("已重建架构债务基线 %s —— 请在 PR 中 review 该文件的差异，基线只允许单调下降", baselineRel)
		return
	}

	base, ok := loadBaseline(t)
	if !ok {
		t.Fatalf("缺少基线文件 %s；首次接入或删除债务后请执行: make arch-baseline", baselineRel)
	}

	if reportRequested() {
		path := filepath.Join(backendRoot, "..", "docs", "plan", "supervision-debt-register.generated.md")
		writeReport(t, path, rules, results, base)
		t.Logf("债务登记已写入: %s", path)
	}

	strict := strictMode()
	var failures, warnings []string
	for _, r := range rules {
		f, w := checkRule(t, r, results[r.id], base.Rules[r.id], strict)
		failures = append(failures, f...)
		warnings = append(warnings, w...)
	}

	if len(warnings) > 0 {
		t.Logf("宽松模式（本地）：以下 %d 项债务增加仅告警；CI/严格模式（make arch-check）会失败：\n%s",
			len(warnings), strings.Join(warnings, "\n"))
	}

	if len(failures) > 0 {
		t.Fatalf("架构不变量被破坏（%d 项）:\n\n%s\n\n"+
			"修复方式见 docs/plan/supervision-architecture-convergence-plan-20261206.md 第 2 节（五条禁令）。\n"+
			"若本次改动**确实**减少了债务，请执行 make arch-baseline 并 review 基线差异（基线与代码必须同提交）。",
			len(failures), strings.Join(failures, "\n"))
	}
	t.Logf("架构不变量全部通过（%d 条规则）", len(rules))
}

// checkRule 按规则策略判定。
//
// Hard 违规永远失败；其余按 policy 处理，并且：
//   - strict=true（CI / make arch-check）：债务增加即失败；
//   - strict=false（本地 go test）：债务增加只告警，避免被他人未提交的在途改动阻断。
func checkRule(t *testing.T, r rule, res ruleResult, b ruleBaseline, strict bool) (failures, warnings []string) {
	t.Helper()
	kind, limit := parsePolicy(r.policy)

	// Hard 违规无视基线与策略。
	for _, v := range res.violations {
		if v.Hard {
			failures = append(failures, fmt.Sprintf("  [%s/HARD] %s:%d %s", r.id, v.File, v.Line, v.Detail))
		}
	}
	nonHard := make([]violation, 0, len(res.violations))
	for _, v := range res.violations {
		if !v.Hard {
			nonHard = append(nonHard, v)
		}
	}

	// add 把一条"超限"结论放进失败或告警。
	add := func(line string, details []string) {
		target := &warnings
		if strict {
			target = &failures
		}
		*target = append(*target, line)
		*target = append(*target, details...)
	}

	switch kind {
	case "zero":
		for _, v := range nonHard {
			failures = append(failures, fmt.Sprintf("  [%s] %s:%d %s（策略要求为 0）", r.id, v.File, v.Line, v.Detail))
		}
	case "freeze":
		if len(nonHard) > limit {
			var details []string
			for _, v := range localizeNew(nonHard, b.ByFile) {
				details = append(details, fmt.Sprintf("      新增: %s:%d %s", v.File, v.Line, v.Detail))
			}
			add(fmt.Sprintf("  [%s] 冻结失败：%d > 上限 %d（%s）", r.id, len(nonHard), limit, r.title), details)
		}
	default: // ratchet
		if len(nonHard) > b.Total {
			var details []string
			for _, v := range localizeNew(nonHard, b.ByFile) {
				details = append(details, fmt.Sprintf("      新增: %s:%d %s", v.File, v.Line, v.Detail))
			}
			details = append(details, fmt.Sprintf("      提示：新增代码不应扩大 %s；%s", r.id, r.why))
			add(fmt.Sprintf("  [%s] 债务增加：%d > 基线 %d（%s）", r.id, len(nonHard), b.Total, r.title), details)
		}
		if len(nonHard) < b.Total {
			t.Logf("[%s] 债务已下降：%d < 基线 %d —— 可以执行 make arch-baseline 收紧基线（%s）",
				r.id, len(nonHard), b.Total, r.title)
		}
	}
	return failures, warnings
}

func parsePolicy(policy string) (kind string, limit int) {
	if strings.HasPrefix(policy, "freeze:") {
		n, err := strconv.Atoi(strings.TrimPrefix(policy, "freeze:"))
		if err != nil {
			return "freeze", 0
		}
		return "freeze", n
	}
	if policy == "zero" {
		return "zero", 0
	}
	return "ratchet", 0
}

// localizeNew 找出"当前存在但基线里没有（或变多）"的文件，便于定位新增债务。
func localizeNew(vs []violation, baseByFile map[string]int) []violation {
	cur := map[string]int{}
	for _, v := range vs {
		cur[v.File]++
	}
	var newFiles []string
	for f := range cur {
		if cur[f] > baseByFile[f] {
			newFiles = append(newFiles, f)
		}
	}
	sort.Strings(newFiles)

	var out []violation
	for _, f := range newFiles {
		shown := 0
		for _, v := range vs {
			if v.File != f {
				continue
			}
			out = append(out, v)
			shown++
			if shown >= 3 {
				break
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 基线读写
// ---------------------------------------------------------------------------

func loadBaseline(t *testing.T) (baselineFile, bool) {
	t.Helper()
	var b baselineFile
	path := filepath.Join(backendRoot, filepath.FromSlash(baselineRel))
	raw, err := os.ReadFile(path)
	if err != nil {
		return b, false
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("解析基线 %s 失败: %v", baselineRel, err)
	}
	if b.Rules == nil {
		return b, false
	}
	return b, true
}

func writeBaseline(t *testing.T, rules []rule, results map[string]ruleResult) {
	t.Helper()
	b := baselineFile{
		Note: "架构债务棘轮基线。只允许单调下降：删除债务后执行 make arch-baseline 收紧。" +
			"生成规则见 docs/plan/supervision-architecture-convergence-plan-20261206.md 第 5.1 节。",
		Rules: map[string]ruleBaseline{},
	}
	for _, r := range rules {
		res := results[r.id]
		byFile := map[string]int{}
		for _, v := range res.violations {
			if v.Hard {
				continue
			}
			byFile[v.File]++
		}
		b.Rules[r.id] = ruleBaseline{
			Title:  r.title,
			Policy: r.policy,
			Total:  len(res.violations) - countHard(res.violations),
			ByFile: byFile,
		}
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatalf("序列化基线失败: %v", err)
	}
	path := filepath.Join(backendRoot, filepath.FromSlash(baselineRel))
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("写入基线 %s 失败: %v", baselineRel, err)
	}
}

func countHard(vs []violation) int {
	n := 0
	for _, v := range vs {
		if v.Hard {
			n++
		}
	}
	return n
}

// gitDirtyScannedPaths 返回被扫描包中未提交改动的文件路径。
// git 不可用（非 git 检出、无 git 二进制）时返回 nil，不阻塞门禁。
func gitDirtyScannedPaths() []string {
	args := append([]string{"-C", backendRoot, "status", "--porcelain", "--"}, scanPackages...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		if p := strings.TrimSpace(line[3:]); p != "" {
			files = append(files, p)
		}
	}
	sort.Strings(files)
	return files
}

// ---------------------------------------------------------------------------
// 债务登记渲染
// ---------------------------------------------------------------------------

func writeReport(t *testing.T, path string, rules []rule, results map[string]ruleResult, base baselineFile) {
	t.Helper()
	var b strings.Builder

	b.WriteString("# Supervision 债务登记（自动生成）\n\n")
	b.WriteString("> 本文件由 `make arch-report` 从源码 AST 生成，**请勿手工编辑**。\n")
	b.WriteString("> 门禁与基线说明见 [supervision-architecture-convergence-plan-20261206.md](./supervision-architecture-convergence-plan-20261206.md) 第 5.1 节。\n")
	b.WriteString("> 基线文件：`backend/internal/architecture/arch_baseline.json`。\n")
	if snapshotMode() {
		b.WriteString("> 扫描源：**外部快照**（`ARCH_ROOT`）——反映已提交状态，不含工作区在途改动。\n")
	} else {
		b.WriteString("> 扫描源：**工作区**——可能包含未提交的在途改动；基线锚定已提交状态，因此“当前 > 基线”通常意味着在途工作增加了债务。\n")
	}
	b.WriteString("\n")

	b.WriteString("## 汇总\n\n")
	b.WriteString("| 规则 | 说明 | 策略 | 当前 | 基线 | 趋势 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, r := range rules {
		cur := len(results[r.id].violations) - countHard(results[r.id].violations)
		old := base.Rules[r.id].Total
		trend := "持平"
		switch {
		case cur < old:
			trend = fmt.Sprintf("↓ -%d", old-cur)
		case cur > old:
			trend = fmt.Sprintf("↑ **+%d**", cur-old)
		}
		b.WriteString(fmt.Sprintf("| %s | %s | `%s` | %d | %d | %s |\n", r.id, r.title, r.policy, cur, old, trend))
	}
	b.WriteString("\n")

	for _, r := range rules {
		res := results[r.id]
		b.WriteString(fmt.Sprintf("## %s %s\n\n", r.id, r.title))
		b.WriteString(fmt.Sprintf("- 策略：`%s`\n", r.policy))
		b.WriteString(fmt.Sprintf("- 为什么：%s\n", r.why))
		b.WriteString(fmt.Sprintf("- 当前违规数：%d（基线 %d）\n\n", len(res.violations), base.Rules[r.id].Total))

		if len(res.notes) > 0 {
			b.WriteString("备注（登记项，不参与门禁）：\n\n")
			for _, n := range res.notes {
				b.WriteString(fmt.Sprintf("- %s\n", n))
			}
			b.WriteString("\n")
		}

		if len(res.violations) == 0 {
			b.WriteString("_无违规。_\n\n")
			continue
		}
		b.WriteString("| 位置 | 明细 |\n|---|---|\n")
		for _, v := range res.violations {
			mark := ""
			if v.Hard {
				mark = " **(HARD)**"
			}
			b.WriteString(fmt.Sprintf("| `%s:%d` | %s%s |\n", v.File, v.Line, v.Detail, mark))
		}
		b.WriteString("\n")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建报告目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("写入报告失败: %v", err)
	}
}
