package supervision

import ()

// EC-G4 专用用例（P3 场景表 §6.3-G）：迁移期"历史生命周期行无 turn_id"。
//
// 设计口径（design §6.2 + EC-G4）：
//  1. 允许 turn_id 为空 —— 旧行照样被读进账本投影，不因缺字段被丢弃或报错；
//  2. 此类行走原有"独立 run"语义 —— 不归因于任何 turn，因此不参与账本清空
//     判定（I1 判据是 count(obligations where turn_id=? and not terminal) == 0），
//     既不阻塞 can_finalize，也不把 resume 拉进一个不存在的 turn；
//  3. 它们仍是可见读数 —— rollup 与 standalone_obligations 行都在 resume 文本里，
//     模型能看到"有一个不归因的活体 run"，但不会被它误判 I1。
//
// 反证方向同样锁住：真正归因于某 turn 的非终态行必须继续压住收尾（EC-G4 不放宽 I1）。

// TestBatchObligationSource_LegacyRowsWithoutTurnIDDoNotGateFinalize 覆盖 ①+②+③：
// 同一父会话里既有本 turn 的终态批次，又有一行迁移期遗留的无归因活体批次。
// TestBatchObligationSource_LegacyRowsAloneKeepLegacyNewTurnFallback 覆盖"账本里
// 只剩历史行"的形态：没有可归因的 turn 时不编造 turn 身份，宿主按原有"新开 turn"
// 路径保底（I3 的降级分支）。
// TestResumeContext_AttributedLiveRowsStillGateFinalize 是反证：EC-G4 只豁免无归因
// 行，真正归因于某 turn 的非终态行继续压住收尾，且其 turn 优先于调度提示（I1/I3）。
