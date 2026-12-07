// Package architecture 存放可执行的架构不变量（executable architecture invariants）。
//
// 这些断言不是风格检查，而是把
// docs/plan/supervision-architecture-convergence-plan-20261206.md
// 第 3 节的三条不变量与第 2.1 节的五条禁令，变成 CI 可判定的门禁：
//
//	I-1 单一状态机   → A1 / A5
//	I-2 单一身份     → A2
//	I-3 单一权威     → A3 / A4 / A8
//	禁令 P1          → A6
//	依赖方向         → A7
//
// 门禁采用"棘轮（ratchet）"模型：
//
//   - 既有债务记入 arch_baseline.json，不阻塞开发；
//   - 任何让债务**增加**的改动立即失败；
//   - 删除债务后必须显式重建基线（make arch-baseline），基线只允许单调下降。
//
// 这样 Phase 0 可以零风险合入（不改变任何生产行为），而后续每个 Phase
// 都能用同一套门禁证明"这次真的变简单了"。
//
// 本包不依赖任何外部工具，只使用标准库 go/ast + go/parser。
package architecture
